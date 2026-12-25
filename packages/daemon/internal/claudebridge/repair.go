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

const (
	interruptedText = "[Request interrupted by user]"
	takenRowTail    = 4 << 20
)

var repairSpace = uuid.MustParse("5f0c2b8e-3d61-4a9e-b7c4-1e8d9a2f6c30")

func interruptRow(frameRow string) string {
	return uuid.NewSHA1(repairSpace, []byte(frameRow)).String()
}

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

type stoppedTake struct {
	attempt JournalAttempt
	row     string
}

func (b *bridge) takenDuringStop(d delivery) {
	if b.pendingStop == nil || d.id == "" || d.uuid == "" {
		return
	}
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	b.stoppedTakes = append(b.stoppedTakes, stoppedTake{attempt: a, row: cmp.Or(b.rowUUIDs[a], d.uuid)})
}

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

func openRegular(path string) (*os.File, error) {
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return nil, err
	}
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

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

func (r repairRow) timestamp() string {
	if r.Timestamp == nil {
		return ""
	}
	return *r.Timestamp
}

func (r repairRow) ours(kind string) bool {
	return r.Legion != nil && r.Legion.Repair == labelStoppedTurn && r.Legion.Row == kind
}

func (r repairRow) chained() bool {
	switch r.Type {
	case "user", "assistant", "system", "attachment":
		return r.UUID != "" && !r.IsSidechain && !r.gap()
	}
	return false
}

func (r repairRow) gap() bool {
	return r.Legion != nil && r.Legion.Repair == labelGapRow
}

func parseRepairRow(line []byte) (repairRow, bool) {
	var r repairRow
	start, ok := rowStart(line)
	if !ok || json.Unmarshal(line[start:], &r) != nil {
		return repairRow{}, false
	}
	return r, true
}

type transcriptFileRows struct {
	path     string
	rows     []repairRow
	prompts  []lastPrompt
	lineEnds bool
	size     int64
	unread   []int
}

type lastPrompt struct {
	leaf                             string
	named, withdrawn, explicit, ours bool
	at                               int
}

func (f transcriptFileRows) leaf() string {
	for i := len(f.rows) - 1; i >= 0; i-- {
		if f.rows[i].chained() {
			return f.rows[i].UUID
		}
	}
	return ""
}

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

func (r repairRow) lastPrompt(at int) lastPrompt {
	p := lastPrompt{named: r.LeafUUID != nil, explicit: r.Explicit, ours: r.Legion != nil && r.Legion.Repair == labelLeaf, at: at}
	if p.withdrawn = bytes.Equal(r.LeafUUID, []byte("null")); p.named && !p.withdrawn {
		_ = json.Unmarshal(r.LeafUUID, &p.leaf)
	}
	return p
}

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

const claudeResumeStep = 5000

type claudeResume struct {
	rows     []*repairRow
	at       map[string]int
	order    []int
	ms       []int64
	timed    []bool
	children map[string][]int
	prompts  []lastPrompt
}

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

func (c *claudeResume) held(uuid string) (int, bool) {
	if uuid == "" {
		return 0, false
	}
	i, ok := c.at[uuid]
	return i, ok
}

type resumeOutcome int

const (
	resumesRows resumeOutcome = iota
	resumesEmpty
	resumeExits
)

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

func (c *claudeResume) leafWith(prompts []lastPrompt) (string, resumeOutcome) {
	d := *c
	d.prompts = prompts
	return d.leaf()
}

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

type stoppedTurn struct {
	attempt  JournalAttempt
	handover *JournalRecord
	row      string
	parent   string
	stopped  time.Time
	repaired bool
}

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
		files, err := b.cfg.mainTranscriptRows()
		if err != nil {
			b.log.Printf("the start writes no stopped turn: the transcript cannot be read: %v", err)
			return
		}
		b.repairStoppedTurn(j, turn, read, files)
	}
}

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

func (b *bridge) interruptRepairRow(turn stoppedTurn, frame repairRow, id string) repairedRow {
	message, _ := json.Marshal(map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": interruptedText}}})
	return repairedRow{ParentUUID: turn.row, UserType: "external", CWD: frame.CWD, SessionID: b.cfg.SessionID, GitBranch: frame.GitBranch,
		Type: "user", Message: message, UUID: id, Timestamp: transcriptTime(turn.stopped),
		Legion: repairLabel{Repair: labelStoppedTurn, Row: labelInterrupt}}
}

func (r repairedRow) repairRow() repairRow {
	parent := r.ParentUUID
	label := r.Legion
	return repairRow{Type: r.Type, UUID: r.UUID, ParentUUID: &parent, CWD: r.CWD, GitBranch: r.GitBranch, Legion: &label}
}

func transcriptTime(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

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
