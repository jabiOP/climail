package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/jabiOP/climail/internal/auth"
	"github.com/jabiOP/climail/internal/browser"
	"github.com/jabiOP/climail/internal/compose"
	"github.com/jabiOP/climail/internal/config"
	"github.com/jabiOP/climail/internal/gmail"
	"github.com/jabiOP/climail/internal/output"
	"github.com/jabiOP/climail/internal/service"
	"github.com/jabiOP/climail/internal/syncer"
	"github.com/jabiOP/climail/internal/tui"
)

// Version is set by main.
var Version = "dev"

// Main is the real entry point: wires the App and runs the command line.
func Main() int {
	app, err := NewApp()
	if err != nil {
		fmt.Fprintln(os.Stderr, "climail:", err)
		return exitError
	}
	defer app.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return Run(ctx, app, os.Args[1:])
}

// Run executes one command line against app and returns the exit code.
// Main and the tests both go through here.
func Run(ctx context.Context, app *App, args []string) int {
	// Mail can carry terminal escape sequences: none reaches the terminal.
	// (The TUI writes to the terminal itself, and cleans what it draws.)
	app.rawStderr = app.Stderr
	app.Stdout, app.Stderr = output.CleanWriter(app.Stdout), output.CleanWriter(app.Stderr)
	root := NewRootCmd(app)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	if err != nil && err.Error() != "" {
		fmt.Fprintln(app.Stderr, "climail:", err)
		app.hintLogin(err)
	}
	return exitCode(err)
}

// NewApp builds the App used in production.
func NewApp() (*App, error) {
	paths, err := config.DefaultPaths()
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(paths.ConfigFile())
	if err != nil {
		return nil, err
	}
	var app *App // the Remote below reports Gmail's quota pauses to it
	app = &App{
		Paths: paths, Config: cfg, Now: time.Now,
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		IsTTY:   term.IsTerminal(int(os.Stdout.Fd())),
		OpenURL: browser.Open,
		Edit: func(path string, line int) error {
			c := compose.EditorCmd(path, line)
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			return c.Run()
		},
		Remote: func(ctx context.Context, account string) (syncer.Remote, error) {
			oauthCfg, err := auth.LoadClient(paths.ClientFile())
			if err != nil {
				return nil, err
			}
			hc, err := auth.HTTPClient(ctx, oauthCfg, auth.DefaultTokenStore(paths.TokenFile()), account)
			if err != nil {
				return nil, err
			}
			c, err := gmail.NewClient(ctx, account, hc)
			if err == nil {
				c.OnPause = func(time.Time) {
					if app.quotaWait != nil {
						app.quotaWait()
					}
				}
			}
			return c, err
		},
	}
	return app, nil
}

// NewRootCmd builds the command tree. Tests call it with their own App.
func NewRootCmd(app *App) *cobra.Command {
	root := &cobra.Command{
		Use:           "climail",
		Short:         "A fast terminal client for Gmail",
		Version:       Version,
		SilenceUsage:  true, // don't dump usage on runtime errors
		SilenceErrors: true, // Main prints errors once
		RunE: func(cmd *cobra.Command, args []string) error {
			if !app.IsTTY {
				return cmd.Help()
			}
			if _, err := app.Accounts(cmd.Context()); err != nil {
				return err
			}
			svc, err := app.Service()
			if err != nil {
				return err
			}
			d := tuiDeps(app, svc)
			switch name := app.Config.AccountAtLaunch; name {
			case "all":
				d.AllAtLaunch = true
			case "":
			default:
				if d.AccountAtLaunch, err = app.Account(cmd.Context(), name); err != nil {
					return fmt.Errorf("account_at_launch: %w", err)
				}
			}
			app.pruneOpened()
			return tui.Run(cmd.Context(), d)
		},
	}
	root.SetIn(app.Stdin)
	root.SetOut(app.Stdout)
	root.SetErr(app.Stderr)
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error { return usageError{err} })
	root.AddCommand(newAuthCmd(app), newSyncCmd(app), newLabelsCmd(app), newListCmd(app), newShowCmd(app),
		newDemoCmd(app), newDaemonCmd(app), newComposeCmd(app), newReplyCmd(app), newForwardCmd(app),
		newSendCmd(app), newContactsCmd(app), newOutboxCmd(app), newAttachmentsCmd(app), newDownloadCmd(app),
		newSearchCmd(app), newLogCmd(app), newCountCmd(app))
	root.AddCommand(newActionCmds(app)...)
	return root
}

// tuiDeps maps the app onto the TUI.
func tuiDeps(app *App, svc *service.Service) tui.Deps {
	return tui.Deps{
		Service: svc,
		Sync: func(ctx context.Context, progress func(account string, done, total int)) error {
			_, err := app.SyncNow(ctx, progress) // skipped quietly if another process is syncing
			return err
		},
		Flush:             func(ctx context.Context, account string) { app.PushAfterWrite(ctx, account, false) },
		Now:               app.Now,
		SyncInterval:      app.Config.SyncInterval.Duration,
		SendDelay:         app.Config.SendDelay.Duration,
		OpenURL:           app.OpenURL,
		DraftDir:          app.Paths.DraftDir(),
		Editor:            compose.EditorCmd,
		Download:          app.Download,
		ViewHTML:          app.ViewHTML,
		Original:          app.Original,
		DownloadDir:       app.Config.DownloadDir,
		OpenDir:           app.Paths.OpenDir(),
		Search:            app.Search,
		AccountColors:     app.Config.AccountColors,
		NoPreviewAtLaunch: !app.Config.PreviewAtLaunch,
		HideSidebar:       !app.Config.SidebarAtLaunch,
		Mouse:             app.Config.Mouse,
		SaveAccountColor: func(account, color string) error {
			return config.SetAccountColor(app.Paths.ConfigFile(), account, color)
		},
	}
}

// exactArgs is cobra.ExactArgs, but reports a usage error (exit 2).
func exactArgs(n int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := cobra.ExactArgs(n)(cmd, args); err != nil {
			return usageError{err}
		}
		return nil
	}
}

func addAccountFlag(cmd *cobra.Command, account *string) {
	cmd.Flags().StringVarP(account, "account", "a", "", "account to use (its address, or the start of it); default: the first one")
}

func addOfflineFlag(cmd *cobra.Command, offline *bool) {
	cmd.Flags().BoolVar(offline, "offline", false, "don't contact Gmail; use local data only")
}
