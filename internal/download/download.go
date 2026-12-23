// Package download saves attachments to disk.
package download

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jabiOP/climail/internal/model"
)

// Fetch gets the data of a message's index-th attachment from Gmail.
type Fetch func(ctx context.Context, messageID string, index int) ([]byte, error)

// All downloads attachments into dir and returns the paths they were saved at.
func All(ctx context.Context, fetch Fetch, refs []model.AttachmentRef, dir string) ([]string, error) {
	var paths []string
	for _, r := range refs {
		data, err := fetch(ctx, r.MessageID, r.Index)
		if err != nil {
			return paths, fmt.Errorf("download %s: %w", r.Filename, err)
		}
		path, err := Save(dir, r.Filename, data)
		if err != nil {
			return paths, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

// Save writes data into dir as name, private to the user, never overwriting:
// a second "report.pdf" becomes "report (1).pdf". The name can't leave dir.
// On macOS the file is marked as downloaded (see quarantine).
func Save(dir, name string, data []byte) (string, error) {
	name = fileName(name)
	if err := os.MkdirAll(ExpandHome(dir), 0o700); err != nil {
		return "", err
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if ext == name || len(ext) > 20 { // ".bashrc", or a dot in a sentence: no extension
		stem, ext = name, ""
	}
	for len(stem)+len(ext) > maxName {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	for i := 0; ; i++ {
		candidate := stem + ext
		if i > 0 {
			candidate = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		path := filepath.Join(ExpandHome(dir), candidate)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = quarantine(path)
		}
		return path, err
	}
}

// maxName leaves room for " (12)" in the 255 bytes a file name can have.
const maxName = 240

// fileName makes a name from mail one a file can have in any folder: a
// single line (a forward lists its files in the draft's headers), without
// what could hide its extension or leave the folder.
func fileName(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case r == '/' || r == '\\':
			return '_'
		case unicode.IsControl(r), r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069: // text direction
			return -1
		}
		return r
	}, name)
	if name = strings.TrimSpace(name); name == "" || name == "." || name == ".." {
		return "attachment"
	}
	return name
}

// ExpandHome turns a leading "~/" into the home folder.
func ExpandHome(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return path
}

// Prune removes the files and folders in dir that nothing changed since
// before; a missing dir is fine. A file edited after it was opened counts from
// that edit.
func Prune(dir string, before time.Time) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	for _, e := range entries {
		path, recent := filepath.Join(dir, e.Name()), false
		werr := filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err == nil && !info.ModTime().Before(before) {
				recent = true
				return fs.SkipAll
			}
			return err
		})
		if werr == nil && !recent {
			werr = os.RemoveAll(path)
		}
		err = errors.Join(err, werr)
	}
	return err
}
