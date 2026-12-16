package workflowcore

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// EventsRunner is the workflow core's runner (Runner) as the engine's handlers and settle reach
// it: an apply in the transaction they hold open (corerun.Runner.ApplyIn), and the state an apply
// loads, read and never written (corerun.Runner.StateIn), which a judgement before the apply reads.
type EventsRunner interface {
	ApplyIn(ctx context.Context, tx pgx.Tx, subject, key string, e composed.WorkflowEvent) (corerun.Result[composed.WorkflowEffect], error)
	StateIn(ctx context.Context, tx pgx.Tx, subject string, e composed.WorkflowEvent) (composed.WorkflowState, error)
}

// Events is the workflow core's runner as the engine reaches it (the engine's CoreEvents): each
// event is applied to its issue's state in the transaction of the engine's fact, after that fact's
// writes, inside the fact, which settles it.
type Events struct {
	runner EventsRunner
	core   Core
}

// NewEvents is the door of the engine to runner, the runner of c (Runner), which reads the issue
// and converts what the engine names through c.
func NewEvents(runner EventsRunner, c Core) Events {
	return Events{runner: runner, core: c}
}

// PullRequest applies the core's pull_request event under key to issue: pr, as the handler wrote
// it, opened, reopened or moved while task stands in implementing; own says pr is the task's own
// pull request, and tells that a head other than the commit of the implementer's held completion is
// told to the architect. at is GitHub's clock of the fact that observed pr, the event's source
// time.
func (e Events) PullRequest(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest, own, tells bool, at time.Time) error {
	stood, err := e.core.issue(ctx, tx, issue)
	if err != nil {
		return err
	}
	read := e.core.pullRequestOf(stood, pr)
	if _, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, workflow.NewPullRequest(TimeOf(at), workflow.PullRequestEvent{Task: task, PullRequest: read,
		Own: own, Tells: tells}))); err != nil {
		return fmt.Errorf("apply the pull request event of %s#%d to %s: %w", pr.Repo, pr.Number, issue, err)
	}
	return nil
}

// Settle has the core settle what a fact of the engine left of issue's own objects, in the fact's
// transaction: first each step of the issue that waits for its agent on no wait of the core's (a
// wait a re-admission carried to the issue's generation, or one an earlier release of the engine
// wrote) is handed to the core as the engine's start hands a busy start (AwaitAgent), so the core
// holds every wait for an agent; then the core's settle (workflow.NewSettle: the attestation settle,
// the end of the issue's own runs that are over, the release of its own retro held for its
// children, the join of its own carried join waits); then the hand-on of each agent the fact freed
// (workflow.NewAgentAvailable at the issue's generation). An issue the record does not hold has
// nothing to settle, and neither has a record key that is no issue key: it records no step (the
// engine's recordsSteps), and the core loads no state of it, whose claims it names by the key. key
// names the fact's settle of issue; the events spend no key (Core.Spent). Each event's source time
// is the engine's clock as it raises them (Engine.Now).
func (e Events) Settle(ctx context.Context, tx pgx.Tx, issue, key string) error {
	if !claim.IsIssueKey(issue) {
		return nil
	}
	stood, err := e.core.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil {
		return err
	}
	if err := e.adoptWaits(ctx, tx, *stood, key); err != nil {
		return err
	}
	now := TimeOf(e.core.flow.Now())
	if _, err := e.runner.ApplyIn(ctx, tx, issue, key+":settle", Event(issue, workflow.NewSettle(now))); err != nil {
		return fmt.Errorf("settle %s: %w", issue, err)
	}
	if _, err := e.runner.ApplyIn(ctx, tx, issue, key+":agent_available", Event(issue, workflow.NewAgentAvailable(now, int64(stood.Generation)))); err != nil {
		return fmt.Errorf("hand on the agents %s's fact freed: %w", issue, err)
	}
	return nil
}

// SettleStart has the core end the issue's own runs that are over before a start of task's step at
// place (place a record.TaskPlace, the step the start begins at), in the fact's transaction
// (workflow.NewSettleStart): the run of that place among them, whatever its generation and its open
// retro, so the end of the run the issue leaves, or that its place held, reaches Dispatch before the
// start. place is mapped to the core's place on the task's line of the issue's plan in force (0 for a
// place that line does not hold), as the loader maps a run's place. An issue the record does not
// hold ends nothing, nor does a record key that is no issue key, which records no step. key names
// the start; the event spends no key (Core.Spent). Its source time is the engine's clock (Engine.Now).
func (e Events) SettleStart(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace) error {
	if !claim.IsIssueKey(issue) {
		return nil
	}
	stood, err := e.core.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil {
		return err
	}
	stored, err := e.core.store.Plan(ctx, tx, issue, stood.Generation)
	if err != nil {
		return err
	}
	l, ok := lineOfRun(linesOf(stored), task)
	at, name := int64(0), task
	if ok {
		at, name = l.place(place), l.task.Task
	}
	if _, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, workflow.NewSettleStart(TimeOf(e.core.flow.Now()), name, at))); err != nil {
		return fmt.Errorf("settle %s before the start of task %s: %w", issue, task, err)
	}
	return nil
}

// SignOff applies the owner's sign-off of task of issue, "" where the call names none, under key,
// in the fact's transaction (workflow.NewSignOff): the core judges it as the sign_off route judged
// it (JudgeSignOff), and answers its refusal; otherwise the acceptance's sign-off is written (Save)
// and the task moves where the settle's sign-off pass moves it, its start carried as any move's.
// The event spends no key (Core.Spent). Its source time is the engine's clock (Engine.Now).
func (e Events) SignOff(ctx context.Context, tx pgx.Tx, issue, key, task string) (*intake.Refusal, error) {
	result, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, workflow.NewSignOff(TimeOf(e.core.flow.Now()), task)))
	if err != nil {
		return nil, fmt.Errorf("apply the sign-off of %s: %w", issue, err)
	}
	for _, effect := range result.Effects {
		if effect.Part == composed.PartWorkflow && effect.Workflow.Kind == workflow.EffectRefuse {
			return refusalOf(effect.Workflow.Refuse), nil
		}
	}
	return nil, nil
}

// JudgeSignOff is the core's judgement of the owner's sign-off of task of issue, "" where the call
// names none, on the state the record holds in tx, loaded as the sign_off event's apply loads it,
// its kept effects among it (corerun.Runner.StateIn), and never written
// (workflow.SignOffJudgement, the judgement the sign_off event applies): its refusal, or else the
// task it accepts.
func (e Events) JudgeSignOff(ctx context.Context, tx pgx.Tx, issue, task string) (*intake.Refusal, string, error) {
	state, err := e.runner.StateIn(ctx, tx, issue, Event(issue, workflow.NewSignOff(TimeOf(e.core.flow.Now()), task)))
	if err != nil {
		return nil, "", fmt.Errorf("judge the sign-off of %s: %w", issue, err)
	}
	if len(state.Issues) != 1 {
		return nil, "", fmt.Errorf("judge the sign-off of %s: the load holds %d issues, want 1", issue, len(state.Issues))
	}
	s := state.Issues[0]
	refusal, accepted := workflow.SignOffJudgement(s, task)
	if refusal != nil {
		return refusalOf(*refusal), "", nil
	}
	return nil, accepted, nil
}

// refusalOf is the core's refusal r as the fact answers it.
func refusalOf(r workflow.Refusal) *intake.Refusal {
	return &intake.Refusal{Status: int(r.Status), Code: r.Code, Message: r.Words}
}

// adoptWaits hands the core each step of issue that waits for its agent at the issue's generation
// on no wait the core holds open (ownsWait: its row's mark names no start obligation the project's
// table holds open for that step, the mark 0 of a wait the core never opened among them), with the
// start its row keeps (record.PlanTask.WaitedStart) as its begun start: the core takes it onto its
// one wait for that agent, keeping the moment that step began to wait. A mark whose obligation is
// gone would otherwise leave the step waiting on a wait nobody holds.
func (e Events) adoptWaits(ctx context.Context, tx pgx.Tx, issue record.Issue, key string) error {
	waiters, err := e.core.store.AgentWaiters(ctx, tx, issue.Key, issue.Generation)
	if err != nil || len(waiters) == 0 {
		return err
	}
	stored, err := e.core.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	obligations, err := startObligations(ctx, tx, issue)
	if err != nil {
		return err
	}
	lines := linesOf(stored)
	for _, w := range waiters {
		row, ok := stored.TaskOf(w.Task)
		l, onLine := lineOf(lines, w.Task)
		at := l.place(w.Place)
		if !ok || !onLine || at < 1 || at > int64(len(l.phases)) {
			continue
		}
		start, err := e.core.agentStart(issue, l, at)
		if err != nil {
			return err
		}
		if ownsWait(obligations, issue, start, w.AgentWaitEffect) {
			continue
		}
		if err := e.AwaitAgent(ctx, tx, issue.Key, key+":adopt:"+w.Task, w.Task, w.Place, row.StartMovedBack, row.StartReason, row.WaitedStart); err != nil {
			return err
		}
	}
	return nil
}

// ownsWait says whether mark, the mark a step's row keeps of the core's wait for its agent, names a
// start obligation the project's table holds open for that step of issue at its generation, as the
// loader reads a wait the core owns (agentWaiters).
func ownsWait(obligations []startObligation, issue record.Issue, start workflow.Owe, mark int64) bool {
	subject := fmt.Sprintf("%s/%s/%d/%s/agent-wait", issue.Key, start.Task, start.Place, start.Role)
	return mark > 0 && slices.ContainsFunc(obligations, func(o startObligation) bool {
		return o.episode == mark && o.subject == subject && o.generation == issue.Generation
	})
}

// AwaitAgent hands the core the start of task's step at place of issue that the engine's start
// found the step's agent busy for (the engine's agentBusyFor), in the transaction of the engine's
// fact: the core takes it onto its one wait for that agent (workflow.NewAwaitAgent), opening that
// wait's start obligation where it holds none for it yet, and the wait's carrier keeps begun, the
// start whole as the engine would have made it, on the task's row with the wait's mark and moment
// (keepAgentWait), for the start after the wait. The start's claim, role and phase are those of the
// step at place on the task's line as the core reads it, its move back and reason the start's. The
// event's source time is the engine's clock (Engine.Now).
func (e Events) AwaitAgent(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, movedBack bool, reason string,
	begun record.WaitedStart) error {
	stood, err := e.core.issue(ctx, tx, issue)
	if err != nil {
		return err
	}
	stored, err := e.core.store.Plan(ctx, tx, issue, stood.Generation)
	if err != nil {
		return err
	}
	l, ok := lineOf(linesOf(stored), task)
	if !ok || !l.planned {
		return fmt.Errorf("hand the busy start of task %s of %s to the workflow core: its plan holds no such task", task, issue)
	}
	start, err := e.core.agentStart(stood, l, l.place(place))
	if err != nil {
		return err
	}
	start.MovedBack, start.Reason = movedBack, reason
	ctx = context.WithValue(ctx, handOffKey{}, handOff{issue: issue, task: task, place: start.Place, begun: begun})
	if _, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, workflow.NewAwaitAgent(TimeOf(e.core.flow.Now()), start))); err != nil {
		return fmt.Errorf("hand the busy start of task %s of %s to the workflow core: %w", task, issue, err)
	}
	return nil
}

// agentStart is the start of l's step at the core's place at as the core names it (workflow.Owe):
// its claim (the core's claimOf: the line step's, but the issue's own architect's at the retro of a
// task its owner does), role, task, place and phase.
func (c Core) agentStart(issue record.Issue, l line, at int64) (workflow.Owe, error) {
	if at < 1 || at > int64(len(l.phases)) {
		return workflow.Owe{}, fmt.Errorf("hand the busy start of task %s of %s to the workflow core: its line holds no such place", l.task.Task, issue.Key)
	}
	steps, err := l.lineSteps(issue.Project, issue.Key)
	if err != nil {
		return workflow.Owe{}, err
	}
	step := steps[at-1]
	claimed, err := claimAt(issue, l, step)
	if err != nil {
		return workflow.Owe{}, err
	}
	return workflow.Owe{Claim: claimed, Role: step.Role, Task: l.task.Task, Place: at, Phase: step.Phase}, nil
}

// claimAt is the claim a start of step, a step of l's line, runs on as the core reads it (its
// claimOf): the line step's, but at the retro of a task whose owner does it, the issue's own
// architect's.
func claimAt(issue record.Issue, l line, step workflow.LineStep) (string, error) {
	if step.Phase != workflow.Retro || !record.OwnersRetro(l.steps) {
		return step.Claim, nil
	}
	own, err := record.OwnerClaim(issue)
	return string(own), err
}

// handOffKey is the context key of the busy start an AwaitAgent hands the core.
type handOffKey struct{}

// handOff is the busy start an AwaitAgent hands the core: its issue, task and the core's place,
// and begun, the start whole, which the wait's carrier keeps on the task's row (keepAgentWait).
type handOff struct {
	issue string
	task  string
	place int64
	begun record.WaitedStart
}

// handedOff is the busy start ctx's AwaitAgent hands the core for o's task and place of subject.
func handedOff(ctx context.Context, subject string, o workflow.Owe) (handOff, bool) {
	h, ok := ctx.Value(handOffKey{}).(handOff)
	return h, ok && h.issue == subject && h.task == o.Task && h.place == o.Place
}
