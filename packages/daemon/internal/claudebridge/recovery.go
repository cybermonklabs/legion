package claudebridge

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type attemptState struct {
	handover       *JournalRecord
	held           *JournalRecord
	stopTarget     *JournalRecord
	intentOf       *turnStop
	earlier        bool
	taken          bool
	decidedTaken   bool
	notTaken       bool
	refused        int
	refusedUnread  bool
	marked         bool
	owedMark       bool
	output         bool
	withdrawn      bool
	outcome        string
	decided        bool
	unsynced       bool
	repaired       bool
	handoffRefused bool
	pass           <-chan time.Time
	passed         bool
}

func (s *attemptState) stopIntent() bool {
	return s.stopTarget != nil && s.stopTarget.DispatchMessageID != ""
}

func (s *attemptState) intentWaits() bool {
	return s.intentOf != nil && s.intentOf.answer == nil
}

const (
	recoveredTaken     = "taken"
	recoveredUndecided = "undecided"
	recoveredOwed      = "owed"
	recoveredReplayed  = "replayed"
	recoveredWithdrawn = "withdrawn"
)

func (b *bridge) stateOf(a JournalAttempt) *attemptState {
	if b.attempts == nil {
		b.attempts = make(map[JournalAttempt]*attemptState)
	}
	s := b.attempts[a]
	if s == nil {
		s = &attemptState{}
		b.attempts[a] = s
	}
	return s
}

func (b *bridge) indexJournal(records []JournalRecord) {
	for i := range records {
		r := records[i]
		switch r.Kind {
		case JournalHandover:
			s := b.stateOf(JournalAttempt{ID: r.ID, UUID: r.UUID})
			s.handover, s.earlier, s.notTaken, s.handoffRefused = &r, b.journal == nil || !b.recovered, false, false
			if r.RowUUID != "" {
				b.relate(JournalAttempt{ID: r.ID, UUID: r.UUID}, r.RowUUID)
			}
		case JournalHeld:
			s := b.stateOf(JournalAttempt{ID: r.ID, UUID: r.UUID})
			s.held, s.handoffRefused = &r, false
		case JournalTake:
			b.stateOf(JournalAttempt{ID: r.ID, UUID: r.UUID}).taken = true
			if r.Row != "" {
				b.restsOn(JournalAttempt{ID: r.ID, UUID: r.UUID}, r.Row)
			}
		case JournalDecided:
			s := b.stateOf(JournalAttempt{ID: r.ID, UUID: r.UUID})
			switch r.Outcome {
			case JournalOutcomeTaken:
				s.taken, s.decidedTaken = true, true
			case JournalOutcomeNotTaken:
				s.notTaken = true
			}
		case JournalRefused:
			s := b.stateOf(JournalAttempt{ID: r.ID, UUID: r.UUID})
			s.refused = max(s.refused, r.Count)
			s.refusedUnread = s.refusedUnread || s.owedMark
			s.handoffRefused = s.handoffRefused || r.Outcome == receiptHandoffRefused
		case JournalOwed, JournalUndecided:
			s := b.stateOf(JournalAttempt{ID: r.ID, UUID: r.UUID})
			s.marked = true
			s.owedMark = s.owedMark || r.Kind == JournalOwed
		case JournalUnsynced:
			b.stateOf(JournalAttempt{ID: r.ID, UUID: r.UUID}).unsynced = true
		case JournalWordsMatched:
			b.keepMatched(r.UUID, r.LegacyUUID, r.Reason)
		case JournalOutput, JournalFailedWrite:
			for _, a := range r.Handovers {
				b.stateOf(a).output = true
			}
		case JournalStopTarget:
			if s := b.stateOf(JournalAttempt{ID: r.ID, UUID: r.UUID}); s.stopTarget == nil {
				s.stopTarget = &r
			}
		case JournalWithdrawn:
			if b.withdrawnSends == nil {
				b.withdrawnSends = make(map[string]sendWithdrawal)
			}
			b.withdrawnSends[r.DispatchMessageID] = sendWithdrawal{stop: r.Stop, reason: r.Reason}
			if r.UUID != "" {
				b.stateOf(JournalAttempt{ID: r.ID, UUID: r.UUID}).withdrawn = true
			}
			if _, kept := b.refused[r.ID]; !kept {
				b.refusedLine(delivery{id: r.ID, uuid: r.UUID, message: r.DispatchMessageID}, false)
			}
		case JournalRecoveryRepaired:
			b.stateOf(JournalAttempt{ID: r.ID, UUID: r.UUID}).repaired = true
		case JournalReleased:
			s := b.attempts[JournalAttempt{ID: r.ID, UUID: r.UUID}]
			if w, withdrawn := b.withdrawnSends[r.DispatchMessageID]; withdrawn && w.stop == r.Stop {
				delete(b.withdrawnSends, r.DispatchMessageID)
				if f, kept := b.refused[r.ID]; kept && f.message == r.DispatchMessageID && !f.unrecorded {
					delete(b.refused, r.ID)
				}
				if s != nil {
					s.withdrawn = false
				}
			}
			if s != nil && s.stopTarget != nil && s.stopTarget.Stop == r.Stop {
				s.stopTarget, s.intentOf = nil, nil
			}
		}
	}
}

func (b *bridge) relate(a JournalAttempt, row string) {
	if b.rowAttempts == nil {
		b.rowAttempts, b.rowUUIDs = make(map[string]string), make(map[JournalAttempt]string)
	}
	b.rowAttempts[row], b.rowUUIDs[a] = a.UUID, row
	b.rows.alias(row, a.UUID)
}

func handoverRow(h *JournalRecord) string {
	return cmp.Or(h.RowUUID, h.UUID)
}

type recoveryRead struct {
	taken            map[string]struct{}
	found            []transcriptFile
	parented         map[string]struct{}
	dropped          map[string]struct{}
	sidechainTimes   []time.Time
	sidechainUndated bool
}

func (r recoveryRead) holds(uuid string) bool {
	_, ok := r.taken[uuid]
	return ok
}

func (r recoveryRead) descends(uuid string) bool {
	_, parented := r.parented[uuid]
	return parented || r.holds(uuid)
}

func (r recoveryRead) hookDropped(uuid string) bool {
	_, ok := r.dropped[uuid]
	return ok
}

func (r recoveryRead) sidechainBetween(from, until time.Time) bool {
	from = from.Truncate(time.Millisecond)
	return r.sidechainUndated || slices.ContainsFunc(r.sidechainTimes, func(at time.Time) bool {
		return !at.Before(from) && (until.IsZero() || at.Before(until))
	})
}

func (cfg Config) readForRecovery() (recoveryRead, error) {
	read := recoveryRead{taken: make(map[string]struct{}), parented: make(map[string]struct{}), dropped: make(map[string]struct{})}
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
		info, err := os.Stat(project)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return read, err
		}
		if !info.IsDir() {
			continue
		}
		if err := read.file(filepath.Join(project, cfg.SessionID+".jsonl"), false); err != nil {
			return read, err
		}
		subagents := filepath.Join(project, cfg.SessionID, "subagents")
		sidechains, err := os.ReadDir(subagents)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return read, err
		}
		for _, sidechain := range sidechains {
			if !strings.HasSuffix(sidechain.Name(), ".jsonl") {
				continue
			}
			if err := read.file(filepath.Join(subagents, sidechain.Name()), true); err != nil {
				return read, err
			}
		}
	}
	return read, nil
}

func (r *recoveryRead) file(path string, sidechain bool) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	spans := make(map[string]rowSpan)
	inputs := make(map[string]struct{})
	var offset int64
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if len(spans) == 0 {
				return nil
			}
			if info, err := file.Stat(); err == nil {
				if f, ok := foundIn(path, filepath.Dir(path), info, 0, spans); ok {
					r.found = append(r.found, f)
				}
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		lineStart := offset
		offset += int64(len(line))
		start, ok := rowStart(line)
		if !ok {
			continue
		}
		var row struct {
			transcriptRow
			ParentUUID string `json:"parentUuid"`
			Timestamp  string `json:"timestamp"`
		}
		if json.Unmarshal(line[start:], &row) != nil {
			continue
		}
		if sidechain && (row.UUID != "" || row.Timestamp != "") {
			at, err := time.Parse(time.RFC3339Nano, row.Timestamp)
			switch {
			case err == nil:
				r.sidechainTimes = append(r.sidechainTimes, at)
			case row.UUID != "":
				r.sidechainUndated = true
			}
		}
		clear(inputs)
		row.addUserInputs(inputs)
		if row.Type == "attachment" && row.Attachment.Type == "queued_command" && row.Attachment.SourceUUID != "" {
			inputs[row.Attachment.SourceUUID] = struct{}{}
		}
		for uuid := range inputs {
			r.taken[uuid] = struct{}{}
			if _, seen := spans[uuid]; !seen {
				spans[uuid] = rowSpan{start: lineStart, end: offset}
			}
		}
		if row.UUID != "" && row.ParentUUID != "" {
			r.parented[row.ParentUUID] = struct{}{}
		}
		if !sidechain && row.Type == "queue-operation" && row.Operation == "remove" && row.RemovalCode == "dropped_by_hook" && row.CommandUUID != "" {
			r.dropped[row.CommandUUID] = struct{}{}
		}
	}
}

func (b *bridge) recoverJournal() {
	if b.recovered {
		b.decideOwed()
		return
	}
	open := b.earlierUndecided()
	for _, a := range open {
		h := b.attempts[a].handover
		if h.ClaudePID == 0 || h.ClaudeStart == "" {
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
	if len(open) == 0 {
		b.decideRestart(nil, recoveryReadEnd{})
		return
	}
	b.startRecoveryRead()
}

func (b *bridge) earlierUndecided() []JournalAttempt {
	var open []JournalAttempt
	for a, s := range b.attempts {
		switch {
		case s.handover == nil || !s.earlier || s.outcome != "":
		case s.notTaken:
			b.log.Printf("the restart leaves attempt %s to its next offer: the journal holds that Claude Code did not take it", a.UUID)
		default:
			open = append(open, a)
		}
	}
	b.inHandoverOrder(open)
	return open
}

type recoveryReadEnd struct {
	read recoveryRead
	err  error
}

func (b *bridge) startRecoveryRead() {
	end := make(chan recoveryReadEnd, 1)
	b.recoveryReading = end
	cfg := b.cfg
	go func() {
		read, err := cfg.readForRecovery()
		end <- recoveryReadEnd{read: read, err: err}
	}()
}

func (b *bridge) recoveryReadEnded(end recoveryReadEnd) {
	b.recoveryReading = nil
	if !b.recovered {
		b.decideRestart(b.earlierUndecided(), end)
		return
	}
	b.owedReadEnded(end)
}

func (b *bridge) decideRestart(open []JournalAttempt, end recoveryReadEnd) {
	b.recovered = true
	restored := b.restoreHeld()
	b.confirmStanding()
	if len(open) > 0 {
		if end.err == nil {
			b.rows.found(end.read.found)
		}
		for _, a := range open {
			b.recoverAttempt(a, end.read, end.err)
		}
		b.boundOwed(open, end.err)
		b.recheckQueue()
	}
	b.rereadOwed()
	b.reportRecovered()
	for _, d := range restored {
		b.hold(d, HeldAwaitingTake)
	}
	b.startQueued()
}

func (b *bridge) inHandoverOrder(attempts []JournalAttempt) {
	slices.SortFunc(attempts, func(x, y JournalAttempt) int {
		return int(b.attempts[x].handover.Seq) - int(b.attempts[y].handover.Seq)
	})
}

func (b *bridge) boundOwed(open []JournalAttempt, readErr error) {
	if readErr == nil {
		return
	}
	read, needed := b.restoredRead()
	if needed {
		return
	}
	b.newAfter, b.droppedEvents = read.Add(restoredSkew), b.keptDropped()
	var pass <-chan time.Time
	for _, a := range open {
		s := b.attempts[a]
		if s.outcome != recoveredOwed {
			continue
		}
		if pass == nil {
			pass = b.cfg.clock().After(unreadBound)
		}
		s.pass = pass
	}
}

func (b *bridge) restoredRead() (newest time.Time, needed bool) {
	read := false
	for _, r := range b.journal.Records() {
		if r.Kind == JournalTranscriptRead {
			read, newest = true, r.At
		}
	}
	return newest, !read
}

func (b *bridge) keptDropped() map[string]struct{} {
	events := make(map[string]struct{})
	for _, r := range b.journal.Records() {
		if r.Kind != JournalTranscriptRead {
			continue
		}
		for _, d := range r.Dropped {
			if droppedLive(d) {
				events[d.ID] = struct{}{}
			}
		}
	}
	return events
}

func (b *bridge) restartPass() <-chan time.Time {
	if b.restoredLoaded {
		return nil
	}
	var pending <-chan time.Time
	for _, s := range b.attempts {
		switch {
		case s.passed:
			return nil
		case s.pass != nil:
			pending = s.pass
		}
	}
	return pending
}

func (b *bridge) restartPassed() bool {
	for _, s := range b.attempts {
		if s.passed {
			return true
		}
	}
	return false
}

func (b *bridge) owedHolds() bool {
	return !b.restoredLoaded && b.restartPassed()
}

func (b *bridge) passRestart(bound <-chan time.Time) bool {
	passed := false
	for a, s := range b.attempts {
		if s.pass == nil || s.pass != bound {
			continue
		}
		s.pass, s.passed, passed = nil, true, true
		b.log.Printf("the restart keeps attempt %s owed %v after its failed read: later deliveries the journal proves new go past it to Claude Code without the read of the restored transcript, and the first read that succeeds decides it and what waits with it", a.UUID, unreadBound)
	}
	if !passed {
		return false
	}
	if b.native == nil {
		b.native = make(map[string]struct{})
	}
	for _, id := range slices.Sorted(maps.Keys(b.cardReads)) {
		for _, card := range b.cardReads[id].cards {
			b.holdWithOwed(card)
		}
		delete(b.cardReads, id)
	}
	b.passQueue()
	if b.reading == nil {
		b.readNative()
	}
	return true
}

func (b *bridge) passQueue() {
	kept := b.queue[:0]
	for _, d := range b.queue {
		switch {
		case d.uuid == "":
		case b.answeredAsCard(d):
			continue
		case !b.goesPastOwed(d):
			b.holdWithOwed(d)
			continue
		case b.answeredNatively(d, kept, true):
			continue
		}
		kept = append(kept, d)
	}
	clear(b.queue[len(kept):])
	b.queue = kept
	b.supersedeQueued()
}

func (b *bridge) goesPastOwed(d delivery) bool {
	if slices.ContainsFunc(b.withOwed, func(w delivery) bool { return w.uuid == d.uuid }) {
		return false
	}
	if s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]; s != nil && (s.handover != nil || s.held != nil) {
		return true
	}
	_, unread := b.unread[d.uuid]
	_, matched := b.matched[d.uuid]
	if unread || matched {
		return true
	}
	family, tagged := familyOf(d.uuid)
	for a, s := range b.attempts {
		if !s.passed {
			continue
		}
		if f, ok := familyOf(a.UUID); d.message != "" && d.message == s.handover.DispatchMessageID || tagged && ok && f == family {
			return false
		}
	}
	dated := d.published
	if d.message == "" {
		if _, dropped := b.droppedEvents[d.id]; dropped {
			return false
		}
		dated = d.stored
	}
	at, err := time.Parse(time.RFC3339, dated)
	return err == nil && at.After(b.newAfter)
}

func (b *bridge) heldWithOwed(d delivery) bool {
	if d.uuid == "" || !b.owedHolds() || b.goesPastOwed(d) {
		return false
	}
	b.holdWithOwed(d)
	return true
}

func (b *bridge) holdWithOwed(d delivery) {
	held, answer := d, d
	if message, ok := legacySend(d); ok {
		held.message = message
	}
	if slices.ContainsFunc(b.withOwed, func(w delivery) bool { return w.id == d.id && w.uuid == d.uuid }) {
		switch {
		case d.receipts:
			d.refuse(codeUndecided, owedUndecidedReason)
		case held.derived && held.message != "":
			b.refuseHeld(held)
		default:
			d.respond(errors.New("this delivery already waits for a read of the restored transcript"))
		}
		return
	}
	b.log.Printf("Envoy delivery %s waits with the restart's owed attempts for a read of the restored transcript that succeeds: the journal does not prove that no Claude Code took it", d.wireID())
	switch {
	case d.receipts:
		d.answer = nil
	case held.derived && held.message != "" && d.answer != nil:
		b.refuseHeld(held)
		d.answer, d.owned = nil, true
	}
	b.hold(held, HeldUndecidedInput)
	b.withOwed = append(b.withOwed, d)
	answered := false
	undecided := func() {
		if answered || !answer.receipts {
			return
		}
		answered = true
		answer.refuse(codeUndecided, owedUndecidedReason)
	}
	mark := markRecord(JournalUndecided, d)
	if d.receipts {
		mark.DispatchMessageID, mark.ReceiptRequired = d.message, true
	}
	b.record(&journalOp{records: []JournalRecord{mark}, durable: undecided,
		unwritable: func(err error) bool {
			b.log.Printf("the undecided mark of Envoy delivery %s waits for the journal: %v", d.id, err)
			undecided()
			return true
		}})
}

const owedUndecidedReason = "whether a Claude Code took this delivery before the restart is not known: the transcript cannot be read, and the first read that succeeds decides it; this answer claims no take, no refusal and no write"

func (b *bridge) releaseWithOwed() {
	if len(b.withOwed) == 0 {
		return
	}
	var back []delivery
	waiting := b.withOwed[:0]
	for _, d := range b.withOwed {
		s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]
		_, card := cardSend(d)
		switch {
		case card || s == nil || !s.stopIntent():
			back = append(back, d)
		case s.intentWaits():
			waiting = append(waiting, d)
		default:
			b.decideStopped(s, d)
		}
	}
	clear(b.withOwed[len(waiting):])
	b.withOwed = waiting
	if len(back) > 0 {
		b.queue = append(back, b.queue...)
	}
}

func (b *bridge) decideStopped(s *attemptState, d delivery) {
	_, own := b.native[d.uuid]
	_, legacy := b.native[d.legacy]
	switch {
	case own:
		b.log.Printf("Envoy delivery %s, which waited with the restart's owed attempts and which a stop targeted, is in the native transcript, so a Claude Code took it before the restart", d.id)
		b.answerTaken(d, JournalEvidenceRow)
	case d.legacy != "" && legacy:
		b.takeByLegacyRow(d)
	default:
		b.withdrawHeld(s, d)
	}
}

func (b *bridge) withdrawHeld(s *attemptState, d delivery) {
	w := sendWithdrawal{stop: s.stopTarget.Stop, reason: s.stopTarget.Reason}
	d.message = s.stopTarget.DispatchMessageID
	b.log.Printf("Envoy delivery %s, which waited with the restart's owed attempts and which a stop targeted, is withdrawn: the read of the restored transcript holds no row of it", d.id)
	s.outcome = recoveredWithdrawn
	if b.withdrawnSends == nil {
		b.withdrawnSends = make(map[string]sendWithdrawal)
	}
	b.withdrawnSends[d.message] = w
	withdrawal := JournalRecord{Kind: JournalWithdrawn, ID: d.id, UUID: d.uuid, DispatchMessageID: d.message, Stop: w.stop, Reason: w.reason}
	records := []JournalRecord{withdrawal}
	if d.receipts && s.marked {
		s.refused++
		records = append(records, JournalRecord{Kind: JournalRefused, ID: d.id, UUID: d.uuid, Count: s.refused, Reason: w.reason})
	}
	b.record(&journalOp{records: records,
		durable: func() {
			b.retireHeld(d)
			b.refusedLine(d, false)
			d.refuse(codeWithdrawn, w.reason)
			if !d.receipts {
				b.replyWithdrawals([]JournalRecord{withdrawal})
			}
		},
		unwritable: keepTrying})
}

func (b *bridge) heldIntents(p *turnStop) []JournalRecord {
	var records []JournalRecord
	for _, d := range b.withOwed {
		message := d.message
		if send, ok := cardSend(d); ok {
			message = send.message
		}
		if s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]; message == "" || s != nil && s.stopTarget != nil ||
			slices.ContainsFunc(records, func(r JournalRecord) bool { return r.ID == d.id && r.UUID == d.uuid }) {
			continue
		}
		records = append(records, JournalRecord{Kind: JournalStopTarget, ID: d.id, UUID: d.uuid, DispatchMessageID: message, Stop: p.id, Reason: stopReason(p)})
	}
	return records
}

func (b *bridge) decideOwed() {
	if b.recoveryReading == nil && len(b.owedAttempts()) > 0 {
		b.startRecoveryRead()
	}
	if b.reading == nil && (b.lateOwedWaits() || b.syncedTakeWaits()) {
		b.log.Printf("the native transcript is read again for a Send an owed mark keeps, or a take whose row waits for its sync")
		b.readNative()
	}
	if b.reading == nil && b.handedUndecided() {
		b.log.Printf("the native transcript is read again for an undecided frame")
		b.readNative()
	}
	b.rereadOwed()
}

func (b *bridge) owedReadEnded(end recoveryReadEnd) {
	if end.err != nil {
		b.log.Printf("the read of the restored transcript failed again: %v", end.err)
		return
	}
	owed := b.owedAttempts()
	if len(owed) == 0 {
		return
	}
	b.rows.found(end.read.found)
	b.log.Printf("a read of the restored transcript succeeded: the restart decides the %d attempts its failed read left owed", len(owed))
	if b.restoredLoaded && len(b.withOwed) > 0 {
		b.releaseWithOwed()
		b.answerQueuedNatively()
	}
	for _, a := range owed {
		b.attempts[a].outcome = ""
		b.recoverAttempt(a, end.read, nil)
	}
	b.recheckQueue()
	b.reportRecovered()
	b.startQueued()
}

func (b *bridge) answerQueuedNatively() {
	kept := b.queue[:0]
	for _, d := range b.queue {
		if d.uuid != "" && b.answeredNatively(d, kept, true) {
			continue
		}
		kept = append(kept, d)
	}
	clear(b.queue[len(kept):])
	b.queue = kept
	b.supersedeQueued()
}

func (b *bridge) owedAttempts() []JournalAttempt {
	var owed []JournalAttempt
	for a, s := range b.attempts {
		if s.outcome == recoveredOwed {
			owed = append(owed, a)
		}
	}
	b.inHandoverOrder(owed)
	return owed
}

func (b *bridge) lateOwedWaits() bool {
	return b.journal != nil && slices.ContainsFunc(b.journal.owedSends(), func(late owedSend) bool {
		s := b.attempts[late.attempt]
		return s != nil && !s.earlier
	})
}

func (b *bridge) handedUndecided() bool {
	for _, h := range b.handed {
		if h.undecided {
			return true
		}
	}
	return false
}

func (b *bridge) rereadOwed() {
	if !b.recovered || b.recoverRetry != nil {
		return
	}
	if len(b.owedAttempts()) == 0 && !b.lateOwedWaits() && !b.syncedTakeWaits() && !b.handedUndecided() {
		b.owedReads = 0
		return
	}
	b.owedReads++
	wait := readBackoff(b.owedReads)
	b.log.Printf("an owed mark or an undecided frame waits, so the transcript is read again in %v", wait)
	b.recoverRetry = b.cfg.clock().After(wait)
}

func (b *bridge) standingWithdrawals(records []JournalRecord) []JournalRecord {
	confirmed := make(map[string]bool)
	for i := range records {
		if r := &records[i]; r.Kind == JournalWithdrawn && !r.Provisional {
			confirmed[r.DispatchMessageID] = true
		}
	}
	var standing []JournalRecord
	for i := range records {
		r := &records[i]
		if w, withdrawn := b.withdrawnSends[r.DispatchMessageID]; r.Kind == JournalWithdrawn && r.Provisional && withdrawn && w.stop == r.Stop && !confirmed[r.DispatchMessageID] {
			confirmed[r.DispatchMessageID] = true
			standing = append(standing, JournalRecord{Kind: JournalWithdrawn, ID: r.ID, UUID: r.UUID, DispatchMessageID: r.DispatchMessageID, Stop: r.Stop, Reason: r.Reason})
		}
	}
	return standing
}

func (b *bridge) confirmStanding() {
	if len(b.standing) > 0 {
		b.record(&journalOp{records: b.standing, durable: func() {}, unwritable: keepTrying})
		b.standing = nil
	}
}

func (b *bridge) restoreHeld() []delivery {
	var saved []*JournalRecord
	for _, s := range b.attempts {
		h := s.held
		if h == nil || s.handoffRefused || s.handover != nil && !(s.notTaken && h.Seq > s.handover.Seq) {
			continue
		}
		w, withdrawn := b.withdrawnSends[h.DispatchMessageID]
		switch {
		case !withdrawn:
			saved = append(saved, h)
		case h.ReceiptRequired && s.refused == 0:
			s.refused = 1
			b.record(&journalOp{records: []JournalRecord{{Kind: JournalRefused, ID: h.ID, UUID: h.UUID, Count: 1, Reason: w.reason}},
				durable: func() {}, unwritable: keepTrying})
		}
	}
	if len(saved) == 0 {
		return nil
	}
	slices.SortFunc(saved, func(x, y *JournalRecord) int { return cmp.Compare(x.Seq, y.Seq) })
	restored := make([]delivery, 0, len(saved))
	for _, h := range saved {
		d := delivery{id: h.ID, uuid: h.UUID, legacy: h.LegacyUUID, derived: !h.ReceiptRequired, message: h.DispatchMessageID, line: h.Line, receipts: h.ReceiptRequired, handoffRecord: h.HandoffRecord, owned: true}
		b.log.Printf("the restart hands Envoy delivery %s over once: an earlier bridge saved its frame behind an input Claude Code had not decided", d.id)
		restored = append(restored, d)
	}
	b.queue = slices.Insert(b.queue, 0, restored...)
	if b.native == nil && b.reading == nil {
		b.readNative()
	}
	return restored
}

func (b *bridge) recoverAttempt(a JournalAttempt, read recoveryRead, readErr error) {
	s := b.attempts[a]
	h := s.handover
	d := recoveredDelivery(a, h)
	forwarded, _ := b.journal.ResponseSince(h.CaptureID, h.Seq)
	w, withdrawn := b.withdrawnSends[h.DispatchMessageID]
	switch {
	case (withdrawn && h.DispatchMessageID != "" || s.withdrawn) && !s.taken:
		b.log.Printf("the restart hands attempt %s over no more: the journal holds that a stop withdrew its Send", a.UUID)
		s.outcome = recoveredWithdrawn
		if withdrawn && h.ReceiptRequired && s.marked && s.refused == 0 {
			s.refused = 1
			b.record(&journalOp{records: []JournalRecord{{Kind: JournalRefused, ID: a.ID, UUID: a.UUID, Count: 1, Reason: w.reason}},
				durable: func() {}, unwritable: keepTrying})
		}
	case readErr != nil:
		b.log.Printf("the restart keeps attempt %s owed: the read of the restored transcript failed: %v", a.UUID, readErr)
		s.outcome = recoveredOwed
		b.offered[a.UUID] = struct{}{}
		b.record(&journalOp{records: []JournalRecord{markRecord(JournalOwed, d)}, durable: func() {}, unwritable: keepTrying})
	case s.taken:
		b.recoverTake(s, d, read)
	case read.descends(handoverRow(h)):
		b.log.Printf("the restart takes attempt %s: the restored transcript holds it or a turn it began", a.UUID)
		s.outcome = recoveredTaken
		found := read.holds(handoverRow(h))
		b.recordDecided(s, d, found, JournalRecord{Kind: JournalTake, ID: d.id, UUID: d.uuid, Evidence: JournalEvidenceRow, RowFound: found && b.rows.durable(a.UUID)})
		b.recordRowless(s, d, found)
	case d.receipts && read.hookDropped(handoverRow(h)) && !s.stopIntent() && s.refused < givenUpAt(d.receipts) && !s.refusedUnread && !b.givenUp(d):
		b.log.Printf("the restart leaves attempt %s to its next offer: the restored transcript holds a hook's removal of it, and nothing descends from it", a.UUID)
		s.notTaken = true
		b.recordNotTaken(d, nil, func() {})
	case s.output || forwarded:
		b.leaveUndecided(s, d, "the journal holds output, a failed write or a model response of its capture after its handover, and no take of it")
	case s.stopIntent() && s.intentWaits():
		b.log.Printf("the restart keeps attempt %s owed: the stop that targeted it has not answered", a.UUID)
		s.outcome = recoveredOwed
	case s.stopIntent():
		if why := b.absenceUnproved(s, read); why != "" {
			b.leaveUndecided(s, d, "a stop targeted it, and its absence proves no withdrawal without the capture's witness: "+why)
			return
		}
		b.withdrawStopped(s, d)
	case s.refused >= givenUpAt(d.receipts) || s.refusedUnread || b.givenUp(d):
		if why := b.replayBar(s, read); why != "" {
			b.leaveUndecided(s, d, why)
			return
		}
		if s.refusedUnread {
			b.log.Printf("the restart hands attempt %s over no more: the journal holds its refusal after its transcript_unread answer", a.UUID)
			return
		}
		b.log.Printf("the restart hands attempt %s over no more: the journal holds it given up at refusal %d", a.UUID, givenUpAt(d.receipts))
	default:
		if why := b.replayBar(s, read); why != "" {
			b.leaveUndecided(s, d, why)
			return
		}
		b.log.Printf("the restart hands attempt %s over once more: its context is lost whole, and no model response reached Claude Code after its handover", a.UUID)
		b.replay(s, d)
	}
}

func recoveredDelivery(a JournalAttempt, h *JournalRecord) delivery {
	d := delivery{id: a.ID, uuid: a.UUID, legacy: h.LegacyUUID, message: h.DispatchMessageID, receipts: h.ReceiptRequired}
	if d.receipts || d.uuid != heldTag(d.id) {
		return d
	}
	d.derived = true
	if d.message != "" {
		return d
	}
	var frame struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(h.Line, &frame) == nil {
		d.message, _ = legacyCardMessage(d.id, contentText(frame.Message.Content))
	}
	return d
}

func (b *bridge) leaveUndecided(s *attemptState, d delivery, why string) {
	b.log.Printf("the restart leaves attempt %s undecided: %s", d.uuid, why)
	s.outcome = recoveredUndecided
	b.record(&journalOp{records: []JournalRecord{markRecord(JournalUndecided, d)}, durable: func() {}, unwritable: keepTrying})
}

func (b *bridge) recoverTake(s *attemptState, d delivery, read recoveryRead) {
	why := b.replayBar(s, read)
	if why == "" && s.stopTarget != nil {
		why = "a stop targeted it, and no instruction a stop interrupted runs twice"
	}
	row := handoverRow(s.handover)
	whole := false
	switch {
	case why == "":
		b.log.Printf("the restart hands attempt %s over once more, though the journal holds a take of it: its context is lost whole, and no model response reached Claude Code after its handover", d.uuid)
		b.replay(s, d)
		return
	case s.repaired && read.holds(row):
		b.log.Printf("the restart takes attempt %s: the journal holds a take of it, and the restored transcript holds the stopped turn the start wrote of it", d.uuid)
		whole = true
	case read.descends(row) && !s.stopIntent():
		b.log.Printf("the restart takes attempt %s: the journal holds a take of it, and the restored transcript holds it or a turn it began", d.uuid)
		whole = true
	default:
		b.log.Printf("the restart takes attempt %s, with its turn incomplete: the journal holds a take of it, and the frame is not handed over again: %s", d.uuid, why)
		if h := s.handover; h.DispatchMessageID != "" && h.ReceiptRequired && !read.holds(row) {
			a := JournalAttempt{ID: d.id, UUID: d.uuid}
			b.reportIncomplete(a, b.incompleteTake(a, s))
		}
	}
	s.outcome = recoveredTaken
	b.recordDecided(s, d, whole && read.holds(row))
	b.recordRowless(s, d, read.holds(row))
}

func (b *bridge) recordRowless(s *attemptState, d delivery, found bool) {
	if s.marked && d.receipts && !found {
		b.recordUnsynced(JournalAttempt{ID: d.id, UUID: d.uuid}, unsyncedRestored)
	}
}

func (b *bridge) incompleteTake(a JournalAttempt, s *attemptState) takenReport {
	h := s.handover
	r := takenReport{Reason: takenTurnIncomplete, HistoryLost: true}
	failed, sealed := false, false
	for _, record := range b.journal.Records() {
		if record.Seq <= h.Seq || !slices.Contains(record.Handovers, a) {
			continue
		}
		switch record.Kind {
		case JournalOutput:
			r.Tools = append(r.Tools, record.ToolNames...)
		case JournalFailedWrite:
			failed = true
		case JournalSealed:
			sealed = sealed || record.Cause == ""
		}
	}
	forwarded, _ := b.journal.ResponseSince(h.CaptureID, h.Seq)
	switch {
	case slices.ContainsFunc(r.Tools, func(name string) bool { return name != "" }):
		r.ToolRecord = takenToolsNamed
	case h.CaptureID != "" && b.journal.CaptureStarted(h.CaptureID, h.Seq) && !forwarded && !failed:
		r.ToolRecord = takenToolsNone
	default:
		r.ToolRecord = takenToolsUnknown
	}
	r.TurnEnded = sealed && s.stopTarget == nil
	return r
}

func (b *bridge) withdrawStopped(s *attemptState, d delivery) {
	w := sendWithdrawal{stop: s.stopTarget.Stop, reason: s.stopTarget.Reason}
	d.message = s.stopTarget.DispatchMessageID
	b.log.Printf("the restart withdraws attempt %s, which a stop targeted: the journal holds no take of it and the capture's witness that its turn reached no model, and the restored transcript no row of it", d.uuid)
	s.outcome = recoveredWithdrawn
	if b.withdrawnSends == nil {
		b.withdrawnSends = make(map[string]sendWithdrawal)
	}
	b.withdrawnSends[d.message] = w
	withdrawal := JournalRecord{Kind: JournalWithdrawn, ID: d.id, UUID: d.uuid, DispatchMessageID: d.message, Stop: w.stop, Reason: w.reason}
	records := []JournalRecord{withdrawal}
	if d.receipts && s.marked {
		s.refused++
		records = append(records, JournalRecord{Kind: JournalRefused, ID: d.id, UUID: d.uuid, Count: s.refused, Reason: w.reason})
	}
	b.record(&journalOp{records: records,
		durable: func() {
			if !d.receipts {
				b.replyWithdrawals([]JournalRecord{withdrawal})
			}
		},
		unwritable: keepTrying})
}

func (b *bridge) replayBar(s *attemptState, read recoveryRead) string {
	h := s.handover
	_, withdrawn := b.withdrawnSends[h.DispatchMessageID]
	switch {
	case s.stopIntent():
		return "a stop targeted it meaning to withdraw it, and no instruction a stop interrupted runs twice"
	case read.descends(handoverRow(h)):
		return "the restored transcript holds it or a turn it began"
	}
	if why := b.absenceUnproved(s, read); why != "" {
		return why
	}
	switch {
	case s.decidedTaken:
		return "a restart decided it taken"
	case withdrawn && h.DispatchMessageID != "":
		return "a stop withdrew its Send"
	}
	return ""
}

func (b *bridge) absenceUnproved(s *attemptState, read recoveryRead) string {
	h := s.handover
	switch {
	case read.sidechainBetween(h.At, b.journal.captureStartAfter(h.Seq)):
		return "a sidechain file of the session holds a row written at or after its handover and before any later capture's start, which may be of a turn it began"
	case s.output:
		return "the journal holds output or a failed write of its turn"
	case h.CaptureID == "":
		return "its handover names no capture, so nothing the journal holds proves that no model response reached Claude Code after it"
	case !b.journal.CaptureStarted(h.CaptureID, h.Seq):
		return "the journal holds no start of capture " + h.CaptureID + " before its handover, so nothing proves that no model response reached Claude Code after it"
	}
	if why := b.journal.captureCoverageBar(h.CaptureID); why != "" {
		return why
	}
	if forwarded, _ := b.journal.ResponseSince(h.CaptureID, h.Seq); forwarded {
		return "the journal holds a model response of capture " + h.CaptureID + " after its handover"
	}
	return ""
}

func (j *Journal) captureStartAfter(seq uint64) time.Time {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, entry := range j.entries[:j.durable] {
		if r := entry.record; r.Kind == JournalCaptureStart && r.Seq > seq {
			return r.At
		}
	}
	return time.Time{}
}

func (b *bridge) replay(s *attemptState, d delivery) {
	h := s.handover
	s.outcome = recoveredReplayed
	d.line, d.row = h.Line, h.RowUUID
	d.owned = !h.ReceiptRequired && h.DispatchMessageID != "" && h.ID == h.DispatchMessageID && h.UUID == heldTag(h.DispatchMessageID)
	if d.rerun = b.cfg.foreignPromptHook(); d.rerun != "" {
		b.log.Printf("the replay of attempt %s runs a UserPromptSubmit hook Legion does not own a second time, which its handover record states: %s", d.uuid, d.rerun)
	}
	b.queue = slices.Insert(b.queue, 0, d)
	if b.native == nil && b.reading == nil {
		b.readNative()
	}
}

func keepTrying(error) bool { return true }

func (b *bridge) recordDecided(s *attemptState, d delivery, found bool, records ...JournalRecord) {
	synced := found && b.rows.durable(d.uuid)
	records = append(records, JournalRecord{Kind: JournalDecided, ID: d.id, UUID: d.uuid, Outcome: JournalOutcomeTaken, RowFound: synced})
	b.rows.pin(d.uuid)
	b.record(&journalOp{records: records,
		durable: func() {
			s.decided = true
			taken := b.takeEach(d.uuid)
			b.unhold(d, false, slices.ContainsFunc(taken, func(w delivery) bool { return w.id == d.id && syncAnswered(w) }))
			for _, waiting := range taken {
				b.log.Printf("Envoy delivery %s is taken: the restart's decision of its attempt is durable", waiting.id)
				b.answerSynced(waiting)
			}
			b.rows.unpin(d.uuid)
			if found && !synced {
				b.rowFoundWaits = append(b.rowFoundWaits, d)
				b.recordRowsFound()
			}
		},
		unwritable: keepTrying})
}

func (b *bridge) recordRowsFound() {
	b.rowFoundWaits = slices.DeleteFunc(b.rowFoundWaits, func(d delivery) bool {
		synced, _, lost := b.rows.rowSync(d.uuid)
		if synced {
			b.log.Printf("the restart's decided take of attempt %s has its row synced", d.uuid)
			b.record(&journalOp{records: []JournalRecord{{Kind: JournalDecided, ID: d.id, UUID: d.uuid, Outcome: JournalOutcomeTaken, RowFound: true}},
				durable: func() {}, unwritable: keepTrying})
		}
		return synced || lost
	})
}

func givenUpError(count int) error {
	return fmt.Errorf("Claude Code refused this delivery %d times; it is given up", count)
}

func (b *bridge) answeredFromJournal(d *delivery) bool {
	s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]
	switch {
	case d.uuid == "":
		return false
	case s == nil:
		return b.answeredAsCard(*d)
	case s.refused >= givenUpAt(d.receipts):
		b.log.Printf("Envoy delivery %s is refused: its client gave it up at refusal %d", d.id, givenUpAt(d.receipts))
		b.retireHeld(*d)
		d.respond(givenUpError(givenUpAt(d.receipts)))
	case s.outcome == recoveredTaken && s.decided:
		b.answerSynced(*d)
	case s.outcome == recoveredTaken:
		b.pending = append(b.pending, *d)
	case s.outcome == recoveredOwed:
		b.refuseUnread(*d)
	case s.outcome == recoveredUndecided:
		b.holdUndecided(*d)
	case s.outcome == recoveredReplayed && s.taken:
		b.answerSynced(*d)
	case s.outcome == recoveredReplayed:
		return b.answeredReplayed(d)
	case s.outcome == recoveredWithdrawn:
		return b.answeredWithdrawn(*d)
	default:
		return false
	}
	return true
}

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

type cardHold int

const (
	cardFree cardHold = iota
	cardGivenUp
	cardUnread
	cardOwed
	cardReplayed
	cardHeld
	cardBehind
	cardUndecided
	cardWritten
	cardDeciding
	cardTaken
)

type refusedSend struct {
	message    string
	attempt    JournalAttempt
	unrecorded bool
	untold     bool
	seq        uint64
}

func (b *bridge) refusedLine(d delivery, unrecorded bool) {
	if d.message == "" {
		return
	}
	if b.refused == nil {
		b.refused = make(map[string]refusedSend)
	}
	r, kept := b.refused[d.wireID()]
	if !kept {
		r = refusedSend{message: d.message, attempt: JournalAttempt{ID: d.id, UUID: d.uuid}}
	}
	if unrecorded && !r.unrecorded {
		r.unrecorded, r.seq = true, d.seq
	}
	b.refused[d.wireID()] = r
}

func (b *bridge) refusedUntold(d delivery) {
	b.refusedLine(d, false)
	r := b.refused[d.wireID()]
	r.untold = true
	b.refused[d.wireID()] = r
}

var errHeldLine = errors.New("the Legion bridge holds this Send and has not decided whether Claude Code took it; this line is not handed to Claude Code, and this refusal claims no take and no write")

func (b *bridge) refuseHeld(d delivery) {
	b.log.Printf("Envoy delivery %s, a line of Dispatch message %s, is refused: the bridge holds that Send and decides it itself", d.wireID(), d.message)
	b.refusedLine(d, false)
	d.respond(errHeldLine)
}

func (b *bridge) answeredWithdrawn(d delivery) bool {
	withdrawal, withdrawn := b.withdrawnSends[d.message]
	if d.message == "" || !withdrawn {
		return false
	}
	b.log.Printf("Envoy delivery %s is a line of Dispatch message %s, which a stop withdrew: it is answered withdrawn, and never handed to Claude Code", d.id, d.message)
	refuse := func(w delivery) {
		b.retireHeld(w)
		b.refusedLine(w, false)
		w.refuse(codeWithdrawn, withdrawal.reason)
	}
	refuse(d)
	b.settleWaiting(d.uuid, refuse)
	return true
}

func (b *bridge) noticeOf(d delivery) (event, message string, ok bool) {
	if event, ok = noticeEvent(d); !ok {
		return "", "", false
	}
	if r, refused := b.refused[event]; refused {
		return event, r.message, true
	}
	message, ok = b.cardMessages[event]
	return event, message, ok
}

func (b *bridge) answeredNotice(d delivery) bool {
	event, message, ok := b.noticeOf(d)
	line, of := event, "a line of Dispatch message "+message
	if !ok {
		var attempt int
		if message, attempt, ok = noticeSend(d); !ok {
			return false
		}
		event, _ = noticeEvent(d)
		line, of = message, fmt.Sprintf("attempt %d of Dispatch message %s", attempt, message)
	}
	withdrawal, withdrawn := b.withdrawnSends[message]
	reason := withdrawal.reason
	if !withdrawn {
		_, resting := b.takeRows[JournalAttempt{ID: message, UUID: heldTag(message)}]
		if !b.refused[line].untold && !b.owes(message) && b.cardReads[line] == nil && !resting {
			return false
		}
		reason = "the Legion bridge holds Dispatch message " + message + " and delivers it itself; this notice of it is not shown"
	}
	b.log.Printf("Envoy delivery %s is a relay's notice of event %s, %s, which the bridge withdrew or holds: it is answered withdrawn, and never handed to Claude Code", d.id, event, of)
	b.retireHeld(d)
	d.refuse(codeWithdrawn, reason)
	return true
}

func (b *bridge) owes(message string) bool {
	line, hold := b.heldAttempt(message)
	switch hold {
	case cardFree, cardGivenUp:
		return false
	case cardUnread:
		_, wrote := b.offered[line.uuid]
		return wrote
	}
	return true
}

func (b *bridge) heldAttempt(message string) (delivery, cardHold) {
	var line delivery
	hold := cardFree
	consider := func(attempt delivery, receipts bool, s *attemptState) {
		if h := b.cardHoldOf(attempt.uuid, receipts, s); h > hold {
			line, hold = attempt, h
		}
	}
	for a, s := range b.attempts {
		if h := s.handover; h != nil && h.DispatchMessageID == message {
			consider(delivery{id: a.ID, uuid: a.UUID, legacy: h.LegacyUUID, message: message}, h.ReceiptRequired, s)
		}
	}
	for _, q := range b.queue {
		if q.message == message && q.uuid != "" {
			consider(delivery{id: q.id, uuid: q.uuid, legacy: q.legacy, message: message}, q.receipts, nil)
		}
	}
	own := JournalAttempt{ID: message, UUID: heldTag(message)}
	consider(delivery{id: own.ID, uuid: own.UUID, message: message}, false, b.attempts[own])
	return line, hold
}

func (b *bridge) answeredAsCard(d delivery) bool {
	if !d.derived || d.message != "" {
		return false
	}
	message, ok := legacyCardMessage(d.id, d.content)
	if !ok {
		return false
	}
	line, hold := b.heldAttempt(message)
	if hold == cardFree {
		if withdrawal, withdrawn := b.withdrawnSends[message]; withdrawn {
			b.log.Printf("Envoy delivery %s is a card of Dispatch message %s, which a stop withdrew: it is answered withdrawn, and never handed to Claude Code", d.id, message)
			b.retireHeld(d)
			b.refusedLine(delivery{id: d.id, uuid: d.uuid, message: message}, false)
			d.refuse(codeWithdrawn, withdrawal.reason)
			return true
		}
		if b.owedHolds() {
			b.holdWithOwed(d)
			return true
		}
		if s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]; s != nil && s.stopIntent() {
			return b.answeredTargetedCard(d, message, s)
		}
		if b.ranAsAttempt(message) {
			b.log.Printf("Envoy delivery %s is a card of Dispatch message %s, of which the native transcript holds a row: it is answered taken, and never handed to Claude Code", d.id, message)
			b.retireHeld(d)
			d.respond(nil)
			return true
		}
		switch {
		case b.cfg.Held == nil:
			return false
		case d.dispatchRead:
			return b.decidedByRestoredBody(d, message)
		}
		b.readCardWithdrawal(d, message)
		return true
	}
	b.log.Printf("Envoy delivery %s is a card of Dispatch message %s, whose attempt %s the bridge holds: it is answered as that attempt is, and never handed to Claude Code", d.id, message, line.uuid)
	b.retireHeld(d)
	line.content, line.answer, line.card = d.content, d.answer, d.id
	switch hold {
	case cardGivenUp:
		b.retireHeld(line)
		b.refusedLine(line, false)
		line.respond(givenUpError(legacyRelayAttemptsBeforeFailed))
	case cardUnread:
		b.refuseUnread(line)
	case cardOwed, cardReplayed, cardBehind, cardUndecided:
		b.refuseHeld(line)
	case cardHeld, cardDeciding:
		b.pending = append(b.pending, line)
	case cardWritten:
		b.answerTaken(line, JournalEvidenceRow)
	case cardTaken:
		line.respond(nil)
	}
	return true
}

func (b *bridge) answeredTargetedCard(d delivery, message string, s *attemptState) bool {
	if b.native == nil {
		return false
	}
	if _, written := b.native[d.uuid]; written || b.ranAsAttempt(message) {
		b.log.Printf("Envoy delivery %s is a card of Dispatch message %s, which a stop meant to withdraw and of which the native transcript holds a row: it is answered taken", d.id, message)
		taken := func(w delivery) {
			b.retireHeld(w)
			w.respond(nil)
		}
		taken(d)
		b.settleWaiting(d.uuid, taken)
		return true
	}
	kept := sendWithdrawal{stop: s.stopTarget.Stop, reason: s.stopTarget.Reason}
	b.log.Printf("Envoy delivery %s is a card of Dispatch message %s, which a stop meant to withdraw and of which the native transcript holds no row: it is withdrawn once that withdrawal is durable", d.id, message)
	withdrawal := JournalRecord{Kind: JournalWithdrawn, ID: d.id, UUID: d.uuid, DispatchMessageID: message, Stop: kept.stop, Reason: kept.reason}
	b.record(&journalOp{records: []JournalRecord{withdrawal},
		durable: func() {
			if b.withdrawnSends == nil {
				b.withdrawnSends = make(map[string]sendWithdrawal)
			}
			b.withdrawnSends[message] = kept
			withdrawn := func(w delivery) {
				b.retireHeld(w)
				b.refusedLine(delivery{id: w.id, uuid: w.uuid, message: message}, false)
				w.refuse(codeWithdrawn, kept.reason)
			}
			withdrawn(d)
			b.settleWaiting(d.uuid, withdrawn)
			b.replyWithdrawals([]JournalRecord{withdrawal})
		},
		unwritable: keepTrying})
	return true
}

func (b *bridge) ranAsAttempt(message string) bool {
	if b.native == nil {
		return false
	}
	family, ok := familyOf(heldTag(message))
	if !ok {
		return false
	}
	_, ran := b.nativeFamilies[family]
	return ran
}

func (b *bridge) cardHoldOf(uuid string, receipts bool, s *attemptState) cardHold {
	same := func(d delivery) bool { return d.uuid == uuid }
	handed := b.handed[uuid]
	_, written := b.native[uuid]
	_, unread := b.unread[uuid]
	switch {
	case s != nil && s.refused >= givenUpAt(receipts):
		return cardGivenUp
	case s != nil && s.outcome == recoveredTaken && !s.decided:
		return cardDeciding
	case s != nil && s.taken:
		return cardTaken
	case s != nil && s.outcome == recoveredUndecided, handed != nil && handed.undecided, slices.ContainsFunc(b.undecided, same):
		return cardUndecided
	case s != nil && s.outcome == recoveredOwed:
		return cardOwed
	case written:
		return cardWritten
	case s != nil && s.outcome == recoveredReplayed:
		return cardReplayed
	case s != nil && s.held != nil && slices.ContainsFunc(b.queue, func(q delivery) bool { return q.uuid == uuid && q.owned }):
		return cardBehind
	case slices.ContainsFunc(b.pending, same):
		return cardHeld
	case unread:
		return cardUnread
	case handed != nil, b.recordingUUID == uuid, slices.ContainsFunc(b.queue, same), slices.ContainsFunc(b.taking, same),
		slices.ContainsFunc(b.unechoed, same), b.withholds(uuid),
		slices.ContainsFunc(b.settling, func(p *turnStop) bool { return slices.ContainsFunc(p.taking, same) }):
		return cardHeld
	}
	return cardFree
}

type cardRead struct {
	message string
	cards   []delivery
	failed  int
}

type cardReadEnd struct {
	of    *cardRead
	id    string
	read  WithdrawalRead
	retry bool
}

func (b *bridge) readCardWithdrawal(d delivery, message string) {
	b.retireHeld(d)
	if c := b.cardReads[d.id]; c != nil {
		c.cards = append(c.cards, d)
		return
	}
	if b.cardReads == nil {
		b.cardReads = make(map[string]*cardRead)
	}
	b.log.Printf("Envoy delivery %s is a card of Dispatch message %s, of which the bridge holds no attempt: it waits for Dispatch's record of whether a stop withdrew that Send", d.id, message)
	c := &cardRead{message: message, cards: []delivery{d}}
	b.cardReads[d.id] = c
	b.startCardRead(d.id, c)
}

func (b *bridge) startCardRead(id string, c *cardRead) {
	reading, ends, stop := b.cfg.Held.Withdrawal(c.message, id), b.withdrawals, b.stop
	go func() {
		var read WithdrawalRead
		select {
		case read = <-reading:
		case <-stop:
			return
		}
		select {
		case ends <- cardReadEnd{of: c, id: id, read: read}:
		case <-stop:
		}
	}()
}

func (b *bridge) cardReadEnded(end cardReadEnd) {
	c := b.cardReads[end.id]
	if c == nil || c != end.of {
		return
	}
	switch {
	case end.retry:
		b.holdKeptCard(c.cards[0], c.message)
		b.startCardRead(end.id, c)
	case end.read.Err != nil:
		c.failed++
		wait := readBackoff(c.failed)
		b.log.Printf("Envoy delivery %s is held: Dispatch's record of Dispatch message %s cannot be read, so whether a stop withdrew it is unknown: %v; it is read again in %v", end.id, c.message, end.read.Err, wait)
		sendAfter(b.cfg.clock(), b.stop, wait, b.withdrawals, cardReadEnd{of: c, id: end.id, retry: true})
		b.holdKeptCard(c.cards[0], c.message)
	case end.read.Withdrawn:
		delete(b.cardReads, end.id)
		reason := "Dispatch records that a stop withdrew Dispatch message " + c.message
		b.log.Printf("Envoy delivery %s is a card of Dispatch message %s, which Dispatch records withdrawn: it is answered withdrawn, and never handed to Claude Code", end.id, c.message)
		b.recordWithdrawal(delivery{id: end.id, uuid: c.cards[0].uuid, message: c.message}, sendWithdrawal{reason: reason})
		withdrawn := func(card delivery) {
			b.refusedLine(delivery{id: card.id, uuid: card.uuid, message: c.message}, false)
			card.refuse(codeWithdrawn, reason)
		}
		for _, card := range c.cards {
			withdrawn(card)
		}
		b.settleWaiting(c.cards[0].uuid, withdrawn)
	default:
		delete(b.cardReads, end.id)
		b.log.Printf("Envoy delivery %s is a card of Dispatch message %s, which Dispatch records no stop withdrew", end.id, c.message)
		for _, card := range c.cards {
			card.dispatchRead, card.dispatchBody, card.dispatchUnreached = true, end.read.Body, end.read.Unreached
			b.deliver(card)
		}
	}
}

func readBackoff(failed int) time.Duration {
	return min(rereadDelay<<min(failed-1, 5), unreadBound)
}

func sendAfter[T any](clock Clock, stop <-chan struct{}, wait time.Duration, ch chan<- T, v T) {
	after := clock.After(wait)
	go func() {
		select {
		case <-after:
			send(ch, stop, v)
		case <-stop:
		}
	}()
}

type replyEnd struct {
	message    string
	replied    WithdrawalReplied
	drop       string
	cannotTell bool
	retry      bool
}

func (b *bridge) replyWithdrawals(records []JournalRecord) {
	if b.cfg.Held == nil {
		return
	}
	for _, r := range records {
		_, replying := b.replies[r.DispatchMessageID]
		if _, withdrawn := b.withdrawnSends[r.DispatchMessageID]; r.Kind != JournalWithdrawn || replying || !withdrawn {
			continue
		}
		if b.replies == nil {
			b.replies = make(map[string]int)
		}
		b.replies[r.DispatchMessageID] = 0
		b.startReply(r.DispatchMessageID)
	}
}

func (b *bridge) startReply(message string) {
	replying, ends, stop := b.cfg.Held.WithdrawalReply(message, b.withdrawnSends[message].reason), b.replied, b.stop
	go func() {
		select {
		case replied := <-replying:
			send(ends, stop, replyEnd{message: message, replied: replied})
		case <-stop:
		}
	}()
}

func (b *bridge) replyEnded(end replyEnd) {
	switch {
	case end.drop != "":
		b.givenUpReplyEnded(end)
		return
	case end.cannotTell:
		b.cannotTellReplyEnded(end)
		return
	}
	failed, replying := b.replies[end.message]
	switch {
	case !replying:
	case end.retry:
		b.startReply(end.message)
	case end.replied.Err != nil:
		failed++
		b.replies[end.message] = failed
		wait := readBackoff(failed)
		b.log.Printf("could not post the withdrawal of Dispatch message %s to Dispatch: %v; it is tried again in %v", end.message, end.replied.Err, wait)
		sendAfter(b.cfg.clock(), b.stop, wait, b.replied, replyEnd{message: end.message, retry: true})
	case end.replied.Attempt > 0:
		delete(b.replies, end.message)
		b.log.Printf("posted to Dispatch that the bridge withdrew attempt %d of Dispatch message %s", end.replied.Attempt, end.message)
	default:
		delete(b.replies, end.message)
		b.log.Printf("Dispatch's record of Dispatch message %s shows its withdrawal, or no one attempt of this session to post it to: nothing is posted", end.message)
	}
}

func (b *bridge) recheckQueue() {
	b.queue = slices.DeleteFunc(b.queue, func(d delivery) bool {
		return d.line == nil && b.answeredFromJournal(&d)
	})
}
