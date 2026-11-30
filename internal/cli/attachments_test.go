package cli_test

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jabiOP/climail/internal/model"
)

func withFiles(m model.Message, names ...string) model.Message {
	for _, n := range names {
		m.Attachments = append(m.Attachments, model.Attachment{Filename: n, Size: 2000})
	}
	return m
}

func TestForwardAndReply_SendTheOriginalsPicturesInline(t *testing.T) {
	for _, cmd := range []string{"forward", "reply"} {
		h := newHarness(t, work)
		m := withFiles(msg("a1", "a", "Report", 30, "INBOX"), "logo.png", "report.pdf")
		m.Attachments[0].ContentID, m.HTML = "ii_1", `<p>See <img src="cid:ii_1"></p>`
		h.gmail[work].Deliver(m)
		h.edit = func(old string) string {
			return strings.Replace(strings.Replace(old, "To: \n", "To: bob@example.com\n", 1), "\n\n", "\n\nSee below", 1)
		}
		h.stdin = "y\n"

		h.mustRun(cmd, "a")

		raw := h.sentText(work)
		if !strings.Contains(raw, "Content-Id: <ii_1>") || strings.Contains(raw, "attachment; filename=logo.png") {
			t.Errorf("%s: sent:\n%s", cmd, raw)
		}
		if want := cmd == "forward"; strings.Contains(raw, "attachment; filename=report.pdf") != want {
			t.Errorf("%s: report.pdf attached: want %v", cmd, want)
		}
	}
}

func TestForwardAll_SendsTheWholeConversation(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(withFiles(msg("a1", "a", "Report", 60, "INBOX"), "first.pdf"),
		withFiles(msg("a2", "a", "Re: Report", 30, "INBOX"), "second.pdf"))
	h.edit = func(old string) string { return strings.Replace(old, "To: \n", "To: bob@example.com\n", 1) }
	h.stdin = "y\n"

	h.mustRun("forward", "a", "--all")

	raw := h.sentText(work)
	for _, want := range []string{"Subject: Fwd: Report", "body a1", "body a2", "filename=first.pdf", "filename=second.pdf"} {
		if !strings.Contains(raw, want) {
			t.Errorf("sent mail lacks %q:\n%s", want, raw)
		}
	}
	if i, j := strings.Index(raw, "body a1"), strings.Index(raw, "body a2"); j < i {
		t.Error("not oldest first")
	}
}

func TestViewHTML_ShowsInlinePictures(t *testing.T) {
	h := newHarness(t, work)
	m := withFiles(msg("a1", "a", "Report", 30, "INBOX"), "logo.png")
	m.Attachments[0].ContentID, m.Attachments[0].MimeType, m.HTML = "ii_1", "image/png", `<p>See <img src="cid:ii_1"></p>`
	h.gmail[work].Deliver(m)

	path, err := h.app.ViewHTML(context.Background(), work, "a1")
	if err != nil {
		t.Fatal(err)
	}

	page, _ := os.ReadFile(path)
	want := `<img src="data:image/png;base64,` + base64.StdEncoding.EncodeToString([]byte("contents of logo.png")) + `">`
	if !strings.Contains(string(page), want) {
		t.Errorf("page:\n%s", page)
	}
}

func TestAttachments_List(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(withFiles(msg("a1", "a", "Docs", 30, "INBOX"), "a.pdf", "b.png"))

	out := h.mustRun("attachments", "a")

	if out != "1\ta.pdf\t2 KB\tAlice\n2\tb.png\t2 KB\tAlice\n" {
		t.Errorf("got %q", out)
	}
}

func TestDownload_ChosenOnesIntoFolder(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(withFiles(msg("a1", "a", "Docs", 30, "INBOX"), "a.pdf", "b.png"))
	h.gmail[work].SetAttachmentData("a1", 1, []byte("PNG"))
	h.mustRun("sync")
	dir := t.TempDir()

	out := h.mustRun("download", "a", "2", "-o", dir)

	if out != filepath.Join(dir, "b.png")+"\n" {
		t.Errorf("got %q", out)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "b.png")); string(data) != "PNG" {
		t.Errorf("saved %q", data)
	}
	if _, _, code := h.run("download", "a", "3", "-o", dir); code != 2 {
		t.Errorf("attachment 3 of 2: exit %d", code)
	}
}

func TestForward_SendsAttachmentsAlong(t *testing.T) {
	h := newHarness(t, work)
	h.gmail[work].Deliver(withFiles(msg("a1", "a", "Report", 30, "INBOX"), "report.pdf"))
	h.edit = func(old string) string { return strings.Replace(old, "To: ", "To: bob@example.com", 1) }
	h.stdin = "y\n"

	_, errOut, _ := h.run("forward", "a")

	if !strings.Contains(errOut, "“Fwd: Report” to bob (1 attached)") {
		t.Errorf("stderr %q", errOut)
	}
	if raw := h.sentText(work); !strings.Contains(raw, "filename=report.pdf") {
		t.Errorf("sent:\n%s", raw)
	}
}
