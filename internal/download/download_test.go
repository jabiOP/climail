package download_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"

	"github.com/jabiOP/climail/internal/download"
	"github.com/jabiOP/climail/internal/model"
)

func TestSave_NeverOverwrites(t *testing.T) {
	dir := t.TempDir()

	a, _ := download.Save(dir, "report.pdf", []byte("1"))
	b, _ := download.Save(dir, "report.pdf", []byte("2"))

	if filepath.Base(a) != "report.pdf" || filepath.Base(b) != "report (1).pdf" {
		t.Errorf("paths %s, %s", a, b)
	}
	if data, _ := os.ReadFile(a); string(data) != "1" {
		t.Errorf("first file overwritten: %q", data)
	}
}

func TestSave_NameCannotLeaveDir(t *testing.T) {
	dir := t.TempDir()

	for _, name := range []string{"../../evil.sh", "/etc/passwd", "", ".."} {
		path, err := download.Save(dir, name, []byte("x"))
		if err != nil || filepath.Dir(path) != dir {
			t.Errorf("Save(%q) = %s, %v", name, path, err)
		}
	}
}

func TestAll(t *testing.T) {
	dir := t.TempDir()
	fetch := func(_ context.Context, id string, i int) ([]byte, error) {
		if id == "bad" {
			return nil, errors.New("offline")
		}
		return []byte(id), nil
	}
	refs := []model.AttachmentRef{{MessageID: "m1", Attachment: model.Attachment{Filename: "a.txt"}},
		{MessageID: "bad", Attachment: model.Attachment{Filename: "b.txt"}}}

	paths, err := download.All(context.Background(), fetch, refs, dir)

	if err == nil || len(paths) != 1 {
		t.Errorf("paths %v, err %v", paths, err)
	}
	if diff := cmp.Diff([]string{filepath.Join(dir, "a.txt")}, paths); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

// A draft names its files on "Attach:" lines: a line break in a name would
// add a header (Bcc…) to a forward.
func TestSave_NameIsOneOrdinaryLine(t *testing.T) {
	dir := t.TempDir()

	for name, want := range map[string]string{
		"a.pdf\nBcc: eve@x.com": "a.pdfBcc: eve@x.com",
		" report.pdf ":          "report.pdf",
		"a\x1b[2Jb\u202e.txt":   "a[2Jb.txt",
		" \n ":                  "attachment",
	} {
		path, err := download.Save(dir, name, []byte("x"))
		if err != nil || filepath.Base(path) != want {
			t.Errorf("Save(%q) = %q, %v; want %q", name, path, err, want)
		}
	}
}

func TestSave_ShortensNamesTheDiskWontTake(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("é", 200) + ".pdf"

	for range 2 {
		path, err := download.Save(dir, long, []byte("x"))
		if err != nil || filepath.Ext(path) != ".pdf" || !utf8.ValidString(path) {
			t.Errorf("Save = %q, %v", path, err)
		}
	}
}

func TestPrune_RemovesOnlyWhatIsOld(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for name, age := range map[string]time.Duration{
		"old.pdf": 40, "new.pdf": 1, "forward-1/a.pdf": 40, "forward-2/a.pdf": 40, "forward-2/edited.docx": 1,
	} {
		path := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(path), 0o700)
		os.WriteFile(path, nil, 0o600)
		os.Chtimes(path, now, now.Add(-age*24*time.Hour))
	}
	for _, d := range []string{"forward-1", "forward-2"} {
		os.Chtimes(filepath.Join(dir, d), now, now.AddDate(0, 0, -40))
	}

	if err := download.Prune(dir, now.AddDate(0, 0, -30)); err != nil {
		t.Fatal(err)
	}

	entries, _ := os.ReadDir(dir)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if diff := cmp.Diff([]string{"forward-2", "new.pdf"}, left); diff != "" {
		t.Error(diff)
	}
	if err := download.Prune(filepath.Join(dir, "none"), now); err != nil {
		t.Errorf("no folder yet: %v", err)
	}
}
