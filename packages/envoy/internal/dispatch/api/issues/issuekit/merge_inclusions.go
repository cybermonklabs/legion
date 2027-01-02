package issuekit

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// AskMergeInclusions asks whether the merged head of each task's pull request holds the commit the
// task's result reported, for each such question of workflow that has no stored answer. unanswered
// says that a question got no answer now. The caller holds no lock and stores the answers with
// workflowstore.RecordMergeInclusions.
func AskMergeInclusions(ctx context.Context, deps core.Deps, workflow *workflowstore.TaskWorkflow) (answers map[workflowstore.MergeInclusion]bool, unanswered bool) {
	client := deps.ResultsGitHubForAPI()
	if client == nil {
		return nil, false
	}
	answers = make(map[workflowstore.MergeInclusion]bool)
	reads := delivery.NewStoreReads(ctx, deps.ConflictWorker)
	for inclusion, repository := range workflow.OwedMergeInclusions() {
		included, err := askMergeInclusion(ctx, client, reads, repository, inclusion)
		if err != nil {
			slog.WarnContext(ctx, "dispatch: could not read a reported commit's inclusion in its merge",
				append([]any{"issue", workflow.Issue, "repository", inclusion.Repository, "reported", inclusion.Reported, "merge", inclusion.Merge}, apirefusal.LogFields(err)...)...)
			unanswered = true
			continue
		}
		answers[inclusion] = included
	}
	return answers, unanswered
}

func askMergeInclusion(ctx context.Context, client *githubapp.Client, reads *delivery.StoreReads, repository string, inclusion workflowstore.MergeInclusion) (bool, error) {
	if included, known := reads.Holds(ctx, repository, inclusion.Reported, inclusion.Head); known {
		return included, nil
	}
	owner, repo, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return false, err
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return false, err
	}
	return client.CommitOnBranch(ctx, token, owner, repo, inclusion.Head, inclusion.Reported)
}

// MergeWithoutReportNotices tells the issue's architect once per report and merge about each task
// whose merged pull request does not hold the commit its result reported, as a squash or a rebase
// before the merge leaves it: no stored fact can close such an issue.
func MergeWithoutReportNotices(ctx context.Context, q core.Queryer, workflow *workflowstore.TaskWorkflow) ([]legionkit.TaskNoticeMessage, error) {
	var notices []legionkit.TaskNoticeMessage
	for _, task := range workflow.Plan.Tasks {
		slot := workflow.Slot(task.TaskKey())
		inclusion, included, known := workflow.ReportMergeInclusion(workflow.TaskResultAttempt(slot))
		if !known || included || workflow.TaskCloseMerge(slot) != "" || !workflow.EffectiveSeparatelyMerges(task) {
			continue
		}
		key := "task-merge-without-report:" + inclusion.AcceptedReport + ":" + inclusion.Merge
		var told bool
		if err := q.QueryRow(ctx, `select exists (select from delivery_intents where dedupe_id = $1)`, key).Scan(&told); err != nil {
			return nil, err
		}
		if told {
			continue
		}
		architect, err := core.CurrentTaskArchitect(ctx, q, workflow.Issue)
		if err != nil || architect == "" {
			return nil, err
		}
		notices = append(notices, legionkit.TaskNoticeMessage{Session: architect, DedupeID: key, Body: reportOutsideMerge(task, inclusion) +
			" Dispatch cannot prove that the merge delivers the task, so the issue stays open until a later version of its plan, or a person, settles it."})
	}
	return notices, nil
}

func reportOutsideMerge(task workflowstore.PlanTask, inclusion workflowstore.MergeInclusion) string {
	return fmt.Sprintf("Task %s reported commit %s, which is not part of the history of finalized pull request head %s. The protected merge is %s.",
		task.ID, inclusion.Reported, inclusion.Head, inclusion.Merge)
}
