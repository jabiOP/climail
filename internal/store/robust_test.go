package store_test

import (
	"testing"
	"time"

	"github.com/jabiOP/climail/internal/model"
	"github.com/jabiOP/climail/internal/store"
)

func TestDeleteAccount_ForgetsItsLogAndAddresses(t *testing.T) {
	s := openStore(t)
	s.EnsureAccount(ctx, acct)
	s.AddLog(ctx, store.LogEntry{Time: time.Unix(1, 0), Kind: store.LogError, Account: acct, Message: "“Secret”: refused"})
	s.ReplaceSendAs(ctx, acct, []model.SendAs{{Email: acct, Signature: "me"}})

	if err := s.DeleteAccount(ctx, acct); err != nil {
		t.Fatal(err)
	}

	if logs, _ := s.Logs(ctx, "", 10); len(logs) != 0 {
		t.Errorf("log still has %v", logs)
	}
	if as, _ := s.SendAs(ctx, acct); len(as) != 0 {
		t.Errorf("addresses still has %v", as)
	}
}

func TestKeepThreads_NoneKeepsNothing(t *testing.T) {
	s := openStore(t)
	put(t, s, msg("a1", "a", 0, "INBOX"))

	s.KeepThreads(ctx, acct, nil)

	if ids := threadIDs(t, s, store.View{}); len(ids) != 0 {
		t.Errorf("still has %v", ids)
	}
}
