package claudebridge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A restarted bridge decides each frame an earlier bridge of the session handed over and left
// undecided (agreed C), from the journal and a read of the restored transcript:
//
//   - C4: the read fails. The delivery stays owed (B3) and is not handed over; a redelivery gets
//     the answer a live bridge gives a frame no read decided (refuseUnread).
//   - C2: the transcript holds the delivery's own row, a fold attachment naming it, or a row whose
//     parent chain reaches its attempt UUID, in the session's transcript or its sidechain files.
//     It is taken (a decided record), not handed over again.
//   - C3: the journal holds output, a failed write or a model response after the handover. It is
//     not handed over again: taken where the journal holds a take of it, else undecided and owned.
//   - C1: none of those, and the journal holds a positive witness that no model response reached
//     Claude Code after the handover: a capture whose start comes before the handover and names
//     the capture the handover names, and no response record after it. Only then is the exact
//     frame the record holds handed over once more. Without that witness the delivery is undecided
//     and owned (B3): the absence of a record proves nothing.
//
// Nothing is decided while the Claude Code process a handover names (its pid and start identity)
// still lives: a second Claude Code on the same session would be a second actor.

// attemptState is what the durable journal holds of one attempt, and what the restart decided.
type attemptState struct {
	handover *JournalRecord
	earlier  bool // its newest handover came before this bridge's start
	taken    bool
	refused  int
	output   bool
	outcome  string
}

const (
	recoveredTaken     = "taken"
	recoveredUndecided = "undecided"
	recoveredOwed      = "owed"
	recoveredReplayed  = "replayed"
)

// indexJournal adds records, durable now, to what the bridge holds of each attempt.
func (b *bridge) indexJournal(records []JournalRecord) {
	if b.attempts == nil {
		b.attempts = make(map[JournalAttempt]*attemptState)
	}
	state := func(a JournalAttempt) *attemptState {
		s := b.attempts[a]
		if s == nil {
			s = &attemptState{}
			b.attempts[a] = s
		}
		return s
	}
	for i := range records {
		r := records[i]
		switch r.Kind {
		case JournalHandover:
			s := state(JournalAttempt{ID: r.ID, UUID: r.UUID})
			s.handover, s.earlier = &r, b.journal == nil || !b.recovered
		case JournalTake:
			state(JournalAttempt{ID: r.ID, UUID: r.UUID}).taken = true
		case JournalDecided:
			if r.Outcome == JournalOutcomeTaken {
				state(JournalAttempt{ID: r.ID, UUID: r.UUID}).taken = true
			}
		case JournalRefused:
			s := state(JournalAttempt{ID: r.ID, UUID: r.UUID})
			s.refused = max(s.refused, r.Count)
		case JournalOutput, JournalFailedWrite:
			for _, a := range r.Handovers {
				state(a).output = true
			}
		}
	}
}

// recoveryRead is a whole read of the restored transcript for the restart's decisions: the
// UUIDs that the session's transcript and its sidechain files hold as user rows or fold sources,
// and the parent of each row.
type recoveryRead struct {
	taken   map[string]struct{}
	parents map[string]string
}

// descends answers whether the read holds the attempt uuid's own row, a fold of it, or a row whose
// parent chain reaches it.
func (r recoveryRead) descends(uuid string) bool {
	if _, ok := r.taken[uuid]; ok {
		return true
	}
	for row := range r.parents {
		seen := 0
		for at := row; at != "" && seen <= len(r.parents); seen++ {
			parent, ok := r.parents[at]
			if !ok {
				break
			}
			if parent == uuid {
				return true
			}
			at = parent
		}
	}
	return false
}

// readForRecovery reads every transcript file of the session under the configuration directory:
// <config>/projects/<project>/<session>.jsonl and <config>/projects/<project>/<session>/
// subagents/*.jsonl. Any failure fails the whole read.
func (cfg Config) readForRecovery() (recoveryRead, error) {
	read := recoveryRead{taken: make(map[string]struct{}), parents: make(map[string]string)}
	config, err := claudeConfigDir(cfg.Env)
	if err != nil {
		return read, err
	}
	projects := filepath.Join(config, "projects")
	entries, err := os.ReadDir(projects)
	if errors.Is(err, os.ErrNotExist) {
		return read, nil
	}
	if err != nil {
		return read, err
	}
	for _, entry := range entries {
		project := filepath.Join(projects, entry.Name())
		if info, err := os.Stat(project); err != nil || !info.IsDir() {
			continue
		}
		files := []string{filepath.Join(project, cfg.SessionID+".jsonl")}
		sidechains, err := filepath.Glob(filepath.Join(project, cfg.SessionID, "subagents", "*.jsonl"))
		if err != nil {
			return read, err
		}
		files = append(files, sidechains...)
		for _, path := range files {
			if err := read.file(path); err != nil {
				return read, err
			}
		}
	}
	return read, nil
}

func (r recoveryRead) file(path string) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		start, ok := rowStart(line)
		if !ok {
			continue
		}
		var row struct {
			transcriptRow
			ParentUUID string `json:"parentUuid"`
		}
		if json.Unmarshal(line[start:], &row) != nil {
			continue
		}
		if row.Type == "user" && row.Message.Role == "user" && row.UUID != "" {
			r.taken[row.UUID] = struct{}{}
		}
		if row.Type == "attachment" && row.Attachment.Type == "queued_command" && row.Attachment.SourceUUID != "" {
			r.taken[row.Attachment.SourceUUID] = struct{}{}
		}
		if row.UUID != "" && row.ParentUUID != "" {
			r.parents[row.UUID] = row.ParentUUID
		}
	}
}

// recoverJournal decides, once the journal is open, each attempt an earlier bridge handed over
// that the journal leaves undecided. It waits, reading again rereadDelay apart on the clock,
// while a Claude Code process a handover names still lives.
func (b *bridge) recoverJournal() {
	var open []JournalAttempt
	for a, s := range b.attempts {
		if s.handover != nil && s.earlier && s.outcome == "" {
			open = append(open, a)
		}
	}
	slices.SortFunc(open, func(x, y JournalAttempt) int {
		return int(b.attempts[x].handover.Seq) - int(b.attempts[y].handover.Seq)
	})
	for _, a := range open {
		h := b.attempts[a].handover
		if h.ClaudePID != 0 && processLives(h.ClaudePID, h.ClaudeStart) {
			b.log.Printf("the restart decides nothing yet: Claude Code %d (%s), which handed attempt %s over, still runs", h.ClaudePID, h.ClaudeStart, a.UUID)
			b.recoverRetry = b.cfg.clock().After(rereadDelay)
			return
		}
	}
	b.recovered = true
	if len(open) == 0 {
		b.startQueued()
		return
	}
	read, err := b.cfg.readForRecovery()
	for _, a := range open {
		b.recoverAttempt(a, read, err)
	}
	b.recheckQueue()
	b.startQueued()
}

// recoverAttempt decides one attempt (C1 to C4).
func (b *bridge) recoverAttempt(a JournalAttempt, read recoveryRead, readErr error) {
	s := b.attempts[a]
	h := s.handover
	d := delivery{id: a.ID, uuid: a.UUID, legacy: h.LegacyUUID, message: h.Message, receipts: h.ReceiptRequired}
	forwarded, _ := b.journal.ResponseSince(h.Seq)
	covered := h.CaptureID != "" && b.journal.CaptureStarted(h.CaptureID, h.Seq) && !forwarded
	switch {
	case readErr != nil:
		b.log.Printf("the restart keeps attempt %s owed: the read of the restored transcript failed: %v", a.UUID, readErr)
		s.outcome = recoveredOwed
		b.record(&journalOp{records: []JournalRecord{markRecord(JournalOwed, d)}, durable: func() {}, unwritable: keepTrying})
	case read.descends(a.UUID):
		b.log.Printf("the restart takes attempt %s: the restored transcript holds it or a turn it began", a.UUID)
		s.outcome = recoveredTaken
		b.recordDecided(d, JournalOutcomeTaken)
	case s.output || forwarded:
		if s.taken {
			b.log.Printf("the restart takes attempt %s with its turn incomplete: the journal holds output after its handover and a take of it", a.UUID)
			s.outcome = recoveredTaken
			b.recordDecided(d, JournalOutcomeTaken)
			return
		}
		b.log.Printf("the restart leaves attempt %s undecided: the journal holds output after its handover and no take of it", a.UUID)
		s.outcome = recoveredUndecided
		b.record(&journalOp{records: []JournalRecord{markRecord(JournalUndecided, d)}, durable: func() {}, unwritable: keepTrying})
	case covered:
		b.log.Printf("the restart hands attempt %s over once more: no model response reached Claude Code after its handover", a.UUID)
		s.outcome = recoveredReplayed
		d.line = h.Line
		b.queue = slices.Insert(b.queue, 0, d)
	default:
		b.log.Printf("the restart leaves attempt %s undecided: nothing the journal holds proves that no model response reached Claude Code after its handover", a.UUID)
		s.outcome = recoveredUndecided
		b.record(&journalOp{records: []JournalRecord{markRecord(JournalUndecided, d)}, durable: func() {}, unwritable: keepTrying})
	}
}

func keepTrying(error) bool { return true }

// recordDecided records a restart's decision of d.
func (b *bridge) recordDecided(d delivery, outcome string) {
	b.record(&journalOp{records: []JournalRecord{{Kind: JournalDecided, ID: d.id, UUID: d.uuid, Outcome: outcome}},
		durable: func() {}, unwritable: keepTrying})
}

// answeredFromJournal answers d from what the journal holds of its attempt, and answers whether
// it did: a delivery whose third refusal the journal holds is refused, given up; a delivery the
// restart left owed, undecided, taken or replayed is answered as that decision says, and never
// handed over twice.
func (b *bridge) answeredFromJournal(d *delivery) bool {
	s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]
	switch {
	case d.uuid == "" || s == nil:
		return false
	case s.refused >= 3:
		b.log.Printf("Envoy delivery %s is refused: its client gave it up at its third refusal", d.id)
		d.respond(errors.New("Claude Code refused this delivery three times; it is given up"))
	case s.outcome == recoveredTaken:
		d.respond(nil)
	case s.outcome == recoveredOwed:
		b.refuseUnread(*d)
	case s.outcome == recoveredUndecided:
		b.holdUndecided(*d)
	case s.outcome == recoveredReplayed:
		b.pending = append(b.pending, *d)
	default:
		return false
	}
	return true
}

// recheckQueue answers from the journal each queued delivery the restart has just decided.
func (b *bridge) recheckQueue() {
	b.queue = slices.DeleteFunc(b.queue, func(d delivery) bool {
		return d.line == nil && b.answeredFromJournal(&d)
	})
}

// processLives answers whether the process pid still runs with the start identity start
// (processStart): a pid reused by another process is not it.
func processLives(pid int, start string) bool {
	now, err := processStart(pid)
	return err == nil && now == start
}

// processStart is the start identity of process pid: the boot's id and the process's start time
// in clock ticks since boot (/proc/<pid>/stat field 22), which no two processes of one boot share.
func processStart(pid int) (string, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	// The command name, field 2, is in parentheses and may hold spaces; the fields after the last
	// ')' are space-separated, the state (field 3) first.
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return "", fmt.Errorf("/proc/%d/stat has no command name", pid)
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 20 {
		return "", fmt.Errorf("/proc/%d/stat has %d fields after its command name", pid, len(fields))
	}
	return strings.TrimSpace(string(boot)) + ":" + fields[19], nil
}
