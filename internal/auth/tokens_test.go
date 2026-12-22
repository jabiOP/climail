package auth_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/oauth2"

	"github.com/jabiOP/climail/internal/auth"
)

func TestFileStoreRoundTripAndPermissions(t *testing.T) {
	fs := auth.FileStore{Path: filepath.Join(t.TempDir(), "sub", "token.json")}
	if _, err := fs.Load("a"); !errors.Is(err, auth.ErrNoToken) {
		t.Fatalf("Load before Save: %v, want ErrNoToken", err)
	}

	if err := fs.Save("a", &oauth2.Token{AccessToken: "x", RefreshToken: "r"}); err != nil {
		t.Fatal(err)
	}

	tok, err := fs.Load("a")
	if err != nil || tok.RefreshToken != "r" {
		t.Errorf("Load = %+v, %v", tok, err)
	}
	info, _ := os.Stat(fs.Path)
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("token file mode = %o, want 600", perm)
	}
	fs.Delete("a")
	if _, err := fs.Load("a"); !errors.Is(err, auth.ErrNoToken) {
		t.Errorf("Load after Delete: %v", err)
	}
}

type brokenStore struct{}

func (brokenStore) Load(string) (*oauth2.Token, error) { return nil, errors.New("no keyring") }
func (brokenStore) Save(string, *oauth2.Token) error   { return errors.New("no keyring") }
func (brokenStore) Delete(string) error                { return nil }

func TestFallbackStoreUsesFileWhenKeyringFails(t *testing.T) {
	file := auth.FileStore{Path: filepath.Join(t.TempDir(), "token.json")}
	s := auth.FallbackStore{Primary: brokenStore{}, Secondary: file}

	if err := s.Save("a", &oauth2.Token{AccessToken: "x"}); err != nil {
		t.Fatal(err)
	}

	if tok, err := s.Load("a"); err != nil || tok.AccessToken != "x" {
		t.Errorf("Load = %+v, %v", tok, err)
	}
}

type unreachableStore struct{ brokenStore }

func (unreachableStore) Delete(string) error { return errors.New("no keyring") }

// On a machine without a keyring, the file is all there is: logging out works.
func TestFallbackStore_DeletesFromTheFileWithoutAKeyring(t *testing.T) {
	file := auth.FileStore{Path: filepath.Join(t.TempDir(), "token.json")}
	s := auth.FallbackStore{Primary: unreachableStore{}, Secondary: file}
	s.Save("a", &oauth2.Token{AccessToken: "x"})

	if err := s.Delete("a"); err != nil {
		t.Errorf("Delete: %v", err)
	}

	if _, err := file.Load("a"); !errors.Is(err, auth.ErrNoToken) {
		t.Errorf("Load after Delete: %v", err)
	}
	if err := s.Delete("a"); err == nil {
		t.Error("a token only the keyring could hold isn't deleted: want an error")
	}
}
