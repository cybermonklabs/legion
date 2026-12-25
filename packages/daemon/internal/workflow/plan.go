package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func PlanID(issue string, generation uint64) string {
	return plan.PlanID(issue, generation)
}

func planNode(issue record.Issue, walks []Walk, stored *record.StoredPlan) record.PlanRecord {
	node := record.PlanRecord{ID: PlanID(issue.Key, issue.Generation), Generation: issue.Generation, Source: record.PlanSourceDefault}
	if len(walks) > 0 && walks[0].Version.Source == record.PlanSourceOwner {
		version := walks[0].Version
		node.Source, node.PlanDocument = record.PlanSourceOwner, &record.PlanDocument{ArtifactID: version.ArtifactID, Version: version.Version}
	}
	var attestersByTask map[string][]record.PlanAttester
	var attesterLists [][]record.PlanAttester
	if stored != nil && stored.TaskAttestations {
		attestersByTask = stored.PlanAttesters()
		attesterLists = make([][]record.PlanAttester, len(walks))
	}
	node.Tasks = make([]record.PlanRecordTask, len(walks))
	for i, w := range walks {
		needs := append([]string{}, w.Needs...)
		node.Tasks[i] = record.PlanRecordTask{ID: w.Task, Steps: plan.Words(record.NamedSteps(w.Steps)), Needs: &needs}
		if task, ok := stored.TaskOf(w.Task); ok {
			node.Tasks[i].BlockID = task.BlockID
		}
		if attesterLists != nil {
			attesterLists[i] = attestersByTask[w.Task]
			if attesterLists[i] == nil {
				attesterLists[i] = []record.PlanAttester{}
			}
			node.Tasks[i].Attesters = &attesterLists[i]
		}
	}
	return node
}

func (e *Engine) passOverPlans(ctx context.Context, tx pgx.Tx, issue string, passed []record.PlanVersion) error {
	for _, version := range passed {
		if err := e.store.DeletePlan(ctx, tx, issue, version.Generation); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) groupOf(ctx context.Context, tx pgx.Tx, issue string) (record.Assignment, error) {
	rows, err := e.store.AssignmentsFor(ctx, tx, []string{issue})
	if err != nil {
		return record.Assignment{}, err
	}
	return experiment.GroupOf(rows[issue]), nil
}

func takesNoPlan(group record.Assignment) bool {
	return config.PlanGroup(group.Plan) == config.PlanGroupDefault
}

func (e *Engine) planFirstStep(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	var work issueWork
	choice, err := e.selectFirstPlan(ctx, tx, &issue, false, &work)
	if err != nil {
		return err
	}
	return e.applyFirstPlan(ctx, tx, issue, choice)
}

func (e *Engine) applyFirstPlan(ctx context.Context, tx pgx.Tx, issue record.Issue, choice firstPlanChoice) error {
	if err := e.passOverPlans(ctx, tx, issue.Key, choice.passed); err != nil {
		return err
	}
	if len(choice.kept) != 0 {
		if choice.current != nil && choice.current.Version.Generation != choice.plan.Version.Generation &&
			!slices.ContainsFunc(choice.passed, func(version record.PlanVersion) bool { return version.Generation == issue.Generation }) {
			if err := e.store.DeletePlan(ctx, tx, issue.Key, issue.Generation); err != nil {
				return err
			}
		}
		if err := e.takeFirstPlan(ctx, tx, issue, choice.plan, nil); err != nil {
			return err
		}
		reasons := make([]string, 0, len(choice.kept))
		for _, reason := range choice.kept {
			reasons = append(reasons, reason.Reason)
		}
		why := "Legion did not pass over the earlier owner's plan."
		if takesNoPlan(choice.group) && choice.plan.Version.Source == record.PlanSourceOwner {
			if err := e.store.MarkOwnerPlanSelected(ctx, tx, issue.Key, issue.Generation); err != nil {
				return err
			}
			why = "Legion kept the owner plan instead of taking the experiment's default steps."
		}
		if len(choice.passed) != 0 {
			why += " It passed over " + namedOnce(choice.passed) + "."
		}
		return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "plan-not-taken", Role: claim.RoleArchitect,
			Reason: why + " " + strings.Join(reasons, " ")})
	}
	if takesNoPlan(choice.group) {
		if err := e.takeFirstPlan(ctx, tx, issue, choice.plan, nil); err != nil {
			return err
		}
		return e.tellNotTaken(ctx, tx, issue, choice.group, choice.passed)
	}
	return e.takeFirstPlan(ctx, tx, issue, choice.plan, choice.passed)
}

func (e *Engine) ownersPlanForFirstStep(ctx context.Context, tx pgx.Tx, issue record.Issue) (*record.StoredPlan, error) {
	if record.OnNextChange(issue) {
		return nil, nil
	}
	return record.OwnersNewestPlan(ctx, e.store, tx, issue)
}

func (e *Engine) nameClaims(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.NameClaims, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, fmt.Errorf("the claims of %s: %w", issue.Key, err)
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
	if err != nil {
		return nil, err
	}
	return record.NameClaimsOf(claims), nil
}

func (e *Engine) takeFirstPlan(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, earlier []record.PlanVersion) error {
	switch {
	case stored == nil:
		earlierSteps, err := e.store.PlanStepsOf(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		held, err := e.store.KeyNames(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		claims, err := e.nameClaims(ctx, tx, issue)
		if err != nil {
			return err
		}
		version, tasks, steps := e.defaultRows(issue, earlierSteps, held, claims)
		if err := e.store.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		stored = &record.StoredPlan{Version: version, Tasks: tasks}
	case stored.Version.Generation != issue.Generation:
		if err := e.store.CarryPlan(ctx, tx, issue.Key, stored.Version.Generation, issue.Generation, false); err != nil {
			return err
		}
		if err := e.stopFreshUnpreparedReaders(ctx, tx, issue, stored); err != nil {
			return err
		}
	}
	return e.tellPassedOver(ctx, tx, issue, earlier, stored.Version)
}

func (e *Engine) stopFreshUnpreparedReaders(ctx context.Context, tx pgx.Tx, issue record.Issue, earlier *record.StoredPlan) error {
	var copied *record.StoredPlan
	for _, task := range earlier.Tasks {
		steps := earlier.Steps[task.Task]
		refusal := carriedPreparation(task.Task, steps, earlier.TaskMerges(task.Task), len(task.Needs), func(step record.PlanStep) plan.Step {
			return plan.Step{Role: step.Role, Key: step.AgentKey}
		})
		if refusal == "" {
			continue
		}
		if copied == nil {
			var err error
			copied, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return err
			}
		}
		taskCopy, ok := copied.TaskOf(task.Task)
		if !ok {
			return fmt.Errorf("stop task %s of %s: the new generation holds no copy", task.Task, issue.Key)
		}
		if err := e.store.StopTask(ctx, tx, taskCopy.ID, refusal); err != nil {
			return err
		}
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "task-stopped", Role: claim.RoleArchitect, Phase: phase.Admitted, Reason: refusal}); err != nil {
			return err
		}
	}
	return nil
}

func carriedPreparation[S any](task string, steps []S, merges bool, needs int, stepOf func(S) plan.Step) string {
	const unavailable = " This release of Legion does not carry it out yet."
	for i, row := range steps {
		step := stepOf(row)
		switch step.Role {
		case string(claim.RoleImplementer):
			return ""
		case string(claim.RoleTester), string(claim.RoleReviewer), "acceptance":
			return fmt.Sprintf("task %s needs an implementer before step %d, %s, to prepare its branch and open its pull request.", task, i+1, plan.Quoted(step.String())) + unavailable
		}
	}
	switch {
	case len(steps) == 0:
		return ""
	case merges:
		return fmt.Sprintf("task %s needs an implementer to open the pull request that merges the issue's work.", task) + unavailable
	case needs > 1:
		return fmt.Sprintf("task %s needs an implementer to join its input commits before they are checked.", task) + unavailable
	default:
		return ""
	}
}

func (e *Engine) defaultRows(issue record.Issue, earlier []record.PlanStep, held []record.KeyName, claims record.NameClaims) (record.PlanVersion, []record.PlanTask, []record.PlanStep) {
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: record.PlanSourceDefault, GivenAt: e.now()}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: defaultTask, BlockText: "The project's default steps.",
		BlockID:        "default:" + PlanID(issue.Key, issue.Generation),
		StepsByDefault: true, State: record.TaskWaiting}
	steps := record.NameAgents(earlier, held, claims, planSteps(e.cfg.Deployment.Roles, issue.Key, issue.Generation, defaultTask, e.cfg.DefaultSteps))
	return version, []record.PlanTask{task}, steps
}

func planSteps(roles map[string]plan.RoleDef, issue string, generation uint64, task string, steps []plan.Step) []record.PlanStep {
	rows := make([]record.PlanStep, len(steps))
	for i, step := range steps {
		rows[i] = record.PlanStep{Issue: issue, Generation: generation, Task: task, Position: i + 1, Role: step.Role,
			Type: roles[step.Role].Type, AgentKey: step.Key, Together: step.Together}
	}
	return rows
}

func SentTask(held, task string, stored *record.StoredPlan) string {
	if task == "" {
		key := stored.Version.Issue
		task, _ = stored.TaskOfBranch(record.Issue{Key: key}, "", claim.IssueBranch(key))
	}
	own, ok := stored.TaskOf(task)
	if !ok {
		return held
	}
	return WithTaskText(held, own.BlockText)
}

func (e *Engine) tellPassedOver(ctx context.Context, tx pgx.Tx, issue record.Issue, earlier []record.PlanVersion, runs record.PlanVersion) error {
	if len(earlier) == 0 {
		return nil
	}
	ran, told := "default steps", "the default steps"
	if runs.Source == record.PlanSourceOwner {
		ran = describeVersion(runs, runs.Givers())
		told = ran
	}
	for _, version := range earlier {
		e.logOnCommit(ctx, "workflow: a plan of an earlier owner is not taken", "issue", issue.Key, "generation", version.Generation,
			"version", version.Version, "document", version.ArtifactID, "giver", giversOf(version), "runs", ran)
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
		"The first step of %s took no plan of an earlier owner: %s. It runs %s. To run a plan it did not take, give it again with register_plan as your own.",
		issue.Key, namedOnce(earlier), told)})
}

func (e *Engine) tellNotTaken(ctx context.Context, tx pgx.Tx, issue record.Issue, group record.Assignment, passed []record.PlanVersion) error {
	if len(passed) == 0 {
		return nil
	}
	for _, version := range passed {
		e.logOnCommit(ctx, "workflow: a plan is not taken: the issue's group runs the project's default steps", "issue", issue.Key,
			"generation", version.Generation, "version", version.Version, "document", version.ArtifactID, "giver", giversOf(version),
			"experiment", group.Experiment, "variant", group.Variant)
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
		"The first step of %s took no plan: %s. %s", issue.Key, namedOnce(passed), intake.GroupClause(issue.Key, group))})
}

func namedOnce(versions []record.PlanVersion) string {
	var named []string
	for i, version := range versions {
		if slices.ContainsFunc(versions[:i], func(earlier record.PlanVersion) bool { return sameDocumentVersion(earlier, version) }) {
			continue
		}
		var givers []claim.Token
		for _, copied := range slices.Backward(versions) {
			if !sameDocumentVersion(copied, version) {
				continue
			}
			for _, giver := range copied.Givers() {
				if !slices.Contains(givers, giver) {
					givers = append(givers, giver)
				}
			}
		}
		named = append(named, describeVersion(version, givers))
	}
	return strings.Join(named, "; ")
}

func sameDocumentVersion(a, b record.PlanVersion) bool {
	return a.ArtifactID == b.ArtifactID && a.Version == b.Version
}

func describeVersion(version record.PlanVersion, givers []claim.Token) string {
	return fmt.Sprintf("version %d of document %s, given by %s", version.Version, version.ArtifactID, namedGivers(givers))
}

func giversOf(version record.PlanVersion) string {
	return namedGivers(version.Givers())
}

func namedGivers(givers []claim.Token) string {
	names := make([]string, len(givers))
	for i, giver := range givers {
		names[i] = string(giver)
	}
	return listed(names, "and")
}

func listed(words []string, conjunction string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	last := len(words) - 1
	return strings.Join(words[:last], ", ") + " " + conjunction + " " + words[last]
}

func (e *Engine) WritePlan(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if !recordsSteps(issue) {
		return nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	return e.writePlanOn(ctx, tx, issue, stored)
}

func (e *Engine) writePlanOn(ctx context.Context, tx pgx.Tx, issue record.Issue, finalStoredPlan *record.StoredPlan) error {
	return e.writePlanOnWalks(ctx, tx, issue, walksOf(issue.Key, finalStoredPlan), finalStoredPlan)
}

func (e *Engine) writePlanOnWalks(ctx context.Context, tx pgx.Tx, issue record.Issue, walks []Walk, stored *record.StoredPlan) error {
	if !recordsSteps(issue) {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, planNode(issue, walks, stored))
}

func (e *Engine) rateRetro(ctx context.Context, tx pgx.Tx, s TaskScope, rating record.PlanRating) error {
	issue, w := s.issue, s.walk
	step, recorded := retroStep(w, issue)
	if !recorded {
		return nil
	}
	latest, _, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	return e.rateRunOf(ctx, tx, issue, step, latest, rating)
}

func (e *Engine) rateRunOf(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing, run record.Run, rating record.PlanRating) error {
	drawn, err := e.variantOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	write := stepWrite(issue, drawn, step.place, step.role, step.typ, string(run.Claim), run.Ref.Starts())
	write.PlanRating = &rating
	return e.enqueue(ctx, tx, issue.Key, write)
}

func planHold(s TaskScope) bool {
	return s.walk.Stored && s.walk.State == record.TaskStopped
}

func beforeItsWork(issue record.Issue) bool {
	return issue.Phase == phase.Admitted || issue.Phase == phase.AwaitingPerson
}
