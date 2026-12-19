package claudebridge

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// A frame Claude Code took and a stop targeted, whose rows a crash lost with no model answer,
// output or failed write of its turn recorded after its hand-over, is a stopped take: a replay
// would run again what the person stopped, and with no repair the resumed session lacks the
// frame. The next start writes the frame's stopped turn into the restored transcript before Claude
// Code starts: the frame's own row and the interrupt row a stop leaves, as Claude Code writes a turn
// a stop ended before any model answer, each labelled as Legion's (repairLabel). Recovery then
// finds the frame's row and takes it, and hands nothing over again (recoverTake).
//
// The frame's row follows the parent Claude Code gave it, which the bridge read from the transcript
// after Claude Code took the frame while a stop of its turn was pending and its next result came
// (JournalRecoveryRow). The repair writes only where that parent is the last row of its transcript
// file: so it names no parent that no evidence shows, and never makes its rows the leaf over a row a
// later Claude Code wrote. It writes nothing while a Claude Code process a hand-over names may still
// live. It is done once a read of the synced file holds both rows (JournalRecoveryRepaired); a crash
// before that leaves the next start to finish it, which tells the rows already written by their row
// ids and their label, and writes only the rest.

const (
	// interruptedText is the user row Claude Code writes when a stop ends a turn before a model
	// answers (testdata/interrupt-at-init.jsonl, line 4).
	interruptedText = "[Request interrupted by user]"
	// takenRowTail is how far back from a transcript file's end that row is looked for: it is among
	// the turn's first rows, and the turn has run no further than the stop.
	takenRowTail = 4 << 20
)

// repairSpace is the namespace of the interrupt row's id, a name-based UUID of the frame's row id
// (interruptRow): every start derives the same one, and it is no random id of the kind Claude Code
// gives its rows.
var repairSpace = uuid.MustParse("5f0c2b8e-3d61-4a9e-b7c4-1e8d9a2f6c30")

func interruptRow(frameRow string) string {
	return uuid.NewSHA1(repairSpace, []byte(frameRow)).String()
}

// repairLabel marks a row a repair wrote as Legion's, not Claude Code's: Repair is the repair,
// "stopped_turn" or "lost_row", or the row a lost-row repair writes so a resume holds its rows,
// "gap_row" (labelGapRow) or "leaf" (labelLeaf); Row the row's part, "frame" or "interrupt" of a
// stopped turn, or what the line Claude Code showed of a lost row shows (observedAssistant and its
// kin), or "interrupted_tool", the result row of a call a kill cut (labelCutCall); Parent, for a
// lost row, where its parentUuid comes from: "tool_use", the answer that holds the call a tool
// result answers, as Claude Code links one, "observed", the newest row that chains from the row
// Claude Code showed before it through rows it never shows (chainEnd), or "chain_end", the
// transcript's own chain end where the row shown before it is in no source (ownChainEnd), neither
// of which is a claim of the native parent; DisplayID, for an answer whose line names no message
// id, the stable identity a reader shows it by in place of one; and Missing, for a gap row, the
// parent no source keeps of the row it stands before.
type repairLabel struct {
	Repair    string `json:"repair"`
	Row       string `json:"row,omitempty"`
	Parent    string `json:"parent,omitempty"`
	DisplayID string `json:"display_id,omitempty"`
	Missing   string `json:"missing,omitempty"`
}

const (
	labelStoppedTurn = "stopped_turn"
	labelFrame       = "frame"
	labelInterrupt   = "interrupt"
)

// repairedRow is a row the repair writes, in the layout of Claude Code's user rows. CWD and
// GitBranch are the parent row's, the session's own; no field claims a version or an id of Claude
// Code's.
type repairedRow struct {
	ParentUUID  string          `json:"parentUuid"`
	IsSidechain bool            `json:"isSidechain"`
	UserType    string          `json:"userType"`
	CWD         string          `json:"cwd,omitempty"`
	SessionID   string          `json:"sessionId"`
	GitBranch   string          `json:"gitBranch,omitempty"`
	Type        string          `json:"type"`
	Message     json.RawMessage `json:"message"`
	UUID        string          `json:"uuid"`
	Timestamp   string          `json:"timestamp"`
	Legion      repairLabel     `json:"legion"`
}

// stoppedTake is a frame Claude Code took while a stop of its turn was pending (takenDuringStop):
// its attempt, and the row id of its own transcript row.
type stoppedTake struct {
	attempt JournalAttempt
	row     string
}

// takenDuringStop keeps d, a frame Claude Code took while a stop of its turn is pending, for the
// read of its row after Claude Code's next result (observeTakenRows). Only such a frame can become
// a stopped take with its turn's records in the journal: one taken before a stop has already
// reached a model.
func (b *bridge) takenDuringStop(d delivery) {
	if b.pendingStop == nil || d.id == "" || d.uuid == "" {
		return
	}
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	b.stoppedTakes = append(b.stoppedTakes, stoppedTake{attempt: a, row: cmp.Or(b.rowUUIDs[a], d.uuid)})
}

// observeTakenRows records, apart from the loop, the parent the transcript row of each frame
// takenDuringStop kept names (JournalRecoveryRow), in a read that starts once a result of Claude
// Code's is read: as for a frame it answered without an echo (result), the rows of a turn are in
// the transcript by its result.
func (b *bridge) observeTakenRows() {
	if len(b.stoppedTakes) == 0 {
		return
	}
	takes, j, cfg, logger := b.stoppedTakes, b.journal, b.cfg, b.log
	b.stoppedTakes = nil
	if j == nil {
		return
	}
	go func() {
		for _, take := range takes {
			why := "its recovery record is not durable"
			parent, found, err := cfg.findTakenRow(take.row)
			switch {
			case err != nil:
				why = fmt.Sprintf("the transcript cannot be read for its row: %v", err)
			case !found:
				why = "the transcript holds no user row " + take.row + " of its own"
			case parent == "":
				why = "its row names no parent"
			default:
				if err = j.Append(JournalRecord{Kind: JournalRecoveryRow, ID: take.attempt.ID, UUID: take.attempt.UUID, RowUUID: take.row, Row: parent}); err == nil {
					continue
				}
				why += ": " + err.Error()
			}
			logger.Printf("no start can write the stopped turn of attempt %s: %s", take.attempt.UUID, why)
		}
	}()
}

var errRowFound = errors.New("the row is found")

// findTakenRow looks for row's user row in the last takenRowTail bytes of each of the session's
// main transcript files, and answers the parent it names, "" where it names none.
func (cfg Config) findTakenRow(row string) (parent string, found bool, err error) {
	err = cfg.eachTranscriptFile(openRegular, func(_, _ string, file *os.File) error {
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		from := max(0, info.Size()-takenRowTail)
		data := make([]byte, info.Size()-from)
		if _, err := io.ReadFull(io.NewSectionReader(file, from, int64(len(data))), data); err != nil {
			return err
		}
		if from > 0 {
			// The first line read may be the end of a longer one.
			if cut := bytes.IndexByte(data, '\n'); cut >= 0 {
				data = data[cut+1:]
			}
		}
		for len(data) > 0 {
			end := bytes.LastIndexByte(bytes.TrimRight(data, "\n"), '\n')
			line := data[end+1:]
			data = data[:end+1]
			if r, ok := parseRepairRow(line); ok && r.UUID == row && r.Type == "user" && r.Message.Role == "user" {
				parent, found = r.parent(), true
				return errRowFound
			}
		}
		return nil
	})
	if errors.Is(err, errRowFound) {
		err = nil
	}
	return parent, found, err
}

// openRegular opens path to read where it is a regular file, waiting for no writer, and answers no
// file and no error for anything else (eachTranscriptFile passes over such a path).
func openRegular(path string) (*os.File, error) {
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return nil, err
	}
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// repairRow is what the repair reads of a transcript row; Timestamp is nil where the line holds no
// string there; LeafUUID and Explicit are a last-prompt row's, its leafUuid as the line holds it
// (nil where it has none) and whether it is explicit.
type repairRow struct {
	Type        string          `json:"type"`
	UUID        string          `json:"uuid"`
	ParentUUID  *string         `json:"parentUuid"`
	IsSidechain bool            `json:"isSidechain"`
	CWD         string          `json:"cwd"`
	GitBranch   string          `json:"gitBranch"`
	Timestamp   *string         `json:"timestamp"`
	Legion      *repairLabel    `json:"legion"`
	LeafUUID    json.RawMessage `json:"leafUuid"`
	Explicit    bool            `json:"explicit"`
	Message     struct {
		Role    string        `json:"role"`
		Content repairContent `json:"content"`
	} `json:"message"`
	Attachment struct {
		Type       string `json:"type"`
		SourceUUID string `json:"source_uuid"`
	} `json:"attachment"`
}

func (r repairRow) parent() string {
	if r.ParentUUID == nil {
		return ""
	}
	return *r.ParentUUID
}

// timestamp is r's timestamp, "" where its line holds none.
func (r repairRow) timestamp() string {
	if r.Timestamp == nil {
		return ""
	}
	return *r.Timestamp
}

// ours is whether the repair wrote r as the row kind of the stopped turn.
func (r repairRow) ours(kind string) bool {
	return r.Legion != nil && r.Legion.Repair == labelStoppedTurn && r.Legion.Row == kind
}

// chained is whether r is a row of the conversation's chain, which a resume follows from the last
// one back by parent. A gap row is not: a resume walks through it to its parent, and Claude Code
// continues the conversation from the resumed leaf, never from it.
func (r repairRow) chained() bool {
	switch r.Type {
	case "user", "assistant", "system", "attachment":
		return r.UUID != "" && !r.IsSidechain && !r.gap()
	}
	return false
}

// gap is whether r is a gap row a lost-row repair wrote (gapRows).
func (r repairRow) gap() bool {
	return r.Legion != nil && r.Legion.Repair == labelGapRow
}

// parseRepairRow reads line's row: the object that ends it, past any fragment a killed append left
// before it (rowStart).
func parseRepairRow(line []byte) (repairRow, bool) {
	var r repairRow
	start, ok := rowStart(line)
	if !ok || json.Unmarshal(line[start:], &r) != nil {
		return repairRow{}, false
	}
	return r, true
}

// transcriptFileRows is one main transcript file as the repair reads it: its rows with a uuid, in
// file order; its last-prompt rows, each with the count of rows before it; whether it ends a line,
// so a write starts on a line of its own; and unread, for each complete line that is neither blank
// nor a row, the count of rows before it.
type transcriptFileRows struct {
	path     string
	rows     []repairRow
	prompts  []lastPrompt
	lineEnds bool
	size     int64
	unread   []int
}

// lastPrompt is a last-prompt row as Claude Code's loader reads it: leaf, the row its leafUuid
// names, "" where it names none; named, whether it has a leafUuid at all, a row's uuid or null;
// withdrawn, whether that leafUuid is null; explicit; ours, whether a lost-row repair wrote it
// (labelLeaf); and at, the count of rows before it.
type lastPrompt struct {
	leaf                             string
	named, withdrawn, explicit, ours bool
	at                               int
}

// leaf is the uuid of the file's last chain row, "" where it has none.
func (f transcriptFileRows) leaf() string {
	for i := len(f.rows) - 1; i >= 0; i-- {
		if f.rows[i].chained() {
			return f.rows[i].UUID
		}
	}
	return ""
}

// chainEnd is the newest row of f that chains from row from through rows Claude Code never showed
// on its stdout: from from it follows the one chain row of f that names each row as its parent, and
// stops at a row no chain row names. Claude Code writes rows it never shows, an attachment of a
// turn's end or a local system row among them, and continues the conversation from the newest, so
// a row written after from rests there and forks nothing. It is "", with why, where a row on the
// way is named by more than one row (the conversation forks there), the row naming it is one
// Claude Code showed (shown), or a complete line of f after from cannot be read. The stopped-turn
// repair's parent, the file's last chain row, is always its own chain end.
func (f transcriptFileRows) chainEnd(from string, shown func(string) bool) (string, string) {
	at := slices.IndexFunc(f.rows, func(r repairRow) bool { return r.UUID == from })
	if at < 0 {
		return "", fmt.Sprintf("%s holds no row %s", f.path, from)
	}
	if slices.ContainsFunc(f.unread, func(before int) bool { return before > at }) {
		return "", fmt.Sprintf("a line of %s after row %s cannot be read", f.path, from)
	}
	end, visited := from, map[string]bool{from: true}
	for {
		var next []string
		for _, r := range f.rows {
			if r.chained() && r.parent() == end {
				next = append(next, r.UUID)
			}
		}
		switch {
		case len(next) == 0:
			return end, ""
		case len(next) > 1:
			return "", fmt.Sprintf("the conversation forks at row %s of %s: rows %s name it as their parent", end, f.path, strings.Join(next, ", "))
		case shown(next[0]):
			return "", fmt.Sprintf("row %s of %s, which rests on row %s, is one Claude Code showed on its stdout", next[0], f.path, end)
		case visited[next[0]]:
			return "", fmt.Sprintf("the rows of %s after row %s name each other as parents in a cycle", f.path, from)
		}
		end = next[0]
		visited[end] = true
	}
}

// row is the file's row of uuid written as kind, Claude Code's own where kind is "".
func (f transcriptFileRows) row(uuid, kind string) (repairRow, bool) {
	for _, r := range f.rows {
		if r.UUID == uuid && (kind == "" && r.Legion == nil || kind != "" && r.ours(kind)) {
			return r, true
		}
	}
	return repairRow{}, false
}

func (f transcriptFileRows) holds(uuid string) bool {
	for _, r := range f.rows {
		if r.UUID == uuid {
			return true
		}
	}
	return false
}

// childOf is whether a row of Claude Code's own names uuid as its parent.
func (f transcriptFileRows) childOf(uuid string) bool {
	for _, r := range f.rows {
		if r.Legion == nil && r.parent() == uuid {
			return true
		}
	}
	return false
}

func readTranscriptFileRows(path string, file *os.File) (transcriptFileRows, error) {
	data, err := io.ReadAll(file)
	if err != nil {
		return transcriptFileRows{}, fmt.Errorf("read %s: %w", path, err)
	}
	f := transcriptFileRows{path: path, size: int64(len(data)), lineEnds: len(data) == 0 || data[len(data)-1] == '\n'}
	for len(data) > 0 {
		line := data
		if end := bytes.IndexByte(data, '\n'); end >= 0 {
			line = data[:end+1]
		}
		data = data[len(line):]
		r, ok := parseRepairRow(line)
		switch {
		case ok && r.UUID != "":
			f.rows = append(f.rows, r)
		case ok && r.Type == "last-prompt":
			f.prompts = append(f.prompts, r.lastPrompt(len(f.rows)))
		case !ok && line[len(line)-1] == '\n' && len(bytes.TrimSpace(line)) > 0:
			f.unread = append(f.unread, len(f.rows))
		}
	}
	return f, nil
}

// lastPrompt is r, a last-prompt row, after the count of rows at.
func (r repairRow) lastPrompt(at int) lastPrompt {
	p := lastPrompt{named: r.LeafUUID != nil, explicit: r.Explicit, ours: r.Legion != nil && r.Legion.Repair == labelLeaf, at: at}
	if p.withdrawn = bytes.Equal(r.LeafUUID, []byte("null")); p.named && !p.withdrawn {
		_ = json.Unmarshal(r.LeafUUID, &p.leaf)
	}
	return p
}

// mainTranscriptRows reads every main transcript file of the session (eachTranscriptFile).
func (cfg Config) mainTranscriptRows() ([]transcriptFileRows, error) {
	var files []transcriptFileRows
	err := cfg.eachTranscriptFile(openRegular, func(path, _ string, file *os.File) error {
		f, err := readTranscriptFileRows(path, file)
		if err == nil {
			files = append(files, f)
		}
		return err
	})
	return files, err
}

func readTranscriptFileAt(path string) (transcriptFileRows, error) {
	file, err := openRegular(path)
	if err == nil && file == nil {
		err = fmt.Errorf("%s is no regular file", path)
	}
	if err != nil {
		return transcriptFileRows{}, err
	}
	defer file.Close()
	return readTranscriptFileRows(path, file)
}

// claudeResumeStep is how far back in time, in milliseconds, Claude Code 2.1.310 and 2.1.311 look
// for the row a resume goes on from past a row whose parent the transcript lacks (vpo and ylo).
const claudeResumeStep = 5000

// claudeResume is a main transcript file as Claude Code 2.1.310 and 2.1.311 read it to resume a
// session (their loaders, GMt and RAt): the message rows, user, assistant, attachment and system
// rows with a uuid, sidechain rows among them, in file order, each with its timestamp as the line
// holds it; the row of each uuid the loader's map holds, its last; the map's order, each uuid where
// its first row came; each row's time in milliseconds where it parses; the rows naming each uuid as
// their parent; and the last-prompt rows, each after the count of message rows before it.
type claudeResume struct {
	rows     []*repairRow
	at       map[string]int
	order    []int
	ms       []int64
	timed    []bool
	children map[string][]int
	prompts  []lastPrompt
}

// newClaudeResume is f as Claude Code reads it, with extra, rows written after it, at its end.
func newClaudeResume(f transcriptFileRows, extra []repairRow) *claudeResume {
	c := &claudeResume{at: make(map[string]int, len(f.rows)+len(extra)), children: make(map[string][]int)}
	next := 0
	prompts := func(upTo int) {
		for ; next < len(f.prompts) && f.prompts[next].at <= upTo; next++ {
			p := f.prompts[next]
			p.at = len(c.rows)
			c.prompts = append(c.prompts, p)
		}
	}
	for i := range f.rows {
		prompts(i)
		c.add(&f.rows[i])
	}
	prompts(len(f.rows))
	for i := range extra {
		c.add(&extra[i])
	}
	return c
}

func (c *claudeResume) add(r *repairRow) {
	switch r.Type {
	case "user", "assistant", "attachment", "system":
	default:
		return
	}
	if r.UUID == "" {
		return
	}
	i := len(c.rows)
	c.rows = append(c.rows, r)
	if _, seen := c.at[r.UUID]; !seen {
		c.order = append(c.order, i)
	}
	c.at[r.UUID] = i
	at, err := time.Parse(time.RFC3339Nano, r.timestamp())
	c.ms, c.timed = append(c.ms, at.UnixMilli()), append(c.timed, err == nil)
	if p := r.parent(); p != "" {
		c.children[p] = append(c.children[p], i)
	}
}

// held is the index of the row of uuid the loader's map holds.
func (c *claudeResume) held(uuid string) (int, bool) {
	if uuid == "" {
		return 0, false
	}
	i, ok := c.at[uuid]
	return i, ok
}

// resumeOutcome is what Claude Code 2.1.310 and 2.1.311 do with a transcript they resume.
type resumeOutcome int

const (
	// resumesRows is a resume of the conversation that ends at the leaf.
	resumesRows resumeOutcome = iota
	// resumesEmpty is a resume of no earlier row: Claude Code takes the next Send in a fresh
	// conversation, as after a person's own clear.
	resumesEmpty
	// resumeExits is no resume at all: Claude Code finds no conversation and exits before it takes
	// the next Send.
	resumeExits
)

// leaf is the row Claude Code resumes from, as its loader chooses it (kr in 2.1.310, es in 2.1.311),
// and what it does with the transcript. A main row here is one that is neither a sidechain row nor
// a fork_briefing attachment (the coverage cases "fork briefing …" measured that). The last
// last-prompt row's leafUuid is moved on to the file's last main row where that row's parents
// reach it, unless the last-prompt row is explicit and no main row follows it. With no last-prompt
// row, the file's last main row is moved on to the row newestReaching finds, where the newest main
// row is another one: of the main rows, each as read, so each line a uuid was written on, the one
// whose timestamp, a string other than "", ranks highest, the first in the file of two that rank
// alike. Then the leaf is the nearest user or assistant row at or above that. Where the last
// last-prompt row is explicit and names no row, and no main row follows it, Claude Code resumes no
// earlier row (resumesEmpty); where the row it would resume from has no time that parses, it exits
// (resumeExits). The leaf is "" in both, and where the climb finds no user or assistant row, which
// leaves a repair to name the leaf itself.
//
// Both passes for the newest row rank timestamps as Claude Code does, as strings, and not as times:
// a row takes part only where its timestamp is a JSON string, and string order ranks it, so "…05Z"
// ranks above "…05.100Z", a time that does not parse can rank newest, and "" ranks below every
// other. That is on purpose, not a parse to restore: the coverage cases "string order against time
// order", "only empty-time descendants", "empty descendant time" and "unreadable descendant time"
// (capture_coverage_test.go) measured it on 2.1.310 and 2.1.311. The exit and the step back
// (stepBack) parse the time as RFC 3339, where Claude Code parses it with JavaScript's Date, which
// takes more forms, such as a time with no zone; the two read alike each time Claude Code writes
// (new Date().toISOString()) and the repair writes (transcriptTime).
func (c *claudeResume) leaf() (string, resumeOutcome) {
	var last, newest, newestAt, checkpoint string
	var named, explicit, withdrawn bool
	next := 0
	prompts := func(upTo int) {
		for ; next < len(c.prompts) && c.prompts[next].at <= upTo; next++ {
			p := c.prompts[next]
			named = named || p.named
			switch {
			case p.leaf != "":
				explicit = p.explicit || explicit && p.leaf == checkpoint
				checkpoint, withdrawn = p.leaf, false
			case p.withdrawn && p.explicit:
				checkpoint, explicit, withdrawn = "", false, true
			}
		}
	}
	for i, r := range c.rows {
		prompts(i)
		if r.IsSidechain || r.Type == "attachment" && r.Attachment.Type == "fork_briefing" {
			continue
		}
		last = r.UUID
		if r.Timestamp != nil && *r.Timestamp > newestAt {
			newest, newestAt = r.UUID, *r.Timestamp
		}
		explicit, withdrawn = false, false
	}
	prompts(len(c.rows))
	if withdrawn {
		return "", resumesEmpty
	}
	from := last
	if !named && from != "" && newest != "" && newest != from {
		from = c.newestReaching(from)
	}
	if _, ok := c.held(checkpoint); ok {
		from = checkpoint
		if !explicit && last != "" && last != checkpoint && c.reaches(last, checkpoint) {
			from = last
		}
	}
	seen := make(map[string]bool)
	for i, ok := c.held(from); ok; i, ok = c.held(c.rows[i].parent()) {
		r := c.rows[i]
		if seen[r.UUID] {
			return "", resumesRows
		}
		seen[r.UUID] = true
		if r.Type == "user" || r.Type == "assistant" {
			if !c.timed[i] {
				return "", resumeExits
			}
			return r.UUID, resumesRows
		}
	}
	return "", resumesRows
}

// leafWith is leaf with prompts as the file's last-prompt rows.
func (c *claudeResume) leafWith(prompts []lastPrompt) (string, resumeOutcome) {
	d := *c
	d.prompts = prompts
	return d.leaf()
}

// reaches is whether the parents of from, from itself first, reach to.
func (c *claudeResume) reaches(from, to string) bool {
	seen := make(map[string]bool)
	for u := from; u != "" && !seen[u]; {
		if u == to {
			return true
		}
		seen[u] = true
		i, ok := c.held(u)
		if !ok {
			return false
		}
		u = c.rows[i].parent()
	}
	return false
}

// newestReaching is the row Claude Code resumes from in place of to, the file's last main row,
// where the newest main row is another (Pr in 2.1.311's es): of the rows other than to whose
// parents reach to, sidechain rows apart, the one whose timestamp, a string, "" included, ranks
// highest (leaf), the later in the map of two that rank alike; to where no such row is. A
// fork_briefing attachment takes part, as in Claude Code.
func (c *claudeResume) newestReaching(to string) string {
	known := map[string]bool{to: true}
	reach := func(u string) bool {
		var path []string
		got := false
		for u != "" {
			if v, ok := known[u]; ok {
				got = v
				break
			}
			known[u] = false
			path = append(path, u)
			i, ok := c.held(u)
			if !ok {
				break
			}
			u = c.rows[i].parent()
		}
		for _, p := range path {
			known[p] = got
		}
		return got
	}
	best, bestAt := to, ""
	for _, first := range c.order {
		r := c.rows[c.at[c.rows[first].UUID]]
		if !r.IsSidechain && r.UUID != to && r.Timestamp != nil && *r.Timestamp >= bestAt && reach(r.UUID) {
			best, bestAt = r.UUID, *r.Timestamp
		}
	}
	return best
}

// walk is the rows a resume from leaf holds, leaf first, as Claude Code's chain walk takes them
// (w$t in 2.1.310, dBt in 2.1.311): each row's parent, or, where the map lacks the parent or the
// walk has taken it already, the row stepBack finds within claudeResumeStep; the walk ends at a
// row with no parent, a row it took already, or where no row is found, as from a row with no time
// that parses.
func (c *claudeResume) walk(leaf string) []string {
	var held []string
	walked := make(map[string]bool)
	for at, ok := c.held(leaf); ok; {
		r := c.rows[at]
		if walked[r.UUID] {
			break
		}
		walked[r.UUID] = true
		held = append(held, r.UUID)
		p := r.parent()
		if p == "" {
			break
		}
		next, found := c.held(p)
		if !found || walked[p] {
			next, found = c.stepBack(at, walked, claudeResumeStep)
		}
		at, ok = next, found
	}
	return held
}

// stepBack is the row Claude Code's resume goes on from past the row at child (Epo in 2.1.310, _lo
// in 2.1.311): of the rows of the map not in skip, on the child's side of the sidechain line, with
// a time that parses, the one closest at or before the child's time, at most limit milliseconds
// before it where limit is not negative, the first in the map of two as close.
func (c *claudeResume) stepBack(child int, skip map[string]bool, limit int64) (int, bool) {
	if !c.timed[child] {
		return 0, false
	}
	found, best := -1, int64(0)
	for _, first := range c.order {
		i := c.at[c.rows[first].UUID]
		r := c.rows[i]
		if skip[r.UUID] || r.IsSidechain != c.rows[child].IsSidechain || !c.timed[i] {
			continue
		}
		if d := c.ms[child] - c.ms[i]; d >= 0 && (limit < 0 || d <= limit) && (found < 0 || d < best) {
			found, best = i, d
		}
	}
	return found, found >= 0
}

// below is uuid and every row whose parents reach it.
func (c *claudeResume) below(uuid string) map[string]bool {
	rows := map[string]bool{uuid: true}
	for stack := []string{uuid}; len(stack) > 0; {
		u := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, i := range c.children[u] {
			if v := c.rows[i].UUID; !rows[v] {
				rows[v] = true
				stack = append(stack, v)
			}
		}
	}
	return rows
}

// newer is whether the row of uuid a is newer than that of b: of a later time, or later in the file
// at the same time; a row whose time does not parse is older than any that does.
func (c *claudeResume) newer(a, b string) bool {
	i, j := c.at[a], c.at[b]
	if c.timed[i] != c.timed[j] {
		return c.timed[i]
	}
	if c.ms[i] != c.ms[j] {
		return c.ms[i] > c.ms[j]
	}
	return i > j
}

// rightLeaf is the newest main user or assistant row whose walk holds every row of need, "" where
// none does. Each row's count of rows of need on its walk is found once, following the step each
// row's walk takes from it; that skips only the row itself in a step back, not the rows before it
// on the walk, which tells a different row only where two rows share a millisecond, so the row it
// answers is walked again whole.
func (c *claudeResume) rightLeaf(need map[string]bool) string {
	var candidates []int
	for i, r := range c.rows {
		if c.at[r.UUID] == i && !r.IsSidechain && (r.Type == "user" || r.Type == "assistant") && c.timed[i] {
			candidates = append(candidates, i)
		}
	}
	slices.SortFunc(candidates, func(x, y int) int { return cmp.Or(cmp.Compare(c.ms[y], c.ms[x]), cmp.Compare(y, x)) })
	step := func(i int) int {
		p := c.rows[i].parent()
		if p == "" {
			return -1
		}
		if j, ok := c.held(p); ok && j != i {
			return j
		}
		if j, ok := c.stepBack(i, map[string]bool{c.rows[i].UUID: true}, claudeResumeStep); ok {
			return j
		}
		return -1
	}
	const unseen, open, counted = 0, 1, 2
	state, count := make([]uint8, len(c.rows)), make([]int, len(c.rows))
	var path []int
	for _, i := range candidates {
		path = path[:0]
		j := i
		for j >= 0 && state[j] == unseen {
			state[j] = open
			path = append(path, j)
			j = step(j)
		}
		n := 0
		if j >= 0 && state[j] == counted {
			n = count[j]
		}
		for k := len(path) - 1; k >= 0; k-- {
			if need[c.rows[path[k]].UUID] {
				n++
			}
			count[path[k]], state[path[k]] = n, counted
		}
		if count[i] < len(need) {
			continue
		}
		holds := 0
		for _, u := range c.walk(c.rows[i].UUID) {
			if need[u] {
				holds++
			}
		}
		if holds == len(need) {
			return c.rows[i].UUID
		}
	}
	return ""
}

// stoppedTurn is a stopped take that a start may write the stopped turn of
// (owedStoppedTurns): its newest hand-over, the row id of the frame's own row, the parent that row
// named, the time of the stop's interrupt, the later of the stop's record and the take's, and
// whether the journal holds a repair of it made durable (JournalRecoveryRepaired).
type stoppedTurn struct {
	attempt  JournalAttempt
	handover *JournalRecord
	row      string
	parent   string
	stopped  time.Time
	repaired bool
}

// owedStoppedTurns is each attempt of records, the journal j holds, whose newest hand-over has a
// take and the record of a stop that targeted it (JournalStopTarget) that no released record of
// that stop undid, a recovery record of the frame's own row under that hand-over's row id, no
// output or failed write that names it, and no model answer's response of its capture after it: a
// stopped take wherever the transcript lacks the frame's rows. A repair made durable marks that its
// rows were written once, not that the transcript still holds them: the launcher may restore a
// transcript saved before the repair, as where the store kept the repair's record while it lost or
// never got the save after it. So the start reads the transcript for those rows again
// (repairStoppedTurn).
func owedStoppedTurns(records []JournalRecord, j *Journal) []stoppedTurn {
	type held struct {
		handover, stop, observed *JournalRecord
		taken, output, repaired  bool
		taking                   time.Time
	}
	attempts := make(map[JournalAttempt]*held)
	var order []JournalAttempt
	of := func(a JournalAttempt) *held {
		h := attempts[a]
		if h == nil {
			h = &held{}
			attempts[a] = h
			order = append(order, a)
		}
		return h
	}
	for i := range records {
		r := &records[i]
		a := JournalAttempt{ID: r.ID, UUID: r.UUID}
		switch r.Kind {
		case JournalHandover:
			of(a).handover = r
		case JournalTake:
			h := of(a)
			h.taken, h.taking = true, r.At
		case JournalDecided:
			if r.Outcome == JournalOutcomeTaken {
				of(a).taken = true
			}
		case JournalStopTarget:
			if h := of(a); h.stop == nil {
				h.stop = r
			}
		case JournalReleased:
			if h := attempts[a]; h != nil && r.Stop != "" && h.stop != nil && h.stop.Stop == r.Stop {
				h.stop = nil
			}
		case JournalOutput, JournalFailedWrite:
			for _, named := range r.Handovers {
				of(named).output = true
			}
		case JournalRecoveryRow:
			of(a).observed = r
		case JournalRecoveryRepaired:
			of(a).repaired = true
		}
	}
	var owed []stoppedTurn
	for _, a := range order {
		h := attempts[a]
		if h.handover == nil || !h.taken || h.stop == nil || h.output || h.observed == nil ||
			h.observed.Seq < h.handover.Seq || h.observed.RowUUID != handoverRow(h.handover) {
			continue
		}
		if forwarded, _ := j.ResponseSince(h.handover.CaptureID, h.handover.Seq); forwarded {
			continue
		}
		stopped := h.handover.At
		for _, at := range []time.Time{h.stop.At, h.taking} {
			if at.After(stopped) {
				stopped = at
			}
		}
		owed = append(owed, stoppedTurn{attempt: a, handover: h.handover, row: h.observed.RowUUID, parent: h.observed.Row, stopped: stopped, repaired: h.repaired})
	}
	return owed
}

// claudeMayRun is why a Claude Code process a hand-over of records names may still live, "" where
// none may. One whose start the hand-over does not name is taken as gone, as the restart takes it
// (recoverJournal).
func (cfg Config) claudeMayRun(records []JournalRecord) string {
	type process struct {
		pid   int
		start string
	}
	asked := make(map[process]bool)
	for _, r := range records {
		p := process{pid: r.ClaudePID, start: r.ClaudeStart}
		if r.Kind != JournalHandover || p.pid == 0 || p.start == "" || asked[p] {
			continue
		}
		asked[p] = true
		switch lives, err := cfg.processLives(p.pid, p.start); {
		case err != nil:
			return fmt.Sprintf("whether Claude Code %d, which attempt %s was handed to, still runs is unknown: %v", p.pid, r.UUID, err)
		case lives:
			return fmt.Sprintf("Claude Code %d (%s), which attempt %s was handed to, still runs", p.pid, p.start, r.UUID)
		}
	}
	return ""
}

// repairStoppedTurns writes, before Claude Code starts, the stopped turn of each stopped take of j
// whose rows the restored transcript lacks (repairStoppedTurn).
func (b *bridge) repairStoppedTurns(j *Journal) {
	if j == nil {
		return
	}
	records := j.Records()
	owed := owedStoppedTurns(records, j)
	if len(owed) == 0 {
		return
	}
	if why := b.cfg.claudeMayRun(records); why != "" {
		b.log.Printf("the start writes no stopped turn: %s, and no repair writes under a live Claude Code", why)
		return
	}
	read, err := b.cfg.readForRecovery()
	if err != nil {
		b.log.Printf("the start writes no stopped turn: the transcript cannot be read: %v", err)
		return
	}
	for _, turn := range owed {
		// Read again for each, so a repair is judged on the rows an earlier one wrote.
		files, err := b.cfg.mainTranscriptRows()
		if err != nil {
			b.log.Printf("the start writes no stopped turn: the transcript cannot be read: %v", err)
			return
		}
		b.repairStoppedTurn(j, turn, read, files)
	}
}

// repairStoppedTurn writes turn's stopped turn into the main transcript file that holds the parent
// its frame's row named, where that parent is still the file's last row, or finishes a repair a
// crash cut short: the frame's row written and the interrupt row not, or both written and the
// repair's record not. A turn whose repair is durable (stoppedTurn.repaired) is written again only
// where the restored transcript lacks its rows, and left as it is where the transcript holds both.
// It writes nothing where a row of the frame's turn of Claude Code's own survives, in any
// transcript file or a sidechain file written since the hand-over and before the first capture
// start after it: then recovery decides the frame by that row.
func (b *bridge) repairStoppedTurn(j *Journal, turn stoppedTurn, read recoveryRead, files []transcriptFileRows) {
	skip := func(why string) {
		b.log.Printf("the start writes no stopped turn of attempt %s: %s", turn.attempt.UUID, why)
	}
	interrupt := interruptRow(turn.row)
	var target *transcriptFileRows
	for i := range files {
		f := &files[i]
		if _, native := f.row(turn.row, ""); native || f.childOf(turn.row) {
			skip("a row of its turn survives in " + f.path)
			return
		}
		if f.holds(turn.parent) {
			if target != nil {
				skip("more than one transcript file holds row " + turn.parent + ", which its row followed")
				return
			}
			target = f
		}
	}
	switch {
	case read.sidechainBetween(turn.handover.At, j.captureStartAfter(turn.handover.Seq)):
		skip("a sidechain file of the session holds a row written at or after its handover and before the next capture start, which may be of its turn")
		return
	case target == nil:
		skip("no transcript file holds row " + turn.parent + ", which its row followed")
		return
	}
	frame, frameWritten := target.row(turn.row, labelFrame)
	_, interruptWritten := target.row(interrupt, labelInterrupt)
	var rows []repairedRow
	switch leaf := target.leaf(); {
	case frameWritten && interruptWritten && turn.repaired:
		b.log.Printf("the stopped turn of attempt %s is in %s, and the journal holds its repair durable: the start writes nothing", turn.attempt.UUID, target.path)
		return
	case frameWritten && interruptWritten:
	case frameWritten && leaf == turn.row && frame.parent() == turn.parent:
		rows = []repairedRow{b.interruptRepairRow(turn, frame, interrupt)}
	case !frameWritten && !interruptWritten && leaf == turn.parent:
		parent, _ := target.row(turn.parent, "")
		row, err := b.frameRepairRow(turn, parent)
		if err != nil {
			skip(err.Error())
			return
		}
		rows = []repairedRow{row, b.interruptRepairRow(turn, row.repairRow(), interrupt)}
	case !frameWritten && !interruptWritten:
		skip(fmt.Sprintf("the last row of %s is %s, not %s, which its row followed: its rows would take the place of every row after that one in a resume", target.path, leaf, turn.parent))
		return
	default:
		skip(fmt.Sprintf("%s holds part of its stopped turn, and the rest of it could not follow that part as the file's last rows", target.path))
		return
	}
	if len(rows) > 0 {
		b.log.Printf("the start writes the stopped turn of attempt %s into %s before Claude Code starts, labelled as Legion's: Claude Code took it, a stop targeted it, and a crash lost its rows with no model response, output or failed write of its turn recorded", turn.attempt.UUID, target.path)
		if err := appendRepairRows(target.path, !target.lineEnds, rows); err != nil {
			skip(fmt.Sprintf("its rows could not be written and synced: %v", err))
			return
		}
	}
	reread, err := readTranscriptFileAt(target.path)
	if err != nil {
		skip(fmt.Sprintf("its rows cannot be read back: %v", err))
		return
	}
	frame, frameWritten = reread.row(turn.row, labelFrame)
	written, interruptWritten := reread.row(interrupt, labelInterrupt)
	if !frameWritten || !interruptWritten || frame.parent() != turn.parent || written.parent() != turn.row {
		skip("a read of " + target.path + " does not hold both of its rows after their parents")
		return
	}
	if err := j.Append(JournalRecord{Kind: JournalRecoveryRepaired, ID: turn.attempt.ID, UUID: turn.attempt.UUID, Rows: []string{turn.row, interrupt}, Size: reread.size}); err != nil {
		b.log.Printf("the stopped turn of attempt %s is in %s, and its record is not durable, so the next start records it: %v", turn.attempt.UUID, target.path, err)
		return
	}
	b.log.Printf("the stopped turn of attempt %s is repaired: a read of %s holds its rows", turn.attempt.UUID, target.path)
}

// frameRepairRow is the frame's own row: the exact message its hand-over holds, under its row id,
// after parent, at the hand-over's time.
func (b *bridge) frameRepairRow(turn stoppedTurn, parent repairRow) (repairedRow, error) {
	var frame struct {
		Message json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(turn.handover.Line, &frame); err != nil || len(frame.Message) == 0 {
		return repairedRow{}, fmt.Errorf("its hand-over's line holds no message: %v", err)
	}
	return repairedRow{ParentUUID: turn.parent, UserType: "external", CWD: parent.CWD, SessionID: b.cfg.SessionID, GitBranch: parent.GitBranch,
		Type: "user", Message: frame.Message, UUID: turn.row, Timestamp: transcriptTime(turn.handover.At),
		Legion: repairLabel{Repair: labelStoppedTurn, Row: labelFrame}}, nil
}

// interruptRepairRow is the interrupt row after frame, the frame's row, at the stop's time.
func (b *bridge) interruptRepairRow(turn stoppedTurn, frame repairRow, id string) repairedRow {
	message, _ := json.Marshal(map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": interruptedText}}})
	return repairedRow{ParentUUID: turn.row, UserType: "external", CWD: frame.CWD, SessionID: b.cfg.SessionID, GitBranch: frame.GitBranch,
		Type: "user", Message: message, UUID: id, Timestamp: transcriptTime(turn.stopped),
		Legion: repairLabel{Repair: labelStoppedTurn, Row: labelInterrupt}}
}

// repairRow is r as a read of it gives it.
func (r repairedRow) repairRow() repairRow {
	parent := r.ParentUUID
	label := r.Legion
	return repairRow{Type: r.Type, UUID: r.UUID, ParentUUID: &parent, CWD: r.CWD, GitBranch: r.GitBranch, Legion: &label}
}

// transcriptTime is at as Claude Code writes a row's time.
func transcriptTime(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

// appendRepairRows appends rows to the regular file at path, each a line of its own, after a
// newline where newline is set, the file's last line being cut short, and syncs the file.
func appendRepairRows[Row any](path string, newline bool, rows []Row) error {
	var data []byte
	if newline {
		data = append(data, '\n')
	}
	for _, row := range rows {
		line, err := json.Marshal(row)
		if err != nil {
			return err
		}
		data = append(append(data, line...), '\n')
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is no regular file", path)
	}
	if err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}
