package tui

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"golang.org/x/oauth2"

	"github.com/jabiOP/climail/internal/compose"
)

func TestForward_AConversationThatIsOnlyADraft(t *testing.T) {
	f := newFixture(t, 100, 24)
	f.keys("g", "d")

	f.keys("f")

	if f.model().composing == nil {
		t.Error("not forwarding the draft")
	}
}

// Whatever arrives while a mail is being written doesn't take its place.
func TestCompose_AnotherMailDoesntReplaceTheOneWritten(t *testing.T) {
	f := newFixture(t, 100, 24)
	f.keys("c")
	f.editDraft(func(old string) string { return strings.Replace(old, "To: ", "To: bob@example.com", 1) + "Hello" })
	before := f.model().composing.path

	f.send(composeMsg{draft: compose.Draft{Account: workAcct, Body: "late"}})
	f.send(unsentMsg{draft: compose.Draft{Account: workAcct, To: "eve@example.com", Subject: "Taken back", Body: "keep me"}})

	if c := f.model().composing; c == nil || c.path != before {
		t.Errorf("composing %+v, want %s", c, before)
	}
	if out := f.outbox(); len(out) != 1 || !strings.Contains(out[0], "Taken back") {
		t.Errorf("outbox %q, want the mail taken back saved as a draft", out)
	}
}

func TestCompose_EditorErrorSaysWhereTheDraftIs(t *testing.T) {
	f := newFixture(t, 100, 24)
	f.keys("c")
	path := f.model().composing.path

	f.send(editedMsg{err: errors.New("exit status 1")})

	if !strings.Contains(f.model().message, path) {
		t.Errorf("message %q, want it to name %s", f.model().message, path)
	}
	if _, err := os.Stat(path); err != nil {
		t.Error(err)
	}
}

// Ticks during a long first sync don't start others; a change made meanwhile
// goes in a second sync, once the first ends.
func TestSync_OneAtATime(t *testing.T) {
	syncs := 0
	f := newFixtureWith(t, 100, 24, Deps{Sync: func(context.Context, func(string, int, int)) error { syncs++; return nil }})
	m := f.model()
	m.syncing, m.progress = true, progressMsg{account: workAcct, done: 10, total: 300} // one under way
	m.retrying = true                                                                  // no retries: this Sync never sends the change
	f.m = m
	syncs = 0

	f.send(tickMsg{})
	if syncs != 0 || !strings.Contains(f.view(), "10/300") {
		t.Errorf("%d syncs started during another, status %q", syncs, f.model().syncText())
	}
	f.keys("a")
	if syncs != 0 {
		t.Errorf("an action started a sync during another")
	}
	f.send(syncDoneMsg{})
	if syncs != 1 || f.model().syncing {
		t.Errorf("%d syncs after the first ended (syncing %v), want one for the change", syncs, f.model().syncing)
	}
}

func TestSync_ExpiredLoginIsNotOffline(t *testing.T) {
	f := newFixture(t, 150, 24)

	f.send(syncDoneMsg{err: &oauth2.RetrieveError{ErrorCode: "invalid_grant"}})

	if got := f.model().syncText(); !strings.Contains(got, "climail auth login") {
		t.Errorf("status %q", got)
	}
}

// A conversation taken away elsewhere (the phone) while it's being read isn't
// swapped for another one under the reader's keys.
func TestReader_ConversationGoneElsewhereGoesBackToTheList(t *testing.T) {
	f := newFixture(t, 150, 24)
	f.keys("enter")
	id := f.currentID()
	th, _ := f.model().current()
	f.st.DeleteMessages(context.Background(), workAcct, th.MessageIDs())

	f.send(syncDoneMsg{})

	if f.model().focus != paneList || f.currentID() == id {
		t.Errorf("focus %v on %s, want the list", f.model().focus, f.currentID())
	}
}

func TestReader_ArchiveStillOpensTheNext(t *testing.T) {
	f := newFixture(t, 150, 24)
	f.keys("enter")
	id := f.currentID()

	f.keys("a")

	if f.model().focus != paneReader || f.currentID() == id {
		t.Errorf("focus %v on %s, want the reader on the next one", f.model().focus, f.currentID())
	}
}

func TestSearch_GmailsAnswerKeepsThePlace(t *testing.T) {
	f := newFixture(t, 150, 24)
	f.keys("/", "e")
	m := f.model()
	m.searching, m.asking = false, true
	f.m = m
	f.keys("j", "j")
	id := f.currentID()

	f.send(searchedMsg{query: "e", ids: map[string][]string{workAcct: {id}}})

	if f.currentID() != id {
		t.Errorf("on %s, was on %s", f.currentID(), id)
	}
}

func TestReader_ShorterConversationStaysOnScreen(t *testing.T) {
	f := newFixture(t, 80, 10)
	f.keys("enter", "G")
	m := f.model()
	m.scroll += 500
	f.m = m

	f.send(tea.WindowSizeMsg{Width: 118, Height: 40})

	if lines := f.model().readerLines(f.model().readerWidth()); f.model().scroll >= len(lines) {
		t.Errorf("scrolled to %d of %d lines", f.model().scroll, len(lines))
	}
}

func TestSelected_OnlyWhatIsListed(t *testing.T) {
	f := newFixture(t, 150, 24)
	f.keys("x")
	th := f.model().threads[0]
	f.st.DeleteMessages(context.Background(), workAcct, th.MessageIDs())

	f.send(syncDoneMsg{})

	if n := len(f.model().selected); n != 0 {
		t.Errorf("%d selected, want none: it's gone", n)
	}
}

// dd is two keys in a row: not d, a click on another conversation, d.
func TestMouse_ForgetsAHalfTypedCommand(t *testing.T) {
	f := newMouseFixture(t, 150, 24)
	before := len(f.listed())
	f.keys("d")
	f.clickOn("Tom", 0)

	f.keys("d")

	if got := len(f.listed()); got != before {
		t.Errorf("%d listed, want %d", got, before)
	}
}

func TestStatus_AnErrorOfSeveralLinesKeepsTheLayout(t *testing.T) {
	f := newFixture(t, 100, 24)

	f.send(syncDoneMsg{err: errors.New("a: failed\nb: failed")}, infoMsg{text: "one\ntwo", isErr: true})

	lines := strings.Split(f.view(), "\n")
	if len(lines) != 24 {
		t.Errorf("%d lines, want 24", len(lines))
	}
	for i, l := range lines {
		if w := lipgloss.Width(l); w != 100 {
			t.Errorf("line %d is %d wide: %q", i, w, l)
		}
	}
}

func TestFit_OneLine(t *testing.T) {
	if got := fit("a\nb\tc", 8); got != "a b c   " {
		t.Errorf("fit = %q", got)
	}
}

func TestLinksIn_AddressesAsWritten(t *testing.T) {
	for body, want := range map[string][]string{
		"See https://en.example/wiki/Go_(game).":  {"https://en.example/wiki/Go_(game)"},
		"(see https://a.example/x)":               {"https://a.example/x"},
		"[1] httpfoo is not a link":               nil,
		"[1] https://a.example/1 (the first one)": {"https://a.example/1"},
	} {
		if got := linksIn(body); !slices.Equal(got, want) {
			t.Errorf("linksIn(%q) = %q, want %q", body, got, want)
		}
	}
}

func TestQuit_FlushesOnlyMailStillWaiting(t *testing.T) {
	var flushed []string
	f := newFixtureWith(t, 100, 24, Deps{SendDelay: 5 * time.Second,
		Flush: func(_ context.Context, account string) { flushed = append(flushed, account) }})
	f.keys("R")
	f.editDraft(func(old string) string { return strings.Replace(old, "\n\n", "\n\nWill do!", 1) })
	f.keys("y")

	if err := f.model().flushHeld(context.Background()); err != nil || !slices.Equal(flushed, []string{workAcct}) {
		t.Errorf("flushed %v, %v", flushed, err)
	}
	out, _ := f.st.Outgoing(context.Background(), workAcct)
	f.st.DeleteSend(context.Background(), workAcct, out[0].ID) // it went
	flushed = nil
	if err := f.model().flushHeld(context.Background()); err != nil || len(flushed) != 0 {
		t.Errorf("already sent: flushed %v, %v", flushed, err)
	}
}

func TestCompose_BeforeTheFirstLoad(t *testing.T) {
	f := newFixture(t, 100, 24)
	m := New(context.Background(), Deps{Service: f.model().deps.Service, Now: f.model().deps.Now, DraftDir: t.TempDir(),
		AllAtLaunch: true, OpenURL: func(string) error { return nil }, Editor: f.model().deps.Editor})

	for _, k := range "cO" {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{k}})
		if next.(Model).composing != nil {
			t.Error("a mail from no account")
		}
	}
}

// Shrinking the window to a few rows used to crash, and pop-ups drew past it.
func TestView_FitsAnyScreen(t *testing.T) {
	for _, keys := range []string{"", "?", "L", "z"} {
		f := newFixture(t, 120, 30)
		f.keys(keys)
		for _, w := range []int{1, 20, 60, 130} {
			for h := 1; h < 26; h++ {
				f.send(tea.WindowSizeMsg{Width: w, Height: h})
				out := f.view()
				if h > 2 && (lipgloss.Height(out) > h || keys == "?" && lipgloss.Width(out) > w) {
					t.Errorf("%q at %d×%d draws %d×%d", keys, w, h, lipgloss.Width(out), lipgloss.Height(out))
				}
			}
		}
	}
}
