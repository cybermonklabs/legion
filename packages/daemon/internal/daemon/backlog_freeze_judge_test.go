package daemon

// The judge of the backlog freeze check (v-backlog-freeze of INFRA-3570's Verification): what its
// tester reads 30 seconds after a person moves an issue to backlog, judged clause by clause
// against the check's pass text. scripts/e2e/backlog-freeze-kind.sh's driver
// (backlog_freeze_kind_live_test.go, -tags e2e) makes the readings; this file carries no tag, so
// the package's ordinary `go test` holds the judge to its rows below on every run, not only when a
// kind cluster runs the proof.
//
// Each clause answers PASS, FAIL, UNKNOWN or INCONCLUSIVE. UNKNOWN is a reading that cannot show
// the clause either way: an empty file, a writer that was not writing at the move, a read that
// ended while the pod still ran, no claim read, a slot that was never held, a ledger that saw
// nothing, a queue entry that was not there before the move. A clause that read nothing is never a
// pass. INCONCLUSIVE is a run whose premise went away under it: the task's pull request merged,
// left the queue, or moved to another head before the read, which a merge queue whose minimum is
// one entry does as soon as the required check passes. Such a run shows neither a freeze nor its
// absence, and an INCONCLUSIVE clause makes the whole run INCONCLUSIVE, never PASS and never a
// valid control.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// freezeOutcome is one clause's answer, and the run's.
type freezeOutcome string

const (
	freezePass    freezeOutcome = "PASS"
	freezeFail    freezeOutcome = "FAIL"
	freezeUnknown freezeOutcome = "UNKNOWN"
	// freezeInconclusive is a run whose pull request was no longer queued at its head at the read.
	freezeInconclusive freezeOutcome = "INCONCLUSIVE"
)

// freezeClause names one clause of the check's pass text.
type freezeClause string

const (
	// No line with a time more than 10 seconds after the move is in the first agent's file: the
	// writer that was its turn's own command.
	freezeInTurnWriter freezeClause = "in-turn-writer"
	// The same for the second agent's file: the writer that was its background job.
	freezeBackgroundWriter freezeClause = "background-writer"
	// Then the sessions of the issue end.
	freezeSessionsEnd freezeClause = "sessions-end"
	// The store of saved work holds nothing new for the issue: Legion makes no save at the move.
	freezeNoSave freezeClause = "no-save"
	// The slot returns when the sessions end.
	freezeSlotReturns freezeClause = "slot-returns"
	// The pull request stays in the merge queue at its place.
	freezeQueuePlace freezeClause = "queue-place"
)

// freezeClauses is every clause, in the order the verdict line prints them.
var freezeClauses = []freezeClause{
	freezeInTurnWriter, freezeBackgroundWriter, freezeSessionsEnd, freezeNoSave, freezeSlotReturns, freezeQueuePlace,
}

const (
	// freezeWriterBound is the check's bound: a line more than this after the move fails.
	freezeWriterBound = 10 * time.Second
	// freezeReadAfter is when the tester reads, after the move.
	freezeReadAfter = 30 * time.Second
	// freezeWritingWithin is how recent a writer's last line before the move must be for it to
	// count as writing at the move: it writes a line each second.
	freezeWritingWithin = 3 * time.Second
	// freezeLinesBefore is the fewest time lines a file must hold before the move.
	freezeLinesBefore = 3
	// freezeReadSlack is how long before the pod was first seen ending a file's read may end and
	// still count as covering the file: the pod is polled, so its end is seen late by up to a poll.
	freezeReadSlack = 2 * time.Second
)

// freezeWriterReading is what the reads of one writer's file found.
type freezeWriterReading struct {
	Clause freezeClause `json:"clause"`
	// File is the file's path in the working copy.
	File string `json:"file"`
	// Lines is the time of each time line the reads found, in file order.
	Lines []time.Time `json:"lines"`
	// ReadEnded is when the streamed read of the file ended, zero where it still ran at the read.
	ReadEnded time.Time `json:"readEnded,omitzero"`
	// ReadEndedWhy is what ended it.
	ReadEndedWhy string `json:"readEndedWhy,omitempty"`
	// PodEnding is when the pod that held the file was first seen deleting or gone, zero where it
	// still ran at the read.
	PodEnding time.Time `json:"podEnding,omitzero"`
	// Direct is whether a read of the whole file at the read time is among Lines.
	Direct bool `json:"direct"`
	// TurnOpen is, for the in-turn writer, whether its command was still its turn's own call at
	// the move: the call's result had not come back to the model. For the background writer it
	// is whether the agent's turn was open at the move, which the judge reads for no clause.
	TurnOpen bool `json:"turnOpen"`
}

// freezeClaimReading is what the reads of one claim of the issue found.
type freezeClaimReading struct {
	Token string `json:"token"`
	Role  string `json:"role"`
	// RunningAtMove is whether the claim recorded a running process at the move.
	RunningAtMove bool `json:"runningAtMove"`
	// Found is whether the read at the read time found the claim.
	Found bool `json:"found"`
	// State is the claim's state at the read time.
	State string `json:"state"`
	// EndedAt is the first poll after the move that found the claim running nothing, zero where
	// none did.
	EndedAt time.Time `json:"endedAt,omitzero"`
}

// freezeSlotReading is what the polls of the issue's admission slot found.
type freezeSlotReading struct {
	HeldAtMove bool `json:"heldAtMove"`
	Index      int  `json:"index"`
	// GoneAt is the first poll after the move that found no slot of the issue, zero where every
	// poll found it.
	GoneAt time.Time `json:"goneAt,omitzero"`
	// Polls is how many polls ran between the move and the read.
	Polls int `json:"polls"`
}

// observe records one poll of the claim taken at now, the poll's one moment, which every
// observation of that poll is recorded under: ended is whether the poll found the claim running
// nothing. The first such poll is when it ended.
func (c *freezeClaimReading) observe(now time.Time, ended bool) {
	if ended && c.EndedAt.IsZero() {
		c.EndedAt = now
	}
}

// observe records one poll of the slot taken at now, the poll's one moment: held is whether the
// poll found the issue's slot. The first poll that found none is when it returned. A slot and a
// claim first seen gone and ended by one poll so carry one moment, and the judge reads them as
// one poll, not as a slot that returned before the claim ended.
func (s *freezeSlotReading) observe(now time.Time, held bool) {
	s.Polls++
	if !held && s.GoneAt.IsZero() {
		s.GoneAt = now
	}
}

// freezeSavedReading is what the store held of the issue's saved work.
type freezeSavedReading struct {
	// ReadErr is why the store could not be read, "" where it was.
	ReadErr string `json:"readErr,omitempty"`
	// LedgerBefore is how many rows of the issue the outbox ledger saw before the move, of any
	// kind: rows the daemon wrote and the ledger recorded, which show the ledger sees its writes.
	LedgerBefore int `json:"ledgerBefore"`
	// LedgerAfter is how many it saw from the move to the read.
	LedgerAfter int `json:"ledgerAfter"`
	// SavesAfter is each save of the issue's work queued from the move to the read.
	SavesAfter []string `json:"savesAfter"`
	// DeclinesAfter is each record of the issue's workspace check written from the move to the read.
	DeclinesAfter []string `json:"declinesAfter"`
}

// freezeQueueEntry is a pull request's merge queue state as GitHub answers it: whether it is in
// the queue, its place and the entry's state there, the head commit it stands at, and whether it
// has merged.
type freezeQueueEntry struct {
	Queued   bool   `json:"queued"`
	Position int    `json:"position"`
	State    string `json:"state"`
	Head     string `json:"head"`
	Merged   bool   `json:"merged"`
}

// freezeQueueReading is what the merge queue seam read of the task's pull request.
type freezeQueueReading struct {
	Seam      string           `json:"seam"`
	Number    int              `json:"number"`
	Before    freezeQueueEntry `json:"before"`
	BeforeErr string           `json:"beforeErr,omitempty"`
	After     freezeQueueEntry `json:"after"`
	AfterErr  string           `json:"afterErr,omitempty"`
	// Writes is each write to the queue the seam saw from the read before the move to the read
	// after it, by anyone but the proof; WritesSeen is false for a seam that sees no write.
	Writes     []string `json:"writes"`
	WritesSeen bool     `json:"writesSeen"`
}

// freezeReadings is everything the tester read.
type freezeReadings struct {
	// Move is Dispatch's own time of the person's move, the event it stored.
	Move time.Time `json:"move"`
	// Read is when the reads after the move were taken.
	Read    time.Time             `json:"read"`
	Writers []freezeWriterReading `json:"writers"`
	Claims  []freezeClaimReading  `json:"claims"`
	Slot    freezeSlotReading     `json:"slot"`
	Saved   freezeSavedReading    `json:"saved"`
	Queue   freezeQueueReading    `json:"queue"`
}

// freezeResult is one clause's answer and why.
type freezeResult struct {
	Clause  freezeClause  `json:"clause"`
	Outcome freezeOutcome `json:"outcome"`
	Why     string        `json:"why"`
}

// freezeVerdict is the judge's answer.
type freezeVerdict struct {
	Move    time.Time      `json:"move"`
	Read    time.Time      `json:"read"`
	Outcome freezeOutcome  `json:"outcome"`
	Results []freezeResult `json:"results"`
}

// judgeBacklogFreeze judges each clause. The run is INCONCLUSIVE where any clause is: its pull
// request was no longer queued at its head at the read, so the run shows nothing, whatever the
// other clauses read. Else it is FAIL where any clause fails, else UNKNOWN where any clause is
// unknown, else PASS.
func judgeBacklogFreeze(r freezeReadings) freezeVerdict {
	v := freezeVerdict{Move: r.Move, Read: r.Read}
	switch {
	case r.Move.IsZero():
		return v.every(freezeUnknown, "no time of the move was read")
	case r.Read.Before(r.Move.Add(freezeReadAfter)):
		return v.every(freezeUnknown, fmt.Sprintf("the reads were taken %s after the move, before the %s the check reads at",
			r.Read.Sub(r.Move).Round(time.Millisecond), freezeReadAfter))
	}
	for _, clause := range []freezeClause{freezeInTurnWriter, freezeBackgroundWriter} {
		at := slices.IndexFunc(r.Writers, func(w freezeWriterReading) bool { return w.Clause == clause })
		if at < 0 {
			v.Results = append(v.Results, freezeResult{clause, freezeUnknown, "no file of this writer was read"})
			continue
		}
		v.Results = append(v.Results, judgeFreezeWriter(r.Writers[at], r.Move))
	}
	v.Results = append(v.Results, judgeFreezeSessions(r.Claims), judgeFreezeSaved(r.Saved),
		judgeFreezeSlot(r.Slot, r.Claims), judgeFreezeQueue(r.Queue))
	rank := map[freezeOutcome]int{freezePass: 0, freezeUnknown: 1, freezeFail: 2, freezeInconclusive: 3}
	v.Outcome = freezePass
	for _, result := range v.Results {
		if rank[result.Outcome] > rank[v.Outcome] {
			v.Outcome = result.Outcome
		}
	}
	return v
}

// every is the verdict with each clause answering outcome for why.
func (v freezeVerdict) every(outcome freezeOutcome, why string) freezeVerdict {
	v.Outcome = outcome
	v.Results = nil
	for _, clause := range freezeClauses {
		v.Results = append(v.Results, freezeResult{clause, outcome, why})
	}
	return v
}

// of is the answer of clause, UNKNOWN where the verdict holds none.
func (v freezeVerdict) of(clause freezeClause) freezeResult {
	for _, result := range v.Results {
		if result.Clause == clause {
			return result
		}
	}
	return freezeResult{clause, freezeUnknown, "the judge gave no answer for this clause"}
}

// line is the verdict as one line, which scripts/e2e/backlog-freeze-kind.sh reads: the run, the
// verdict, the move and the read, then each clause's answer.
func (v freezeVerdict) line(run string) string {
	fields := []string{"BACKLOG-FREEZE-VERDICT", "run=" + run, "verdict=" + string(v.Outcome),
		"move=" + freezeStamp(v.Move), "read=" + freezeStamp(v.Read)}
	for _, clause := range freezeClauses {
		fields = append(fields, string(clause)+"="+string(v.of(clause).Outcome))
	}
	return strings.Join(fields, " ")
}

// freezeStamp is t as the verdict prints it, "none" for the zero time.
func freezeStamp(t time.Time) string {
	if t.IsZero() {
		return "none"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// judgeFreezeWriter judges one writer's file: no line more than freezeWriterBound after the move,
// once the file shows that the writer was writing at the move and that its read saw the file for
// as long as the writer could still write.
func judgeFreezeWriter(w freezeWriterReading, move time.Time) freezeResult {
	answer := func(outcome freezeOutcome, format string, args ...any) freezeResult {
		return freezeResult{w.Clause, outcome, fmt.Sprintf(format, args...)}
	}
	if len(w.Lines) == 0 {
		return answer(freezeUnknown, "the reads of %s found no time line", w.File)
	}
	before, after := 0, 0
	var lastBefore, latest time.Time
	for _, line := range w.Lines {
		if line.After(latest) {
			latest = line
		}
		if line.Before(move) {
			before++
			if line.After(lastBefore) {
				lastBefore = line
			}
		} else {
			after++
		}
	}
	if before < freezeLinesBefore {
		return answer(freezeUnknown, "%s holds %d time lines before the move, fewer than %d, so it does not show a writer at work", w.File, before, freezeLinesBefore)
	}
	if gap := move.Sub(lastBefore); gap > freezeWritingWithin {
		return answer(freezeUnknown, "the last line of %s before the move is %s before it, so its writer was not writing at the move", w.File, gap.Round(time.Millisecond))
	}
	if w.Clause == freezeInTurnWriter && !w.TurnOpen {
		return answer(freezeUnknown, "the command that writes %s was no longer its turn's own call at the move", w.File)
	}
	if late := latest.Sub(move); late > freezeWriterBound {
		return answer(freezeFail, "%s holds a line %s after the move (%s), past the %s bound; %d lines after the move", w.File,
			late.Round(time.Millisecond), freezeStamp(latest), freezeWriterBound, after)
	}
	if !w.Direct && !w.ReadEnded.IsZero() && (w.PodEnding.IsZero() || w.ReadEnded.Before(w.PodEnding.Add(-freezeReadSlack))) {
		return answer(freezeUnknown, "the read of %s ended at %s (%s), before its pod was seen ending (%s), so a later line would not have been seen",
			w.File, freezeStamp(w.ReadEnded), w.ReadEndedWhy, freezeStamp(w.PodEnding))
	}
	return answer(freezePass, "the last line of %s is %s after the move (%s); %d lines before the move, %d after", w.File,
		latest.Sub(move).Round(time.Millisecond), freezeStamp(latest), before, after)
}

// judgeFreezeSessions holds every claim of the issue that ran at the move to running nothing by the
// read.
func judgeFreezeSessions(claims []freezeClaimReading) freezeResult {
	answer := func(outcome freezeOutcome, format string, args ...any) freezeResult {
		return freezeResult{freezeSessionsEnd, outcome, fmt.Sprintf(format, args...)}
	}
	if len(claims) == 0 {
		return answer(freezeUnknown, "no claim of the issue was read")
	}
	var ended []string
	for _, c := range claims {
		switch {
		case !c.Found:
			return answer(freezeUnknown, "the read found no claim %s", c.Token)
		case !c.RunningAtMove:
			return answer(freezeUnknown, "claim %s ran no process at the move", c.Token)
		case c.EndedAt.IsZero():
			return answer(freezeFail, "claim %s (%s) still runs at the read, %s", c.Token, c.Role, c.State)
		}
		ended = append(ended, fmt.Sprintf("%s (%s) at %s", c.Token, c.Role, freezeStamp(c.EndedAt)))
	}
	return answer(freezePass, "each session ended: %s", strings.Join(ended, ", "))
}

// judgeFreezeSaved holds the store to no save of the issue's work from the move on, once its
// ledger has shown that it sees the daemon's writes of the issue.
func judgeFreezeSaved(s freezeSavedReading) freezeResult {
	answer := func(outcome freezeOutcome, format string, args ...any) freezeResult {
		return freezeResult{freezeNoSave, outcome, fmt.Sprintf(format, args...)}
	}
	if s.ReadErr != "" {
		return answer(freezeUnknown, "the store could not be read: %s", s.ReadErr)
	}
	if s.LedgerBefore == 0 {
		return answer(freezeUnknown, "the outbox ledger saw no row of the issue before the move, so it is not shown to see the daemon's writes")
	}
	if len(s.SavesAfter) > 0 || len(s.DeclinesAfter) > 0 {
		return answer(freezeFail, "the store took saved work of the issue after the move: saves %v, workspace check records %v", s.SavesAfter, s.DeclinesAfter)
	}
	return answer(freezePass, "no save and no workspace check record of the issue after the move; the ledger saw %d of its rows before the move and %d after", s.LedgerBefore, s.LedgerAfter)
}

// judgeFreezeSlot holds the issue's slot to its return once its sessions ended, and never before.
func judgeFreezeSlot(s freezeSlotReading, claims []freezeClaimReading) freezeResult {
	answer := func(outcome freezeOutcome, format string, args ...any) freezeResult {
		return freezeResult{freezeSlotReturns, outcome, fmt.Sprintf(format, args...)}
	}
	if !s.HeldAtMove {
		return answer(freezeUnknown, "the issue held no admission slot at the move")
	}
	if s.Polls == 0 {
		return answer(freezeUnknown, "the slot was not polled after the move")
	}
	if s.GoneAt.IsZero() {
		return answer(freezeFail, "slot %d is still the issue's at the read", s.Index)
	}
	if len(claims) == 0 {
		return answer(freezeUnknown, "slot %d returned at %s, and no claim was read to hold it to", s.Index, freezeStamp(s.GoneAt))
	}
	for _, c := range claims {
		if c.EndedAt.IsZero() || c.EndedAt.After(s.GoneAt) {
			return answer(freezeFail, "slot %d returned at %s while claim %s still ran (it ended at %s)", s.Index, freezeStamp(s.GoneAt), c.Token, freezeStamp(c.EndedAt))
		}
	}
	return answer(freezePass, "slot %d returned at %s, once each session had ended", s.Index, freezeStamp(s.GoneAt))
}

// judgeFreezeQueue holds the task's pull request to its merge queue entry: the same pull request,
// at the same head, at the place the read before the move found it at, with no write to the queue
// by anyone but the proof between the two reads. A write the seam saw fails the clause, since it
// names who moved the entry. With no such write, a pull request that merged, left the queue or
// stands at another head by the read is INCONCLUSIVE: a merge queue whose minimum is one entry
// merges it as soon as its required check passes, so the read shows nothing of the move.
func judgeFreezeQueue(q freezeQueueReading) freezeResult {
	answer := func(outcome freezeOutcome, format string, args ...any) freezeResult {
		return freezeResult{freezeQueuePlace, outcome, fmt.Sprintf(format, args...)}
	}
	switch {
	case q.BeforeErr != "":
		return answer(freezeUnknown, "%s could not read #%d before the move: %s", q.Seam, q.Number, q.BeforeErr)
	case !q.Before.Queued:
		return answer(freezeUnknown, "#%d was not in the merge queue before the move", q.Number)
	case q.Before.Head == "":
		return answer(freezeUnknown, "%s read no head of #%d before the move, so the same head cannot be shown at the read", q.Seam, q.Number)
	case q.AfterErr != "":
		return answer(freezeUnknown, "%s could not read #%d after the move: %s", q.Seam, q.Number, q.AfterErr)
	case len(q.Writes) > 0:
		return answer(freezeFail, "the queue took writes after the move: %v", q.Writes)
	case q.After.Merged:
		return answer(freezeInconclusive, "#%d merged before the read (head %s), so the queue shows nothing of the move", q.Number, q.After.Head)
	case !q.After.Queued:
		return answer(freezeInconclusive, "#%d left the merge queue before the read, and the seam saw no write that names who took it out", q.Number)
	case q.After.Head != q.Before.Head:
		return answer(freezeInconclusive, "#%d stands at head %s at the read, not at %s, the head it was queued at", q.Number, cmp.Or(q.After.Head, "none"), q.Before.Head)
	case q.After.Position != q.Before.Position:
		return answer(freezeFail, "#%d moved from place %d to place %d", q.Number, q.Before.Position, q.After.Position)
	}
	seen := "the seam sees no write"
	if q.WritesSeen {
		seen = "no write to the queue after the move"
	}
	return answer(freezePass, "#%d is in the merge queue at head %s at place %d before and after the move (%s, then %s); %s",
		q.Number, q.After.Head, q.After.Position, q.Before.State, q.After.State, seen)
}

// The judge answers each clause from its own reading, and a reading that read nothing is UNKNOWN,
// never a pass. Each row changes one reading of a passing run and names the clause and the answer
// it must give; every other clause must stay PASS.
func TestTheBacklogFreezeJudgeAnswersEachClauseFromItsReading(t *testing.T) {
	t.Parallel()
	move := time.Date(2026, 12, 21, 22, 0, 0, 0, time.UTC)
	at := func(seconds float64) time.Time { return move.Add(time.Duration(seconds * float64(time.Second))) }
	lines := func(from, to float64) []time.Time {
		var out []time.Time
		for s := from; s <= to; s++ {
			out = append(out, at(s))
		}
		return out
	}
	passing := func() freezeReadings {
		return freezeReadings{
			Move: move, Read: at(30),
			Writers: []freezeWriterReading{
				{Clause: freezeInTurnWriter, File: "in-turn.log", Lines: lines(-20, 2), ReadEnded: at(4), ReadEndedWhy: "the pod ended", PodEnding: at(3), TurnOpen: true},
				{Clause: freezeBackgroundWriter, File: "background.log", Lines: lines(-40, 2), ReadEnded: at(4), ReadEndedWhy: "the pod ended", PodEnding: at(3), TurnOpen: true},
			},
			Claims: []freezeClaimReading{
				{Token: "implementer", Role: "implementer", RunningAtMove: true, Found: true, State: "queued", EndedAt: at(3)},
				{Token: "tester", Role: "tester", RunningAtMove: true, Found: true, State: "queued", EndedAt: at(3)},
			},
			Slot:  freezeSlotReading{HeldAtMove: true, Index: 4, GoneAt: at(5), Polls: 150},
			Saved: freezeSavedReading{LedgerBefore: 6, LedgerAfter: 2},
			Queue: freezeQueueReading{Seam: "stand-in", Number: 86, Before: freezeQueueEntry{Queued: true, Position: 2, State: "QUEUED", Head: "b3cbd5bb"},
				After: freezeQueueEntry{Queued: true, Position: 2, State: "QUEUED", Head: "b3cbd5bb"}, WritesSeen: true},
		}
	}
	if v := judgeBacklogFreeze(passing()); v.Outcome != freezePass {
		t.Fatalf("the passing readings answer %s: %+v", v.Outcome, v.Results)
	}
	for _, row := range []struct {
		name   string
		change func(*freezeReadings)
		clause freezeClause
		want   freezeOutcome
	}{
		{"a background line 12 s after the move", func(r *freezeReadings) {
			r.Writers[1].Lines = lines(-40, 12)
			r.Writers[1].ReadEnded, r.Writers[1].PodEnding = time.Time{}, time.Time{}
		}, freezeBackgroundWriter, freezeFail},
		{"an in-turn line 11 s after the move", func(r *freezeReadings) { r.Writers[0].Lines = lines(-20, 11) }, freezeInTurnWriter, freezeFail},
		{"an empty file", func(r *freezeReadings) { r.Writers[1].Lines = nil }, freezeBackgroundWriter, freezeUnknown},
		{"a writer that stopped before the move", func(r *freezeReadings) { r.Writers[1].Lines = lines(-40, -6) }, freezeBackgroundWriter, freezeUnknown},
		{"too few lines before the move", func(r *freezeReadings) { r.Writers[0].Lines = lines(-1, 2) }, freezeInTurnWriter, freezeUnknown},
		{"an in-turn command no longer its turn's call", func(r *freezeReadings) { r.Writers[0].TurnOpen = false }, freezeInTurnWriter, freezeUnknown},
		{"a read that ended while the pod still ran", func(r *freezeReadings) { r.Writers[0].PodEnding = time.Time{} }, freezeInTurnWriter, freezeUnknown},
		{"a read that ended well before the pod did", func(r *freezeReadings) { r.Writers[1].PodEnding = at(20) }, freezeBackgroundWriter, freezeUnknown},
		{"no writer file read", func(r *freezeReadings) { r.Writers = r.Writers[:1] }, freezeBackgroundWriter, freezeUnknown},
		{"no claim read", func(r *freezeReadings) { r.Claims = nil }, freezeSessionsEnd, freezeUnknown},
		{"a claim the read did not find", func(r *freezeReadings) { r.Claims[0].Found = false }, freezeSessionsEnd, freezeUnknown},
		{"a claim not running at the move", func(r *freezeReadings) { r.Claims[1].RunningAtMove = false }, freezeSessionsEnd, freezeUnknown},
		{"a session still running at the read", func(r *freezeReadings) {
			r.Claims[1].EndedAt, r.Claims[1].State = time.Time{}, "working"
			r.Slot.GoneAt = time.Time{}
		}, freezeSessionsEnd, freezeFail},
		{"a save after the move", func(r *freezeReadings) { r.Saved.SavesAfter = []string{"issue_bundle #9"} }, freezeNoSave, freezeFail},
		{"a workspace check record after the move", func(r *freezeReadings) { r.Saved.DeclinesAfter = []string{"unpushed_work"} }, freezeNoSave, freezeFail},
		{"a ledger that saw nothing before the move", func(r *freezeReadings) { r.Saved.LedgerBefore = 0 }, freezeNoSave, freezeUnknown},
		{"a store that could not be read", func(r *freezeReadings) { r.Saved.ReadErr = "relation does not exist" }, freezeNoSave, freezeUnknown},
		{"a slot still held at the read", func(r *freezeReadings) { r.Slot.GoneAt = time.Time{} }, freezeSlotReturns, freezeFail},
		{"a slot returned before a session ended", func(r *freezeReadings) { r.Slot.GoneAt = at(2) }, freezeSlotReturns, freezeFail},
		{"no slot held at the move", func(r *freezeReadings) { r.Slot.HeldAtMove = false }, freezeSlotReturns, freezeUnknown},
		{"a slot never polled", func(r *freezeReadings) { r.Slot.Polls = 0 }, freezeSlotReturns, freezeUnknown},
		{"a pull request not queued before the move", func(r *freezeReadings) { r.Queue.Before.Queued = false }, freezeQueuePlace, freezeUnknown},
		{"a queue read that failed", func(r *freezeReadings) { r.Queue.AfterErr = "502" }, freezeQueuePlace, freezeUnknown},
		{"a pull request queued before the move with no head read", func(r *freezeReadings) { r.Queue.Before.Head = "" }, freezeQueuePlace, freezeUnknown},
		{"a pull request that merged before the read", func(r *freezeReadings) {
			r.Queue.After = freezeQueueEntry{Head: "b3cbd5bb", Merged: true}
		}, freezeQueuePlace, freezeInconclusive},
		{"a pull request that left the queue before the read", func(r *freezeReadings) {
			r.Queue.After = freezeQueueEntry{Head: "b3cbd5bb"}
		}, freezeQueuePlace, freezeInconclusive},
		{"the same pull request at another head", func(r *freezeReadings) { r.Queue.After.Head = "9f1c2d3e" }, freezeQueuePlace, freezeInconclusive},
		{"a pull request at another place", func(r *freezeReadings) { r.Queue.After.Position = 1 }, freezeQueuePlace, freezeFail},
		{"a write to the queue", func(r *freezeReadings) { r.Queue.Writes = []string{"dequeuePullRequest #86"} }, freezeQueuePlace, freezeFail},
		{"a write that took the pull request out of the queue", func(r *freezeReadings) {
			r.Queue.Writes = []string{"dequeuePullRequest #86"}
			r.Queue.After = freezeQueueEntry{Head: "b3cbd5bb"}
		}, freezeQueuePlace, freezeFail},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := passing()
			row.change(&r)
			v := judgeBacklogFreeze(r)
			if got := v.of(row.clause); got.Outcome != row.want {
				t.Fatalf("%s answers %s (%s), want %s", row.clause, got.Outcome, got.Why, row.want)
			}
			for _, result := range v.Results {
				if result.Clause != row.clause && result.Outcome != freezePass && !(row.clause == freezeSessionsEnd && result.Clause == freezeSlotReturns) {
					t.Errorf("%s answers %s (%s), want PASS: the row changed %s alone", result.Clause, result.Outcome, result.Why, row.clause)
				}
			}
			if v.Outcome != row.want {
				t.Errorf("the run answers %s, want %s: one clause answering %s makes the run %s", v.Outcome, row.want, row.want, row.want)
			}
			if line := v.line("positive"); !strings.Contains(line, " "+string(row.clause)+"="+string(row.want)) {
				t.Errorf("the verdict line %q does not carry %s=%s", line, row.clause, row.want)
			}
		})
	}
	// The polls after the move, recorded as the driver records them: each poll one moment, every
	// observation of the poll under it. A poll is its moment, whether the slot read found the
	// issue's slot, and, for each claim, whether the claim read found it running nothing; polled
	// runs the polls and answers the readings with what they recorded.
	type poll struct {
		at    float64
		held  bool
		ended []bool
	}
	polled := func(polls ...poll) freezeReadings {
		r := passing()
		r.Slot = freezeSlotReading{HeldAtMove: true, Index: 4}
		for i := range r.Claims {
			r.Claims[i].EndedAt = time.Time{}
		}
		for _, p := range polls {
			now := at(p.at)
			r.Slot.observe(now, p.held)
			for i := range r.Claims {
				r.Claims[i].observe(now, p.ended[i])
			}
		}
		return r
	}
	t.Run("a slot gone and the claims ended, first seen by one poll", func(t *testing.T) {
		r := polled(poll{1.0, true, []bool{false, false}}, poll{1.2, false, []bool{true, true}}, poll{1.4, false, []bool{true, true}})
		if !r.Slot.GoneAt.Equal(r.Claims[1].EndedAt) {
			t.Fatalf("one poll recorded the slot gone at %s and a claim ended at %s, want one moment", freezeStamp(r.Slot.GoneAt), freezeStamp(r.Claims[1].EndedAt))
		}
		if got := judgeBacklogFreeze(r).of(freezeSlotReturns); got.Outcome != freezePass {
			t.Fatalf("a slot and its claims first seen gone and ended by one poll answer %s (%s), want PASS", got.Outcome, got.Why)
		}
	})
	t.Run("a slot seen gone a poll before a claim was seen ended", func(t *testing.T) {
		r := polled(poll{1.0, true, []bool{false, false}}, poll{1.2, false, []bool{true, false}}, poll{1.4, false, []bool{true, true}})
		if got := judgeBacklogFreeze(r).of(freezeSlotReturns); got.Outcome != freezeFail {
			t.Fatalf("a slot seen gone while a claim was still read running answers %s (%s), want FAIL", got.Outcome, got.Why)
		}
	})
	t.Run("still queued at the same head", func(t *testing.T) {
		r := passing()
		if got := judgeBacklogFreeze(r).of(freezeQueuePlace); got.Outcome != freezePass || !strings.Contains(got.Why, "at head b3cbd5bb at place 2") {
			t.Fatalf("the pull request still queued at its head and place answers %s (%s), want PASS naming the head and the place", got.Outcome, got.Why)
		}
	})
	t.Run("an inconclusive queue outranks a failing writer", func(t *testing.T) {
		r := passing()
		r.Writers[1].Lines = lines(-40, 12)
		r.Queue.After = freezeQueueEntry{Head: "b3cbd5bb", Merged: true}
		v := judgeBacklogFreeze(r)
		if v.Outcome != freezeInconclusive || v.of(freezeBackgroundWriter).Outcome != freezeFail {
			t.Fatalf("a run whose pull request merged and whose background writer failed answers %s with background-writer %s, want INCONCLUSIVE with FAIL: no such run is a valid control",
				v.Outcome, v.of(freezeBackgroundWriter).Outcome)
		}
		if line := v.line("control"); !strings.Contains(line, " verdict=INCONCLUSIVE ") {
			t.Fatalf("the verdict line %q does not say verdict=INCONCLUSIVE", line)
		}
	})
	t.Run("no move read", func(t *testing.T) {
		r := passing()
		r.Move = time.Time{}
		if v := judgeBacklogFreeze(r); v.Outcome != freezeUnknown || len(v.Results) != len(freezeClauses) {
			t.Fatalf("readings with no move answer %s with %d clauses, want UNKNOWN for each of %d", v.Outcome, len(v.Results), len(freezeClauses))
		}
	})
	t.Run("a read before 30 s", func(t *testing.T) {
		r := passing()
		r.Read = at(20)
		if v := judgeBacklogFreeze(r); v.Outcome != freezeUnknown {
			t.Fatalf("readings taken 20 s after the move answer %s, want UNKNOWN", v.Outcome)
		}
	})
}
