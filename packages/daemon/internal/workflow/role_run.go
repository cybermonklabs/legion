package workflow

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// StopActs is whether a queued stop, row id, still acts on its claim when the outbox runs it, with
// lastStart the newest start the outbox ran against the claim (its last_start_row), and root the
// issue's tree root as recorded, read only for a tree close. The outbox asks it of every session
// end and issue close of the issue's own tree, of every step stop, and of a tree close whose tree holds
// no cleanup reservation. StartFor asks it of every queued stop, so all read one rule. The other
// executor fences are listed on record.SuperviseRequest.Generation. A reserved cleanup close still
// ends its claim's session and drives the cleanup however stale its generation (reservedTreeClose). A tree
// close acts while its tree lingers at the root generation it names (record.Issue.LingersAt): never
// once re-admission has moved the root on. A session end — an issue's close, a child's leave, or a
// re-entered child's interrupted run — a step stop — the process of the step a stopped task ran
// (stopTask) — and an issue close — a child's leave as done — act unless a newer start has already
// run: that start replaced the run the stop was written for, so acting would stop the run it began
// and retire the task with it, whatever the retry timing was. A row with no id is not older than
// anything: the store gives every row one, and an unknown id must not silently drop a stop. Any
// other operation is not a stop.
func StopActs(id int64, stop record.SuperviseRequest, lastStart int64, root *record.Issue) bool {
	switch stop.Op {
	case "tree_close":
		return root != nil && root.LingersAt(stop.Linger)
	case "end_session", "step_stop", "issue_close":
		return id <= 0 || id >= lastStart
	default:
		return false
	}
}

// actingStop is the newest queued stop of run that will still act when the outbox runs it
// (StopActs), by row id, and 0 when no queued stop will. root is the issue's tree root as
// recorded, which StopActs reads for a tree close, and the last start the outbox ran against the
// claim (record.RoleClaim.LastStartRow, 0 for a role the daemon holds no claim row of) is what
// every other stop is weighed against.
//
// Such a stop undoes every start older than it, and it may run before them, so every rule that
// reads it counts only a queued start newer than it: StartFor, asking what a re-admitted tree's
// promotion must start, OwedEntry, asking whether a role is owed its entry's work,
// unpromptedPhaseWorker, asking whether nothing will prompt a live claim, ArchitectRelaunchOf,
// asking whether a start is a root architect's next move, and catch_up.go's queuedRowCovers,
// asking whether a queued row covers a ready claim. One body is what keeps them from reading the
// same rows differently.
func actingStop(run record.RoleRun, root record.Issue) int64 {
	lastStart := lastStartRow(run)
	var stop int64
	for _, queued := range run.Queued {
		if StopActs(queued.ID, queued.Request, lastStart, &root) {
			stop = max(stop, queued.ID)
		}
	}
	return stop
}

// lastStartRow is the newest start the outbox ran against run's claim, 0 when run has no claim.
func lastStartRow(run record.RoleRun) int64 {
	if run.Claim == nil {
		return 0
	}
	return run.Claim.LastStartRow
}

// StartFor is whether a re-admitted tree's promotion starts the role of a mid-phase child, from
// run, one claim's run (record.RoleRun): the claim with the key's token and the queued supervise
// rows of that claim on the child, the role and generation (rows that name it, or name none where
// it is the role's own claim), with the child in phase current and root its re-admitted tree root.
// It does not when the role is already started for this run: the newest of its operations that will
// still act is a start. A stop that still acts (actingStop) undoes any older start, which may run
// first, so past one only a newer queued start for current counts. With none, a queued start for
// current counts, and so does a claim of root's tree that may have a process: a live one. No start
// acts while the tree lingers, and the tree's close queues a session end for every claim, so such a
// claim was started since the tree ran again. A claim still in another tree was not: a carried
// child's role whose turn in its old tree has not ended is live there, and promotion starts it, a
// start that waits until the claim has stopped in that tree (the outbox's stopElsewhere) and then
// resumes it in this one. A failed or queued claim runs nothing, so promotion starts it whatever
// task it holds. Whether the start's resume
// task is delivered is the outbox executor's decision when the start runs: not to a claim that
// holds a task for the same generation and phase by then (record.SuperviseRequest's ResumeTask).
//
// The architect's start names no phase, so its current is "".
//
// Its reading of run.Queued is queuedStartActs, which unpromptedPhaseWorker and catch_up.go's
// queuedRowCovers share.
func StartFor(run record.RoleRun, root record.Issue, generation uint64, current phase.Phase) bool {
	stop := actingStop(run, root)
	if queuedStartActs(run, stop, current) {
		return false
	}
	held := run.Claim
	if stop != 0 || held == nil || held.Tree != root.Key {
		return true
	}
	return !slices.Contains(supervise.LiveStates(), held.State)
}

// queuedStartActs is whether a queued start of run acts on the claim (startActs). StartFor,
// unpromptedPhaseWorker and catch_up.go's queuedRowCovers all read it, so they answer that term
// alike, and effects_starts.go's architectStartQueued reads it with a stop of 0, which every row's
// id is above (the outbox's ids start at one), so any queued start for current counts.
func queuedStartActs(run record.RoleRun, stop int64, current phase.Phase) bool {
	for _, queued := range run.Queued {
		if startActs(queued, stop, current) {
			return true
		}
	}
	return false
}

// startActs is whether queued is a start for current with an id above stop, the newest stop that
// still acts (actingStop), which is a start that will reach the claim. queuedStartActs and
// ArchitectRelaunchOf both read it, so they count the same starts. An unreadable row above that
// stop also covers the start: its request is unknown, so the caller must not queue another start
// behind it. A start queued for news alone is no such start (record.SuperviseRequest.StartsWork):
// it finishes without acting at a claim that is queued or failed, so it is no relaunch either.
func startActs(queued record.QueuedSupervise, stop int64, current phase.Phase) bool {
	return queued.ID > stop && (queued.Unreadable != nil || queued.Request.StartsWork() && queued.Request.Phase == current)
}

// OwedEntry is whether a role is owed the work the entry its phases row names stands for: entry
// is that number (record.PhaseRow.Entry), role that role, run the role's queued rows and claim for
// the issue's generation, and root the issue's tree root as recorded, which StopActs reads for a
// tree close. Admission asks it of every role of an issue at work and sends the ones it answers
// true for the work of that entry (admit's owedEntryRoles and resumeSlottedWorkers,
// SendOwedEntry).
//
// It answers true when the entry of role the claim was given (GivenEntry: record.RoleClaim's
// GivenEntryOf, and 0 for a role the daemon holds no claim row of at all, which was given
// nothing) is below entry, and no queued start of the role carries an entry at or above it: a
// start of the role, since a run read for two roles holds the rows of both (record.Postgres's
// RoleRuns) and an entry of the other role is numbered apart. That second term is
// what keeps one entry to one start row: the given number moves when the outbox queues the
// delivery, not when the transition writes the row, and more than one reading of the entries can
// come between the two — an admission pass on each fact that writes a record, the tick's and a
// hold release's (the pass rule on admit's Admission.Apply), and the entry sweep's every minute —
// so without it each of them would write another start for the same entry. A stop that still
// acts (actingStop) undoes the start it outlives, which may run first, so past one only a queued
// start newer than the stop counts, which is the body StartFor reads the same rows with.
// An unreadable row above that stop counts for any role and entry.
//
// Two tests the caller holds are deliberately not here, because each is about the issue rather
// than about the role's entry: that the role is the one that works the issue's current phase
// (a running step of the role there, record.Issue.RunningAt: at step the role the plan names), and that a worker of the issue has work where it stands (record.AtWork).
// admit's owedEntryRoles answers both from the records it has already read for the whole pass,
// and asking them here would mean reading the issue again per role.
//
// Where StartFor asks what a re-admitted tree's promotion must start, and so weighs whether the
// claim may already have a process, this reads nothing of the claim's state: a registered, ready
// or idle claim holding none of entry's work is the very claim this exists to close the
// difference for. A claim that is over, which no start may reach, is the caller's own skip.
func OwedEntry(run record.RoleRun, root record.Issue, role claim.Role, entry int64) bool {
	if GivenEntry(run, role) >= entry {
		return false
	}
	stop := actingStop(run, root)
	for _, queued := range run.Queued {
		if queued.ID > stop && (queued.Unreadable != nil || queued.Request.Op == "start" && queued.Request.Role == role && queued.Request.Entry >= entry) {
			return false
		}
	}
	return true
}

// GivenEntry is the phase entry of role run's claim was last queued a task of
// (record.RoleClaim.GivenEntryOf), and 0 where the daemon holds no claim row of the role, which was
// given nothing. It is the one reading of that number the rules over a role's entry make:
// OwedEntry, resumeOwed and the admission pass's record of what each owed role was given (admit's
// owedOf). It is read for role, the role whose phases row's entry it is weighed against: entries
// are numbered per role, so a claim whose agent works steps of two roles holds each role's apart.
func GivenEntry(run record.RoleRun, role claim.Role) int64 {
	if run.Claim == nil {
		return 0
	}
	return run.Claim.GivenEntryOf(role)
}
