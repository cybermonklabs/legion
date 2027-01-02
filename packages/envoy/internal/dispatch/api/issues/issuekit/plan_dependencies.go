package issuekit

import (
	"context"
	"errors"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"maps"
	"strconv"
	"strings"
)

func assertNoWaitPath(ctx context.Context, q core.Queryer, holder treelocks.Holder, from []workflowstore.DependencyNode, goal workflowstore.DependencyNode) error {
	if len(from) == 0 {
		return nil
	}
	path, err := workflowstore.NewDependencyGraph(q, holder).Path(ctx, from, goal, core.ParentDepthCap)
	if errors.Is(err, workflowstore.ErrDependencyPathDepth) {
		return core.Errorf(apicode.DependencyCycle, "the dependency graph is deeper than %d links", core.ParentDepthCap)
	}
	if err != nil || len(path) == 0 {
		return err
	}
	if slices.ContainsFunc(path, func(node workflowstore.DependencyNode) bool { return node.TaskKey != "" }) {
		return core.Errorf(apicode.DependencyCycle, "%s would wait on itself through issue and plan dependencies", goal.Issue)
	}
	return core.Errorf(apicode.DependencyCycle, "%s would wait on itself through blocked_by and parent links", goal.Issue)
}

func planIssueVisible(ctx context.Context, tx pgx.Tx, caller core.ProjectTie) func(string) (bool, error) {
	return func(issue string) (bool, error) {
		visible, err := core.IssuesVisibleTo(ctx, tx, caller, []string{issue})
		return visible[issue], err
	}
}

func PreparePlanDependencies(ctx context.Context, tx pgx.Tx, caller core.ProjectTie, previous, candidate *workflowstore.Plan) error {
	plans := map[string]*workflowstore.Plan{candidate.Issue: candidate}
	visible := planIssueVisible(ctx, tx, caller)
	children := make(map[string]bool)
	for i := range candidate.Tasks {
		task := &candidate.Tasks[i]
		prior := previous.TaskByKey(task.TaskKey())
		if task.ChildIssue != "" {
			if children[task.ChildIssue] {
				return core.Errorf(apicode.PlanInput, "task %s binds child %s more than once", task.ID, task.ChildIssue)
			}
			children[task.ChildIssue] = true
			if !holdsChild(prior, task.ChildIssue) {
				if err := validatePlanChild(ctx, tx, candidate.Issue, *task, visible); err != nil {
					return err
				}
			}
		}
		if task.Needs == nil {
			continue
		}
		named := make(map[[2]string]bool)
		for _, reference := range *task.Needs {
			if !workflowstore.IsQualifiedNeed(reference) {
				for _, possible := range candidate.Tasks {
					if possible.ID == reference {
						named[[2]string{candidate.Issue, possible.TaskKey()}] = true
					}
				}
			}
		}
		for _, reference := range *task.Needs {
			if !workflowstore.IsQualifiedNeed(reference) {
				continue
			}
			need, err := resolvePlanNeed(ctx, tx, plans, candidate.Issue, *task, prior, reference, visible)
			if err != nil {
				return err
			}
			key := [2]string{need.Issue, need.TaskKey}
			if named[key] {
				return core.Errorf(apicode.PlanInput, "task %s names the same dependency more than once: %s", task.ID, reference)
			}
			named[key] = true
			task.QualifiedNeeds = append(task.QualifiedNeeds, need)
		}
	}
	return nil
}

func holdsChild(prior *workflowstore.PlanTask, child string) bool {
	return prior != nil && prior.ChildIssue == child
}

func HeldNeed(prior *workflowstore.PlanTask, reference string) (workflowstore.TaskNeed, bool) {
	if prior != nil {
		for _, held := range prior.QualifiedNeeds {
			if held.Reference == reference {
				return held, true
			}
		}
	}
	return workflowstore.TaskNeed{}, false
}

func validatePlanChild(ctx context.Context, tx pgx.Tx, issue string, task workflowstore.PlanTask, visible func(string) (bool, error)) error {
	ok, err := visible(task.ChildIssue)
	if err != nil {
		return err
	}
	if !ok {
		return core.Errorf(apicode.PlanInput, "task %s names missing or inaccessible child issue %s", task.ID, task.ChildIssue)
	}
	var child bool
	if err := tx.QueryRow(ctx, `select coalesce(parent_key = $2, false) from issues where key = $1`, task.ChildIssue, issue).Scan(&child); err != nil {
		return err
	}
	if !child {
		return core.Errorf(apicode.PlanInput, "task %s can bind %s only if it is already a child of %s", task.ID, task.ChildIssue, issue)
	}
	return nil
}

func resolvePlanNeed(ctx context.Context, tx pgx.Tx, plans map[string]*workflowstore.Plan, sourceIssue string, task workflowstore.PlanTask,
	prior *workflowstore.PlanTask, reference string, visible func(string) (bool, error),
) (workflowstore.TaskNeed, error) {
	ref, taskKey, parsed := locatePlanNeed(reference)
	defaultTask := strings.HasPrefix(taskKey, "default/")
	generatedMerge := strings.HasPrefix(taskKey, "generated/merger/")
	if !parsed {
		return workflowstore.TaskNeed{}, core.Errorf(apicode.PlanInput, "task %s names %q, which must refer to an issue or selected plan task", task.ID, reference)
	}
	if held, ok := HeldNeed(prior, reference); ok {
		return held, nil
	}
	notFound := core.Errorf(apicode.PlanInput, "task %s names %q, which is missing, inaccessible or not an executable task of the selected plan", task.ID, reference)
	ok, err := visible(ref.IssueKey)
	if err != nil {
		return workflowstore.TaskNeed{}, err
	}
	if !ok {
		return workflowstore.TaskNeed{}, notFound
	}
	var sibling bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issues a join issues b on a.parent_key = b.parent_key where a.key = $1 and b.key = $2)`,
		sourceIssue, ref.IssueKey).Scan(&sibling); err != nil {
		return workflowstore.TaskNeed{}, err
	}
	if sibling {
		return workflowstore.TaskNeed{}, notFound
	}
	accept := func(need workflowstore.TaskNeed) (workflowstore.TaskNeed, error) {
		if need.Issue != sourceIssue && !pmdoc.CanIntroduceQualifiedPlanNeed() {
			return workflowstore.TaskNeed{}, core.Errorf(apicode.PlanInput, "task %s names %q; this Dispatch build reads but cannot introduce needs into other issues", task.ID, reference)
		}
		if need.Issue != sourceIssue {
			// A need the prior plan held returned above, so this need is new. A plan write that
			// adds one holds the deployment dependency lock (lockPlanDependencies), which the
			// reader floor takes exclusive before it admits a process below block schema 25.
			shares, err := legionkit.QualifiedNeedFleetSharesGraph(ctx, tx)
			if err != nil {
				return workflowstore.TaskNeed{}, err
			}
			if !shares {
				return workflowstore.TaskNeed{}, core.Errorf(apicode.PlanInput,
					"task %s names %q; %s, so Dispatch adds no need into another issue",
					task.ID, reference, legionkit.QualifiedNeedActivationMissing())
			}
		}
		return need, nil
	}
	need := workflowstore.TaskNeed{Reference: reference, Issue: ref.IssueKey}
	if ref.Kind == "issue" && !defaultTask && !generatedMerge {
		if reference != "dispatch://"+ref.IssueKey {
			return workflowstore.TaskNeed{}, notFound
		}
		return accept(need)
	}
	plan, read := plans[ref.IssueKey]
	if !read {
		plan, err = workflowstore.NewestPlan(ctx, tx, ref.IssueKey)
		if err != nil {
			return workflowstore.TaskNeed{}, err
		}
		plans[ref.IssueKey] = plan
	}
	if !plan.TaskForm() {
		return workflowstore.TaskNeed{}, notFound
	}
	if generatedMerge {
		for _, target := range plan.LegacyMergeTasks() {
			if target.TaskKey() == taskKey {
				need.TaskKey = taskKey
				return accept(need)
			}
		}
		return workflowstore.TaskNeed{}, notFound
	}
	if defaultTask {
		target := plan.TaskByKey(taskKey)
		if target == nil || target.BlockID != "" || plan.Document != nil && plan.Document.ArtifactID != "" {
			return workflowstore.TaskNeed{}, notFound
		}
		need.TaskKey = target.TaskKey()
		return accept(need)
	}
	if plan.Document == nil || ref.Pin > plan.Document.Version {
		return workflowstore.TaskNeed{}, notFound
	}
	var refKey, slug string
	var primary bool
	err = tx.QueryRow(ctx, `select artifacts.ref_key, artifacts.slug, artifacts.is_primary `+documentkit.LiveIssueArtifactsWhere+`
		and artifacts.id = $2::uuid and artifacts.kind = 'doc'`, ref.IssueKey, plan.Document.ArtifactID).Scan(&refKey, &slug, &primary)
	if errors.Is(err, pgx.ErrNoRows) {
		return workflowstore.TaskNeed{}, notFound
	}
	if err != nil {
		return workflowstore.TaskNeed{}, err
	}
	address, _, _ := strings.Cut(reference, "#")
	spec := address == "dispatch://"+ref.IssueKey+"/spec"
	if spec && !primary || !spec && ref.ID != slug && ref.ID != plan.Document.ArtifactID {
		return workflowstore.TaskNeed{}, notFound
	}
	block := refs.BlockAddress(refKey, ref.Block) + "@"
	for _, target := range plan.Tasks {
		start, matches := strings.CutPrefix(target.BlockID, block)
		if target.ID != ref.Block || !matches {
			continue
		}
		first, err := strconv.Atoi(start)
		if err == nil && (ref.Pin == 0 || ref.Pin >= first) {
			need.TaskKey = target.TaskKey()
			return accept(need)
		}
	}
	return workflowstore.TaskNeed{}, notFound
}

func locatePlanNeed(reference string) (ref text.Ref, selectedTask string, ok bool) {
	issue, path, _ := strings.Cut(strings.TrimPrefix(reference, "dispatch://"), "/")
	taskKey, taskPath := strings.CutPrefix(path, "tasks/")
	lookup := reference
	if taskPath && (strings.HasPrefix(taskKey, "default/") || strings.HasPrefix(taskKey, "generated/merger/")) {
		lookup, selectedTask = "dispatch://"+issue, taskKey
	}
	ref, parsed := text.LocateSpan(lookup, text.Origins{}, false)
	return ref, selectedTask, parsed && ref.IssueKey != "" && (selectedTask == "" || ref.IssueKey == issue) &&
		(ref.Kind == "issue" || ref.Kind == "block" && ref.Item == "")
}

func issuesNewToTasks(previous, plan *workflowstore.Plan) []string {
	if plan == nil {
		return nil
	}
	named := map[string]struct{}{}
	for _, task := range plan.Tasks {
		prior := previous.TaskByKey(task.TaskKey())
		if task.ChildIssue != "" && !holdsChild(prior, task.ChildIssue) {
			named[task.ChildIssue] = struct{}{}
		}
		if task.Needs == nil {
			continue
		}
		for _, reference := range *task.Needs {
			if _, held := HeldNeed(prior, reference); held || !workflowstore.IsQualifiedNeed(reference) {
				continue
			}
			if ref, _, ok := locatePlanNeed(reference); ok {
				named[ref.IssueKey] = struct{}{}
			}
		}
	}
	return slices.Sorted(maps.Keys(named))
}

type PlanLock struct {
	Caller core.ProjectTie                                                `json:"-" dispatch:"private"`
	Plan   workflowstore.Plan                                             `json:"-" dispatch:"private"`
	Carry  func(held *workflowstore.Plan, tasks []workflowstore.PlanTask) `json:"-" dispatch:"private"`
}

type PlanDependencies struct {
	Trees   *treelocks.Trees `json:"-" dispatch:"private"`
	Waiting RemovedTaskWaits `json:"-" dispatch:"private"`
	Refusal *apicode.Refused `json:"-" dispatch:"private"`
}

func (s *Server) LockPlanDependencies(ctx context.Context, tx pgx.Tx, write PlanLock) (PlanDependencies, error) {
	var held PlanDependencies
	var current *workflowstore.Plan
	candidate := write.Plan
	walk := func(ctx context.Context, q pgx.Tx, holder treelocks.Holder) error {
		var err error
		if current, err = workflowstore.NewestPlan(ctx, q, write.Plan.Issue); err != nil {
			return err
		}
		candidate.Tasks = slices.Clone(write.Plan.Tasks)
		for i := range candidate.Tasks {
			candidate.Tasks[i].QualifiedNeeds = nil
		}
		if write.Carry != nil {
			write.Carry(current, candidate.Tasks)
		}
		reads, added := issuesNewToTasks(nil, current), issuesNewToTasks(current, &candidate)
		sees, err := SeesDependencies(ctx, q, write.Caller, added)
		if err != nil {
			return err
		}
		if sees {
			reads = append(reads, added...)
		}
		if err := holder.Hold(ctx, reads); err != nil {
			return err
		}
		held.Refusal = nil
		if err := PreparePlanDependencies(ctx, q, write.Caller, current, &candidate); err != nil {
			if errors.As(err, &held.Refusal) {
				return nil
			}
			return err
		}
		_, err = workflowstore.NewDependencyGraph(q, holder).PlanCycle(ctx, &candidate)
		return err
	}
	var err error
	if held.Trees, err = s.LockDependencyWrite(ctx, tx, PlanTrees(write.Plan.Issue, walk), apicode.PlanInput); err != nil {
		return PlanDependencies{}, err
	}
	held.Waiting, err = planRemovalWaiters(ctx, tx, current, candidate.Tasks)
	return held, err
}

func AssertPlanDependencyGraph(ctx context.Context, tx pgx.Tx, holder treelocks.Holder, plan *workflowstore.Plan) error {
	cycle, err := workflowstore.NewDependencyGraph(tx, holder).PlanCycle(ctx, plan)
	if err != nil || len(cycle) == 0 {
		return err
	}
	named := make(map[[2]string]string)
	for _, task := range plan.Tasks {
		if task.ChildIssue != "" {
			named[[2]string{task.ChildIssue, ""}] = task.ChildIssue
		}
		for _, need := range task.QualifiedNeeds {
			named[[2]string{need.Issue, need.TaskKey}] = need.Reference
		}
	}
	path := make([]string, 0, len(cycle))
	for _, node := range cycle {
		if node.Issue != plan.Issue {
			label := named[[2]string{node.Issue, node.TaskKey}]
			if label == "" {
				label = "another issue's dependency"
			}
			path = append(path, label)
			continue
		}
		label := node.Issue
		if task := plan.TaskByKey(node.TaskKey); task != nil {
			label = "task " + task.ID
		}
		switch node.Milestone {
		case workflowstore.IssueStart:
			label += " start"
		case workflowstore.IssueClose:
			label += " verified close"
		case workflowstore.IssueDelivery, workflowstore.TaskDelivery:
			label += " delivery"
		}
		path = append(path, label)
	}
	return core.Errorf(apicode.PlanInput, "would create a dependency cycle: %s", strings.Join(path, " → "))
}

type removedTaskWaiter struct {
	Needs       []workflowstore.TaskNeed `json:"-" dispatch:"private"`
	NoticeIssue string                   `json:"-" dispatch:"private"`
}

type RemovedTaskWaits map[string]removedTaskWaiter

func planRemovalWaiters(ctx context.Context, tx pgx.Tx, previous *workflowstore.Plan, candidate []workflowstore.PlanTask) (RemovedTaskWaits, error) {
	if !previous.TaskForm() {
		return nil, nil
	}
	var removed []string
	for _, old := range previous.Tasks {
		if !slices.ContainsFunc(candidate, func(task workflowstore.PlanTask) bool { return task.TaskKey() == old.TaskKey() }) {
			removed = append(removed, old.TaskKey())
		}
	}
	if len(removed) == 0 {
		return nil, nil
	}
	plans, err := workflowstore.DependentTaskPlans(ctx, tx, previous.Issue)
	if err != nil {
		return nil, err
	}
	waiting := make(RemovedTaskWaits)
	remember := func(issue string, need workflowstore.TaskNeed) {
		waiter := waiting[issue]
		if need.Issue == previous.Issue && slices.Contains(removed, need.TaskKey) &&
			!slices.ContainsFunc(waiter.Needs, func(held workflowstore.TaskNeed) bool { return held.TaskKey == need.TaskKey }) {
			waiter.Needs = append(waiter.Needs, need)
			waiting[issue] = waiter
		}
	}
	for _, task := range candidate {
		prior := previous.TaskByKey(task.TaskKey())
		if prior == nil || task.Needs == nil {
			continue
		}
		for _, need := range prior.QualifiedNeeds {
			if slices.Contains(*task.Needs, need.Reference) {
				remember(previous.Issue, need)
			}
		}
	}
	for _, plan := range plans {
		issue := plan.Issue
		if issue == previous.Issue {
			continue
		}
		for _, task := range plan.Tasks {
			for _, need := range task.QualifiedNeeds {
				remember(issue, need)
			}
		}
	}
	for issue, waiter := range waiting {
		recipient, err := ReadPlanRemovalNoticeRecipient(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		waiter.NoticeIssue = recipient.NoticeIssue
		waiting[issue] = waiter
	}
	return waiting, nil
}

type planRemovalNoticeRecipient struct {
	NoticeIssue    string `json:"-" dispatch:"private"`
	ArchitectIssue string `json:"-" dispatch:"private"`
	WaiterVisible  bool   `json:"-" dispatch:"private"`
}

func ReadPlanRemovalNoticeRecipient(ctx context.Context, tx pgx.Tx, issue string) (planRemovalNoticeRecipient, error) {
	recipient := planRemovalNoticeRecipient{NoticeIssue: issue, ArchitectIssue: issue}
	holder, err := core.ReadTaskPlanHolder(ctx, tx, issue)
	if err != nil || !holder.Current || holder.TeamIssue == "" || holder.TeamIssue == issue {
		return recipient, err
	}
	recipient.ArchitectIssue = holder.TeamIssue
	project, private, err := core.IssueProject(ctx, tx, issue)
	if err != nil {
		return recipient, err
	}
	teamProject, teamPrivate, err := core.IssueProject(ctx, tx, holder.TeamIssue)
	if err != nil {
		return recipient, err
	}
	if project == "" || teamProject == "" {
		return recipient, core.ErrReportStale
	}
	if project != teamProject && (private || teamPrivate) {
		recipient.NoticeIssue = holder.TeamIssue
		recipient.WaiterVisible = !private
	}
	return recipient, nil
}
