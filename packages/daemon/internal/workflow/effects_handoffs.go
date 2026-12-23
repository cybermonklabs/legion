package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// clearHandoff empties the handoff a role reported for its previous phase — its commit, the
// Dispatch handoff record the daemon wrote of its report, that report and the session it was
// written for, its verdict and summary, and the review round's decision, which ends with the
// round — keeping its claim and the review rounds, when a transition starts it on a new phase. A
// role's recorded handoff is then
// always its current phase's: the implementer's round-1 commit cannot advance round 2, a reviewer
// starting round 2 or a tester starting a new round reads as not completed until it completes
// again (record.PhaseRow.Completed), a merger sent back has no summary until its next one, and no
// round inherits an earlier decision. The architect reports no handoff, so it has none to clear:
// its phases row holds only the entry it was handed work on (EnterArchitect), which no move
// between phases clears. The row cleared is role's row where w's task stands (phaseRowOn), so a
// step that runs again clears its own row and leaves the report of every other step of the role.
func (e *Engine) clearHandoff(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role, pull taskPull) error {
	if role == "" || role == claim.RoleArchitect {
		return nil
	}
	if role == claim.RoleReviewer {
		s, err := e.scopeOf(ctx, tx, issue, w.Task)
		if err != nil {
			return err
		}
		s.walk = w
		if err := e.startReviewRoundOn(ctx, tx, s, pull, false); err != nil {
			return err
		}
	}
	row, err := e.phaseRowOn(ctx, tx, issue, w, role)
	if err != nil {
		return err
	}
	// Nothing to clear is nothing to write.
	if handoffOf(row) == (phaseHandoff{}) {
		return nil
	}
	if recordsSteps(issue) && len(row.Reviews) == 0 && row.ReviewedHead != "" {
		prepared, err := reviewHistoryRow(ctx, tx, e.store, issue, w.Task, row, nil)
		if err != nil {
			return err
		}
		row.Reviews = prepared.Reviews
	}
	cleared := phaseHandoff{}.onto(row)
	if role == claim.RoleReviewer {
		cleared.Decision = row.Decision // startReviewRoundOn has already projected the new round.
	}
	return e.store.PutPhase(ctx, tx, cleared)
}

// StartReviewRound gives the next round its own start and, for a rejoin, the person's
// approval that the core kept for the reviewer's report.
func (e *Engine) StartReviewRound(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, rejoin bool) error {
	return e.startReviewRound(ctx, tx, issue, task, taskPull{}, rejoin)
}

func (e *Engine) startReviewRound(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, pull taskPull, rejoin bool) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.startReviewRoundOn(ctx, tx, s, pull, rejoin)
}

func (e *Engine) startReviewRoundOn(ctx context.Context, tx pgx.Tx, s TaskScope, pull taskPull, rejoin bool) error {
	if !pull.read {
		own, err := e.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		pull = readPull(own)
	}
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	entry, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	pulls := roundPulls{own: pull.row}
	if worksLinks(s) {
		links, err := e.store.PullRequestLinksOf(ctx, tx, s.issue.Key)
		if err != nil {
			return err
		}
		for _, link := range links {
			if link.Refused != "" || pull.row != nil && reviewKey(link.Repo, link.Number) == reviewKey(pull.row.Repo, pull.row.Number) {
				continue
			}
			row, err := e.pullRequestRow(ctx, tx, link.Repo, link.Number)
			if err != nil {
				return err
			}
			if row != nil && row.Issue == s.issue.Key {
				pulls.others = append(pulls.others, *row)
			}
		}
	}
	at := e.now()
	prior := reviewRoundStart(s, entry)
	if !prior.Before(at) {
		// The decision being migrated belongs to the old round even when both
		// boundaries have the same clock reading.
		prior = at.Add(-time.Microsecond)
	}
	if err := e.adoptReviewRound(ctx, tx, reviewer, pulls, prior); err != nil {
		return err
	}
	var held record.HeldReviewApproval
	if d := reviewer.Decision; rejoin && d != nil && d.Person && d.State == "approved" {
		held = record.HeldReviewApproval{Author: d.Author, Head: d.Head}
	}
	if s.plan != nil {
		if err := e.store.SetReviewRoundStart(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, at, held); err != nil {
			return err
		}
	}
	// Notice metadata is for the old round even if the new round selects the same review.
	if reviewer.Decision != nil {
		reviewer.Decision = nil
		if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
			return err
		}
	}
	for i := range pulls.others {
		row := &pulls.others[i]
		if row.ReviewDecision == nil {
			continue
		}
		row.ReviewDecision = nil
		if err := e.store.SetLinkedReviewDecision(ctx, tx, row.Repo, row.Number, nil); err != nil {
			return err
		}
	}
	_, err = e.writeReviewProjection(ctx, tx, s, &reviewer, &pulls, reviewCountScope{
		start: at, held: held, appLogin: e.cfg.ReviewAppLogin,
		commentReviews: e.cfg.CommentReviews, waitingToStart: true,
	})
	return err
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
	report         string
	session        string
	verdict        string
	summary        string
	decision       *record.ReviewDecision
	completedAt    time.Time
}

// handoffOf is the handoff row carries.
func handoffOf(row record.PhaseRow) phaseHandoff {
	return phaseHandoff{commit: row.HandoffCommit, dispatchRecord: row.HandoffRecord, version: row.HandoffVersion,
		report: row.HandoffReport, session: row.HandoffSession, verdict: row.Verdict, summary: row.Summary, decision: row.Decision,
		completedAt: row.CompletedAt,
	}
}

// onto is row carrying h, with every other field of the row — its claim, its rounds and their
// counts — left as it stands.
func (h phaseHandoff) onto(row record.PhaseRow) record.PhaseRow {
	row.HandoffCommit, row.HandoffRecord, row.HandoffVersion = h.commit, h.dispatchRecord, h.version
	row.HandoffReport, row.HandoffSession = h.report, h.session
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
// entry already recorded for its role — on its run for a phase worker, on its phases row for a
// root architect — the send of an owed entry (SendOwedEntry), the sweep's start of a root architect
// behind its entry (SendArchitectStart), the held phase's retry (restart) — or is a start of no
// entry (record.SuperviseRequest.Entry). None raises an entry, so an in-flight completion is never
// refused for an entry the worker was never given.
//
// The number counts the entries this role has been handed on this issue, which is why it is raised
// here: this is the one place a role is handed work it was not on. It needs to be unique among
// those entries and no more, since it is only ever compared with a value the daemon itself wrote,
// never read from a request — a completion carries no identity at all
// (api.HandoffCompleteRequest). Nothing else at hand counts them: the issue's generation is one
// run's whole life, and the round counts only returns to implementing.
//
// It writes two texts of the task. The first, for a phase worker, is work, the task as it was
// composed, which the run it starts keeps as the task the role was given for this entry
// (record.RunEntry.Given), in place of the task given for the entry before, a retry's among them
// (restart): the admission pass holds it for a parent it stops on this entry (entryWork), and the
// return decorates what it holds once. The architect's row is written none: that hold never reads
// it, since the stop holds accepting, the architect's phase, with a task of its own
// (StopForChildren). The second is the text the worker is sent, word for word, so the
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
// the same head, and the restart of a stopped task at its first step (startAtFirstStep). The
// workflow core reads it when it takes a completion: it takes a completion of an earlier entry at
// the head the record holds and refuses it whatever head it names when the entry standing now
// was raised by a move back, since such an entry asks for the phase's work to be done again
// (record.RunEntry.MovedBack). It is written here rather than counted anywhere: Pass rises on
// every move back and a phase is never re-entered without one, so no count tells it.
//
// from is written with them too: the phase the move that raises this entry left, "" where no
// move raises it (StartPromotedWorker, EnterArchitect), which is no move back, and held for the
// release of a hold that raises one (startAtFirstStep, StartHeldRetro). The admission pass reads it
// to leave a parent whose entry a role's move back raised out of retro or merging where it stands
// (record.RunEntry.From, StopForChildren).
//
// awaiting is the wait a person answered, where the resume of that answer raises a root
// architect's entry, and nil for every other raise (record.PhaseRow.EntryAwaiting): it is what
// the sweep's send of such an entry again renders the resume from at its send. Every raise of the
// architect's entry writes it, so a raise that names no wait clears the one an earlier entry's
// resume left.
//
// It also writes the record of what the step's agent knows of the approved design, by the fresh
// agent's rule (baselineTold, record.Store.BaselineAgentTold): each agent of the issue owns its own
// record (record.DesignTold.Agent). An agent with a record of the session its claim runs keeps it,
// so an agent that comes back to its task is owed what it never took (record.OwedNews). An agent
// with none, with one of another session, or whose claim records its session as another agent's
// than the step's, which the step's start leaves behind (baselineTold), is fresh: its record is
// written from what the agent of its task's step that ran last before it took, so a fresh agent
// inherits what the agent before it took and is owed what was approved since; where the task ran
// no step of another agent, from the issue's own record; and where there is none either — the
// first working phase of the issue's generation, since the records go with the generation
// (record.Store.ClearGeneration) — at the versions its tree's gate stands approved at now. Its
// work starts from those versions, so nothing of them is news to it, and a member released after
// an approval is owed nothing of it.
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
// A phase worker's entry is its run's: the raise starts a run of the step s's task stands at
// (startStep), which keeps the entry facts (record.RunEntry: the number, the text sent, the task
// composed, the phase moved from and whether the move went back), and every reader of the entry
// reads that run. The number is one above the highest entry the role holds: the highest its runs
// raised (record.RoleEntryRun, whatever their step, mark and generation, since the entry is never
// reset), and where they raised none above it,
// the highest its phases rows hold, which a release before this one raised there
// (record.PhaseRowsEntry). So the numbering stays one count for each issue and role, which deployed
// clients compare (a claim's given and served entries, a submitted review's record, a start's payload). A
// raise whose task stands at no step a start runs — its task held, its step waiting for its agent,
// a phase no step runs, a record key that is no issue key — would leave the entry on no run, so it
// is refused, naming why, and writes nothing.
//
// The raise also stands the role's row on the step the entry is a run of (record.PhaseRow.StepTask,
// StepPlace): role's row where s's task stands, by the one rule every read and write of a role's
// row on a walk takes (roleRowIn, record.RoleRowAt), the role's step there from 1, or 0 for the
// retro on the implementer's row and the merge on the merger's, so the row's handoff and decision
// are the facts of that step's runs. The run of each step a role runs keeps a row of its own
// (stepRunRow): a step that ran before keeps the row its earlier runs wrote, and a step's first run
// writes a row of its own from the role's row now on its task (record.TaskRowNow, the row of the step of its
// run of the highest entry), so the report of every other step of the role, the implementer's step
// beside its retro among them, stands for the task text that names it (reportsBefore). The row
// keeps no entry: the store writes a worker's row none (record.Store.PutPhase).
//
// The architect's entry is no step of the issue's task, and stays on its own phases row
// (record.ArchitectRow): its raise writes the number one above the row's, its task, the wait and
// the moment there. s is the scope of the step's task as the caller read it, after any move of its
// task (moveTask), which only a phase worker's raise reads; EnterArchitect gives the root's no-plan
// scope, whose walk its raise does not read. pull is the pull request of s's task as the caller
// read it (taskPull), which supplies both the run's pull request and its start commit (startStep).
// A raise whose caller made no decision leaves that choice to startStep; the architect's raise
// reads none.
func (e *Engine) enter(ctx context.Context, tx pgx.Tx, s *TaskScope, role claim.Role, work string, from phase.Phase,
	movedBack bool, awaiting *record.Awaiting, pull taskPull,
) (int64, string, error) {
	issue, w := s.issue, s.walk
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return 0, "", err
	}
	if role == claim.RoleArchitect {
		row := record.ArchitectRow(rows)
		row.Issue, row.Role = issue.Key, role
		row.Entry++
		row.EntryTask, row.EntryAwaiting, row.EntryRaisedAt = work, awaiting, e.now()
		if err := e.store.PutPhase(ctx, tx, row); err != nil {
			return 0, "", err
		}
		return row.Entry, row.EntryTask, nil
	}
	step, ok := standingStep(*s)
	if !ok {
		return 0, "", fmt.Errorf("raise the %s's entry on %s: task %q stands at no step a start runs (the task is held, its step waits for its agent, or no step runs where it stands), so no run would keep the entry",
			role, issue.Key, s.walk.Task)
	}
	// The run keeps the entry, so the step the start opens must be the role's: a role whose step is
	// not where the task stands (another role's step, or none the task gives it) raises nothing,
	// where the start would put its number on a run another role works.
	if place, placed := s.walk.runPlace(role); placed && place != step.place || s.walk.Stored && !placed {
		return 0, "", fmt.Errorf("raise the %s's entry on %s: task %q stands at %s %d, a step the %s does not work, so no run of the %s's would keep the entry",
			role, issue.Key, s.walk.Task, step.place.Kind, step.place.Place, role, role)
	}
	entries, err := e.store.EntryRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return 0, "", err
	}
	held, _ := record.RoleEntryRun(entries, issue.Key, role)
	entry := max(held.Entry.Entry, record.PhaseRowsEntry(rows, role)) + 1
	token, err := placeClaim(*s, s.workPhase())
	if err != nil {
		return 0, "", err
	}
	row, err := e.stepRunRow(ctx, tx, *s, rows, entries, record.TaskRowNow(rows, entries, issue.Key, s.walk.Task, role), role, token)
	if err != nil {
		return 0, "", err
	}
	row.Issue, row.Role = issue.Key, role
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return 0, "", err
	}
	works := s.workPhase()
	sent, err := e.withBaseMergeRun(ctx, tx, issue, works, work)
	if err != nil {
		return 0, "", err
	}
	raised := row
	raised.Entry, raised.EntryTask, raised.Claim = entry, sent, token
	if recordsSteps(issue) {
		raised.ReviewedHead = raised.Reviews[token].Head
	}
	other, err := otherReviewForRound(ctx, tx, e.store, issue, works, s.plan, rows, raised)
	if err != nil {
		return 0, "", err
	}
	sent = namingTheReviewRound(sent, role, works, s.plan, raised, other)
	agent := claim.RoleAgentName(role)
	if place, placed := w.placeIn(works); placed {
		agent = agentOf(w, place)
	}
	// The new run can change the worker of role on this task without changing a claim's own role.
	// An issue whose key names no claim (recordsSteps) has no worker.
	var before claim.Token
	if recordsSteps(issue) {
		if before, err = e.taskWorkerOf(ctx, tx, *s, role); err != nil {
			return 0, "", err
		}
	}
	if err := e.baselineTold(ctx, tx, issue, w, agent, stepAgent(*s), token); err != nil {
		return 0, "", err
	}
	// Every entry a phase worker is handed is the start of a run of its step: a transition's start
	// and the promotion's start of a mid-phase member (StartPromotedWorker). The run keeps the
	// entry this start raised (record.RunEntry), the one record of it.
	if err := e.startStep(ctx, tx, s, step, token, record.RunEntry{Entry: entry, Task: sent, Given: work, GivenPull: pull.snapshot(), From: from, MovedBack: movedBack}, pull); err != nil {
		return 0, "", err
	}
	if token != before && e.cfg.PublishRoleHolders != nil {
		if err := e.cfg.PublishRoleHolders(ctx, tx, issue.Key, e.now()); err != nil {
			return 0, "", err
		}
	}
	return entry, sent, nil
}

// stepRunRow is the row an entry of role raises on issue, among rows, w being the walk of issue's
// run and now the role's row now on w's task (record.TaskRowNow): the row every read of role where
// w's task stands reads (roleRowIn), as it was found: the row the role's step there wrote in its
// earlier runs (record.RowOfTheStep) as it stands. The role's row of no step
// (record.RowOfNoStep), which stands for the step's row until the step's own row stands, is moved
// to the step (record.Store.MovePhaseToStep), so the role keeps one row. For a step's first run
// (record.NoRowOfTheStep) it is now with no handoff (phaseHandoff), stamped with the step, so the
// new row carries the counts of the role's rounds, and the row of the role's other step keeps its
// report. A reviewer's previous head belongs to its task alone.
func (e *Engine) stepRunRow(ctx context.Context, tx pgx.Tx, s TaskScope, rows []record.PhaseRow, entries []record.Run,
	now record.PhaseRow, role claim.Role, token claim.Token,
) (record.PhaseRow, error) {
	issue, w := s.issue, s.walk
	perAgent := recordsSteps(issue)
	var project string
	if perAgent {
		var err error
		if project, err = claim.ProjectToken(issue.Project); err != nil {
			return record.PhaseRow{}, err
		}
		if err := reviewHistoryRows(ctx, tx, e.store, issue, w.Task, role, rows, entries); err != nil {
			return record.PhaseRow{}, err
		}
	}
	row, place, found := roleRowIn(rows, w, role)
	switch found {
	case record.RowOfNoStep:
		row.StepTask, row.StepPlace = w.Task, place
		if err := e.store.MovePhaseToStep(ctx, tx, issue.Key, role, w.Task, place); err != nil {
			return record.PhaseRow{}, err
		}
	case record.NoRowOfTheStep:
		row = phaseHandoff{}.onto(now)
		row.StepTask, row.StepPlace = w.Task, place
		row.Reviews = nil
		row.ReviewedHead = ""
	case record.RowNow:
		return row, nil
	}
	if perAgent && token != "" && w.Stored {
		row.Issue, row.Role = issue.Key, role
		own, err := record.LatestReview(project, rows, row, token)
		if err != nil {
			return record.PhaseRow{}, err
		}
		if own.Head != "" && row.Reviews[token] != own {
			if row.Reviews, err = record.ReviewHistory(project, row); err != nil {
				return record.PhaseRow{}, err
			}
			if row.Reviews == nil {
				row.Reviews = make(map[claim.Token]record.ReviewRead, 1)
			}
			row.Reviews[token] = own
		}
		// The scalar may be the only surviving legacy data; entry text uses explicit history. A
		// legacy head no history credits (reviewHistoryRow: no review body names whose it was)
		// is kept, except where the latest ended run of the step that left it is another
		// agent's: that agent's head is never inherited.
		if own.Head != "" || len(row.Reviews) != 0 {
			row.ReviewedHead = own.Head
		} else if row.ReviewedHead != "" && leftByAnother(entries, issue.Key, w.Task, row, token) {
			row.ReviewedHead = ""
		}
	}
	return row, nil
}

// leftByAnother says whether the latest ended run of row's role at row's step of task on issue,
// among runs, ended at the head row holds and is the run of another claim than token: the run of
// another agent that left row's legacy head.
func leftByAnother(runs []record.Run, issue, task string, row record.PhaseRow, token claim.Token) bool {
	var latest record.Run
	found := false
	for _, run := range runs {
		if run.Ref.Issue() != issue || run.Ref.Task().String() != task || run.Ref.Kind() != record.PlaceStep ||
			run.Role != row.Role || run.Mark != record.RunEnded || row.StepPlace > 0 && run.Ref.Position() != row.StepPlace {
			continue
		}
		if !found || run.Ref.Starts() > latest.Ref.Starts() {
			latest, found = run, true
		}
	}
	return found && latest.Claim != token && latest.EndCommit == row.ReviewedHead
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
// entry is raised by no move back (record.RunEntry.MovedBack is a worker's): the workflow core reads
// that mark when it takes a completion (rule 8 of its report), and the architect completes nothing
// there.
func (e *Engine) EnterArchitect(ctx context.Context, tx pgx.Tx, root record.Issue, task string, awaiting *record.Awaiting) (int64, error) {
	scope := noPlanScope(root)
	entry, _, err := e.enter(ctx, tx, &scope, claim.RoleArchitect, task, "", false, awaiting, taskPull{})
	return entry, err
}
