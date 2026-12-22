package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// defaultTask is the id of the one task of an issue whose owner gives no plan, or whose
// experiment's group takes none (plan.DefaultTask): the task of the project's default steps, and
// of today's steps of a run with no plan rows (record.TodaysSteps), under which the steps of each are
// recorded.
const defaultTask = plan.DefaultTask

// StepAgent is what the daemon reads of a step's agent where it writes the step's end, the one
// write of a step's record that names either field (endRun): the session its claim records now,
// and the model that answered it last in that session as `<provider>/<model>`, or the model alone
// when the frame named no provider. Either is "" where the daemon reads none, or reads text outside
// the form of a step's agent text (the daemon's stepAgent), and the end then leaves that field
// out, so the record names none. The role profile the end names is the run's own launches'
// (writeCounts), which the store holds, never what the agent's claim names now.
type StepAgent struct {
	Session string
	Model   string
}

// stepRole is the role a step's record names, the worker of the step as Dispatch reads it
// ("acceptance" for accepting's architect), a type of its own, so no call can give a step's role,
// its type (plan.Type, "" for a retro or a merge) and its agent, three texts, in another order
// (stepWrite).
type stepRole string

// stepOfWalk is the step w's task runs at place, a place of w's line (placeAt): the role and
// the type the plan's rows record for the step (record.StepAt), or the role that runs Legion's
// own retro or merge, which no plan names and which has no type; and the identity of the agent
// that does the work (stepAgentOf), which a start of it names (record.SuperviseRequest.Agent).
// The retro is the work of the agent of the task's last step of the type implementation, which
// runs it. A step place the task's steps do not hold, and a task at no act, run no step.
func stepOfWalk(w Walk, place record.TaskPlace) (agent plan.AgentID, role stepRole, typ plan.Type, ok bool) {
	switch place.Kind {
	case record.PlaceRetro:
		return retroAgentID(w), "implementer", "", true
	case record.PlaceMerge:
		return "", "merger", "", true
	case record.PlaceStep:
		if named, found := record.StepAt(w.Steps, place); found {
			return stepAgentOf(w, named), stepRole(named.Role), named.Type, true
		}
	}
	return "", "", "", false
}

// stepAgentOf is the identity of the agent that does step on w (plan.Agent.ID): "" for a walk with
// no plan rows and for a step of the key owner (plan.Agent.Owner), the agent's id otherwise. A
// start of the step's work names it, and the claim it reaches starts that agent in a new session
// where its session is another agent's (supervise.Claim.SessionAgent).
func stepAgentOf(w Walk, step record.PlanStep) plan.AgentID {
	if !w.Stored {
		return ""
	}
	if agent := step.PlanAgent(); !agent.Owner() {
		return agent.ID()
	}
	return ""
}

// retroAgentID is the identity of the agent that runs the retro of w's task: the agent of its last
// step of the type implementation (stepAgentOf), "" for a walk with no plan rows or none of that
// type.
func retroAgentID(w Walk) plan.AgentID {
	for i := len(w.Steps) - 1; i >= 0; i-- {
		if w.Steps[i].Type == plan.TypeImplementation {
			return stepAgentOf(w, w.Steps[i])
		}
	}
	return ""
}

// standing is the step an issue stands in: its place, its role and its type (stepAt), the identity
// of the agent that does its work (stepOfWalk, stepAgent) and the phase it is the step of (the
// phase of its task's place, TaskScope.placedAt).
type standing struct {
	place record.StepPlace
	role  stepRole
	typ   plan.Type
	agent plan.AgentID
	at    phase.Phase
}

// standingStep is the step s's task stands in on its walk: stepAt where the task stands
// (standingIn the phase of the place it stands at, TaskScope.placedAt, so a held task's is the step
// of the phase its hold is from, and a task whose start the issue's wait on its children holds, or
// that waits on a person, stands in none). Every writer of a step's record takes the step it found,
// or, for a phase the issue has left, stepAt's (reportEndedStep). A task its plan holds stands in
// no step (planHold): a stopped task's run ended with its stop, and a parent held for its children
// has not started its retro, so the end rule ends the run each stood in (runOver) and no start is
// made for either. Nor does a task whose step waits for its agent (Walk.Wait): nothing of that step
// has started, so no run of it is opened, at the boot either (OpenUncountedRuns), and its start
// opens one when it is delivered.
func standingStep(s TaskScope) (standing, bool) {
	if planHold(s) || s.walk.Wait != record.StepWaitNone {
		return standing{}, false
	}
	return stepAt(s.walk, s.issue, standingIn(s.placedAt()))
}

// standingSteps is each step s's task stands in on its walk: the step standingStep finds, and where
// the task stands at a join (Walk.joinAt), each later step of the join at its own place, at the
// phase its own role runs as, in place order. Each runs a run of its own while the task stands at
// the join, opened by its start and ended by the move out of the join (nameMoveEnd, nameJoinEnds),
// so the end rule holds none of them over while the task stands there (runOverByStanding).
func standingSteps(s TaskScope) []standing {
	first, ok := standingStep(s)
	if !ok {
		return nil
	}
	w := s.walk
	steps := []standing{first}
	if places := w.joinAt(first.place.TaskPlace()); len(places) > 1 {
		for _, at := range places[1:] {
			if step, ok := stepAt(w, s.issue, placeNamed(record.TaskPlace{Kind: record.PlaceStep, Position: at}, w.steps()[at-1])); ok {
				steps = append(steps, step)
			}
		}
	}
	return steps
}

// StandingStepAgent is the role and the agent of the step issue stands in now, on the walk of the
// task whose standing is the issue's computed phase, as store holds it in tx (standingScopeOn, as
// LineOf reads it, then standingStep): the role that works that task's step and the identity of
// the agent that does it (stepAgent as started names it), ""
// where the step names no agent of the issue — a walk with no plan rows, a step of the key owner,
// the merge. ok is false where the issue stands in no step at all.
func StandingStepAgent(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) (claim.Role, plan.AgentID, bool, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return "", "", false, err
	}
	scope, err := standingScopeOn(issue, stored)
	if err != nil {
		return "", "", false, err
	}
	s, ok := standingStep(scope)
	if !ok {
		return "", "", false, nil
	}
	return claim.Role(s.role), s.agent, true, nil
}

// stepSite is the place a caller of stepAt asks for, made by standingIn or placeNamed, with at,
// the phase the caller names it for. The zero stepSite is no place: stepAt answers false for it.
type stepSite struct {
	at    phase.Phase
	place record.TaskPlace
	named bool
}

// standingIn is where the task stands while its issue stands in at (Walk.placeIn): on a stored
// walk the task's own place where it runs as at, so of two steps that run as step the one the
// task stands at, and on a walk with no plan rows the place of at on today's line.
func standingIn(at phase.Phase) stepSite { return stepSite{at: at} }

// placeNamed is place, which the caller names for at. On a stored walk the place is taken as it is
// given and at is not read: a move to done names its row's place (Row.ToPlace). On a line that
// merges, that place is the merge, which runs as merging, so the step at that site is the merge's
// (placeOnWalk); on a line that does not merge, it is the last step. The close on the checks of a
// lingering tree's member (closeLingeringMember) names the task's own place instead (Walk.Place),
// which may be a step where the end of a next change with no pull request left it (endChange), and
// no step ends there: an issue in verifying runs no step, so no reader reads that end
// (standingStep). On a walk with no plan rows, whose line holds each phase once, it is the place
// of at on today's line, so an issue that ran before plan rows keeps the ids of its records.
func placeNamed(place record.TaskPlace, at phase.Phase) stepSite {
	return stepSite{at: at, place: place, named: true}
}

// resolveSite is the place site names on w: a named place on a stored walk, taken as it is given
// whatever phase it runs as, and otherwise where the task stands in the site's phase
// (Walk.placeIn), which a walk with no plan rows reads on today's line.
func (w Walk) resolveSite(site stepSite) (record.TaskPlace, bool) {
	if site == (stepSite{}) {
		return record.TaskPlace{}, false
	}
	if site.named && w.Stored {
		return site.place, true
	}
	return w.placeIn(site.at)
}

// stepAt is the one place that decides the step issue runs at site on w, the walk of its run, and
// whether its runs are recorded (placeOnWalk). It answers false for no place, for a record key
// that is no issue key (recordsSteps), and for a site at which no step runs: for a site read by
// its phase (standingIn, and every site on a walk with no plan rows), a phase that runs no step —
// admitted, awaiting a person, held, done, a phase the walk's line does not hold — or, on a stored
// walk whose task stands at a place, a phase that place does not run as (Walk.placeIn); and for a
// place named on a stored walk (placeNamed), a place no step of the task stands at, whatever phase
// the site names, so a move to done that names the merge answers the merge's step.
func stepAt(w Walk, issue record.Issue, site stepSite) (standing, bool) {
	s, ok := placeOnWalk(w, site)
	s.at = site.at
	return s, ok && recordsSteps(issue)
}

// placeOnWalk is the step the run whose walk is w runs at site, as a standing with no phase set
// (stepAt fills it): the place its count of starts is kept under, whose Place is its place in the
// task, its role, its type and the agent that does the work — the step of its one task at the
// site's place on the task's line (stepOfWalk), under the task's id. An owner's plan of
// `implementer reviewer` records its implementer at step 1 of its own task and has no step 3, 4 or
// 5, of two steps that run as step it is the one the site names, and a run with no plan rows runs
// today's steps of the task default (todaysSteps), so an issue that ran before plan rows keeps the
// ids of its records.
func placeOnWalk(w Walk, site stepSite) (standing, bool) {
	stands, ok := w.resolveSite(site)
	if !ok {
		return standing{}, false
	}
	agent, role, typ, ok := stepOfWalk(w, stands)
	if !ok {
		return standing{}, false
	}
	return standing{place: stands.StepPlace(w.Task), role: role, typ: typ, agent: agent}, true
}

// stepAgent is the identity of the agent of the step s's task stands in, which a start of that
// step's work names (record.SuperviseRequest.Agent): the agent the step carries (stepAt where the
// task stands, TaskScope.standsAt, standingIn, so a held task's is the step of the phase its hold
// is from, stepOfWalk), read on the task's own standing, never the issue's phase, which names
// the least finished task of a plan of several. It is "" for an issue whose key records no steps
// (recordsSteps), for a walk with no plan rows, for the merge and for a step of the key owner, so
// such a start names no agent and takes the session its claim holds.
func stepAgent(s TaskScope) plan.AgentID {
	step, ok := stepAt(s.walk, s.issue, standingIn(s.standsAt()))
	if !ok {
		return ""
	}
	return step.agent
}

// StepResult is how a run of a step ended: one of the three results Dispatch takes for a step
// record, each the word contracts gives it (steprecord). Any other text is refused there as
// 400 STEP_INPUT, which the outbox drops for good (internal/daemon's recordRefused), so every
// end names its result by one of the three constants below.
type StepResult string

const (
	// ResultPassed is a run whose step's work was done: the move that ended it went forward, or
	// its merge landed in a lingering tree (closeMerged).
	ResultPassed StepResult = steprecord.ResultPassed
	// ResultFailed is a run a role or a report sent back: the tester's fail, a review's request
	// for changes, a role's or the architect's backward move.
	ResultFailed StepResult = steprecord.ResultFailed
	// ResultStopped is a run that ended under its role with neither: an end no move of the table
	// wrote (stepStopped).
	ResultStopped StepResult = steprecord.ResultStopped
)

// endOf is how a transition on trigger ends the step it moves the issue out of. A move back a role
// or a report asked for — the tester's fail, a review's request for changes, the fail of a step
// that runs as step, a role's or the architect's backward move — ends it failed and returns the
// work to the step the issue moves
// into, which the record names. Every other move ends the step passed and returns nowhere. A head
// that conflicts with its base moves no issue (dispatch://INFRA-4374), so it ends no step: the
// run goes on through the merge forward.
func endOf(trigger TriggerKind) (result StepResult, returns bool) {
	switch trigger {
	case TriggerTesterFailed, TriggerReviewRejected, TriggerStepFailed, TriggerBackward:
		return ResultFailed, true
	}
	return ResultPassed, false
}

// stepRecordNamespace is the namespace of every step record's id.
var stepRecordNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))

// StepID is the id of the record of one run of one step: a version 5 uuid of the issue, its run
// (record.Issue.Generation), the place — its task, kind and place in the task, the key the count
// of starts is kept under, taken whole so no call can give its fields in another order — and the
// count of starts of that place that began the run (record.StepRef.Starts). The start inserts the
// run at that count and the end reads it unchanged from the run's row, so the two writes compute
// one id apart, across a restart too, and the next start of the same place, which inserts its run
// at the next count, writes another record.
func StepID(issue string, generation uint64, place record.StepPlace, starts int64) string {
	name := fmt.Sprintf("%s/%d/%s/%s/%d/%d", issue, generation, place.Task, place.Kind, place.Place, starts)
	return uuid.NewSHA1(stepRecordNamespace, []byte(name)).String()
}

// stepRequest is the request a check result names for the run of place on issue's run generation
// at the count of starts starts (Dispatch's request_id, `dispatch result --request-id`): `step/`
// and that run's record id (StepID), the id its step's Dispatch record is written under
// (stepWrite), so the result joins the visit of the run whose task asked for it.
func stepRequest(issue string, generation uint64, place record.StepPlace, starts int64) string {
	return "step/" + StepID(issue, generation, place, starts)
}

// runRequest is the request (stepRequest) of the run ref names, by the issue, generation, place
// and count of starts the run's row holds.
func runRequest(ref record.StepRef) string {
	return stepRequest(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts())
}

// DeliveryRequest is the request a check result names for a task the daemon delivers on no step,
// a production check's look: `delivery/` and id, the delivery's id, which every send of the task
// keeps (the daemon's outbox).
func DeliveryRequest(id string) string { return "delivery/" + id }

// nextStepRequest is the request (stepRequest) of the run a start of place on issue's run opens:
// the run at the place's next count of starts, one above the highest count a run of the place
// holds in any generation (the count record.Store.StartRun inserts at, which the place's latest
// run holds: LatestRun), and 1 where no run of the place stands. enter reads it in the start's
// transaction, before the start inserts the run, so the task the run keeps
// (record.RunEntry.Task) names it.
func (e *Engine) nextStepRequest(ctx context.Context, tx pgx.Tx, issue record.Issue, place record.StepPlace) (string, error) {
	latest, ran, err := e.store.LatestRun(ctx, tx, issue.Key, place)
	if err != nil {
		return "", err
	}
	starts := int64(1)
	if ran {
		starts = latest.Ref.Starts() + 1
	}
	return stepRequest(issue.Key, issue.Generation, place, starts), nil
}

// openRunRequest is the request (stepRequest) of the open run of s's step, at its task and place
// (scopeWithRun), read in tx: the run whose work a resume task or a retry's task sends again
// (resumeTaskFrom, restart). It is "" where no run is open there.
func (e *Engine) openRunRequest(ctx context.Context, tx pgx.Tx, s TaskScope) (string, error) {
	s, err := scopeWithRun(ctx, e.store, tx, s)
	if err != nil || s.run == (record.StepRef{}) {
		return "", err
	}
	return runRequest(s.run), nil
}

// StepEnd is how a step ends: its result, the step the work returns to (nil where it returns
// nowhere; a retro's or a merge's place is 0), the handoff record the ending role's completion
// named ("" for none) and the commit the end read: the head a review decision names, else the
// commit the ending role's completion reported ("" for none, where endRun names the head of the
// pull request the run names, runHead).
// PullRequest is the recorded source of a review decision's commit, where known.
// before is the generation of a relaunch of the run's agent on another role profile, which stops
// the run there and opens another of the same step (splitAtProfile): the run's launches are those
// before it (runLaunches). It is 0 for every other end.
type StepEnd struct {
	Result      StepResult
	ReturnedTo  *int
	Report      string
	before      uint64
	Commit      string
	PullRequest *record.StepPullRequest
}

// stepStopped is the end of a step that no completion and no move of the table ended: the issue
// left the workflow, its tree lingered, or its run ended under it.
var stepStopped = StepEnd{Result: ResultStopped}

// startStep writes the start of the step issue stands in (record.StandsAt), run by agent: the run
// inserted at its place's next count (record.Store.StartRun), with the entry the start raised,
// entry (the zero RunEntry for a start that raised none), and a step record row, committed with
// the start, carrying every identity field, the moment it started, and the commit it starts at:
// the head (headOf) of the task's own pull request, none before the task has a pull request,
// since the daemon reads no branch head at a start and the first implementation step opens the
// pull request. A start's pull request decision supplies its head and its run's recorded identity,
// with no second ranking. At a task's first start, which names none in its text (firstStartPull),
// the decision is the task's row read at its actual start (resolvedFirst): the one startWith
// resolved before it composed the given task, else read here. The run keeps that commit beside its claim.
// It carries no session: Dispatch keeps the first value it is given of each field and only the end
// names the model, so the end writes the session and the model as one read's pair (endRun). The
// start first ends each run of the issue that is over, the run of its own place among them
// (settleStart), so the end of the run the issue leaves, or that its place held, reaches Dispatch
// before this start. The record never makes the start wait: the row reaches Dispatch on a lane of
// its own (record.LaneRecord). A phase that runs no step and a record key that is no issue key are
// no step its callers find (standingStep). A start of the retro also marks the run's retro started
// at that moment (record.Store.MarkRetroStarted), in the same transaction, so every later close of
// the run finds the retro it had (retroAtClose), a retro after a close included. Where the record
// holds no row of the run then, the run's start is written first, by the rule of a first phase's
// start (markRunStartedAtRetro), and the retro's start is the retro's alone. agent is never empty:
// the store refuses a run with no claim, and a merge GitHub made, which no agent runs, starts no
// run and writes its record whole (recordMadeMerge).
func (e *Engine) startStep(ctx context.Context, tx pgx.Tx, s *TaskScope, step standing, agent claim.Token, entry record.RunEntry, pull taskPull) error {
	issue := s.issue
	if err := e.settleStart(ctx, tx, issue.Key, s.taskID.String(), step.place.TaskPlace(), entry.Entry, string(step.role)); err != nil {
		return err
	}
	var err error
	if pull, err = e.resolvedFirst(ctx, tx, *s, pull); err != nil {
		return err
	}
	if pull, err = e.startPull(ctx, tx, *s, pull); err != nil {
		return err
	}
	head := headOf(pull.row)
	if pull.legacy {
		if head, err = e.taskHead(ctx, tx, s.taskID); err != nil {
			return err
		}
	}
	// The moment is the one the run's row keeps, which PostgreSQL holds to the microsecond and the
	// end reads back, so the start and the end write one moment (endRun).
	now := e.now().Truncate(time.Microsecond)
	drawn, err := e.variantOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	var write record.StepRecord
	place := step.place.TaskPlace()
	run, err := e.store.StartRun(ctx, tx, s.taskID, place, record.RunStart{Claim: agent, StartedAt: now,
		PullRequestRead: !pull.legacy, PullRequest: pull.row, Entry: entry, Record: func(ref record.StepRef) record.StepRecord {
			write = stepWrite(issue, drawn, step.place, step.role, step.typ, string(agent), ref.Starts())
			write.StartedAt = new(now)
			if head != "" {
				write.StartCommit = new(head)
			}
			return write
		}})
	if err != nil {
		return err
	}
	s.run = run.Ref
	if step.place.Kind == record.PlaceRetro {
		if err := e.markRunStartedAtRetro(ctx, tx, issue, now); err != nil {
			return err
		}
		if err := e.store.MarkRetroStarted(ctx, tx, issue.Key, issue.Generation, now); err != nil {
			return err
		}
	}
	if err := e.keepStartTotals(ctx, tx, run.Ref, &write); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, write)
}

// endStep writes the end of run, an open run of the step at site on w, the walk of that run,
// before being the issue as it stood in that run, for a run the caller found over. w is the walk
// at the run's own generation and site names the run's own place (placeNamed), so the end of a run
// the fact left names the step of that run's plan, and of two steps that run as step, the one the
// run stood at, wherever the task stands now. It writes the end of each run a step of that walk
// holds; a run no step of it holds is ended from its kept start instead (endOffWalk). The record is
// the one its start wrote: the same generation and the count of starts unchanged, and the claim
// and the moment that start wrote, so the two writes agree whichever reaches Dispatch first. A run
// no start of this release counted has an open run from the daemon's boot (OpenUncountedRuns),
// which wrote the count and the claim its start would have named, so its end is written the same
// way. endRun writes it. A phase that runs no step writes nothing, and neither does a record key
// that is no issue key (recordsSteps).
func (e *Engine) endStep(ctx context.Context, tx pgx.Tx, run record.Run, before record.Issue, w Walk, site stepSite, end StepEnd) error {
	step, ok := stepAt(w, before, site)
	if !ok {
		return nil
	}
	drawn, err := e.variantOf(ctx, tx, before.Key)
	if err != nil {
		return err
	}
	_, err = e.endRun(ctx, tx, run, end, func(ended record.Run) record.StepRecord {
		return stepWrite(before, drawn, step.place, step.role, step.typ, string(ended.Claim), ended.Ref.Starts())
	})
	return err
}

// endRun is the one writer of the end of a run, run, an open run the caller read, for both of its
// callers: endStep, for a run a step of its walk holds, and endOffWalk, for a run on no step of it.
// Each gives identity, which builds the record's identity from the run as its end marked it. One
// run gets one end: endRun marks the run ended in the store, in its own transaction, at the commit
// it ends at (record.Store.EndRun, record.Run.EndCommit), and an end of a run already marked writes
// nothing and answers false. The end carries that identity, the moment the start wrote, the moment
// now, end's fields, the commit it ends at — the one end names (a review decision's head, else the
// ending completion's commit), else the head of the pull request the run names (runHead), none
// where it names none — and the session and the model of one read of the run's claim now, the only
// write that names either (startStep). It also carries the role profile, set model and answers
// of the run's own launches (writeCounts). Only the end names the pull request: it can change
// while the run is open, and Dispatch keeps the first value it receives.
func (e *Engine) endRun(ctx context.Context, tx pgx.Tx, run record.Run, end StepEnd, identity func(ended record.Run) record.StepRecord) (bool, error) {
	endCommit := end.Commit
	if endCommit == "" {
		head, err := e.runHead(ctx, tx, run.Ref)
		if err != nil {
			return false, err
		}
		endCommit = head
	}
	ended, ok, err := e.store.EndRun(ctx, tx, run.Ref, endCommit)
	if err != nil || !ok {
		return false, err
	}
	write := identity(ended)
	write.StepPullRequest = end.PullRequest
	if write.StepPullRequest == nil {
		write.StepPullRequest = record.RunPullRequestOf(ended)
	}
	if !ended.StartedAt.IsZero() {
		write.StartedAt = new(ended.StartedAt)
	}
	write.EndedAt, write.Result, write.ReturnedTo = new(e.now()), new(string(end.Result)), end.ReturnedTo
	if end.Report != "" {
		write.Report = new(end.Report)
	}
	if endCommit != "" {
		write.EndCommit = new(endCommit)
	}
	read := e.readAgent(ctx, tx, ended.Claim)
	if read.Session != "" {
		write.Session = new(read.Session)
	}
	if read.Model != "" {
		write.Model = new(read.Model)
	}
	if err := e.writeCounts(ctx, tx, ended, end.before, &write); err != nil {
		return false, err
	}
	return true, e.enqueue(ctx, tx, ended.Ref.Issue(), write)
}

// reportEndedStep adds the completion's report to its own ended run. The reference was resolved
// from the reported entry before any newer run of that claim could be selected. Reading by ref,
// not LatestRun, keeps a late report on that ended run even after the same place starts again.
func (e *Engine) reportEndedStep(ctx context.Context, tx pgx.Tx, s TaskScope, ref record.StepRef, report string) error {
	if report == "" || ref.Kind() == "" || !recordsSteps(s.issue) {
		return nil
	}
	run, ran, err := e.store.Run(ctx, tx, ref)
	if err != nil || !ran || run.Mark != record.RunEnded {
		return err
	}
	issue := s.issue
	issue.Generation = run.Ref.Generation()
	// The start kept the step's identity before any later plan could replace or remove it.
	// Older rows with no kept identity still carry their role; read their type from the walk.
	role, typ := stepRole(run.Kept.Role), plan.Type(run.Kept.Type)
	if role == "" {
		role = stepRole(run.Role)
		step, _ := record.StepAt(s.walk.Steps, ref.Place().TaskPlace())
		typ = step.Type
	}
	drawn, err := e.variantOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	write := stepWrite(issue, drawn, run.Ref.Place(), role, typ, string(run.Claim), run.Ref.Starts())
	write.Report = new(report)
	return e.enqueue(ctx, tx, issue.Key, write)
}

// recordsSteps says whether issue's steps are recorded: its key is an issue key, which every key
// Dispatch gives is, and so names claims (claim.NewToken) and an issue the route can hold. The
// record has keys that are none only where a test wrote them, and those have no claims either,
// as the promotion's own walk passes over them (admit's startMidPhaseMembers).
func recordsSteps(issue record.Issue) bool { return claim.IsIssueKey(issue.Key) }

// upgradedStart is the claim and the moment of the start of step, the step s's task stands at, no
// start of this release counted, which ran under the release before: the claim its start would
// have named (startAgent, so accepting's is the issue's own architect, record.OwnerClaim), and the
// moment the release before raised its phase worker's entry on the row of that step (the worker's
// phases row, whose entry columns no write of this release changes; an earlier release running
// after a rollback writes phases.entry_raised_at and never updates step_starts.started_at, so a
// RunUncounted row's started_at is the earlier run's, not this one's); zero, unknown, where that
// row records none. Accepting's architect raises no entry, and so the moment is unknown there. A
// merge whose merger's run began before the retro's completion that brought the issue there, the
// one move into merging (the table's retro row), is one no merger of this visit started: its run
// is an earlier visit's. Its moment is unknown too. Where GitHub had already made that merge it
// answers "" (startAgent), for a merge that runs no step and starts no run (startNamedStep), so the
// boot opens none there (OpenUncountedRuns); otherwise its run names the claim the step's start
// runs on (placeClaim, the start's own rule, record.StepRunClaim): a second agent of a role its
// own numbered claim, the merger its own, since every run names a claim. The worker is the role
// of the step at s's task's place (Walk.endingRole), so at step, where every role of the
// deployment runs, it is never another task's role.
func (e *Engine) upgradedStart(ctx context.Context, tx pgx.Tx, s TaskScope, step standing) (claim.Token, time.Time, error) {
	issue, w, at := s.issue, s.walk, step.at
	worker := w.endingRole(at)
	if worker == claim.RoleArchitect {
		agent, err := e.startAgent(ctx, tx, s, at)
		return agent, time.Time{}, err
	}
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return "", time.Time{}, err
	}
	raised := phaseRowIn(rows, issue, w, worker).EntryRaisedAt
	if at == phase.Merging {
		// The retro's completion is recorded on the row of the role that works the retro, its row
		// at the retro.
		retro := phaseRowIn(rows, issue, w, record.PlaceRole(record.PlaceRetro, record.PlanStep{}))
		if raised.IsZero() || raised.Before(retro.CompletedAt) {
			agent, err := e.startAgent(ctx, tx, s, at)
			return agent, time.Time{}, err
		}
	}
	agent, err := placeClaim(s, at)
	return agent, raised.UTC(), err
}

// startAgent is the agent a start of the step s's task stands in at names: for accepting, the
// owner of the acceptance, the issue's own architect (record.OwnerClaim), nobody ("") for a merge
// GitHub has already made, where no merger starts and no run is started (startNamedStep, which
// writes its record whole: recordMadeMerge), and otherwise the claim the step at s's task's place
// runs on, of the role of that step (placeClaim, record.StepRunClaim), never another task's at the
// same phase.
//
// The owner is the issue's own architect whether its claim holds its role or not: the acceptance
// is that architect's step, the owner-step that tells it goes to that architect alone and waits
// for its claim (the daemon's noticeArchitect), and the claim's failure at the acceptance starts
// it again at once (restartFailedOwner). So the record of a child's acceptance never names an
// architect above the child, which keeps sign_off and request_backward_move on the child in
// accepting all the same. It is the one place both a start of accepting and the boot's open of a
// run of accepting no start counted (upgradedStart) read.
func (e *Engine) startAgent(ctx context.Context, tx pgx.Tx, s TaskScope, at phase.Phase) (claim.Token, error) {
	issue := s.issue
	switch at {
	case phase.Accepting:
		return record.OwnerClaim(issue)
	case phase.Merging:
		merged, err := phaseFinishedBy(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key, at)
		if err != nil || merged != nil {
			return "", err
		}
	}
	return placeClaim(s, at)
}

// placeClaim is the claim a start of the step at s's task's place at at runs on, of the role of
// that step (Walk.endingRole): the claim record.StepRunClaim chooses for the plan step there
// (Walk.stepAt), and the role's own claim where the walk holds no place at at.
func placeClaim(s TaskScope, at phase.Phase) (claim.Token, error) {
	w := s.walk
	worker := w.endingRole(at)
	if at == phase.Retro && ownersRetro(w) {
		return record.OwnerClaim(s.issue)
	}
	if place, ok := w.placeIn(at); ok {
		step, planned := w.stepAt(place)
		return record.StepRunClaim(s.issue.Project, s.issue.Key, worker, step, planned)
	}
	return stepClaim(s.issue, s.issue.Key, worker)
}

// agentOf is the agent of place on w by record.RunningStep.RunsAsAgent (record.PlaceAgents'
// claimAgent, over the plan step Walk.stepAt finds for it), under which that agent's record of the
// design news is kept: baselineTold writes and reads the records under it.
func agentOf(w Walk, place record.TaskPlace) claim.Agent {
	if place.Kind == record.PlaceRetro && ownersRetro(w) {
		return ""
	}
	step, planned := w.stepAt(place)
	_, claimAgent := record.PlaceAgents(step, planned, record.PlaceRoleAt(w.Steps, place))
	return claimAgent
}

// implementationAgent is the role of the task's implementation agent at phase at.
// Callers address its step's worker, so the same agent is reached regardless of the role's name.
func implementationAgent(w Walk, at phase.Phase) (claim.Role, bool) {
	place, _ := w.placeIn(at)
	step, ok := w.implementationPlace(place)
	if !ok {
		return "", false
	}
	return claim.Role(w.Steps[step.Position-1].Role), true
}

// ownersRetro identifies a task whose owner does its retro because no step implements its work.
// The retro still runs as implementer. Its stored claim identifies the owner who works it.
func ownersRetro(w Walk) bool {
	return w.Stored && record.OwnersRetro(w.Steps)
}

// baselineTold writes, at the start of a step of w, the walk of issue's run, the record of what
// agent, that step's agent, took of the approved design by the fresh agent's rule
// (record.Store.BaselineAgentTold): a phase worker's entry (enter) and the start of an accepting
// step, whose architect holds the issue in the holder form (startStandingStep). id is the same
// agent in the identity a start names it by (stepAgentOf), "" where no plan agent works there.
// token is the claim of the step's agent, "" for a record key that is no issue key.
// The agent's record stays where it was written for the session that claim records
// now, or for none: an agent that comes back to its task keeps what it took, and is owed what its
// own record lacks. Otherwise the agent is fresh, and its record is written from what the agent of
// its task's step that ran last before it took.
//
// A claim's session is reused only for the same logical agent.
// The prior agent is read from this task's stored runs, not another task's phase row.
func (e *Engine) baselineTold(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, agent claim.Agent, id plan.AgentID, token claim.Token) error {
	told := record.ToldAgent{Name: agent}
	if token != "" && told.Name != "" {
		session, held, err := e.store.ClaimSession(ctx, tx, token)
		if err != nil {
			return err
		}
		if !(supervise.Claim{SessionAgent: held}).SessionOfAnotherAgent(id) {
			told.Session = session
		}
	}
	told.BeforeOf = func() (claim.Agent, error) {
		runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
		if err != nil {
			return "", err
		}
		var before claim.Agent
		var last time.Time
		for _, run := range runs {
			place := run.Ref.Place()
			if place.Task != w.Task || run.Ref.Generation() != issue.Generation || run.StartedAt.IsZero() || !run.StartedAt.After(last) {
				continue
			}
			ran := agentOf(w, place.TaskPlace())
			if ran != "" {
				ran = tokenAgent(run.Claim)
			}
			if ran != told.Name {
				before, last = ran, run.StartedAt
			}
		}
		return before, nil
	}
	return e.store.BaselineAgentTold(ctx, tx, issue.Key, told, issue.Tree, e.now())
}

// startNamedStep writes the start of step, the step s's task stands in on s's walk (standingStep),
// under the agent that step names (startAgent), the one place that decides who runs a start no
// phase worker's entry names: a move into accepting, whose role is the architect, for which start
// starts no worker, and admission's promotion of a member whose worker it does not start
// (StartStepRecord). Such a start raised no entry, so its run keeps none (record.RunEntry). A move
// into a merge GitHub has already made starts no run, since nobody runs it: its close ends the
// issue's work (transition), and the record of the merge is written whole here, after the end of
// each run of the issue that is over (settleStart), as a start's is, so the end of the run the move
// left reaches Dispatch before the merge's start (recordMadeMerge). The architect of an accepting
// step holds the issue in the holder form, so the start of that step writes the record of its agent
// by the fresh agent's rule, as a phase worker's entry does (baselineTold): the architect's news of
// the issue is weighed on that record and raises it alone.
func (e *Engine) startNamedStep(ctx context.Context, tx pgx.Tx, s TaskScope, step standing, pull taskPull) error {
	agent, err := e.startAgent(ctx, tx, s, step.at)
	if err != nil {
		return err
	}
	if agent == "" {
		if err := e.settleStart(ctx, tx, s.issue.Key, s.taskID.String(), step.place.TaskPlace(), 0, ""); err != nil {
			return err
		}
		latest, ran, err := e.store.LatestRun(ctx, tx, s.issue.Key, step.place)
		if err != nil {
			return err
		}
		row := pull.row
		if !pull.decided || pull.first {
			if row, err = e.store.PullRequestRowOfTask(ctx, tx, s.taskID); err != nil {
				return err
			}
		}
		return e.recordMadeMerge(ctx, tx, s.issue, step, latest, ran, headOf(row), row)
	}
	if step.at == phase.Accepting {
		place := step.place.TaskPlace()
		if err := e.baselineTold(ctx, tx, s.issue, s.walk, agentOf(s.walk, place), step.agent, agent); err != nil {
			return err
		}
	}
	return e.startStep(ctx, tx, &s, step, agent, record.RunEntry{}, pull)
}

// recordMadeMerge writes the record of step, the merge of issue that GitHub made before any merger
// started (startAgent's ""), whole: its start and its end at once, role merger, no agent, passed,
// the end with the start's id and moment, as an end of a run carries them (endRun), the start at
// startCommit and the end at the merged pull request's head, each omitted if empty. No agent runs
// that merge, so the store keeps no run of it (record.Store.StartRun refuses a run with no claim)
// and nothing ends it later.
// Dispatch's record is what a person reads as the step. Its count is the one the place's next
// start would take: one past latest, the place's latest run (record.Store.LatestRun), where ran,
// else 1. The move into merging writes it (startNamedStep), at the head of the task's own pull
// request, which the merge merged, at its start and its end, as a start and the end of the run it
// opened name a merge's commits; and so does the boot for such a merge the release before left in
// merging (recordUpgradedMerge), whose start, as each run the boot opens, names no commit.
// Only the end names the pull request, from the same row as its commit.
func (e *Engine) recordMadeMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing, latest record.Run, ran bool,
	startCommit string, merged *record.PullRequest,
) error {
	starts := int64(1)
	if ran {
		starts = latest.Ref.Starts() + 1
	}
	drawn, err := e.variantOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	start := stepWrite(issue, drawn, step.place, step.role, step.typ, "", starts)
	start.StartedAt = new(e.now().Truncate(time.Microsecond))
	end := start
	end.EndedAt, end.Result = new(e.now()), new(string(ResultPassed))
	if merged != nil {
		end.StepPullRequest = &record.StepPullRequest{Repo: merged.Repo, Number: merged.Number}
	}
	if startCommit != "" {
		start.StartCommit = new(startCommit)
	}
	if endCommit := headOf(merged); endCommit != "" {
		end.EndCommit = new(endCommit)
	}
	if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, end)
}

// recordUpgradedMerge writes, at the boot, the record of step, the merge of issue that GitHub made
// before any merger started (upgradedStart's ""), where the release before left issue in merging:
// a pull request merged into no other issue's branch (mergeClosesAtMove) at a place with no run of
// issue's generation. This release moves such an issue out of merging in the transaction that
// moves it into merging (startMove, closeMerged) or that records the merge (merged), so none of its
// own stands there at a boot. The record is written whole (recordMadeMerge), its end at the head of
// task's own pull request, no run is opened, and the next fact moves the issue on (sweepMerged). A
// merge into another issue's branch, where the issue stays in merging and this release's move wrote
// the record already, writes nothing.
func (e *Engine) recordUpgradedMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.TaskID, step standing) error {
	pr, err := phaseFinishedBy(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key, phase.Merging)
	if err != nil || !mergeClosesAtMove(pr, phase.Merging) {
		return err
	}
	latest, ran, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
	if err != nil || ran && latest.Ref.Generation() == issue.Generation {
		return err
	}
	row, err := e.store.PullRequestRowOfTask(ctx, tx, task)
	if err != nil {
		return err
	}
	return e.recordMadeMerge(ctx, tx, issue, step, latest, ran, "", row)
}

// stepClaim is the claim token of role on key, in issue's project.
func stepClaim(issue record.Issue, key string, role claim.Role) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return claim.NewToken(project, key, role)
}

// stepWrite is the identity of one run of a step of issue, the fields every write of its record
// carries, and drawn, the experiment and the variant of issue's group (variantOf), nil for an issue
// of no group. Every write of a step record is built here, and each caller reads drawn with
// variantOf first, so each write names its issue's variant. A nil drawn compiles, so the compiler
// holds no caller to that read: TestEachStepRecordNamesTheVariantOfItsIssue holds the start, the
// end, the rating and the late report, and TestTheStartTheBootOpensNamesTheVariantOfItsIssue the
// start the boot opens (OpenUncountedRuns).
func stepWrite(issue record.Issue, drawn *record.StepExperiment, place record.StepPlace, role stepRole, typ plan.Type, agent string, starts int64) record.StepRecord {
	return record.StepRecord{ID: StepID(issue.Key, issue.Generation, place, starts), Task: place.Task,
		Step: place.Place, Kind: place.Kind, Role: string(role), Type: string(typ), Agent: agent, Generation: issue.Generation,
		StepExperiment: drawn}
}

// variantOf is the experiment and the variant of issue's group, the row of its draw that says how
// it is done (groupOf), as a step record names them: nil for an issue of no group, whose records
// name neither. The row was written once, at the issue's draw, so every record of the issue names
// the one variant it was drawn into, whatever the project's settings say now.
func (e *Engine) variantOf(ctx context.Context, tx pgx.Tx, issue string) (*record.StepExperiment, error) {
	group, err := e.groupOf(ctx, tx, issue)
	if err != nil || group.Experiment == "" || group.Variant == "" {
		return nil, err
	}
	return &record.StepExperiment{Experiment: group.Experiment, Variant: group.Variant}, nil
}

// readAgent is what the daemon reads of agent now (Config.StepAgent), in the fact's transaction
// tx: nothing for no agent or no reader.
func (e *Engine) readAgent(ctx context.Context, tx pgx.Tx, agent claim.Token) StepAgent {
	if agent == "" || e.cfg.StepAgent == nil {
		return StepAgent{}
	}
	return e.cfg.StepAgent(ctx, tx, agent)
}

// endOfTransition is how a transition on trigger ends the step from, where the issue stood, moving
// it into to with handoff as the completion's row: endOf's result, the place of the step at to on
// w, the walk of the issue's run, where the work goes back (placeOnWalk; to is the place the move's
// row moves the task to, Row.ToPlace, and no place, stepSite{}, for a failed step whose task
// stops), and the handoff record handoff names when its role is the role whose step the move of
// w's task out of from ends (Walk.endingRole): at step the role the step at the task's place names,
// a role the deployment or the plan defines, and elsewhere the role of from's phase. Its callers
// name it for the step they found the issue in, on the walk as it stood before the move wrote it:
// nameMoveEnd, and transition for the stop it hands stopUnreturned and stopLostRole. So from runs
// a step, and a completion of no role names no report.
//
// The step's end commit is the commit its end read. A review decision (an approval or a request
// for changes) ends the step at the head the decision names (record.ReviewDecision.Head, as
// Engine.reviewHead records it): the head the daemon posted the reviewer's review at
// (record.SubmittedReview.Head), else the review's own commit (its commit_id). That head wins over any commit the reviewer's completion names, and
// over the pull request's head then: a push that landed after the review read X leaves the
// review's step ending at X. Every other end takes the commit the completion reported, and where
// that names none endRun reads the head of the pull request the ending run names (runHead).
func endOfTransition(w Walk, trigger TriggerKind, from phase.Phase, to stepSite, handoff record.PhaseRow) StepEnd {
	result, returns := endOf(trigger)
	end := StepEnd{Result: result}
	if into, ok := placeOnWalk(w, to); returns && ok {
		end.ReturnedTo = new(into.place.Place)
	}
	if handoff.Role == w.endingRole(from) {
		end.Report, end.Commit = handoff.HandoffRecord, handoff.HandoffCommit
	}
	if reviewed := reviewedCommitOf(trigger, handoff); reviewed != "" {
		end.Commit = reviewed
		end.PullRequest = handoff.Decision.PullRequestAt(reviewed)
	}
	return end
}

// reviewedCommitOf is the commit a review decision that ends a step read: the head the decision on
// handoff names, for a move on a review's approval or its request for changes; "" for every other
// move and for a decision that names no head.
func reviewedCommitOf(trigger TriggerKind, handoff record.PhaseRow) string {
	if (trigger != TriggerReviewApproved && trigger != TriggerReviewRejected) || handoff.Decision == nil {
		return ""
	}
	return handoff.Decision.Head
}

// headOf is where a task stands on pr, its own pull request: pr's head while it is open, and once
// the issue's own merge merged it (record.IssueMerged), the head the merge step's run ends at,
// since the merge's move names no commit (closeMerged). It is "" for no pull request, for one that
// closed without a merge, and for one merged into another issue's branch.
func headOf(pr *record.PullRequest) string {
	if pr == nil || (pr.State != record.PullRequestOpen && !record.IssueMerged(pr)) {
		return ""
	}
	return pr.HeadSHA
}

// taskHead is where task stands now: the head (headOf) of its own pull request, the one every read
// of a task's pull request chooses (record.Store.PullRequestRowOfTask), read as its row alone,
// since nothing here writes the record back. A start whose caller read no pull request names it
// (startStep).
func (e *Engine) taskHead(ctx context.Context, tx pgx.Tx, task record.TaskID) (string, error) {
	pr, err := e.store.PullRequestRowOfTask(ctx, tx, task)
	if err != nil {
		return "", err
	}
	return headOf(pr), nil
}

// runHead is where the run ref names stands: the head (headOf) of the pull request the run names
// (record.Run.PullRequest), the own pull request of its branch as its start and each write of that
// branch's pull requests while it was open left it, read as its row alone; "" where it names none.
// An end that names no commit of its own ends there (endRun), so a pull request linked, of another
// repository or of a later task of the branch never names the end of a run that did not work it.
func (e *Engine) runHead(ctx context.Context, tx pgx.Tx, ref record.StepRef) (string, error) {
	run, found, err := e.store.Run(ctx, tx, ref)
	if err != nil || !found || run.PullRequest == nil {
		return "", err
	}
	pr, err := e.store.PullRequestRowByNumber(ctx, tx, run.PullRequest.Repo, run.PullRequest.Number)
	if err != nil {
		return "", err
	}
	return headOf(pr), nil
}

// StartStepRecord writes the start of the step each task of issue stands in on its walk
// (standingStep), under the agent that step names (startNamedStep): admission's promotion of a
// member whose phase worker it does not start (admit's startMidPhaseMembers), whose step starts
// again all the same. A step whose open run is of the issue's own generation goes on, and nothing
// is written: a role the promotion found already started for this run (workflow.StartFor), or a
// member held from merging whose tree is admitted again, whose merge step the linger left open
// (beginLinger) and whose retry goes on with it. A second start there would open a second run of
// the place while the one before it has no end, which the store refuses. A
// run still open at an earlier generation is another run's: a member held from merging and then
// handed over at the linger's close stands at the generation its readmit raised, while the settle
// that ends its old merge runs only at the fact's end, so the start goes on, and its own settle
// (settleStart) ends that old run before it opens the new one. A member its plan holds starts no
// step (standingStep): its stopped task runs again only when a later version of the plan starts
// the task at its first step, and a parent held for its children has started no retro. The step at
// the place of a task whose start the fact holds for the workflow core (a promotion's start of its
// phase worker, StartPromotedWorker's hand-off) gets no run here: the core's entry opens that run,
// through the carrier of the start it owes (StartHandedStep), and a run opened here first would be
// ended as over by the settle before that start and leave the start two runs (the copy's
// HandOffUnopened). The core's start opens the step at the task's place alone, so a later
// step of a join the task stands at still starts here, as the run of a step no core start opens.
// Each task is read on its own scope (scopes). A task that stands at a join starts each step of it
// that has no open run (standingSteps), each later one on its own view (TaskScope.of) with that
// step's run.
func (e *Engine) StartStepRecord(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	scopes, err := e.scopes(ctx, tx, issue)
	if err != nil {
		return err
	}
	handed, _ := ctx.Value(factRunsKey{}).(*factRuns)
	var runs []record.Run
	read := false
	for _, s := range scopes {
		for _, step := range standingSteps(s) {
			view := s.of(claim.Role(step.role))
			if handed != nil && handed.handsOffAt(issue.Key, s.walk.Task, view.walk.Place) {
				continue
			}
			if view.walk.Place != s.walk.Place {
				// A later step of the join runs a run of its own at its own place, which the
				// scope of the task (scopes) does not hold: read it for the view.
				if !read {
					if runs, err = e.store.OpenRuns(ctx, tx, []string{issue.Key}); err != nil {
						return err
					}
					read = true
				}
				view.attachRun(runs)
			}
			if view.run.Kind() != "" {
				continue
			}
			if err := e.startNamedStep(ctx, tx, view, step, taskPull{}); err != nil {
				return err
			}
		}
	}
	return nil
}

// splitAtProfile applies an actual process-start fact (intake.ClaimLaunched), never a ready or a
// candidate spec. A changed-profile launch stops the agent's open run and starts the same logical
// step again. It changes no phase, task, phase entry or retry budget. An unchanged-profile launch
// stays in its run, including a same-session Oh My Pi relaunch.
//
// The old run ends stopped, not passed, and excludes the new launch's calls. The new run starts
// from zero at the actual launch generation, before its registration, so a launch that dies before
// ready still has its own record. Both writes use the existing start/end-once machinery and the
// same issue, task, place, role and agent. Unknown old profiles stay unknown on the old record;
// only the comparison treats them as legacy, the roles those releases ran.
func (e *Engine) splitAtProfile(ctx context.Context, tx pgx.Tx, issue record.Issue, token claim.Token, launch uint64) error {
	if token == "" || launch == 0 || !recordsSteps(issue) {
		return nil
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(runs, func(run record.Run) bool {
		return run.Claim == token && run.Ref.Generation() == issue.Generation
	}) {
		return nil
	}
	launches, err := e.store.AgentLaunches(ctx, tx, token, 0)
	if err != nil {
		return err
	}
	actual := launches.At(launch)
	if actual == nil {
		return nil
	}
	for _, run := range runs {
		if run.Claim != token || run.Ref.Generation() != issue.Generation {
			continue
		}
		var switched uint64
		var previous string
		if run.StartTotals != nil {
			if run.StartTotals.Generation >= launch {
				continue
			}
			now := launches
			now.Generation, now.Live = launch, true
			switched = switchedAt(*run.StartTotals, now)
			previous = runProfile(*run.StartTotals, now)
		} else {
			// An upgraded run kept no launch bounds. Only its claim's current launch can
			// split it; replaying an older row must not invent an earlier boundary.
			if launches.Generation != launch {
				continue
			}
			for _, row := range launches.Launches {
				if row.Generation < launch {
					previous = row.Profile
				}
			}
			if profileRoles(previous) != profileRoles(actual.Profile) {
				switched = launch
			}
		}
		if switched == 0 {
			continue
		}
		if run.Kept.ID == "" {
			return fmt.Errorf("split the run of %s at %s/%s/%d: no kept start", issue.Key, run.Ref.Task(), run.Ref.Kind(), run.Ref.Position())
		}
		// Open runs include a retro after the issue's close. Its kept identity still names
		// the logical step even when the issue no longer stands on that step's walk.
		ref, err := e.startAgainAt(ctx, tx, issue, run, StepEnd{Result: ResultStopped, before: switched})
		if err != nil {
			return err
		}
		// The launch row already exists but the claim's locator need not be written yet.
		if err := e.store.KeepStartTotals(ctx, tx, ref,
			record.StartTotals{Generation: launch, FromZero: launch}); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a relaunch on another role profile ends its agent's run and starts the step again",
			"issue", issue.Key, "task", run.Ref.Task().String(), "kind", run.Ref.Kind(), "place", run.Ref.Position(), "agent", token,
			"launch", launch, "switchedAt", switched, "runProfile", previous, "launchProfile", actual.Profile)
	}
	return nil
}

// startAgainAt restarts an open run's logical step under its stored claim, entry and pull request.
// Its settle ends the old run with end; no other run of this fact inherits that end. The new run is
// another attempt with a record of its own, so the entry it keeps names its request in place of
// the ended run's (withRequestReplaced), and every later send of that entry names the new record.
func (e *Engine) startAgainAt(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.Run, end StepEnd) (record.StepRef, error) {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return record.StepRef{}, err
	}
	pull, err := e.store.PullRequestRowOfRun(ctx, tx, run.Ref)
	if err != nil {
		return record.StepRef{}, err
	}
	at := runAt{issue: run.Ref.Issue(), generation: run.Ref.Generation(), place: run.Ref.Place()}
	runs.ends[at] = end
	defer delete(runs.ends, at)
	// A retro can outlive the plan's standing. The run supplies its own typed task identity.
	s := TaskScope{issue: issue, taskID: run.Ref.Task(), run: run.Ref}
	step := runStanding(run)
	request, err := e.nextStepRequest(ctx, tx, issue, step.place)
	if err != nil {
		return record.StepRef{}, err
	}
	entry := run.Entry
	entry.Task = withRequestReplaced(entry.Task, runRequest(run.Ref), request)
	if err := e.startStep(ctx, tx, &s, step, run.Claim, entry, decidedPull(pull)); err != nil {
		return record.StepRef{}, err
	}
	if opened := stepRequest(issue.Key, issue.Generation, step.place, s.run.Starts()); opened != request {
		return record.StepRef{}, fmt.Errorf("start %s %s again: its entry names the request %s, but its start opened the run of %s", issue.Key, step.place.Task, request, opened)
	}
	return s.run, nil
}

// runStanding is the step run is a run of, as the run itself names it: its place, which holds its
// task, its role and its type, whatever the plan in force says of that task.
func runStanding(run record.Run) standing {
	return standing{place: run.Ref.Place(), role: stepRole(run.Kept.Role), typ: plan.Type(run.Kept.Type)}
}

// profileRoles is the roles a launch whose row names profile ran: legacy for a row that names
// none, which every launch before the profile ran (runtime.LegacyRoleProfile).
func profileRoles(profile string) string {
	return cmp.Or(profile, runtime.LegacyRoleProfile)
}
