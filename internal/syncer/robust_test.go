package syncer_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jabiOP/climail/internal/compose"
	"github.com/jabiOP/climail/internal/store"
	"github.com/jabiOP/climail/internal/syncer"
)

// hooked runs a function in the middle of some of the remote's calls, as
// things happen while a request is on its way.
type hooked struct {
	syncer.Remote
	afterModify, afterSend, afterLabels func()
}

func (h *hooked) Modify(ctx context.Context, id string, add, remove []string) error {
	err := h.Remote.Modify(ctx, id, add, remove)
	if h.afterModify != nil {
		h.afterModify()
	}
	return err
}

func (h *hooked) Send(ctx context.Context, raw []byte, threadID string) error {
	err := h.Remote.Send(ctx, raw, threadID)
	if h.afterSend != nil {
		h.afterSend()
	}
	return err
}

func (h *hooked) MessageLabels(ctx context.Context, id string) ([]string, error) {
	labels, err := h.Remote.MessageLabels(ctx, id)
	if h.afterLabels != nil {
		h.afterLabels()
	}
	return labels, err
}

func (w *world) apply(t *testing.T, id string, add, remove []string) {
	t.Helper()
	if _, err := w.store.ApplyLabels(ctx, acct, []string{id}, add, remove); err != nil {
		t.Fatal(err)
	}
}

// Undoing a change while it is on its way to Gmail must undo it there too.
func TestSync_UndoWhileTheChangeIsBeingPushed(t *testing.T) {
	w := newWorld(t)
	w.fake.Deliver(msg("a1", "a", 0, "INBOX"))
	w.sync(t)
	w.apply(t, "a1", nil, []string{"INBOX"})
	h := &hooked{Remote: w.fake}
	h.afterModify = func() {
		h.afterModify = nil
		w.apply(t, "a1", []string{"INBOX"}, nil) // u, before the push is recorded
	}
	w.engine.Remote = h

	w.sync(t)
	w.sync(t)

	if got := w.local(t, "a1"); !slices.Contains(got, "INBOX") {
		t.Errorf("here: %v, want it back in the Inbox", got)
	}
	if got := w.remote(t, "a1"); !slices.Contains(got, "INBOX") {
		t.Errorf("in Gmail: %v, want it back in the Inbox", got)
	}
	if n := w.pending(t); n != 0 {
		t.Errorf("%d changes still pending", n)
	}
}

func TestSync_UndoAndAnotherChangeWhileBeingPushed(t *testing.T) {
	w := newWorld(t)
	w.fake.Deliver(msg("a1", "a", 0, "INBOX"))
	w.sync(t)
	w.apply(t, "a1", nil, []string{"INBOX"})
	h := &hooked{Remote: w.fake}
	h.afterModify = func() {
		h.afterModify = nil
		w.apply(t, "a1", []string{"INBOX"}, nil)
		w.apply(t, "a1", []string{"STARRED"}, nil)
	}
	w.engine.Remote = h

	w.sync(t)
	w.sync(t)

	want := []string{"INBOX", "STARRED"}
	if got := w.remote(t, "a1"); !slices.Equal(got, want) {
		t.Errorf("in Gmail: %v, want %v", got, want)
	}
	if got := w.local(t, "a1"); !slices.Equal(got, want) {
		t.Errorf("here: %v, want %v", got, want)
	}
}

// A first sync finished later must also have what arrived in between, in
// conversations its first part had already fetched.
func TestSync_ResumedFirstSyncHasWhatArrivedMeanwhile(t *testing.T) {
	defer func(n int) { syncer.SaveEvery = n }(syncer.SaveEvery)
	syncer.SaveEvery = 1
	w := newWorld(t)
	w.fake.Deliver(msg("a1", "a", 5, "INBOX", "UNREAD"), msg("b1", "b", 1, "INBOX"))
	w.fake.ThreadErr = map[string]error{"b": context.DeadlineExceeded}
	if err := w.engine.Sync(ctx); err == nil {
		t.Fatal("the first sync should have been cut short")
	}
	w.fake.ThreadErr = nil
	w.fake.Deliver(msg("a2", "a", 9, "INBOX", "UNREAD"))
	w.fake.Relabel("a1", nil, []string{"UNREAD"})

	w.sync(t) // the rest
	w.sync(t)

	if w.local(t, "a2") == nil {
		t.Error("the message that arrived between the two is missing")
	}
	if got := w.local(t, "a1"); slices.Contains(got, "UNREAD") {
		t.Errorf("a1 = %v, read meanwhile", got)
	}
}

// `climail sync --full` starts over (history 0) to fix a confused cache.
func TestSync_FullAgainRefetchesCachedConversations(t *testing.T) {
	w := newWorld(t)
	w.fake.Deliver(msg("a1", "a", 0, "INBOX"))
	w.sync(t)
	w.store.SetLabels(ctx, acct, "a1", []string{"CONFUSED"})
	w.store.SetHistoryID(ctx, acct, 0)

	w.sync(t)

	if got := w.local(t, "a1"); !slices.Equal(got, []string{"INBOX"}) {
		t.Errorf("a1 = %v, want Gmail's labels again", got)
	}
}

func TestSync_EmptiedMailboxIsEmptiedHere(t *testing.T) {
	w := newWorld(t)
	w.fake.Deliver(msg("a1", "a", 0, "INBOX"))
	w.sync(t)
	w.fake.Delete("a1")
	w.fake.ExpireHistory()

	w.sync(t)

	if w.local(t, "a1") != nil {
		t.Error("a1 is still cached")
	}
}

// Mail marked "not spam", taken out of the trash or moved to the Inbox
// elsewhere shows up, even if it was never cached.
func TestSync_MailMovedToTheInboxElsewhereIsFetched(t *testing.T) {
	w := newWorld(t)
	w.fake.Deliver(msg("a1", "a", 0, "SPAM"), msg("b1", "b", 1, "TRASH"))
	w.sync(t)
	if w.local(t, "a1") != nil {
		t.Skip("spam is cached by the first sync")
	}
	w.fake.Relabel("a1", []string{"INBOX"}, []string{"SPAM"})
	w.fake.Relabel("b1", nil, []string{"TRASH"})

	w.sync(t)

	if !slices.Contains(w.local(t, "a1"), "INBOX") {
		t.Errorf("a1 = %v, want it in the Inbox", w.local(t, "a1"))
	}
	if w.local(t, "b1") == nil {
		t.Error("b1 is out of the trash, but not here")
	}
}

// A mail that went must not go again because the sync was cancelled (quit,
// timeout) just after.
func TestSync_CancelledRightAfterSendingDoesNotSendTwice(t *testing.T) {
	w := newWorld(t)
	raw, err := compose.Draft{Account: acct, To: "maya@x.com", Subject: "Once", Body: "hi\n"}.Build(base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.QueueSend(ctx, store.Outgoing{Account: acct, Raw: raw, Created: base}); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	w.engine.Remote = &hooked{Remote: w.fake, afterSend: cancel}
	w.engine.Sync(cctx)
	w.engine.Remote = w.fake

	w.sync(t)

	if n := len(w.fake.Sent()); n != 1 {
		t.Errorf("sent %d times", n)
	}
}

// A change made while Gmail answers a refresh of that message isn't lost.
func TestPull_ChangeMadeWhileRefreshingIsKept(t *testing.T) {
	w := newWorld(t)
	w.fake.Deliver(msg("a1", "a", 0, "INBOX", "UNREAD"))
	w.sync(t)
	w.fake.Relabel("a1", nil, []string{"UNREAD"})
	w.engine.Remote = &hooked{Remote: w.fake, afterLabels: func() { w.apply(t, "a1", []string{"STARRED"}, nil) }}

	w.sync(t)

	if got := w.local(t, "a1"); !slices.Equal(got, []string{"INBOX", "STARRED"}) {
		t.Errorf("a1 = %v", got)
	}
}

// Deleted for good on Gmail while its history expired: the rest of the
// conversation is still there, so only fetching it again tells.
func TestSync_ExpiredHistoryDropsDeletedMessages(t *testing.T) {
	w := newWorld(t)
	w.fake.Deliver(msg("a1", "a", 0, "INBOX"), msg("a2", "a", 1, "INBOX"))
	w.sync(t)
	w.fake.Delete("a1")
	w.fake.ExpireHistory()

	w.sync(t)

	if w.local(t, "a1") != nil || w.local(t, "a2") == nil {
		t.Errorf("a1 = %v, a2 = %v; want only a2", w.local(t, "a1"), w.local(t, "a2"))
	}
}
