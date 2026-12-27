package workflowcore

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type EventsRunner interface {
	ApplyIn(ctx context.Context, tx pgx.Tx, subject, key string, e composed.WorkflowEvent) (corerun.Result[composed.WorkflowEffect], error)
	StateIn(ctx context.Context, tx pgx.Tx, subject string, e composed.WorkflowEvent) (composed.WorkflowState, error)
}

type Events struct {
	runner EventsRunner
	core   Core
}

func NewEvents(runner EventsRunner, c Core) Events {
	return Events{runner: runner, core: c}
}

func (e Events) PullRequest(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest, at time.Time) error {
	stood, err := e.core.issue(ctx, tx, issue)
	if err != nil {
		return err
	}
	stored, err := e.core.storedPullRequest(ctx, tx, pr)
	if err != nil {
		return fmt.Errorf("apply the pull request event of %s#%d to %s: %w", pr.Repo, pr.Number, issue, err)
	}
	read := e.core.pullRequestOf(stood, stored)
	if _, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, workflow.NewPullRequest(TimeOf(at), workflow.PullRequestEvent{Task: task, PullRequest: read}))); err != nil {
		return fmt.Errorf("apply the pull request event of %s#%d to %s: %w", pr.Repo, pr.Number, issue, err)
	}
	return nil
}

// DispatchPullRequests writes the pull requests Dispatch's workflow snapshot records for issue and gives
// each changed one to the workflow core for each task of the issue. The core binds a pull request to a
// task by its head alone, so a task takes only a pull request at its own head.
func (e Events) DispatchPullRequests(ctx context.Context, tx pgx.Tx, issue string, pulls []record.DispatchPull, at time.Time) error {
	stood, err := e.core.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil {
		return err
	}
	changed, err := record.PutDispatchPullRequests(ctx, tx, issue, pulls, at)
	if err != nil || len(changed) == 0 {
		return err
	}
	stored, err := e.core.store.Plan(ctx, tx, issue, stood.Generation)
	if err != nil {
		return err
	}
	tasks := []string{""}
	if stored != nil {
		tasks = tasks[:0]
		for _, task := range stored.Tasks {
			tasks = append(tasks, task.Task)
		}
	}
	for _, pr := range changed {
		for _, task := range tasks {
			read := e.core.pullRequestOf(*stood, pr)
			if standsAtMerge(*stood, stored, task) {
				read.State = coreState(pr)
			}
			key := fmt.Sprintf("dispatch-pull:%d:%s:%s#%d:%s:%s:%t", stood.Generation, task, strings.ToLower(pr.Repo), pr.Number,
				pr.State, strings.ToLower(pr.HeadSHA), pr.DispatchProtected != nil && *pr.DispatchProtected)
			event := workflow.NewPullRequest(TimeOf(at), workflow.PullRequestEvent{Task: task, PullRequest: read})
			if _, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, event)); err != nil {
				return fmt.Errorf("apply Dispatch's pull request %s#%d to task %q of %s: %w", pr.Repo, pr.Number, task, issue, err)
			}
		}
	}
	for _, pr := range changed {
		if pr.State != record.PullRequestMerged || pr.DispatchProtected == nil || *pr.DispatchProtected {
			continue
		}
		for _, held := range heldAtMerge(*stood, stored, pr) {
			if err := e.core.flow.Enqueue(ctx, tx, issue, record.Notice{Kind: "pr-merged", Role: claim.RoleArchitect,
				Reason: unprotectedMergeWords(issue, held, pr)}); err != nil {
				return err
			}
		}
	}
	return nil
}

func standsAtMerge(issue record.Issue, stored *record.StoredPlan, task string) bool {
	if stored == nil {
		return issue.Phase == phase.Merging
	}
	t, ok := stored.TaskOf(task)
	return ok && t.Place.Kind == record.PlaceMerge
}

func heldAtMerge(issue record.Issue, stored *record.StoredPlan, pr record.PullRequest) []string {
	if stored == nil {
		if issue.Phase == phase.Merging {
			return []string{""}
		}
		return nil
	}
	var held []string
	for _, task := range stored.Tasks {
		if task.State == record.TaskRunning && task.Place.Kind == record.PlaceMerge && holdsHead([]string{task.PassedHead, task.JoinedHead}, pr.HeadSHA) {
			held = append(held, task.Task)
		}
	}
	return held
}

func unprotectedMergeWords(issue, task string, pr record.PullRequest) string {
	of := "task " + task + " of " + issue
	if task == "" {
		of = issue
	}
	return fmt.Sprintf("%s holds at its merge: Dispatch records pull request %s#%d at head %s as merged, not protected "+
		"(not merged into its repository's default branch with a merge commit at a valid head), so Legion takes no merge from it. "+
		"It takes its merge once, when Dispatch records a protected merge of %s.", of, pr.Repo, pr.Number, pr.HeadSHA, pr.HeadSHA)
}

func (e Events) ShareReturn(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, failed record.Attestation, report record.PhaseRow, text string) error {
	l, ok := lineOf(linesOf(stored), failed.Task)
	if !ok {
		return nil
	}
	task, err := e.core.task(ctx, tx, issue, l)
	if err != nil {
		return err
	}
	rows, err := e.core.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	open, err := e.core.openRuns(ctx, tx, issue, rows)
	if err != nil {
		return err
	}
	target, shared := workflow.SharedReturnTarget(workflow.State{Generation: int64(issue.Generation), OpenRuns: open}, task, failed.SourceHead)
	if !shared {
		return nil
	}
	target.Reviewed = failed.Attester
	return e.core.queueSharedReturn(ctx, tx, issue, target, report, text)
}

func (c Core) storedPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (record.PullRequest, error) {
	stored, err := ghrepo.Under(c.flow.RepositoryRenames(), pr.Repo, func(name string) (*record.PullRequest, error) {
		return c.store.PullRequestByNumber(ctx, tx, name, pr.Number)
	})
	if err != nil {
		return record.PullRequest{}, err
	}
	if stored == nil {
		return record.PullRequest{}, fmt.Errorf("the record holds no pull request %s#%d", pr.Repo, pr.Number)
	}
	return *stored, nil
}

func (e Events) Settle(ctx context.Context, tx pgx.Tx, issue, key string) error {
	if !claim.IsIssueKey(issue) {
		return nil
	}
	stood, err := e.core.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil {
		return err
	}
	if _, err := e.runner.ApplyIn(ctx, tx, issue, key+":settle", Event(issue, workflow.NewSettle(TimeOf(e.core.flow.Now())))); err != nil {
		return fmt.Errorf("settle %s: %w", issue, err)
	}
	return nil
}

func (e Events) AgentAvailable(ctx context.Context, tx pgx.Tx, issue, key string) error {
	if !claim.IsIssueKey(issue) {
		return nil
	}
	stood, err := e.core.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil {
		return err
	}
	if _, err := e.runner.ApplyIn(ctx, tx, issue, key+":agent_available",
		Event(issue, workflow.NewAgentAvailable(TimeOf(e.core.flow.Now()), int64(stood.Generation)))); err != nil {
		return fmt.Errorf("hand on the agents %s's fact freed: %w", issue, err)
	}
	return nil
}

func (e Events) SettleStart(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, entry int64, role string) error {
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
	if _, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, workflow.NewSettleStartAgain(TimeOf(e.core.flow.Now()), name, at, entry, role))); err != nil {
		return fmt.Errorf("settle %s before the start of task %s: %w", issue, task, err)
	}
	return nil
}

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

func (e Events) JudgeSignOff(ctx context.Context, tx pgx.Tx, issue, task string) (*intake.Refusal, string, error) {
	state, err := e.runner.StateIn(ctx, tx, issue, Event(issue, workflow.NewSignOff(TimeOf(e.core.flow.Now()), task)))
	if err != nil {
		return nil, "", fmt.Errorf("judge the sign-off of %s: %w", issue, err)
	}
	if len(state.Issues) != 1 {
		return nil, "", fmt.Errorf("judge the sign-off of %s: the load holds %d issues, want 1", issue, len(state.Issues))
	}
	refusal, judged := workflow.SignOffJudgement(state.Issues[0], task)
	if refusal != nil {
		return refusalOf(*refusal), judged, nil
	}
	return nil, judged, nil
}

func refusalOf(r workflow.Refusal) *intake.Refusal {
	return &intake.Refusal{Status: int(r.Status), Code: r.Code, Message: r.Words}
}

func (e Events) Delivered(ctx context.Context, tx pgx.Tx, issue string, id core.EffectID) error {
	if !claim.IsIssueKey(issue) {
		return nil
	}
	if _, err := e.runner.ApplyIn(ctx, tx, issue, DeliveredKey(id), Event(issue, workflow.NewDelivered(TimeOf(e.core.flow.Now()), id))); err != nil {
		return fmt.Errorf("tell the workflow core that the start effect %d of %s owed is finished: %w", id, issue, err)
	}
	return nil
}

func (e Events) Request(ctx context.Context, tx pgx.Tx, issue, key string, r workflow.Event) (intake.Result, error) {
	if !claim.IsIssueKey(issue) {
		return intake.Result{}, nil
	}
	if key == "" {
		key = string(r.Kind) + ":" + issue + ":" + rand.Text()
	}
	r.At = TimeOf(e.core.flow.Now())
	result, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, r))
	if err != nil {
		return intake.Result{}, fmt.Errorf("apply the %s request to %s: %w", r.Kind, issue, err)
	}
	if result.Repeat {
		return intake.Result{Duplicate: true}, nil
	}
	if refusal := AnswerOf(result).Refusal; refusal != nil {
		return intake.Result{Refusal: &intake.Refusal{Status: int(refusal.Status), Code: refusal.Code, Message: refusal.Words},
			Unspent: refusal.Unspent}, nil
	}
	return intake.Result{}, nil
}

func StepEntryOf(e record.StepEntry) workflow.StepEntry {
	return workflow.StepEntry{Task: e.Place.Task, Kind: e.Place.Kind, Place: int64(e.Place.Place), Starts: e.Starts}
}

func (e Events) Start(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, movedBack bool, reason string,
	begun record.WaitedStart) (record.StartAnswer, error) {
	stood, err := e.core.issue(ctx, tx, issue)
	if err != nil {
		return record.StartNothing, err
	}
	stored, err := e.core.store.Plan(ctx, tx, issue, stood.Generation)
	if err != nil {
		return record.StartNothing, err
	}
	l, ok := lineOf(linesOf(stored), task)
	if !ok || !l.planned {
		return record.StartNothing, fmt.Errorf("hand the start of task %s of %s to the workflow core: its plan holds no such task", task, issue)
	}
	start, err := e.core.agentStart(stood, l, l.place(place))
	if err != nil {
		return record.StartNothing, err
	}
	start.MovedBack, start.Reason = movedBack, reason
	ctx = context.WithValue(ctx, handOffKey{}, handOff{issue: issue, task: task, place: start.Place, begun: begun})
	result, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, workflow.NewAwaitAgent(TimeOf(e.core.flow.Now()), start)))
	if err != nil {
		return record.StartNothing, fmt.Errorf("hand the start of task %s of %s to the workflow core: %w", task, issue, err)
	}
	for _, f := range result.Effects {
		if f.Workflow.Owe.Task != task || f.Workflow.Owe.Place != start.Place {
			continue
		}
		switch {
		case f.Workflow.Kind == workflow.EffectOweTask && f.Workflow.Owe.FromAgentWait:
			return record.StartOwed, nil
		case f.Workflow.Kind == workflow.EffectAwaitAgent:
			return record.StartWaits, nil
		}
	}
	return record.StartNothing, nil
}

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

func claimAt(issue record.Issue, l line, step workflow.LineStep) (string, error) {
	if step.Phase != workflow.Retro || !record.OwnersRetro(l.steps) {
		return step.Claim, nil
	}
	own, err := record.OwnerClaim(issue)
	return string(own), err
}

type handOffKey struct{}

type handOff struct {
	issue string
	task  string
	place int64
	begun record.WaitedStart
}

func handedOff(ctx context.Context, subject string, o workflow.Owe) (handOff, bool) {
	h, ok := ctx.Value(handOffKey{}).(handOff)
	return h, ok && h.issue == subject && h.task == o.Task && h.place == o.Place
}
