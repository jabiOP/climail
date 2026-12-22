package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/jabiOP/climail/internal/auth"
)

type memTokens map[string]*oauth2.Token

func (m memTokens) Load(a string) (*oauth2.Token, error) { return m[a], nil }
func (m memTokens) Save(a string, t *oauth2.Token) error { m[a] = t; return nil }
func (m memTokens) Delete(a string) error                { delete(m, a); return nil }

func refresh(t *testing.T, google http.HandlerFunc) error {
	t.Helper()
	srv := httptest.NewServer(google)
	t.Cleanup(srv.Close)
	cfg := &oauth2.Config{ClientID: "id", Endpoint: oauth2.Endpoint{TokenURL: srv.URL}}
	tokens := memTokens{"me@x.com": {AccessToken: "old", RefreshToken: "r", Expiry: time.Now().Add(-time.Hour)}}
	hc, err := auth.HTTPClient(context.Background(), cfg, tokens, "me@x.com")
	if err != nil {
		t.Fatal(err)
	}
	_, err = hc.Get(srv.URL)
	return err
}

func TestLoginExpired(t *testing.T) {
	err := refresh(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`))
	})

	if !auth.LoginExpired(err) {
		t.Errorf("a refused refresh token isn't recognised: %v", err)
	}
	if auth.LoginExpired(errors.New("offline")) || auth.LoginExpired(nil) {
		t.Error("other errors aren't an expired login")
	}
}

// Google's token server not answering must not hang the sync for ever.
func TestHTTPClient_RefreshTimesOut(t *testing.T) {
	old := auth.TokenTimeout
	auth.TokenTimeout = 50 * time.Millisecond
	t.Cleanup(func() { auth.TokenTimeout = old })
	done := make(chan error, 1)
	go func() {
		done <- refresh(t, func(_ http.ResponseWriter, r *http.Request) {
			r.ParseForm() // so the server notices the client leaving
			<-r.Context().Done()
		})
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Error("want a timeout")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the refresh hangs")
	}
}
