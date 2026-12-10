package record

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// HandedOff is an issue whose implementer recorded its handoff, with the commit the handoff
// recorded (PhaseRow.HandoffCommit) and the task of the issue's plan whose implementer's step
// recorded it: "" for a run with no plan rows and for a plan of one task, whose implementer's row
// now is read (Store.HandedOffWithoutOpenOrMergedPullRequest).
type HandedOff struct {
	Issue  Issue
	Commit string
	Task   string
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
	// implementer's row alone (workflow's recordRound): a review that requested changes ends one,
	// and nothing else opens one — a tester's fail and a worker's backward move each raise Pass
	// and leave this count where it stands. What review_round_cap bounds is Rounds less
	// ConflictRounds.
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
	// pr-blocked notice for, 0 for a row that has posted none. It is what makes that telling go
	// once for each value of the cap rather than on every round after the first that reaches it:
	// the round that tells writes the cap it read here, and a later round compares the two.
	// A new generation clears it (Store.ClearGeneration), so a tree sent back to the start
	// tells again from its own first crossing.
	CapTold int
	Verdict string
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
	// reviewer's row holds it. A person's review does not move it, since the reviewer did not read
	// that commit; neither does another review-App session's review or a review that decides
	// nothing, and while the reviewer's claim records no session no review-App review decides the
	// round or moves it (workflow's RefusedWhileNoSession). Unlike Decision it outlives its round:
	// no entry into a phase clears it (workflow's clearHandoff, whose list of fields does not hold
	// it), so the task of the reviewer's next round names it (workflow's namingTheReviewRound) and
	// the reviewer reads the difference from it to the head. Only a review of the entry that stands
	// moves it: the row holds the task of an entry (EntryTask), and the review's footer names that
	// entry (Entry, intake.PullRequestReview.LegionEntry). No time is compared. A review that names
	// no entry, or another one, decides its round and leaves the commit where it stands, so the
	// next round reads more: from an older commit, or the whole change. A new generation clears it
	// (Store.ClearGeneration), and the clear empties the entry's task until the next start raises
	// an entry, so the first review of a re-admitted root, of a child run again and of an adopted
	// member reads the whole change, and a review of an entry before the clear moves nothing,
	// however late it is applied; a carried hand-over keeps its rows, and the commit with them.
	// Empty until such a review, and on every row the release before the column wrote.
	ReviewedHead string
	// CompletedAt is when the workflow applied the role's completion of its current phase, zero until
	// then. The reviewer's orders the reviews its round receives against the completion (workflow's
	// reviewersAnswer and answerSkew), and is read only for a completed round (Completed). It can
	// be stale: a daemon older than migration 0026 writes a completion without it, and
	// Store.ClearGeneration resets the row without it. Behind a completion an old daemon wrote,
	// a stale time at worst makes a review read as the reviewer's answer: one extra review-stuck
	// notice.
	CompletedAt time.Time
	// Entry is the number of the phase entry this role's row is on: a transition's start of the
	// phase the issue has moved into, the start of a mid-phase worker a re-admitted tree's first run
	// brings back, and a root architect's start of work it was not on raise it by one and
	// write the three fields below beside it, in their own transaction (workflow's start,
	// StartPromotedWorker, StartArchitect and ResumeAwaitedRoot). It is the finer of the
	// two numbers a completion is held to: the issue's generation is the same for every entry of
	// one run, where the entry is new at each one, which is what tells one testing phase from the
	// testing phase after a move back (intake.EntryFence). A start that hands
	// the role no work it was not already on leaves it where it stands — the send of this entry's
	// own work to a claim behind it, the held phase's retry, and every start of no entry
	// (SuperviseRequest.Entry, which lists them) — and unlike HandoffCommit it is never reset:
	// Store.ClearGeneration leaves the entry and clears the task below. Zero on a row no
	// entry has been raised on: a role the issue's phases have not reached, and every row of a
	// daemon upgraded in place that the upgrade found with no work handed out, which the
	// completion route reads as nothing to compare. The reviewer's row has a second reader: each
	// task the reviewer is given in reviewing ends naming this number (reviewround.EntryLabel),
	// its review's footer names it back, and only a review that names the number the row holds
	// moves ReviewedHead. Because the number is never reset and each entry raises it, a review
	// of an earlier entry can never name the entry that stands.
	Entry int64
	// EntryTask is the work of that entry, the task text the role is told, written beside the
	// number in the same transaction. It is what makes the work a durable fact of the record
	// rather than of the one outbox row that carried it: a claim behind the entry is sent this
	// task again, however that row ended, except where a resume raised the entry, whose work is
	// rendered again at its send from the wait it answered (EntryAwaiting). Empty on a row no
	// entry has been raised on, and on one a new generation reset (Store.ClearGeneration),
	// whose re-admitted tree's promotion writes the task again. A retry of the entry leaves it as
	// it stands and writes its own task beside it (Given).
	//
	// The resume writes the text it rendered here all the same, though this release never sends
	// it for an entry that holds a wait: its one reader is a rollback to the release before this
	// change's entry, 20261125181104. The rollback block in docs/kubernetes.md (contract entry
	// 20261125181104) marks each entry that holds a wait (phases.entry_verbatim), and that release
	// sends a marked entry's task as this field holds it, as it did before this release. So the
	// write is no dead code: it goes only when that rollback block goes.
	EntryTask string
	// EntryAwaiting is the wait a person answered, as the resume of a root raised this entry on it
	// (workflow's ResumeAwaitedRoot), and nil on every entry anything else raised. It is what the
	// resume's start was built from, and the record keeps it rather than the text that start was
	// rendered into: the text names the person's review as the gate stood at the raise, and a
	// person can approve or review again before the work is sent. So the sweep's send of the entry
	// again (workflow's SendArchitectStart) builds the resume's own start from it, which the send
	// renders from the record as it stands then (workflow.ResumeAwaitedRootTask, through the
	// daemon's rootTask), and it never sends EntryTask for such an entry.
	//
	// Every other raise clears it (workflow's enter), and Store.ClearGeneration resets it with
	// the task. Nil is a task the derivation of a root architect's first task wrote, or no task at
	// all, which that send derives again from the record as it stands: a kept decision is claimed
	// by the outbox row that names it, so a text composed once and sent again could name one
	// another telling has claimed since. A phase worker's row carries nil and nothing reads it
	// there, since the send of a phase worker's entry sends its task as written in every case
	// (workflow's SendOwedEntry). An entry a release before this one raised by a resume holds the
	// empty wait (store migration 20261118073048_phase_entry_awaiting), since that release kept
	// only the text, and the resume renders it as a person's act on the root with no detail.
	EntryAwaiting *Awaiting
	// EntryRaisedAt is when the entry was raised, read from the transition's own clock. It is
	// what tells how long a role has been owed the work its entry names, for a reader weighing a
	// difference that has stood. Zero on a row no entry has been raised on.
	EntryRaisedAt time.Time
	// EntryMovedBack is whether the start that raised that entry was a move back to an earlier
	// phase, written beside the three fields above in the same transaction from the move the
	// transition already reads for its pass (workflow's transition, start and enter). True on
	// every row a daemon upgraded in place found, a row no entry has been raised on among them:
	// no row before the column said which move raised its entry, and true refuses a behind
	// completion as the release before did (store migration
	// 20261113090512_phase_entry_moved_back.up.sql), until the role's next entry writes what its
	// own move was. A row PutPhase writes reads what it was given: false on one this release
	// inserted before raising any entry on it, and after the start of a mid-phase worker a
	// re-admitted tree's first run brings back, which moves no phase back.
	//
	// One rule of the daemon reads it and no other: the entry fence (intake.EntryFence), which
	// the completion route judges and the workflow's handoff judges again under the fact's lock. It
	// takes a completion of an earlier entry when the commit it names is the head the record holds,
	// and refuses it however the heads read when the entry standing now was raised by a move back
	// (intake.BehindEntryClause). Such an entry asks for the phase's work to be done again, which
	// is what the earlier entry's verdict must not stand in for, and the heads cannot say so: the
	// move back that sends work back at a head that did not move leaves the two heads equal. The
	// counts beside it cannot say so either — Pass rises on every move back and a phase is never
	// re-entered without one, so a fence on the count would refuse the case the fence exists to
	// take.
	EntryMovedBack bool
	// EntryFrom is the phase the start that raised that entry moved the issue from, written beside
	// the four fields above in the same transaction (workflow's start and enter): the phase a
	// transition left, awaiting_children for the return from a wait on the children, and held for
	// the release of a hold that raises one (workflow's startAtFirstStep and StartHeldRetro). It is
	// "" where no move raised the entry: the promotion's start of a mid-phase worker a re-admitted
	// tree brings back, which hands the role the phase it already stands in, and every row a
	// daemon upgraded in place found. Like the entry it is never reset: ClearGeneration leaves it
	// with the number it belongs to.
	//
	// The admission pass and the release of a hold read it (workflow's acceptedEntry, through
	// StopForChildren and retryPhase): an entry raised by a move out of retro or merging — a role's
	// move back after the daemon accepted the issue — is no start the rule on a parent's open
	// children holds, since that rule holds only the starts each from a phase before retro
	// (dispatch://INFRA-3320 R9), so the pass leaves a parent standing on such an entry where it
	// stands, and a retry restarts the held phase on it. The role's next entry, raised by a move
	// from a phase before retro, ends that.
	EntryFrom phase.Phase
	// Given is the last task a phase worker was given for an entry, with that entry and the
	// issue's generation it was given in (GivenTask); its one reader reads it through GivenFor.
	Given GivenTask
	// StepTask and StepPlace are the step this row runs, for an issue with plan rows: the plan's
	// task (PlanTask.Task) and the step's place in it, from 1 for a step and 0 for the retro on the
	// implementer's row and for the merge on the merger's row, written by the start that raises the
	// entry (workflow's enter). With the issue and the role they are the row's key, so the run of
	// each step a role runs keeps a row of its own, the implementer's retro one beside its step's,
	// and each row's handoff, completion, entry and decision above are the facts of its step's run
	// (RoleRowAt reads the row of a step). An issue with no plan rows keeps "" and 0, one row for
	// each role, and so does every row the release before the column wrote. A new generation folds
	// the rows of each role into the one PhaseRowOf picks and clears both fields with the entry's
	// task (ClearGeneration), since the task ids belong to one generation's plan; a carried
	// hand-over keeps its rows, and the step with them.
	StepTask  string
	StepPlace int
}

// GivenTask is the last task a phase worker was given for an entry, as it was composed, with that
// entry and the issue's generation it was given in (PhaseRow.Given). The raise of a phase
// worker's entry writes the work it raises the entry with (workflow's enter), and a retry of the
// entry writes its own task, which names the retry's reason (workflow's restart): the architect's
// retry of a held phase, a todo on a held root and the operator's restart each hand the role the
// entry its row already names, and leave PhaseRow.EntryTask as the entry was raised with it, or
// empty where a generation's clear emptied it. Each writes the whole value, which the columns
// entry_given_task, entry_given_entry and entry_given_generation store (Store.PutPhase). They are
// written for phase workers alone: the architect's row keeps them at their defaults, since the one
// reader holds accepting, the architect's phase, with a task of its own.
type GivenTask struct {
	// Task is that task as it was composed, before the daemon decorated its send with the
	// base-merge sentence a testing task of a parent ends with and the reviewer's two sentences of
	// its review round, which PhaseRow.EntryTask carries (workflow's enter and
	// namingTheReviewRound).
	Task string
	// Entry is the entry Task was given for. It is 0, beside an empty task, on every row a daemon
	// upgraded in place found and on every row a generation's clear reset (ClearGeneration). An
	// earlier release names none of the three columns, so an entry it raises leaves this at an
	// entry before, which GivenFor passes over.
	Entry int64
	// Generation is the issue's generation (Issue.Generation) Task was given in, and 0 where no task
	// was given, beside an empty Task. A restart of a row that stands at entry 0 gives a task for
	// entry 0 (workflow's restart), so Entry 0 is written there beside the issue's generation. An
	// earlier release's generation clear empties PhaseRow.EntryTask and leaves the given task beside
	// the entry it keeps; where that clear gives the issue a generation of its own (its rerun, its
	// adoption, its re-admission as a root), the issue's generation passes this one, and GivenFor
	// passes the task over. A member of a tree whose root such a release re-admits keeps its own
	// generation, so its given task outlives that clear (docs/kubernetes.md, the rollback of the
	// release that holds a parent's start, says what that costs).
	Generation uint64
}

// GivenFor is the task p's worker was given for the entry p stands on, in the issue's generation
// generation, as it was composed, and false where p keeps none: where its given task is empty, or
// of another entry, or of another generation. Its one reader is the admission pass's stop of a
// parent whose start is written and not delivered or whose worker is in the middle of its phase
// (workflow's entryWork, StopForChildren): the hold keeps the task, after the turn that took it
// has ended too, and the return decorates it once (dispatch://INFRA-3320 R9 and R12). So what the
// hold keeps is a fact of the record and never a reading of the task's text.
func (p PhaseRow) GivenFor(generation uint64) (string, bool) {
	if p.Given.Task == "" || p.Given.Entry != p.Entry || p.Given.Generation != generation {
		return "", false
	}
	return p.Given.Task, true
}

// Completed says whether the role completed the phase of this row's run: its completion reported a
// commit or named a handoff record, both of which clearing the handoff when the role starts its
// next phase on this row (workflow's clearHandoff) and a new generation (Store.ClearGeneration)
// empty. A later step of the role starts on a row of its own, so this row keeps its step's report.
func (p PhaseRow) Completed() bool {
	return p.HandoffCommit != "" || p.HandoffRecord != ""
}

// PhaseRole names one role of an issue in the phases record: the row a batched read of many
// issues' rows answers for it (Store.PhaseEntries) is the role's row now, the one PhaseRowOf
// picks, since the run of each step a role runs keeps a row of its own.
type PhaseRole struct {
	Issue string
	Role  claim.Role
}

// PhaseEntry is what a batched read of many issues' phases rows answers for one of them
// (Store.PhaseEntries): the entry the row names, the moment the transition raised it and whether
// the resume of a root a person answered raised it, which are the three facts of PhaseRow a pass
// over every slot holder reads, and the claim the row names with the task of the step it runs,
// which WorkerClaimOf reads. RaisedAt is zero on a row no entry has been raised on, where Entry is
// zero too.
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
	// Claim and StepTask are the row's PhaseRow.Claim and PhaseRow.StepTask.
	Claim    claim.Token
	StepTask string
}

// EntryOfRow is the PhaseEntry of row, read from the row itself: its entry, the moment that entry
// was raised, whether a resume raised it, its claim and the task of its step. Of a role's row now
// (PhaseRowOf) it is what PhaseEntries answers for that role.
func EntryOfRow(row PhaseRow) PhaseEntry {
	return PhaseEntry{Entry: row.Entry, RaisedAt: row.EntryRaisedAt, Resumed: row.EntryAwaiting != nil, Claim: row.Claim, StepTask: row.StepTask}
}

// PhaseRowOf is role's row now among rows, read with no walk: the row with the highest entry, and
// the zero row where the record holds no row of that role: a role no transition has ever handed
// work on, which stands on no entry, names no handoff and holds no claim. The phases table keys a
// row by its issue, its role and its step (PhaseRow.StepTask, StepPlace), so a role has a row for
// each step it ran and the implementer one for its retro beside them, and a step's start raises
// its entry above every row of its role: the row with the highest entry is the row of the step the
// role works now or worked last. That is the row RoleRowAt gives where the task stands while the
// role works there, and need not be after the task moves on: a move back out of the retro to a
// step of another role leaves RoleRowAt the implementer's row of its step before it, and this the
// retro's row. Rows level on one entry, which only a release before that rule wrote, are told
// apart by their step, the later first, by task and then place (rowAbove). The statements that
// pick a role's row among many issues' rows, and the fold of a new generation, state the same
// order (phaseRowNowOrder), so a change of the rule changes rowAbove and phaseRowNowOrder together.
func PhaseRowOf(rows []PhaseRow, role claim.Role) PhaseRow {
	if i := PhaseRowIndex(rows, role); i >= 0 {
		return rows[i]
	}
	return PhaseRow{}
}

// PhaseRowIndex is the index in rows of role's row now (PhaseRowOf), and -1 where rows hold no row
// of role. Of rows that stand level by rowAbove, the first is the row now.
func PhaseRowIndex(rows []PhaseRow, role claim.Role) int {
	now := -1
	for i := range rows {
		if rows[i].Role == role && (now < 0 || rowAbove(&rows[i], &rows[now])) {
			now = i
		}
	}
	return now
}

// rowAbove says whether row stands above than among one role's rows: a higher entry, or the same
// entry and a later step, by step task and then step place. It is the order phaseRowNowOrder
// states for the statements that pick a role's row now (PhaseRowOf).
func rowAbove(row, than *PhaseRow) bool {
	return cmp.Or(cmp.Compare(row.Entry, than.Entry), cmp.Compare(row.StepTask, than.StepTask), cmp.Compare(row.StepPlace, than.StepPlace)) > 0
}

// WorkerClaim is the claim of the agent that works role's step of issue now, read from the record:
// the claim role's row now names (PhaseRowOf, PhaseRow.Claim) while that row runs a step of the
// issue's plan (StepTask set), where that claim is a claim of project (claim.Token.Project). A
// step's agent can be a numbered agent of the role (`<role>-<n>`), whose own claim runs its step,
// so a role's own token does not name it: two claims of one issue can hold one role, a numbered
// agent of it beside the role's own, the one statement of that rule every other doc points here
// for. A row of another project's issue on a
// shared database names that project's claim, which this daemon does not run, so taking it would
// let a request of this daemon rewrite that claim. Every other row gives the role's own token,
// claim.NewToken(project, issue, role): an issue with no plan rows, a row a new generation cleared
// (ClearGeneration clears StepTask and keeps Claim), a row that names no claim, a row that names
// another project's claim, and a role with no row. project is the project's token, as
// claim.NewToken takes it.
// claim.NewToken takes a role the deployment defines as it takes one of Legion's six: of roles, it
// refuses only a name claim.IsRole refuses (the controller's, the sub-owner's or a name outside the
// role grammar), and WorkerClaim yields that refusal.
func WorkerClaim(project, issue string, role claim.Role, rows []PhaseRow) (claim.Token, error) {
	return WorkerClaimOfRow(project, issue, role, PhaseRowOf(rows, role))
}

// WorkerClaimOfRow is WorkerClaim read from the one row given, row, the role's row as its caller
// already holds it: row.Claim where that row runs a step of the plan (StepTask set) and names a
// claim of project (claim.Token.Project), the role's own token (claim.NewToken) otherwise.
func WorkerClaimOfRow(project, issue string, role claim.Role, row PhaseRow) (claim.Token, error) {
	if row.StepTask != "" && row.Claim != "" {
		if of, ok := row.Claim.Project(); ok && of == project {
			return row.Claim, nil
		}
	}
	return claim.NewToken(project, issue, role)
}

// StepWorkerAt is the claim of the agent that works role's step at place at of a task, on steps,
// that task's steps, where the caller's own lookup of the role's row there found row as found
// (RoleRowAt, StepRowOf): the one rule of the worker of a task's step. Where the step's own row
// stands (RowOfTheStep), and for the role's row now (RowNow: a role the task gives no place, and
// every role of a run with no plan rows), it is the claim row names, else the role's own token
// (WorkerClaimOfRow). Where the step's own row does not stand yet, whether the role's row of no
// step stands for it (RowOfNoStep: a row a new generation cleared, which keeps the claim it named,
// or a row the release before wrote) or no row does (NoRowOfTheStep), it is the claim the step's
// entry will name on its row (PlaceClaim, over the plan step StepOfPlace finds at at): a second
// agent of the role works its step, and the retro after its task's last step of the type
// implementation, on its own numbered claim; the key owner's step and the merge on the role's own
// token. So a step's worker is the same claim before its entry and after it.
func StepWorkerAt(project, issue string, role claim.Role, row PhaseRow, found RowFound, at TaskPlace, steps []PlanStep) (claim.Token, error) {
	if found == RowOfTheStep || found == RowNow {
		return WorkerClaimOfRow(project, issue, role, row)
	}
	step, planned := StepOfPlace(steps, at)
	return PlaceClaim(project, issue, role, step, planned)
}

// WorkerClaimOf is WorkerClaim over entries, a batched read of many issues' phases rows
// (Store.PhaseEntries, which answers each role's row now), for a pass over many issues that reads
// their rows in one statement.
func WorkerClaimOf(project, issue string, role claim.Role, entries map[PhaseRole]PhaseEntry) (claim.Token, error) {
	entry := entries[PhaseRole{Issue: issue, Role: role}]
	return WorkerClaimOfRow(project, issue, role, PhaseRow{Issue: issue, Role: role, Claim: entry.Claim, StepTask: entry.StepTask})
}

// PhaseReader reads an issue's phases rows (Store.Phases), what ReadWorkerClaim needs of a store.
type PhaseReader interface {
	Phases(ctx context.Context, tx pgx.Tx, issue string) ([]PhaseRow, error)
}

// ReadWorkerClaim is WorkerClaim over issue's phases rows as tx reads them: the claim of the agent
// that works role's step of issue now, read in the caller's transaction. It is the reader of that
// claim for a caller that holds no rows of its own (internal/api's workerToken), so it reads the
// rows and the rule as every other reader does.
func ReadWorkerClaim(ctx context.Context, phases PhaseReader, tx pgx.Tx, project, issue string, role claim.Role) (claim.Token, error) {
	rows, err := phases.Phases(ctx, tx, issue)
	if err != nil {
		return "", fmt.Errorf("read the phases rows of %s: %w", issue, err)
	}
	return WorkerClaim(project, issue, role, rows)
}

// EntriesDiffer is whether entry, the one a claim serves (supervise.Claim.ServingAt, which api's
// claimServes reads), and rowEntry, the one its role's phases row stands on
// (PhaseRow.Entry), are both set and differ. Either one 0 is nothing to compare, for the reasons
// the completion route's entry fence gives (intake.EntryFence, which the route and the workflow
// both run). That fence and the owed answer (api's owedBy, through PhaseOwed) make the one
// comparison, so the two routes read one rule.
func EntriesDiffer(entry, rowEntry int64) bool {
	return entry != 0 && rowEntry != 0 && entry != rowEntry
}

// PhaseOwed is whether a claim that works its issue's phase owes that phase's completion, from
// the facts the record holds of it: serving, the run the claim serves, and generation, the
// issue's; entry, the phase entry the claim serves (serving and entry as
// supervise.Claim.ServingAt reads them), and rowEntry, the one its role's phases row stands on
// (PhaseRow.Entry); completed, whether that row records the role's completion
// (PhaseRow.Completed); mergeForwardHeld, whether a merge forward holds the role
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
