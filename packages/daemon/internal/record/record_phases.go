package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// HandedOff is a task whose implementer recorded a handoff with no pull request that lets it move.
// Run identifies the stored run at the task's current place, open or ended, and Commit is the
// completion on that step's own phases row.
type HandedOff struct {
	Issue  Issue
	Commit string
	Run    StepRef
}

// EventMark places a Dispatch event in its issue's event log: its sequence on the issue (Seq) and
// Dispatch's time of it (At), each zero when unknown. Dispatch appends an issue's events under the
// issue's row lock, so their sequence is the order they commit in. The time is the start of the
// transaction that wrote the event, so an event can carry a time before that of an event that
// committed ahead of it: only the sequence orders two events for certain.
type EventMark struct {
	Seq int64
	At  time.Time
}

// After says whether m comes after start: by sequence when both carry one, otherwise by time when
// both carry one, strictly, so an event at start's own time is not after it. An m with no sequence
// against a start with one is ordered by their times when both carry a time: such an m comes from a
// read of a Dispatch that does not give the sequence (one older than its migration 0118, which a
// daemon deployed first, a rolling update or a Dispatch rollback can meet), even for a review whose
// row has one, so the times are what orders the two, as before Dispatch kept the sequence. That
// fallback is as blind as it was then: to two transactions that began at one instant, and to one
// that began before the other and committed after it. A start with a sequence and no time is a
// registration's read (its Since), which has no time of its own to compare with, so an m without a
// sequence is never after it. When neither is known on both sides, which comes first cannot be
// told, and m counts as after start, as it did before marks were recorded.
func (m EventMark) After(start EventMark) bool {
	switch {
	case m.Seq > 0 && start.Seq > 0:
		return m.Seq > start.Seq
	case !m.At.IsZero() && !start.At.IsZero():
		return m.At.After(start.At)
	case start.Seq > 0:
		return false
	}
	return true
}

// Same says whether m and other can mark the same event: equal sequences when both carry one,
// otherwise equal times when both carry one, otherwise true. A review that a read of Dispatch shows
// with no sequence (one Dispatch recorded before it kept the sequence, or a Dispatch that predates
// it) is still recognised by its time as the one its live event carried.
func (m EventMark) Same(other EventMark) bool {
	switch {
	case m.Seq > 0 && other.Seq > 0:
		return m.Seq == other.Seq
	case !m.At.IsZero() && !other.At.IsZero():
		return m.At.Equal(other.At)
	}
	return true
}

// Merged is m with each part it lacks taken from other. Two reads of one review (Same), one of
// which gave less of its mark, are kept as the fuller one, so a sequence the daemon once knew of a
// review is never lost to a read that did not give it.
func (m EventMark) Merged(other EventMark) EventMark {
	if m.Seq == 0 {
		m.Seq = other.Seq
	}
	if m.At.IsZero() {
		m.At = other.At
	}
	return m
}

// ID is the mark as one number for a fact's event id: the sequence, else the time in Unix
// nanoseconds, else 0.
func (m EventMark) ID() int64 {
	switch {
	case m.Seq > 0:
		return m.Seq
	case !m.At.IsZero():
		return m.At.UnixNano()
	}
	return 0
}

// ReviewRead is the head an agent reviewed and the entry of that review. Entries order reviews
// only within one issue and role; entries of different roles are not comparable.
type ReviewRead struct {
	Head  string `json:"head"`
	Entry int64  `json:"entry"`
}

// PhaseRow is the durable part of a role's work on one place of an issue's task — a step, the
// retro or the merge (StepTask, StepPlace) — or on the issue where it has no plan rows; live claim
// facts are joined for state.
type PhaseRow struct {
	Issue string
	Role  claim.Role
	Claim claim.Token
	// HandoffCommit is the commit the role's completion of its current phase reported: for the
	// planner, the implementer's implementing round, the tester and the reviewer the head their
	// handoff record names, the commit their work was done against, which they report beside that
	// record and which the implementer's plugin holds to be its pushed @- on
	// legion/<issue>@origin; and the commit retro and merging stand on.
	HandoffCommit string
	// Pass counts the moves the issue has made back to an earlier step of its task (by the task's
	// order, workflow's Walk.MovesBack), each of which runs the task's steps again from the step it
	// went back to. It tells one pass through a phase from the last, which is what the handoff
	// completion key is built on (internal/api's handoffPosition), and so it is never reset while
	// the record of the work stands: a completion at a commit an earlier pass already reported has
	// to be a fact of its own.
	Pass int
	// HandoffRecord and HandoffVersion are the Dispatch handoff record the role's completion of its
	// current phase named, for a phase with a handoff (phase.Handoff), and that record's version
	// among its phase's records: the next worker reads that version with `dispatch handoff-read
	// --version <n>`, as its task's Handoff line says. Empty and zero for a phase that writes none.
	HandoffRecord  string
	HandoffVersion int
	// Rounds is how many review rounds the issue has had while this role held it, counted on the
	// implementer's row alone (workflow's recordRound). A review that requested changes ends one,
	// and so does the fail of a step of the type review whose agent is not the owner. Nothing else
	// opens one — a tester's fail, the fail of a step of another type and a worker's backward move
	// each raise Pass. They leave this count where it stands. What review_round_cap bounds is
	// Rounds less ConflictRounds.
	Rounds int
	// ConflictRounds counts the review rounds with an open, unwithdrawn merge-forward request
	// at the current head. The cap compares Rounds - ConflictRounds with its limit.
	ConflictRounds int
	// BackwardMoves is how many times the issue moved back by each kind of move, keyed
	// "<from>-<to>" as phase.MovePairs() writes the pairs: "testing-implementing",
	// "reviewing-implementing", "merging-implementing" and the rest. It is counted on the
	// implementer's row alone, beside Pass and in the same place (workflow's recordPass), and the
	// two count the same moves to different ends: Pass rises on every move back, because a phase
	// completion's idempotency key is built from it (api's handoffPosition), while this
	// map says what kind each move was, which is what a hook reads. A move with an open,
	// unwithdrawn merge request raises Pass but counts under no pair and fires no hook.
	// The map starts empty when the migration lands and is never filled in from the past, so an
	// issue already in flight reads counts that add up to less than its Pass.
	BackwardMoves map[string]int
	// CapTold is the review_round_cap value this row last posted the cap's message and its
	// prompts for, 0 for a row that has posted none. It is what makes that telling go once for
	// each value of the cap rather than on every round after the first that reaches it: the round
	// that tells writes the cap it read here, and a later round compares the two. The architect's
	// pr-blocked notice reads no mark: it goes at every counted round at or above the cap
	// (workflow's recordRound). A new generation clears it (Store.ClearGeneration), so a tree sent
	// back to the start tells again from its own first crossing.
	CapTold int
	// StatesSerial is, on the tester's row, the check states serial of the record its completion
	// of testing named (intake.HandoffComplete.StatesSerial): the testing move decides once the
	// daemon holds every state event of the issue through it (Store.StatesFenceReached), and 0, a
	// record written while the issue had no state event, passes that fence at once. This release
	// writes a null column where the row holds no serial: every other row, and a tester's row whose
	// test record named none, which a Dispatch that publishes no check states writes, so the
	// tester's Verdict decides that move instead (workflow's decideTesting). The migration that
	// adds the column gives every row it finds a 0 there instead; the move reads the serial only on
	// a tester's row in testing. The next phase's start clears it with the rest of the handoff
	// (workflow's clearHandoff), and so does a new generation (ClearGeneration).
	StatesSerial *int64
	// Verdict is a deployment role's pass or fail, and the tester's where its row holds no
	// StatesSerial. A tester's row that holds one reads no verdict (phaseColumns), since the check
	// states decide that move.
	Verdict string
	// ReturnTo is the step of the issue's running task a completion named for the task to return
	// to (intake.HandoffComplete.ReturnTo), by its place in the task, 1 for its first, and 0 where
	// it named none. On the tester's row whose StatesSerial the check states decide by, the states
	// can arrive after the completion, so the step is kept here with it and read when the states fail
	// the step (workflow's decideTesting); a pass does not use it. A role of the deployment or of
	// the plan names it on its fail, which goes back to that step at once. Every completion with no
	// step, and every other row, holds 0. The next phase's start clears it with the rest of the
	// handoff (workflow's clearHandoff), and so does a new generation (ClearGeneration).
	ReturnTo int
	// FailedTasks is the implementation inputs a completion named as failed, by task id
	// (intake.HandoffComplete.FailedTasks), nil where it named none. On the tester's row the inputs
	// are kept here with the completion and read when the move decides: a pass passes every input of
	// the tester's attestation, and a fail fails the named inputs, or every input where it named
	// none. The next phase's start clears it with ReturnTo, and so does a new generation
	// (ClearGeneration).
	FailedTasks []string
	// Summary is what the role reported with its completion, which the architect is told when the
	// phase ends.
	Summary string
	// LastHandoff is the handoff record the role last named for a file-backed phase (a commit, on a
	// row a daemon before the records last wrote, which no record id equals). Unlike HandoffRecord
	// it survives the next phase's start, so a completion naming it again is known to carry no
	// handoff written since.
	LastHandoff string
	// Decision is the review round's decision, on the reviewer's row: the newest review the
	// reviewer's own review-App session (told from any other review-App session's by its Legion
	// footer) or an account with write access to the repository submitted for the round that carried
	// one (workflow's DecidesRound), kept until the round ends, since the reviewer's completion can
	// come after the review it posted. Nil until a review decides.
	Decision *ReviewDecision
	// ReviewedHead is the commit the daemon last recorded as read by the reviewer's own deciding
	// review of the entry that stood: the head named in the Legion footer of a review that
	// approved or requested changes, submitted as the review App from the session the claims
	// record holds for the claim the daemon starts the reviewer under (workflow's review,
	// byReviewer and reviewersClaim), in the first round as in every later one. Only the
	// reviewer's row holds it, beside the row of a role of the deployment or of the plan whose
	// step is of the type review: a deployment role's row holds the commit its step's newest run
	// read, and a plan role's row holds its agent's newest review whose commit is spelled as a
	// head (workflow's recordStepReview). A person's review does not move it, since the reviewer
	// did not read that commit; neither does another review-App session's review or a review that
	// decides nothing, and while the reviewer's claim records no session no review-App review decides
	// the round or moves it (workflow's RefusedWhileNoSession). On a plan run it is the entering
	// agent's newest head on this task, not another agent's head or a head from another task
	// (enter, stepRunRow): Reviews keeps every agent's record even when another agent enters and
	// reviews at this same place, and entry resolution copies forward the agent's own record
	// without changing the entry at which it reviewed. Unlike Decision it outlives its round:
	// no entry into a phase clears it (workflow's clearHandoff, whose list of fields does not hold
	// it), so the task of the same agent's next round names it (workflow's namingTheReviewRound).
	// Another agent can read it only as another agent's review (AnotherAgentsReview).
	// Only a review of the entry that stands moves it: the reviewer's run holds the task of an
	// entry (RunEntry.Task), and the review's footer names that entry (RunEntry.Entry,
	// intake.PullRequestReview.LegionEntry). No time is compared. A review that names no entry,
	// or another one, decides its round and leaves the commit where it stands, so the next round
	// reads from an older commit or the whole change. A new generation clears it and Reviews
	// (Store.ClearGeneration), and empties the entry's task on the runs until the next start.
	// Thus the first review of a re-admitted root, rerun child or adopted member reads the whole
	// change, and an old entry's review moves nothing, however late it is applied.
	// A carried hand-over keeps its rows, commits and history. Empty until such a review, and on
	// every row written before the column existed.
	ReviewedHead string
	// Reviews keeps the heads each explicit stored worker claim reviewed at this place, with
	// each review's original entry (ReviewRead). Treat the map as immutable: ReviewHistory and
	// RecordReview clone before a write. A new place inherits no map; entry resolution takes
	// only its entering agent's newest record on the same task and role. A legacy ReviewedHead
	// with no map stays uncredited unless stored review provenance establishes its owner and entry.
	Reviews map[claim.Token]ReviewRead
	// CompletedAt is when the workflow applied the role's completion of its current phase, zero until
	// then. The reviewer's orders the reviews its round receives against the completion (workflow's
	// reviewersAnswer and answerSkew), and is read only for a completed round (Completed). It can
	// be stale: a daemon older than migration 0026 writes a completion without it, and
	// Store.ClearGeneration resets the row without it. Behind a completion an old daemon wrote,
	// a stale time at worst makes a review read as the reviewer's answer: one extra review-stuck
	// notice.
	CompletedAt time.Time
	// Entry is the number of the phase entry the architect's row is on: the architect runs no step,
	// so its entry stays on its own row. A root architect's start of work it was not on raises it
	// by one and writes the fields below beside it, in its
	// own transaction (workflow's EnterArchitect, through StartArchitect and ResumeAwaitedRoot).
	// The claim's given entry is compared with it (workflow's resumeOwed, admit's architect stall).
	// Zero on a row no entry has been raised on: a root's architect a release before this one never
	// handed work, which the admission pass raises an entry for (admit's raiseArchitectEntry).
	//
	// A phase worker's entry is its run's (RunEntry, Run.Entry): each start of the worker's step
	// raises it one above the highest the role holds and writes it on the run alone (workflow's
	// enter), and every reader of a worker's entry reads the run of the step it means. A worker's
	// row keeps the number a release before this one raised there, which the raise and row-now
	// selection read (PhaseRowsEntry), and no write of this release changes it (Store.PutPhase).
	// The number is never reset: Store.ClearGeneration leaves it and clears the entry's task.
	Entry int64
	// EntryTask is the work of the architect's entry, the task text it is told, written beside the
	// number in the same transaction. The resume writes the text it rendered here all the same,
	// though this release never sends it for an entry that holds a wait: its one reader is a
	// rollback to the release before this change's entry, 20261125181104. The rollback block in
	// docs/kubernetes.md (contract entry 20261125181104) marks each entry that holds a wait
	// (phases.entry_verbatim), and that release sends a marked entry's task as this field holds
	// it, as it did before this release. So the write is no dead code: it goes only when that
	// rollback block goes. Empty on a row no entry has been raised on, and on one a new generation
	// reset (Store.ClearGeneration). A worker's row keeps what a release before wrote.
	EntryTask string
	// EntryAwaiting is the wait a person answered, as the resume of a root raised the architect's
	// entry on it (workflow's ResumeAwaitedRoot), and nil on every entry anything else raised. It is
	// what the resume's start was built from, and the record keeps it rather than the text that
	// start was rendered into: the text names the person's review as the gate stood at the raise,
	// and a person can approve or review again before the work is sent. So the sweep's send of the
	// entry again (workflow's SendArchitectStart) builds the resume's own start from it, which the
	// send renders from the record as it stands then (workflow.ResumeAwaitedRootTask, through the
	// daemon's rootTask), and it never sends EntryTask for such an entry.
	//
	// Every other raise of the architect's entry clears it (workflow's enter), and
	// Store.ClearGeneration resets it with the task. Nil is a task the derivation of a root
	// architect's first task wrote, or no task at all, which that send derives again from the
	// record as it stands: a kept decision is claimed by the outbox row that names it, so a text
	// composed once and sent again could name one another telling has claimed since. An entry a
	// release before this one raised by a resume holds the empty wait (store migration
	// 20261118073048_phase_entry_awaiting), since that release kept only the text, and the resume
	// renders it as a person's act on the root with no detail.
	EntryAwaiting *Awaiting
	// EntryRaisedAt is when the architect's entry was raised, read from the transition's own clock.
	// It is what tells how long the architect has been owed the work its entry names (admit's
	// architect stall). Zero on a row no entry has been raised on. A worker's entry was raised when
	// its run started (Run.StartedAt).
	EntryRaisedAt time.Time
	// StepTask and StepPlace are the step this row runs, for an issue with plan rows: the plan's
	// task (PlanTask.Task) and the step's place in it, from 1 for a step and 0 for the retro on the
	// implementer's row and for the merge on the merger's row, written by the start that raises the
	// entry (workflow's enter). With the issue and the role they are the row's key, so the run of
	// each step a role runs keeps a row of its own, the implementer's retro one beside its step's,
	// and each row's handoff, completion and decision above are the facts of its step's runs, whose
	// entry the runs hold (PhaseRowAt reads the row of a step). An issue with no plan rows keeps ""
	// and 0, one row for each role, and so does every row the release before the column wrote, and
	// the architect's, which runs no step. A new generation folds the rows of each role into its
	// row now (RoleRowNowRun) and clears both fields with the entry's task (ClearGeneration), since the
	// task ids belong to one generation's plan; a carried hand-over keeps its rows, and the step with
	// them.
	StepTask  string
	StepPlace int
}

// Completed says whether the role completed the phase of this row's run: its completion reported a
// commit or named a handoff record, both of which clearing the handoff when the role starts its
// next phase on this row (workflow's clearHandoff) and a new generation (Store.ClearGeneration)
// empty. A later step of the role starts on a row of its own, so this row keeps its step's report.
func (p PhaseRow) Completed() bool {
	return p.HandoffCommit != "" || p.HandoffRecord != ""
}

// PhaseEntry is what a batched read of many issues' architect rows answers for one of them
// (Store.ArchitectEntries): the entry the architect's row names, the moment its raise wrote and
// whether the resume of a root a person answered raised it, which are the three facts of PhaseRow a
// pass over every slot holder reads of a root's architect. RaisedAt is zero on a row no entry has
// been raised on, where Entry is zero too. A phase worker's entry is its run's (Run.Entry).
type PhaseEntry struct {
	Entry    int64
	RaisedAt time.Time
	// Resumed is whether the row carries PhaseRow.EntryAwaiting: the entry was raised by the
	// resume of a root a person answered, and its work is that answer. The sweep's reach over a
	// root's architect reads it (workflow.ArchitectAtWork): such an entry, while its claim has not
	// been given it, keeps a root the answer's own pass promoted past admitted in the reach, in
	// every phase that carries a run but awaiting_person, where the answer to the new wait raises
	// an entry of its own.
	Resumed bool
}

// EntriesDiffer is whether entry, the one a claim serves (supervise.Claim.ServingAt, which api's
// claimServes reads), and rowEntry, the one its role stands on (a phase worker's run's entry,
// RunEntry.Entry, as its reader names the run; the architect's row's, PhaseRow.Entry), are both
// set and differ. Either one 0 is nothing to compare, for the reasons
// the completion route's entry fence gives (intake.EntryFence, which the route and the workflow
// both run). That fence and the owed answer (api's owedBy, through PhaseOwed) make the one
// comparison, so the two routes read one rule.
func EntriesDiffer(entry, rowEntry int64) bool {
	return entry != 0 && rowEntry != 0 && entry != rowEntry
}

// PhaseOwed is whether a claim that works its issue's phase owes that phase's completion, from
// the facts the record holds of it: serving, the run the claim serves, and generation, the
// issue's; entry, the phase entry the claim serves (serving and entry as
// supervise.Claim.ServingAt reads them), and rowEntry, the one its role stands on (the entry of
// the role's run, RunEntry.Entry); completed, whether the row of that run's step records the role's
// completion (PhaseRow.Completed); mergeForwardHeld, whether a merge forward holds the role
// (MergeForwardHolds, which the caller reads of the issue's pull request at the phase the issue
// stands in); and merged, whether the issue stands in merging with its pull request merged
// (MergedInMerging). It answers false for a claim that serves no run or a run the issue has left,
// for one behind or above its row's entry (EntriesDiffer), for one whose completion the row
// records, for one a merge forward holds and for one whose merging its merged pull request has
// finished, and true otherwise. Whether the claim's role works the phase the issue stands in is
// its caller's to ask first.
//
// It is the one rule the daemon holds a phase worker to wherever it asks whether that worker owes
// its phase (dispatch://INFRA-2746 R1): the owed answer (api's owedBy), which tells the claim's
// session whether it owes its phase; the idle release's reminder hold (workflow's IdleRelease,
// IdleHoldReminder), which keeps a pod for a reminder only of a claim that owes its phase; and
// the backstop of a released or pause-stopped worker (internal/daemon's getsBackstop, read by
// armBackstops, projectPause.stopTx, and the paused cancel and the paused decline of a release),
// which arms no wake for a claim that owes nothing but for two kinds of claim. The other two read
// the owed answer's rule because a claim that owes nothing is reminded of nothing and mostly waits
// on nothing a backstop stands in for: the silence sweep does not nudge a role whose completion
// stands, so a hold on such a claim's reported wake would never end, and a backstop would wake it
// every backstop_minutes to do nothing where any work it gets later comes as a task or a message
// of the daemon's, which wakes the pod once it is sent. The two kinds the backstop keeps each hold
// a task of the issue's run and phase that no turn has confirmed and that nothing else would bring
// the pod back for; getsBackstop is their one statement (with internal/daemon's
// holdsUndeliveredEntryTask and holdsUndeliveredNewsTask).
func PhaseOwed(serving, generation uint64, entry, rowEntry int64, completed, mergeForwardHeld, merged bool) bool {
	return serving != 0 && serving == generation && !EntriesDiffer(entry, rowEntry) && !completed && !mergeForwardHeld && !merged
}
