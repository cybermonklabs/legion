package record

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type DeliveredReview struct {
	Entry        int64
	Worker       claim.Token
	Agent        claim.Agent
	PriorSession string
	Tree         string
	Delivery     Merge
	PullTask     string
	PullBranch   string
	PullBase     string
	PullMerge    string
	PullMergedAt time.Time
	Inputs       string
	JoinPins     map[string]string `json:"-"`
	Targets      map[string]ReviewedImplementation
	Reported     bool
}

type ReviewedImplementation struct {
	Head   string
	Block  string
	Inputs string
}

func (d DeliveredReview) SessionAgent() plan.AgentID {
	return (plan.Agent{Key: string(d.Agent)}).ID()
}

// DeliveredReviewRefusal explains why an owed review has no runnable assignment.
type DeliveredReviewRefusal struct {
	Reason         string
	NotIndependent bool
}

func (r *DeliveredReviewRefusal) Error() string { return r.Reason }

func ReviewOfDelivery(ctx context.Context, records Store, tx pgx.Tx, issue Issue, a ReviewAssignment, renames ghrepo.Renames) (*DeliveredReview, error) {
	if issue.Phase != phase.Verifying || !issue.Merge.Merged() || issue.Generation != a.Generation {
		return nil, nil
	}
	if OutOfWorkflow(issue.Status) {
		return nil, &DeliveredReviewRefusal{Reason: fmt.Sprintf("The issue is %s. It must return to the workflow before starting a review.", issue.Status)}
	}
	stored, err := records.Plan(ctx, tx, a.Issue, a.Generation)
	if err != nil || stored == nil || !stored.TaskAttestations {
		return nil, err
	}
	owed, err := IndependentPassesOwedForPlan(ctx, tx, records, issue, stored, renames)
	if err != nil || len(owed) == 0 {
		return nil, err
	}
	pull, err := reviewDeliveryPull(ctx, records, tx, issue, a)
	if err != nil {
		return nil, err
	}
	if pull == nil {
		return nil, &DeliveredReviewRefusal{Reason: "The record has no delivery of this issue for that pull request and head."}
	}
	owner, found := stored.TaskOf(pull.Task)
	if !found {
		return nil, &DeliveredReviewRefusal{Reason: "The current plan has no task for that delivered pull request."}
	}
	inputs, pins, ready := deliveryReviewInputs(stored, owner)
	if !ready {
		return nil, &DeliveredReviewRefusal{Reason: "The delivered head has no recorded join of the task's current inputs."}
	}
	targets := make(map[string]ReviewedImplementation)
	for _, requirement := range owed {
		id, head := requirement.Task, requirement.Head
		row, found := stored.TaskOf(id)
		if !found || !stored.Implements(id) {
			continue
		}
		if id == owner.Task {
			if head != a.Head {
				continue
			}
		} else if !slices.Contains(stored.ImplementationInputs(owner.Task), id) || owner.JoinedInputs[id] != head ||
			!pull.AttestationRead(a.Generation).AttestationForward().Covers(owner.JoinedHead, a.Head) {
			continue
		}
		if !commitid.Valid(head) {
			continue
		}
		snapshot, _, ready := deliveryReviewInputs(stored, row)
		if ready {
			targets[id] = ReviewedImplementation{Head: head, Block: row.BlockID, Inputs: snapshot}
		}
	}
	if len(targets) == 0 {
		return nil, &DeliveredReviewRefusal{Reason: "The requested head covers no implementation with ready inputs and an independent pass still owed."}
	}
	runs, err := records.OpenRuns(ctx, tx, []string{a.Issue})
	if err != nil {
		return nil, err
	}
	for _, run := range runs {
		if run.Ref.Generation() == a.Generation && (run.Role == claim.RoleReviewer || run.Role == claim.RoleTester ||
			plan.Type(run.Kept.Type) == plan.TypeReview || plan.Type(run.Kept.Type) == plan.TypeTesting) {
			return nil, &DeliveredReviewRefusal{Reason: "A reviewer or tester already has an open run in this generation."}
		}
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, err
	}
	worker, err := claim.NewToken(project, issue.Key, claim.RoleReviewer)
	if err != nil {
		return nil, err
	}
	agent, named := worker.Slot()
	if !named {
		return nil, fmt.Errorf("claim %s names no reviewer", worker)
	}
	scope := &DeliveredReview{Worker: worker, Agent: agent, Tree: issue.Tree, Delivery: issue.Merge,
		PullTask: pull.Task, PullBranch: pull.Branch, PullBase: pull.Base, PullMerge: pull.MergeSHA,
		PullMergedAt: pull.MergedAt, Inputs: inputs, JoinPins: pins, Targets: targets}
	for id := range targets {
		if !IndependentAssignedReview(stored, *scope, id) {
			delete(targets, id)
		}
	}
	if len(targets) == 0 {
		return nil, &DeliveredReviewRefusal{NotIndependent: true,
			Reason: "The built-in reviewer wrote the eligible work or its authorship is unknown."}
	}
	scope.PriorSession, _, err = records.ClaimSession(ctx, tx, worker)
	if err != nil {
		return nil, err
	}
	return scope, nil
}

func reviewDeliveryPull(ctx context.Context, records Store, tx pgx.Tx, issue Issue, a ReviewAssignment) (*PullRequest, error) {
	pull, err := records.PullRequestRowByNumber(ctx, tx, a.Repo, a.Number)
	if err != nil || pull == nil {
		return nil, err
	}
	if !IssueMerged(pull) || !pull.MergedAsOwn || pull.Issue != a.Issue || pull.HeadSHA != a.Head || pull.MergeSHA == "" ||
		!strings.EqualFold(pull.Repo, a.Repo) || !strings.EqualFold(pull.Repo, issue.Repo) {
		return nil, nil
	}
	return pull, nil
}

func deliveryReviewInputs(stored *StoredPlan, task PlanTask) (string, map[string]string, bool) {
	current, ready := stored.JoinInputs(task.Task)
	pins := joinedInputHeads(task.JoinedInputs)
	if !ready || !maps.Equal(pins, current) {
		return "", nil, false
	}
	return ReadInputsDigest(map[string]string{
		"block": task.BlockID, "passed": task.PassedHead, "joined": task.JoinedHead,
		"recorded": ReadComparedValue(task.JoinedInputs), "current": ReadComparedValue(current),
	}), pins, true
}

func CurrentDeliveredReview(ctx context.Context, records Store, tx pgx.Tx, issue Issue, a ReviewAssignment) (*StoredPlan, error) {
	d := a.Delivered
	if d == nil || d.Reported || d.Entry <= 0 || d.Worker == "" || d.Agent == "" || issue.Phase != phase.Verifying ||
		issue.Generation != a.Generation || issue.Tree != d.Tree || !sameReviewMerge(issue.Merge, d.Delivery) {
		return nil, nil
	}
	root, err := records.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil || root.TreeRun() != a.TreeGeneration || root.Lingers() {
		return nil, err
	}
	pull, err := reviewDeliveryPull(ctx, records, tx, issue, a)
	if err != nil || pull == nil {
		return nil, err
	}
	if pull.Task != d.PullTask || pull.Branch != d.PullBranch || pull.Base != d.PullBase || pull.MergeSHA != d.PullMerge || !pull.MergedAt.Equal(d.PullMergedAt) {
		return nil, nil
	}
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil || !stored.TaskAttestations {
		return nil, err
	}
	task, found := stored.TaskOf(d.PullTask)
	if !found {
		return nil, nil
	}
	inputs, _, ready := deliveryReviewInputs(stored, task)
	if !ready || inputs != d.Inputs || len(d.Targets) == 0 {
		return nil, nil
	}
	for id, target := range d.Targets {
		row, found := stored.TaskOf(id)
		if !found || !stored.Implements(id) || row.BlockID != target.Block {
			return nil, nil
		}
		current, _, ready := deliveryReviewInputs(stored, row)
		if !ready || current != target.Inputs {
			return nil, nil
		}
	}
	return stored, nil
}

func sameReviewMerge(a, b Merge) bool {
	return a.Number == b.Number && a.Head == b.Head && a.SHA == b.SHA && a.Base == b.Base &&
		strings.EqualFold(a.Repo, b.Repo) && a.MergedAt.Equal(b.MergedAt)
}

func FinishAssignedReview(ctx context.Context, tx pgx.Tx, a ReviewAssignment) error {
	tag, err := tx.Exec(ctx, `update review_assignments set delivered_review = jsonb_set(delivered_review, '{Reported}', 'true')
		where issue = $1 and generation = $2 and tree_generation = $3 and (delivered_review->>'Entry')::bigint = $4`,
		a.Issue, int64(a.Generation), int64(a.TreeGeneration), a.Delivered.Entry)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrReviewAssignmentStale
	}
	return nil
}

func AssignedReviewReceipt(reviews []SubmittedReview, a ReviewAssignment, session string) *SubmittedReview {
	for _, r := range reviews {
		if r.Session == session && r.Claim == a.Delivered.Worker && r.Entry == a.Delivered.Entry && r.Head == a.Head &&
			r.Number == a.Number && strings.EqualFold(r.Repo, a.Repo) &&
			(r.Event == ReviewApprove || r.Event == ReviewRequestChanges) {
			return &r
		}
	}
	return nil
}

func IndependentAssignedReview(stored *StoredPlan, d DeliveredReview, task string) bool {
	authors, known := stored.ImplementationAuthors(task)
	return core.IndependentPassStands(authors, known, []core.AttestedPass{{Agent: string(d.Agent), Current: true}})
}

func RecordAssignedReview(ctx context.Context, tx pgx.Tx, a ReviewAssignment, session string, review int64, report, verdict string) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into assigned_review_reports (entry, issue, generation, tree_generation, repo, number, head, scope, session, review_id, handoff, verdict)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) on conflict do nothing`, a.Delivered.Entry, a.Issue, int64(a.Generation),
		int64(a.TreeGeneration), a.Repo, a.Number, a.Head, a.Delivered, session, review, report, verdict)
	return err == nil && tag.RowsAffected() == 1, err
}

func ReportedAssignedReview(ctx context.Context, tx pgx.Tx, issue Issue, c supervise.Claim) (*ReviewAssignment, error) {
	generation := c.ServingRun()
	_, entry := c.ServingAt(generation, phase.Reviewing, claim.RoleReviewer)
	if entry <= 0 {
		return nil, nil
	}
	a := ReviewAssignment{Issue: issue.Key}
	err := tx.QueryRow(ctx, `select generation, tree_generation, repo, number, head, scope
		from assigned_review_reports where entry = $1 and issue = $2 and session = $3`, entry, issue.Key, c.Session).
		Scan(&a.Generation, &a.TreeGeneration, &a.Repo, &a.Number, &a.Head, &a.Delivered)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the reported assigned review of %s at entry %d: %w", issue.Key, entry, err)
	}
	if !a.ServedBy(c, c.Session) || a.Delivered.Tree != issue.Tree || c.Tree != issue.Tree {
		return nil, nil
	}
	a.Delivered.Reported = true
	return &a, nil
}

func AssignedReviewStands(ctx context.Context, records Store, tx pgx.Tx, issue Issue, stored *StoredPlan, task, head string) (bool, error) {
	rows, err := tx.Query(ctx, `select tree_generation, repo, number, head, scope from assigned_review_reports
		where issue = $1 and generation = $2 and verdict = 'pass' and scope->'Targets' ? $3`, issue.Key, int64(issue.Generation), task)
	if err != nil {
		return false, err
	}
	assignments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReviewAssignment, error) {
		a := ReviewAssignment{Issue: issue.Key, Generation: issue.Generation}
		var generation int64
		err := row.Scan(&generation, &a.Repo, &a.Number, &a.Head, &a.Delivered)
		a.TreeGeneration = uint64(generation)
		return a, err
	})
	if err != nil {
		return false, err
	}
	for _, a := range assignments {
		if a.Delivered == nil || a.Delivered.Targets[task].Head != head || !IndependentAssignedReview(stored, *a.Delivered, task) {
			continue
		}
		current, err := CurrentDeliveredReview(ctx, records, tx, issue, a)
		if err != nil || current != nil {
			return err == nil, err
		}
	}
	return false, nil
}

func (a ReviewAssignment) ServedBy(c supervise.Claim, session string) bool {
	d := a.Delivered
	if d == nil || d.Entry <= 0 || c.Token != d.Worker || c.Role != claim.RoleReviewer || c.Issue != a.Issue ||
		c.Session != session || session == "" || session == d.PriorSession || c.RunsNothing() ||
		c.SessionAgent != "" && c.SessionAgent != d.SessionAgent() {
		return false
	}
	generation, entry := c.ServingAt(a.Generation, phase.Reviewing, claim.RoleReviewer)
	if generation != a.Generation || entry != d.Entry {
		return false
	}
	if p := c.Pending; p != nil && p.ID == OutboxDeliveryID(entry) && p.Entry == entry && p.Phase == phase.Reviewing &&
		p.Generation == a.Generation && supervise.OwnRole(c.Role, p.Role) {
		return p.Agent == d.SessionAgent() || c.SessionAgent == d.SessionAgent()
	}
	return c.LastStartRow == entry && c.SessionAgent == d.SessionAgent()
}
