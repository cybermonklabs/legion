package api

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type taskGateResult struct {
	accepted          bool
	failing           []string
	sourceTask        string
	snapshot          *workflowstore.TaskWorkflow
	deciding          []string
	carried           []string
	verification      []string
	verificationBasis joinedVerificationBasis
	sourceReceipt     string
	forwardFrom       string
	joinedProof       *joinedMergeProof
}

func taskMergeProducer(w *workflowstore.TaskWorkflow, repo string, number int) *workflowstore.TaskAttempt {
	var producer *workflowstore.TaskAttempt
	var separatelyMerges bool
	for i := range w.Attempts {
		a := &w.Attempts[i]
		slot := w.Slot(a.TaskKey)
		if slot == nil || slot.Serves != nil || w.TaskResultAttempt(slot) != a {
			continue
		}
		pull := workflowstore.ResultPullRequest(a)
		if pull == nil || pull.Number != number || !strings.EqualFold(pull.Repository, repo) {
			continue
		}
		selected := w.Plan.TaskByKey(a.TaskKey)
		if selected == nil || !workflowstore.PlanTask(a.Definition).ProducesWork() && (selected.Merges == nil || !*selected.Merges) {
			continue
		}
		merges := w.SeparatelyMerges(*selected)
		if !merges && a.Report.PullRequest == nil {
			continue
		}
		if producer != nil {
			return nil
		}
		producer, separatelyMerges = a, merges
	}
	if !separatelyMerges {
		return nil
	}
	return producer
}

type joinedContentScope struct {
	Base   string `json:"base"`
	Commit string `json:"commit"`
}

type joinedMergeProof struct {
	Scopes []joinedContentScope `json:"scopes"`
	Tree   string               `json:"tree"`
}

func (g *GateReader) taskMergeEvidence(ctx context.Context, w *workflowstore.TaskWorkflow, head, repo, base string, number int) (taskGateResult, error) {
	issue := w.Issue
	producer := taskMergeProducer(w, repo, number)
	if producer == nil || !producer.PassStands {
		return taskGateResult{failing: []string{"task_pull_request_binding"}}, nil
	}
	contributors := w.MergeContributors(producer)
	joinedHead := producer.Report.Commit
	type checkHead struct {
		commit string
		base   string
		joined bool
	}
	compared := make(map[checkHead]bool)
	var carried, deciding []string
	var joinedScopes []joinedContentScope
	carries := func(a *workflowstore.TaskAttempt, component bool) (bool, error) {
		if a == nil || !a.PassStands || a.Report == nil || !commitid.Valid(a.Report.Commit) {
			return false, nil
		}
		if !component && a.Report.Commit == head {
			deciding = append(deciding, a.Report.ID)
			return true, nil
		}
		checked := checkHead{commit: a.Report.Commit, base: base, joined: component}
		if component {
			launch := taskReportLaunch(a, repo)
			if launch == nil || !commitid.Valid(launch.ReviewBase) {
				return false, nil
			}
			checked.base = launch.ReviewBase
			scope := joinedContentScope{Base: checked.base, Commit: checked.commit}
			if !slices.Contains(joinedScopes, scope) {
				joinedScopes = append(joinedScopes, scope)
			}
		}
		pass, known := compared[checked]
		if !known {
			var err error
			if component {
				pass, err = g.joinedHeadContains(ctx, repo, checked.base, joinedHead, checked.commit)
			} else {
				pass, err = g.acceptanceCarries(ctx, issue, repo, base, []conflicts.ForwardMergePair{{From: checked.commit, To: head}})
			}
			if err != nil {
				return false, err
			}
			compared[checked] = pass
		}
		if pass {
			deciding = append(deciding, a.Report.ID)
			if !slices.Contains(carried, a.Report.ID) {
				carried = append(carried, a.Report.ID)
			}
		}
		return pass, nil
	}
	if pass, err := carries(producer, false); err != nil || !pass {
		return taskGateResult{failing: []string{"task_delivery_head"}}, err
	}
	accepted := true
	componentPass := make(map[string]bool, len(contributors)-1)
	for _, task := range w.Plan.Tasks {
		input := contributors[task.TaskKey()]
		if input == nil || input == producer || taskReportLaunch(input, repo) == nil {
			continue
		}
		pass, err := carries(input, true)
		if err != nil {
			return taskGateResult{}, err
		}
		componentPass[input.TaskKey] = pass
	}
	passed := make(map[string]bool, len(contributors))
	var failing []string
	plannedChecks := w.MergePlanChecks(workflowstore.PlanTask(producer.Definition))
	for _, task := range w.Plan.Tasks {
		if !task.Checking() {
			continue
		}
		slot := w.Slot(task.TaskKey())
		if slot == nil || slot.Cancelled {
			continue
		}
		a := w.TaskResultAttempt(slot)
		if task.Role == workflowstore.RoleAcceptance {
			if w.Plan.Group != "owner-alone" && (a == nil || a.LatestLaunch() == nil || a.LatestLaunch().Placement == nil ||
				a.LatestLaunch().Placement.PullRequest != number || !strings.EqualFold(a.LatestLaunch().Placement.Repository, repo)) &&
				!slices.ContainsFunc(plannedChecks, func(check workflowstore.PlanTask) bool { return check.TaskKey() == task.TaskKey() }) {
				continue
			}
			pass, err := carries(a, false)
			if err != nil {
				return taskGateResult{}, err
			}
			accepted = accepted && pass
			continue
		}
		if !slices.ContainsFunc(task.Attests, func(name string) bool { return taskContributionNamed(w, contributors, name) }) {
			continue
		}
		ok, err := carries(a, checksJoinedComponents(w, a, producer, contributors, repo))
		if err != nil {
			return taskGateResult{}, err
		}
		if !ok {
			failing = append(failing, "task_check:"+task.ID)
			continue
		}
		for _, key := range a.Independent {
			if contributors[key] == producer || componentPass[key] {
				passed[key] = true
			}
		}
	}
	for _, task := range w.Plan.Tasks {
		if input := contributors[task.TaskKey()]; input != nil && workflowstore.PlanTask(input.Definition).ProducesWork() {
			if w.Plan.Group != "owner-alone" && !passed[task.TaskKey()] {
				failing = append(failing, "independent_pass:"+task.ID)
			} else if input != producer && !componentPass[task.TaskKey()] {
				failing = append(failing, "joined_input:"+task.ID)
			}
		}
	}
	var joinedProof *joinedMergeProof
	if accepted && len(failing) == 0 && len(joinedScopes) != 0 {
		tree, err := g.joinedMergeTree(ctx, repo, number, base, head, joinedHead, joinedScopes)
		if err != nil {
			return taskGateResult{}, err
		}
		if tree == "" {
			failing = append(failing, "joined_merge_content")
		} else {
			joinedProof = &joinedMergeProof{Scopes: joinedScopes, Tree: tree}
		}
	}
	if len(carried) > 0 && !slices.Contains(carried, producer.Report.ID) {
		carried = append(carried, producer.Report.ID)
	}
	var forwardFrom string
	if joinedHead != head {
		forwardFrom = joinedHead
	}
	return taskGateResult{
		accepted: accepted, failing: failing, sourceTask: producer.Task, snapshot: w,
		carried: carried, deciding: deciding, sourceReceipt: producer.Report.ID, forwardFrom: forwardFrom, joinedProof: joinedProof,
	}, nil
}

func checksJoinedComponents(w *workflowstore.TaskWorkflow, check, producer *workflowstore.TaskAttempt, contributors map[string]*workflowstore.TaskAttempt, repo string) bool {
	if taskReportLaunch(check, repo) == nil {
		return false
	}
	found := false
	for _, edge := range check.Inputs {
		if !edge.Attests {
			continue
		}
		source := w.Attempt(edge.Attempt)
		if source == nil || source == producer || contributors[source.TaskKey] != source ||
			taskReportLaunch(source, repo) == nil || source.Report.Commit != check.Report.Commit {
			return false
		}
		found = true
	}
	return found
}

func taskReportLaunch(attempt *workflowstore.TaskAttempt, repo string) *workflowstore.AttemptLaunch {
	if attempt == nil || attempt.Report == nil {
		return nil
	}
	i := slices.IndexFunc(attempt.Launches, func(launch workflowstore.AttemptLaunch) bool {
		return uint64(launch.Number) == attempt.Report.Launch && launch.Session == attempt.Report.Session &&
			launch.Placement != nil && strings.EqualFold(launch.Placement.Repository, repo)
	})
	if i < 0 {
		return nil
	}
	return &attempt.Launches[i]
}

func (g *GateReader) joinedHeadContains(ctx context.Context, repo, base, head, input string) (bool, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return false, fmt.Errorf("read the joined ancestry: %q is not a repository", repo)
	}
	token, err := g.contentsToken(ctx, owner, name, repo)
	if err != nil {
		return false, err
	}
	return g.s.deps.GitHub.JoinedComponentPreserved(ctx, token, owner, name, base, input, head)
}

func (g *GateReader) joinedMergeTree(ctx context.Context, repo string, number int, base, head, joinedHead string, scopes []joinedContentScope) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return "", fmt.Errorf("read the protected merge candidate: %q is not a repository", repo)
	}
	token, err := g.contentsToken(ctx, owner, name, repo)
	if err != nil {
		return "", err
	}
	candidate, err := g.s.deps.GitHub.ProtectedMergeCandidate(ctx, token, owner, name, number, base, head)
	if err != nil {
		return "", err
	}
	if candidate != head {
		if joinedHead != head {
			scopes = []joinedContentScope{{Base: base, Commit: head}}
		}
		for _, scope := range scopes {
			holds, err := g.s.deps.GitHub.JoinedComponentPreserved(ctx, token, owner, name, scope.Base, scope.Commit, candidate)
			if err != nil || !holds {
				return "", err
			}
		}
	}
	tree, err := g.s.deps.GitHub.CommitTree(ctx, token, owner, name, candidate)
	if err == nil && commitid.Zero(tree) {
		return "", fmt.Errorf("the protected merge candidate of %s#%d has a zero root tree", repo, number)
	}
	return tree, err
}

func hasJoinedMerge(w *workflowstore.TaskWorkflow) bool {
	if !w.Open || !w.Plan.TaskForm() {
		return false
	}
	return slices.ContainsFunc(w.Plan.Tasks, func(task workflowstore.PlanTask) bool {
		source := w.TaskResultAttempt(w.Slot(task.TaskKey()))
		return source != nil && workflowstore.PlanTask(source.Definition).ProducesWork() && w.SeparatelyMerges(task) &&
			!source.Delivered && len(w.MergeContributors(source)) > 1
	})
}

func (g *GateReader) settleJoinedTaskMerges(ctx context.Context, issue string) error {
	type candidate struct {
		repo, head, base string
		number           int
	}
	rows, err := g.s.deps.Store.Pool.Query(ctx, `
		select h.repo, h.head_sha, b.base_sha as base, h.number
		from pull_request_heads h
		join merge_window_repositories b on b.repo = lower(h.repo) and b.default_branch = h.base_ref
		where h.issue_key = $1 and h.state in ('open', 'merged') and h.attribution_complete
		  and exists (select from workflow_task_attempt_inputs i where i.issue_key = $1 and not i.attests)
		order by h.repo, h.number`, issue)
	if err != nil {
		return err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.repo, &c.head, &c.base, &c.number)
		return c, err
	})
	if err != nil || len(candidates) == 0 {
		return err
	}
	snapshot, err := g.s.readIssueWorkflow(ctx, issue)
	if err != nil {
		return err
	}
	w := snapshot.TaskWorkflow
	if !w.Open || !w.Plan.TaskForm() {
		return nil
	}
	openJoined := hasJoinedMerge(w)
	for _, c := range candidates {
		pull := w.Pull(c.repo, c.number)
		if pull == nil || pull.Head != c.head {
			continue
		}
		if pull.Protected {
			var source *workflowstore.TaskAttempt
			for i := range w.Attempts {
				attempt := &w.Attempts[i]
				if !workflowstore.PlanTask(attempt.Definition).ProducesWork() || !w.JoinedDeliveryOwed(pull, attempt.Report) {
					continue
				}
				if source != nil {
					source = nil
					break
				}
				source = attempt
			}
			if source != nil {
				if err := g.settleLandedJoinedTask(ctx, w, pull, source); err != nil {
					return err
				}
			}
			continue
		}
		if !openJoined || pull.State != "open" {
			continue
		}
		source := taskMergeProducer(w, c.repo, c.number)
		if source == nil || !source.PassStands ||
			!(w.NeedsJoinedCarry(source, pull) || w.HasJoinedApproval(pull, source.Report.ID)) {
			continue
		}
		if _, err := g.ResultsAt(ctx, issue, c.head, c.repo, c.base, c.number); err != nil {
			return err
		}
	}
	return nil
}

func (g *GateReader) recordTaskCarry(ctx context.Context, issue, repo string, number int, base, head string, evidence taskGateResult, admit bool) error {
	s := g.s
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwners(ctx, tx, store.IssueOwner(issue)); err != nil {
		return err
	}
	held, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return err
	}
	prior := evidence.snapshot
	if prior == nil || !held.Open || held.Revision != prior.Revision || !sameSelectedTaskPlan(held.Plan, prior.Plan) {
		return errReportStale
	}
	priorPull := prior.Pull(repo, number)
	pull := held.Pull(repo, number)
	source := taskMergeProducer(held, repo, number)
	if priorPull == nil || priorPull.State != "open" || priorPull.Head != head || !strings.EqualFold(priorPull.HeadRepository, repo) ||
		pull == nil || pull.State != "open" || pull.Head != head || pull.Base != priorPull.Base || !strings.EqualFold(pull.HeadRepository, repo) ||
		source == nil || source.Task != evidence.sourceTask || !source.PassStands {
		return errReportStale
	}
	if !admit {
		return g.withdrawJoinedCarry(ctx, tx, held, pull, base, source)
	}
	for _, id := range evidence.deciding {
		if !slices.ContainsFunc(held.Attempts, func(a workflowstore.TaskAttempt) bool {
			return a.PassStands && a.Report.ID == id
		}) {
			return errReportStale
		}
	}
	var joined []byte
	if evidence.joinedProof != nil {
		joined, err = json.Marshal(evidence.joinedProof)
		if err != nil {
			return err
		}
	}
	var eligible, recorded int
	err = tx.QueryRow(ctx, `
		with eligible as (
			select a.issue_key, r.id as receipt_id, lower(p.repo) as repository, p.number as pull_request,
			       p.base_ref, p.head_sha
			from workflow_run_reports r
			join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
			join workflow_task_slots s on s.issue_key = a.issue_key and s.task_key = a.task_key
			  and coalesce(s.attempt, s.result_attempt) = a.id
			join pull_request_heads p on p.issue_key = a.issue_key and lower(p.repo) = lower($3) and p.number = $4
			join merge_window_repositories b on b.repo = lower(p.repo) and b.default_branch = p.base_ref
			where r.issue_key = $1 and r.id = any($2::text[]::uuid[]) and r.state in ('accepted', 'applied') and r.task_decision = 'pass'
			  and not s.cancelled and p.attribution_complete and p.head_sha = $6
			  and (s.closed_at is null or not exists (
			      select from workflow_task_failure_rounds round
			      where round.issue_key = s.issue_key and round.merged_into is null and a.id = any(round.failed)
			  ))
			  and p.state = 'open' and b.base_sha = $5 and p.base_ref = $7
		), recorded as (
			insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha, joined_scopes)
			select e.issue_key, e.receipt_id, e.repository, e.pull_request, e.base_ref, $5, e.head_sha,
			       case when e.receipt_id::text = $8 then $9::jsonb end from eligible e
			where (select count(*) from eligible) = cardinality($2::text[])
			on conflict (issue_key, repository, pull_request, base_ref, head_sha, receipt_id, base_sha)
			do update set joined_withdrawn = false,
			              joined_scopes = coalesce(excluded.joined_scopes, workflow_task_carried_heads.joined_scopes)
			where (workflow_task_carried_heads.joined_scopes is null or excluded.joined_scopes is not null)
			  and (workflow_task_carried_heads.joined_withdrawn or
			       excluded.joined_scopes is distinct from workflow_task_carried_heads.joined_scopes)
			returning receipt_id
		)
		select (select count(*) from eligible), (select count(*) from recorded)`,
		issue, evidence.carried, repo, number, base, head, priorPull.Base, evidence.sourceReceipt, joined).Scan(&eligible, &recorded)
	if err != nil {
		return err
	}
	if eligible != len(evidence.carried) {
		return errReportStale
	}
	if evidence.joinedProof != nil {
		if err := recordJoinedApproval(ctx, tx, issue, repo, number, priorPull.Base, base, head, evidence); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return g.confirmJoinedApproval(ctx, issue, repo, number, priorPull.Base, base, head, evidence, recorded != 0)
	}
	if recorded == 0 {
		return tx.Commit(ctx)
	}
	return g.publishTaskCarry(ctx, tx, held, evidence.sourceTask)
}

func (g *GateReader) publishTaskCarry(ctx context.Context, tx pgx.Tx, held *workflowstore.TaskWorkflow, task string) error {
	s := g.s
	if err := workflowstore.TaskReadinessChanged(ctx, tx, held.Plan, []string{task}); err != nil {
		return err
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(held.Issue).event(
		report.TaskChangedEvent, model.Actor{Kind: "system", ID: "dispatch"}, report.TaskChanged{Task: task}))
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(ctx, event)
	return nil
}

// sameSelectedTaskPlan reports whether the issue still selects the exact task plan the gate's
// evidence was read under. A task plan's plan.recorded event has no owner and moves no issue's
// last_seq, so the workflow's Revision does not show a plan write. A newly selected plan, a new
// version of the selected plan, and a write at the same version that fills task metadata or sets
// the production check role (workflowstore.PutPlan) each leave Revision as it was. So the whole
// plan is compared: its id, generation, document, group, production check role and tasks.
func sameSelectedTaskPlan(held, prior *workflowstore.Plan) bool {
	return held.TaskForm() && prior.TaskForm() && reflect.DeepEqual(held, prior)
}

func taskContributionNamed(w *workflowstore.TaskWorkflow, tasks map[string]*workflowstore.TaskAttempt, slug string) bool {
	task := w.PlanTask(slug)
	return task != nil && tasks[task.TaskKey()] != nil
}
