package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// defaultTask is the id of the one task of an issue whose owner gives no plan, or whose
// experiment's group takes none (plan.DefaultTask): the task of the project's default steps, and
// of today's steps of a run with no plan rows (todaysSteps), under which the steps of each are
// recorded.
const defaultTask = plan.DefaultTask

// StepAgent is what the daemon reads of a step's agent where it writes the step's end, the one
// write of a step's record that names either field (endRun): the session its claim records now,
// and the model that answered it last in that session as `<provider>/<model>`, or the model alone
// when the frame named no provider. Either is "" where the daemon reads none, or reads text outside
// the form of a step's agent text (the daemon's stepAgent), and the end then leaves that field
// out, so the record names none.
type StepAgent struct {
	Session string
	Model   string
}

// stepRole is the role a step's record names, the worker of the step as Dispatch reads it
// ("acceptance" for accepting's architect), a type of its own, so no call can give a step's role,
// its type (plan.Type, "" for a retro or a merge) and its agent, three texts, in another order
// (stepWrite).
type stepRole string

// stepOfWalk is the step w's task runs at place, a place of w's line (Walk.PlaceOf): the role and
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
// of the agent that does its work (stepOfWalk, stepAgent) and the phase it is the step of
// (record.StandsAt).
type standing struct {
	place record.StepPlace
	role  stepRole
	typ   plan.Type
	agent plan.AgentID
	at    phase.Phase
}

// standingStep is the step issue stands in on w, the walk of its run: stepAt the phase it stands
// in (record.StandsAt, so a held issue's is the step of the phase its hold is from). Every writer
// of a step's record takes the step it found, or, for a phase the issue has left, stepAt's
// (reportEndedStep). An issue its plan holds stands in no step (planHold): a stopped task's run
// ended with its stop, and a parent held for its children has not started its retro, so the end
// rule ends the run each stood in (runOver) and no start is made for either.
func standingStep(w Walk, issue record.Issue) (standing, bool) {
	if planHold(issue, w.Stored) {
		return standing{}, false
	}
	return stepAt(w, issue, record.StandsAt(issue))
}

// StandingStepAgent is the role and the agent of the step issue stands in now, on the walk of its
// run as store holds it in tx (readWalk, standingStep): the role that works the step the issue
// stands at (record.StandsAt) and the identity of the agent that does it (stepAgent as started
// names it), "" where the step names no agent of the issue — a walk with no plan rows, a step of
// the key owner, the merge. ok is false where the issue stands in no step at all.
func StandingStepAgent(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) (claim.Role, plan.AgentID, bool, error) {
	w, err := readWalk(ctx, store, tx, issue)
	if err != nil {
		return "", "", false, err
	}
	s, ok := standingStep(w, issue)
	if !ok {
		return "", "", false, nil
	}
	return claim.Role(s.role), s.agent, true, nil
}

// stepAt is the one place that decides the step issue runs at phase at on w, the walk of its run,
// and whether its runs are recorded (placeOnWalk), and false for a phase that runs no step —
// admitted, awaiting a person, held, done, a phase the walk's line does not hold — or a record key
// that is no issue key (recordsSteps).
func stepAt(w Walk, issue record.Issue, at phase.Phase) (standing, bool) {
	s, ok := placeOnWalk(w, at)
	s.at = at
	return s, ok && recordsSteps(issue)
}

// placeOnWalk is the step the run whose walk is w runs while its issue stands in at, as a standing
// with no phase set (stepAt fills it): the place its count of starts is kept under, whose Place is
// its place in the task, its role, its type and the agent that does the work — the step of its one
// task at the place at holds on the task's line (stepOfWalk), under the task's id. An owner's plan
// of `implementer reviewer` records its implementer at step 1 of its own task and has no step 3, 4
// or 5, and a run with no plan rows runs today's steps of the task default (todaysSteps), so an
// issue that ran before plan rows keeps the ids of its records.
func placeOnWalk(w Walk, at phase.Phase) (standing, bool) {
	stands, ok := w.PlaceOf(at)
	if !ok {
		return standing{}, false
	}
	agent, role, typ, ok := stepOfWalk(w, stands)
	if !ok {
		return standing{}, false
	}
	return standing{place: stands.StepPlace(w.Task), role: role, typ: typ, agent: agent}, true
}

// stepAgent is the identity of the agent of the step issue stands in on w, which a start of that
// step's work names (record.SuperviseRequest.Agent): the agent the step the issue stands in carries
// (stepAt at record.StandsAt, so a held issue's is the step of the phase its hold is from,
// stepOfWalk). It is "" for an issue whose key records no steps (recordsSteps), for a walk with no
// plan rows, for the merge and for a step of the key owner, so such a start names no agent and takes
// the session its claim holds.
func stepAgent(w Walk, issue record.Issue) plan.AgentID {
	step, ok := stepAt(w, issue, record.StandsAt(issue))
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
// count of starts of that place (record.Store.StepStarts). The start of the run raises the count
// and the end reads it unchanged, so the two writes compute one id apart, across a restart too,
// and the next start of the same place, which raises the count again, writes another record.
func StepID(issue string, generation uint64, place record.StepPlace, starts int64) string {
	name := fmt.Sprintf("%s/%d/%s/%s/%d/%d", issue, generation, place.Task, place.Kind, place.Place, starts)
	return uuid.NewSHA1(stepRecordNamespace, []byte(name)).String()
}

// StepEnd is how a step ends: its result, the step the work returns to (nil where it returns
// nowhere; a retro's or a merge's place is 0) and the handoff record the ending role's completion
// named ("" for none).
type StepEnd struct {
	Result     StepResult
	ReturnedTo *int
	Report     string
}

// stepStopped is the end of a step that no completion and no move of the table ended: the issue
// left the workflow, its tree lingered, or its run ended under it.
var stepStopped = StepEnd{Result: ResultStopped}

// startStep writes the start of the step issue stands in (record.StandsAt), run by agent: one more
// start counted at its place (record.Store.RaiseStepStarts), and a step record row, committed with
// the start, carrying every identity field and the moment it started, and no session: Dispatch
// keeps the first value it is given of each field and only the end names the model, so the end
// writes the session and the model as one read's pair (endRun). The start first ends each run of
// the issue that is over, the run of its own place among them (settleStart), so the end of the run
// the issue leaves, or that its place held, reaches Dispatch before this start. The record never
// makes the start wait: the row reaches Dispatch on a lane of its own (record.LaneRecord). A phase
// that runs no step and a record key that is no issue key are no step its callers find
// (standingStep). A start of the retro also marks the run's retro started at that moment
// (record.Store.MarkRetroStarted), in the same transaction, so every later close of the run finds
// the retro it had (retroAtClose), a retro after a close included.
func (e *Engine) startStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing, agent claim.Token) error {
	if err := e.settleStart(ctx, tx, issue.Key, step.place); err != nil {
		return err
	}
	// The moment is the one the count of starts keeps, which PostgreSQL holds to the microsecond
	// and the end reads back, so the start and the end write one moment (endRun).
	now := e.now().Truncate(time.Microsecond)
	drawn, err := e.variantOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	write, err := e.store.RaiseStepStarts(ctx, tx, issue.Key, step.place, func(starts int64) record.StepRecord {
		write := stepWrite(issue, drawn, step.place, step.role, step.typ, string(agent), starts)
		write.StartedAt = new(now)
		return write
	})
	if err != nil {
		return err
	}
	if step.place.Kind == record.PlaceRetro {
		if err := e.store.MarkRetroStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, now); err != nil {
			return err
		}
	}
	if err := e.keepStartTotals(ctx, tx, issue.Key, step.place, &write); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, write)
}

// endStep writes the end of the run of the step before stands in (record.StandsAt, so a held issue
// ends the step of the phase its hold is from) on w, the walk of that run, before being the issue
// as it stood in that run. It writes the end of each run a step of its walk holds, and the fact's
// settle is its one caller (settleRuns), which decides that an open run is over and reads w at the
// run's own generation, so the end of a run the fact left names the step of that run's plan; a
// run no step of that walk holds is ended from its kept start instead (endOffWalk). The record is
// the one its start wrote: the same generation and the count of starts unchanged, and the agent
// and the moment that start wrote, so the two writes agree whichever reaches Dispatch first. A
// run no start of this release counted has an open row from the daemon's boot
// (OpenUncountedRuns), which wrote the count and the agent its start would have named, so its end
// is written the same way. endRun writes it. A phase that runs no step writes nothing, and neither
// does a record key that is no issue key (recordsSteps).
func (e *Engine) endStep(ctx context.Context, tx pgx.Tx, before record.Issue, w Walk, end StepEnd) error {
	step, ok := standingStep(w, before)
	if !ok {
		return nil
	}
	drawn, err := e.variantOf(ctx, tx, before.Key)
	if err != nil {
		return err
	}
	_, err = e.endRun(ctx, tx, before.Key, step.place, end, func(start record.StepStart) record.StepRecord {
		return stepWrite(before, drawn, step.place, step.role, step.typ, start.Agent, start.Starts)
	})
	return err
}

// endRun is the one writer of the end of a run, the run at place on issue, for both of its callers:
// endStep, for a run a step of its walk holds, and endOffWalk, for a run on no step of it. Each
// gives identity, which builds the record's identity from the start the end reads. One run gets one
// end: endRun marks the run ended in the store, in its own transaction (record.Store.EndStepStart),
// and an end of a run already marked writes nothing and answers false. The end carries that
// identity, the moment the start wrote, the moment now, end's fields, and the session and the model
// of one read of the start's agent now, the only write that names either (startStep).
// It also carries the set model and the answers the reads of the run's agent give (writeCounts).
func (e *Engine) endRun(ctx context.Context, tx pgx.Tx, issue string, place record.StepPlace, end StepEnd, identity func(start record.StepStart) record.StepRecord) (bool, error) {
	start, ended, err := e.store.EndStepStart(ctx, tx, issue, place)
	if err != nil || !ended {
		return false, err
	}
	write := identity(start)
	if !start.StartedAt.IsZero() {
		write.StartedAt = new(start.StartedAt)
	}
	write.EndedAt, write.Result, write.ReturnedTo = new(e.now()), new(string(end.Result)), end.ReturnedTo
	if end.Report != "" {
		write.Report = new(end.Report)
	}
	read := e.readAgent(ctx, tx, claim.Token(start.Agent))
	if read.Session != "" {
		write.Session = new(read.Session)
	}
	if read.Model != "" {
		write.Model = new(read.Model)
	}
	if err := e.writeCounts(ctx, tx, issue, place, start, &write); err != nil {
		return false, err
	}
	return true, e.enqueue(ctx, tx, issue, write)
}

// reportEndedStep writes report, the handoff a role's completion of at named, onto the record of
// the run of at's step that ended before that completion landed: a review the review event moved
// on, whose end the transition wrote with no report, since the reviewer had not completed yet. A
// record's report is the handoff the ending role's completion named, whichever of the two lands
// first. The run is the latest of at's place on the walk of issue's run (stepAt), ended, since the
// issue has left at and no start of it came since (handoff's current). The write carries the run's
// identity and the report alone, and Dispatch writes each field once, so it and the end merge in
// either order (record.StepRecord). A completion that names no handoff writes nothing, and neither
// does a place whose latest run is not marked ended (record.RunEnded) — none ran, one is open, or
// one an earlier release started after a rollback, whose record this release has not written — nor
// a record key that is no issue key.
func (e *Engine) reportEndedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase, report string) error {
	if report == "" {
		return nil
	}
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return err
	}
	step, ok := stepAt(w, issue, at)
	if !ok {
		return nil
	}
	latest, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil || latest.Run != record.RunEnded {
		return err
	}
	drawn, err := e.variantOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	write := stepWrite(issue, drawn, step.place, step.role, step.typ, latest.Agent, latest.Starts)
	write.Report = new(report)
	return e.enqueue(ctx, tx, issue.Key, write)
}

// recordsSteps says whether issue's steps are recorded: its key is an issue key, which every key
// Dispatch gives is, and so names claims (claim.NewToken) and an issue the route can hold. The
// record has keys that are none only where a test wrote them, and those have no claims either,
// as the promotion's own walk passes over them (admit's startMidPhaseMembers).
func recordsSteps(issue record.Issue) bool { return claim.IsIssueKey(issue.Key) }

// upgradedStart is the agent and the moment of the start of a step at that no start of this
// release counted, which ran under the release before: the agent its start would have named
// (startAgent, so accepting's is the issue's own architect, record.OwnerClaim), and the
// moment its phase worker's entry was raised. Accepting's architect raises no entry, and so the
// moment is unknown there. A merge whose merger's entry this visit to merging did not raise is one
// GitHub had already made when the issue reached merging, which started no merger: an entry never
// raised, or one raised before the retro's completion that brought the issue there, the one move
// into merging (the table's retro row), which is an earlier visit's. w is the walk of issue's run
// as the caller read it, and the rows of both roles are read once.
func (e *Engine) upgradedStart(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, at phase.Phase) (claim.Token, time.Time, error) {
	worker := issue.WorkerAt(at)
	if worker == claim.RoleArchitect {
		agent, err := e.startAgent(ctx, tx, issue, w, at)
		return agent, time.Time{}, err
	}
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return "", time.Time{}, err
	}
	row := phaseRowIn(rows, issue, w, worker)
	if at == phase.Merging {
		// The retro's completion is recorded on the row of the role that works the retro, its row
		// at the retro.
		retro := phaseRowIn(rows, issue, w, phase.RoleFor(phase.Retro))
		if row.EntryRaisedAt.IsZero() || row.EntryRaisedAt.Before(retro.CompletedAt) {
			return "", time.Time{}, nil
		}
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", time.Time{}, err
	}
	agent, err := record.WorkerClaim(project, issue.Key, worker, rows)
	return agent, row.EntryRaisedAt.UTC(), err
}

// startAgent is the agent a start of the step issue stands in at names: for accepting, the
// owner of the acceptance, the issue's own architect (record.OwnerClaim), nobody for a merge
// GitHub has already made, where no merger starts, and the claim the phase's step on w runs as
// otherwise (stepTokenOf for a planned non-owner step, the role's own token else).
//
// The owner is the issue's own architect whether its claim holds its role or not: the acceptance
// is that architect's step, the owner-step that tells it goes to that architect alone and waits
// for its claim (the daemon's noticeArchitect), and the claim's failure at the acceptance starts
// it again at once (restartFailedOwner). So the record of a child's acceptance never names an
// architect above the child, which keeps sign_off and request_backward_move on the child in
// accepting all the same. It is the one place both a start of accepting and the boot's open of a
// run of accepting no start counted (upgradedStart) read.
func (e *Engine) startAgent(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, at phase.Phase) (claim.Token, error) {
	switch at {
	case phase.Accepting:
		return record.OwnerClaim(issue)
	case phase.Merging:
		standing := issue
		standing.Phase = at
		merged, err := PhaseFinished(ctx, e.store, tx, standing)
		if err != nil || merged {
			return "", err
		}
	}
	worker := issue.WorkerAt(at)
	if place, ok := w.PlaceOf(at); ok {
		step, planned := stepOf(w, place)
		return stepRunsOn(issue, worker, step, planned)
	}
	return stepClaim(issue, issue.Key, worker)
}

// agentOf is the name of the agent that works place on w (record.PlaceAgent, over the plan step
// stepOf finds for it).
func agentOf(w Walk, place record.TaskPlace) claim.Agent {
	step, planned := stepOf(w, place)
	return record.PlaceAgent(step, planned, record.PhaseAt(w.Line, place, record.TaskRunning))
}

// stepRunsOn is the claim the step a role enters runs on, the one rule startAgent and entryClaim
// share (PlanStep.RunsAsAgent): the step's own token where the step is planned and not the key
// owner's (stepTokenOf — a second agent of a role on its own numbered claim, a keyed agent of
// another role on that role's own claim), and the role's own token (stepClaim) otherwise. step and
// planned are stepOf's read of the place the role stands at.
func stepRunsOn(issue record.Issue, role claim.Role, step record.PlanStep, planned bool) (claim.Token, error) {
	if planned && !step.PlanAgent().Owner() {
		return stepTokenOf(issue, step)
	}
	return stepClaim(issue, issue.Key, role)
}

// entryClaim is the claim role's row names and the agent of the step role enters on w, the walk of
// issue's run, for an issue that records steps: it reads the step at the place the issue stands in.
// token is the claim the step runs on (stepRunsOn, the one rule PlanStep.RunsAsAgent states,
// shared with startAgent), and agent the name that works the place (agentOf, record.PlaceAgent).
// enter names token on the row (claimNamed yields "" for the role's own), so a claim an earlier
// step or version left never stays on a row whose step the role's own claim works.
func entryClaim(issue record.Issue, w Walk, role claim.Role) (claim.Token, claim.Agent, error) {
	place, placed := w.PlaceOf(record.StandsAt(issue))
	if !placed {
		token, err := stepClaim(issue, issue.Key, role)
		return token, claim.RoleAgentName(role), err
	}
	step, planned := stepOf(w, place)
	token, err := stepRunsOn(issue, role, step, planned)
	if err != nil {
		return "", "", err
	}
	return token, agentOf(w, place), nil
}

// stepOf is the plan step whose agent works place on w, and whether the walk holds one: the step
// at the place of a step (record.StepAt), and for the retro the task's last step of the type
// implementation, which runs it, as the read of an issue's running steps finds it
// (pods.RunningColumn). A run with no plan rows holds none.
func stepOf(w Walk, place record.TaskPlace) (record.PlanStep, bool) {
	if !w.Stored {
		return record.PlanStep{}, false
	}
	switch place.Kind {
	case record.PlaceStep:
		return record.StepAt(w.Steps, place)
	case record.PlaceRetro:
		for i := len(w.Steps) - 1; i >= 0; i-- {
			if w.Steps[i].Type == plan.TypeImplementation {
				return w.Steps[i], true
			}
		}
	}
	return record.PlanStep{}, false
}

// baselineTold writes, at the start of a step of w, the walk of issue's run, the record of what
// agent, that step's agent, took of the approved design by the fresh agent's rule
// (record.Store.BaselineAgentTold): a phase worker's entry (enter) and the start of an accepting
// step, whose architect holds the issue in the holder form (startStandingStep). token is the claim
// of the step's agent, "" where none is named (a record key that is no issue key). The agent's
// record stays where it was written for the session that claim records now, or for none: an agent
// that comes back to its task keeps what it took, and is owed what its own record lacks. Otherwise
// the agent is fresh, and its record is written from what the agent of its task's step that ran
// last before it took.
//
// The session is the one token's claim records (record.Store.ClaimSession). A step of the key
// owner names no agent of the issue, so its record, the issue's own (record.DesignTold.Agent ""),
// names no session. The agent before it is read from the task's step records of the issue's
// generation (record.Store.StepRuns): the agent of the place whose latest start came last, among
// the places another agent works.
func (e *Engine) baselineTold(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, agent claim.Agent, token claim.Token) error {
	told := record.ToldAgent{Name: agent}
	if token != "" && told.Name != "" {
		session, err := e.store.ClaimSession(ctx, tx, token)
		if err != nil {
			return err
		}
		told.Session = session
	}
	told.BeforeOf = func() (claim.Agent, error) {
		runs, err := e.store.StepRuns(ctx, tx, []string{issue.Key})
		if err != nil {
			return "", err
		}
		var before claim.Agent
		var last time.Time
		for _, run := range runs {
			if run.Place.Task != w.Task || run.Generation != issue.Generation || run.StartedAt.IsZero() || !run.StartedAt.After(last) {
				continue
			}
			if ran := agentOf(w, record.TaskPlace{Kind: run.Place.Kind, Position: run.Place.Place}); ran != told.Name {
				before, last = ran, run.StartedAt
			}
		}
		return before, nil
	}
	return e.store.BaselineAgentTold(ctx, tx, issue.Key, told, issue.Tree, e.now())
}

// startNamedStep writes the start of step, the step issue stands in on w, the walk of its run
// (standingStep), under the agent that step names (startAgent), the one place that decides who
// runs a start no phase worker's entry names: a move into accepting, whose role is the architect,
// for which start starts no worker, or into a merge GitHub has already made, which nobody runs and
// whose close ends it (transition), and admission's promotion of a member whose worker it does not
// start (StartStepRecord). The architect of an accepting step holds the issue in the holder form,
// so the start of that step writes the record of its agent by the fresh agent's rule, as a phase
// worker's entry does (baselineTold): the architect's news of the issue is weighed on that record
// and raises it alone.
func (e *Engine) startNamedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, step standing) error {
	agent, err := e.startAgent(ctx, tx, issue, w, step.at)
	if err != nil {
		return err
	}
	if step.at == phase.Accepting {
		place := record.TaskPlace{Kind: step.place.Kind, Position: step.place.Place}
		if err := e.baselineTold(ctx, tx, issue, w, agentOf(w, place), agent); err != nil {
			return err
		}
	}
	return e.startStep(ctx, tx, issue, step, agent)
}

// stepClaim is the claim token of role on key, in issue's project.
func stepClaim(issue record.Issue, key string, role claim.Role) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return claim.NewToken(project, key, role)
}

// stepTokenOf is the claim token the start of step, a planned step of issue that is not the key
// owner's, runs that step on (record.StepToken under issue's project token): the token of the name
// its claim runs on. The claim a step runs on is the one rule PlanStep.RunsAsAgent states
// (record.StepToken reads it), so a second agent of a role runs on a claim and in a session of its
// own.
func stepTokenOf(issue record.Issue, step record.PlanStep) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return record.StepToken(project, issue.Key, step)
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
// it into to with handoff as the completion's row: endOf's result, the place of to's step on w,
// the walk of the issue's run, where the work goes back (placeOnWalk), and the handoff record
// handoff names when its role is the role of from's phase. Its one caller names it for the step it
// found the issue in (nameMoveEnd), so from runs a step, whose phase has a role, and a completion
// of no role names no report.
func endOfTransition(w Walk, trigger TriggerKind, from, to phase.Phase, handoff record.PhaseRow) StepEnd {
	result, returns := endOf(trigger)
	end := StepEnd{Result: result}
	if into, ok := placeOnWalk(w, to); returns && ok {
		end.ReturnedTo = new(into.place.Place)
	}
	if handoff.Role == phase.RoleFor(from) {
		end.Report = handoff.HandoffRecord
	}
	return end
}

// StartStepRecord writes the start of the step issue stands in on the walk of its run
// (standingStep), under the agent that step names (startNamedStep): admission's promotion of a
// member whose phase worker it does not start (admit's startMidPhaseMembers), whose step starts
// again all the same. A step whose latest run is still open at the issue's own generation goes
// on, and nothing is written: a role the promotion found already started for this run
// (workflow.StartFor), or a member held from merging whose tree is admitted again, whose merge
// step the linger left open (beginLinger) and whose retry goes on with it. A second start there
// would open a run while the one before it has no end, and the count would leave that one none. A
// run still open at an earlier generation is another run's: a member held from merging and then
// handed over at the linger's close stands at the generation its readmit raised, while the settle
// that ends its old merge runs only at the fact's end, so the start goes on, and its own settle
// (settleStart) ends that old run before it opens the new one. A member its plan holds starts no
// step (standingStep): its stopped task runs again only when a later version of the plan starts
// the task at its first step, and a parent held for its children has started no retro.
func (e *Engine) StartStepRecord(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return err
	}
	step, ok := standingStep(w, issue)
	if !ok {
		return nil
	}
	runs, err := e.store.StepRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.Place == step.place && run.Run == record.RunOpen && run.Generation == issue.Generation {
			return nil
		}
	}
	return e.startNamedStep(ctx, tx, issue, w, step)
}
