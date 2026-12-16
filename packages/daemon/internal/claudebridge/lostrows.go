package claudebridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/google/uuid"
)

// A local transcript write can fail while Claude Code lives, and a kill can end Claude Code after a
// step reached the view and before its row: the rows are gone from the transcript though Claude
// Code showed them on its stdout. The bridge records each such row of a turn that holds a hand-over
// before it acts on it (JournalObservedRow, observeRow), and the next start, before Claude Code
// starts, writes each row the restored transcript lacks back, in the order Claude Code showed them,
// each labelled as Legion's (repairLostRows). A turn no result ended gets the interrupt row a stop
// leaves after its last row, as the stopped-turn repair gives a turn a stop ended (cutTurns). A
// turn with no hand-over, the agent's own, is not recorded and gets no repair.
//
// A row keeps the uuid its line carries, and its exact message. Its parent is the one Claude Code
// gives a tool result, the answer that holds its call, where the journal or the transcript holds
// that answer; otherwise it is the newest row that chains, in the restored transcript, from the
// row Claude Code showed before it through rows Claude Code never shows (chainEnd), which the
// label says is no claim of the native parent. Claude Code writes rows it never shows, an
// attachment at a turn's end and local system rows among them, and continues the conversation
// from the newest; a row resting on the one shown before it would fork the conversation there,
// and a resume follows Claude Code's own branch. Where that chain forks or a line on it cannot be
// read, the start writes nothing and leaves the repair owed for the next start. A lost row Claude
// Code never showed leaves nothing to rebuild it from. A fold, whose own uuid no line carries,
// gets a uuid of Legion's own, derived from its delivery. An answer whose line names no message id
// gets a stable display identity in its label, never a made-up message id. Each written row keeps
// the time its line carries, so no written row takes the place of a later one. A row whose place
// no source shows, and each row of the transcript whose parent no source keeps, is logged with
// what wrote it, what was read and what the person loses. The rules of the stopped-turn repair
// hold: no write while a Claude Code a hand-over names may run; the repair is owed before it
// writes (JournalRepairOwed) and done only once a read of the synced file holds every row after
// its parent (JournalRepairDone); a crash between leaves the next start to finish it, writing each
// row once.

// What an observed row's line shows.
const (
	observedAssistant  = "assistant"
	observedToolResult = "tool_result"
	observedEcho       = "echo"
	observedFold       = "fold"
	observedUser       = "user"

	labelLostRow = "lost_row"
)

// foldSpace and displaySpace are the namespaces of the name-based ids a repair gives a fold, from
// its delivery's uuid, and an answer with no message id, from its row's uuid.
var (
	foldSpace    = uuid.MustParse("8d3a6e21-4c9f-4b07-a5e2-71f0c4b9d816")
	displaySpace = uuid.MustParse("c41b7f59-02de-4e83-9a6c-5d2e8f3b1a47")
)

// stdoutRow is what observeRow and the repair read of a line of Claude Code's stdout.
type stdoutRow struct {
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype"`
	UUID            string          `json:"uuid"`
	IsReplay        bool            `json:"isReplay"`
	ParentToolUseID *string         `json:"parent_tool_use_id"`
	Timestamp       string          `json:"timestamp"`
	Message         json.RawMessage `json:"message"`
	ToolUseResult   json.RawMessage `json:"tool_use_result"`
	Origin          json.RawMessage `json:"origin"`
}

// repairBlock is a block of a message's content as the repair reads it.
type repairBlock struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	ToolUseID string `json:"tool_use_id"`
}

// repairBlocksIn is the blocks of message's content, none where it holds a string or nothing.
func repairBlocksIn(message json.RawMessage) []repairBlock {
	var m struct {
		Content []repairBlock `json:"content"`
	}
	_ = json.Unmarshal(message, &m)
	return m.Content
}

// repairContent is what the repair keeps of a transcript row's message content: the id of each
// tool call it holds and of each call a tool result in it answers. A content that is a string, or
// nothing, holds neither; the rest of the content is not kept.
type repairContent struct {
	calls, results []string
}

func (c *repairContent) UnmarshalJSON(data []byte) error {
	var blocks []repairBlock
	if json.Unmarshal(data, &blocks) != nil {
		return nil
	}
	for _, block := range blocks {
		switch {
		case block.Type == "tool_use" && block.ID != "":
			c.calls = append(c.calls, block.ID)
		case block.Type == "tool_result" && block.ToolUseID != "":
			c.results = append(c.results, block.ToolUseID)
		}
	}
	return nil
}

// observeRow is the observed_row records l, a whole line of Claude Code's stdout read as data,
// brings, their Handovers left to the caller. A line of the main conversation with a uuid moves the
// observed predecessor on. An answer or another user row is recorded at once, after the echoes and
// folds held for it: an echo's frame is in its handover record already, so only its place is new,
// and it goes with the next row that needs a record, which in a turn Claude Code answers is the
// first answer, so an echo costs no append of its own. An echo after a system/init starts its turn;
// one after a row of the running turn is a fold.
func (b *bridge) observeRow(l *heldOutput, data []byte) []JournalRecord {
	if l.line.file != nil {
		return nil
	}
	var row stdoutRow
	if json.Unmarshal(data, &row) != nil {
		return nil
	}
	if row.Type == "system" && row.Subtype == "init" {
		b.observedInit = true
		return nil
	}
	if row.Type != "assistant" && row.Type != "user" || row.UUID == "" || row.ParentToolUseID != nil && *row.ParentToolUseID != "" {
		return nil
	}
	record := JournalRecord{Kind: JournalObservedRow, RowUUID: row.UUID, Row: b.observedLast, Line: bytes.Clone(data)}
	b.observedLast = row.UUID
	switch {
	case row.Type == "assistant":
		record.Reason = observedAssistant
	case row.IsReplay:
		record.Reason = observedFold
		if b.observedInit {
			record.Reason = observedEcho
		}
		b.observedInit = false
		b.observedHeld = append(b.observedHeld, record)
		return nil
	case slices.ContainsFunc(repairBlocksIn(row.Message), func(c repairBlock) bool { return c.Type == "tool_result" }):
		record.Reason = observedToolResult
	default:
		record.Reason = observedUser
	}
	b.observedInit = false
	records := append(b.observedHeld, record)
	b.observedHeld = nil
	return records
}

// rowScan reads each main transcript file on from where it last ended, for the span of every row
// with a uuid, and gives them to the transcript's rows (transcriptRows.found): the native reads
// keep the rows of inputs alone, and a rewrite keeps an observed_row record until a sync covers its
// row (keptJournal).
type rowScan struct {
	mu   sync.Mutex
	from map[string]scanEnd
}

// scanEnd is where a scan of a file ended: its inode and the offset past its last whole line.
type scanEnd struct {
	inode transcriptInode
	end   int64
}

func (s *rowScan) read(cfg Config, rows *transcriptRows) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.from == nil {
		s.from = make(map[string]scanEnd)
	}
	var files []transcriptFile
	err := cfg.eachTranscriptFile(openRegular, func(path, _ string, file *os.File) error {
		info, err := file.Stat()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() {
			return nil
		}
		inode := transcriptInode{dev: uint64(stat.Dev), ino: stat.Ino}
		var start int64
		if last := s.from[path]; last.inode == inode && info.Size() >= last.end {
			start = last.end
		}
		data := make([]byte, info.Size()-start)
		if _, err := io.ReadFull(io.NewSectionReader(file, start, int64(len(data))), data); err != nil {
			return err
		}
		data = data[:bytes.LastIndexByte(data, '\n')+1]
		spans := make(map[string]rowSpan)
		for off := 0; off < len(data); {
			line := data[off:]
			if end := bytes.IndexByte(line, '\n'); end >= 0 {
				line = line[:end+1]
			}
			if r, ok := parseRepairRow(line); ok && r.UUID != "" {
				spans[r.UUID] = rowSpan{start: int64(off), end: int64(off + len(line))}
			}
			off += len(line)
		}
		s.from[path] = scanEnd{inode: inode, end: start + int64(len(data))}
		if f, ok := foundIn(path, filepath.Dir(path), info, start, spans); ok && len(spans) > 0 {
			files = append(files, f)
		}
		return nil
	})
	if err == nil && len(files) > 0 {
		rows.found(files)
	}
}

// lostRowTarget is a row a repair writes: the observed row it stands for, the uuid it gets, its
// line, the parent a read of it must show, and the working directory, branch and time it carries,
// which an interrupt row resting on it carries too.
type lostRowTarget struct {
	observed                  string
	uuid                      string
	parent                    string
	line                      []byte
	cwd, gitBranch, timestamp string
}

// repairLostRows writes, before Claude Code starts, each row an observed_row record of j names that
// no main transcript file holds, or finishes a repair a crash cut short. A row of a turn the
// stopped-turn repair owns (a recovery_row record of one of its frames) is left to that repair.
func (b *bridge) repairLostRows(j *Journal) {
	if j == nil {
		return
	}
	records := j.Records()
	stopped := make(map[JournalAttempt]bool)
	var observed []JournalRecord
	for _, r := range records {
		switch r.Kind {
		case JournalRecoveryRow:
			stopped[JournalAttempt{ID: r.ID, UUID: r.UUID}] = true
		case JournalObservedRow:
			observed = append(observed, r)
		}
	}
	owing, _ := openRepairs(journalEntriesOf(records))
	if len(observed) == 0 {
		return
	}
	if why := b.cfg.claudeMayRun(records); why != "" {
		b.log.Printf("the start writes no lost row: %s, and no repair writes under a live Claude Code", why)
		return
	}
	files, err := b.cfg.mainTranscriptRows()
	if err != nil {
		b.log.Printf("the start writes no lost row: the transcript cannot be read: %v", err)
		return
	}
	observed = slices.DeleteFunc(observed, func(r JournalRecord) bool {
		return slices.ContainsFunc(r.Handovers, func(a JournalAttempt) bool { return stopped[a] })
	})
	lost := newLostRows(files, observed)
	targets, file, blocked := lost.plan(b, observed)
	if blocked != "" {
		lost.holdOwed(b, j, observed, owing, files[file].path, blocked)
		return
	}
	if file < 0 {
		lost.reportOrphans(b)
		return
	}
	targets = append(targets, lost.cutTurns(b, observed, records, file)...)
	lost.reportUnanswered(b, targets)
	path := files[file].path
	var due []string
	for _, t := range targets {
		due = append(due, t.observed)
	}
	if len(targets) > 0 {
		if err := j.Append(JournalRecord{Kind: JournalRepairOwed, Rows: due, Path: path}); err != nil {
			b.log.Printf("the start writes no lost row: the repair it owes cannot be recorded first: %v", err)
			return
		}
		lines := make([]json.RawMessage, len(targets))
		for i, t := range targets {
			lines[i] = t.line
		}
		b.log.Printf("the start writes %d lost rows into %s before Claude Code starts, each labelled as Legion's, from the rows Claude Code showed on its stdout", len(targets), path)
		if err := appendRepairRows(path, !files[file].lineEnds, lines); err != nil {
			b.log.Printf("the start's lost rows could not be written and synced, and the repair stays owed: %v", err)
			return
		}
	}
	reread, err := readTranscriptFileAt(path)
	if err != nil {
		b.log.Printf("the start's lost rows cannot be read back, and the repair stays owed: %v", err)
		return
	}
	after := newLostRows([]transcriptFileRows{reread}, observed)
	var wrote []string
	for _, t := range targets {
		row, ok := reread.row(t.uuid, "")
		if !ok {
			row, ok = reread.labelled(t.uuid)
		}
		if !ok || row.parent() != t.parent {
			b.log.Printf("a read of %s does not hold lost row %s after %s, and the repair stays owed", path, t.uuid, t.parent)
			return
		}
		wrote = append(wrote, t.uuid)
	}
	for _, row := range orderedKeys(owing) {
		resolved, _, ok := after.resolve(row)
		if !ok {
			continue
		}
		if !slices.Contains(wrote, resolved) {
			wrote = append(wrote, resolved)
		}
	}
	after.reportOrphans(b)
	if len(wrote) == 0 {
		return
	}
	if err := j.Append(JournalRecord{Kind: JournalRepairDone, Rows: wrote, Path: path, Size: reread.size}); err != nil {
		b.log.Printf("the lost rows are in %s, and the repair's record is not durable, so the next start records it: %v", path, err)
		return
	}
	b.log.Printf("the lost rows are repaired: a read of %s holds each after its parent", path)
}

// journalEntriesOf is records as journal entries, for a reader of entries.
func journalEntriesOf(records []JournalRecord) []journalEntry {
	entries := make([]journalEntry, len(records))
	for i, r := range records {
		entries[i] = journalEntry{record: r}
	}
	return entries
}

func orderedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// lostRows is what a repair knows of the transcript and the observed rows: where each row lies, by
// uuid; the fold each delivery's uuid names; the answer that holds each tool call; the rows
// Claude Code showed (observed); the rows it plans to write; and the rows it could not place.
type lostRows struct {
	files    []transcriptFileRows
	present  map[string]int
	prefixes map[string]bool
	rowOf    map[string]repairRow
	folds    map[string]string
	answers  map[string]string
	observed map[string]bool
	written  map[string]lostRowTarget
	placed   map[string]int
	unplaced map[string]bool
}

func newLostRows(files []transcriptFileRows, observed []JournalRecord) *lostRows {
	l := &lostRows{files: files, present: make(map[string]int), prefixes: make(map[string]bool), rowOf: make(map[string]repairRow), folds: make(map[string]string),
		answers: make(map[string]string), observed: make(map[string]bool), written: make(map[string]lostRowTarget), placed: make(map[string]int), unplaced: make(map[string]bool)}
	for i, f := range files {
		for _, r := range f.rows {
			l.present[r.UUID], l.rowOf[r.UUID] = i, r
			if len(r.UUID) == 36 {
				l.prefixes[r.UUID[:24]] = true
			}
			if r.Type == "attachment" && r.Attachment.Type == "queued_command" && r.Attachment.SourceUUID != "" {
				l.folds[r.Attachment.SourceUUID] = r.UUID
			}
		}
	}
	for _, o := range observed {
		l.observed[o.RowUUID] = true
		var row stdoutRow
		if o.Reason != observedAssistant || json.Unmarshal(o.Line, &row) != nil {
			continue
		}
		for _, block := range repairBlocksIn(row.Message) {
			if block.Type == "tool_use" && block.ID != "" {
				l.answers[block.ID] = o.RowUUID
			}
		}
	}
	return l
}

// resolve is the uuid of the transcript row an observed row's uuid stands for, and its file: the
// row of that uuid, the fold that names it as its source, or the row the repair plans for it.
func (l *lostRows) resolve(observed string) (string, int, bool) {
	if observed == "" {
		return "", 0, false
	}
	if file, ok := l.present[observed]; ok {
		return observed, file, true
	}
	if fold, ok := l.folds[observed]; ok {
		return fold, l.present[fold], true
	}
	if t, ok := l.written[observed]; ok {
		return t.uuid, l.placed[observed], true
	}
	return "", 0, false
}

// missing is whether the transcript lacks o's row.
func (l *lostRows) missing(o JournalRecord) bool {
	if o.Reason == observedFold {
		_, ok := l.folds[o.RowUUID]
		return !ok
	}
	if _, ok := l.present[o.RowUUID]; ok {
		return false
	}
	// Claude Code shows each block of an answer of several blocks on a line of its own, under the
	// row's uuid cut to its first 24 characters and the block's index: that row holds it.
	return o.Reason != observedAssistant || len(o.RowUUID) != 36 || !l.prefixes[o.RowUUID[:24]]
}

// shown is whether Claude Code showed the transcript row of uuid on its stdout, by the journal's
// observed rows: the row of an observed uuid, a fold of an observed delivery, or a block of an
// observed answer of several blocks (missing).
func (l *lostRows) shown(uuid string) bool {
	if l.observed[uuid] {
		return true
	}
	if r := l.rowOf[uuid]; r.Type == "attachment" && r.Attachment.SourceUUID != "" && l.observed[r.Attachment.SourceUUID] {
		return true
	}
	for o := range l.observed {
		if len(o) == 36 && len(uuid) == 36 && o[:24] == uuid[:24] {
			return true
		}
	}
	return false
}

// plan is the rows the repair writes, in the order Claude Code showed them, and the file they go
// into, -1 where it writes none. Each row goes after the parent it resolves; one whose parent
// resolves to no row, or to a row of another file than the first one's, is not written and is
// reported. Where the chain from a row's observed predecessor forks or cannot be read (chainEnd),
// it plans nothing and says why (blocked), with that predecessor's file.
func (l *lostRows) plan(b *bridge, observed []JournalRecord) (targets []lostRowTarget, target int, blocked string) {
	slices.SortStableFunc(observed, func(x, y JournalRecord) int { return int(x.Seq) - int(y.Seq) })
	target = -1
	seen := make(map[string]bool)
	for _, o := range observed {
		if seen[o.RowUUID] || !l.missing(o) {
			seen[o.RowUUID] = true
			continue
		}
		seen[o.RowUUID] = true
		var row stdoutRow
		if err := json.Unmarshal(o.Line, &row); err != nil {
			l.report(b, o, "its line cannot be read: "+err.Error())
			continue
		}
		parent, source, file, ok, why := l.parentOf(o, row)
		switch {
		case why != "":
			return nil, file, fmt.Sprintf("the parent of row %s cannot be told: %s", o.RowUUID, why)
		case !ok:
			l.report(b, o, "the row Claude Code showed before it, "+cmpOr(o.Row, "none")+", is in no source: not the transcript, not the journal's observed rows")
			continue
		case target >= 0 && file != target:
			l.report(b, o, "its parent lies in another transcript file than the repair's")
			continue
		}
		target = file
		t, err := l.line(b, o, row, parent, source)
		if err != nil {
			l.report(b, o, err.Error())
			continue
		}
		l.written[o.RowUUID], l.placed[o.RowUUID] = t, file
		targets = append(targets, t)
	}
	if target < 0 && len(l.files) > 0 {
		// Nothing to write: a repair a crash cut short after its last row is finished in the file
		// that holds the rows it owed.
		target = 0
	}
	return targets, target, ""
}

// holdOwed records, where no open repair names them yet, the repair a start owes for each observed
// row the transcript lacks, and writes nothing (why): a later start whose read of the transcript
// tells every parent writes them, and only its own write and a good read of the result close the
// repair (JournalRepairDone).
func (l *lostRows) holdOwed(b *bridge, j *Journal, observed []JournalRecord, owing map[string]bool, path, why string) {
	var due []string
	for _, o := range observed {
		if l.missing(o) && !owing[o.RowUUID] && !slices.Contains(due, o.RowUUID) {
			due = append(due, o.RowUUID)
		}
	}
	if len(due) > 0 {
		if err := j.Append(JournalRecord{Kind: JournalRepairOwed, Rows: due, Path: path}); err != nil {
			b.log.Printf("the start writes no lost row: %s; and the repair it owes cannot be recorded: %v", why, err)
			return
		}
	}
	b.log.Printf("the start writes no lost row: %s; the repair stays owed, and the next start tries again", why)
}

func cmpOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// parentOf is the parent of o's row, what it rests on, and its file: for a tool result, the answer
// that holds its call, where that answer resolves; otherwise the newest row that chains from the
// row Claude Code showed before it through rows Claude Code never showed (chainEnd), where the
// transcript holds that row. why says where that chain forks or cannot be read.
func (l *lostRows) parentOf(o JournalRecord, row stdoutRow) (parent, source string, file int, ok bool, why string) {
	if o.Reason == observedToolResult {
		for _, block := range repairBlocksIn(row.Message) {
			if answer, known := l.answers[block.ToolUseID]; block.Type == "tool_result" && known {
				if parent, file, ok := l.resolve(answer); ok {
					return parent, "tool_use", file, true, ""
				}
			}
		}
	}
	parent, file, ok = l.resolve(o.Row)
	if _, planned := l.written[o.Row]; !ok || planned {
		return parent, "observed", file, ok, ""
	}
	end, why := l.files[file].chainEnd(parent, l.shown)
	return end, "observed", file, why == "", why
}

// lostRowOut is a lost row as the repair writes it, in the layout of Claude Code's rows.
type lostRowOut struct {
	ParentUUID              string          `json:"parentUuid"`
	IsSidechain             bool            `json:"isSidechain"`
	UserType                string          `json:"userType"`
	CWD                     string          `json:"cwd,omitempty"`
	SessionID               string          `json:"sessionId"`
	GitBranch               string          `json:"gitBranch,omitempty"`
	Type                    string          `json:"type"`
	Message                 json.RawMessage `json:"message,omitempty"`
	Attachment              json.RawMessage `json:"attachment,omitempty"`
	ToolUseResult           json.RawMessage `json:"toolUseResult,omitempty"`
	SourceToolAssistantUUID string          `json:"sourceToolAssistantUUID,omitempty"`
	Origin                  json.RawMessage `json:"origin,omitempty"`
	UUID                    string          `json:"uuid"`
	Timestamp               string          `json:"timestamp"`
	Legion                  repairLabel     `json:"legion"`
}

// line is the row the repair writes for o, whose line is row, after parent.
func (l *lostRows) line(b *bridge, o JournalRecord, row stdoutRow, parent, source string) (lostRowTarget, error) {
	cwd, gitBranch := l.rowOf[parent].CWD, l.rowOf[parent].GitBranch
	if t, ok := l.written[l.observedOf(parent)]; ok {
		cwd, gitBranch = t.cwd, t.gitBranch
	}
	out := lostRowOut{ParentUUID: parent, UserType: "external", CWD: cwd, SessionID: b.cfg.SessionID, GitBranch: gitBranch,
		Message: row.Message, UUID: row.UUID, Timestamp: cmpOr(row.Timestamp, transcriptTime(o.At)),
		Legion: repairLabel{Repair: labelLostRow, Row: o.Reason, Parent: source}}
	switch o.Reason {
	case observedAssistant:
		out.Type = "assistant"
		var m struct {
			ID string `json:"id"`
		}
		if _ = json.Unmarshal(row.Message, &m); m.ID == "" {
			out.Legion.DisplayID = uuid.NewSHA1(displaySpace, []byte(row.UUID)).String()
		}
	case observedToolResult:
		out.Type, out.ToolUseResult = "user", row.ToolUseResult
		if source == "tool_use" {
			out.SourceToolAssistantUUID = parent
		}
	case observedEcho, observedUser:
		out.Type, out.Origin = "user", row.Origin
	case observedFold:
		var m struct {
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(row.Message, &m)
		mode := "prompt"
		var origin struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(row.Origin, &origin) == nil && origin.Kind == "task-notification" {
			mode = "task-notification"
		}
		attachment, err := json.Marshal(map[string]any{"type": "queued_command", "prompt": m.Content, "source_uuid": row.UUID, "commandMode": mode})
		if err != nil {
			return lostRowTarget{}, err
		}
		out.Type, out.Message, out.Attachment, out.Origin = "attachment", nil, attachment, row.Origin
		out.UUID = uuid.NewSHA1(foldSpace, []byte(row.UUID)).String()
	default:
		return lostRowTarget{}, fmt.Errorf("its line shows %q, which the repair does not write", o.Reason)
	}
	data, err := json.Marshal(out)
	if err != nil {
		return lostRowTarget{}, err
	}
	return lostRowTarget{observed: o.RowUUID, uuid: out.UUID, parent: parent, line: data, cwd: cwd, gitBranch: gitBranch, timestamp: out.Timestamp}, nil
}

// observedOf is the observed uuid a planned row's uuid stands for, "" where none does.
func (l *lostRows) observedOf(written string) string {
	for observed, t := range l.written {
		if t.uuid == written {
			return observed
		}
	}
	return ""
}

// report logs that the repair writes no row of o, and why, with what wrote it, what was read and
// what the person loses; a row resting on it is not written either.
func (l *lostRows) report(b *bridge, o JournalRecord, why string) {
	l.unplaced[o.RowUUID] = true
	b.log.Printf("the start writes no lost row %s: %s; producer: Claude Code's %s row; sources inspected: the restored transcript and the journal's observed rows; consequence: the view and a resume lack it, and that row fails until it is reviewed", o.RowUUID, why, o.Reason)
}

// reportUnanswered logs each row the repair writes on an answer whose tool calls no result in the
// transcript or among the rows it writes answers. Claude Code writes rows for an interrupted tool
// call when it resumes a turn a kill cut during the call, and never shows them on its stdout, so
// where their write failed no source keeps them: the row the repair writes rests on the call, or,
// where the repair ends that turn, its interrupt row stands in their place.
func (l *lostRows) reportUnanswered(b *bridge, targets []lostRowTarget) {
	answered := make(map[string]bool)
	calls := make(map[string][]string)
	add := func(uuid string, content repairContent) {
		for _, id := range content.results {
			answered[id] = true
		}
		calls[uuid] = append(calls[uuid], content.calls...)
	}
	for _, f := range l.files {
		for _, r := range f.rows {
			add(r.UUID, r.Message.Content)
		}
	}
	for _, t := range targets {
		var row repairRow
		if json.Unmarshal(t.line, &row) == nil {
			add(t.uuid, row.Message.Content)
		}
	}
	for _, t := range targets {
		var open []string
		for _, id := range calls[t.parent] {
			if !answered[id] {
				open = append(open, id)
			}
		}
		if len(open) == 0 {
			continue
		}
		holds := "nothing in their place: the row " + t.uuid + " that the repair writes rests on the call"
		if t.uuid == interruptRow(t.parent) {
			holds = "Legion's labelled interrupt row " + t.uuid + " in their place"
		}
		b.log.Printf("the start finds rows missing that no source keeps: Claude Code's interrupted-tool rows for call %s of row %s; producer: Claude Code, which writes them when it resumes a turn that a kill cut during a tool call, and never shows them on its stdout; sources inspected: the restored transcript and the journal's observed rows; consequence: the person's view, its reload and history show the call with no result, the resumed agent has no record that the call was interrupted, and the resumed session holds %s; that row fails until it is reviewed",
			strings.Join(open, ", "), t.parent, holds)
	}
}

// reportOrphans logs each row of Claude Code's own whose parent no file holds and no repair wrote:
// a row Claude Code writes and never shows on its stdout, a reminder, an attachment, a notice or a
// marker, was lost, and no source keeps it.
func (l *lostRows) reportOrphans(b *bridge) {
	for _, f := range l.files {
		for _, r := range f.rows {
			parent := r.parent()
			if r.IsSidechain || r.Legion != nil || parent == "" {
				continue
			}
			if _, ok := l.present[parent]; ok {
				continue
			}
			b.log.Printf("row %s of %s names parent %s, which no source keeps; producer: Claude Code, which writes such a row, a reminder, an attachment, a notice or a marker, and never shows it on its stdout; sources inspected: the restored transcript and the journal's observed rows; consequence: a resume and the view stop at row %s and lose the conversation before it, and that row fails until it is reviewed", r.UUID, f.path, parent, r.UUID)
		}
	}
}

// cutTurns is the interrupt row a stop leaves, labelled as Legion's, after the last row of each
// turn of observed that no sealed record of a result names (sealedByExit), where a repair writes
// that row or wrote it, it lies in the repair's file, and no row rests on it: a kill cut such a
// turn before its result, and a resume shows it stopped, as the stopped-turn repair shows a turn a
// stop cut. A turn a result ended, a failed write lost rows of while Claude Code lived among them,
// gets none.
func (l *lostRows) cutTurns(b *bridge, observed, records []JournalRecord, file int) []lostRowTarget {
	sealed := make(map[JournalAttempt]bool)
	for _, r := range records {
		if r.Kind == JournalSealed && r.Reason != sealedByExit {
			for _, a := range r.Handovers {
				sealed[a] = true
			}
		}
	}
	last := make(map[JournalAttempt]JournalRecord)
	var turns []JournalAttempt
	for _, o := range observed {
		turn := o.Handovers[0]
		if _, seen := last[turn]; !seen {
			turns = append(turns, turn)
		}
		last[turn] = o
	}
	rests := make(map[string]bool)
	for _, f := range l.files {
		for _, r := range f.rows {
			rests[r.parent()] = true
		}
	}
	for _, t := range l.written {
		rests[t.parent] = true
	}
	var cut []lostRowTarget
	for _, turn := range turns {
		o := last[turn]
		end, endFile, ok := l.resolve(o.RowUUID)
		planned, wrote := l.written[o.RowUUID]
		present := l.rowOf[end]
		switch {
		case slices.ContainsFunc(o.Handovers, func(a JournalAttempt) bool { return sealed[a] }), !ok, endFile != file, rests[end]:
			continue
		case !wrote && (present.Legion == nil || present.Legion.Repair != labelLostRow):
			continue
		}
		id := interruptRow(end)
		if _, written := l.present[id]; written {
			continue
		}
		if !wrote {
			planned = lostRowTarget{cwd: present.CWD, gitBranch: present.GitBranch, timestamp: present.Timestamp}
		}
		message, _ := json.Marshal(map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": interruptedText}}})
		row := repairedRow{ParentUUID: end, UserType: "external", CWD: planned.cwd, SessionID: b.cfg.SessionID, GitBranch: planned.gitBranch,
			Type: "user", Message: message, UUID: id, Timestamp: planned.timestamp, Legion: repairLabel{Repair: labelLostRow, Row: labelInterrupt}}
		data, err := json.Marshal(row)
		if err != nil {
			continue
		}
		cut = append(cut, lostRowTarget{observed: id, uuid: id, parent: end, line: data, cwd: planned.cwd, gitBranch: planned.gitBranch, timestamp: planned.timestamp})
	}
	return cut
}

// labelled is the file's row of uuid that a repair wrote.
func (f transcriptFileRows) labelled(uuid string) (repairRow, bool) {
	for _, r := range f.rows {
		if r.UUID == uuid && r.Legion != nil {
			return r, true
		}
	}
	return repairRow{}, false
}

// transcriptLastRow is the uuid of the last row of the session's main transcript as Claude Code
// starts, the row Claude Code shows before the first one it shows: the last row with a uuid of the
// longest main file, read back from its end, "" where none can be read.
func (cfg Config) transcriptLastRow() string {
	var row string
	size := int64(-1)
	_ = cfg.eachTranscriptFile(openRegular, func(_, _ string, file *os.File) error {
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() <= size {
			return nil
		}
		from := max(0, info.Size()-takenRowTail)
		data := make([]byte, info.Size()-from)
		if _, err := io.ReadFull(io.NewSectionReader(file, from, int64(len(data))), data); err != nil {
			return nil
		}
		for len(data) > 0 {
			end := bytes.LastIndexByte(bytes.TrimRight(data, "\n"), '\n')
			if r, ok := parseRepairRow(data[end+1:]); ok && r.UUID != "" {
				row, size = r.UUID, info.Size()
				return nil
			}
			data = data[:end+1]
		}
		return nil
	})
	return row
}
