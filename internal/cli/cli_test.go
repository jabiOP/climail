package cli_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/jabiOP/climail/internal/cli"
	"github.com/jabiOP/climail/internal/config"
	"github.com/jabiOP/climail/internal/gmail/gmailtest"
	"github.com/jabiOP/climail/internal/model"
	"github.com/jabiOP/climail/internal/syncer"
)

const (
	work     = "work@example.com"
	personal = "personal@example.com"
)

var now = time.Date(2026, 11, 20, 15, 0, 0, 0, time.UTC)

// harness runs climail commands in-process against temp dirs and fake Gmails.
type harness struct {
	t     *testing.T
	app   *cli.App
	gmail map[string]*gmailtest.Fake
	stdin string
	// edit is what "the user" does in the editor: the new file text, given the old.
	edit func(old string) string
}

func newHarness(t *testing.T, accounts ...string) *harness {
	t.Helper()
	h := &harness{t: t, gmail: map[string]*gmailtest.Fake{}}
	dir := t.TempDir()
	h.app = &cli.App{
		Paths:  config.Paths{ConfigDir: dir + "/config", DataDir: dir + "/data"},
		Config: config.Default(),
		Now:    func() time.Time { return now },
		Remote: func(_ context.Context, account string) (syncer.Remote, error) { return h.gmail[account], nil },
		Edit: func(path string, _ int) error {
			old, err := os.ReadFile(path)
			if err != nil || h.edit == nil {
				return err
			}
			return os.WriteFile(path, []byte(h.edit(string(old))), 0o600)
		},
	}
	t.Cleanup(func() { h.app.Close() })
	st, err := h.app.Store()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accounts {
		h.gmail[a] = gmailtest.New(a)
		h.gmail[a].SetLabels(model.Label{ID: "Label_1", Name: "Work/Clients"})
		if err := st.EnsureAccount(context.Background(), a); err != nil { // as `auth login` would
			t.Fatal(err)
		}
	}
	return h
}

func (h *harness) run(args ...string) (string, string, int) {
	h.t.Helper()
	var stdout, stderr bytes.Buffer
	h.app.Stdin, h.app.Stdout, h.app.Stderr = strings.NewReader(h.stdin), &stdout, &stderr
	code := cli.Run(context.Background(), h.app, args)
	return stdout.String(), stderr.String(), code
}

func (h *harness) mustRun(args ...string) string {
	h.t.Helper()
	out, errOut, code := h.run(args...)
	if code != 0 {
		h.t.Fatalf("climail %s: exit %d\n%s", strings.Join(args, " "), code, errOut)
	}
	return out
}

func msg(id, th, subject string, minutes int, labels ...string) model.Message {
	return model.Message{ID: id, ThreadID: th, Subject: subject, Labels: labels, Body: "body " + id,
		From: model.Address{Name: "Alice", Email: "alice@example.com"}, Date: now.Add(time.Duration(-minutes) * time.Minute)}
}

func TestList_InboxAsTSVInAPipe(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(msg("a1", "a", "Hello", 30, "INBOX", "UNREAD"), msg("b1", "b", "Old", 90, "INBOX"), msg("c1", "c", "Sent", 10, "SENT"))

	out := h.mustRun("list")

	want := "a\t2026-11-20T14:30:00Z\t1\tAlice\tHello\t1\nb\t2026-11-20T13:30:00Z\t0\tAlice\tOld\t1\n"
	if out != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestList_LabelByNameAndSearch(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(msg("a1", "a", "Invoice", 30, "Label_1"), msg("b1", "b", "Lunch", 20, "Label_1"))

	out := h.mustRun("list", "work/clients", "-q", "invoice")

	if !strings.HasPrefix(out, "a\t") || strings.Count(out, "\n") != 1 {
		t.Errorf("got %q, want just a", out)
	}
}

func TestList_UnknownLabelIsUsageError(t *testing.T) {
	h := newHarness(t, work)

	_, errOut, code := h.run("list", "nope")

	if code != 2 || !strings.Contains(errOut, `no label "nope"`) {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
}

func TestShow_PrintsConversation(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(msg("a1", "a", "Hello", 30, "INBOX"), msg("a2", "a", "Re: Hello", 20, "INBOX"))

	out := h.mustRun("show", "a")

	if !strings.HasPrefix(out, "Hello\n") || !strings.Contains(out, "body a1") || !strings.Contains(out, "body a2") {
		t.Errorf("got:\n%s", out)
	}
}

func TestArchive_ChangesGmail(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(msg("a1", "a", "Hello", 30, "INBOX"))
	h.mustRun("sync")

	_, errOut, code := h.run("archive", "a")

	if code != 0 || !strings.Contains(errOut, "Archived 1 conversation.") {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
	if m, _ := h.gmail[work].Get("a1"); m.Has(model.Inbox) {
		t.Errorf("still in Gmail's inbox: %v", m.Labels)
	}
}

func TestActions_ReadIDsFromStdin(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(msg("a1", "a", "One", 30, "INBOX", "UNREAD"), msg("b1", "b", "Two", 20, "INBOX", "UNREAD"))
	h.stdin = h.mustRun("list")

	h.mustRun("read", "-")

	for _, id := range []string{"a1", "b1"} {
		if m, _ := h.gmail[work].Get(id); m.Unread() {
			t.Errorf("%s still unread", id)
		}
	}
}

func TestActions_OfflineQueues(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(msg("a1", "a", "One", 30, "INBOX"))
	h.mustRun("sync")

	h.mustRun("trash", "a", "--offline")

	if m, _ := h.gmail[work].Get("a1"); m.Has(model.Trash) {
		t.Error("reached Gmail despite --offline")
	}
	if out := h.mustRun("auth", "status"); !strings.Contains(out, "1 change(s) pending") {
		t.Errorf("status = %q", out)
	}
	if out := h.mustRun("list", "trash", "--offline"); !strings.HasPrefix(out, "a\t") {
		t.Errorf("trash = %q", out)
	}
}

func TestAccountFlag_PrefixPicksAccount(t *testing.T) {
	h := newHarness(t, work, personal)
	h.gmail[personal].Deliver(msg("p1", "p", "Family", 30, "INBOX"))
	h.gmail[work].Deliver(msg("w1", "w", "Boss", 30, "INBOX"))

	out := h.mustRun("list", "-a", "pers")

	if !strings.Contains(out, "Family") || strings.Contains(out, "Boss") {
		t.Errorf("got %q", out)
	}
}

func TestAccountFlag_Errors(t *testing.T) {
	h := newHarness(t, "ann@x.com", "andy@x.com")

	if _, errOut, code := h.run("list", "-a", "an"); code != 2 || !strings.Contains(errOut, "matches several") {
		t.Errorf("ambiguous: exit %d, %q", code, errOut)
	}
	if _, errOut, code := h.run("list", "-a", "zed"); code != 2 || !strings.Contains(errOut, `no account "zed"`) {
		t.Errorf("unknown: exit %d, %q", code, errOut)
	}
}

func TestNotLoggedIn(t *testing.T) {
	h := newHarness(t)

	_, errOut, code := h.run("list")

	if code != 1 || !strings.Contains(errOut, "climail auth login") {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
}

func TestSync_AllAccounts(t *testing.T) {
	h := newHarness(t, work, personal)
	h.gmail[work].Deliver(msg("w1", "w", "Boss", 30, "INBOX"))
	h.gmail[personal].Deliver(msg("p1", "p", "Family", 30, "INBOX"))

	h.mustRun("sync")

	for _, a := range []string{work, personal} {
		if out := h.mustRun("list", "-a", a, "--offline"); strings.Count(out, "\n") != 1 {
			t.Errorf("%s: %q", a, out)
		}
	}
}

func TestLabels_TSV(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(msg("a1", "a", "Hello", 30, "INBOX", "UNREAD"))

	out := h.mustRun("labels")

	if !strings.HasPrefix(out, "INBOX\tInbox\t1\n") || !strings.Contains(out, "Label_1\tWork/Clients\t0\n") {
		t.Errorf("got:\n%s", out)
	}
}

func TestDemo_ListsMadeUpInboxWithoutTouchingRealData(t *testing.T) {
	h := newHarness(t)

	out := h.mustRun("demo")

	if !strings.Contains(out, "Launch plan for the 2.0 release") {
		t.Errorf("got %q", out)
	}
	if _, err := h.app.Accounts(context.Background()); err == nil {
		t.Error("the demo added an account to the real store")
	}
}

func TestSearch_OnGmailFindsMailOutsideTheCache(t *testing.T) {
	h := newHarness(t, work)
	h.app.Config.SyncThreads = 1
	h.gmail[work].Deliver(msg("old", "o", "Invoice 2019", 600, "Label_1"), msg("new", "n", "Hi", 1, "INBOX"))
	h.mustRun("sync")

	out := h.mustRun("search", "invoice")

	if !strings.HasPrefix(out, "o\t") {
		t.Errorf("got %q", out)
	}
	if out := h.mustRun("search", "invoice", "--offline"); !strings.HasPrefix(out, "o\t") {
		t.Errorf("not cached after the search: %q", out)
	}
}

func TestOutput_DropsTerminalControlSequences(t *testing.T) {
	h := newHarness(t, work)
	evil := msg("e1", "e", "Hi\x1b]52;c;cHduZWQ=\x07 there", 10, "INBOX")
	evil.From.Name, evil.Body = "Eve\x1b[2J", "body\x1b[1A\x1b[2Kfake\r"
	h.gmail[work].Deliver(evil)

	for _, args := range [][]string{{"list"}, {"show", "e"}} {
		if out := h.mustRun(args...); strings.ContainsAny(out, "\x1b\x07\r") {
			t.Errorf("climail %v: %q", args, out)
		}
	}
}

// The progress line redraws itself with \r, which the cleaning of mail text
// on stderr would drop, running every update into one long line.
func TestSync_ProgressRedrawsOneLine(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(model.Message{ID: "m1", ThreadID: "t1", Date: now, Subject: "Hi", Labels: []string{"INBOX"}})

	_, errOut, code := h.run("sync", "--full")

	if code != 0 || !strings.Contains(errOut, "\r"+work+": 1/1 conversations") {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
}

func TestCount_UnreadInEveryAccountOrOne(t *testing.T) {
	h := newHarness(t, work, personal)
	h.gmail[work].Deliver(msg("w1", "w", "Boss", 30, "INBOX", "UNREAD"), msg("w2", "w2", "Old", 40, "INBOX"),
		msg("w3", "w3", "Client", 50, "Label_1", "UNREAD"))
	h.gmail[personal].Deliver(msg("p1", "p", "Family", 30, "INBOX", "UNREAD"))

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"count"}, "2\n"},
		{[]string{"count", "-a", "work"}, "1\n"},
		{[]string{"count", "-a", "work", "work/clients"}, "1\n"},
		{[]string{"count", "starred"}, "0\n"},
	} {
		if got := h.mustRun(c.args...); got != c.want {
			t.Errorf("climail %s = %q, want %q", strings.Join(c.args, " "), got, c.want)
		}
	}
}

func TestSpam_ReportsToGmail(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(msg("a1", "a", "Cheap pills", 30, "INBOX"))
	h.mustRun("sync")

	_, errOut, code := h.run("spam", "a")

	if code != 0 || !strings.Contains(errOut, "Reported as spam 1 conversation.") {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
	if m, _ := h.gmail[work].Get("a1"); m.Has(model.Inbox) || !m.Has(model.Spam) {
		t.Errorf("Gmail's labels: %v, want SPAM and no INBOX", m.Labels)
	}
}

func TestViewHTML_WritesAPrivatePageWithoutScripts(t *testing.T) {
	h := newHarness(t, work)
	news := msg("n1", "n", "News", 30, "INBOX")
	news.HTML = `<p>Big <b>news</b></p><script>alert(1)</script>`
	h.gmail[work].Deliver(news, msg("p1", "p", "Plain", 20, "INBOX"))
	h.mustRun("sync")

	path, err := h.app.ViewHTML(context.Background(), work, "n1")

	if err != nil {
		t.Fatal(err)
	}
	page, _ := os.ReadFile(path)
	if !strings.Contains(string(page), "Big <b>news</b>") || !strings.Contains(string(page), "script-src 'none'") {
		t.Errorf("page:\n%s", page)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
	if _, err := h.app.ViewHTML(context.Background(), work, "p1"); err == nil || !strings.Contains(err.Error(), "plain text") {
		t.Errorf("plain-text message: err = %v", err)
	}
}

func TestSearch_Limit(t *testing.T) {
	h := newHarness(t, work)
	for i := range 120 {
		id := fmt.Sprintf("t%03d", i)
		h.gmail[work].Deliver(msg(id+"m", id, "Report", i, "INBOX"))
	}

	if out := h.mustRun("search", "report", "-n", "110"); strings.Count(out, "\n") != 110 {
		t.Errorf("%d results, want 110", strings.Count(out, "\n"))
	}
	if _, errOut, code := h.run("search", "report", "-n", "-1"); code != 2 {
		t.Errorf("-n -1: exit %d, %q; want a usage error", code, errOut)
	}
}

func TestCount_MailboxesWithoutACountInTheList(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(msg("a1", "a", "Hello", 30, "INBOX", "STARRED", "UNREAD"))

	if out := h.mustRun("count", "starred"); out != "1\n" {
		t.Errorf("count starred = %q, want 1", out)
	}
}

func TestExpiredLogin_SaysWhatToDo(t *testing.T) {
	h := newHarness(t, work)
	h.app.Remote = func(context.Context, string) (syncer.Remote, error) {
		return nil, &oauth2.RetrieveError{ErrorCode: "invalid_grant"}
	}

	for _, args := range [][]string{{"sync"}, {"list"}} {
		if _, errOut, _ := h.run(args...); !strings.Contains(errOut, "climail auth login") {
			t.Errorf("%v: stderr %q", args, errOut)
		}
	}
}

func TestSyncFull_WaitsForAnotherSync(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(msg("a1", "a", "Hello", 30, "INBOX"))
	h.mustRun("sync")
	unlock, ok, err := syncer.TryLock(h.app.Paths.LockFile())
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	before := h.gmail[work].Calls("Thread")
	time.AfterFunc(300*time.Millisecond, unlock)

	h.mustRun("sync", "--full")

	if h.gmail[work].Calls("Thread") == before {
		t.Error("nothing was downloaded again")
	}
}

// slowSend is a Gmail whose sending outlasts sync_timeout.
type slowSend struct{ *gmailtest.Fake }

func (s slowSend) Send(ctx context.Context, raw []byte, threadID string) error {
	time.Sleep(100 * time.Millisecond)
	return s.Fake.Send(ctx, raw, threadID)
}

// A mail that went after sync_timeout isn't said to be waiting.
func TestSend_OutlastingTheTimeoutSaysItWent(t *testing.T) {
	h := newHarness(t, work)
	h.app.Config.SyncTimeout.Duration = 20 * time.Millisecond
	h.app.Remote = func(context.Context, string) (syncer.Remote, error) { return slowSend{h.gmail[work]}, nil }
	h.stdin = "hi\n"

	_, errOut, code := h.run("send", "--to", "maya@x.com", "-s", "Slow")

	if code != 0 || len(h.gmail[work].Sent()) != 1 {
		t.Fatalf("code %d, sent %d", code, len(h.gmail[work].Sent()))
	}
	if strings.Contains(errOut, "not sent") {
		t.Errorf("stderr %q", errOut)
	}
}
