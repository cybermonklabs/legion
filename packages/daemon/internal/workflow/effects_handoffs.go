package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// clearHandoff empties the handoff a role reported for its previous phase — its commit, the
// Dispatch handoff record it named, its verdict and summary, and the review round's decision,
// which ends with the round — keeping its claim, the record it last named (LastHandoff) and the
// review rounds, when a transition starts it on a new phase. A role's recorded handoff is then
// always its current phase's: the implementer's round-1 commit cannot advance round 2, a reviewer
// starting round 2 or a tester starting a new round reads as not completed until it completes
// again (record.PhaseRow.Completed), a merger sent back has no summary until its next one, and no
// round inherits an earlier decision. The architect reports no handoff, so it has none to clear:
// its phases row holds only the entry it was handed work on (EnterArchitect), which no move
// between phases clears. The row cleared is role's row where w's task stands (phaseRowOn), so a
// step that runs again clears its own row and leaves the report of every other step of the role.
// It answers the row it leaves: that row as the store holds it after the clear, the row it read
// where there was nothing to clear, and the zero row for no role and for the architect, whose row
// it reads not.
func (e *Engine) clearHandoff(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role) (record.PhaseRow, error) {
	if role == "" || role == claim.RoleArchitect {
		return record.PhaseRow{}, nil
	}
	if role == claim.RoleReviewer {
		if err := e.clearLinkedDecisions(ctx, tx, issue.Key); err != nil {
			return record.PhaseRow{}, err
		}
	}
	row, err := e.phaseRowOn(ctx, tx, issue, w, role)
	if err != nil {
		return record.PhaseRow{}, err
	}
	// Nothing to clear is nothing to write.
	if handoffOf(row) == (phaseHandoff{}) {
		return row, nil
	}
	row = phaseHandoff{}.onto(row)
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return record.PhaseRow{}, err
	}
	return row, nil
}

// clearLinkedDecisions empties the decision of a review round each pull request issue links holds
// of its own (record.PullRequest.ReviewDecision), as the reviewer's start on a new round empties
// the decision on its row (clearHandoff).
func (e *Engine) clearLinkedDecisions(ctx context.Context, tx pgx.Tx, issue string) error {
	links, err := e.store.PullRequestLinksOf(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, link := range links {
		if link.Refused != "" {
			continue
		}
		row, err := e.pullRequestRow(ctx, tx, link.Repo, link.Number)
		if err != nil {
			return err
		}
		if row == nil || row.Issue != issue || row.ReviewDecision == nil {
			continue
		}
		pr, err := e.pullRequest(ctx, tx, link.Repo, link.Number)
		if err != nil {
			return err
		}
		if pr == nil {
			continue
		}
		pr.ReviewDecision = nil
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
	}
	return nil
}

// phaseHandoff is the handoff a role reported for one phase, which is the one list of the fields
// clearHandoff empties. Both halves of that clear are derived from this list: the write is the
// empty handoff put back on the row (onto), and the decision to write compares the handoff the
// row carries with that same empty one, so the fields cleared and the fields the decision stands
// on cannot drift apart. It is a struct of its own, and not record.PhaseRow, because the decision
// is a comparison and a phase row cannot be compared: the row holds the map of its backward moves
// (record.PhaseRow.BackwardMoves), and Go refuses == on a struct type that holds a map whatever
// its values are, two nil maps included.
type phaseHandoff struct {
	commit         string
	dispatchRecord string
	version        int
	verdict        string
	summary        string
	decision       *record.ReviewDecision
	completedAt    time.Time
}

// handoffOf is the handoff row carries.
func handoffOf(row record.PhaseRow) phaseHandoff {
	return phaseHandoff{commit: row.HandoffCommit, dispatchRecord: row.HandoffRecord, version: row.HandoffVersion,
		verdict: row.Verdict, summary: row.Summary, decision: row.Decision, completedAt: row.CompletedAt,
	}
}

// onto is row carrying h, with every other field of the row — its claim, the record it last
// named, its rounds and their counts — left as it stands.
func (h phaseHandoff) onto(row record.PhaseRow) record.PhaseRow {
	row.HandoffCommit, row.HandoffRecord, row.HandoffVersion = h.commit, h.dispatchRecord, h.version
	row.Verdict, row.Summary, row.Decision = h.verdict, h.summary, h.decision
	row.CompletedAt = h.completedAt
	return row
}

// enter raises the phase entry this start hands role on issue, writes the task of that entry and
// the moment it raised it, and answers the number for the start's payload and the task the start
// sends. All of it is the transition's own transaction, so the row names the new entry before the
// outbox can run that start, which is what makes the comparison safe: while a role's turn
// outlives its phase its claim still serves the earlier entry (the machine refuses a second
// delivery while one is pending), and the row already names this one.
//
// Three starts raise one, each handing its role work it was not already on: a transition's start
// of the phase the issue has moved into (start), the promotion's start of a mid-phase worker a
// re-admitted tree brings back (StartPromotedWorker), and a root architect's start of work it was
// not on (EnterArchitect: StartArchitect and ResumeAwaitedRoot). Every other start carries the
// entry its role's phases row already names — the send of an owed entry (SendOwedEntry), the
// sweep's start of a root architect behind its entry (SendArchitectStart), the held phase's retry
// (restart) — or is a start of no entry (record.SuperviseRequest.Entry), so none of them moves
// the row's entry and a worker's in-flight completion is never refused for an entry it was never
// given.
//
// The number counts the entries this role has been handed on this issue, which is why it is raised
// here: this is the one place a role is handed work it was not on. It needs to be unique among
// those entries and no more, since it is only ever compared with a value the daemon itself wrote,
// never read from a request — a completion carries no identity at all
// (api.HandoffCompleteRequest). Nothing else at hand counts them: the issue's generation is one
// run's whole life, and the round counts only returns to implementing.
//
// It writes two texts of the task. The first, for a phase worker, is work, the task as it was
// composed, which it keeps as the task the role was given for this entry in the issue's generation
// (record.PhaseRow.Given, record.GivenTask), in place of the task given for the entry before, a
// retry's among them (restart): the admission pass holds it for a parent it stops on this entry
// (entryWork), and the return decorates what it holds once. The architect's row is written none:
// that hold never reads it, since the stop holds accepting, the architect's phase, with a task of
// its own (StopForChildren). The second is the text the worker is sent, word for word, so the
// record holds exactly what the worker is told and a claim left behind the entry can be sent that
// work again from the record alone (SendOwedEntry): work with the daemon's decorations of a send.
// A phase worker's task ends with the base-merge sentence where issue is a parent in testing
// (withBaseMergeRun), and the reviewer's, entering a review round, then with the sentences of its
// round, the commit its row holds and then the entry just raised, as the queue writes them into
// every other task of the reviewer (namingTheReviewRound, queuedRow). A root architect's task
// takes no sentence of the tester's in whatever phase its root stands (EnterArchitect). That is
// why enter answers the text and its two phase-worker callers send what it answers, marked as
// holding the sentences (startMarks.roundNamed) so the queue writes them no second time, never
// their own task: the number is known only once it is raised, here.
//
// movedBack is written with them: whether the move that raised this entry went back to an earlier
// phase, which the caller reads of the move it made — a transition's move (phase.MovesBack), the
// return out of awaiting_children (ReturnFromChildren), which asks for the phase's work to be done
// again now that the children's work is in, so a completion from before the wait is refused at
// the same head, and the restart of a stopped task at its first step (startAtFirstStep). Its one
// reader is the entry fence (intake.EntryFence), which the completion route judges and the
// workflow's handoff judges again under the fact's lock: it takes a completion of an earlier entry
// at the head the record holds and refuses it whatever head it names when the entry standing now
// was raised by a move back, since such an entry asks for the phase's work to be done again
// (record.PhaseRow.EntryMovedBack). It is written here rather than counted anywhere
// (record.PhaseRow.EntryMovedBack says why no count answers it).
//
// from is written with them too: the phase the move that raises this entry left, "" where no
// move raises it (StartPromotedWorker, EnterArchitect), which is no move back, and held for the
// release of a hold that raises one (startAtFirstStep, StartHeldRetro). The admission pass reads it
// to leave a parent whose entry a role's move back raised out of retro or merging where it stands
// (record.PhaseRow.EntryFrom, StopForChildren).
//
// awaiting is the wait a person answered, where the resume of that answer raises a root
// architect's entry, and nil for every other raise (record.PhaseRow.EntryAwaiting): it is what
// the sweep's send of such an entry again renders the resume from at its send. Every raise writes
// it, so a raise that names no wait clears the one an earlier entry's resume left.
//
// It also writes the record of what the step's agent knows of the approved design, by the fresh
// agent's rule (baselineTold, record.Store.BaselineAgentTold): each agent of the issue owns its own
// record (record.DesignTold.Agent). An agent with a record of the session its claim runs keeps it,
// so an agent that comes back to its task is owed what it never took (record.OwedNews). An agent
// with none, or with one of another session, is fresh: its record is written from what the agent
// of its task's step that ran last before it took, so a fresh agent inherits what the agent before
// it took and is owed what was approved since; where the task ran no step of another agent, from
// the issue's own record; and where there is none either — the first working phase of the issue's
// generation, since the records go with the generation (record.Store.ClearGeneration) — at the
// versions its tree's gate stands approved at now. Its work starts from those versions, so nothing
// of them is news to it, and a member released after an approval is owed nothing of it.
//
// A root architect's entry (EnterArchitect) takes no such baseline. It is no working phase of its
// root: the root's holder is the worker of its first phase past admitted, which the news holds to
// that phase's role (record.OwedNews owes a member at admitted nothing), and the architect's own
// row of the design is taken at the tree's first opening (workflow's putGateTold). The
// architect's entry comes at the root's admission, before any version is approved, so a holder
// row written there would hold no version, and the root's first phase worker, whose start would
// then leave that row as it stands, would be owed as news every version approved before its work
// began.
//
// For an issue with plan rows, a phase worker's raise is on the row of the step the entry is a run
// of (record.PhaseRow.StepTask, StepPlace): role's row where s's task stands, by the one rule
// every read and write of a role's row on a walk takes (roleRowIn, record.RoleRowAt), the role's
// step there from 1, or 0 for the retro on the implementer's row and the merge on the merger's, so
// the row's facts are the facts of that step's run and a read of the role where the task stands
// reads the row the entry raised. The run of each step a role runs keeps a row of its own
// (stepRunRow): a step that ran before raises the row its earlier runs wrote, and a step's first
// run raises a row of its own, so the report of every other step of the role, the implementer's
// step beside its retro among them, stands for the task text that names it (reportsBefore). The
// entry is one above the role's row now (record.PhaseRowOf), the highest entry of every row of the
// role, so the row it raises is the role's row now and every other run of the role is behind it,
// which a reader with no walk, the fold of a new generation and the key's way back read; that row
// is the one where the task stands while the role works there. A role the task gives no place, and
// every role of an issue with no plan rows, raises its row now on the step that row names
// (record.RowNow): no task and place 0, one row for each role, for an issue with no plan rows. The
// architect's entry is no step of the issue's task. s is the scope of the step's task as the
// caller read it, after any move of its task (moveTask), which only a phase worker's raise reads;
// EnterArchitect gives the root's no-plan scope, whose walk its raise does not read.
func (e *Engine) enter(ctx context.Context, tx pgx.Tx, s *TaskScope, role claim.Role, work string, from phase.Phase,
	movedBack bool, awaiting *record.Awaiting,
) (int64, string, error) {
	issue, w := s.issue, s.walk
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return 0, "", err
	}
	now := record.PhaseRowOf(rows, role)
	row := now
	worker := role != claim.RoleArchitect
	if worker {
		if row, err = e.stepRunRow(ctx, tx, issue, w, rows, now, role); err != nil {
			return 0, "", err
		}
	}
	row.Issue, row.Role = issue.Key, role
	row.Entry = now.Entry + 1
	row.EntryAwaiting, row.EntryRaisedAt, row.EntryMovedBack, row.EntryFrom = awaiting, e.now(), movedBack, from
	sent := work
	if worker {
		if sent, err = e.withBaseMergeRun(ctx, tx, issue, work); err != nil {
			return 0, "", err
		}
		row.Given = record.GivenTask{Task: work, Entry: row.Entry, Generation: issue.Generation}
	}
	// The claim of the step's agent and its name, worked out before the row is written so the row
	// names that claim from the step's entry on: every read of the worker on the role's step reaches
	// it (record.WorkerClaim), and a completion from another claim of the role is refused as the
	// step's worker's from the start (intake.StepWorkerFence), not only once the first handoff has
	// written the claim. The claim a step runs on is the one rule PlanStep.RunsAsAgent states
	// (entryClaim, which reads the entered step): a second agent of a role runs its step on its own
	// numbered claim, which the row names (claimNamed), and a keyed agent that works a step of
	// another role runs it on that role's own claim, which the row names none of, as every other
	// step's run on the role's own does (claimNamed yields ""). The row's claim is set only
	// where the walk is stored (w.Stored, below): an unstored walk reads no plan step (stepOf
	// answers none), so the entry leaves the claim the row already holds rather than name one from a
	// plan it cannot read, and a claim an earlier step or version left never stays on a row whose
	// step the role's own claim works.
	var token claim.Token
	agent := claim.RoleAgentName(role)
	if worker && recordsSteps(issue) {
		if token, agent, err = entryClaim(issue, w, role); err != nil {
			return 0, "", err
		}
		if w.Stored {
			if row.Claim, err = claimNamed(issue, role, token); err != nil {
				return 0, "", err
			}
		}
	}
	// The entry's sentence is named only while the row holds the task of that entry, as the row
	// written here does: raised is that row, read for the sentences alone, and the row is given its
	// task once, the text the worker is sent.
	raised := row
	raised.EntryTask = sent
	row.EntryTask = namingTheReviewRound(sent, role, issue.Phase, raised)
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return 0, "", err
	}
	if !worker {
		return row.Entry, row.EntryTask, nil
	}
	// A phase worker's entry that moves the step's worker to a different claim republishes the
	// issue's role holders, so Dispatch's fold, which picks the holder by works_step, reaches the
	// claim that now works the step: the publication putClaim queues on a role holder's change
	// (store's roleHolder) does not see a works_step that this phases write alone moved
	// (record.WorkerClaim). An issue whose key names no claim has no worker to read or move
	// (recordsSteps, as entryClaim is
	// guarded above), so the reads and the queueing run only where it records steps.
	if recordsSteps(issue) {
		before, err := rowWorker(issue, role, now)
		if err != nil {
			return 0, "", err
		}
		after, err := rowWorker(issue, role, row)
		if err != nil {
			return 0, "", err
		}
		if before != after && e.cfg.PublishRoleHolders != nil {
			if err := e.cfg.PublishRoleHolders(ctx, tx, issue.Key, e.now()); err != nil {
				return 0, "", err
			}
		}
	}
	if err := e.baselineTold(ctx, tx, issue, w, agent, token); err != nil {
		return 0, "", err
	}
	// Every entry a phase worker is handed is the start of a run of its step: a transition's start
	// and the promotion's start of a mid-phase member (StartPromotedWorker). The architect's own
	// entry, which answered above, is no step of the issue's task.
	if step, ok := standingStep(w, issue); ok {
		if err := e.startStep(ctx, tx, issue, step, token); err != nil {
			return 0, "", err
		}
	}
	return row.Entry, row.EntryTask, nil
}

// stepRunRow is the row an entry of role raises on issue, among rows, w being the walk of issue's
// run and now the role's row now (record.PhaseRowOf): the row every read of role where w's task
// stands reads (roleRowIn), as it was found. The row the role's step there wrote in its earlier
// runs (record.RowOfTheStep) takes the record the role named last from now, since a return to an
// earlier step of the role comes after the role named a record at a later one, and the next
// completion must name one written anew (HANDOFF_NOT_NEW). The role's row of no step
// (record.RowOfNoStep), which stands for the step's row until the step's own row stands, is moved
// to the step (record.Store.MovePhaseToStep), so the role keeps one row. For a step's first run
// (record.NoRowOfTheStep) it is now with no handoff (phaseHandoff), stamped with the step, so the
// new row carries the record the role named last and the counts of its rounds, and the row of the
// role's other step keeps its report. The role's row now (record.RowNow) is raised as it stands,
// on the step it names.
func (e *Engine) stepRunRow(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, rows []record.PhaseRow, now record.PhaseRow,
	role claim.Role,
) (record.PhaseRow, error) {
	row, place, found := roleRowIn(rows, issue, w, role)
	switch found {
	case record.RowOfTheStep:
		row.LastHandoff = now.LastHandoff
	case record.RowOfNoStep:
		row.StepTask, row.StepPlace = w.Task, place.Position
		return row, e.store.MovePhaseToStep(ctx, tx, issue.Key, role, w.Task, place.Position)
	case record.NoRowOfTheStep:
		row = phaseHandoff{}.onto(now)
		row.StepTask, row.StepPlace = w.Task, place.Position
	}
	return row, nil
}

// EnterArchitect raises the phase entry a root's architect is handed on root, writes task as the
// work of that entry, the wait a person answered where a resume raises it (awaiting, enter) and
// the moment it was raised, and answers the number for the start that hands it
// (record.SuperviseRequest.Entry). A root's architect holds a row of the phases record exactly as
// every phase worker does, so what it was handed, what that work is and how long it has stood are
// read from the record rather than from the outbox row that carried it.
//
// It is the one way a root architect's entry is raised, and two starts that hand the architect
// work it was not on make it. StartArchitect does, for admission's promotion of a queued root
// (admit's LineQueuedRoot branch) and for the sweep's raise for an architect whose row names no
// entry, with the derivation's task and no wait, and the sweep derives that task again.
// ResumeAwaitedRoot does, for the resume of a root a person answered, with the task that names
// the answer and the wait it answers, from which the sweep renders that task again at its send.
// Each composes the architect's task itself and enqueues its start itself, because an
// architect's start waits for no admission slot, so neither writes through start or started, both
// of which are a phase worker's. The rule it is held to is enter's own, which is why it is one
// call and not a second implementation: it is made in the transaction that writes that start. The
// entry is raised by no move back (record.PhaseRow.EntryMovedBack): that mark's one reader is the
// entry fence (intake.EntryFence), and the architect completes nothing there.
func (e *Engine) EnterArchitect(ctx context.Context, tx pgx.Tx, root record.Issue, task string, awaiting *record.Awaiting) (int64, error) {
	scope := noPlanScope(root)
	entry, _, err := e.enter(ctx, tx, &scope, claim.RoleArchitect, task, "", false, awaiting)
	return entry, err
}
