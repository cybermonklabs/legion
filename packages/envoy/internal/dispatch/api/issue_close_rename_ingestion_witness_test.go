package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func TestIndependentVerifiedCloseFollowsARenamedPullWithItsOldOpenObservation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		otherOpen bool
	}{
		{name: "one pull under two names"},
		{name: "the issue also has a different open pull", otherOpen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			originalRepo, originalPull := testPullIDs(closeRepo, inclusionPull)
			rig := newInclusionCloseRig(t)
			rig.finalizedHead.Store(nearHeadCommit)
			response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": rig.project, "title": "Deliver after a repository rename", "spec": "A spec\n", "force": true}, "alice")
			rig.issue = decodeBody[struct{ Key string }](t, wantStatus(t, "create the issue", response, http.StatusCreated)).Key
			plan := map[string]any{"tasks": []any{closeTask(inclusionTask, map[string]any{"merges": true})}}
			wantStatus(t, "register the task plan", rig.putPlan(t, uuid.NewString(), plan), http.StatusOK)
			seedExec(t, rig.database, "the default branch before and after rename",
				`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				 values ($1, 'main', 'base', '{}', now()), ($2, 'main', 'base', '{}', now())`, closeRepo, inclusionRepo)
			now := time.Now().UTC()
			old := delivery.PullRequestHead{
				Repo: closeRepo, Number: inclusionPull, PullRepositoryID: originalRepo, PullRequestID: originalPull,
				HeadSHA: headCommit, HeadRef: "topic", BaseRef: "main", State: "open", Title: rig.issue + ": the work",
				VerifiedHeadRepository: closeRepo,
				IssueKey:               &rig.issue, AttributionSource: "title", AttributionComplete: true,
				EventAt: &now, CheckedAt: &now, URL: fmt.Sprintf("https://github.com/%s/pull/%d", closeRepo, inclusionPull),
			}
			write := func(head delivery.PullRequestHead) {
				t.Helper()
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, rig.served.deps.Events, head); err != nil {
					t.Fatalf("observe %s#%d in state %s: %v", head.Repo, head.Number, head.State, err)
				}
			}
			write(old)
			work := taskSettlementFixture{
				taskWorkflowRig: taskWorkflowRig{routeTour: rig.routeTour, issue: tourIssue{Key: rig.issue}, daemon: rig.daemon},
				team:            uuid.NewString(),
			}
			attempt := work.take(t, inclusionTask, work.team)
			worker := work.worker(t, "session-0123456789abcdef")
			receipt := work.reportFor(t, attempt, work.confirm(t, attempt, work.team, worker), worker, report.Facts{
				Summary: "Finished the work in the original repository", Commit: headCommit, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: closeRepo, Number: inclusionPull, RepositoryID: originalRepo, PullID: originalPull},
			})
			var repoID, pullID int64
			var checked bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id, pull_identity_checked
				from workflow_run_reports where id = $1`, receipt.ID).Scan(&repoID, &pullID, &checked); err != nil ||
				repoID != originalRepo || pullID != originalPull || !checked {
				t.Fatalf("the accepted report binds (%d,%d), checked=%t, want (%d,%d) checked: %v",
					repoID, pullID, checked, originalRepo, originalPull, err)
			}
			setDefaultRepository(t, rig.handler, rig.project, inclusionRepo)
			mergedAt := now.Add(time.Second)
			finalized := old
			finalized.Repo, finalized.State, finalized.HeadSHA = inclusionRepo, "merged", nearHeadCommit
			finalized.VerifiedHeadRepository = inclusionRepo
			finalized.MergeCommitSHA, finalized.MergedAt, finalized.EventAt, finalized.CheckedAt = mergeCommit, &mergedAt, &mergedAt, &mergedAt
			finalized.URL = fmt.Sprintf("https://github.com/%s/pull/%d", inclusionRepo, inclusionPull)
			write(finalized)
			if tc.otherOpen {
				other := old
				other.Repo, other.Number, other.PullRequestID = inclusionRepo, inclusionPull+1, testPullID(originalRepo, inclusionPull+1)
				other.VerifiedHeadRepository = inclusionRepo
				other.URL = fmt.Sprintf("https://github.com/%s/pull/%d", inclusionRepo, other.Number)
				write(other)
				var owner, state string
				var complete bool
				var repoID, pullID int64
				err := rig.database.Pool.QueryRow(t.Context(), `
					select coalesce(issue_key, ''), state, attribution_complete,
					       coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
					from pull_request_heads where repo = $1 and number = $2
				`, other.Repo, other.Number).Scan(&owner, &state, &complete, &repoID, &pullID)
				if err != nil || owner != rig.issue || state != "open" || !complete ||
					repoID != originalRepo || pullID != other.PullRequestID {
					t.Fatalf("normal intake stored %s#%d for %q, state=%s complete=%t identity=(%d,%d), want %s open with identity (%d,%d): %v",
						other.Repo, other.Number, owner, state, complete, repoID, pullID, rig.issue, originalRepo, other.PullRequestID, err)
				}
			}
			var oldRows, finalizedRows int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) filter (where repo = $1 and state = 'open'),
				count(*) filter (where repo = $2 and state = 'merged') from pull_request_heads
				where issue_key = $3 and pull_repository_id = $4 and pull_request_id = $5`,
				closeRepo, inclusionRepo, rig.issue, originalRepo, originalPull).Scan(&oldRows, &finalizedRows); err != nil ||
				oldRows != 1 || finalizedRows != 1 {
				t.Fatalf("normal intake left %d old open and %d renamed finalized rows: %v", oldRows, finalizedRows, err)
			}
			var finalization delivery.PullRequestFinalizedEventPayload
			if err := rig.database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = $1 and type = $2
				and payload->>'repository' = $3 and payload->>'state' = 'merged'`,
				rig.issue, delivery.FinalizedEventType, inclusionRepo).Scan(&finalization); err != nil ||
				!finalization.Protected || finalization.Number != inclusionPull ||
				finalization.Head != nearHeadCommit || finalization.Merge != mergeCommit || finalization.Base != "main" {
				t.Fatalf("renamed pull finalization = %+v, want the exact protected merge: %v", finalization, err)
			}
			response = rig.requestClose(t)
			t.Logf("old open rows %d; renamed finalized rows %d; HTTP %d; GitHub comparisons %d", oldRows, finalizedRows, response.Code, rig.compares.Load())
			rig.requireDelivered(t, attempt, true)
			rig.requireCompares(t, 1)
			if tc.otherOpen {
				wantCloseRefused(t, response, apicode.ClosePullRequestOpen, fmt.Sprintf("%s#%d", inclusionRepo, inclusionPull+1))
				return
			}
			wantClosed(t, response, closeOutcomeClosed)
		})
	}
}
