package service_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/jabiOP/climail/internal/compose"
	"github.com/jabiOP/climail/internal/model"
	"github.com/jabiOP/climail/internal/service"
	"github.com/jabiOP/climail/internal/store"
)

const acct = "me@example.com"

var ctx = context.Background()

func setup(t *testing.T, msgs ...model.Message) (*service.Service, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.EnsureAccount(ctx, acct)
	if err := st.UpsertMessages(ctx, msgs); err != nil {
		t.Fatal(err)
	}
	return service.New(st), st
}

func msg(id, th string, minutes int, labels ...string) model.Message {
	return model.Message{Account: acct, ID: id, ThreadID: th, Labels: labels,
		Date: time.Date(2026, 11, 20, 9, minutes, 0, 0, time.UTC)}
}

func thread(t *testing.T, svc *service.Service, id string) model.Thread {
	t.Helper()
	th, err := svc.Thread(ctx, acct, id, model.AllMail)
	if err != nil {
		t.Fatal(err)
	}
	return th
}

func labels(t *testing.T, st *store.Store, id string) []string {
	t.Helper()
	m, err := st.Message(ctx, acct, id)
	if err != nil {
		t.Fatal(err)
	}
	return m.Labels
}

func TestApply_ChangesEveryMessage(t *testing.T) {
	svc, st := setup(t, msg("a1", "a", 0, "INBOX", "UNREAD"), msg("a2", "a", 1, "INBOX", "UNREAD"))

	if _, err := svc.Apply(ctx, []model.Thread{thread(t, svc, "a")}, service.Archive); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"a1", "a2"} {
		if diff := cmp.Diff([]string{"UNREAD"}, labels(t, st, id)); diff != "" {
			t.Errorf("%s mismatch (-want +got):\n%s", id, diff)
		}
	}
}

func TestApply_StarMarksOnlyLatestMessage(t *testing.T) {
	svc, st := setup(t, msg("a1", "a", 0, "INBOX"), msg("a2", "a", 1, "INBOX"))

	svc.Apply(ctx, []model.Thread{thread(t, svc, "a")}, service.Star)

	if labels(t, st, "a1")[0] != "INBOX" || len(labels(t, st, "a1")) != 1 {
		t.Errorf("a1 = %v, want unstarred", labels(t, st, "a1"))
	}
	if diff := cmp.Diff([]string{"INBOX", "STARRED"}, labels(t, st, "a2")); diff != "" {
		t.Errorf("a2 mismatch (-want +got):\n%s", diff)
	}
}

func TestUndo_RestoresExactly(t *testing.T) {
	svc, st := setup(t, msg("a1", "a", 0, "INBOX", "UNREAD"), msg("a2", "a", 1, "INBOX"))
	undo, _ := svc.Apply(ctx, []model.Thread{thread(t, svc, "a")}, service.Trash)

	if err := svc.Undo(ctx, undo); err != nil {
		t.Fatal(err)
	}

	if diff := cmp.Diff([]string{"INBOX", "UNREAD"}, labels(t, st, "a1")); diff != "" {
		t.Errorf("a1 mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"INBOX"}, labels(t, st, "a2")); diff != "" {
		t.Errorf("a2 mismatch (-want +got):\n%s", diff)
	}
	if n, _ := st.PendingCount(ctx, acct); n != 0 {
		t.Errorf("pending = %d, want undo before sync to leave nothing to send", n)
	}
}

func TestApply_NothingToChangeIsEmptyUndo(t *testing.T) {
	svc, _ := setup(t, msg("a1", "a", 0, "SENT"))

	undo, err := svc.Apply(ctx, []model.Thread{thread(t, svc, "a")}, service.Archive)

	if err != nil || !undo.Empty() {
		t.Errorf("undo = %+v, err = %v; want empty", undo, err)
	}
}

func TestMailboxes_SystemFirstThenNestedUserLabels(t *testing.T) {
	svc, st := setup(t, msg("a1", "a", 0, "INBOX", "UNREAD", "Label_2"), msg("b1", "b", 1, "SENT", "UNREAD"))
	st.ReplaceLabels(ctx, acct, []model.Label{
		{ID: "INBOX", Name: "INBOX", System: true}, {ID: "CATEGORY_SOCIAL", Name: "CATEGORY_SOCIAL", System: true},
		{ID: "Label_2", Name: "work/Clients", Color: "#ff0000"}, {ID: "Label_1", Name: "Work"}, {ID: "Label_3", Name: "Bills"},
	})

	got, err := svc.Mailboxes(ctx, acct)

	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, b := range got {
		names = append(names, b.Name)
	}
	want := []string{"Inbox", "Starred", "Sent", "Drafts", "All Mail", "Spam", "Trash", "Bills", "Work", "Clients"}
	if diff := cmp.Diff(want, names); diff != "" {
		t.Errorf("names mismatch (-want +got):\n%s", diff)
	}
	if got[0].Unread != 1 || got[2].Unread != 0 {
		t.Errorf("Inbox unread = %d, Sent unread = %d; want 1 and no count", got[0].Unread, got[2].Unread)
	}
	clients := got[9]
	if clients.Depth != 1 || clients.Unread != 1 || clients.Color != "#ff0000" || clients.Path != "work/Clients" {
		t.Errorf("Clients = %+v", clients)
	}
}

func TestResolveLabel(t *testing.T) {
	svc, st := setup(t)
	st.ReplaceLabels(ctx, acct, []model.Label{{ID: "Label_2", Name: "Work/Clients"}})

	for in, want := range map[string]string{"inbox": "INBOX", "all mail": model.AllMail, "work/clients": "Label_2", "Label_2": "Label_2"} {
		got, err := svc.ResolveLabel(ctx, acct, in)
		if err != nil || got.ID != want {
			t.Errorf("ResolveLabel(%q) = %q, %v; want %q", in, got.ID, err, want)
		}
	}
	if _, err := svc.ResolveLabel(ctx, acct, "nope"); err == nil {
		t.Error("unknown label: want an error")
	}
}

func TestSend_QueuesAndCountsAsPending(t *testing.T) {
	svc, _ := setup(t)

	err := svc.Send(ctx, compose.Draft{Account: acct, To: "bob@x.com", Subject: "Hi", Body: "x\n"}, time.Now())

	if err != nil {
		t.Fatal(err)
	}
	st, _ := svc.Status(ctx, acct)
	out, _ := svc.Outbox(ctx, acct)
	if st.Pending != 1 || len(out) != 1 || out[0].Summary != "“Hi” to bob" {
		t.Errorf("status %+v, outbox %+v", st, out)
	}
}

func TestSend_RefusesInvalidDraft(t *testing.T) {
	svc, _ := setup(t)

	if err := svc.Send(ctx, compose.Draft{Account: acct, Subject: "Hi"}, time.Now()); err == nil {
		t.Error("want an error for a draft without recipients")
	}
}

func TestContacts_MatchEveryWordOfTheQuery(t *testing.T) {
	m1, m2 := msg("a1", "a", 0, "INBOX"), msg("b1", "b", 1, "INBOX")
	m1.From = model.Address{Name: "Maya Chen", Email: "maya@work.example"}
	m2.From = model.Address{Name: "Maya Lee", Email: "mlee@home.example"}
	svc, _ := setup(t, m1, m2)

	got, err := svc.Contacts(ctx, acct, "maya WORK")

	if err != nil || len(got) != 1 || got[0].Email != "maya@work.example" {
		t.Errorf("Contacts = %v, %v", got, err)
	}
	if all, _ := svc.Contacts(ctx, acct, ""); len(all) != 2 {
		t.Errorf("no query: %v", all)
	}
}

func TestPrepare_ResolvesNamesThenChecks(t *testing.T) {
	m := msg("a1", "a", 0, "INBOX")
	m.From = model.Address{Name: "Maya Chen", Email: "maya@work.example"}
	svc, _ := setup(t, m)

	d, err := svc.Prepare(ctx, compose.Draft{Account: acct, To: "maya"})
	if err != nil || d.To != "Maya Chen <maya@work.example>" {
		t.Errorf("Prepare = %q, %v", d.To, err)
	}
	if _, err := svc.Prepare(ctx, compose.Draft{Account: acct}); err == nil {
		t.Error("no recipients: want an error")
	}
}

func TestPrepare_FromTakesAnAccountOrItsStart(t *testing.T) {
	svc, st := setup(t)
	st.EnsureAccount(ctx, "me@other.example")

	d, err := svc.Prepare(ctx, compose.Draft{Account: acct, From: "me@o", To: "b@x.com"})
	if err != nil || d.Account != "me@other.example" || d.From != "" {
		t.Errorf("From me@o: %q %q, %v", d.Account, d.From, err)
	}
	for _, from := range []string{"me@", "nobody@x.com"} {
		if _, err := svc.Prepare(ctx, compose.Draft{Account: acct, From: from, To: "b@x.com"}); err == nil {
			t.Errorf("From %q: want an error", from)
		}
	}
	if err := svc.SaveDraft(ctx, compose.Draft{Account: acct, From: "nobody"}, time.Now()); err == nil {
		t.Error("draft saved in no account: want an error")
	}
}

func TestPrepare_FromAnAddressAnAccountSendsAs(t *testing.T) {
	svc, st := setup(t)
	st.EnsureAccount(ctx, "me@other.example")
	st.ReplaceSendAs(ctx, "me@other.example", []model.SendAs{{Email: "me@other.example"}, {Email: "boss@domain.com", Default: true}})

	d, err := svc.Prepare(ctx, compose.Draft{Account: acct, From: "Boss@domain.com", To: "b@x.com"})
	if err != nil || d.Account != "me@other.example" || d.From != "boss@domain.com" {
		t.Errorf("From an alias: %q %q, %v", d.Account, d.From, err)
	}
	if got := svc.SendAs(ctx, "me@other.example"); !slices.Equal(got, []string{"boss@domain.com", "me@other.example"}) {
		t.Errorf("SendAs = %v, want the default first", got)
	}
	if got := svc.DefaultFrom(ctx, "me@other.example"); got != "boss@domain.com" {
		t.Errorf("DefaultFrom = %q", got)
	}
	reply := compose.Draft{Account: acct, From: "boss@domain.com", To: "b@x.com", ThreadID: "t1"}
	if _, err := svc.Prepare(ctx, reply); err == nil || !strings.Contains(err.Error(), acct) {
		t.Errorf("a reply from another account's address: %v, want an error naming %s", err, acct)
	}
}

func TestSaveDraft_QueuesItWithNamesResolvedWhereTheyCanBe(t *testing.T) {
	m := msg("a1", "a", 0, "INBOX")
	m.From = model.Address{Name: "Maya Chen", Email: "maya@work.example"}
	svc, st := setup(t, m, msg("d1", "d", 0, model.Draft))

	if err := svc.SaveDraft(ctx, compose.Draft{Account: acct, To: "maya, zed", Subject: "Plan", DraftID: "d1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Message(ctx, acct, "d1"); err != store.ErrNotFound {
		t.Errorf("the draft replaced is still cached: %v", err)
	}

	out, _ := st.Outgoing(ctx, acct)
	if len(out) != 1 || !out[0].Save || out[0].Draft != "d1" || !strings.Contains(string(out[0].Raw), "To: Maya Chen <maya@work.example>, zed\r\n") {
		t.Errorf("queued %+v", out)
	}
}

func TestSend_ContinuedDraftLeavesDraftsAtOnce(t *testing.T) {
	svc, st := setup(t, msg("d1", "a", 0, model.Draft))

	if err := svc.Send(ctx, compose.Draft{Account: acct, To: "b@x.com", DraftID: "d1"}, time.Now()); err != nil {
		t.Fatal(err)
	}

	if _, err := st.Message(ctx, acct, "d1"); err != store.ErrNotFound {
		t.Errorf("draft still cached: %v", err)
	}
	if out, _ := st.Outgoing(ctx, acct); len(out) != 1 || out[0].Draft != "d1" || out[0].Save {
		t.Errorf("queued %+v", out)
	}
}

func other(m model.Message) model.Message {
	m.Account = "me@other.example"
	return m
}

func TestAllAccounts_ThreadsMergedNewestFirst(t *testing.T) {
	svc, st := setup(t, msg("a1", "a", 0, "INBOX"), other(msg("b1", "b", 1, "INBOX")), msg("c1", "c", 2, "INBOX"),
		other(msg("d1", "d", 3, "SENT")))
	st.EnsureAccount(ctx, acct)
	st.EnsureAccount(ctx, "me@other.example")

	threads, err := svc.Threads(ctx, service.AllAccounts, store.View{Label: model.Inbox}, 2, 0)
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, th := range threads {
		got = append(got, th.Account+"/"+th.ID)
	}
	if diff := cmp.Diff([]string{acct + "/c", "me@other.example/b"}, got); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestAllAccounts_MailboxesAndStatusAddUp(t *testing.T) {
	svc, st := setup(t, msg("a1", "a", 0, "INBOX", "UNREAD"), other(msg("b1", "b", 1, "INBOX", "UNREAD")),
		other(msg("u1", "u", 1, "Label_1", "UNREAD")))
	st.EnsureAccount(ctx, acct)
	st.EnsureAccount(ctx, "me@other.example")
	st.ReplaceLabels(ctx, "me@other.example", []model.Label{{ID: "Label_1", Name: "Travel"}})
	st.SetLastSync(ctx, acct, time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
	st.SetLastSync(ctx, "me@other.example", time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC))

	boxes, err := svc.Mailboxes(ctx, service.AllAccounts)
	if err != nil {
		t.Fatal(err)
	}
	if boxes[0].ID != model.Inbox || boxes[0].Unread != 2 {
		t.Errorf("Inbox = %+v, want 2 unread", boxes[0])
	}
	for _, b := range boxes {
		if b.Name == "Travel" {
			t.Errorf("an account's own label is listed for all accounts")
		}
	}
	status, err := svc.Status(ctx, service.AllAccounts)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC); !status.LastSync.Equal(want) {
		t.Errorf("LastSync = %v, want the oldest, %v", status.LastSync, want)
	}
}

func TestApply_ThreadsOfSeveralAccounts(t *testing.T) {
	svc, st := setup(t, msg("a1", "a", 0, "INBOX"), other(msg("b1", "b", 1, "INBOX")))
	st.EnsureAccount(ctx, acct)
	st.EnsureAccount(ctx, "me@other.example")
	threads, _ := svc.Threads(ctx, service.AllAccounts, store.View{Label: model.Inbox}, 10, 0)

	undo, err := svc.Apply(ctx, threads, service.Archive)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := st.Message(ctx, "me@other.example", "b1")
	if len(labels(t, st, "a1")) != 0 || len(b.Labels) != 0 {
		t.Fatalf("a1 %v, b1 %v: want both archived", labels(t, st, "a1"), b.Labels)
	}
	if err := svc.Undo(ctx, undo); err != nil {
		t.Fatal(err)
	}
	b, _ = st.Message(ctx, "me@other.example", "b1")
	if !slices.Equal(labels(t, st, "a1"), []string{"INBOX"}) || !slices.Equal(b.Labels, []string{"INBOX"}) {
		t.Errorf("after undo: a1 %v, b1 %v", labels(t, st, "a1"), b.Labels)
	}
}

func TestSigned_AddsTheSendersGmailSignature(t *testing.T) {
	svc, st := setup(t)
	st.ReplaceSendAs(ctx, acct, []model.SendAs{
		{Email: acct, Default: true, Signature: "<div>Ana Gil<br><b>Acme</b></div>"},
		{Email: "boss@domain.com", Signature: "<div>The Boss</div>"},
		{Email: "quiet@domain.com"},
	})

	for _, tc := range []struct{ from, want string }{
		{"", "\n\n-- \nAna Gil\n**Acme**\n"},
		{"Boss@domain.com", "\n\n-- \nThe Boss\n"},
		{"quiet@domain.com", "\n"},
	} {
		if d := svc.Signed(ctx, compose.Draft{Account: acct, From: tc.from, Body: "\n"}); d.Body != tc.want {
			t.Errorf("from %q: body = %q, want %q", tc.from, d.Body, tc.want)
		}
	}
}

// Like one account's list: by the newest message in the mailbox, not by a
// newer one of the conversation that isn't in it.
func TestThreads_AllAccountsSortsByWhatTheMailboxHolds(t *testing.T) {
	svc, st := setup(t, msg("a1", "a", 0, "INBOX"), msg("a2", "a", 30, "SENT"), other(msg("b1", "b", 10, "INBOX")))
	st.EnsureAccount(ctx, "me@other.example")

	threads, err := svc.Threads(ctx, service.AllAccounts, store.View{Label: model.Inbox}, 10, 0)

	if err != nil || len(threads) != 2 || threads[0].ID != "b" {
		t.Errorf("threads %+v, %v; want b first", threads, err)
	}
}

func TestUnread_AnyMailbox(t *testing.T) {
	svc, st := setup(t, msg("a1", "a", 0, "STARRED", "UNREAD"), other(msg("b1", "b", 1, "STARRED", "UNREAD")))
	st.EnsureAccount(ctx, "me@other.example")

	if n, err := svc.Unread(ctx, service.AllAccounts, model.Starred); n != 2 || err != nil {
		t.Errorf("all accounts: %d, %v; want 2", n, err)
	}
	if n, err := svc.Unread(ctx, acct, model.Starred); n != 1 || err != nil {
		t.Errorf("one account: %d, %v; want 1", n, err)
	}
}

func TestPrepare_FromAnAddressSeveralAccountsHave(t *testing.T) {
	svc, st := setup(t)
	st.EnsureAccount(ctx, "me@other.example")
	alias := model.SendAs{Email: "team@example.com"}
	st.ReplaceSendAs(ctx, acct, []model.SendAs{{Email: acct}, alias})
	st.ReplaceSendAs(ctx, "me@other.example", []model.SendAs{{Email: "me@other.example"}, alias})

	for _, from := range []string{"team@example.com", "team"} {
		d, err := svc.Prepare(ctx, compose.Draft{Account: "me@other.example", ThreadID: "t", From: from, To: "bob@example.com", Body: "x"})
		if err != nil || d.Account != "me@other.example" || d.From != "team@example.com" {
			t.Errorf("From %q: account %q, from %q, %v; want the draft's own account", from, d.Account, d.From, err)
		}
	}
}

func TestSendNow_AlreadySent(t *testing.T) {
	svc, st := setup(t)
	u, err := svc.SendAfter(ctx, compose.Draft{Account: acct, To: "bob@example.com", Body: "x"}, time.Now(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := st.Outgoing(ctx, acct)
	st.DeleteSend(ctx, acct, out[0].ID)

	if waiting, err := svc.SendNow(ctx, u); waiting || err != nil {
		t.Errorf("SendNow = %v, %v, want nothing to do", waiting, err)
	}
}
