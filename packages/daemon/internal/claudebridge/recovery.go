package claudebridge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// A restarted bridge decides each frame an earlier bridge of the session handed over and left
// undecided (agreed C), from the journal and a read of the restored transcript. A take the journal
// holds decides its attempt taken before any of these, so it is never handed over again, left
// undecided or kept owed:
//
//   - C4: the read fails. The delivery stays owed (B3) and is not handed over; a redelivery gets
//     the answer a live bridge gives a frame no read decided (refuseUnread).
//   - C2: the transcript holds the delivery's own row, a fold attachment naming it, or a row whose
//     parent chain reaches its attempt UUID, in the session's transcript or its sidechain files.
//     It is taken (a decided record), not handed over again.
//   - C3: the journal holds output, a failed write or a model response after the handover. It is
//     not handed over again: undecided and owned.
//   - C1: none of those, and the journal holds a positive witness that no model response reached
//     Claude Code after the handover: a capture whose start comes before the handover and names
//     the capture the handover names, and no response record after it. Only then is the exact
//     frame the record holds handed over once more. Without that witness the delivery is undecided
//     and owned (B3): the absence of a record proves nothing.
//
// Nothing is decided while the Claude Code process a handover names (its pid and start identity)
// still lives: a second Claude Code on the same session would be a second actor.

// attemptState is what the durable journal holds of one attempt, and what the restart decided:
// outcome, and decided once the record of a taken outcome is durable.
type attemptState struct {
	handover *JournalRecord
	earlier  bool // its newest handover came before this bridge's start
	taken    bool
	refused  int
	output   bool
	outcome  string
	decided  bool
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
		row.addUserInputs(r.taken)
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
		if h.ClaudePID == 0 {
			continue
		}
		lives, err := b.cfg.processLives(h.ClaudePID, h.ClaudeStart)
		switch {
		case err != nil:
			b.log.Printf("the restart decides nothing yet: whether Claude Code %d, which handed attempt %s over, still runs is unknown: %v", h.ClaudePID, a.UUID, err)
		case lives:
			b.log.Printf("the restart decides nothing yet: Claude Code %d (%s), which handed attempt %s over, still runs", h.ClaudePID, h.ClaudeStart, a.UUID)
		default:
			continue
		}
		b.recoverRetry = b.cfg.clock().After(rereadDelay)
		return
	}
	b.recovered = true
	if len(open) > 0 {
		read, err := b.cfg.readForRecovery()
		for _, a := range open {
			b.recoverAttempt(a, read, err)
		}
		b.recheckQueue()
	}
	b.reportRecovered()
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
	case s.taken:
		b.log.Printf("the restart takes attempt %s: the journal holds a take of it", a.UUID)
		s.outcome = recoveredTaken
		b.recordDecided(s, d)
	case readErr != nil:
		b.log.Printf("the restart keeps attempt %s owed: the read of the restored transcript failed: %v", a.UUID, readErr)
		s.outcome = recoveredOwed
		// An earlier bridge wrote it, so its refusal says whether Claude Code wrote it is unknown.
		b.offered[a.UUID] = struct{}{}
		b.record(&journalOp{records: []JournalRecord{markRecord(JournalOwed, d)}, durable: func() {}, unwritable: keepTrying})
	case read.descends(a.UUID):
		b.log.Printf("the restart takes attempt %s: the restored transcript holds it or a turn it began", a.UUID)
		s.outcome = recoveredTaken
		// The take owes a settled line to a client answered undecided or owed before the
		// restart (Journal.Receipts); the decided record keeps the restart's decision.
		b.recordDecided(s, d, JournalRecord{Kind: JournalTake, ID: d.id, UUID: d.uuid, Evidence: JournalEvidenceRow, RowFound: true})
	case s.output || forwarded:
		b.log.Printf("the restart leaves attempt %s undecided: the journal holds output after its handover and no take of it", a.UUID)
		s.outcome = recoveredUndecided
		b.record(&journalOp{records: []JournalRecord{markRecord(JournalUndecided, d)}, durable: func() {}, unwritable: keepTrying})
	case covered:
		b.log.Printf("the restart hands attempt %s over once more: no model response reached Claude Code after its handover", a.UUID)
		s.outcome = recoveredReplayed
		d.line = h.Line
		b.queue = slices.Insert(b.queue, 0, d)
		// A frame with a native UUID is written only once a snapshot of the transcript is
		// loaded (sendable). No inbox line need arrive to start that read, as one does for a
		// delivery (deliver), so the replay starts it.
		if b.native == nil && b.reading == nil {
			b.readNative()
		}
	default:
		b.log.Printf("the restart leaves attempt %s undecided: nothing the journal holds proves that no model response reached Claude Code after its handover", a.UUID)
		s.outcome = recoveredUndecided
		b.record(&journalOp{records: []JournalRecord{markRecord(JournalUndecided, d)}, durable: func() {}, unwritable: keepTrying})
	}
}

func keepTrying(error) bool { return true }

// recordDecided records a restart's taking of d, whose attempt is s, after records. A delivery
// of it that arrives before the decision is durable waits for it (answeredFromJournal), and is
// answered taken once it is.
func (b *bridge) recordDecided(s *attemptState, d delivery, records ...JournalRecord) {
	records = append(records, JournalRecord{Kind: JournalDecided, ID: d.id, UUID: d.uuid, Outcome: JournalOutcomeTaken})
	b.record(&journalOp{records: records,
		durable: func() {
			s.decided = true
			b.unhold(d)
			for _, waiting := range b.takeEach(d.uuid) {
				b.log.Printf("Envoy delivery %s is taken: the restart's decision of its attempt is durable", waiting.id)
				waiting.respond(nil)
			}
		},
		unwritable: keepTrying})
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
		b.retireHeld(*d)
		d.respond(errors.New("Claude Code refused this delivery three times; it is given up"))
	case s.outcome == recoveredTaken && s.decided:
		d.respond(nil)
	case s.outcome == recoveredTaken:
		b.pending = append(b.pending, *d)
	case s.outcome == recoveredOwed:
		b.refuseUnread(*d)
	case s.outcome == recoveredUndecided:
		b.holdUndecided(*d)
	case s.outcome == recoveredReplayed:
		return b.answeredReplayed(d)
	default:
		return false
	}
	return true
}

// answeredReplayed answers d, a delivery of an attempt the restart handed over once more, while
// this bridge holds that frame: undecided while it is so, and otherwise as it is decided
// (pending). Once the frame is decided, d is answered as any delivery of its UUID is
// (answeredNatively), whose take waits for its record.
func (b *bridge) answeredReplayed(d *delivery) bool {
	h := b.handed[d.uuid]
	held := b.recordingUUID == d.uuid || slices.ContainsFunc(b.queue, func(q delivery) bool { return q.uuid == d.uuid })
	switch {
	case h != nil && h.undecided:
		b.holdUndecided(*d)
	case h != nil || held:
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
// (processStart). It is gone only where /proc has no process pid, or has one of another identity:
// the pid reused later in this boot, or a boot other than the one start names. Any other failure
// to read it, and a handover that recorded no start, leaves that unknown (err).
func (cfg Config) processLives(pid int, start string) (bool, error) {
	boot, err := cfg.bootID()
	if err != nil {
		return false, err
	}
	stat, err := cfg.procFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ticks, err := startTicks(pid, stat)
	if err != nil {
		return false, err
	}
	if start == "" {
		return false, fmt.Errorf("the handover recorded no start of process %d, which runs", pid)
	}
	return boot+":"+ticks == start, nil
}

// processStart is the start identity of process pid: the boot's id and the process's start time
// in clock ticks since boot (/proc/<pid>/stat field 22). Two processes of one boot can start at
// the same tick, but not with the same pid, so the pid and this identity name one process.
func (cfg Config) processStart(pid int) (string, error) {
	boot, err := cfg.bootID()
	if err != nil {
		return "", err
	}
	stat, err := cfg.procFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	ticks, err := startTicks(pid, stat)
	if err != nil {
		return "", err
	}
	return boot + ":" + ticks, nil
}

func (cfg Config) bootID() (string, error) {
	boot, err := cfg.procFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(boot))
	if id == "" {
		return "", errors.New("/proc/sys/kernel/random/boot_id is empty")
	}
	return id, nil
}

func (cfg Config) procFile(path string) ([]byte, error) {
	if cfg.readProc != nil {
		return cfg.readProc(path)
	}
	return os.ReadFile(path)
}

// startTicks is field 22 of stat, process pid's /proc/<pid>/stat. The command name, field 2, is
// in parentheses and may hold spaces; the fields after the last ')' are space-separated, the
// state (field 3) first.
func startTicks(pid int, stat []byte) (string, error) {
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return "", fmt.Errorf("/proc/%d/stat has no command name", pid)
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 20 {
		return "", fmt.Errorf("/proc/%d/stat has %d fields after its command name", pid, len(fields))
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return "", fmt.Errorf("/proc/%d/stat has start time %q: %w", pid, fields[19], err)
	}
	return fields[19], nil
}
