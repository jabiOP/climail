package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jabiOP/climail/internal/compose"
	"github.com/jabiOP/climail/internal/output"
)

// draftFlags are the headers a command line can fill in.
type draftFlags struct {
	from, to, cc, bcc, subject string
	attach                     []string
}

func addDraftFlags(cmd *cobra.Command, f *draftFlags) {
	cmd.Flags().StringVar(&f.from, "from", "", "the address to send from: one of your accounts, or an address it sends as")
	cmd.Flags().StringVar(&f.to, "to", "", "recipients, comma-separated")
	cmd.Flags().StringVar(&f.cc, "cc", "", "cc recipients")
	cmd.Flags().StringVar(&f.bcc, "bcc", "", "bcc recipients")
	cmd.Flags().StringVarP(&f.subject, "subject", "s", "", "subject")
	cmd.Flags().StringArrayVar(&f.attach, "attach", nil, "a file to attach (repeat for more)")
}

// over fills in the draft from the flags that were given.
func (f draftFlags) over(d compose.Draft) compose.Draft {
	for _, v := range []struct {
		flag  string
		field *string
	}{{f.from, &d.From}, {f.to, &d.To}, {f.cc, &d.Cc}, {f.bcc, &d.Bcc}, {f.subject, &d.Subject}} {
		if v.flag != "" {
			*v.field = v.flag
		}
	}
	d.Attach = append(d.Attach, f.attach...)
	return d
}

func newComposeCmd(app *App) *cobra.Command {
	var account string
	var f draftFlags
	cmd := &cobra.Command{
		Use:   "compose",
		Short: "Write a new mail in your editor ($VISUAL or $EDITOR), then send it",
		Args:  exactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			acct, err := app.Account(cmd.Context(), account)
			if err != nil {
				return err
			}
			return app.editAndSend(cmd.Context(), f.over(compose.Draft{Account: acct, From: app.defaultFrom(cmd.Context(), acct), Body: "\n"}))
		},
	}
	addAccountFlag(cmd, &account)
	addDraftFlags(cmd, &f)
	return cmd
}

func newReplyCmd(app *App) *cobra.Command {
	var account string
	var all bool
	cmd := &cobra.Command{
		Use:   "reply ID",
		Short: "Reply to a conversation's latest message in your editor",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			acct, svc, err := app.reader(ctx, account, false)
			if err != nil {
				return err
			}
			t, err := findThread(ctx, svc, acct, args[0])
			if err != nil {
				return err
			}
			sendAs := svc.SendAs(ctx, acct)
			orig, inline := app.Original(ctx, acct, compose.ReplyTarget(t, acct, sendAs...), app.composeDir("reply-"))
			d := compose.Reply(t, orig, acct, all, app.Now(), sendAs...)
			d.Quoted.Inline = inline
			return app.editAndSend(ctx, d)
		},
	}
	addAccountFlag(cmd, &account)
	cmd.Flags().BoolVar(&all, "all", false, "reply to everyone on the message")
	return cmd
}

func newForwardCmd(app *App) *cobra.Command {
	var account string
	var all bool
	var f draftFlags
	cmd := &cobra.Command{
		Use:   "forward ID",
		Short: "Forward a conversation's latest message (--all: the whole conversation), with its attachments, in your editor",
		Args:  exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			acct, svc, err := app.reader(ctx, account, false)
			if err != nil {
				return err
			}
			t, err := findThread(ctx, svc, acct, args[0])
			if err != nil {
				return err
			}
			msgs := slices.Clone(compose.Finished(t.Messages))
			if !all {
				msgs = msgs[len(msgs)-1:]
			}
			dir := app.composeDir("forward-")
			var files []string
			var inline []compose.Inline
			for i := range msgs {
				var in []compose.Inline
				msgs[i], in = app.Original(ctx, acct, msgs[i], dir)
				inline = append(inline, in...)
				fs, err := app.forwardFiles(ctx, acct, msgs[i], dir)
				if err != nil {
					fmt.Fprintf(app.Stderr, "climail: warning: the attachments aren't included: %v\n", err)
				}
				files = append(files, fs...)
			}
			d := compose.Forward(msgs, acct, files, app.Now())
			d.Quoted.Inline = inline
			d.From = app.defaultFrom(ctx, acct)
			return app.editAndSend(ctx, f.over(d))
		},
	}
	addAccountFlag(cmd, &account)
	addDraftFlags(cmd, &f)
	cmd.Flags().BoolVar(&all, "all", false, "forward every message of the conversation, oldest first")
	return cmd
}

// editAndSend opens the draft in the editor, then asks whether to send it.
// A draft not sent is saved in Gmail's Drafts; one that can't be read as a
// mail stays on disk, and the path is printed. base is new (a mail, reply or
// forward), so it gets the sender's signature.
func (a *App) editAndSend(ctx context.Context, base compose.Draft) error {
	svc, err := a.Service()
	if err != nil {
		return err
	}
	base = svc.Signed(ctx, base)
	path, err := compose.WriteDraft(a.Paths.DraftDir(), base, a.Now())
	if err != nil {
		return err
	}
	in := bufio.NewReader(a.Stdin)
	ask := func(question string) string {
		fmt.Fprint(a.Stderr, question)
		answer, _ := in.ReadString('\n') // EOF: no answer, so nothing happens
		return strings.ToLower(strings.TrimSpace(answer))
	}
	kept := func() error {
		fmt.Fprintf(a.Stderr, "Not saved. The draft is in %s\n", path)
		return nil
	}
	save := func(d compose.Draft) error {
		if err := svc.SaveDraft(ctx, d, a.Now()); err != nil {
			fmt.Fprintf(a.Stderr, "climail: couldn't save the draft: %v\n", err)
			return kept()
		}
		os.Remove(path)
		fmt.Fprintln(a.Stderr, "Saved in Drafts.")
		a.PushAfterWrite(ctx, d.Account, false)
		return nil
	}
	for {
		if err := a.Edit(path, compose.StartLine(base)); err != nil {
			return fmt.Errorf("editor: %w (set $EDITOR to the one you use); the draft is in %s", err, path)
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if string(text) == base.Text() {
			os.Remove(path)
			fmt.Fprintln(a.Stderr, "Not sent: the draft wasn't changed.")
			return nil
		}
		d, err := compose.Parse(string(text), base)
		unreadable := err != nil
		if err == nil {
			parsed := d
			d, err = svc.Prepare(ctx, parsed)
			if err == nil && d.Text() != parsed.Text() { // names became addresses: show them on "e"
				err = os.WriteFile(path, []byte(d.Text()), 0o600)
			}
		}
		discard := func() error {
			os.Remove(path)
			fmt.Fprintln(a.Stderr, "Discarded.")
			return nil
		}
		if err != nil {
			if unreadable {
				switch ask(fmt.Sprintf("climail: %v\n[e]dit, [q]uit or [d]iscard? ", err)) {
				case "e":
					continue
				case "d":
					return discard()
				}
				return kept()
			}
			switch ask(fmt.Sprintf("climail: %v\n[e]dit, [q]uit (save to Drafts) or [d]iscard? ", err)) {
			case "e":
				continue
			case "d":
				return discard()
			}
			return save(d)
		}
		switch ask(fmt.Sprintf("From %s: send %s? [y]es, [e]dit, [q]uit (save to Drafts), [d]iscard: ", d.Sender(), d.Summary())) {
		case "y", "yes":
			return a.queue(ctx, d, path)
		case "e":
			continue
		case "d":
			return discard()
		}
		return save(d)
	}
}

// defaultFrom is the address new mail from acct goes from, when not its own.
func (a *App) defaultFrom(ctx context.Context, acct string) string {
	svc, err := a.Service()
	if err != nil {
		return "" // the account's own; the error shows when the draft is sent
	}
	return svc.DefaultFrom(ctx, acct)
}

// queue queues a draft and sends it right away if possible.
func (a *App) queue(ctx context.Context, d compose.Draft, path string) error {
	svc, err := a.Service()
	if err != nil {
		return err
	}
	if err := svc.Send(ctx, d, a.Now()); err != nil {
		if path != "" {
			err = fmt.Errorf("%w (the draft is in %s)", err, path)
		}
		return err
	}
	if path != "" {
		os.Remove(path)
	}
	fmt.Fprintf(a.Stderr, "From %s: sending %s.\n", d.Sender(), d.Summary())
	a.PushAfterWrite(ctx, d.Account, false)
	return nil
}

func newSendCmd(app *App) *cobra.Command {
	var account string
	var f draftFlags
	var offline, plain bool
	cmd := &cobra.Command{
		Use:   "send --to ADDRESSES [--subject S] [--attach FILE]... [--plain] < BODY",
		Short: "Send a mail without an editor: the body is read from stdin (for scripts)",
		Args:  exactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			acct, err := app.Account(ctx, account)
			if err != nil {
				return err
			}
			body, err := io.ReadAll(app.Stdin)
			if err != nil {
				return err
			}
			svc, err := app.Service()
			if err != nil {
				return err
			}
			d, err := svc.Prepare(ctx, f.over(compose.Draft{Account: acct, From: svc.DefaultFrom(ctx, acct), Body: string(body), Plain: plain}))
			if err != nil {
				return usageError{err}
			}
			if offline {
				if err := svc.Send(ctx, d, app.Now()); err != nil {
					return err
				}
				fmt.Fprintf(app.Stderr, "Queued %s; it goes with the next sync.\n", d.Summary())
				return nil
			}
			return app.queue(ctx, d, "")
		},
	}
	addAccountFlag(cmd, &account)
	addDraftFlags(cmd, &f)
	cmd.Flags().BoolVar(&offline, "offline", false, "only queue it; it goes with the next sync")
	cmd.Flags().BoolVar(&plain, "plain", false, "send the body as it is, not formatted from Markdown (logs, program output)")
	return cmd
}

func newContactsCmd(app *App) *cobra.Command {
	var account string
	var offline bool
	cmd := &cobra.Command{
		Use:   "contacts [QUERY...]",
		Short: "People in your mail matching every word of QUERY, those you write to most first (TSV in a pipe: address, name)",
		Long: `People in your mail whose name or address holds every word of QUERY, those you write to most first.
In To, Cc and Bcc, a name typed without an @ ("maya") becomes the one person it matches.
In a pipe it prints TSV: address, name; that suits editor completion (e.g. vim's completefunc).`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			acct, svc, err := app.reader(ctx, account, offline)
			if err != nil {
				return err
			}
			people, err := svc.Contacts(ctx, acct, strings.Join(args, " "))
			if err != nil {
				return err
			}
			for _, p := range people {
				if app.IsTTY {
					fmt.Fprintln(app.Stdout, p)
				} else {
					fmt.Fprintf(app.Stdout, "%s\t%s\n", output.OneLine(p.Email), output.OneLine(p.Name))
				}
			}
			return nil
		},
	}
	addAccountFlag(cmd, &account)
	addOfflineFlag(cmd, &offline)
	return cmd
}

func newOutboxCmd(app *App) *cobra.Command {
	var account string
	cmd := &cobra.Command{
		Use:   "outbox",
		Short: "List mail waiting to be sent, and mail Gmail refused",
		Args:  exactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			acct, err := app.Account(ctx, account)
			if err != nil {
				return err
			}
			svc, err := app.Service()
			if err != nil {
				return err
			}
			out, err := svc.Outbox(ctx, acct)
			if err != nil {
				return err
			}
			for _, o := range out {
				state := "waiting"
				if o.Failed != "" {
					state = "refused: " + o.Failed
				}
				fmt.Fprintf(app.Stdout, "%d\t%s\t%s\n", o.ID, output.OneLine(o.Summary), output.OneLine(state))
			}
			return nil
		},
	}
	addAccountFlag(cmd, &account)
	for _, sub := range []struct {
		use, short string
		do         func(ctx context.Context, acct string, id int64) error
	}{
		{"retry ID", "Try sending a refused mail again", func(ctx context.Context, acct string, id int64) error {
			svc, err := app.Service()
			if err == nil {
				err = svc.RetrySend(ctx, acct, id)
			}
			if err == nil {
				app.PushAfterWrite(ctx, acct, false)
			}
			return err
		}},
		{"discard ID", "Forget a mail without sending it", func(ctx context.Context, acct string, id int64) error {
			svc, err := app.Service()
			if err == nil {
				err = svc.DiscardSend(ctx, acct, id)
			}
			return err
		}},
	} {
		var acctFlag string
		c := &cobra.Command{
			Use: sub.use, Short: sub.short, Args: exactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				id, err := strconv.ParseInt(args[0], 10, 64)
				if err != nil {
					return usageError{errors.New("the ID is the number `climail outbox` shows")}
				}
				acct, err := app.Account(cmd.Context(), acctFlag)
				if err != nil {
					return err
				}
				return sub.do(cmd.Context(), acct, id)
			},
		}
		addAccountFlag(c, &acctFlag)
		cmd.AddCommand(c)
	}
	return cmd
}
