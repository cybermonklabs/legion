package claudebridge

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

type JournalSink interface {
	Append(ctx context.Context, batch []byte) error
	Load(ctx context.Context) ([]byte, error)
	Replace(ctx context.Context, lines []byte) error
}

type JournalKind string

const (
	JournalHandover         JournalKind = "handover"
	JournalTake             JournalKind = "take"
	JournalOutput           JournalKind = "output"
	JournalSealed           JournalKind = "sealed"
	JournalFailedWrite      JournalKind = "failed_write"
	JournalDecided          JournalKind = "decided"
	JournalOwed             JournalKind = "owed"
	JournalUndecided        JournalKind = "undecided"
	JournalRefused          JournalKind = "refused"
	JournalAck              JournalKind = "ack"
	JournalCheckpoint       JournalKind = "checkpoint"
	JournalResponse         JournalKind = "response"
	JournalCaptureStart     JournalKind = "capture_start"
	JournalWithdrawn        JournalKind = "withdrawn"
	JournalReleased         JournalKind = "released"
	JournalStopTarget       JournalKind = "stop_target"
	JournalHeld             JournalKind = "held"
	JournalSyncFailed       JournalKind = "sync_failed"
	JournalUnsynced         JournalKind = "unsynced"
	JournalLateTake         JournalKind = "late_take"
	JournalWordsMatched     JournalKind = "outnumbered"
	JournalTranscriptRead   JournalKind = "transcript_read"
	JournalRestoredRows     JournalKind = "restored_rows"
	JournalRecoveryRow      JournalKind = "recovery_row"
	JournalRecoveryRepaired JournalKind = "recovery_repaired"
	JournalObservedRow      JournalKind = "observed_row"
	JournalRepairOwed       JournalKind = "repair_owed"
	JournalRepairDone       JournalKind = "repair_done"
)

const (
	JournalEvidenceRow    = "row"
	JournalEvidenceEcho   = "echo"
	JournalEvidenceResult = "result"

	JournalOutcomeTaken    = "taken"
	JournalOutcomeNotTaken = "not_taken"

	JournalAckSettled  = "settled"
	JournalAckRefused  = "refused"
	JournalAckUnsynced = "transcript_unread"
	JournalAckTaken    = "taken"
)

type JournalAttempt struct {
	ID   string `json:"id"`
	UUID string `json:"uuid"`
}

type JournalDropped struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

type JournalAcked struct {
	ID   string    `json:"id"`
	UUID string    `json:"uuid"`
	At   time.Time `json:"at"`
}

type JournalRecord struct {
	Seq               uint64           `json:"seq"`
	Kind              JournalKind      `json:"kind"`
	At                time.Time        `json:"at"`
	ID                string           `json:"id,omitempty"`
	UUID              string           `json:"uuid,omitempty"`
	LegacyUUID        string           `json:"legacy_uuid,omitempty"`
	DispatchMessageID string           `json:"message,omitempty"`
	Line              []byte           `json:"line,omitempty"`
	ReceiptRequired   bool             `json:"receipt_required,omitempty"`
	HandoffRecord     bool             `json:"handoff_record,omitempty"`
	ClaudePID         int              `json:"claude_pid,omitempty"`
	ClaudeStart       string           `json:"claude_start,omitempty"`
	ClaudeVersion     string           `json:"claude_version,omitempty"`
	Evidence          string           `json:"evidence,omitempty"`
	RowFound          bool             `json:"row_found,omitempty"`
	Row               string           `json:"row,omitempty"`
	RowUUID           string           `json:"row_uuid,omitempty"`
	Handovers         []JournalAttempt `json:"handovers,omitempty"`
	MessageID         string           `json:"message_id,omitempty"`
	ToolUseIDs        []string         `json:"tool_use_ids,omitempty"`
	ToolNames         []string         `json:"tool_names,omitempty"`
	Outcome           string           `json:"outcome,omitempty"`
	Count             int              `json:"count,omitempty"`
	Of                string           `json:"of,omitempty"`
	Request           uint64           `json:"request,omitempty"`
	Bytes             int              `json:"bytes,omitempty"`
	ToolUse           bool             `json:"tool_use,omitempty"`
	Final             bool             `json:"final,omitempty"`
	Auxiliary         bool             `json:"auxiliary,omitempty"`
	Data              []byte           `json:"data,omitempty"`
	CaptureID         string           `json:"capture_id,omitempty"`
	Reason            string           `json:"reason,omitempty"`
	Shown             string           `json:"shown,omitempty"`
	Cause             string           `json:"cause,omitempty"`
	Drop              string           `json:"drop,omitempty"`
	Dev               uint64           `json:"dev,omitempty"`
	Ino               uint64           `json:"ino,omitempty"`
	Size              int64            `json:"size,omitempty"`
	DirectoryFailed   bool             `json:"directory_failed,omitempty"`
	Provisional       bool             `json:"provisional,omitempty"`
	Stop              string           `json:"stop,omitempty"`
	Rows              []string         `json:"rows,omitempty"`
	Path              string           `json:"path,omitempty"`
	Dropped           []JournalDropped `json:"dropped,omitempty"`
	Acked             []JournalAcked   `json:"acked,omitempty"`
}

func (r JournalRecord) attempts() []JournalAttempt {
	switch r.Kind {
	case JournalOutput, JournalSealed, JournalFailedWrite, JournalObservedRow:
		return r.Handovers
	case JournalCheckpoint, JournalResponse, JournalCaptureStart, JournalSyncFailed, JournalTranscriptRead, JournalRestoredRows,
		JournalRepairOwed, JournalRepairDone:
		return nil
	}
	return []JournalAttempt{{ID: r.ID, UUID: r.UUID}}
}

func checkJournalRecord(r JournalRecord) error {
	switch r.Kind {
	case JournalCheckpoint:
		return errors.New("a checkpoint record is the journal's own")
	case JournalResponse:
		if r.Request < 1 || r.Bytes != len(r.Data) {
			return errors.New("a response record needs its request number and Bytes equal to len(Data)")
		}
		return nil
	case JournalCaptureStart:
		if r.CaptureID == "" {
			return errors.New("a capture_start record needs its capture id")
		}
		return nil
	case JournalSyncFailed:
		if r.Ino == 0 || r.Size < 0 {
			return errors.New("a sync_failed record needs its file's inode and a size of zero or more")
		}
		return nil
	case JournalTranscriptRead:
		if slices.ContainsFunc(r.Dropped, func(d JournalDropped) bool { return d.ID == "" }) {
			return errors.New("a transcript_read record names each dropped hand-over by its event id")
		}
		return nil
	case JournalRestoredRows:
		if len(r.Rows) == 0 {
			return errors.New("a restored_rows record needs its rows")
		}
		return nil
	case JournalObservedRow:
		switch {
		case len(r.Line) == 0 || r.Shown == "":
			return errors.New("an observed_row record needs its line and what the line shows")
		case slices.ContainsFunc(r.Handovers, func(a JournalAttempt) bool { return a.ID == "" || a.UUID == "" }) || len(r.Handovers) == 0:
			return errors.New("an observed_row record needs each hand-over of its turn, with its delivery id and attempt uuid")
		}
		return nil
	case JournalRepairOwed, JournalRepairDone:
		if len(r.Rows) == 0 || r.Path == "" {
			return fmt.Errorf("a %s record needs its rows and its transcript file", r.Kind)
		}
		return nil
	case JournalOutput, JournalSealed, JournalFailedWrite:
		if len(r.Handovers) == 0 {
			return fmt.Errorf("a %s record names no hand-over", r.Kind)
		}
		for _, a := range r.Handovers {
			if a.ID == "" || a.UUID == "" {
				return fmt.Errorf("a %s record names a hand-over without its delivery id and attempt uuid", r.Kind)
			}
		}
		return nil
	case JournalWithdrawn:
		if r.ID == "" || r.DispatchMessageID == "" {
			return errors.New("a withdrawn record needs its delivery id and Dispatch message")
		}
		return nil
	case JournalReleased:
		if r.ID == "" {
			return errors.New("a released record needs its delivery id")
		}
		return nil
	case JournalHandover, JournalHeld, JournalTake, JournalDecided, JournalOwed, JournalUndecided, JournalRefused, JournalAck, JournalStopTarget, JournalUnsynced, JournalLateTake,
		JournalWordsMatched, JournalRecoveryRow, JournalRecoveryRepaired:
		if r.ID == "" || r.UUID == "" {
			return fmt.Errorf("a %s record needs its delivery id and attempt uuid", r.Kind)
		}
		switch {
		case (r.Kind == JournalHandover || r.Kind == JournalHeld) && len(r.Line) == 0:
			return fmt.Errorf("a %s record needs its stdin line", r.Kind)
		case r.Kind == JournalHeld && r.DispatchMessageID == "" && !r.ReceiptRequired:
			return errors.New("a held record of an unmarked line needs its Dispatch message")
		case r.Kind == JournalRefused && r.Count < 1:
			return errors.New("a refused record needs its refusal number")
		case r.Kind == JournalUnsynced && r.Reason == "":
			return errors.New("an unsynced record needs its reason")
		case r.Kind == JournalWordsMatched && (r.Row == "" || r.Reason == ""):
			return errors.New("an outnumbered record needs its row and its reason")
		case r.Kind == JournalAck && r.Of == JournalAckRefused && r.Count < 1:
			return errors.New("an ack of a refused line needs its refusal number")
		case r.Kind == JournalRecoveryRow && (r.RowUUID == "" || r.Row == ""):
			return errors.New("a recovery_row record needs the row id of the frame's row and the parent that row names")
		case r.Kind == JournalRecoveryRepaired && len(r.Rows) != 2:
			return errors.New("a recovery_repaired record needs the two rows its repair wrote")
		case r.Kind == JournalAck && r.Of == JournalAckSettled && r.Count != 0:
			return errors.New("an ack of a settled line carries no refusal number")
		case r.Kind == JournalAck && (r.Of == JournalAckUnsynced || r.Of == JournalAckTaken) && r.Count != 0:
			return fmt.Errorf("an ack of a %s line carries no refusal number", r.Of)
		case r.Kind == JournalDecided && r.Outcome != JournalOutcomeTaken && r.Outcome != JournalOutcomeNotTaken:
			return fmt.Errorf("a decided record of unknown outcome %q", r.Outcome)
		case r.Kind == JournalAck && r.Of != JournalAckSettled && r.Of != JournalAckRefused && r.Of != JournalAckUnsynced && r.Of != JournalAckTaken:
			return fmt.Errorf("an ack of unknown line %q", r.Of)
		}
		return nil
	}
	return fmt.Errorf("unknown journal record kind %q", r.Kind)
}

func (j *Journal) ResponseSince(captureID string, seq uint64) (forwarded, toolUse bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, entry := range j.entries[:j.durable] {
		if r := entry.record; r.Kind == JournalResponse && !r.Auxiliary && r.CaptureID == captureID && r.Seq > seq {
			forwarded, toolUse = true, toolUse || r.ToolUse
		}
	}
	return forwarded, toolUse
}

func (j *Journal) CaptureStarted(captureID string, before uint64) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.ContainsFunc(j.entries[:j.durable], func(entry journalEntry) bool {
		r := entry.record
		return r.Kind == JournalCaptureStart && r.CaptureID == captureID && r.Seq < before
	})
}

type JournalReceipt struct {
	Attempt JournalAttempt
	Of      string
	Count   int
	Reason  string
	Drop    string
	Outcome string
}

type JournalHolds func(JournalAttempt) (bool, error)

type JournalOptions struct {
	Path  string
	Sink  JournalSink
	Holds JournalHolds
	Read  func()
	Mark  func() (*JournalRecord, bool)
	Log   *log.Logger

	openFile     func(name string, flag int, perm os.FileMode) (journalFile, error)
	syncDir      func(dir string) error
	rewriteEvery int
}

type journalFile interface {
	io.WriterAt
	Sync() error
	Truncate(size int64) error
	Close() error
}

func openJournalFile(name string, flag int, perm os.FileMode) (journalFile, error) {
	file, err := os.OpenFile(name, flag, perm&^0o111)
	if err != nil {
		return nil, err
	}
	return file, nil
}

var (
	defaultOpenJournalFile = openJournalFile
	defaultSyncJournalDir  = syncJournalDir

	ErrJournalNotWritten  = errors.New("the journal did not write the records")
	ErrJournalUnconfirmed = errors.New("the journal's store has not confirmed the records")
	errRenameUnsynced     = errors.New("sync the journal's directory after a rewrite")
)

const journalRewriteEvery = 256

type journalEntry struct {
	record JournalRecord
	line   []byte
}

type journalBatch struct {
	entries []journalEntry
	data    []byte
}

type journalWait struct {
	records []JournalRecord
	rewrite bool
	holds   JournalHolds
	done    chan error
}

type Journal struct {
	path         string
	sink         JournalSink
	holds        JournalHolds
	read         func()
	mark         func() (*JournalRecord, bool)
	openFile     func(name string, flag int, perm os.FileMode) (journalFile, error)
	syncDir      func(dir string) error
	log          *log.Logger
	rewriteEvery int
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}

	mu      sync.Mutex
	wake    *sync.Cond
	pending []*journalWait
	closed  bool
	entries []journalEntry
	durable int

	file        journalFile
	size        int64
	next        uint64
	appended    int
	unconfirmed *journalBatch
	dirty       bool
	dirUnsynced bool
}

func OpenJournal(ctx context.Context, opts JournalOptions) (*Journal, error) {
	j := &Journal{path: opts.Path, sink: opts.Sink, holds: opts.Holds, read: opts.Read, mark: opts.Mark, openFile: opts.openFile, syncDir: opts.syncDir, log: opts.Log, rewriteEvery: opts.rewriteEvery, done: make(chan struct{})}
	if j.rewriteEvery <= 0 {
		j.rewriteEvery = journalRewriteEvery
	}
	if j.openFile == nil {
		j.openFile = defaultOpenJournalFile
	}
	if j.syncDir == nil {
		j.syncDir = defaultSyncJournalDir
	}
	if j.log == nil {
		j.log = log.New(io.Discard, "", 0)
	}
	j.wake = sync.NewCond(&j.mu)
	dir := filepath.Dir(j.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	if err := j.syncDir(filepath.Dir(dir)); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(j.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	entries, err := parseJournal(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", j.path, err)
	}
	if j.sink != nil {
		if entries, err = j.restore(ctx, entries); err != nil {
			return nil, err
		}
	}
	if len(entries) > 0 {
		j.next = entries[len(entries)-1].record.Seq
	}
	j.next++
	kept, dropped, acked, keptErr := keptJournal(entries, j.holds)
	if keptErr == nil {
		if kept, err = j.withDropped(kept, dropped, acked); err != nil {
			return nil, err
		}
	}
	kept, err = j.withCheckpoint(entries, kept)
	if err != nil {
		return nil, err
	}
	if err := j.replace(ctx, kept); err != nil {
		if j.file != nil {
			_ = j.file.Close()
		}
		return nil, err
	}
	j.ctx, j.cancel = context.WithCancel(context.WithoutCancel(ctx))
	go j.write()
	return j, nil
}

func (j *Journal) restore(ctx context.Context, local []journalEntry) ([]journalEntry, error) {
	data, err := j.sink.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("load the journal's store: %w", err)
	}
	stored, err := parseJournal(data)
	if err != nil {
		return nil, fmt.Errorf("the journal's store: %w", err)
	}
	var last uint64
	bySeq := make(map[uint64]journalEntry, len(stored)+len(local))
	for _, entry := range stored {
		bySeq[entry.record.Seq] = entry
		last = max(last, entry.record.Seq)
	}
	var behind []byte
	for _, entry := range local {
		if _, ok := bySeq[entry.record.Seq]; !ok {
			bySeq[entry.record.Seq] = entry
		}
		if entry.record.Seq > last {
			behind = append(behind, entry.line...)
		}
	}
	if len(behind) > 0 {
		if err := j.sink.Append(ctx, behind); err != nil {
			return nil, fmt.Errorf("send the journal's store the records it lacks: %w", err)
		}
	}
	entries := make([]journalEntry, 0, len(bySeq))
	for _, entry := range bySeq {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b journalEntry) int { return cmp.Compare(a.record.Seq, b.record.Seq) })
	return entries, nil
}

func parseJournal(data []byte) ([]journalEntry, error) {
	var entries []journalEntry
	var damaged error
	for {
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			return entries, nil
		}
		line := data[:end+1]
		data = data[end+1:]
		var record JournalRecord
		if err := json.Unmarshal(line, &record); err != nil {
			if damaged == nil {
				damaged = fmt.Errorf("a damaged journal line after %d records: %w", len(entries), err)
			}
			continue
		}
		if damaged != nil {
			return nil, damaged
		}
		entries = append(entries, journalEntry{record: record, line: bytes.Clone(line)})
	}
}

func receiptsOwed(entries []journalEntry) (owed map[JournalReceipt]JournalRecord, waiting map[JournalAttempt]bool) {
	capable := make(map[JournalAttempt]bool)
	marked := make(map[JournalAttempt]bool)
	for _, entry := range entries {
		r := entry.record
		a := JournalAttempt{ID: r.ID, UUID: r.UUID}
		if (r.Kind == JournalHandover || r.Kind == JournalHeld || r.Kind == JournalOwed || r.Kind == JournalUndecided) && r.ReceiptRequired {
			capable[a] = true
		}
		if r.Kind == JournalOwed || r.Kind == JournalUndecided {
			marked[a] = true
		}
	}
	owed = make(map[JournalReceipt]JournalRecord)
	answered := make(map[JournalAttempt]bool)
	took := make(map[JournalAttempt]bool)
	for _, entry := range entries {
		r := entry.record
		receipt := JournalReceipt{Attempt: JournalAttempt{ID: r.ID, UUID: r.UUID}}
		if !capable[receipt.Attempt] || !marked[receipt.Attempt] {
			continue
		}
		switch r.Kind {
		case JournalTake:
			receipt.Of = JournalAckSettled
			took[receipt.Attempt] = true
		case JournalOwed:
			receipt.Of = JournalAckSettled
			if _, owes := owed[receipt]; owes || !r.ReceiptRequired || !took[receipt.Attempt] {
				continue
			}
		case JournalRefused:
			receipt.Of, receipt.Count = JournalAckRefused, r.Count
		case JournalUnsynced:
			receipt.Of = JournalAckUnsynced
		case JournalLateTake:
			receipt.Of = JournalAckTaken
		case JournalAck:
			receipt.Of, receipt.Count = r.Of, r.Count
			delete(owed, receipt)
			if r.Of == JournalAckSettled {
				delete(owed, JournalReceipt{Attempt: receipt.Attempt, Of: JournalAckTaken})
			}
			continue
		default:
			continue
		}
		answered[receipt.Attempt] = true
		if _, ok := owed[receipt]; !ok {
			owed[receipt] = r
		}
	}
	waiting = make(map[JournalAttempt]bool)
	for a := range marked {
		if capable[a] && !answered[a] {
			waiting[a] = true
		}
	}
	for receipt := range owed {
		waiting[receipt.Attempt] = true
	}
	return owed, waiting
}

func keptJournal(entries []journalEntry, holds JournalHolds) ([]journalEntry, []JournalDropped, []JournalAcked, error) {
	if holds == nil {
		for i := len(entries) - 1; i >= 0; i-- {
			if r := entries[i].record; r.Kind == JournalTranscriptRead {
				return entries, r.Dropped, r.Acked, nil
			}
		}
		return entries, nil, nil, nil
	}
	_, waiting := receiptsOwed(entries)
	decided, notTaken, handoffRefused := make(map[JournalAttempt]bool), make(map[JournalAttempt]bool), make(map[JournalAttempt]bool)
	beyondAcks := make(map[JournalAttempt]bool)
	message := make(map[JournalAttempt]string)
	withdrawn := make(map[string]bool)
	acked := make(map[JournalAttempt]time.Time)
	var order []JournalAttempt
	for _, entry := range entries {
		r := entry.record
		for _, a := range r.attempts() {
			if _, ok := decided[a]; !ok {
				decided[a] = false
				order = append(order, a)
			}
			beyondAcks[a] = beyondAcks[a] || r.Kind != JournalAck
		}
		a := JournalAttempt{ID: r.ID, UUID: r.UUID}
		switch r.Kind {
		case JournalDecided:
			if r.Outcome == JournalOutcomeTaken && r.RowFound {
				decided[a] = true
			}
			if r.Outcome == JournalOutcomeNotTaken {
				notTaken[a] = true
			}
		case JournalHandover, JournalHeld:
			notTaken[a], handoffRefused[a] = false, false
			if r.DispatchMessageID != "" {
				message[a] = r.DispatchMessageID
			}
			if r.Kind == JournalHandover {
				delete(acked, a)
			}
		case JournalRefused:
			if r.Outcome == receiptHandoffRefused {
				handoffRefused[a] = true
			}
		case JournalWithdrawn:
			if !r.Provisional {
				withdrawn[r.DispatchMessageID] = true
			}
		case JournalAck:
			if r.Of == JournalAckSettled {
				acked[a] = r.At
			}
		case JournalTranscriptRead:
			for _, e := range r.Acked {
				acked[JournalAttempt{ID: e.ID, UUID: e.UUID}] = e.At
			}
		}
	}
	settled := make(map[JournalAttempt]bool, len(order))
	countKept := make(map[JournalAttempt]bool)
	for _, a := range order {
		held, err := holds(a)
		if err != nil {
			return entries, nil, nil, err
		}
		over := held || decided[a] || handoffRefused[a] || message[a] != "" && withdrawn[message[a]]
		settled[a] = (over || notTaken[a]) && !waiting[a]
		countKept[a] = !over && notTaken[a]
	}
	owing, closed := openRepairs(entries)
	rowHeld := make(map[string]bool)
	for _, entry := range entries {
		r := entry.record
		if _, asked := rowHeld[r.RowUUID]; r.Kind != JournalObservedRow || r.RowUUID == "" || asked {
			continue
		}
		held, err := holds(JournalAttempt{UUID: r.RowUUID})
		if err != nil {
			return entries, nil, nil, err
		}
		rowHeld[r.RowUUID] = held
	}
	captures := make(map[string]bool)
	newestCapture := -1
	bounds := make(map[int]bool)
	open := false
	barring := make(map[transcriptInode]int)
	newestRead := -1
	var dropped []JournalDropped
	for i, entry := range entries {
		r := entry.record
		switch {
		case r.Kind == JournalCaptureStart:
			newestCapture = i
			if open {
				bounds[i], open = true, false
			}
		case r.Kind == JournalHandover && r.CaptureID != "" && !settled[JournalAttempt{ID: r.ID, UUID: r.UUID}]:
			captures[r.CaptureID], open = true, true
		case r.Kind == JournalSyncFailed:
			inode := transcriptInode{dev: r.Dev, ino: r.Ino}
			if before, ok := barring[inode]; !ok || syncFailureOf(r).covers(syncFailureOf(entries[before].record)) {
				barring[inode] = i
			}
		case r.Kind == JournalTranscriptRead:
			newestRead = i
			dropped = append(dropped, r.Dropped...)
		}
		if r.Kind == JournalHandover && r.DispatchMessageID == "" && settled[JournalAttempt{ID: r.ID, UUID: r.UUID}] {
			dropped = append(dropped, JournalDropped{ID: r.ID, At: r.At})
		}
	}
	awaiting := make(map[string]bool)
	var kept []journalEntry
	for i, entry := range entries {
		r := entry.record
		switch r.Kind {
		case JournalResponse:
			if !r.Auxiliary && awaiting[r.CaptureID] {
				awaiting[r.CaptureID] = false
				kept = append(kept, entry)
			}
		case JournalCaptureStart:
			if captures[r.CaptureID] || bounds[i] || i == newestCapture {
				kept = append(kept, entry)
			}
		case JournalHeld:
			if a := (JournalAttempt{ID: r.ID, UUID: r.UUID}); waiting[a] || !withdrawn[r.DispatchMessageID] && !settled[a] {
				kept = append(kept, entry)
			}
		case JournalObservedRow:
			if owing[r.RowUUID] || !rowHeld[r.RowUUID] {
				kept = append(kept, entry)
			}
		case JournalRepairOwed, JournalRepairDone:
			if !closed[i] {
				kept = append(kept, entry)
			}
		case JournalWithdrawn, JournalReleased, JournalWordsMatched:
			kept = append(kept, entry)
		case JournalRestoredRows:
			if restoredRowsLive(r) {
				kept = append(kept, entry)
			}
		case JournalTranscriptRead:
			if i == newestRead {
				kept = append(kept, entry)
			}
		case JournalSyncFailed:
			if barring[transcriptInode{dev: r.Dev, ino: r.Ino}] == i {
				kept = append(kept, entry)
			}
		case JournalRefused:
			if a := (JournalAttempt{ID: r.ID, UUID: r.UUID}); countKept[a] || !settled[a] {
				kept = append(kept, entry)
			}
		case JournalAck:
			if a := (JournalAttempt{ID: r.ID, UUID: r.UUID}); beyondAcks[a] && !settled[a] || newestRead < 0 && r.Of == JournalAckSettled && redeliverable(r.At) {
				kept = append(kept, entry)
			}
		default:
			if slices.ContainsFunc(r.attempts(), func(a JournalAttempt) bool { return !settled[a] }) {
				kept = append(kept, entry)
				if r.Kind == JournalHandover && r.CaptureID != "" {
					awaiting[r.CaptureID] = true
				}
			}
		}
	}
	return kept, liveDropped(dropped), liveAcked(acked), nil
}

func liveAcked(acked map[JournalAttempt]time.Time) []JournalAcked {
	var live []JournalAcked
	for a, at := range acked {
		if redeliverable(at) {
			live = append(live, JournalAcked{ID: a.ID, UUID: a.UUID, At: at})
		}
	}
	slices.SortFunc(live, func(x, y JournalAcked) int {
		return cmp.Or(x.At.Compare(y.At), cmp.Compare(x.ID, y.ID), cmp.Compare(x.UUID, y.UUID))
	})
	return live
}

func liveDropped(dropped []JournalDropped) []JournalDropped {
	newest := make(map[string]time.Time, len(dropped))
	for _, d := range dropped {
		if at, ok := newest[d.ID]; !ok || d.At.After(at) {
			newest[d.ID] = d.At
		}
	}
	var live []JournalDropped
	for id, at := range newest {
		if d := (JournalDropped{ID: id, At: at}); droppedLive(d) {
			live = append(live, d)
		}
	}
	slices.SortFunc(live, func(x, y JournalDropped) int { return cmp.Or(x.At.Compare(y.At), cmp.Compare(x.ID, y.ID)) })
	return live
}

func droppedLive(d JournalDropped) bool {
	return redeliverable(d.At)
}

func redeliverable(at time.Time) bool {
	return time.Since(at) <= deliveryDuplicateWindow+keptRoleWindowMax
}

const keptRoleWindowMax = 3 * time.Hour

func (j *Journal) withDropped(kept []journalEntry, dropped []JournalDropped, acked []JournalAcked) ([]journalEntry, error) {
	newest := -1
	for i, entry := range kept {
		if entry.record.Kind == JournalTranscriptRead {
			newest = i
		}
	}
	if newest < 0 || slices.EqualFunc(kept[newest].record.Dropped, dropped, func(x, y JournalDropped) bool { return x.ID == y.ID && x.At.Equal(y.At) }) &&
		slices.EqualFunc(kept[newest].record.Acked, acked, func(x, y JournalAcked) bool { return x.ID == y.ID && x.UUID == y.UUID && x.At.Equal(y.At) }) {
		return kept, nil
	}
	read := kept[newest].record
	read.Dropped, read.Acked = dropped, acked
	entry, err := j.newEntry(read)
	if err != nil {
		return nil, err
	}
	return append(slices.Delete(slices.Clone(kept), newest, newest+1), entry), nil
}

func openRepairs(entries []journalEntry) (owing map[string]bool, closed map[int]bool) {
	owing, closed = make(map[string]bool), make(map[int]bool)
	done := make(map[string]int)
	for i, entry := range entries {
		if r := entry.record; r.Kind == JournalRepairDone {
			done[r.Path] = i
			closed[i] = true
		}
	}
	for i, entry := range entries {
		r := entry.record
		if r.Kind != JournalRepairOwed {
			continue
		}
		if last, ok := done[r.Path]; ok && last > i {
			closed[i] = true
			continue
		}
		for _, row := range r.Rows {
			owing[row] = true
		}
	}
	return owing, closed
}

func restoredRowsLive(r JournalRecord) bool {
	return time.Since(r.At) <= deliveryDuplicateWindow+restoredSkew
}

func (j *Journal) Append(records ...JournalRecord) error {
	for _, r := range records {
		if err := checkJournalRecord(r); err != nil {
			return fmt.Errorf("%w: %w", ErrJournalNotWritten, err)
		}
	}
	return j.wait(&journalWait{records: records})
}

func (j *Journal) Flush() error {
	return j.wait(&journalWait{})
}

func (j *Journal) Rewrite(holds JournalHolds) error {
	return j.wait(&journalWait{rewrite: true, holds: holds})
}

func (j *Journal) Records() []JournalRecord {
	j.mu.Lock()
	defer j.mu.Unlock()
	return recordsOf(j.entries)
}

func recordsOf(entries []journalEntry) []JournalRecord {
	records := make([]JournalRecord, 0, len(entries))
	for _, entry := range entries {
		if entry.record.Kind != JournalCheckpoint {
			records = append(records, entry.record)
		}
	}
	return records
}

func (j *Journal) Receipts() []JournalReceipt {
	j.mu.Lock()
	defer j.mu.Unlock()
	owed, _ := receiptsOwed(j.entries[:j.durable])
	receipts := make([]JournalReceipt, 0, len(owed))
	for receipt := range owed {
		receipts = append(receipts, receipt)
	}
	slices.SortFunc(receipts, func(a, b JournalReceipt) int { return cmp.Compare(owed[a].Seq, owed[b].Seq) })
	for i := range receipts {
		r := owed[receipts[i]]
		receipts[i].Reason, receipts[i].Drop, receipts[i].Outcome = r.Reason, r.Drop, r.Outcome
	}
	return receipts
}

func (j *Journal) Close() error {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		<-j.done
		return nil
	}
	j.closed = true
	j.wake.Broadcast()
	j.mu.Unlock()
	j.cancel()
	<-j.done
	return j.file.Close()
}

func (j *Journal) wait(w *journalWait) error {
	w.done = make(chan error, 1)
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return fmt.Errorf("%w: the journal is closed", ErrJournalNotWritten)
	}
	j.pending = append(j.pending, w)
	j.wake.Signal()
	j.mu.Unlock()
	return <-w.done
}

func (j *Journal) write() {
	defer close(j.done)
	for {
		j.mu.Lock()
		for len(j.pending) == 0 && !j.closed {
			j.wake.Wait()
		}
		waits := j.pending
		j.pending = nil
		j.mu.Unlock()
		if len(waits) == 0 {
			return
		}
		var appends, rewrites []*journalWait
		for _, w := range waits {
			if w.rewrite {
				rewrites = append(rewrites, w)
			} else {
				appends = append(appends, w)
			}
		}
		if len(appends) > 0 {
			j.commit(appends)
		}
		for _, w := range rewrites {
			err := j.rewrite(w.holds)
			j.logRewrite(err)
			w.done <- err
		}
		if j.appended >= j.rewriteEvery && j.unconfirmed == nil && j.readTranscript() {
			j.logRewrite(j.rewrite(j.holds))
		}
	}
}

func (j *Journal) logRewrite(err error) {
	switch {
	case err == nil:
	case errors.Is(err, errRenameUnsynced):
		j.log.Printf("the journal appends nothing until a sync of its directory succeeds, since a power loss may undo its rewrite's rename: %v", err)
	default:
		j.log.Printf("a rewrite of the journal failed, and its file keeps every record: %v", err)
	}
}

func (j *Journal) readTranscript() bool {
	if j.read != nil {
		j.read()
	}
	if j.mark == nil {
		return true
	}
	read, rewrite := j.mark()
	return rewrite && (read == nil || j.append([]JournalRecord{*read}) == nil)
}

func (j *Journal) commit(waits []*journalWait) {
	if err := j.resend(); err != nil {
		for _, w := range waits {
			if len(w.records) == 0 {
				w.done <- fmt.Errorf("%w: %w", ErrJournalUnconfirmed, err)
			} else {
				w.done <- fmt.Errorf("%w: the store has not confirmed an earlier batch: %w", ErrJournalNotWritten, err)
			}
		}
		return
	}
	var records []JournalRecord
	for _, w := range waits {
		records = append(records, w.records...)
	}
	var err error
	if len(records) > 0 {
		err = j.append(records)
	}
	for _, w := range waits {
		if len(w.records) == 0 && j.unconfirmed == nil {
			w.done <- nil
		} else {
			w.done <- err
		}
	}
}

func (j *Journal) resend() error {
	if j.unconfirmed == nil {
		return nil
	}
	if err := j.sink.Append(j.ctx, j.unconfirmed.data); err != nil {
		return err
	}
	j.mu.Lock()
	j.durable = len(j.entries)
	j.mu.Unlock()
	j.appended += len(j.unconfirmed.entries)
	j.unconfirmed = nil
	return nil
}

func (j *Journal) append(records []JournalRecord) error {
	if j.dirUnsynced {
		if err := j.syncDir(filepath.Dir(j.path)); err != nil {
			return fmt.Errorf("%w: the journal's directory is not synced since a rewrite: %w", ErrJournalNotWritten, err)
		}
		j.dirUnsynced = false
	}
	if j.dirty {
		if err := j.truncate(); err != nil {
			return fmt.Errorf("%w: %w", ErrJournalNotWritten, err)
		}
	}
	at := time.Now().UTC()
	var data []byte
	for i, record := range records {
		record.Seq, record.At = j.next+uint64(i), at
		line, err := json.Marshal(record)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrJournalNotWritten, err)
		}
		data = append(append(data, line...), '\n')
	}
	entries, err := parseJournal(data)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrJournalNotWritten, err)
	}
	_, err = j.file.WriteAt(data, j.size)
	if err == nil {
		err = j.file.Sync()
	}
	if err != nil {
		if j.truncate() != nil {
			j.dirty = true
		}
		return fmt.Errorf("%w: %w", ErrJournalNotWritten, err)
	}
	j.size += int64(len(data))
	j.next += uint64(len(records))
	j.mu.Lock()
	j.entries = append(j.entries, entries...)
	j.mu.Unlock()
	if j.sink != nil {
		if err := j.sink.Append(j.ctx, data); err != nil {
			j.unconfirmed = &journalBatch{entries: entries, data: data}
			return fmt.Errorf("%w: %w", ErrJournalUnconfirmed, err)
		}
	}
	j.mu.Lock()
	j.durable = len(j.entries)
	j.mu.Unlock()
	j.appended += len(records)
	return nil
}

func (j *Journal) truncate() error {
	if err := j.file.Truncate(j.size); err != nil {
		return err
	}
	if err := j.file.Sync(); err != nil {
		return err
	}
	j.dirty = false
	return nil
}

func (j *Journal) rewrite(holds JournalHolds) error {
	if j.unconfirmed != nil {
		return fmt.Errorf("%w: a rewrite waits for the store", ErrJournalUnconfirmed)
	}
	j.appended = 0
	kept, dropped, acked, err := keptJournal(j.entries, holds)
	if err != nil {
		return fmt.Errorf("the journal kept every record: %w", err)
	}
	if kept, err = j.withDropped(kept, dropped, acked); err != nil {
		return err
	}
	if kept, err = j.withCheckpoint(j.entries, kept); err != nil {
		return err
	}
	if slices.EqualFunc(kept, j.entries, func(k, e journalEntry) bool { return bytes.Equal(k.line, e.line) }) {
		return nil
	}
	return j.replace(j.ctx, kept)
}

func (j *Journal) withCheckpoint(entries, kept []journalEntry) ([]journalEntry, error) {
	if len(entries) == 0 {
		return kept, nil
	}
	top := entries[len(entries)-1]
	if len(kept) > 0 && kept[len(kept)-1].record.Seq >= top.record.Seq {
		return kept, nil
	}
	if top.record.Kind == JournalCheckpoint {
		return append(kept, top), nil
	}
	checkpoint, err := j.newEntry(JournalRecord{Kind: JournalCheckpoint})
	if err != nil {
		return nil, err
	}
	return append(kept, checkpoint), nil
}

func (j *Journal) newEntry(record JournalRecord) (journalEntry, error) {
	record.Seq = j.next
	if record.At.IsZero() {
		record.At = time.Now().UTC()
	}
	line, err := json.Marshal(record)
	if err != nil {
		return journalEntry{}, err
	}
	entries, err := parseJournal(append(line, '\n'))
	if err != nil {
		return journalEntry{}, err
	}
	j.next++
	return entries[0], nil
}

func (j *Journal) replace(ctx context.Context, entries []journalEntry) error {
	temp := j.path + ".rewrite"
	if err := os.Remove(temp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := j.openFile(temp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	var data []byte
	for _, entry := range entries {
		data = append(data, entry.line...)
	}
	_, err = file.WriteAt(data, 0)
	if err == nil {
		err = file.Sync()
	}
	if err == nil && j.sink != nil {
		if err = j.sink.Replace(ctx, data); err != nil {
			err = fmt.Errorf("replace the journal's store: %w", err)
		}
	}
	if err == nil {
		err = os.Rename(temp, j.path)
	}
	if err != nil {
		_ = file.Close()
		_ = os.Remove(temp)
		return err
	}
	if j.file != nil {
		_ = j.file.Close()
	}
	j.file, j.size, j.dirty, j.appended = file, int64(len(data)), false, 0
	j.mu.Lock()
	j.entries = entries
	j.durable = len(entries)
	j.mu.Unlock()
	if err := j.syncDir(filepath.Dir(j.path)); err != nil {
		j.dirUnsynced = true
		return fmt.Errorf("%w: %w", errRenameUnsynced, err)
	}
	j.dirUnsynced = false
	return nil
}

func syncJournalDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if closeErr := d.Close(); err == nil {
		err = closeErr
	}
	return err
}
