package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func DeliveryStepStands(ctx context.Context, tx pgx.Tx, records Store, issue Issue, c supervise.Claim, d supervise.Delivery) (bool, error) {
	var stands bool
	var err error
	generation := d.Generation
	switch {
	case generation == 0:
		generation = issue.Generation
	case generation != issue.Generation:
		return false, nil
	}
	if stands, err = StepStandsIn(ctx, tx, records, c.Issue, generation, c.Token, d.Phase, d.PlanTask); err != nil {
		return false, err
	}
	if !stands && d.ID == "" {
		stands, err = reportedJoinedStartStands(ctx, tx, records, issue, generation, c, d)
	}
	if err != nil || !stands {
		return false, err
	}
	if d.ID != "" && d.Phase != "" && d.Phase != phase.Retro && d.PlanTask == "" && d.OwnerStep == nil {
		task, bound, err := deliveryTask(ctx, tx, records, c, d, generation)
		if err != nil || !bound {
			return false, err
		}
		d.PlanTask = task
	}
	if d.OwnerStep != nil {
		if stands, err = OwnerStepRuns(ctx, tx, records, issue, NoticeStep(*d.OwnerStep)); err != nil || !stands {
			return false, err
		}
	}
	if (d.Entry > 0 || d.PlanTask != "") && d.Phase != "" {
		run, found, err := records.RunOfClaim(ctx, tx, c.Issue, generation, c.Token)
		if err != nil {
			return false, err
		}
		if !found || run.Ref.Generation() != generation ||
			d.PlanTask != "" && run.Ref.Task().String() != d.PlanTask ||
			d.Role != "" && run.Role != d.Role {
			return false, nil
		}
		if d.Entry > 0 {
			stands = StartEntryHolds(d.Entry, run.Entry.Entry)
		}
	}
	return stands, nil
}

func deliveryTask(ctx context.Context, tx pgx.Tx, records Store, c supervise.Claim, d supervise.Delivery, generation uint64) (string, bool, error) {
	if d.Entry > 0 {
		role := d.Role
		if role == "" {
			role = c.Role
		}
		run, found, err := records.RunOfEntry(ctx, tx, c.Issue, generation, c.Token, role, d.Entry)
		if err != nil || found {
			return run.Ref.Task().String(), found, err
		}
	}
	tasks, err := records.TasksOfClaim(ctx, tx, c.Issue, generation, c.Token)
	if err != nil || len(tasks) != 1 {
		return "", false, err
	}
	return tasks[0], true, nil
}

func reportedJoinedStartStands(ctx context.Context, tx pgx.Tx, records Store, issue Issue, generation uint64, c supervise.Claim, d supervise.Delivery) (bool, error) {
	if c.Role != claim.RoleTester && c.Role != claim.RoleReviewer {
		return false, nil
	}
	run, found, err := records.RunOfClaim(ctx, tx, issue.Key, generation, c.Token)
	if err != nil || !found {
		return false, err
	}
	if run.Mark != RunOpen || run.Role != c.Role || run.Ref.Kind() != PlaceStep ||
		d.PlanTask != "" && d.PlanTask != run.Ref.Task().String() || d.Role != "" && d.Role != run.Role {
		return false, nil
	}
	stored, err := records.Plan(ctx, tx, issue.Key, generation)
	if err != nil || stored == nil {
		return false, err
	}
	task, found := stored.TaskOf(run.Ref.Task().String())
	if !found || task.State != TaskRunning || task.Place.Kind != PlaceStep ||
		!slices.Contains(task.JoinReported, run.Ref.Position()) {
		return false, nil
	}
	steps := stored.Steps[task.Task]
	lead := slices.IndexFunc(steps, func(step PlanStep) bool { return step.Position == task.Place.Position })
	if lead < 0 || lead+1 >= len(steps) || !steps[lead+1].Together {
		return false, nil
	}
	end := lead + 1
	for end+1 < len(steps) && steps[end+1].Together {
		end++
	}
	if run.Ref.Position() < steps[lead].Position || run.Ref.Position() > steps[end].Position {
		return false, nil
	}
	leadRole := claim.Role(steps[lead].Role)
	leadRun, found, err := records.LatestRun(ctx, tx, issue.Key, task.Place.StepPlace(task.Task))
	if err != nil {
		return false, err
	}
	if found && leadRun.Ref.Generation() == generation &&
		(leadRun.Mark == RunOpen || slices.Contains(task.JoinReported, task.Place.Position)) {
		leadRole = leadRun.Role
	}
	at, ok := pods.RunPhase(PlaceStep, leadRole)
	return ok && at == d.Phase, nil
}

func StepStandsIn(ctx context.Context, tx pgx.Tx, records Store, issue string, generation uint64, token claim.Token, at phase.Phase, task string) (bool, error) {
	if at == phase.Retro {
		retro, err := records.RunRetro(ctx, tx, issue, generation)
		if err != nil {
			return false, err
		}
		if retro != nil && retro.Open() {
			return retro.Entry > 0 && retro.Agent == token, nil
		}
	}
	return records.StepStands(ctx, tx, issue, generation, token, at, task)
}

func QueuedStartPhaseStands(ctx context.Context, tx pgx.Tx, records Store, issue string, token claim.Token, payload SuperviseRequest) (bool, error) {
	stands, err := StepStandsIn(ctx, tx, records, issue, payload.Generation, token, payload.Phase, payload.PlanTask)
	if err != nil || stands || payload.Op != "start" || payload.Task != "" ||
		payload.Entry != 0 || payload.News || payload.ResumeTask {
		return stands, err
	}
	current, err := records.Issue(ctx, tx, issue)
	if err != nil || current == nil || current.Generation != payload.Generation {
		return false, err
	}
	return reportedJoinedStartStands(ctx, tx, records, *current, payload.Generation,
		supervise.Claim{Issue: issue, Role: payload.Role, Token: token},
		supervise.Delivery{Phase: payload.Phase, Generation: payload.Generation, PlanTask: payload.PlanTask})
}

func RoleEntry(ctx context.Context, tx pgx.Tx, records Store, issue string, role claim.Role) (int64, Run, error) {
	if role == claim.RoleArchitect {
		rows, err := records.Phases(ctx, tx, issue)
		if err != nil {
			return 0, Run{}, err
		}
		return ArchitectRow(rows).Entry, Run{}, nil
	}
	runs, err := records.EntryRuns(ctx, tx, []string{issue})
	if err != nil {
		return 0, Run{}, err
	}
	run, _ := RoleEntryRun(runs, issue, role)
	return run.Entry.Entry, run, nil
}

func OwnerStepRuns(ctx context.Context, tx pgx.Tx, records Store, issue Issue, step NoticeStep) (bool, error) {
	if issue.Hold != nil {
		return false, nil
	}
	run, ran, err := records.RunOfNotice(ctx, tx, issue.Key, step)
	return err == nil && ran && run.Mark == RunOpen, err
}

func QueuedStartEntry(ctx context.Context, tx pgx.Tx, records Store, issue Issue, role claim.Role, token claim.Token) (int64, Run, error) {
	if role == claim.RoleArchitect {
		return RoleEntry(ctx, tx, records, issue.Key, role)
	}
	run, _, err := records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, token)
	return run.Entry.Entry, run, err
}

func WaitWakeRun(ctx context.Context, tx pgx.Tx, records Store, issue Issue, token claim.Token, id string) (Run, bool, error) {
	run, found, err := records.RunOfWait(ctx, tx, issue.Key, id)
	if err != nil || !found || run.Wait == nil || run.Claim != token || run.Wait.EndCause != "its time came" {
		return Run{}, false, err
	}
	cause, err := WaitEndCause(ctx, records, tx, issue, run)
	return run, err == nil && cause == "", err
}

func WaitRunAgent(ctx context.Context, tx pgx.Tx, records Store, ref StepRef) (plan.AgentID, error) {
	if ref.Kind() != PlaceStep {
		return "", nil
	}
	stored, err := records.Plan(ctx, tx, ref.Issue(), ref.Generation())
	if err != nil || stored == nil {
		return "", err
	}
	step, found := StepAt(stored.Steps[ref.Task().String()], TaskPlace{Kind: PlaceStep, Position: ref.Position()})
	if !found {
		return "", nil
	}
	agent := step.PlanAgent()
	if agent.Owner() {
		return "", nil
	}
	return agent.ID(), nil
}

type StartEligibility struct {
	WaitRun StepRef
	Refusal string
}

func CheckQueuedStart(ctx context.Context, tx pgx.Tx, records Store, issue Issue, token claim.Token, q SuperviseRequest,
	state supervise.ClaimState,
) (StartEligibility, error) {
	if state == supervise.StateFailed && q.RuleResume {
		return StartEligibility{Refusal: "the claim spent its launch budget"}, nil
	}
	if q.Tree != issue.Tree || q.Generation != issue.GenerationOf("start", q.Role) {
		return StartEligibility{Refusal: "the start is for a different tree or generation"}, nil
	}
	if OutOfWorkflow(issue.Status) {
		return StartEligibility{Refusal: "the issue left the workflow"}, nil
	}
	if lingers, err := TreeLingers(ctx, records, tx, issue.Tree); err != nil || lingers {
		return StartEligibility{Refusal: "the issue's tree is lingering"}, err
	}
	if HeldFor(issue, HoldTaskStopped) {
		stopped, found, err := records.StoppedStep(ctx, tx, issue, q.PlanTask)
		if err != nil || found && stopped.Role != claim.RoleArchitect && stopped.Role == q.Role {
			return StartEligibility{Refusal: "the task's step is stopped"}, err
		}
	}
	if q.Phase != "" {
		stands, err := QueuedStartPhaseStands(ctx, tx, records, issue.Key, token, q)
		if err != nil || !stands {
			return StartEligibility{Refusal: "the start's phase no longer stands"}, err
		}
	}
	if q.OwnerStep != nil {
		stands, err := OwnerStepRuns(ctx, tx, records, issue, *q.OwnerStep)
		if err != nil || !stands {
			return StartEligibility{Refusal: "the owner's step no longer stands"}, err
		}
	}
	if q.Entry > 0 && q.Phase != "" {
		entry, _, err := QueuedStartEntry(ctx, tx, records, issue, q.Role, token)
		if err != nil || !StartEntryHolds(q.Entry, entry) {
			return StartEligibility{Refusal: "the role has left the start's entry"}, err
		}
	}
	var eligible StartEligibility
	if q.WaitID != "" {
		run, current, err := WaitWakeRun(ctx, tx, records, issue, token, q.WaitID)
		if err != nil || !current {
			return StartEligibility{Refusal: "the wait-time start is stale"}, err
		}
		eligible.WaitRun = run.Ref
	}
	if q.Phase != "" {
		actor := supervise.Claim{Token: token, Issue: issue.Key, Role: q.Role}
		work := supervise.Delivery{Phase: q.Phase, Generation: q.Generation, PlanTask: q.PlanTask}
		stands, err := DeliveryStepStands(ctx, tx, records, issue, actor, work)
		if err != nil || !stands {
			return StartEligibility{Refusal: "the claim's selected step no longer matches the start"}, err
		}
	}
	return eligible, nil
}
