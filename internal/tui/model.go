// Package tui is the Bubble Tea interface: mailboxes, a conversation list and
// a reader, side by side on wide terminals and one at a time on narrow ones.
// Update never blocks: anything touching the store runs in a tea.Cmd and
// reports back with a message.
package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/jabiOP/climail/internal/auth"
	"github.com/jabiOP/climail/internal/compose"
	"github.com/jabiOP/climail/internal/model"
	"github.com/jabiOP/climail/internal/service"
	"github.com/jabiOP/climail/internal/store"
)

// Deps are the TUI's connections to the rest of the app.
type Deps struct {
	Service *service.Service
	// Sync syncs every account, telling progress how a first sync's download
	// goes; nil disables syncing (tests).
	Sync func(ctx context.Context, progress func(account string, done, total int)) error
	// Flush, on quitting, sends an account's mail still waiting; nil: it goes with the next sync.
	Flush        func(ctx context.Context, account string)
	Now          func() time.Time
	SyncInterval time.Duration                         // 0 disables periodic sync (tests)
	SendDelay    time.Duration                         // mail is held this long after y, for u to take it back
	OpenURL      func(string) error                    // opens a link in the browser; nil when there's none
	DraftDir     string                                // where drafts are written for the editor
	Editor       func(path string, line int) *exec.Cmd // line: where to start (0: the top)
	// Download saves attachments into dir and returns their paths; nil: no downloads.
	Download    func(ctx context.Context, account string, refs []model.AttachmentRef, dir string) ([]string, error)
	DownloadDir string // where D saves
	OpenDir     string // where attachments opened or forwarded are fetched to
	// ViewHTML writes a message's HTML as a page for the browser; nil: V does nothing.
	ViewHTML func(ctx context.Context, account, messageID string) (string, error)
	// Original is a message as sent, to reply to or forward with its
	// formatting: its HTML from Gmail, and the pictures it shows inline saved
	// into dir; nil, or Gmail unreachable: its text is quoted.
	Original func(ctx context.Context, account string, msg model.Message, dir string) (model.Message, []compose.Inline)
	// Search asks Gmail and returns matching conversation IDs, fetched into
	// the cache; nil: local search only.
	Search func(ctx context.Context, account, query string) ([]string, error)
	// AccountColors are the colors config.toml gives accounts (config.ColorHex values).
	AccountColors     map[string]string
	NoPreviewAtLaunch bool   // the reader stays empty until the cursor moves or a conversation opens
	HideSidebar       bool   // the mailboxes start hidden (b shows them)
	AccountAtLaunch   string // the account shown at launch; "": the first one
	AllAtLaunch       bool   // every account at once at launch
	Mouse             bool   // clicks and the wheel (config mouse)
	// SaveAccountColor writes a color chosen with C into config.toml; nil: not saved.
	SaveAccountColor func(account, color string) error
}

type pane int

const (
	paneSidebar pane = iota
	paneList
	paneReader
)

// wideWidth is the narrowest terminal that shows the panes side by side.
const wideWidth = 120

// pageSize is how many more conversations load when the list nears its end.
const pageSize = 100

type Model struct {
	deps          Deps
	ctx           context.Context
	width, height int
	focus         pane
	hideSidebar   bool // b: more room for the list and reader on wide screens
	noPreview     bool // at launch, or after esc in the list: the reader is empty until the cursor moves or a conversation opens

	accounts []string
	account  string                       // the account shown; with all, the one c writes from
	all      bool                         // every account at once
	others   map[string]int               // unread in each account's Inbox, for the sidebar
	boxes    []service.Mailbox            // the account's mailboxes (with all: the system ones, added up)
	boxesOf  map[string][]service.Mailbox // each account's mailboxes, for the labels the reader names
	box      service.Mailbox              // the mailbox shown
	side     int                          // sidebar cursor: index into sideRows()

	threads []model.Thread
	cursor  int // list selection
	offset  int // first list row shown
	limit   int // how many conversations to load
	loaded  bool
	loadSeq int // only the newest load is applied (search loads on every key)

	selected map[string]bool // x: the conversations acted on together, by threadKey

	readerID   string          // the conversation the reader shows, by threadKey
	scroll     int             // reader: first line shown
	expanded   map[string]bool // reader: message IDs shown in full
	leaving    string          // archived (trashed…) from the reader, by threadKey: once it's gone, the next one opens
	together   []string        // T: the conversations the reader shows on one page, by threadKey; nil: one
	showOnLoad string          // reading together: the conversation to make current after the next load
	pointedID  string          // tab, shift+tab: the message ▶ marks, when in the current conversation

	search    string              // the search shown ("" for a mailbox)
	searching bool                // typing a search
	found     map[string][]string // by account, the conversations Gmail found for the search, in its order; nil: local matches
	asking    bool                // waiting for Gmail's answer
	input     textinput.Model
	before    service.Mailbox // the mailbox to return to when the search is cleared

	status    service.Status
	syncing   bool // one at a time (startSync)
	syncAgain bool // something changed during the sync: sync again after it
	syncError string
	progress  progressMsg // how a first sync's download goes; total 0: none
	checkPend bool        // after a sync: retry soon if changes are still waiting (the daemon held the lock)
	retrying  bool        // a retryMsg is on its way
	message   string
	isError   bool
	sending   string      // the message once held mail goes ("From …: sending …"), replacing its "u to undo" one
	undos     []undoEntry // the changes u undoes, the newest last
	pending   string      // first key of a two-key command: "d" or "g"
	help      bool
	composing *composing            // a mail being written
	choosing  []model.AttachmentRef // A: which attachment to open
	links     []string              // U: the ▶ message's links, while the list of them shows
	linkAt    int                   // the link under the cursor
	linkNum   string                // the digits typed so far, going to a link by its number
	askDraft  *model.Message        // a draft whose formatting Markdown can't hold: edit it anyway?
	started   time.Time             // when the TUI opened: rejections since are announced
	rejected  int                   // changes and mail Gmail rejected since then
	log       []store.LogEntry      // L: shown while not nil
	colors    map[string]string     // each account's color, if chosen (config.ColorHex values)
	picking   string                // C: the colors key (colorKey) whose color is being chosen
	pickAt    int                   // the color under the cursor, in config.Colors
	pickCol   int                   // the grid column j/k keep to, through shorter rows
}

// --- messages ---

type loadedMsg struct {
	seq      int
	accounts []string
	account  string
	all      bool
	others   map[string]int
	boxes    []service.Mailbox
	boxesOf  map[string][]service.Mailbox
	threads  []model.Thread
	status   service.Status
	rejected int // log entries since the TUI started
	err      error
}

type syncDoneMsg struct{ err error }

// progressMsg is how far a sync has downloaded an account's conversations.
type progressMsg struct {
	account     string
	done, total int
	next        <-chan progressMsg // the ones after it
}
type tickMsg struct{}

// retryMsg retries a sync while local changes are still waiting.
type retryMsg struct{}

// pushRetry is how soon that is. Tests lower it.
var pushRetry = 3 * time.Second

type actionDoneMsg struct {
	undo   service.Undo
	record bool // offer it for undo
	page   page
	err    error
}

// page is where a change was made while reading together, so that undoing it
// puts the conversation back on the page.
type page struct {
	box    string   // the mailbox read
	ids    []string // the conversations on the page then
	thread string   // the one changed
}

// undoEntry is one change u can undo: label changes, or a mail held back
// (send), which undoing takes back to the editor.
type undoEntry struct {
	undo service.Undo
	page page
	send *heldMail
}

// undoneMsg reports an undo.
type undoneMsg struct {
	page page
	err  error
}

// maxUndos is how many changes u can undo, newest first.
const maxUndos = 50

type searchedMsg struct {
	query string
	ids   map[string][]string // by account
	err   error
}

type infoMsg struct {
	text  string
	isErr bool
}

func New(ctx context.Context, d Deps) Model {
	in := textinput.New()
	in.Prompt = "/ "
	in.Placeholder = "search all mail"
	in.Cursor.SetMode(cursor.CursorStatic)
	colors := map[string]string{}
	for a, c := range d.AccountColors {
		colors[a] = c
	}
	return Model{
		colors: colors, started: d.Now(), hideSidebar: d.HideSidebar, noPreview: d.NoPreviewAtLaunch,
		account: d.AccountAtLaunch, all: d.AllAtLaunch,
		deps: d, ctx: ctx, width: 80, height: 24, focus: paneList, limit: pageSize,
		box: service.Mailbox{ID: model.Inbox, Name: "Inbox"}, selected: map[string]bool{}, input: in,
		syncing: d.Sync != nil, // Init starts one
		loadSeq: 1,             // Init's load
	}
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(m.loadCmd(m.loadSeq), m.syncCmd(), m.tick(), tea.SetWindowTitle("climail"))
}

// --- commands (run off the UI goroutine) ---

// load reloads everything shown from the store.
func (m *Model) load() tea.Cmd {
	m.loadSeq++
	return m.loadCmd(m.loadSeq)
}

func (m Model) loadCmd(seq int) tea.Cmd {
	svc, ctx, started := m.deps.Service, m.ctx, m.started
	account, all, view, limit, found := m.account, m.all, store.View{Label: m.box.ID, Search: m.search}, m.limit, m.found
	return func() tea.Msg {
		msg := loadedMsg{seq: seq, others: map[string]int{}, boxesOf: map[string][]service.Mailbox{}}
		if msg.accounts, msg.err = svc.Accounts(ctx); msg.err != nil {
			return msg
		}
		if len(msg.accounts) == 0 {
			return msg
		}
		msg.account, msg.all = account, all && len(msg.accounts) > 1
		if !slices.Contains(msg.accounts, account) {
			msg.account = msg.accounts[0]
		}
		shown := msg.account
		if msg.all {
			shown = service.AllAccounts
		}
		for _, a := range msg.accounts {
			boxes, err := svc.Mailboxes(ctx, a)
			if err != nil {
				msg.err = err
				return msg
			}
			msg.others[a] = boxes[0].Unread // Inbox comes first
			msg.boxesOf[a] = boxes
		}
		if msg.boxes, msg.err = svc.Mailboxes(ctx, shown); msg.err != nil {
			return msg
		}
		if found != nil { // Gmail's matches added to the local ones, which stay
			if msg.threads, msg.err = svc.Threads(ctx, shown, view, limit, 0); msg.err != nil {
				return msg
			}
			for _, a := range msg.accounts {
				if a == shown || msg.all {
					threads, err := svc.ThreadsByID(ctx, a, found[a])
					if err != nil {
						msg.err = err
						return msg
					}
					for _, t := range threads {
						if !slices.ContainsFunc(msg.threads, func(o model.Thread) bool { return o.Account == t.Account && o.ID == t.ID }) {
							msg.threads = append(msg.threads, t)
						}
					}
				}
			}
			slices.SortStableFunc(msg.threads, func(a, b model.Thread) int { return b.Latest().Date.Compare(a.Latest().Date) })
		} else {
			msg.threads, msg.err = svc.Threads(ctx, shown, view, limit, 0)
		}
		if msg.err != nil {
			return msg
		}
		if msg.status, msg.err = svc.Status(ctx, shown); msg.err != nil {
			return msg
		}
		msg.rejected, msg.err = svc.RejectedSince(ctx, service.AllAccounts, started)
		return msg
	}
}

// logMsg carries the entries L shows.
type logMsg struct {
	entries []store.LogEntry
	err     error
}

// showLog loads what Gmail rejected lately, for the L pop-up.
func (m Model) showLog() tea.Cmd {
	svc, ctx := m.deps.Service, m.ctx
	return func() tea.Msg {
		entries, err := svc.Logs(ctx, service.AllAccounts, 10)
		return logMsg{entries, err}
	}
}

// startSync syncs now, or, during a sync, again right after it.
func (m *Model) startSync() tea.Cmd {
	if m.syncing {
		m.syncAgain = true
		return nil
	}
	m.syncing = m.deps.Sync != nil
	return m.syncCmd()
}

func (m Model) syncCmd() tea.Cmd {
	if m.deps.Sync == nil {
		return nil
	}
	sync, ctx := m.deps.Sync, m.ctx
	ch := make(chan progressMsg, 1)
	report := func(account string, done, total int) {
		select { // the newest that fits; the UI only needs to keep up roughly
		case ch <- progressMsg{account: account, done: done, total: total, next: ch}:
		default:
		}
	}
	run := func() tea.Msg {
		err := sync(ctx, report)
		close(ch)
		return syncDoneMsg{err: err}
	}
	return tea.Batch(run, waitProgress(ch))
}

// waitProgress delivers the next progress report, until the sync ends.
func waitProgress(ch <-chan progressMsg) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		if p, ok := <-ch; ok {
			return p
		}
		return nil
	}
}

func (m Model) tick() tea.Cmd {
	if m.deps.SyncInterval <= 0 {
		return nil
	}
	return tea.Tick(m.deps.SyncInterval, func(time.Time) tea.Msg { return tickMsg{} })
}

// apply runs an action on threads; record offers it for undo.
func (m Model) apply(threads []model.Thread, a service.Action, record bool) tea.Cmd {
	svc, ctx := m.deps.Service, m.ctx
	return func() tea.Msg {
		undo, err := svc.Apply(ctx, threads, a)
		return actionDoneMsg{undo: undo, record: record, err: err}
	}
}

func (m Model) undoCmd(e undoEntry) tea.Cmd {
	svc, ctx := m.deps.Service, m.ctx
	if h := e.send; h != nil {
		now := m.deps.Now()
		return func() tea.Msg { return unsentMsg{draft: h.draft, err: svc.Unsend(ctx, h.unsend, now)} }
	}
	return func() tea.Msg {
		return undoneMsg{page: e.page, err: svc.Undo(ctx, e.undo)}
	}
}

// syncErrorText says briefly why a sync failed: a network failure is just
// "offline" (changes wait), anything else as it is.
func syncErrorText(err error) string {
	var urlErr *url.Error
	if auth.LoginExpired(err) { // before the network errors: it comes wrapped in one
		return auth.LoginExpiredHint
	}
	if errors.As(err, &urlErr) || errors.Is(err, context.DeadlineExceeded) {
		return "offline"
	}
	return "sync failed: " + err.Error()
}

// --- update ---

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.MouseMsg:
		return m.handleMouse(msg)
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clampOffset()
		m.clampScroll()
		return m, nil
	case loadedMsg:
		if msg.seq != m.loadSeq {
			return m, nil // a newer load is on its way
		}
		return m.applyLoaded(msg)
	case progressMsg:
		if !m.syncing { // reported before the sync ended, read after
			return m, nil
		}
		m.progress = msg
		return m, waitProgress(msg.next)
	case syncDoneMsg:
		m.syncing, m.progress = false, progressMsg{}
		m.syncError = ""
		if msg.err != nil {
			m.syncError = syncErrorText(msg.err)
		}
		m.checkPend = msg.err == nil // offline: wait for the next tick instead
		if m.syncAgain {
			m.syncAgain = false
			return m, tea.Batch(m.load(), m.startSync())
		}
		return m, m.load()
	case retryMsg:
		m.retrying = false
		return m, m.startSync()
	case tickMsg:
		if m.syncing { // a long one: no need for another after it
			return m, m.tick()
		}
		return m, tea.Batch(m.startSync(), m.tick())
	case actionDoneMsg:
		if msg.err != nil {
			m.leaving = ""
			m.message, m.isError = msg.err.Error(), true
			return m, m.load()
		}
		if msg.record && !msg.undo.Empty() {
			m.undos = append(m.undos, undoEntry{undo: msg.undo, page: msg.page})
			m.undos = m.undos[max(len(m.undos)-maxUndos, 0):]
			m.message, m.isError = msg.undo.Done+" · u to undo", false
		}
		return m, tea.Batch(m.load(), m.startSync())
	case searchedMsg:
		if msg.query != m.search {
			return m, nil // the search changed meanwhile
		}
		m.asking = false
		if msg.err != nil {
			m.message, m.isError = "couldn't search Gmail ("+syncErrorText(msg.err)+"): showing local matches", true
			return m, nil
		}
		m.found = msg.ids
		if m.found == nil {
			m.found = map[string][]string{}
		}
		return m, m.load()
	case viewedMsg:
		return m.viewed(msg)
	case downloadedMsg:
		return m.downloaded(msg)
	case composeMsg:
		if m.composing != nil { // started meanwhile: it isn't taken away
			return m, nil
		}
		m.message = ""
		if msg.err != nil {
			m.message, m.isError = "the attachments aren't included: "+msg.err.Error(), true
		}
		next, cmd := m.startCompose(msg.draft)
		if msg.err != nil { // keep the warning visible after the editor
			n := next.(Model)
			n.message, n.isError = m.message, true
			return n, cmd
		}
		return next, cmd
	case editedMsg:
		next, cmd := m.edited(msg)
		if m.deps.Mouse { // Bubble Tea turns the mouse off for the editor and doesn't turn it back on
			cmd = tea.Batch(cmd, tea.EnableMouseCellMotion)
		}
		return next, cmd
	case sentMsg:
		switch {
		case msg.err != nil && msg.saving:
			m.message, m.isError = "not saved: "+msg.err.Error(), true
			if msg.path != "" {
				m.message += ". The draft is in " + msg.path
			}
			return m, nil
		case msg.err != nil:
			m.message, m.isError = "not sent: "+msg.err.Error()+". The draft is in "+msg.path, true
			return m, nil
		case msg.saving:
			m.message, m.isError = "Saved in Drafts", false
		case msg.held != nil:
			m.sending = "From " + msg.from + ": sending " + msg.summary
			m.message, m.isError = fmt.Sprintf("%s in %s · u to undo", m.sending, m.deps.SendDelay), false
			m.undos = append(m.undos, undoEntry{send: msg.held})
			m.undos = m.undos[max(len(m.undos)-maxUndos, 0):]
			if m.deps.Sync == nil {
				return m, m.load()
			}
			return m, tea.Batch(m.load(), tea.Tick(m.deps.SendDelay, func(time.Time) tea.Msg { return sendDueMsg{} }))
		default:
			m.message, m.isError = "From "+msg.from+": sending "+msg.summary, false
		}
		return m, tea.Batch(m.load(), m.startSync())
	case sendDueMsg: // a mail held back is due: send it now, not at the next tick
		if m.sending != "" && strings.HasPrefix(m.message, m.sending+" in ") { // too late to undo: don't offer it
			m.message = m.sending
		}
		return m, m.startSync()
	case unsentMsg:
		switch {
		case errors.Is(msg.err, service.ErrAlreadySent):
			m.message, m.isError = "Too late: already sent", true
			return m, nil
		case msg.err != nil:
			m.message, m.isError = "undo failed: "+msg.err.Error(), true
			return m, nil
		}
		if m.composing != nil { // another mail started meanwhile
			return m, tea.Batch(m.saveDraft(msg.draft, ""), m.load())
		}
		next, cmd := m.startCompose(msg.draft)
		n := next.(Model)
		if n.composing == nil { // no file to edit it in
			return n, tea.Batch(n.saveDraft(msg.draft, ""), n.load())
		}
		n.composing.undone = true
		return n, tea.Batch(cmd, n.load()) // n's load: m's would be dropped as stale
	case undoneMsg:
		m.message, m.isError = "Undone", false
		if msg.err != nil {
			m.message, m.isError = "undo failed: "+msg.err.Error(), true
		} else {
			m.backOnPage(msg.page)
		}
		return m, tea.Batch(m.load(), m.startSync())
	case logMsg:
		if msg.err != nil {
			m.message, m.isError = "couldn't read the log: "+msg.err.Error(), true
			return m, nil
		}
		m.log = msg.entries
		if m.log == nil {
			m.log = []store.LogEntry{}
		}
		return m, nil
	case colorSavedMsg:
		if msg.err != nil {
			m.message, m.isError = "the color isn't saved in config.toml: "+msg.err.Error(), true
		}
		return m, nil
	case infoMsg:
		m.message, m.isError = msg.text, msg.isErr
		return m, tea.Batch(m.load(), m.startSync())
	case tea.KeyMsg:
		next, cmd := m.handleKey(msg)
		if n, ok := next.(Model); ok && n.focus == paneReader {
			n.noPreview = false
			next = n
		}
		return next, cmd
	}
	return m, nil
}

// applyLoaded applies fresh data, keeping the cursor on the same conversation.
func (m Model) applyLoaded(msg loadedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.message, m.isError = "couldn't read the mail cache: "+msg.err.Error(), true
		return m, nil
	}
	var keep string
	if t, ok := m.current(); ok {
		keep = threadKey(t)
	}
	m.accounts, m.account, m.all, m.others, m.boxes, m.boxesOf, m.status =
		msg.accounts, msg.account, msg.all, msg.others, msg.boxes, msg.boxesOf, msg.status
	m.threads, m.loaded, m.rejected = msg.threads, true, msg.rejected
	kept := slices.IndexFunc(m.threads, func(t model.Thread) bool { return threadKey(t) == keep })
	if kept >= 0 {
		m.cursor = kept
	}
	m.selected = maps.Clone(m.selected) // only what's still listed
	maps.DeleteFunc(m.selected, func(k string, _ bool) bool {
		return !slices.ContainsFunc(m.threads, func(t model.Thread) bool { return threadKey(t) == k })
	})
	m.cursor = max(min(m.cursor, len(m.threads)-1), 0)
	for _, b := range m.boxes { // the mailbox's name and count may have changed
		if b.ID == m.box.ID {
			m.box = b
		}
	}
	if m.focus != paneSidebar {
		m.side = m.boxRow()
	}
	m.side = max(min(m.side, len(m.sideRows())-1), 0)
	openNext := false
	if m.focus == paneReader && !m.reading() && keep != "" && kept < 0 { // the conversation read is gone
		openNext = keep == m.leaving && len(m.threads) > 0
		if !openNext { // not by a key pressed here: don't put another under the next one
			m.focus = paneList
		}
	}
	if kept < 0 {
		m.leaving = ""
	}
	m.clampOffset()
	m.followReader()
	if m.reading() {
		m.keepTogether()
	} else {
		m.clampScroll()
	}
	var cmd tea.Cmd
	if m.checkPend && m.status.Pending > 0 && !m.retrying {
		m.retrying = true
		cmd = tea.Tick(pushRetry, func(time.Time) tea.Msg { return retryMsg{} })
	}
	m.checkPend = false
	if t, ok := m.current(); ok && openNext && t.Unread() {
		cmd = tea.Batch(cmd, m.apply([]model.Thread{t}, service.MarkRead, false))
	}
	return m, cmd
}

// threadKey tells conversations apart: two accounts can have the same IDs.
func threadKey(t model.Thread) string { return t.Account + "/" + t.ID }

// current is the conversation under the list cursor.
func (m Model) current() (model.Thread, bool) {
	if m.cursor < 0 || m.cursor >= len(m.threads) {
		return model.Thread{}, false
	}
	return m.threads[m.cursor], true
}

// followReader points the reader at the current conversation: from the top,
// with unread messages and the last one expanded, as Gmail opens them.
func (m *Model) followReader() {
	if m.reading() {
		return // the page read together stays as it opened
	}
	t, ok := m.current()
	if !ok {
		m.readerID = ""
		return
	}
	if threadKey(t) == m.readerID {
		return
	}
	m.readerID, m.scroll, m.pointedID = threadKey(t), 0, ""
	m.expanded = map[string]bool{t.Latest().ID: true}
	for _, msg := range t.Messages {
		if msg.Unread() {
			m.expanded[msg.ID] = true
		}
	}
}

// pointed is the message ▶ marks, which reply, forward and the attachment
// keys act on: the one tab and shift+tab moved to in the current
// conversation, else the one a reply answers.
func (m Model) pointed() (model.Message, bool) {
	t, ok := m.current()
	if !ok {
		return model.Message{}, false
	}
	if i := slices.IndexFunc(t.Messages, func(msg model.Message) bool { return msg.ID == m.pointedID }); i >= 0 {
		return t.Messages[i], true
	}
	return compose.ReplyTarget(t, t.Account, m.deps.Service.SendAs(m.ctx, t.Account)...), true
}

// pointBy moves ▶ n messages along the current conversation (reading
// together, on into the next or previous one), scrolling the reader to it
// when it's out of view.
func (m *Model) pointBy(n int) {
	t, ok := m.current()
	cur, _ := m.pointed()
	if !ok {
		return
	}
	i := slices.IndexFunc(t.Messages, func(msg model.Message) bool { return msg.ID == cur.ID }) + n
	if at := m.togetherAt() + n; m.reading() && (i < 0 || i >= len(t.Messages)) && at >= 0 && at < len(m.togetherThreads()) {
		m.showTogether(at)
		t, _ = m.current()
		i = 0
		if n < 0 {
			i = len(t.Messages) - 1
		}
	}
	i = max(min(i, len(t.Messages)-1), 0)
	m.pointedID = t.Messages[i].ID
	if line := m.pointedLine(); line < m.scroll || line >= m.scroll+m.listRows()-1 {
		m.scroll = line
		m.scrollBy(0)
	}
}

// pointedLine is the reader line the ▶ message starts on.
func (m Model) pointedLine() int {
	t, _ := m.current()
	p, _ := m.pointed()
	w := m.readerWidth()
	_, starts := m.threadLines(t, w, "")
	line := starts[max(slices.IndexFunc(t.Messages, func(msg model.Message) bool { return msg.ID == p.ID }), 0)]
	if m.reading() {
		line += m.togetherStarts(w)[m.togetherAt()] + 1 // under its subject
	}
	return line
}

// readBy moves ▶ n messages along, like tab, and opens that message at the
// top of the reader, even below the end of the conversation.
func (m *Model) readBy(n int) {
	m.pointBy(n)
	p, ok := m.pointed()
	if !ok {
		return
	}
	m.expanded[p.ID] = true
	m.scroll = m.pointedLine()
	m.scrollBy(0)
}

// Run starts the TUI full-screen and blocks until the user quits.
func Run(ctx context.Context, d Deps) error {
	opts := []tea.ProgramOption{tea.WithAltScreen(), tea.WithContext(ctx)}
	if d.Mouse {
		opts = append(opts, tea.WithMouseCellMotion())
	}
	final, err := tea.NewProgram(New(ctx, d), opts...).Run()
	if errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil {
		return nil // Ctrl-C via the context
	}
	if m, ok := final.(Model); ok && err == nil {
		return m.flushHeld(ctx)
	}
	return err
}

// flushHeld, on quitting, stops holding the mail sent from this TUI and
// sends it now, not at some later sync.
func (m Model) flushHeld(ctx context.Context) error {
	var accounts []string
	for _, e := range m.undos {
		if e.send == nil {
			continue
		}
		waiting, err := m.deps.Service.SendNow(ctx, e.send.unsend)
		if err != nil {
			return err
		}
		if a := e.send.draft.Account; waiting && !slices.Contains(accounts, a) {
			accounts = append(accounts, a)
		}
	}
	if m.deps.Flush != nil {
		for _, a := range accounts {
			m.deps.Flush(ctx, a)
		}
	}
	return nil
}
