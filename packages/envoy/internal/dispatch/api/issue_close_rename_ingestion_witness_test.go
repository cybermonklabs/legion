package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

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
			const originalRepo, originalPull = int64(50217), int64(81003171)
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
				IssueKey: &rig.issue, AttributionSource: "title", AttributionComplete: true,
				EventAt: &now, CheckedAt: &now, URL: fmt.Sprintf("https://github.com/%s/pull/%d", closeRepo, inclusionPull),
			}
			write := func(head delivery.PullRequestHead) {
				t.Helper()
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, rig.served.deps.Events, head); err != nil {
					t.Fatalf("observe %s#%d in state %s: %v", head.Repo, head.Number, head.State, err)
				}
			}
			write(old)
			attempt := uuid.NewString()
			rig.seedAttempt(t, inclusionTask, attempt, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":%d}`, closeRepo, inclusionPull))
			receipt := rig.acceptIdentityProbeReport(t, attempt)
			var repoID, pullID int64
			if err := rig.database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id
				from workflow_run_reports where id = $1`, receipt).Scan(&repoID, &pullID); err != nil || repoID != originalRepo || pullID != originalPull {
				t.Fatalf("the accepted report binds (%d,%d), want (%d,%d): %v", repoID, pullID, originalRepo, originalPull, err)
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
				other.Repo, other.Number, other.PullRequestID = inclusionRepo, inclusionPull+1, originalPull+1
				other.URL = fmt.Sprintf("https://github.com/%s/pull/%d", inclusionRepo, other.Number)
				write(other)
			}
			var oldRows, finalizedRows int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) filter (where repo = $1 and state = 'open'),
				count(*) filter (where repo = $2 and state = 'merged') from pull_request_heads
				where issue_key = $3 and pull_repository_id = $4 and pull_request_id = $5`,
				closeRepo, inclusionRepo, rig.issue, originalRepo, originalPull).Scan(&oldRows, &finalizedRows); err != nil || finalizedRows != 1 {
				t.Fatalf("normal intake left %d old open and %d renamed finalized rows: %v", oldRows, finalizedRows, err)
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
