package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func planIssueVisible(ctx context.Context, tx pgx.Tx, caller string) func(string) (bool, error) {
	return func(issue string) (bool, error) {
		visible, err := core.IssuesVisibleTo(ctx, tx, caller, []string{issue})
		return visible[issue], err
	}
}

func preparePlanDependencies(ctx context.Context, tx pgx.Tx, caller string, previous, candidate *workflowstore.Plan) error {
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

func heldNeed(prior *workflowstore.PlanTask, reference string) (workflowstore.TaskNeed, bool) {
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
	defaultTask := taskKey != ""
	if !parsed {
		return workflowstore.TaskNeed{}, core.Errorf(apicode.PlanInput, "task %s names %q, which must refer to an issue or selected plan task", task.ID, reference)
	}
	if held, ok := heldNeed(prior, reference); ok {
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
	accept := func(need workflowstore.TaskNeed) (workflowstore.TaskNeed, error) {
		if need.Issue != sourceIssue && !pmdoc.CanIntroduceQualifiedPlanNeed() {
			return workflowstore.TaskNeed{}, core.Errorf(apicode.PlanInput, "task %s names %q; this Dispatch build reads but cannot introduce needs into other issues", task.ID, reference)
		}
		if need.Issue != sourceIssue {
			// A need the prior plan held returned above, so this need is new. A plan write that
			// adds one holds the deployment dependency lock (lockPlanDependencies), which the
			// reader floor takes exclusive before it admits a process below block schema 25.
			shares, err := qualifiedNeedFleetSharesGraph(ctx, tx)
			if err != nil {
				return workflowstore.TaskNeed{}, err
			}
			if !shares {
				return workflowstore.TaskNeed{}, core.Errorf(apicode.PlanInput,
					"task %s names %q; %s, so Dispatch adds no need into another issue",
					task.ID, reference, qualifiedNeedActivationMissing())
			}
		}
		return need, nil
	}
	need := workflowstore.TaskNeed{Reference: reference, Issue: ref.IssueKey}
	if ref.Kind == "issue" && !defaultTask {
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
	err = tx.QueryRow(ctx, `select artifacts.ref_key, artifacts.slug, artifacts.is_primary `+core.LiveIssueArtifactsWhere+`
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

func locatePlanNeed(reference string) (ref text.Ref, defaultTask string, ok bool) {
	issue, path, _ := strings.Cut(strings.TrimPrefix(reference, "dispatch://"), "/")
	taskKey, taskPath := strings.CutPrefix(path, "tasks/")
	lookup := reference
	if taskPath && strings.HasPrefix(taskKey, "default/") {
		lookup, defaultTask = "dispatch://"+issue, taskKey
	}
	ref, parsed := text.LocateSpan(lookup, text.Origins{}, false)
	return ref, defaultTask, parsed && ref.IssueKey != "" && (defaultTask == "" || ref.IssueKey == issue) &&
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
			if _, held := heldNeed(prior, reference); held || !workflowstore.IsQualifiedNeed(reference) {
				continue
			}
			if ref, _, ok := locatePlanNeed(reference); ok {
				named[ref.IssueKey] = struct{}{}
			}
		}
	}
	return slices.Sorted(maps.Keys(named))
}

type planLock struct {
	caller string
	plan   workflowstore.Plan
	carry  func(held *workflowstore.Plan, tasks []workflowstore.PlanTask)
}

type planDependencies struct {
	trees   *treelocks.Trees
	waiting removedTaskWaits
	refusal *apicode.Refused
}

func (s *server) lockPlanDependencies(ctx context.Context, tx pgx.Tx, write planLock) (planDependencies, error) {
	var held planDependencies
	var current *workflowstore.Plan
	candidate := write.plan
	walk := func(ctx context.Context, q pgx.Tx, holder treelocks.Holder) error {
		var err error
		if current, err = workflowstore.NewestPlan(ctx, q, write.plan.Issue); err != nil {
			return err
		}
		candidate.Tasks = slices.Clone(write.plan.Tasks)
		for i := range candidate.Tasks {
			candidate.Tasks[i].QualifiedNeeds = nil
		}
		if write.carry != nil {
			write.carry(current, candidate.Tasks)
		}
		reads, added := issuesNewToTasks(nil, current), issuesNewToTasks(current, &candidate)
		sees, err := core.SeesDependencies(ctx, q, write.caller, added)
		if err != nil {
			return err
		}
		if sees {
			reads = append(reads, added...)
		}
		if err := holder.Hold(ctx, reads); err != nil {
			return err
		}
		held.refusal = nil
		if err := preparePlanDependencies(ctx, q, write.caller, current, &candidate); err != nil {
			if errors.As(err, &held.refusal) {
				return nil
			}
			return err
		}
		_, err = workflowstore.NewDependencyGraph(q, holder).PlanCycle(ctx, &candidate)
		return err
	}
	var err error
	if held.trees, err = s.LockDependencyWrite(ctx, tx, core.PlanTrees(write.plan.Issue, walk), apicode.PlanInput); err != nil {
		return planDependencies{}, err
	}
	held.waiting, err = planRemovalWaiters(ctx, tx, current, candidate.Tasks)
	return held, err
}

func assertPlanDependencyGraph(ctx context.Context, tx pgx.Tx, holder treelocks.Holder, plan *workflowstore.Plan) error {
	var cycle []workflowstore.DependencyNode
	err := store.AsOwnerIn(ctx, tx, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		var err error
		cycle, err = workflowstore.NewDependencyGraph(q, holder).PlanCycle(ctx, plan)
		return err
	})
	if err != nil || len(cycle) == 0 {
		return err
	}
	issues := make([]string, len(cycle))
	for i, node := range cycle {
		issues[i] = node.Issue
	}
	seen, err := core.SeenIssueKeys(ctx, tx, issues)
	if err != nil {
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
			if label == "" || !slices.Contains(seen, node.Issue) {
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
	needs       []workflowstore.TaskNeed
	noticeIssue string
}

type removedTaskWaits map[string]removedTaskWaiter

func planRemovalWaiters(ctx context.Context, tx pgx.Tx, previous *workflowstore.Plan, candidate []workflowstore.PlanTask) (removedTaskWaits, error) {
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
	waiting := make(removedTaskWaits)
	remember := func(issue string, need workflowstore.TaskNeed) {
		waiter := waiting[issue]
		if need.Issue == previous.Issue && slices.Contains(removed, need.TaskKey) &&
			!slices.ContainsFunc(waiter.needs, func(held workflowstore.TaskNeed) bool { return held.TaskKey == need.TaskKey }) {
			waiter.needs = append(waiter.needs, need)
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
		recipient, err := readPlanRemovalNoticeRecipient(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		waiter.noticeIssue = recipient.noticeIssue
		waiting[issue] = waiter
	}
	return waiting, nil
}

type planRemovalNoticeRecipient struct {
	noticeIssue    string
	noticeSeen     bool
	architectIssue string
	waiterVisible  bool
}

func readPlanRemovalNoticeRecipient(ctx context.Context, tx pgx.Tx, issue string) (recipient planRemovalNoticeRecipient, err error) {
	err = store.AsOwner(ctx, tx, store.OwnerDerivesIssueEvents, func(tx pgx.Tx) error {
		if recipient, err = planRemovalNoticeRecipientOf(ctx, tx, issue); err != nil {
			return err
		}
		project, _, err := core.IssueProject(ctx, tx, recipient.noticeIssue)
		recipient.noticeSeen = project != "" && core.ProjectSeen(ctx)(project)
		return err
	})
	return recipient, err
}

func planRemovalNoticeRecipientOf(ctx context.Context, tx pgx.Tx, issue string) (planRemovalNoticeRecipient, error) {
	recipient := planRemovalNoticeRecipient{noticeIssue: issue, architectIssue: issue}
	holder, err := core.ReadTaskPlanHolder(ctx, tx, issue)
	if err != nil || !holder.Current || holder.TeamIssue == "" || holder.TeamIssue == issue {
		return recipient, err
	}
	recipient.architectIssue = holder.TeamIssue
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
		recipient.noticeIssue = holder.TeamIssue
		recipient.waiterVisible = !private
	}
	return recipient, nil
}

func (s *server) queueRemovedPlanTaskNotices(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger,
	selected *workflowstore.Plan, waiting removedTaskWaits,
) ([]*model.Event, error) {
	actor := model.Actor{Kind: "system", ID: "task-dependencies"}
	var events []*model.Event
	for issue, waiter := range waiting {
		recipient, err := readPlanRemovalNoticeRecipient(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		if recipient.noticeIssue != waiter.noticeIssue {
			return nil, core.ErrReportStale
		}
		dependencyProject, dependencyPrivate, err := core.IssueProject(ctx, tx, selected.Issue)
		if err != nil {
			return nil, err
		}
		role := legionRoleTokenOf(recipient.architectIssue, "architect")
		subject := "This issue"
		dependencyVisible := dependencyProject != "" && !dependencyPrivate
		if dependencyPrivate {
			noticeProject, _, err := core.IssueProject(ctx, tx, recipient.noticeIssue)
			if err != nil {
				return nil, err
			}
			dependencyVisible = dependencyProject == noticeProject
		}
		if recipient.noticeIssue != issue {
			subject = "Work held by this team"
			if recipient.waiterVisible {
				subject = "dispatch://" + issue
			}
		}
		for _, need := range waiter.needs {
			if selected.TaskByKey(need.TaskKey) != nil {
				continue
			}
			if issue == selected.Issue && !slices.ContainsFunc(selected.Tasks, func(task workflowstore.PlanTask) bool {
				return slices.ContainsFunc(task.QualifiedNeeds, func(current workflowstore.TaskNeed) bool {
					return current.Issue == need.Issue && current.TaskKey == need.TaskKey
				})
			}) {
				continue
			}
			dependency := "a task it depends on"
			if dependencyVisible {
				dependency = need.Reference
			}
			body := fmt.Sprintf("dispatch://role/%s The selected plan removed %s. %s still waits for that task's result.", role, dependency, subject)
			err := store.AsOwner(ctx, tx, store.OwnerDerivesIssueEvents, func(tx pgx.Tx) error {
				return ledger.AsOwner(store.OwnerDerivesIssueEvents, recipient.noticeSeen, func() error {
					created, err := s.queuePlanTaskNotice(ctx, tx, ledger, recipient.noticeIssue, actor, body, core.MentionForTarget("role:"+role, "steer"))
					events = append(events, created)
					return err
				})
			})
			if err != nil {
				return nil, err
			}
		}
	}
	return events, nil
}

func (s *server) queuePlanTaskNotice(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger,
	issue string, actor model.Actor, body string, mention model.Mention,
) (*model.Event, error) {
	owner := core.IssueOwner(issue)
	comment := model.Comment{
		ID: core.CommentRowID(), IssueKey: owner.IssueKey, Author: actor, Body: body,
		Mentions: []model.Mention{mention}, Deliveries: []model.CommentDelivery{},
	}
	reads, err := core.ReadNewComment(ctx, tx, comment)
	if err != nil {
		return nil, err
	}
	stored, err := core.QueueCommentRow(ctx, tx, ledger, &comment, graphstore.VisibilityProject, "", reads)
	if err != nil {
		return nil, err
	}
	if err := core.QueueExec(ledger, `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, $2, $3, null)`, comment.ID, mention.Target, mention.Delivery); err != nil {
		return nil, err
	}
	var attempt model.CommentDelivery
	if err := core.QueueMentionAttempt(ledger, comment.ID, mention, &attempt); err != nil {
		return nil, err
	}
	references, err := s.QueueCommentReferences(ctx, tx, ledger, comment, reads)
	if err != nil {
		return nil, err
	}
	created, err := s.QueueCommentCreated(ctx, tx, ledger, owner, &comment, "", core.CommentThreadTarget{}, "", references,
		core.CommentResolution{Mentions: comment.Mentions, DecidesRoutes: true}, stored, reads)
	if err != nil {
		return nil, err
	}
	var intents []string
	if err := core.QueueMentionIntents(ledger, comment, comment.Mentions, &intents); err != nil {
		return nil, err
	}
	return created, nil
}
