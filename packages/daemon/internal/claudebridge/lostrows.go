package claudebridge

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// A local transcript write can fail while Claude Code lives, and a kill can end Claude Code after a
// step reached the view and before its row: the rows are gone from the transcript though Claude
// Code showed them on its stdout. The bridge records each such row of a turn that holds a hand-over
// before it acts on it (JournalObservedRow, observeRow), and the next start, before Claude Code
// starts, writes each row the restored transcript lacks back, in the order Claude Code showed them,
// each labelled as Legion's (repairLostRows). A turn no result ended gets the interrupt row a stop
// leaves after its last row, as the stopped-turn repair gives a turn a stop ended (cutTurns). A
// turn with no hand-over, the agent's own or a plugin's, is not recorded and gets no repair.
//
// A tool call a kill cut, an observed answer's call whose turn no result sealed and that no
// observed row or transcript row answers, gets the result row Claude Code writes for it when it
// resumes the turn (closeCalls): Claude Code never shows that row on its stdout, so where its write
// failed no source keeps it, and Claude Code leaves a call with no result out of the next model
// request. The row the repair writes after such a call rests on that result row.
//
// A row keeps the uuid its line carries, and its exact message. Its parent is the one Claude Code
// gives a tool result, the answer that holds its call, where the journal or the transcript holds
// that answer; otherwise it is the newest row that chains, in the restored transcript, from the
// row Claude Code showed before it through rows Claude Code never shows (chainEnd), which the
// label says is no claim of the native parent. Claude Code writes rows it never shows, an
// attachment at a turn's end and local system rows among them, and continues the conversation
// from the newest; a row resting on the one shown before it would fork the conversation there,
// and a resume follows Claude Code's own branch. Where the row Claude Code showed before a turn is
// in no source, a row of a turn with no hand-over whose write failed, the turn's first row rests on
// the transcript's own chain end, the newest row nothing rests on (ownChainEnd), and that turn is
// reported as lost. A line Claude Code showed for one block of a message of several blocks, which
// the transcript holds as one row, stands for that row (blockRow). Where a chain forks, a line on
// it cannot be read, or two rows share a block line's prefix, the start writes nothing and leaves
// the repair owed for the next start. A lost row Claude Code never showed leaves nothing
// to rebuild it from. A fold, whose own uuid no line carries, gets a uuid of Legion's own, derived
// from its delivery. An answer whose line names no message id gets a stable display identity in
// its label, never a made-up message id. Each written row keeps
// the time its line carries, so no written row takes the place of a later one. A row whose place
// no source shows, and each row of the transcript whose parent no source keeps, is logged with
// what wrote it, what was read and what the person loses. The rules of the stopped-turn repair
// hold: no write while a Claude Code a hand-over names may run; the repair is owed before it
// writes (JournalRepairOwed) and done only once a read of the synced file holds every row after
// its parent (JournalRepairDone); a crash between leaves the next start to finish it, writing each
// row once.
//
// A start that writes or finishes a repair also writes the rows that decide Claude Code's resume of
// the repaired file (continuity), read from the file and the rows it writes as Claude Code 2.1.310
// and 2.1.311 read them (claudeResume). A row whose parent no source keeps, a row Claude Code never
// showed whose write failed while the rows after it landed, ends a resume unless a row lies at most
// 5s before it: before each such row the start writes a gap row under a uuid of Legion's own
// (gapRows). Claude Code resumes from its last last-prompt row's leaf, which it writes only as it
// writes the session's metadata, moved on to the file's last row where that row rests on it and
// the last-prompt row is not an explicit one with no row after it, or from the file's last row,
// where the repaired rows go: where that is another row than the one the file would resume from
// had no row been lost, the start writes a last-prompt row naming that one, explicit where Claude
// Code would move it on; where that file resumes no conversation, it names the row the file
// resumed from before the repair if the repaired file would exit, and otherwise the newest row
// whose resume holds the repaired rows (leafRow). Each is written once and done with the repair:
// the next start reads the file, finds them and writes neither again; a last-prompt row an earlier
// repair wrote is not this repair's (ofRepair).

// What an observed row's line shows.
const (
	observedAssistant  = "assistant"
	observedToolResult = "tool_result"
	observedEcho       = "echo"
	observedFold       = "fold"
	observedUser       = "user"

	labelLostRow = "lost_row"
	// labelCutCall is the part a row's label names for the result row of a call a kill cut, and
	// labelChainEnd the source of a parent that is the transcript's own chain end.
	labelCutCall  = "interrupted_tool"
	labelChainEnd = "chain_end"

	// cutCallText is the result Claude Code 2.1.310 and 2.1.311 write, as an error and with
	// toolDenialKind "interrupted", for a call when they resume a turn a kill cut during it.
	cutCallText = "[Tool call interrupted: the session ended before this call's result was recorded, so its outcome is unknown. Check whether it took effect before relying on it or running it again.]"

	// labelGapRow and labelLeaf are the repair a gap row's label names and a last-prompt row's
	// (gapRows, leafRow), and gapRowText the gap row's content. Claude Code 2.1.310 and 2.1.311
	// resume through a system row of subtype informational and leave it, its content and its
	// label out of the next model request.
	labelGapRow = "gap_row"
	labelLeaf   = "leaf"
	gapRowText  = "A row Claude Code never printed is missing here; Legion's repair restored the rows before it."
)

// foldSpace, displaySpace, cutCallSpace and gapSpace are the namespaces of the name-based ids a
// repair gives a fold, from its delivery's uuid, an answer with no message id, from its row's uuid,
// the result row of a call a kill cut, from the call's id, and a gap row, from the uuid of the row
// it stands before.
var (
	foldSpace    = uuid.MustParse("8d3a6e21-4c9f-4b07-a5e2-71f0c4b9d816")
	displaySpace = uuid.MustParse("c41b7f59-02de-4e83-9a6c-5d2e8f3b1a47")
	cutCallSpace = uuid.MustParse("0c1f66ff-66a6-4a8d-bd3d-394ae319280b")
	gapSpace     = uuid.MustParse("ac30e1cd-f0c8-4d4b-b17e-33c77f2ee981")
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
		// data is only the projection the output record reads (projectNative); the repair writes
		// a row back from its exact line, which the spool holds whole once its chunks are durable.
		spooled, err := io.ReadAll(l.line.reader())
		if err != nil {
			b.log.Printf("a row Claude Code showed on a spooled stdout line gets no observed_row record: its spool cannot be read: %v", err)
			return nil
		}
		data = spooled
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
	line := data
	if l.line.file == nil {
		line = bytes.Clone(data)
	}
	record := JournalRecord{Kind: JournalObservedRow, RowUUID: row.UUID, Row: b.observedLast, Line: line}
	b.observedLast = row.UUID
	switch {
	case row.Type == "assistant":
		record.Shown = observedAssistant
	case row.IsReplay:
		record.Shown = observedFold
		if b.observedInit {
			record.Shown = observedEcho
		}
		b.observedInit = false
		b.observedHeld = append(b.observedHeld, record)
		return nil
	case slices.ContainsFunc(repairBlocksIn(row.Message), func(c repairBlock) bool { return c.Type == "tool_result" }):
		record.Shown = observedToolResult
	default:
		record.Shown = observedUser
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
// stopped-turn repair owns, one it owes (owedStoppedTurns) or has made (JournalRecoveryRepaired),
// is left to that repair; a frame with only a recovery_row record whose turn ran on is not. With
// its rows it writes the rows that decide Claude Code's resume of them (continuity): a gap row
// before each row whose parent no source keeps, and a last-prompt row where Claude Code would
// resume the repaired file from another row than leafRow names.
// Resume across a never-printed parent depends on Claude Code's loader, which the coverage run exercises for listed versions.
func (b *bridge) repairLostRows(j *Journal) {
	if j == nil {
		return
	}
	records := j.Records()
	stopped := make(map[JournalAttempt]bool)
	for _, turn := range owedStoppedTurns(records, j) {
		stopped[turn.attempt] = true
	}
	var observed []JournalRecord
	for _, r := range records {
		switch r.Kind {
		case JournalRecoveryRepaired:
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
	lost.sealed = resultSealed(records)
	targets, file, blocked := lost.plan(b, observed)
	if blocked != "" {
		lost.holdOwed(b, j, observed, owing, files[file].path, blocked)
		return
	}
	if file < 0 {
		lost.reportOrphans(b)
		return
	}
	targets = append(targets, lost.cutTurns(b, observed, file)...)
	lost.reportUnanswered(b, targets)
	path := files[file].path
	lostCount := len(targets)
	var leaf json.RawMessage
	if repaired := lost.repairedRows(targets, owing, file); len(repaired) > 0 {
		var gaps []lostRowTarget
		gaps, leaf = lost.continuity(b.log.Printf, files[file], targets, repaired, b.cfg.SessionID)
		targets = append(targets, gaps...)
	}
	var due []string
	for _, t := range targets {
		due = append(due, t.observed)
	}
	if len(targets) > 0 {
		if err := j.Append(JournalRecord{Kind: JournalRepairOwed, Rows: due, Path: path}); err != nil {
			b.log.Printf("the start writes no lost row: the repair it owes cannot be recorded first: %v", err)
			return
		}
	}
	if len(targets) > 0 || leaf != nil {
		lines := make([]json.RawMessage, 0, len(targets)+1)
		for _, t := range targets {
			lines = append(lines, t.line)
		}
		if leaf != nil {
			lines = append(lines, leaf)
		}
		if lostCount > 0 {
			b.log.Printf("the start writes %d lost rows into %s before Claude Code starts, each labelled as Legion's, from the rows Claude Code showed on its stdout", lostCount, path)
		}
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
	if gaps, leaf := after.continuity(nil, reread, nil, wrote, b.cfg.SessionID); len(gaps) > 0 || leaf != nil {
		b.log.Printf("a read of %s holds the repaired rows, and lacks a gap row or Legion's last-prompt row that Claude Code's resume of it needs, and the repair stays owed", path)
		return
	}
	if err := j.Append(JournalRecord{Kind: JournalRepairDone, Rows: wrote, Path: path, Size: reread.size}); err != nil {
		b.log.Printf("the lost rows are in %s, and the repair's record is not durable, so the next start records it: %v", path, err)
		return
	}
	b.log.Printf("the lost rows are repaired: a read of %s holds each after its parent", path)
}

// repairedRows is the uuid of each row the repair writes, targets, and of each row an open repair
// of the journal names, owing, that the repair's file holds or the repair writes.
func (l *lostRows) repairedRows(targets []lostRowTarget, owing map[string]bool, file int) []string {
	rows := make([]string, 0, len(targets)+len(owing))
	for _, t := range targets {
		rows = append(rows, t.uuid)
	}
	for _, o := range orderedKeys(owing) {
		if row, at, ok := l.resolve(o); ok && at == file && !slices.Contains(rows, row) {
			rows = append(rows, row)
		}
	}
	return rows
}

// continuity is what the repair writes after targets, the rows it writes into f: the gap rows
// (gapRows), so a resume reaches the repaired rows, those of repaired, and the last-prompt row
// (leafRow), so Claude Code resumes f as it would have resumed the file had no row been lost,
// where that file resumes a conversation, nil where it needs none. What Claude Code does with the
// file decides first, both as it stood before the repair, without the repair's own rows
// (beforeRepair), which a start that finishes a repair a crash cut short finds in f already, and
// with them. Where the file before the repair resumes no earlier row, as after a person's own
// clear, the repaired rows end that, so the repair writes no gap row and, after them, a last-prompt
// row naming no row, so Claude Code still takes the next Send in a fresh conversation, unless f
// ends with such a row of its own after them already. Where Claude Code's resume exits both before
// the repair and with its rows, the repair writes neither, since only a resume reads them. Neither
// alone decides that: the repaired rows can end an exit, as where they rest on the row with no time
// it would resume from, and they can make one, as where they move the resume onto a row below them
// with no time that parses, an exit of the repair's own that its last-prompt row ends. logf says
// what it writes and what it leaves as it is; a read that checks a written repair passes none.
func (l *lostRows) continuity(logf func(string, ...any), f transcriptFileRows, targets []lostRowTarget, repaired []string, session string) ([]lostRowTarget, json.RawMessage) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	own := make(map[string]bool, len(repaired))
	for _, u := range repaired {
		own[u] = true
	}
	planned := make([]repairRow, 0, len(targets))
	for _, t := range targets {
		if r, ok := parseRepairRow(t.line); ok {
			planned = append(planned, r)
		}
	}
	base, wrote := beforeRepair(f, own)
	before := newClaudeResume(base, nil)
	c := newClaudeResume(f, planned)
	_, was := before.leaf()
	_, outcome := c.leaf()
	switch {
	case was == resumesEmpty && outcome == resumesEmpty:
		return nil, nil
	case was == resumesEmpty:
		data, err := json.Marshal(leafRowOut{Type: "last-prompt", Explicit: true, SessionID: session, Legion: repairLabel{Repair: labelLeaf}})
		if err != nil {
			return nil, nil
		}
		logf("%s ends with a last-prompt row that names no row, so Claude Code takes the next Send in a fresh conversation, as after a person's clear; the start writes no gap row, and after the repaired rows, which would end that, Legion's last-prompt row naming no row", f.path)
		return nil, data
	case outcome == resumeExits && was == resumeExits:
		logf("Claude Code's resume of %s finds no conversation and exits, with the repaired rows and without them, since the row it would resume from has no time that parses, so the start writes no gap row and no last-prompt row, which only a resume reads", f.path)
		return nil, nil
	}
	gaps := l.gapRows(logf, c, f.path, session)
	need := make(map[string]bool)
	for _, u := range repaired {
		if i, ok := c.held(u); ok && (c.rows[i].Type == "user" || c.rows[i].Type == "assistant") {
			need[u] = true
		}
	}
	if len(need) == 0 {
		return gaps, nil
	}
	first := slices.IndexFunc(c.rows, func(r *repairRow) bool { return wroteRow(r, own) })
	_, alone := c.leafWith(slices.DeleteFunc(slices.Clone(c.prompts), func(p lastPrompt) bool { return p.ofRepair(first) }))
	back := slices.DeleteFunc(wrote, func(r repairRow) bool { return r.gap() })
	return gaps, leafRow(logf, c, first, before, l.neverLost(base, append(back, planned...)), alone == resumeExits, f.path, need, session)
}

// wroteRow is whether r is a row the repair of own wrote: one of own labelled as Legion's.
func wroteRow(r *repairRow, own map[string]bool) bool {
	return r.Legion != nil && own[r.UUID]
}

// ofRepair is whether p is a last-prompt row of the repair whose first row in the file is the one
// at first, in the count of rows p.at counts (wroteRow), -1 where the file holds none: one labelled
// as Legion's after that row, where the repair writes its last-prompt row. Legion's last-prompt
// rows before it are an earlier repair's, which Claude Code may have moved past since.
func (p lastPrompt) ofRepair(first int) bool {
	return p.ours && first >= 0 && p.at > first
}

// beforeRepair is f as it stood before the repair, and the rows of own the repair wrote into it,
// those labelled as Legion's, gap rows among them, which it leaves out of f, with the repair's
// last-prompt rows (ofRepair).
func beforeRepair(f transcriptFileRows, own map[string]bool) (transcriptFileRows, []repairRow) {
	g := transcriptFileRows{path: f.path, rows: make([]repairRow, 0, len(f.rows))}
	first := slices.IndexFunc(f.rows, func(r repairRow) bool { return wroteRow(&r, own) })
	var wrote []repairRow
	next := 0
	prompts := func(upTo int) {
		for ; next < len(f.prompts) && f.prompts[next].at <= upTo; next++ {
			if p := f.prompts[next]; !p.ofRepair(first) {
				p.at = len(g.rows)
				g.prompts = append(g.prompts, p)
			}
		}
	}
	for i, r := range f.rows {
		prompts(i)
		if wroteRow(&r, own) {
			wrote = append(wrote, r)
			continue
		}
		g.rows = append(g.rows, r)
	}
	prompts(len(f.rows))
	return g, wrote
}

// neverLost is Claude Code's read of the file as it would stand had no row been lost: base, the
// file before the repair, with rows, those the repair writes back, where Claude Code wrote them,
// each after its parent and the rows that follow that parent at or before its own time, so before
// the rows Claude Code wrote after it; and, for each row of base whose parent no source keeps
// (orphans), a row of that parent's uuid 1ms before it, resting on the row a gap row would rest on
// (gapParent): the closing row of a turn Claude Code never shows, which the lost write took.
func (l *lostRows) neverLost(base transcriptFileRows, rows []repairRow) *claudeResume {
	f := transcriptFileRows{path: base.path, rows: slices.Clone(base.rows), prompts: slices.Clone(base.prompts)}
	insert := func(at int, r repairRow) {
		f.rows = slices.Insert(f.rows, at, r)
		for i := range f.prompts {
			if f.prompts[i].at > at {
				f.prompts[i].at++
			}
		}
	}
	for _, r := range rows {
		at := len(f.rows)
		if p := slices.IndexFunc(f.rows, func(x repairRow) bool { return x.UUID == r.parent() }); p >= 0 {
			at = p + 1
			for t, err := time.Parse(time.RFC3339Nano, r.timestamp()); err == nil && at < len(f.rows); at++ {
				if u, err := time.Parse(time.RFC3339Nano, f.rows[at].timestamp()); err != nil || u.After(t) {
					break
				}
			}
		}
		insert(at, r)
	}
	c := newClaudeResume(f, nil)
	type closing struct {
		before string
		row    repairRow
	}
	var closings []closing
	for _, i := range l.orphans(c) {
		if j, ok := gapParent(c, i); ok {
			r := c.rows[i]
			parent, at := c.rows[j].UUID, transcriptTime(time.UnixMilli(c.ms[i]-1))
			closings = append(closings, closing{r.UUID, repairRow{Type: "system", UUID: r.parent(), ParentUUID: &parent, Timestamp: &at}})
		}
	}
	for _, s := range closings {
		insert(slices.IndexFunc(f.rows, func(x repairRow) bool { return x.UUID == s.before }), s.row)
	}
	return newClaudeResume(f, nil)
}

// gapRowOf is the uuid of the gap row before row.
func gapRowOf(row string) string {
	return uuid.NewSHA1(gapSpace, []byte(row)).String()
}

// orphans is the index of each main row of c of Claude Code's own whose parent no source keeps:
// not the transcript, the rows the repair writes or the journal's observed rows.
func (l *lostRows) orphans(c *claudeResume) []int {
	var orphans []int
	for i, r := range c.rows {
		p := r.parent()
		if _, kept := c.held(p); c.at[r.UUID] != i || r.IsSidechain || r.Legion != nil || p == "" || kept || l.observed[p] {
			continue
		}
		orphans = append(orphans, i)
	}
	return orphans
}

// gapParent is the row a gap row before the row at o rests on: the row Claude Code's step back
// would go on from with no limit in time, the closest at or before the row that does not descend
// from it; none where the row has no time that parses.
func gapParent(c *claudeResume, o int) (int, bool) {
	return c.stepBack(o, c.below(c.rows[o].UUID), -1)
}

// gapRowOut is a gap row as the repair writes it, in the layout of Claude Code's informational
// system rows.
type gapRowOut struct {
	ParentUUID  string      `json:"parentUuid"`
	IsSidechain bool        `json:"isSidechain"`
	UserType    string      `json:"userType"`
	CWD         string      `json:"cwd,omitempty"`
	SessionID   string      `json:"sessionId"`
	GitBranch   string      `json:"gitBranch,omitempty"`
	Type        string      `json:"type"`
	Subtype     string      `json:"subtype"`
	Content     string      `json:"content"`
	Level       string      `json:"level"`
	IsMeta      bool        `json:"isMeta"`
	UUID        string      `json:"uuid"`
	Timestamp   string      `json:"timestamp"`
	Legion      repairLabel `json:"legion"`
}

// gapRows is a gap row before each row of c whose parent no source keeps (orphans), and that no
// row lies within claudeResumeStep before, where Claude Code's resume would end. Claude Code writes
// rows it never shows on its stdout, a turn's closing stop-hook summary, a hook's note, a token
// reminder or a made-up answer among them, and a failed write can lose one while the rows after it
// reach the file; a resume then holds none of the rows before the gap, the repaired ones among
// them. The gap row, a system row under a uuid of Legion's own, rests on the row Claude Code's step
// back would go on from with no limit in time (gapParent), and its time is 1 ms before the row's,
// so the step back finds it. The rows are taken in time order, each step back seeing the gap rows
// planned before it; one the transcript holds already is not written again, and makes the step
// back reach.
func (l *lostRows) gapRows(logf func(string, ...any), c *claudeResume, path, session string) []lostRowTarget {
	orphans := l.orphans(c)
	slices.SortStableFunc(orphans, func(x, y int) int { return cmp.Compare(c.ms[x], c.ms[y]) })
	var gaps []lostRowTarget
	for _, o := range orphans {
		r := c.rows[o]
		id := gapRowOf(r.UUID)
		if _, written := c.held(id); written {
			continue
		}
		if !c.timed[o] {
			logf("row %s of %s names parent %s, which no source keeps, and holds no time a resume can step back from, so the start writes no gap row before it", r.UUID, path, r.parent())
			continue
		}
		before, ok := gapParent(c, o)
		switch {
		case !ok:
			logf("row %s of %s names parent %s, which no source keeps, and no row lies before it in time, so the start writes no gap row before it", r.UUID, path, r.parent())
			continue
		case c.ms[o]-c.ms[before] <= claudeResumeStep:
			continue
		}
		parent := c.rows[before]
		out := gapRowOut{ParentUUID: parent.UUID, UserType: "external", CWD: parent.CWD, SessionID: session, GitBranch: parent.GitBranch, Type: "system",
			Subtype: "informational", Content: gapRowText, Level: "info", UUID: id, Timestamp: transcriptTime(time.UnixMilli(c.ms[o] - 1)),
			Legion: repairLabel{Repair: labelGapRow, Missing: r.parent()}}
		data, err := json.Marshal(out)
		g := new(repairRow)
		if err != nil || json.Unmarshal(data, g) != nil {
			continue
		}
		c.add(g)
		gaps = append(gaps, lostRowTarget{observed: id, uuid: id, parent: parent.UUID, line: data, cwd: parent.CWD, gitBranch: parent.GitBranch, timestamp: out.Timestamp})
		logf("the start writes Legion's gap row %s into %s before row %s, whose parent %s no source keeps: Claude Code's resume goes on past a missing parent only to a row at most 5s before it, and the closest is row %s, %s before; the gap row rests on that row 1ms before row %s, so a resume holds the rows before the gap; the missing row stays lost; producer: Claude Code, which writes a turn's closing summary, a hook's note, a token reminder or a made-up answer and never shows it on its stdout",
			id, path, r.UUID, r.parent(), parent.UUID, time.Duration(c.ms[o]-c.ms[before])*time.Millisecond, r.UUID)
	}
	return gaps
}

// leafRowOut is a last-prompt row as the repair writes it, in the layout Claude Code writes one
// with no prompt in: naming a row, explicit where Claude Code would move a row's leaf on, or,
// explicit, naming none.
type leafRowOut struct {
	Type      string      `json:"type"`
	LeafUUID  *string     `json:"leafUuid"`
	Explicit  bool        `json:"explicit,omitempty"`
	SessionID string      `json:"sessionId"`
	Legion    repairLabel `json:"legion"`
}

// leafRow is the last-prompt row the repair writes, labelled as Legion's, so Claude Code resumes
// the repaired file, c, as it would have resumed the file had no row been lost (never, neverLost):
// naming the row that file resumes from, where Claude Code's own leaf rule resumes c from another.
// The repaired rows stand after rows Claude Code wrote after them, so c's last row can lie on
// another branch than the never-lost file's, which Claude Code resumes from. Where the never-lost
// file resumes no conversation, it names the row the file resumed from before the repair (before)
// where the repaired file, without the repair's last-prompt rows, exits, so the repair moves nobody
// into an exit; and otherwise the newest main user or assistant row of c whose resume holds every
// row of need (rightLeaf), where Claude Code resumes from an older row or tells none. It is nil
// where Claude Code resumes from that row already, where the file holds the repair's own row naming
// it already (ofRepair, after the repair's first row, the one of c at first), and, for rightLeaf's
// row, where Claude Code resumes from a newer row whose resume lacks a repaired row, as after a
// person went back in the conversation: naming an older row would drop the newer ones. A row an
// earlier repair wrote naming it is no such row: Claude Code may have moved past it since. The row
// is explicit where Claude Code would move its leaf on to c's last row, which rests on it
// (claudeResume.leaf), as after Claude Code's own last-prompt row naming a row before the repaired
// rows.
func leafRow(logf func(string, ...any), c *claudeResume, first int, before, never *claudeResume, exits bool, path string, need map[string]bool, session string) json.RawMessage {
	resumed, _ := c.leaf()
	target, why := "", ""
	if leaf, out := never.leaf(); leaf != "" && out == resumesRows {
		target, why = leaf, "the file as it would stand had no row been lost resumes from it"
	} else if own, was := before.leaf(); own != "" && was == resumesRows && exits {
		target, why = own, "the file resumed from it before the repair, and it would resume no conversation had no row been lost"
	}
	if target == "" {
		right := c.rightLeaf(need)
		if right == "" {
			logf("no user or assistant row of %s has a resume that holds every repaired row, so the start writes no last-prompt row; consequence: a resume lacks some of them", path)
			return nil
		}
		if resumed != "" && resumed != right && c.newer(resumed, right) {
			logf("Claude Code's leaf rule resumes %s from row %s, newer than row %s, the newest row whose resume holds every repaired row, so the start writes no last-prompt row; consequence: a resume lacks repaired rows", path, resumed, right)
			return nil
		}
		target, why = right, "it is the newest row whose resume holds every repaired row"
	}
	switch {
	case resumed == target:
		return nil
	case slices.ContainsFunc(c.prompts, func(p lastPrompt) bool { return p.ofRepair(first) && p.leaf == target }):
		logf("%s holds Legion's last-prompt row naming row %s already, and Claude Code's leaf rule resumes from row %s; the start writes that row once", path, target, cmpOr(resumed, "none"))
		return nil
	}
	row, how := leafRowOut{Type: "last-prompt", LeafUUID: &target, SessionID: session, Legion: repairLabel{Repair: labelLeaf}}, ""
	if leaf, _ := c.leafWith(append(slices.Clip(c.prompts), lastPrompt{named: true, leaf: target, at: len(c.rows)})); leaf != target {
		row.Explicit, how = true, ", explicit, since Claude Code moves a last-prompt row's leaf on to the file's last row where that row rests on it, unless the row is an explicit one with no row after it"
	}
	data, err := json.Marshal(row)
	if err != nil {
		return nil
	}
	logf("the start writes Legion's last-prompt row naming row %s into %s%s: Claude Code's leaf rule resumes the repaired file from row %s, and %s", target, path, how, cmpOr(resumed, "none"), why)
	return data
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
// uuid, and the rows of each block line's prefix (blockRow); the fold each delivery's uuid names;
// the answer that holds each tool call, the calls of each observed answer line and of each block
// line's prefix, and the calls a transcript row or an observed row answers; the turn of each
// observed row and the turns a result sealed; the rows Claude Code showed (observed); the rows it
// plans to write; and the rows it could not place.
type lostRows struct {
	files      []transcriptFileRows
	present    map[string]int
	byPrefix   map[string][]string
	rowOf      map[string]repairRow
	folds      map[string]string
	answers    map[string]string
	calls      map[string][]string
	blockCalls map[string][]string
	results    map[string]bool
	turnOf     map[string][]JournalAttempt
	sealed     map[JournalAttempt]bool
	observed   map[string]bool
	written    map[string]lostRowTarget
	placed     map[string]int
	unplaced   map[string]bool
}

func newLostRows(files []transcriptFileRows, observed []JournalRecord) *lostRows {
	l := &lostRows{files: files, present: make(map[string]int), byPrefix: make(map[string][]string), rowOf: make(map[string]repairRow), folds: make(map[string]string),
		answers: make(map[string]string), calls: make(map[string][]string), blockCalls: make(map[string][]string), results: make(map[string]bool),
		turnOf: make(map[string][]JournalAttempt), observed: make(map[string]bool), written: make(map[string]lostRowTarget), placed: make(map[string]int),
		unplaced: make(map[string]bool)}
	for i, f := range files {
		for _, r := range f.rows {
			if _, seen := l.present[r.UUID]; !seen && len(r.UUID) == 36 {
				l.byPrefix[r.UUID[:24]] = append(l.byPrefix[r.UUID[:24]], r.UUID)
			}
			l.present[r.UUID], l.rowOf[r.UUID] = i, r
			if r.Type == "attachment" && r.Attachment.Type == "queued_command" && r.Attachment.SourceUUID != "" {
				l.folds[r.Attachment.SourceUUID] = r.UUID
			}
			for _, id := range r.Message.Content.results {
				l.results[id] = true
			}
		}
	}
	for _, o := range observed {
		l.observed[o.RowUUID] = true
		l.turnOf[o.RowUUID] = o.Handovers
		var row stdoutRow
		if json.Unmarshal(o.Line, &row) != nil {
			continue
		}
		for _, block := range repairBlocksIn(row.Message) {
			switch {
			case o.Shown == observedAssistant && block.Type == "tool_use" && block.ID != "":
				l.answers[block.ID] = o.RowUUID
				if !slices.Contains(l.calls[o.RowUUID], block.ID) {
					l.calls[o.RowUUID] = append(l.calls[o.RowUUID], block.ID)
					if prefix, line := blockLinePrefix(o.RowUUID); line {
						l.blockCalls[prefix] = append(l.blockCalls[prefix], block.ID)
					}
				}
			case o.Shown == observedToolResult && block.Type == "tool_result" && block.ToolUseID != "":
				l.results[block.ToolUseID] = true
			}
		}
	}
	return l
}

// resultSealed is the attempts of each turn records hold a sealed record of that a result ended,
// not Claude Code's drained exit (sealedByExit).
func resultSealed(records []JournalRecord) map[JournalAttempt]bool {
	sealed := make(map[JournalAttempt]bool)
	for _, r := range records {
		if r.Kind == JournalSealed && r.Cause != sealedByExit {
			for _, a := range r.Handovers {
				sealed[a] = true
			}
		}
	}
	return sealed
}

// resolve is the uuid of the transcript row an observed row's uuid stands for, and its file: the
// row of that uuid, the fold that names it as its source, the row the repair plans for it, or the
// one row a block line stands for (blockRow).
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
	row, file, ok, _ := l.blockRow(observed)
	return row, file, ok
}

// blockLinePrefix is the first 24 characters of line where line is the uuid Claude Code gives one
// block of a message of several blocks, an answer or a user row: the row's uuid cut to those
// characters, then the block's index in hex, padded with zeros to 12 characters. The attempts of
// one Dispatch message share those characters too, differing in their low 31 bits (familyOf), so
// the index's form tells a block line from them.
func blockLinePrefix(line string) (string, bool) {
	if len(line) != 36 || line[24:32] != "00000000" {
		return "", false
	}
	for _, c := range line[32:] {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return "", false
		}
	}
	return line[:24], true
}

// blockRow is the transcript row a block line stands for, and its file. Claude Code shows each
// block of a message of several blocks on a line of its own (blockLinePrefix); such a message is
// one row, as on the non-streaming fallback, which answers with the whole response at once. So a
// block line no row of its own carries stands for the one row whose uuid shares its first 24
// characters. why names the rows where more than one does, which leaves the line's row unknown.
func (l *lostRows) blockRow(line string) (row string, file int, ok bool, why string) {
	prefix, block := blockLinePrefix(line)
	if !block {
		return "", 0, false, ""
	}
	if _, own := l.present[line]; own {
		return "", 0, false, ""
	}
	switch rows := l.byPrefix[prefix]; len(rows) {
	case 0:
		return "", 0, false, ""
	case 1:
		return rows[0], l.present[rows[0]], true, ""
	default:
		return "", l.present[rows[0]], false, fmt.Sprintf("rows %s of the transcript share the first 24 characters of row %s, which Claude Code showed as a block of one of them", strings.Join(rows, ", "), line)
	}
}

// missing is whether the transcript lacks o's row: a block line's row holds it (blockRow), where a
// row shares its prefix. An echo is a replay of a frame, one line under the frame's uuid.
func (l *lostRows) missing(o JournalRecord) bool {
	switch o.Shown {
	case observedFold:
		_, ok := l.folds[o.RowUUID]
		return !ok
	case observedEcho:
		_, ok := l.present[o.RowUUID]
		return !ok
	}
	if _, ok := l.present[o.RowUUID]; ok {
		return false
	}
	prefix, block := blockLinePrefix(o.RowUUID)
	return !block || len(l.byPrefix[prefix]) == 0
}

// shown is whether Claude Code showed the transcript row of uuid on its stdout, by the journal's
// observed rows: the row of an observed uuid, a fold of an observed delivery, or a row an observed
// block line may stand for (blockRow).
func (l *lostRows) shown(uuid string) bool {
	if l.observed[uuid] {
		return true
	}
	if r := l.rowOf[uuid]; r.Type == "attachment" && r.Attachment.SourceUUID != "" && l.observed[r.Attachment.SourceUUID] {
		return true
	}
	for o := range l.observed {
		if prefix, block := blockLinePrefix(o); block && len(uuid) == 36 && uuid[:24] == prefix {
			return true
		}
	}
	return false
}

// plan is the rows the repair writes, in the order Claude Code showed them, and the file they go
// into, -1 where it writes none. Each row goes after the parent it resolves; a row after a call a
// kill cut goes after that call's result row (closeCalls); a row whose shown predecessor is in no
// source goes after the transcript's own chain end (ownChainEnd). One whose parent resolves to no
// row, or to a row of another file than the first one's, is not written and is reported. Where a
// chain the parent is found by forks or cannot be read (chainEnd), it plans nothing and says why
// (blocked), with that chain's file.
func (l *lostRows) plan(b *bridge, observed []JournalRecord) (targets []lostRowTarget, target int, blocked string) {
	slices.SortStableFunc(observed, func(x, y JournalRecord) int { return int(x.Seq) - int(y.Seq) })
	target = -1
	seen := make(map[string]bool)
	// anchor is the newest observed row placed so far, in the transcript or among the planned rows,
	// and its file.
	anchor, anchorFile, anchorPlanned := "", -1, false
	for _, o := range observed {
		if seen[o.RowUUID] || !l.missing(o) {
			seen[o.RowUUID] = true
			if at, file, ok := l.resolve(o.RowUUID); ok {
				anchor, anchorFile, anchorPlanned = at, file, false
			}
			continue
		}
		seen[o.RowUUID] = true
		var row stdoutRow
		if err := json.Unmarshal(o.Line, &row); err != nil {
			l.report(b, o, "its line cannot be read: "+err.Error())
			continue
		}
		parent, source, file, ok, why := l.parentOf(o, row)
		unrecorded := !ok && why == "" && o.Row != "" && !l.observed[o.Row]
		if unrecorded {
			var known bool
			parent, file, why, known = l.ownChainEnd(anchor, anchorFile, anchorPlanned, target)
			ok, source = known && why == "", labelChainEnd
			if why != "" {
				why = "the row Claude Code showed before it, " + o.Row + ", is in no source, and the transcript's own chain end cannot be told: " + why
			}
		}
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
		if source == "observed" {
			if cut := l.closeCalls(b, o.Row, parent, file); len(cut) > 0 {
				targets = append(targets, cut...)
				parent = cut[len(cut)-1].uuid
			}
		}
		t, err := l.line(b, o, row, parent, source)
		if err != nil {
			l.report(b, o, err.Error())
			continue
		}
		l.written[o.RowUUID], l.placed[o.RowUUID] = t, file
		targets = append(targets, t)
		anchor, anchorFile, anchorPlanned = t.uuid, file, true
		if unrecorded {
			l.reportUnrecorded(b, o, parent)
		}
	}
	if target < 0 && len(l.files) > 0 {
		// Nothing to write: a repair a crash cut short after its last row is finished in the file
		// that holds the rows it owed.
		target = 0
	}
	return targets, target, ""
}

// ownChainEnd is the row a turn whose shown predecessor is in no source rests on, and its file: the
// transcript's own chain end, the newest row nothing rests on. A row this repair plans (planned)
// ends the file it goes into. Otherwise the end is found by the single-chain rule (chainEnd) from
// anchor, the newest row of the transcript the observed rows place before the turn, or from the
// file's last chain row where none does, and must be that file's last chain row; why says where
// the chain forks, a line on it cannot be read, or it ends elsewhere. known is false where no file
// can be told, no row placed so far names one and the session has other than one main transcript
// file, or the file holds no row of the conversation.
func (l *lostRows) ownChainEnd(anchor string, file int, planned bool, target int) (end string, at int, why string, known bool) {
	if planned {
		return anchor, file, "", true
	}
	if file < 0 {
		file = target
	}
	if file < 0 && len(l.files) == 1 {
		file = 0
	}
	if file < 0 {
		return "", -1, "", false
	}
	f := l.files[file]
	leaf := f.leaf()
	if leaf == "" {
		return "", file, "", false
	}
	from := cmpOr(anchor, leaf)
	end, why = f.chainEnd(from, l.shown)
	if why == "" && end != leaf {
		why = fmt.Sprintf("the chain from row %s of %s ends at row %s, not at the file's newest row nothing rests on, %s", from, f.path, end, leaf)
	}
	return end, file, why, true
}

// reportUnrecorded logs that o's row rests on the transcript's own chain end, parent, because the
// row Claude Code showed before it is in no source: the rows of the turn that ends at that row,
// which holds no hand-over and so is not recorded, are not written.
func (l *lostRows) reportUnrecorded(b *bridge, o JournalRecord, parent string) {
	b.log.Printf("the start writes lost row %s on the transcript's own chain end, row %s: the row Claude Code showed before it, %s, is in no source, not the transcript and not the journal's observed rows, so the rows of the turn that ends at row %s are not written; producer: Claude Code's rows of a turn that holds no hand-over, the agent's own or a plugin's, which the bridge does not record; sources inspected: the restored transcript and the journal's observed rows; consequence: the view, its reload and history and the resumed agent lack that turn, the accepted loss of a turn with no hand-over",
		o.RowUUID, parent, o.Row, o.Row)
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
	if o.Shown == observedToolResult {
		for _, block := range repairBlocksIn(row.Message) {
			if answer, known := l.answers[block.ToolUseID]; block.Type == "tool_result" && known {
				if parent, file, ok := l.resolve(answer); ok {
					return parent, "tool_use", file, true, ""
				}
			}
		}
	}
	parent, file, ok = l.resolve(o.Row)
	if !ok {
		if _, at, _, why := l.blockRow(o.Row); why != "" {
			return "", "observed", at, false, why
		}
	}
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
	ToolDenialKind          string          `json:"toolDenialKind,omitempty"`
	SourceToolAssistantUUID string          `json:"sourceToolAssistantUUID,omitempty"`
	Origin                  json.RawMessage `json:"origin,omitempty"`
	UUID                    string          `json:"uuid"`
	Timestamp               string          `json:"timestamp"`
	Legion                  repairLabel     `json:"legion"`
}

// line is the row the repair writes for o, whose line is row, after parent.
func (l *lostRows) line(b *bridge, o JournalRecord, row stdoutRow, parent, source string) (lostRowTarget, error) {
	cwd, gitBranch, _ := l.placeOf(parent)
	out := lostRowOut{ParentUUID: parent, UserType: "external", CWD: cwd, SessionID: b.cfg.SessionID, GitBranch: gitBranch,
		Message: row.Message, UUID: row.UUID, Timestamp: cmpOr(row.Timestamp, transcriptTime(o.At)),
		Legion: repairLabel{Repair: labelLostRow, Row: o.Shown, Parent: source}}
	switch o.Shown {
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
		return lostRowTarget{}, fmt.Errorf("its line shows %q, which the repair does not write", o.Shown)
	}
	data, err := json.Marshal(out)
	if err != nil {
		return lostRowTarget{}, err
	}
	return lostRowTarget{observed: o.RowUUID, uuid: out.UUID, parent: parent, line: data, cwd: cwd, gitBranch: gitBranch, timestamp: out.Timestamp}, nil
}

// placeOf is the working directory, branch and time of row, a planned row or one of the transcript,
// which a row resting on it carries too where its line names none.
func (l *lostRows) placeOf(row string) (cwd, gitBranch, timestamp string) {
	if t, ok := l.written[l.observedOf(row)]; ok {
		return t.cwd, t.gitBranch, t.timestamp
	}
	r := l.rowOf[row]
	return r.CWD, r.GitBranch, r.timestamp()
}

// closeCalls is the result row Claude Code writes for each call of answer, an observed answer, that
// a kill cut: no result sealed the answer's turn, and no transcript row or observed row answers the
// call. Claude Code writes that row, in its own interrupted form, when it resumes the turn, and
// never shows it on its stdout, so where its write failed no source keeps it; and it leaves a call
// with no result out of the next model request. Each row, labelled as Legion's, gets a uuid of
// Legion's own derived from its call, the time of the row it rests on, and rests on parent, or on
// the result row before it; the planned rows go into file.
func (l *lostRows) closeCalls(b *bridge, answer, parent string, file int) []lostRowTarget {
	turn := l.turnOf[answer]
	if len(turn) == 0 || slices.ContainsFunc(turn, func(a JournalAttempt) bool { return l.sealed[a] }) {
		return nil
	}
	answerRow, _, ok := l.resolve(answer)
	if !ok {
		return nil
	}
	result, err := json.Marshal(cutCallText)
	if err != nil {
		return nil
	}
	// A block line's answer is one row whose calls Claude Code showed across its block lines.
	calls := l.calls[answer]
	if _, planned := l.written[answer]; !planned {
		if row, _, block, _ := l.blockRow(answer); block && row == answerRow {
			calls = l.blockCalls[answer[:24]]
		}
	}
	var cut []lostRowTarget
	for _, call := range calls {
		if l.results[call] {
			continue
		}
		message, err := json.Marshal(map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "content": cutCallText, "is_error": true, "tool_use_id": call}}})
		if err != nil {
			return cut
		}
		source := "tool_use"
		if parent != answerRow {
			source = "observed"
		}
		cwd, gitBranch, at := l.placeOf(parent)
		id := uuid.NewSHA1(cutCallSpace, []byte(call)).String()
		data, err := json.Marshal(lostRowOut{ParentUUID: parent, UserType: "external", CWD: cwd, SessionID: b.cfg.SessionID, GitBranch: gitBranch, Type: "user",
			Message: message, ToolUseResult: result, ToolDenialKind: "interrupted", SourceToolAssistantUUID: answerRow, UUID: id, Timestamp: at,
			Legion: repairLabel{Repair: labelLostRow, Row: labelCutCall, Parent: source}})
		if err != nil {
			return cut
		}
		t := lostRowTarget{observed: id, uuid: id, parent: parent, line: data, cwd: cwd, gitBranch: gitBranch, timestamp: at}
		l.written[id], l.placed[id], l.results[call] = t, file, true
		cut = append(cut, t)
		b.log.Printf("the start writes Legion's labelled result row %s for call %s of row %s, in the interrupted form Claude Code writes for a call a kill cut when it resumes the turn: no result ended the turn, and neither the transcript nor the journal's observed rows hold a result of the call; the person's view, its reload and history and the resumed agent hold the call with that result",
			id, call, answerRow)
		parent = id
	}
	return cut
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
	b.log.Printf("the start writes no lost row %s: %s; producer: Claude Code's %s row; sources inspected: the restored transcript and the journal's observed rows; consequence: the view and a resume lack it, and that row fails until it is reviewed", o.RowUUID, why, o.Shown)
}

// reportUnanswered logs each row the repair writes on an answer whose tool calls no result in the
// transcript or among the rows it writes answers: calls the journal does not show a kill cut, so
// the repair writes no result row for them (closeCalls). Claude Code writes rows for an interrupted
// tool call when it resumes a turn a kill cut during the call, and never shows them on its stdout,
// so where their write failed no source keeps them, and Claude Code leaves a call with no result
// out of the next model request: the row the repair writes rests on the call, or, where the repair
// ends that turn, its interrupt row stands in their place.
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
		b.log.Printf("the start finds rows missing that no source keeps: Claude Code's interrupted-tool rows for call %s of row %s, and the journal does not show that a kill cut the call, so the start writes no result in their place; producer: Claude Code, which writes them when it resumes a turn that a kill cut during a tool call, and never shows them on its stdout; sources inspected: the restored transcript and the journal's observed rows; consequence: the person's view, its reload and history show the call with no result, the resumed agent loses the call as well as its result, since Claude Code leaves a call with no result out of the next model request, and the resumed session holds %s; that row fails until it is reviewed",
			strings.Join(open, ", "), t.parent, holds)
	}
}

// reportOrphans logs each row of Claude Code's own whose parent no file holds and no repair wrote:
// a row Claude Code writes and never shows on its stdout, a reminder, an attachment, a notice or a
// marker, was lost, and no source keeps it. A resume stops at a row with no time, which it cannot
// step back from; past any other it goes on through the gap row a repair wrote before it, or to a
// row at most claudeResumeStep before it, and otherwise stops there.
func (l *lostRows) reportOrphans(b *bridge) {
	for _, f := range l.files {
		var c *claudeResume
		for _, r := range f.rows {
			parent := r.parent()
			if r.IsSidechain || r.Legion != nil || parent == "" {
				continue
			}
			if _, ok := l.present[parent]; ok {
				continue
			}
			if c == nil {
				c = newClaudeResume(f, nil)
			}
			i, held := c.held(r.UUID)
			gap, gapped := l.rowOf[gapRowOf(r.UUID)]
			consequence := "a resume and the view stop at row " + r.UUID + " and lose the conversation before it"
			switch {
			case held && !c.timed[i]:
				consequence = "row " + r.UUID + " holds no time to step back from, so a resume and the view stop at it and lose the conversation before it"
			case gapped && gap.gap():
				consequence = "the row is lost, and a resume and the view go on past it through Legion's gap row " + gap.UUID + " to row " + gap.parent()
			case held:
				if j, ok := c.stepBack(i, map[string]bool{r.UUID: true}, claudeResumeStep); ok {
					consequence = "the row is lost, and a resume and the view go on past it to row " + c.rows[j].UUID + ", at most 5s before it"
				}
			}
			b.log.Printf("row %s of %s names parent %s, which no source keeps; producer: Claude Code, which writes such a row, a reminder, an attachment, a notice or a marker, and never shows it on its stdout; sources inspected: the restored transcript and the journal's observed rows; consequence: %s, and that row fails until it is reviewed", r.UUID, f.path, parent, consequence)
		}
	}
}

// cutTurns is the interrupt row a stop leaves, labelled as Legion's, after the last row of each
// turn of observed that no sealed record of a result names (sealedByExit), where a repair writes
// that row or wrote it, it lies in the repair's file, and no row rests on it but the result rows
// of its cut calls: a kill cut such a turn before its result, and a resume shows it stopped, as the
// stopped-turn repair shows a turn a stop cut. Where that last row is an answer whose calls the
// kill cut, the result row of each call (closeCalls) comes first and the interrupt row rests on
// the last of them. A turn a result ended, a failed write lost rows of while Claude Code lived
// among them, gets none.
func (l *lostRows) cutTurns(b *bridge, observed []JournalRecord, file int) []lostRowTarget {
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
		tip := l.pastCutResults(end)
		switch {
		case slices.ContainsFunc(o.Handovers, func(a JournalAttempt) bool { return l.sealed[a] }), !ok, endFile != file, rests[tip]:
			continue
		case !wrote && (present.Legion == nil || present.Legion.Repair != labelLostRow):
			continue
		}
		id := interruptRow(end)
		if _, written := l.present[id]; written {
			continue
		}
		if !wrote {
			planned = lostRowTarget{cwd: present.CWD, gitBranch: present.GitBranch, timestamp: present.timestamp()}
		}
		if results := l.closeCalls(b, o.RowUUID, tip, file); len(results) > 0 {
			cut = append(cut, results...)
			tip = results[len(results)-1].uuid
		}
		message, _ := json.Marshal(map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": interruptedText}}})
		row := repairedRow{ParentUUID: tip, UserType: "external", CWD: planned.cwd, SessionID: b.cfg.SessionID, GitBranch: planned.gitBranch,
			Type: "user", Message: message, UUID: id, Timestamp: planned.timestamp, Legion: repairLabel{Repair: labelLostRow, Row: labelInterrupt}}
		data, err := json.Marshal(row)
		if err != nil {
			continue
		}
		cut = append(cut, lostRowTarget{observed: id, uuid: id, parent: tip, line: data, cwd: planned.cwd, gitBranch: planned.gitBranch, timestamp: planned.timestamp})
	}
	return cut
}

// pastCutResults is the last of the result rows a repair wrote for calls a kill cut that chain from
// row, one resting on the next, or row where none rests on it: a crash after a repair wrote them and
// before the interrupt row leaves that row to rest on the last of them.
func (l *lostRows) pastCutResults(row string) string {
	visited := map[string]bool{row: true}
	for {
		var next []string
		for _, f := range l.files {
			for _, r := range f.rows {
				if r.parent() == row && r.Legion != nil && r.Legion.Repair == labelLostRow && r.Legion.Row == labelCutCall {
					next = append(next, r.UUID)
				}
			}
		}
		if len(next) != 1 || visited[next[0]] {
			return row
		}
		row = next[0]
		visited[row] = true
	}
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
// longest main file, read back from its end, past any gap row (chained), "" where none can be read.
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
			if r, ok := parseRepairRow(data[end+1:]); ok && r.UUID != "" && !r.gap() {
				row, size = r.UUID, info.Size()
				return nil
			}
			data = data[:end+1]
		}
		return nil
	})
	return row
}
