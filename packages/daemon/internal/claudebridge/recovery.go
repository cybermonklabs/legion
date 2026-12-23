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

// A restarted bridge decides each frame an earlier bridge of the session handed over and left
// undecided, from the journal and a read of the restored transcript. A withdrawn record of its
// Send leaves it withdrawn, never handed over again (answeredWithdrawn):
//
//   - The read fails. The delivery stays owed, undecided and owned, and is not handed over, also
//     where the journal holds its take; a redelivery gets the answer a live bridge gives a frame
//     no read decided (refuseUnread). Nothing is recorded that a later read could not overturn.
//     The transcript is read again on the clock, backing off, until a read succeeds, which
//     decides the delivery as the restart would have (rereadOwed, decideOwed). Later deliveries
//     wait for that read only until the delivery's bound, unreadBound from the restart's
//     decision, and then go to Claude Code past it (boundOwed, passRestart), so the delivery may
//     reach Claude Code after them once a read decides it.
//   - The transcript holds the delivery's own row, a fold attachment naming it, or a row whose
//     parent chain reaches its attempt UUID, in the session's transcript or its sidechain files.
//     It is taken (a decided record), not handed over again.
//   - The journal holds output, a failed write, or a response of the capture the handover names
//     after the handover. It is not handed over again: undecided and owned.
//   - Complete context loss (replayBar). Only then is the exact frame the record holds handed
//     over once more (replay). Otherwise the delivery is undecided and owned: the absence of a
//     record proves nothing.
//
// A take the journal holds keeps its attempt taken once a read succeeds, never undecided
// (recoverTake). It does not bar a replay on complete context loss: where that holds, the dead
// Claude Code's turn is lost from its context with every row of it, and handing the frame over
// once more keeps the take rather than undoing it. Each restart judges the newest handover of an
// attempt, a replay's own among them.
//
// A person's Send a stop targeted with its intent to withdraw it (a JournalStopTarget that names
// its message) is never handed over again, so no instruction a stop interrupted runs twice. Once
// a read succeeds, one the journal holds a take of is taken, with its row missing where the read
// finds none. One with no take and no row gets the withdrawal the stop meant for it, late and
// unnamed by the stop's answer (withdrawStopped), only where its absence proves what it proves for
// complete context loss: the journal holds the capture's witness that its turn reached no model
// (absenceUnproved). Any other is undecided.
// Every other frame of the stop's turn, an agent's message among them, is never withdrawn and is
// decided by its own evidence, but one the journal holds a take of is never handed over again
// either. Where a crash lost the rows of such a taken frame of either kind before its turn reached
// a model, the start wrote its stopped turn into the transcript before Claude Code started
// (repair.go), and the restart takes the frame on that row.
//
// Nothing is decided while the Claude Code process a handover names (its pid and start identity)
// still lives: a second Claude Code on the same session would be a second actor.

// attemptState is what the durable journal holds of one attempt, and what the restart decided:
// outcome, and decided once the record of a taken outcome is durable. held is the record of its
// line saved behind undecided input (JournalHeld). decidedTaken is a restart's decided record of
// its take, stopTarget the record of a stop that targeted it (JournalStopTarget), marked
// whether an owed or undecided record marks it, so that its client holds it until a settled or
// refused receipts line (receiptsOwed), and withdrawn whether a withdrawn record names the attempt
// itself: a card of claude-envoy 7.3.0 to 10.0.6 names its Send only in its envelope, so its
// handover names no message a withdrawal of that Send could match (recoverAttempt). intentOf is
// the stop of this bridge whose intent stopTarget is (holdIntents), which decides nothing until
// that stop answers stopped (intentWaits). unsynced is whether a transcript_unread line is owed
// to its client, for a take whose row no sync covered or for a Send undecided past its pass bound,
// or that record is queued (recordUnsynced, recordUntold). owedMark is whether an owed record
// marks it, and refusedUnread whether a refused record of it follows one: the refused line of a
// Send answered transcript_unread (decideLate), whose client takes it as final (recoverAttempt).
// repaired is whether a start wrote its stopped turn into the transcript (JournalRecoveryRepaired).
type attemptState struct {
	handover      *JournalRecord
	held          *JournalRecord
	stopTarget    *JournalRecord
	intentOf      *turnStop
	earlier       bool // its newest handover came before this bridge's start
	taken         bool
	decidedTaken  bool
	notTaken      bool // a not-taken decision follows its newest handover
	refused       int
	refusedUnread bool
	marked        bool
	owedMark      bool
	output        bool
	withdrawn     bool
	outcome       string
	decided       bool
	unsynced      bool
	repaired      bool
	// handoffRefused is whether a refused record of a handoff record Dispatch refused follows its
	// newest handover or saved frame (refuseHandoff).
	handoffRefused bool
	// pass is the bound at which later deliveries stop waiting for the read of the restored
	// transcript that a failed read at the restart left the attempt owed to (boundOwed), and
	// passed whether it has passed (passRestart).
	pass   <-chan time.Time
	passed bool
}

// stopIntent is whether a stop targeted the attempt's Send meaning to withdraw it: its
// JournalStopTarget names the Send's message. An agent's message, of which a stop withdraws none,
// has one that names none.
func (s *attemptState) stopIntent() bool {
	return s.stopTarget != nil && s.stopTarget.DispatchMessageID != ""
}

// intentWaits is whether the stop whose intent targets the attempt has not answered yet: answered
// stopped, it lets the intent apply, and any other answer drops the intent (releaseStop). A read
// until then that finds the Send absent leaves it held, neither withdrawn nor handed over again.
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

// stateOf is what the bridge holds of attempt a, made empty where it holds nothing yet.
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

// indexJournal adds records, durable now, to what the bridge holds of each attempt, to the Sends
// a stop withdrew (withdrawnSends), to the refused lines a relay's notice may name (refused), to
// the row ids of the bridge's own frames went to Claude Code under (relate), and to the UUIDs the
// first-start rule refused (matched). Of two stops' intents for one attempt the first stands
// (holdIntents).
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
			// A stop that did not take gave the line back (giveBack): the withdrawal and the intent
			// it recorded stand no more. Its id names it, so another stop's stand.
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

// relate keeps row, a row id of the bridge's own attempt a went to Claude Code under, as a's: each
// UUID Claude Code reports under it is a's (lineUUID), each row a read finds under it is a's row
// (transcriptRows.alias), and a's take names it (underRow).
func (b *bridge) relate(a JournalAttempt, row string) {
	if b.rowAttempts == nil {
		b.rowAttempts, b.rowUUIDs = make(map[string]string), make(map[JournalAttempt]string)
	}
	b.rowAttempts[row], b.rowUUIDs[a] = a.UUID, row
	b.rows.alias(row, a.UUID)
}

// handoverRow is the row id of handover h's frame: the row id of the bridge's own it carries, or
// else its attempt's own UUID.
func handoverRow(h *JournalRecord) string {
	return cmp.Or(h.RowUUID, h.UUID)
}

// recoveryRead is a whole read of the restored transcript for the restart's decisions: the
// UUIDs that the session's transcript and its sidechain files hold as user rows or fold sources,
// where those rows lie in each file (found), the UUIDs a row names as its parent (parented), and
// the UUIDs whose input a UserPromptSubmit hook removed from the session's queue (dropped).
// sidechainTimes is the time each row of a sidechain file carries, and sidechainUndated whether
// one of them carries a uuid and no time the read can parse.
type recoveryRead struct {
	taken            map[string]struct{}
	found            []transcriptFile
	parented         map[string]struct{}
	dropped          map[string]struct{}
	sidechainTimes   []time.Time
	sidechainUndated bool
}

// holds answers whether the read holds the attempt uuid's own row or a fold of it.
func (r recoveryRead) holds(uuid string) bool {
	_, ok := r.taken[uuid]
	return ok
}

// descends answers whether the read holds the attempt uuid's own row, a fold of it, or a row whose
// parent chain reaches it. A chain that reaches it holds a row whose own parent it is, so a row
// naming it as its parent answers that without a walk of any chain.
func (r recoveryRead) descends(uuid string) bool {
	_, parented := r.parented[uuid]
	return parented || r.holds(uuid)
}

// hookDropped answers whether the session's transcript holds a hook's removal of the input
// whose uuid is uuid. The removal names the input by its uuid alone; a removal of another input
// with the same words is no evidence of this one.
func (r recoveryRead) hookDropped(uuid string) bool {
	_, ok := r.dropped[uuid]
	return ok
}

// sidechainBetween answers whether a sidechain file holds a row written at or after from and
// before until, or one whose time is unknown; a zero until bounds nothing. Claude Code writes a
// row's time to the millisecond, cut rather than rounded, so a row written in from's millisecond
// counts, and so does one whose cut time is before until though until falls in its millisecond.
func (r recoveryRead) sidechainBetween(from, until time.Time) bool {
	from = from.Truncate(time.Millisecond)
	return r.sidechainUndated || slices.ContainsFunc(r.sidechainTimes, func(at time.Time) bool {
		return !at.Before(from) && (until.IsZero() || at.Before(until))
	})
}

// readForRecovery reads every transcript file of the session under the configuration directory:
// <config>/projects/<project>/<session>.jsonl and <config>/projects/<project>/<session>/
// subagents/*.jsonl. Any failure fails the whole read, a project it cannot stat and the listing of
// a subagents directory's among them, since a file the read skipped could hold the delivery's row
// or a descendant. A project that is gone, or no directory, holds no transcript file.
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
		// As the live read does (readNativeWrites), a hook's drop names the input by commandUuid; a
		// removal for any other reason says nothing of a refusal.
		if !sidechain && row.Type == "queue-operation" && row.Operation == "remove" && row.RemovalCode == "dropped_by_hook" && row.CommandUUID != "" {
			r.dropped[row.CommandUUID] = struct{}{}
		}
	}
}

// recoverJournal decides, once the journal is open, each attempt an earlier bridge handed over
// that the journal leaves undecided. It waits, asking again rereadDelay apart on the clock, while
// a Claude Code process a handover names still lives, and then reads the restored transcript apart
// from the loop (startRecoveryRead), whose end decides them (decideRestart). Once they are decided,
// it is called again on the clock only to read the transcript while an owed mark or an undecided
// frame waits (rereadOwed, decideOwed).
func (b *bridge) recoverJournal() {
	if b.recovered {
		b.decideOwed()
		return
	}
	open := b.earlierUndecided()
	for _, a := range open {
		h := b.attempts[a].handover
		// A handover that recorded no start names no process the restart can tell from a later one
		// of its pid, and no later read makes that known, so a wait on it would hold every native
		// frame for the bridge's life (sendable). Its Claude Code is taken as gone: it ends with the
		// bridge that started it (setParentDeathSignal), or once the input that bridge held closes.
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

// earlierUndecided is each attempt an earlier bridge handed over that the journal leaves
// undecided, in handover order. One that bridge decided not taken after its newest handover is
// not among them, and the log says so: the frame never reached Claude Code, so a later line of it
// goes to Claude Code as any new frame does.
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

// recoveryReadEnd is the end of a read of the restored transcript (readForRecovery).
type recoveryReadEnd struct {
	read recoveryRead
	err  error
}

// startRecoveryRead reads the restored transcript apart from the loop, which takes its end from
// recoveryReading (recoveryReadEnded), as the native transcript's read is (readNative): a read
// that waits on a stalled disk or a network filesystem holds back no stop and no output. Run ends
// without it, and its one send cannot block.
func (b *bridge) startRecoveryRead() {
	end := make(chan recoveryReadEnd, 1)
	b.recoveryReading = end
	cfg := b.cfg
	go func() {
		read, err := cfg.readForRecovery()
		end <- recoveryReadEnd{read: read, err: err}
	}()
}

// recoveryReadEnded takes the end of a read of the restored transcript: the restart's, which
// decides each attempt an earlier bridge left undecided, or a read for the owed marks a failed read
// at the restart left (decideOwed).
func (b *bridge) recoveryReadEnded(end recoveryReadEnd) {
	b.recoveryReading = nil
	if !b.recovered {
		b.decideRestart(b.earlierUndecided(), end)
		return
	}
	b.owedReadEnded(end)
}

// decideRestart makes the restart's decisions: it queues the lines an earlier bridge saved
// (restoreHeld), confirms the withdrawals that stand (confirmStanding), and decides each attempt of
// open on end, the read of the restored transcript made for them.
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
	// Held only once the restart has reported every attempt it decided, so no count it reports
	// leaves out an input it has still to report.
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

// boundOwed starts the bound of each attempt of open that readErr, the restart's failed read, left
// owed: unreadBound from now on the bridge's clock, at which the deliveries the journal proves new
// go past it (passRestart), as later frames go past an undecided one at its evidence bound
// (passUndecided). Without it a read that keeps failing would hold every later delivery for as
// long as it fails (sendable). It starts none where the journal holds no record of an earlier
// start's read (restoredRead): there each later delivery waits for that read within its own bound
// (expireQueue).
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

// restoredRead is when the journal's newest transcript_read record was written, and whether the
// first-start rule may need this start's read of the restored transcript: the journal holds no
// such record, so a hand-over before that read would make this run's rows the rule's at a later
// start (recordRestoredRows). A live restored_rows record needs no such read past the bound: it is
// written in one batch with a transcript_read record, after every row it holds, so a line a server
// dated later than the newest such record by restoredSkew is no line a row of it may match
// (restoredRowsAt), a line whose own hand-over the journal holds passed the rule over the same rows
// then, and every other line waits with the owed attempts for the read that loads those rows
// (goesPastOwed, releaseWithOwed). Every fresh session's first start writes such a record, for the
// rows of its own seed, so waiting on it would keep the bound off in every session's first 72
// hours (restoredRowsLive).
func (b *bridge) restoredRead() (newest time.Time, needed bool) {
	read := false
	for _, r := range b.journal.Records() {
		if r.Kind == JournalTranscriptRead {
			read, newest = true, r.At
		}
	}
	return newest, !read
}

// keptDropped is the event id of each hand-over the journal's transcript_read records keep as one
// a rewrite dropped while Envoy may still store its frame again (keptJournal, droppedLive).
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

// restartPass is the bound of an attempt the restart's failed read left owed (boundOwed) while it
// has not passed and no read has loaded the restored transcript, and nil otherwise.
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

// restartPassed is whether an attempt the restart's failed read left owed has passed its bound
// (passRestart).
func (b *bridge) restartPassed() bool {
	for _, s := range b.attempts {
		if s.passed {
			return true
		}
	}
	return false
}

// owedHolds is whether a delivery the journal does not prove new waits with the attempts a
// restart's failed read left owed (heldWithOwed): one has passed its bound, and no read has loaded
// the restored transcript.
func (b *bridge) owedHolds() bool {
	return !b.restoredLoaded && b.restartPassed()
}

// passRestart passes each attempt whose bound is bound (boundOwed), and answers whether one was.
// The bridge then goes on as though a read had loaded a snapshot of the transcript that holds none
// of the restored rows, as after a read made while the journal was shut (journalOpenEnded), but
// only for the deliveries the journal proves new (goesPastOwed): each other waits with the owed
// attempts (holdWithOwed), as each card held on Dispatch's read and each queued delivery the
// journal does not prove new do from now (passQueue), and each later one as it comes (deliver,
// answeredAsCard). Those it proves new go to Claude Code without the read that loads the restored
// transcript (sendable). That read is still tried each rereadDelay (awaitsRead), and the first one
// that succeeds decides the owed attempts (decideOwed) and what waits with them
// (releaseWithOwed).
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

// passQueue holds with the owed attempts each queued delivery the journal does not prove new
// (goesPastOwed), a card of a Send the bridge holds no attempt of among them (answeredAsCard), and
// decides each other with a native UUID, in the order they came, as a read that loads a snapshot
// does (answeredNatively), each one kept keeping its place; then it supersedes each unsent line an
// exact line claimed (supersedeQueued).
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

// goesPastOwed is whether the journal proves that no Claude Code took d's line before this start,
// so that d goes past the attempts the restart's failed read left owed though no read shows the
// restored rows. A failed read proves no absence, so without that proof d waits with them
// (holdWithOwed). No delivery of its UUID may wait with them already, and then: the journal holds
// the hand-over or the saved line of its attempt, whose own records decide it, or a refusal of its
// UUID that answers it again (unread, matched); or else d names neither the message nor the family
// of an owed attempt (familyOf), and a server's clock dates it later than the newest
// transcript_read record by more than that clock and the bridge's may differ (newAfter): Dispatch's
// time of a person's Send's message (published), or the time Envoy's stream stored the frame of a
// line that names no message (stored), which no sending host sets. Each rewrite that drops records
// appends such a record first (transcriptRows.mark), and drops only those of attempts handed over
// before it, so the journal still holds any hand-over of a line its server dated after it. Envoy
// may store a frame again, a kept lane's copy, under its event id and with a stored time of the
// copy's own, so a line of an event id whose hand-over a rewrite dropped, which the journal keeps
// while such a copy can come (droppedEvents), is not proven new by that time. A line with no such
// time, a notice or a phase reminder among them, waits.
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

// heldWithOwed holds d with the attempts a restart's failed read left owed where those hold one
// (owedHolds) and the journal does not prove d new (goesPastOwed), and answers whether it did.
func (b *bridge) heldWithOwed(d delivery) bool {
	if d.uuid == "" || !b.owedHolds() || b.goesPastOwed(d) {
		return false
	}
	b.holdWithOwed(d)
	return true
}

// holdWithOwed keeps d with the attempts a restart's failed read left owed, never handed over while
// reads fail, until a read loads the restored transcript and decides it (releaseWithOwed). It is
// kept as a line of an undecided frame is (holdUndecided): owned, its undecided mark recorded, and
// reported held as undecided input. A marked line is answered undecided once that mark is durable
// or the journal fails it, and the read's decision of it reaches its client as a settled or refused
// line (Journal.Receipts). A line or card of claude-envoy 7.3.0 to 10.0.6 is refused plainly at
// once, held as a line of the message it names (legacySend), since that client writes none of its
// later deliveries while one waits. Any other line's request stays pending. A line of a delivery
// that waits already is answered as that one was, and kept once, so the read that decides it hands
// it over once at most.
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
		// An undecided frame's line has its handover record carry its receipts mark; no record of
		// this line does, and without one the journal owes its client no settled or refused line.
		mark.DispatchMessageID, mark.ReceiptRequired = d.message, true
	}
	b.record(&journalOp{records: []JournalRecord{mark}, durable: undecided,
		unwritable: func(err error) bool {
			b.log.Printf("the undecided mark of Envoy delivery %s waits for the journal: %v", d.id, err)
			undecided()
			return true
		}})
}

// owedUndecidedReason is the error of the undecided answer of a marked line that waits with the
// restart's owed attempts (holdWithOwed).
const owedUndecidedReason = "whether a Claude Code took this delivery before the restart is not known: the transcript cannot be read, and the first read that succeeds decides it; this answer claims no take, no refusal and no write"

// releaseWithOwed decides, once a read has loaded the restored transcript and a read of it has
// decided the owed attempts (owedReadEnded), each delivery that waits with them. One a stop meant to
// withdraw waits on while that stop has not answered (intentWaits), and is then taken where the
// snapshot records its row and otherwise withdrawn with the stop's words, late (decideStopped). Each
// other goes back to the queue's head, in the order it was held, where the snapshot decides it as
// it decides any queued delivery (reconciled), a card at its send (answeredAsCard): one whose row it
// records is never written, and one whose row it lacks goes to Claude Code once.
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

// decideStopped decides d, which waited with the owed attempts and which a stop meant to withdraw
// (s.stopTarget), on the snapshot a read of the restored transcript loaded, as the restart decides
// an owed Send a stop targeted (recoverAttempt): taken where the snapshot records its row or, for an
// exact line, its legacy UUID's (takeByLegacyRow), since a Claude Code took it before the restart;
// and otherwise withdrawn with the stop's words, late (withdrawHeld), so it never runs after the
// person stopped it.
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

// withdrawHeld gives d, which waited with the owed attempts, the withdrawal the stop that targeted
// it meant (s.stopTarget), with that stop's words, late and unnamed by the stop's answer, as a
// restart gives an owed Send a stop targeted (withdrawStopped): every later line, card or notice of
// its Send is answered withdrawn, and a marked line's client, which the bridge answered undecided,
// gets the refusal its withdrawal records, its attempt's next one. A pending line is answered
// withdrawn once that record is durable, and Dispatch hears of the withdrawal of a Send whose client
// keeps no withdrawal record of its own (replyWithdrawals).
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

// heldIntents is p's intent for each person's Send that waits with the owed attempts
// (holdWithOwed), a card's Send among them, as owedRecords gives one for each owed Send: the first
// read that loads the restored transcript decides it (releaseWithOwed). A Send another stop's
// intent already targets stays that stop's.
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

// decideOwed has the transcript read again for each owed mark that waits, by what may decide it.
// The attempts a failed read at the restart left owed went to a Claude Code that is gone, so a
// read of the main file and the subagent files that succeeds decides each as the restart would
// have (owedReadEnded); one such read runs at a time, apart from the loop (startRecoveryRead). A
// Send this bridge answered transcript_unread went to a Claude Code that still runs and may still
// hold it queued, so only its row or a lasting drop of its line decides it: the read of the native
// transcript this starts takes it where it finds the row, and refuses it where a UserPromptSubmit
// hook removed its line from Claude Code's queue or blocked it at its own turn's start
// (decideLate). Its absence alone decides nothing. So too for an undecided frame this bridge
// handed over: the same read takes it where it finds its row, and refuses it where it finds a
// hook's drop of it (transcriptEvidence). Then the next read waits on the clock (rereadOwed).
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

// owedReadEnded decides, on end, a read decideOwed or the read of the native transcript that
// loaded the restored transcript (reconciled) started that succeeded, each attempt a failed read at
// the restart left owed and that still is, as the restart would have (recoverAttempt): taken on its
// row or a turn it began, handed over once more on complete context loss (replayBar), or withdrawn
// late where a stop meant to withdraw it. Where a read has loaded the restored transcript, what
// waited with those attempts is decided with them, on that snapshot (releaseWithOwed,
// answerQueuedNatively), before them, so each attempt handed over once more goes ahead of it
// (replay); otherwise the read that loads it decides that.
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

// answerQueuedNatively answers each queued delivery with a native UUID on the loaded snapshot of
// the transcript, in the order they came, as a read that succeeds does (reconciled): one whose row
// it records is never written. Each other keeps its place, and each unsent line an exact line
// claimed is superseded then (supersedeQueued).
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

// owedAttempts are the attempts a failed read at the restart left owed, in handover order.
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

// lateOwedWaits is whether an owed mark that no take or refused record answers keeps a Send this
// bridge handed over, so answered transcript_unread (markUnread), or a line marked row_seen
// (oweSeen), which only its row decides. One an earlier bridge handed over is no such Send: the
// restart decided it, or a failed read keeps it owed (owedAttempts), and the Claude Code it went to
// writes no later row of it.
func (b *bridge) lateOwedWaits() bool {
	return b.journal != nil && slices.ContainsFunc(b.journal.owedSends(), func(late owedSend) bool {
		s := b.attempts[late.attempt]
		return s != nil && !s.earlier
	})
}

// handedUndecided is whether a frame this bridge handed over to this Claude Code is undecided,
// which a read that finds its row or a hook's drop of it still decides (transcriptEvidence).
func (b *bridge) handedUndecided() bool {
	for _, h := range b.handed {
		if h.undecided {
			return true
		}
	}
	return false
}

// rereadOwed has the transcript read again (decideOwed) while an owed mark waits, a settled line
// waits for its row to be found and synced (syncedTakeWaits), or a frame this bridge handed over is
// undecided (handedUndecided), so a session that reads it for nothing else still decides it: after
// a wait on the clock that backs off with each read in a row (readBackoff), from 1 s to 30 s. Once
// nothing waits, the next one waits 1 s again. An undecided frame waits on this clock rather than
// in awaitsRead: reconciled starts the next read at once after a read that succeeds while
// awaitsRead holds, and a read that finds no row of the frame leaves it undecided, so it would be
// read with no pause, and after each failed read only rereadDelay later.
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

// standingWithdrawals is each provisional withdrawal of records, the journal's at its open, that
// still stands once records are indexed (indexJournal): no released record of its stop gave it
// back, and no withdrawn record that is not provisional confirms its Send's withdrawal.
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

// confirmStanding records the confirmation of each withdrawal standing since the journal's open
// (standing), after the refusal of each saved line it withdraws (restoreHeld): a crash before its
// stop's outcome leaves it standing for good, and once confirmed a rewrite drops the records its
// Send no longer needs (keptJournal), so the journal stays bounded across restarts.
func (b *bridge) confirmStanding() {
	if len(b.standing) > 0 {
		b.record(&journalOp{records: b.standing, durable: func() {}, unwritable: keepTrying})
		b.standing = nil
	}
}

// restoreHeld queues, at the queue's head in record order, each line an earlier bridge saved
// behind input Claude Code had not decided (JournalHeld) and neither handed over nor withdrew, or
// handed over only before a decision that Claude Code did not take it (notTaken): such a line
// came again after that decision and is owned once more. A line refused since because its client
// reported that Dispatch refused its handoff record for good (handoffRefused) is not queued. Its
// line was answered, refused or undecided, so its client sends no other line of it, and only the
// bridge still delivers it. The hold behind that input lasts until the next start, and this Claude
// Code holds none of it, so each is handed over once, its exact frame, also where the input it
// waited behind stays owed after a failed read: a later restart may then hand that input over
// after it, since no wait on evidence alone is unbounded. It answers those frames, which the
// restart holds awaiting their take (HeldAwaitingTake), out of the session's count, since each
// waits behind no input this Claude Code leaves undecided, until its take is durable (hold); a
// marked one keeps its mark, so that take sends its settled line. A marked one a stop withdrew
// with no refusal recorded, as a crash leaves it where the stop waited for its result
// (withdrawalRecords), gets the refusal that withdrawal makes, so its client hears of it.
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
	// No inbox line starts the read of the transcript that a frame with a native UUID waits for
	// (sendable), as one does for a delivery (deliver), so the restored frames start it.
	if b.native == nil && b.reading == nil {
		b.readNative()
	}
	return restored
}

// recoverAttempt decides one attempt on its newest handover, by the rows of the row id its frame
// went to Claude Code under (handoverRow).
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
		// A marked Send's client holds its line on the undecided or owed answer until a refused
		// line, and a stop's withdrawal made while its outcome was unknown records the refusal only
		// with its confirmation (withdrawRecorded): a crash between them left none, so the restart
		// gives the withdrawal its refusal, as restoreHeld does a saved line's.
		if withdrawn && h.ReceiptRequired && s.marked && s.refused == 0 {
			s.refused = 1
			b.record(&journalOp{records: []JournalRecord{{Kind: JournalRefused, ID: a.ID, UUID: a.UUID, Count: 1, Reason: w.reason}},
				durable: func() {}, unwritable: keepTrying})
		}
	case readErr != nil:
		b.log.Printf("the restart keeps attempt %s owed: the read of the restored transcript failed: %v", a.UUID, readErr)
		s.outcome = recoveredOwed
		// An earlier bridge wrote it, so its refusal says whether Claude Code wrote it is unknown.
		b.offered[a.UUID] = struct{}{}
		b.record(&journalOp{records: []JournalRecord{markRecord(JournalOwed, d)}, durable: func() {}, unwritable: keepTrying})
	case s.taken:
		b.recoverTake(s, d, read)
	case read.descends(handoverRow(h)):
		b.log.Printf("the restart takes attempt %s: the restored transcript holds it or a turn it began", a.UUID)
		s.outcome = recoveredTaken
		// The take owes a settled line to a client answered undecided or owed before the
		// restart (Journal.Receipts); the decided record keeps the restart's decision. A later
		// row is no evidence that takenOf names, so a transcript_unread line of a take whose own
		// row is missing carries no report.
		found := read.holds(handoverRow(h))
		b.recordDecided(s, d, found, JournalRecord{Kind: JournalTake, ID: d.id, UUID: d.uuid, Evidence: JournalEvidenceRow, RowFound: found && b.rows.durable(a.UUID)})
		b.recordRowless(s, d, found)
	// A UserPromptSubmit hook removed the frame from Claude Code's queue, so it never ran, whatever
	// output of another turn follows its handover. Its client offers a line of it again after the
	// restart, as it does after a live drop, and that line goes to Claude Code as a new frame does.
	// A stop that targeted it and a Send given up keep their own decisions below.
	case d.receipts && read.hookDropped(handoverRow(h)) && !s.stopIntent() && s.refused < givenUpAt(d.receipts) && !s.refusedUnread && !b.givenUp(d):
		b.log.Printf("the restart leaves attempt %s to its next offer: the restored transcript holds a hook's removal of it, and nothing descends from it", a.UUID)
		s.notTaken = true
		b.recordNotTaken(d, nil, func() {})
	case s.output || forwarded:
		b.leaveUndecided(s, d, "the journal holds output, a failed write or a model response of its capture after its handover, and no take of it")
	// The stop's intent names the Send, also of a card of claude-envoy 7.3.0 to 10.0.6, whose
	// handover names none.
	case s.stopIntent() && s.intentWaits():
		b.log.Printf("the restart keeps attempt %s owed: the stop that targeted it has not answered", a.UUID)
		s.outcome = recoveredOwed
	case s.stopIntent():
		if why := b.absenceUnproved(s, read); why != "" {
			b.leaveUndecided(s, d, "a stop targeted it, and its absence proves no withdrawal without the capture's witness: "+why)
			return
		}
		b.withdrawStopped(s, d)
	// Its person was told it never ran: the give-up's error reply its client or the bridge posted,
	// or the error reply its client posts at the refused line of a Send answered transcript_unread,
	// which settles the attempt (decideLate). So it is not handed over again even on complete
	// context loss; without that, it is left undecided as any frame is.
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

// recoveredDelivery is attempt a's delivery as h, its handover, names it. A card of a person's
// Send of claude-envoy 7.3.0 to 10.0.6 names the Send in its envelope alone, so its handover names
// no message: the message is read off the card's saved line (legacyCardMessage), and such a
// client's frame keeps the uuid the bridge derived from its id (delivery.derived), so its hold, the
// take that clears that hold and its drops (countDrop) reach the Send after a restart as they do
// before one.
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

// leaveUndecided leaves attempt s, d's, undecided and owned for why, with its mark recorded.
func (b *bridge) leaveUndecided(s *attemptState, d delivery, why string) {
	b.log.Printf("the restart leaves attempt %s undecided: %s", d.uuid, why)
	s.outcome = recoveredUndecided
	b.record(&journalOp{records: []JournalRecord{markRecord(JournalUndecided, d)}, durable: func() {}, unwritable: keepTrying})
}

// recoverTake decides attempt s, d's, whose take the journal holds, on read, a read that
// succeeded: handed over once more on complete context loss (replayBar) and no stop targeted it,
// and taken otherwise: whole where the restored transcript holds the stopped turn a start wrote of
// it (repair.go), or holds it or a turn it began and no stop meant to withdraw it, and with its
// turn incomplete in every other case, a Send a stop meant to withdraw whose row read holds among
// them. The log says why it is not handed over again. A person's Send whose client takes
// receipts, taken with its turn incomplete and no row of it in read, gets the report of that take
// (incompleteTake), which its cannot-tell answer and line carry; a take whose row read lacks is
// told so at once where its client holds its line (recordRowless).
func (b *bridge) recoverTake(s *attemptState, d delivery, read recoveryRead) {
	why := b.replayBar(s, read)
	if why == "" && s.stopTarget != nil {
		// Claude Code took the frame and a stop targeted it, so a replay would run again what the
		// person stopped, an agent's message as much as a Send.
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

// recordRowless records the take of attempt s, d's, which the restart keeps, unsynced where its
// client holds its line for a receipts line (an owed or undecided mark) and the restored
// transcript holds no row of it (found), whatever its turn reached and whether a repair of its
// rows is owed: this start's repairs wrote before Claude Code started (Run), and that Claude Code
// resumed without the frame, so no sync of this start can cover the row its settled line waits
// for. Only its transcript_unread line, with the report of the take where takenOf has one, tells
// that client; the settled line stays owed for a later start whose repair writes the row.
func (b *bridge) recordRowless(s *attemptState, d delivery, found bool) {
	if s.marked && d.receipts && !found {
		b.recordUnsynced(JournalAttempt{ID: d.id, UUID: d.uuid}, unsyncedRestored)
	}
}

// incompleteTake is the report of attempt a's take, s, which a restart takes with its row missing
// from its read (takenReport). Tools is every tool name the output records of its turn after its
// handover carry, in record order. Where they carry none, ToolRecord says none only where nothing
// could have started a tool the journal did not record: the handover's capture started durably
// before it, no model response of that capture followed it, and no append of its turn failed.
// TurnEnded is a turn sealed by its own result rather than by Claude Code's exit, which no stop
// targeted.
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

// withdrawStopped gives attempt s's Send, d, the withdrawal the stop that targeted it meant
// (s.stopTarget), with that stop's words: the read succeeded, the journal holds no take of it, the
// transcript no row of it, and the capture's witness that its turn reached no model
// (absenceUnproved), so it never ran, or its turn ended at the stop's interrupt before a model
// answered it. A bridge that died between the stop's target record and its withdrawal record, or a
// Claude Code frozen before it read the frame, left it so. The withdrawal is kept as a stop's own is
// (recordWithdrawal): every later line, card or notice of the Send is answered withdrawn, and a
// marked Send's client, which an earlier bridge answered undecided or owed and which holds the
// Send until a receipts line, gets the refusal a stop's withdrawal records, its attempt's next one.
// The current plugin posts the stop's own reply to Dispatch once its line is answered so; for a
// line of claude-envoy 7.3.0 to 10.0.6, which carries no receipt mark, the bridge posts that
// client's reply once the record is durable (replyWithdrawals), since the stop's answer never
// named it.
func (b *bridge) withdrawStopped(s *attemptState, d delivery) {
	w := sendWithdrawal{stop: s.stopTarget.Stop, reason: s.stopTarget.Reason}
	// A card of claude-envoy 7.3.0 to 10.0.6 names its Send only in its envelope, so its handover
	// names none; the stop's intent names the Send whichever frame it targeted.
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

// replayBar is why the restart may not hand attempt s's exact frame over once more, judged on
// read, a read of the restored transcript that succeeded, or "" where complete context loss
// holds. Complete context loss needs every one of these, of the attempt's newest handover:
//
//   - No stop withdrew its Send, and none targeted it meaning to withdraw it (stopIntent), so no
//     instruction a stop interrupted runs twice. This reason comes first, since a take of such a
//     Send is incomplete even where the transcript holds its rows.
//   - The restored transcript holds no row of the delivery or of a turn it began (descends), and
//     that absence proves its turn reached no model (absenceUnproved).
//   - No restart decided the attempt taken. A restart records that only from a read that
//     succeeded (recoverTake), and the decision stands where a later restore lost the row it
//     found.
//
// A UserPromptSubmit hook Legion does not own bars nothing: it runs again on the replayed frame,
// as on the person's own resend, and the replay's handover record states that (replay).
//
// Each restart judges the newest handover, a replay's own among them, so the frame goes to Claude
// Code once more after each crash that leaves complete context loss holding, and the session
// still keeps one row of it at most: a replay whose row the restored transcript holds is taken,
// and a replay whose turn reached a model left a response of its capture after its handover,
// recorded before Claude Code had a byte of it.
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

// absenceUnproved is why the lack of attempt s's row in read, a read of the restored transcript
// that succeeded, does not prove that its turn reached no model, or "" where the journal holds the
// capture's witness that it did not. Both a replay (complete context loss) and a late withdrawal
// of a Send a stop targeted need every one of these, of the attempt's newest handover:
//
//   - No sidechain file of the session holds a row written at or after the handover and before
//     the first capture start after it (sidechainBetween, Journal.captureStartAfter). Claude Code
//     2.1.310 and 2.1.311 start a subagent's file with a row whose parentUuid is null: only the
//     main transcript's tool_use id and promptId link it to the turn that started it, and the
//     journal holds neither. A capture starts before the Claude Code whose calls go through it,
//     and a Claude Code started after the handover resumed from a transcript without the frame,
//     so no row it wrote, after a failed read too, descends from the frame. With no capture start
//     after the handover, every row from the handover on counts.
//   - The journal holds no output and no failed write of the delivery's turn.
//   - The handover names a capture whose start the journal holds before it, so every model call of
//     the Claude Code it went to went through that capture (captureBypass), and the journal holds
//     no model answer's response of that capture after the handover; an auxiliary answer's, a
//     token count's or a sign-in's, carries no model output. A response of a later capture, the
//     restarted Claude Code's own start-up calls among them, went to a Claude Code that resumed
//     from a transcript without the frame. That start names a Claude Code version the coverage
//     runs read and no listed setting (Journal.captureCoverageBar): elsewhere a model call may not
//     go through the capture.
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

// captureStartAfter is the time of the first durable capture start after seq, of any capture, or
// zero where the journal holds none. A rewrite keeps that record while a handover before it is
// unsettled (keptJournal).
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

// replay hands attempt s's exact frame, d's, over once more, under the row id it went to Claude
// Code under (handoverRow), which no Claude Code since the restart has read. The frame's own
// handover record, durable before Claude Code reads it, names this bridge's capture, so the next
// restart judges the replay by its own evidence (replayBar). A bridge that kept no journal, as
// one of a release without it does during a rollback, may have run the frame since its handover
// under a row id of its own, which neither the frame's row nor the capture witnesses: the replay
// then runs it a second time, the re-run of a roll forward after a rollback, since no record tells
// such a row from another.
func (b *bridge) replay(s *attemptState, d delivery) {
	h := s.handover
	s.outcome = recoveredReplayed
	d.line, d.row = h.Line, h.RowUUID
	// claude-envoy 7.3.0 to 10.0.6 send their own line of a Send once, under the message's id and
	// tag; what comes again is the card, which names no attempt to hand over.
	d.owned = !h.ReceiptRequired && h.DispatchMessageID != "" && h.ID == h.DispatchMessageID && h.UUID == heldTag(h.DispatchMessageID)
	// A replay is a new submission, so each UserPromptSubmit hook runs on it again. One Legion
	// does not own may repeat an effect, so the replay's handover record names the settings source
	// that installs it (delivery.rerun).
	if d.rerun = b.cfg.foreignPromptHook(); d.rerun != "" {
		b.log.Printf("the replay of attempt %s runs a UserPromptSubmit hook Legion does not own a second time, which its handover record states: %s", d.uuid, d.rerun)
	}
	b.queue = slices.Insert(b.queue, 0, d)
	// A frame with a native UUID is written only once a snapshot of the transcript is
	// loaded (sendable). No inbox line need arrive to start that read, as one does for a
	// delivery (deliver), so the replay starts it.
	if b.native == nil && b.reading == nil {
		b.readNative()
	}
}

func keepTrying(error) bool { return true }

// recordDecided records a restart's taking of d, whose attempt is s, after records; found is
// whether the restart's read found the take's own row, and the decided record says RowFound only
// where a sync has made that row durable too: only such a decision settles the delivery when the
// journal rewrites itself (keptJournal). Where the read found the row and no sync has covered it
// yet, a later decided record says so once one does (recordRowsFound). A delivery of it that
// arrives before the decision is durable waits for it (answeredFromJournal), and is answered taken
// once it is, the decision pinned until then (transcriptRows.pin).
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

// recordRowsFound records, for each take of rowFoundWaits whose own row a sync has covered since
// the restart decided it, a decided record with RowFound, which lets a rewrite settle it; a row no
// sync can cover any more gets none.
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

// givenUpError answers a delivery whose client gave it up at its count-th refusal (givenUpAt).
func givenUpError(count int) error {
	return fmt.Errorf("Claude Code refused this delivery %d times; it is given up", count)
}

// answeredFromJournal answers d from what the journal holds of its attempt, and answers whether
// it did: a delivery the journal holds given up (givenUpAt) is refused, given up; a delivery the
// restart left owed, undecided, taken, replayed or withdrawn is answered as that decision says,
// and never handed over twice. One whose take the journal holds is answered taken while the
// restart hands its frame over once more, since that take stands whatever Claude Code does with
// the frame. A line queued before the restart withdrew its Send passed answeredWithdrawn while
// nothing was withdrawn yet, so it is answered withdrawn here (recheckQueue). A delivery of no
// attempt the journal holds may be the card of a Send whose attempt the bridge holds, which is
// answered from that attempt (answeredAsCard).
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

// cardHold is what an attempt of a person's Send holds of a card of its message (answeredAsCard).
// A card is answered from the attempt of its message that holds the most: one taken, since the
// message reached Claude Code, before one still held, before one refused or given up. A line the
// bridge saved behind undecided input and still holds queued (cardBehind) holds more than the same
// line merely queued (cardHeld).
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

// refusedSend is what the bridge keeps of a person's Send whose line or card it refused or
// answered withdrawn (bridge.refused): its Dispatch message and the attempt of the refused line.
// One refused because no record could hold its line (holdUnrecorded) is unrecorded, refused at
// arrival seq, until a later line of its attempt is handed over or a stop withdraws it
// (withdrawForStop). One refused because whether Claude Code took the Send cannot be told is
// untold (refusedUntold): it may have run, so a relay's notice of it, which carries its words,
// must not reach Claude Code.
type refusedSend struct {
	message    string
	attempt    JournalAttempt
	unrecorded bool
	untold     bool
	seq        uint64
}

// refusedLine keeps that the bridge refused d, a line or card of a person's Send, or answered it
// withdrawn (refused), under the id its client wrote it with (wireID); unrecorded marks a
// refusal because no record could hold it. Every refusal of a line keeps it, whatever its kind: a
// relay's notice names the line it gave up by that id alone, and the notice must not reach Claude
// Code while an attempt of the Send still holds (answeredNotice).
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

// refusedUntold keeps that the bridge refused d, a line of a person's Send, because whether Claude
// Code took that Send cannot be told (refusedSend.untold).
func (b *bridge) refusedUntold(d delivery) {
	b.refusedLine(d, false)
	r := b.refused[d.wireID()]
	r.untold = true
	b.refused[d.wireID()] = r
}

// errHeldLine refuses a line of a person's Send whose client reads no receipts codes, every line
// of claude-envoy 7.3.0 to 10.0.6 among them, while the bridge holds that Send undecided, owed or
// handed over once more, and a card of it: a refusal with no code, which that client reads as a
// failed delivery and goes on from to its next (src/legion-inbox.ts). Such a client knows no
// undecided answer, and while a line of it waits for one it writes none of its later deliveries.
var errHeldLine = errors.New("the Legion bridge holds this Send and has not decided whether Claude Code took it; this line is not handed to Claude Code, and this refusal claims no take and no write")

// refuseHeld refuses d, a line or card of a person's Send the bridge holds undecided, owed or
// handed over once more, with errHeldLine, and keeps that it did (refused). The Send keeps its
// obligation: the refusal counts toward no give-up, and evidence still decides its attempt.
func (b *bridge) refuseHeld(d delivery) {
	b.log.Printf("Envoy delivery %s, a line of Dispatch message %s, is refused: the bridge holds that Send and decides it itself", d.wireID(), d.message)
	b.refusedLine(d, false)
	d.respond(errHeldLine)
}

// answeredWithdrawn refuses d, with the words of the stop, where it is a line of a person's Send
// a stop withdrew, and answers whether it did. Such a Send is never handed to Claude Code,
// whatever line of it comes again, before a restart or after one (withdrawnSends); a line or card
// that waits on d is refused with it.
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

// noticeOf is the event id a relay's notice d names (noticeEvent) and the Dispatch message of the
// person's Send whose line under that id the bridge refused (refused), or whose card of
// claude-envoy 7.3.0 to 10.0.6 under that id the first-start rule decided or holds
// (cardMessages), and whether d is such a notice.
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

// answeredNotice answers d where it is a relay's notice of a person's Send whose line the bridge
// refused, or whose card the first-start rule decided or holds, or which the current plugin names
// in the fields after the notice's event id (noticeSend), and the bridge holds that Send withdrawn,
// still holds an attempt of it (owes), took it on a row (takeRows), still holds the card on a read
// of Dispatch's record (cardReads), or refused it because whether Claude Code took it cannot be
// told (refusedSend.untold), and answers whether it did. Such a notice never reaches Claude Code:
// an older plugin's summary is the Send's own words, which a withdrawn Send must not bring and a
// Send the bridge still delivers, or that may have run, would bring a second time, and every
// notice says that its message is not coming back, so Claude Code would read that Send again
// itself. It is answered withdrawn, which settles the relay's notice without a take
// (src/legion-inbox.ts), and no journal record is written of it. A notice of a Send the bridge
// holds nothing of goes on as any line does: the relay's word that its message was not shown.
func (b *bridge) answeredNotice(d delivery) bool {
	event, message, ok := b.noticeOf(d)
	line, of := event, "a line of Dispatch message "+message
	if !ok {
		var attempt int
		if message, attempt, ok = noticeSend(d); !ok {
			return false
		}
		// The current plugin writes a person's Send's line under the Send's message id, so the
		// bridge keeps that line's refusal under it.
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

// owes is whether the bridge holds an attempt of message (heldAttempt) it is still to decide or
// deliver, or has taken: a line of it the bridge wrote that no read decided counts, since a
// restart decides it, and one its client gave up, or one the bridge never wrote, does not.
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

// heldAttempt is the attempt of message that holds the most of a card of it, and what it holds
// (cardHoldOf). The attempts it looks at are each handover the journal holds of the message, each
// queued line of it, and the own line of it of claude-envoy 7.3.0 to 10.0.6, whose id is the
// message's and whose UUID is the message's tag (heldTag), wherever the bridge holds that UUID.
// Each is weighed with its line's take_receipts mark, which names its client (givenUpAt).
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

// answeredAsCard answers d where it is a card of claude-envoy 7.3.0 to 10.0.6 of a person's Send,
// and answers whether it did. That client records a Send's attempt as handled before the bridge
// takes it, so Envoy's redelivery of the Send's event after the bridge or the plugin restarts, or
// after the bridge refused the Send's own line, reaches the inbox as the card it renders, which
// names the Send only in its envelope (legacyCardMessage). Handed to Claude Code, it would be the
// Send a second time. Where the bridge holds an attempt of the Send (heldAttempt) the card is
// answered as a line of that attempt is instead, by its own id (serveInbox): taken once the
// attempt's take is durable; refused as that attempt's line is where no read decided it (unread)
// or its client gave it up; refused plainly where the attempt is undecided, owed, handed over once
// more or saved behind undecided input, which leaves the attempt as it is (refuseHeld), since an
// unanswered card would hold back every later delivery of that client; and otherwise no answer
// until the attempt is decided, at most its bound, which answers the card with it
// (settleWaiting). A card of a Send a stop withdrew is answered withdrawn again, and one a stop
// meant to withdraw before any read of the transcript had succeeded is decided by such a read
// (answeredTargetedCard). Past the bound of an attempt a restart's failed read left owed, any other
// card of a Send the bridge holds no attempt of waits with that attempt until a read loads the
// restored transcript (holdWithOwed), since only that read can show whether its Send ran before the
// restart. A card of a Send of which the loaded snapshot of the transcript holds a
// row of any attempt (ranAsAttempt) is answered taken: the Send reached Claude Code, whatever
// attempt of it the journal still holds after its rewrites. A card is sent only once a snapshot is
// loaded (sendable), and the send asks again (sendNext). Any other card is answered from
// Dispatch's record of its Send's withdrawal (readCardWithdrawal), where the pane names a
// Dispatch; where nothing withdrew it, the first-start rule decides it where that rule may match
// it (decidedByRestoredBody), and it is handed over as any card is otherwise.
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
	// A card that waited in the queue may count as held under its own identity (holdUnrecorded,
	// holdBehind); from now on it is held, if at all, as its Send's attempt.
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

// answeredTargetedCard answers d, a card of claude-envoy 7.3.0 to 10.0.6 of message, which a stop
// meant to withdraw (s.stopTarget) while no read of the transcript had succeeded: Claude Code may
// have run that Send before a restart. Until a read succeeds d is not answered, and waits in the
// queue as any frame does for that read (sendable). A read that finds a row of the Send
// (ranAsAttempt) or of the card answers it taken: withdrawn, it would tell the person to send
// again what already ran. One that finds none withdraws it with the stop's words, once that
// withdrawal is durable, and posts the withdrawal to Dispatch, which no stop's answer told.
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

// ranAsAttempt is whether the loaded snapshot of the transcript holds a row of an attempt of
// message: every attempt's native UUID is in the family of the message's tag (heldTag).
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

// cardHoldOf is what the attempt of uuid holds of a card of its message, s being what the journal
// holds of it where it holds a handover of it, in the order answeredFromJournal and then
// answeredNatively decide a line of that attempt; receipts is the take_receipts mark of the
// attempt's line, which names the client whose give-up count its refusals are read by.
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

// cardRead is the card of claude-envoy 7.3.0 to 10.0.6 of message, a Send the bridge holds no
// attempt of, held while Dispatch's record of that Send's withdrawal is read
// (readCardWithdrawal): each line of the card that came meanwhile, and how many reads have failed.
type cardRead struct {
	message string
	cards   []delivery
	failed  int
}

// cardReadEnd is the end of a read of Dispatch's record for the held card of wire id id, or, with
// retry, of the wait before it is read again; of is the hold it belongs to. A stop ends that hold
// (withdrawCards), and the card may wait on a read again later, a new hold, which an end of the
// earlier one does not reach: that hold has its own read under way.
type cardReadEnd struct {
	of    *cardRead
	id    string
	read  WithdrawalRead
	retry bool
}

// readCardWithdrawal holds d, a card of claude-envoy 7.3.0 to 10.0.6 of message, a Send the bridge
// holds no attempt of, unanswered and unwritten, while it reads Dispatch's own record of that Send
// (HeldReporter.Withdrawal): the withdrawal a stop's answer, or that client's refusal of a Send
// the bridge withdrew, leaves there, whatever the journal lost. Once the record is read the card
// is answered withdrawn where it shows the attempt the card's envelope names withdrawn, and
// decided as any card nothing withdrew is where it does not (answeredAsCard). While it cannot be
// read the card stays held, with no limit, and is read again at a rate that backs off on the
// bridge's clock (readBackoff): refused, the card would be lost, since that client's relay gives a
// frame up after legacyRelayAttemptsBeforeFailed refusals and then writes its notice of a Send
// that may have been withdrawn. That client writes none of its later deliveries while a line of it
// waits for an answer, so while Dispatch cannot be read every later delivery of that client waits
// behind the card. A stop never waits on the read: a stop of the turn running withdraws the card
// as a saved line (withdrawCards), on the read or, once read, in the queue, so its Send never runs.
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

// startCardRead reads Dispatch's record for c, the held card of wire id id, apart from the loop,
// which takes its end from withdrawals.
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

// cardReadEnded takes the end of a read of Dispatch's record for a held card, or of the wait
// before it is read again: a record that cannot be read holds the card on, read again rereadDelay
// later, doubling to unreadBound (30 s) and staying there, its Send reported held while no read of
// the transcript has loaded the snapshot or where the first-start rule may match it, at each failure
// and each read again (holdKeptCard), since before the snapshot loads that rule's rows are not
// known; one that shows the card's attempt withdrawn answers the card withdrawn, and keeps the
// withdrawal as a stop's is kept (recordWithdrawal); and one that does not delivers the card again
// with the Send's body that record gives.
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
		// A line of the card offered while a stop held the card (withholds) waits on it.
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

// readBackoff is how long after its failed-th failure in a row a read or post of Dispatch's is
// made again: rereadDelay, doubling to unreadBound.
func readBackoff(failed int) time.Duration {
	return min(rereadDelay<<min(failed-1, 5), unreadBound)
}

// sendAfter hands v to the loop on ch once wait has passed on clock, unless stop closes first.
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

// replyEnd is the end of a reply to Dispatch of the withdrawal of message, or, with drop, of its
// give-up at that drop (givenUpReplyEnded), or, with cannotTell, of its cannot-tell reply
// (cannotTellReplyEnded), or, with retry, of the wait before it is made again.
type replyEnd struct {
	message    string
	replied    WithdrawalReplied
	drop       string
	cannotTell bool
	retry      bool
}

// replyWithdrawals has Dispatch, for each Send that records, the opened journal, hold withdrawn,
// hear of the withdrawal where it has not (HeldReporter.WithdrawalReply). A bridge that died once
// the withdrawal was durable, before the stop's answer or the reply of claude-envoy 7.3.0 to
// 10.0.6 reached Dispatch, left the Send there accepted with no word, though no line or card of it
// is handed over again (answeredWithdrawn). A Send whose withdrawal a later released record gave
// back (withdrawnSends) is withdrawn no more, and gets none. A read or post that fails is made
// again on the clock (readBackoff); nothing waits for it.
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

// startReply makes the reply of message's withdrawal apart from the loop, which takes its end from
// replied.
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

// replyEnded takes the end of a reply of a withdrawal, or of the wait before it is made again.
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

// recheckQueue answers from the journal each queued delivery the restart has just decided.
func (b *bridge) recheckQueue() {
	b.queue = slices.DeleteFunc(b.queue, func(d delivery) bool {
		return d.line == nil && b.answeredFromJournal(&d)
	})
}
