package checkkit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	reviewerHasTester    = "The task's assigned tester records this check when its CI job does not run."
	reviewerAwaitingType = "The reviewer's pass does not count until the planned step of unknown type starts."
	notCIResultRole      = "Only the testing step or its fallback attesting review step can decide this check when its CI job does not run."
)

type ciAttesterPlan struct {
	plan      *workflowstore.Plan
	readPlan  bool
	roleTypes map[string]string
	runs      []workflowstore.StepRead
	holders   []legionkit.IssueRoleHolderSetRecord
}

func ciResultRoleRefused(result *displaymodel.CheckResult) bool {
	return result.CIAbsent && (result.Role == "" || result.Role == workflowstore.RoleAcceptance)
}

// RoleNotCounted is why result counts for nothing, where its row alone decides that: its check's CI job did not run,
// and its role decides no check then. It is empty for each other result.
func RoleNotCounted(result displaymodel.CheckResult) string {
	if ciResultRoleRefused(&result) {
		return notCIResultRole
	}
	return ""
}

func annotateCIAttesters(ctx context.Context, q store.Queryer, results map[string][]displaymodel.CheckResult) error {
	_, atCut := asof.CutFrom(ctx)
	var plans map[string]ciAttesterPlan
	for _, block := range slices.Sorted(maps.Keys(results)) {
		group := results[block]
		for i := range group {
			result := &group[i]
			if !result.CIAbsent {
				continue
			}
			if ciResultRoleRefused(result) {
				result.NotCounted = notCIResultRole
				continue
			}
			if atCut {
				continue
			}
			basis, read := plans[result.IssueKey]
			if !read {
				var err error
				basis.runs, err = workflowstore.IssueSteps(ctx, q, result.IssueKey)
				if err != nil {
					return err
				}
				for i := range basis.runs {
					run := &basis.runs[i]
					if run.Kind == workflowstore.StepKindStep && run.Session == "" && run.EndedAt == nil && run.Agent != "" {
						set, _, err := legionkit.ReadIssueRoleHolderSet(ctx, q, result.IssueKey)
						if err != nil {
							return err
						}
						basis.holders = set.Holders
						break
					}
				}
				if plans == nil {
					plans = make(map[string]ciAttesterPlan)
				}
				plans[result.IssueKey] = basis
			}
			step := basis.recordingStep(*result)
			var stepType string
			if step != nil {
				stepType = step.Type
			}
			if stepType == "" {
				switch result.Role {
				case "tester":
					stepType = "testing"
				case "reviewer":
					stepType = "review"
				}
			}
			if stepType != "testing" && stepType != "review" {
				result.NotCounted = notCIResultRole
				continue
			}
			if stepType == "testing" {
				continue
			}
			if !basis.readPlan {
				var err error
				basis.plan, err = workflowstore.NewestPlan(ctx, q, result.IssueKey)
				if err != nil {
					return err
				}
				if basis.plan != nil && basis.plan.Document != nil {
					basis.roleTypes, err = ciPlanRoleTypes(ctx, q, *basis.plan.Document)
					if err != nil {
						return storedPlanErrorTold(ctx, q, result.IssueKey, basis.plan.Document.Version, err)
					}
				}
				basis.readPlan = true
				plans[result.IssueKey] = basis
			}
			var assigned bool
			if task := basis.taskOf(step); task != nil {
				result.NotCounted = basis.reviewerCIReason(task, result.Verdict == "pass")
			} else {
				var seq *int64
				if result.IssueKey == result.CheckIssueKey {
					seq = result.EventSeq
				}
				if err := q.QueryRow(ctx, `
					select exists (
						select 1 from jsonb_array_elements(coalesce((
							select payload->'holders' from events
							where issue_key = $1 and type = 'issue.role_holders_changed'
								and case when $3::bigint is null then created_at <= $2 else seq < $3 end
							order by seq desc limit 1
						), '[]'::jsonb)) as holder
						where holder->>'role' = 'tester'
					)`, result.IssueKey, result.CreatedAt, seq).Scan(&assigned); err != nil {
					return fmt.Errorf("read the testing assignment of result %s: %w", result.ID, err)
				}
			}
			if assigned {
				result.NotCounted = reviewerHasTester
			}
		}
	}
	return nil
}

func ciPlanRoleTypes(ctx context.Context, q store.Queryer, doc workflowstore.PlanDocument) (map[string]string, error) {
	stored, err := versions.Text(ctx, q, doc.ArtifactID, doc.Version)
	if err != nil {
		return nil, fmt.Errorf("read the selected plan %s at version %d: %w", doc.ArtifactID, doc.Version, err)
	}
	tree, err := stored.Tree()
	if err != nil {
		return nil, fmt.Errorf("read roles of the selected plan %s at version %d: %w", doc.ArtifactID, doc.Version, err)
	}
	var roles map[string]string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "plan_role" {
			if roleType, ok := node.Attrs.Block["type"].(string); ok {
				if roles == nil {
					roles = make(map[string]string)
				}
				roles[node.ID()] = roleType
			}
		}
		return true
	})
	return roles, nil
}

type storedPlanError struct {
	words string
	cause error
}

func (e *storedPlanError) Error() string { return e.words }

func (e *storedPlanError) Is(target error) bool { return errors.Is(e.cause, target) }

func storedPlanErrorTold(ctx context.Context, q store.Queryer, issue string, version int, err error) error {
	if store.ReadSQLState(err).PgError() != nil {
		return err
	}
	ctx, _, viewerErr := core.SnapshotViewerOf(ctx, q)
	switch {
	case errors.Is(viewerErr, core.ErrNoRequestViewer):
		return err
	case viewerErr == nil && core.IssueKeySeen(ctx)(issue):
		return &storedPlanError{words: fmt.Sprintf("The stored plan of %s at version %d could not be read.", issue, version), cause: err}
	}
	return &storedPlanError{words: "A stored plan could not be read.", cause: err}
}

func (b ciAttesterPlan) taskOf(step *workflowstore.StepRead) *workflowstore.PlanTask {
	if b.plan == nil {
		return nil
	}
	if len(b.plan.Tasks) == 1 {
		return &b.plan.Tasks[0]
	}
	if step != nil {
		return b.task(step.Task)
	}
	return nil
}

func (b ciAttesterPlan) recordingStep(result displaymodel.CheckResult) *workflowstore.StepRead {
	if result.Session == "" {
		return nil
	}
	var claim string
	for i := range b.holders {
		holder := &b.holders[i]
		if holder.Session == result.Session && holder.Role == result.Role && holder.WorksStep &&
			!holder.RecordedAt.After(result.CreatedAt) {
			claim = holder.Claim
			break
		}
	}
	var active *workflowstore.StepRead
	for i := len(b.runs) - 1; i >= 0; i-- {
		run := &b.runs[i]
		if run.Kind != workflowstore.StepKindStep || run.Role != result.Role ||
			run.StartedAt == nil || run.StartedAt.After(result.CreatedAt) ||
			(run.PullRequest != nil && result.CommitRepo != nil && !strings.EqualFold(run.PullRequest.Repo, *result.CommitRepo)) {
			continue
		}
		if run.Session == result.Session {
			return run
		}
		if active == nil && claim != "" && run.Agent == claim && run.Session == "" && run.EndedAt == nil {
			active = run
		}
	}
	return active
}

func (b ciAttesterPlan) task(id string) *workflowstore.PlanTask {
	for i := range b.plan.Tasks {
		if task := &b.plan.Tasks[i]; task.ID == id {
			return task
		}
	}
	return nil
}

func (b ciAttesterPlan) reviewerCIReason(task *workflowstore.PlanTask, passing bool) string {
	if reason := b.reviewerCIReasonAt(task, 0, passing); reason != "" {
		return reason
	}
	if task.Attesters != nil {
		for _, attester := range *task.Attesters {
			if also := b.task(attester.Task); also != nil {
				if reason := b.reviewerCIReasonAt(also, attester.Place, passing); reason != "" {
					return reason
				}
			}
		}
	}
	return ""
}

func (b ciAttesterPlan) reviewerCIReasonAt(task *workflowstore.PlanTask, at int, passing bool) string {
	place := 0
	var waiting bool
	for _, word := range task.Steps {
		for _, step := range workflowstore.JoinedSteps(word) {
			place++
			if at != 0 && place != at {
				continue
			}
			role, _, _ := strings.Cut(step, ":")
			if role == "tester" {
				return reviewerHasTester
			}
			if kind, declared := b.roleTypes[role]; declared {
				if kind == "testing" {
					return reviewerHasTester
				}
				continue
			}
			started := false
			for i := range b.runs {
				run := &b.runs[i]
				if run.Generation != b.plan.Generation || run.Kind != workflowstore.StepKindStep ||
					run.Task != task.ID || run.Place != place || run.Role != role {
					continue
				}
				if run.Type == "testing" {
					return reviewerHasTester
				}
				started = started || run.StartedAt != nil
			}
			if passing && !started && role != "implementer" && role != "reviewer" && role != workflowstore.RoleAcceptance {
				waiting = true
			}
		}
	}
	if waiting {
		return reviewerAwaitingType
	}
	return ""
}
