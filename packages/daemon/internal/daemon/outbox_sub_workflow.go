package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (r *outbox) subWorkflowView(ctx context.Context, request record.SubWorkflowBindRequest) error {
	client, ok := r.dispatch.(interface {
		BindSubWorkflowView(context.Context, string, dispatch.SubWorkflowViewRequest) (dispatch.SubWorkflowViewReceipt, error)
	})
	if !ok {
		return fmt.Errorf("the Dispatch client cannot create sub-workflow views")
	}
	key := request.RequestKey()
	receipt, err := client.BindSubWorkflowView(ctx, key, dispatch.SubWorkflowViewRequest{
		Parent: request.Issue, Generation: request.Generation, Task: request.Task, BlockID: request.BlockID,
		View: true, ArtifactID: request.ArtifactID, Version: request.Version,
	})
	if err != nil {
		return err
	}
	if !receipt.View || receipt.Child == request.Issue || !claim.IsIssueKey(receipt.Child) ||
		!claim.KeyOfProject(claim.ProjectOfKey(request.Issue), receipt.Child) || receipt.Revision <= 0 {
		return fmt.Errorf("Dispatch returned an invalid view receipt for %s task %s: %+v", request.Issue, request.Task, receipt)
	}
	_, err = intake.ApplyFact(ctx, r.pool, "outbox", key, intake.SubWorkflowBound{
		Issue: request.Issue, Generation: request.Generation, Task: request.Task, BlockID: request.BlockID,
		Child: receipt.Child, Revision: receipt.Revision, View: true,
	}, r.handlers...)
	return err
}

func (r *outbox) subWorkflowInclusion(ctx context.Context, row record.OutboxRow, request record.SubWorkflowInclusionRequest) error {
	bindings, err := store.ReadOnly(ctx, r.pool, "read the child workflow reports for the merged pull request", func(ctx context.Context, tx pgx.Tx) ([]record.SubWorkflow, error) {
		found := make([]record.SubWorkflow, 0, len(request.Children))
		for _, child := range request.Children {
			binding, ok, err := r.records.SubWorkflowOf(ctx, tx, child)
			if err != nil {
				return nil, err
			}
			if ok && !binding.View && binding.ReportCurrent && binding.Issue == request.Issue && binding.Generation == request.Generation {
				found = append(found, binding)
			}
		}
		return found, nil
	})
	if err != nil || len(bindings) == 0 {
		return err
	}
	repository, err := ghrepo.Parse("the containing pull request's repository", request.Repo)
	if err != nil {
		return err
	}
	github, err := implementClient(ctx, r.tokens, r.githubAPI, r.repositories.serving(repository))
	if err != nil {
		return err
	}
	included := make(map[string]int64, len(bindings))
	for _, binding := range bindings {
		if len(binding.ReportedHeads) != 1 {
			continue
		}
		for repo, head := range binding.ReportedHeads {
			if !strings.EqualFold(request.Repo, repo) {
				continue
			}
			if head == request.Head {
				included[binding.Child] = binding.ReportRevision
				continue
			}
			answer, err := github.Compare(ctx, head, request.Head)
			if err != nil {
				return fmt.Errorf("check if %s's report is in %s#%d: %w", binding.Child, request.Repo, request.Number, err)
			}
			switch answer.Status {
			case "ahead", "identical":
				included[binding.Child] = binding.ReportRevision
			case "behind", "diverged":
			default:
				return fmt.Errorf("GitHub returned comparison status %q", answer.Status)
			}
		}
	}
	if len(included) == 0 {
		return nil
	}
	_, err = intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("sub-workflow-inclusion:%d", row.ID),
		intake.SubWorkflowIncluded{Request: request, Children: included}, r.handlers...)
	return err
}

// The issue lock also covers the case where the pending take-in row did not yet exist when a
// start was leased. The send-side census locks the issue before reading the durable start marker.
func (r *outbox) subWorkflowStartFence(ctx context.Context, tx pgx.Tx, issue, tree string) (bool, error) {
	var key string
	err := tx.QueryRow(ctx, `select key from issues where key = $1 for share`, issue).Scan(&key)
	if err != nil && err != pgx.ErrNoRows {
		return false, err
	}
	return r.subWorkflowStartStanding(ctx, tx, issue, tree, true)
}

func (r *outbox) subWorkflowStartStanding(ctx context.Context, tx pgx.Tx, issue, tree string, lock bool) (bool, error) {
	query := `select operation::text from take_ins where kind = 'sub_workflow' and state = 'pending'
		and issues @> array[$1::text] order by operation limit 1`
	if lock {
		query += " for share"
	}
	var operation string
	err := tx.QueryRow(ctx, query, issue).Scan(&operation)
	if err == nil {
		return false, routineWaiting{err: wait.Errorf("the start of %s waits for sub-workflow operation %s", issue, operation)}
	}
	if err != pgx.ErrNoRows {
		return false, err
	}
	binding, found, err := r.records.SubWorkflowOf(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	if !found || binding.View {
		return !found, nil
	}
	// In the locked check this read also fences a start leased before the
	// receipt moved its issue. An independent start must not run as a child start.
	var managingTree string
	err = tx.QueryRow(ctx, `select tree from issues where key = $1`, issue).Scan(&managingTree)
	if err != nil && err != pgx.ErrNoRows {
		return false, err
	}
	if tree != managingTree {
		return false, nil
	}
	if !binding.Started {
		return false, routineWaiting{err: wait.Errorf("%s waits for task %s of %s to start", issue, binding.Task, binding.Issue)}
	}
	return true, nil
}
