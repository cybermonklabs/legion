package api

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAVerifiedCloseKeepsTheRepositoryIdentityFromReportAcceptance(t *testing.T) {
	t.Parallel()
	const reusedID = inclusionRepoID + 10
	for _, tc := range []struct {
		name        string
		change      string
		cached      bool
		knownAtTake bool
	}{
		{name: "reused name before the first comparison", change: "reuse", knownAtTake: true},
		{name: "reused name after a comparison was cached", change: "reuse", cached: true, knownAtTake: true},
		{name: "same repository renamed before the first comparison", change: "rename", knownAtTake: true},
		{name: "same repository renamed after a comparison was cached", change: "rename", cached: true, knownAtTake: true},
		{name: "current identity known but the original binding was unknown"},
		{name: "a different pull shares the same Git objects", change: "other", knownAtTake: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			attempt := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
			if !tc.knownAtTake {
				seedExec(t, rig.database, "no pull identity was available at acceptance",
					`update pull_request_heads set pull_repository_id = null, pull_request_id = null where repo = $1`, closeRepo)
			}
			receipt := rig.acceptIdentityProbeReport(t, attempt)
			if tc.knownAtTake {
				rig.requireAcceptedPullIDs(t, receipt, inclusionRepoID, testPullID(inclusionRepoID, inclusionPull))
			} else {
				rig.requireAcceptedPullIDs(t, receipt, 0, 0)
			}
			if !tc.knownAtTake {
				rig.setRepositoryID(t, closeRepo, inclusionRepoID)
			}
			if tc.cached {
				child := createChildIssue(t, rig.handler, rig.project, rig.issue, "A child keeps the same accepted report open.\n")
				wantCloseRefused(t, rig.requestClose(t), apicode.CloseChildOpen, child.Key)
				rig.requireDelivered(t, attempt, true)
				rig.requireCompares(t, 1)
				closeIssue(t, rig.handler, child.Key)
			} else {
				rig.requireCompares(t, 0)
			}
			if tc.change == "other" {
				// The task's own reported pull still counts when it credits no issue
				// (workflowstore.taskPullEvidenceQuery), so another issue takes its credit.
				elsewhere := createdIssue(t, "create the issue the original pull now credits",
					createIssueUnder(t, rig.handler, rig.project, "Another issue", "", map[string]any{"spec": "A spec\n"}))
				seedExec(t, rig.database, "detach the original pull", `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`,
					closeRepo, inclusionPull, elsewhere.Key)
				writeKnownMergeOnBase(t, rig.database, closeRepo, inclusionPull+1, nearHeadCommit, rig.issue, "main", mergeCommit)
			} else if tc.change != "" {
				seedExec(t, rig.database, "the renamed repository's default branch is still protected",
					`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, inclusionRepo)
				rig.setRepositoryID(t, inclusionRepo, inclusionRepoID)
				seedExec(t, rig.database, "the same GitHub pull moves to the repository's new name",
					`update pull_request_heads set repo = $3 where repo = $1 and number = $2`, closeRepo, inclusionPull, inclusionRepo)
				verifyFixturePullRepository(t, rig.database, inclusionRepo, inclusionPull)
				rig.setRepositoryID(t, closeRepo, reusedID)
				if tc.change == "reuse" {
					seedExec(t, rig.database, "the original pull is no longer attributed here",
						`update pull_request_heads set issue_key = null where repo = $1 and number = $2`, inclusionRepo, inclusionPull)
					writeKnownMergeOnBase(t, rig.database, closeRepo, inclusionPull, nearHeadCommit, rig.issue, "main", mergeCommit)
					rig.setRepositoryID(t, closeRepo, reusedID)
				}
			}
			response := rig.requestClose(t)
			if tc.change == "rename" {
				wantClosed(t, response, closeOutcomeClosed)
				rig.requireDelivered(t, attempt, true)
				rig.requireCompares(t, 1)
				t.Logf("verified close returned HTTP %d with %d comparison", response.Code, rig.compares.Load())
				return
			}
			compares := int32(0)
			if tc.cached {
				compares = 1
			}
			if got := rig.compares.Load(); got != compares {
				t.Errorf("the request used the name's current GitHub identity for a new comparison of accepted report %s: comparisons=%d, want %d", receipt, got, compares)
			}
			var rebound bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select from workflow_merge_inclusions
				where accepted_attempt = $1 and repository_id = $2 and included)`, attempt, reusedID).Scan(&rebound); err != nil {
				t.Fatal(err)
			}
			if rebound {
				t.Errorf("the replacement repository received affirmative evidence for the original accepted report %s", receipt)
			}
			wantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask)
			rig.requireDelivered(t, attempt, false)
			t.Logf("verified close returned HTTP %d with %d comparisons", response.Code, rig.compares.Load())
		})
	}
}

func TestAVerifiedCloseUsesARefreshedPullForAnUpgradedReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		head     string
		compares int32
		identity string
	}{
		{name: "exact head", head: headCommit, identity: "known"},
		{name: "earlier report", head: nearHeadCommit, compares: 1, identity: "known"},
		{name: "missing identity", head: headCommit},
		{name: "ambiguous identity", head: headCommit, identity: "ambiguous"},
		{name: "ambiguous pull ID in the same repository", head: headCommit, identity: "ambiguous pull"},
		{name: "duplicate name with the same pair is still ambiguous", head: headCommit, identity: "duplicate"},
		{name: "genuine rename keeps an open observation at the reported name", head: headCommit, identity: "renamed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			attempt := rig.setup(t, closeRepo, tc.head, mergeCommit, inclusionPull)
			receipt := rig.upgradeLegacyReceipt(t, attempt)
			rig.anchorLaunch(t, attempt, inclusionRepoID)
			rig.requireAcceptedPullIDs(t, receipt, 0, 0)
			missing := wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing)
			if want := fmt.Sprintf("%s stays open: For task %s, the identity of the reported pull request is not yet known.", rig.issue, inclusionTask); missing.Reason != want {
				t.Fatalf("missing identity reason = %q, want %q", missing.Reason, want)
			}
			rig.requireCompares(t, 0)

			switch tc.identity {
			case "known":
				rig.setRepositoryID(t, closeRepo, inclusionRepoID)
				wantClosed(t, rig.requestClose(t), closeOutcomeClosed)
				rig.requireDelivered(t, attempt, true)
			case "renamed":
				rig.setRepositoryID(t, closeRepo, inclusionRepoID)
				seedExec(t, rig.database, "retain the old name's open observation",
					`update pull_request_heads set state = 'open', merge_commit_sha = '', merged_at = null,
					 event_at = now() - interval '1 hour' where repo = $1 and number = $2`, closeRepo, inclusionPull)
				seedExec(t, rig.database, "record the renamed repository's protected branch",
					`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					 values ($1, 'main', 'base', '{}', now())`, inclusionRepo)
				writeKnownMergeOnBase(t, rig.database, inclusionRepo, inclusionPull, tc.head, rig.issue, "main", mergeCommit)
				verifyFixturePullRepository(t, rig.database, inclusionRepo, inclusionPull)
				rig.setRepositoryID(t, inclusionRepo, inclusionRepoID)
				wantClosed(t, rig.requestClose(t), closeOutcomeClosed)
				rig.requireDelivered(t, attempt, true)
			case "ambiguous", "ambiguous pull", "duplicate":
				rig.setRepositoryID(t, closeRepo, inclusionRepoID)
				alternate := strings.ToUpper(closeRepo)
				writeKnownMergeOnBase(t, rig.database, alternate, inclusionPull, tc.head, rig.issue, "main", mergeCommit)
				rig.setRepositoryID(t, alternate, inclusionRepoID)
				switch tc.identity {
				case "ambiguous":
					rig.setRepositoryID(t, alternate, inclusionRepoID+10)
				case "ambiguous pull":
					seedExec(t, rig.database, "record a different pull ID for the same number",
						`update pull_request_heads set pull_request_id = pull_request_id + 1
						 where repo = $1 and number = $2`, alternate, inclusionPull)
				}
				ambiguous := wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing)
				want := fmt.Sprintf("%s stays open: For task %s, more than one attributed pull request matches %s#%d. Resolve the duplicate attribution before retrying.",
					rig.issue, inclusionTask, closeRepo, inclusionPull)
				if ambiguous.Reason != want {
					t.Fatalf("ambiguous identity reason = %q, want %q", ambiguous.Reason, want)
				}
				rig.requireDelivered(t, attempt, false)
			default:
				rig.requireDelivered(t, attempt, false)
			}
			rig.requireCompares(t, tc.compares)
			rig.requireAcceptedPullIDs(t, receipt, 0, 0)
		})
	}
}

// A legacy receipt names its pull request, but only the GitHub ids its launch recorded credit a
// delivery (R34): a launch without them credits nothing, and neither does a replacement pull
// request under the same name.
func TestAVerifiedCloseCreditsALegacyReceiptOnlyThroughItsLaunchIDs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		anchor bool
		reason string
	}{
		{name: "a launch without placement", reason: ": its launch recorded no GitHub ids of the pull request."},
		{name: "a replacement under the same name", anchor: true, reason: "."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			attempt := rig.setup(t, closeRepo, headCommit, mergeCommit, inclusionPull)
			receipt := rig.upgradeLegacyReceipt(t, attempt)
			observed := int64(inclusionRepoID)
			if tc.anchor {
				rig.anchorLaunch(t, attempt, inclusionRepoID)
				observed += 10
			}
			rig.setRepositoryID(t, closeRepo, observed)
			refused := wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing)
			want := fmt.Sprintf("%s stays open: For task %s, the identity of the reported pull request is not yet known%s", rig.issue, inclusionTask, tc.reason)
			if refused.Reason != want {
				t.Fatalf("legacy receipt reason = %q, want %q", refused.Reason, want)
			}
			rig.requireDelivered(t, attempt, false)
			rig.requireCompares(t, 0)
			rig.requireAcceptedPullIDs(t, receipt, 0, 0)
		})
	}
}

func (rig *inclusionCloseRig) upgradeLegacyReceipt(t *testing.T, attempt string) string {
	t.Helper()
	const version = 20261226044647
	const proofVersion = 20261229030157
	for _, migration := range []struct {
		version int
		path    string
	}{
		{proofVersion, "migrations/20261229030157_delivery_pull_requests_whole_keys.down.sql"},
		{version, "migrations/20261226044647_workflow_merge_inclusions_attempt.down.sql"},
	} {
		down, err := fs.ReadFile(store.Migrations(), migration.path)
		if err != nil {
			t.Fatal(err)
		}
		seedExec(t, rig.database, "restore the schema that predates identity columns", string(down))
		seedExec(t, rig.database, "restore the earlier schema migration history", `delete from schema_migrations where version = $1`, int64(migration.version))
	}
	var receipt string
	if err := rig.database.Pool.QueryRow(t.Context(), `select id::text from workflow_run_reports
		where run_id = $1 and state = 'accepted'`, attempt).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	applied, err := rig.database.MigrateVersions(t.Context(), nil, []int{version, proofVersion})
	if err != nil || len(applied) != 2 || applied[0] != version || applied[1] != proofVersion {
		t.Fatalf("identity upgrade applied %v, %v, want versions %d and %d", applied, err, version, proofVersion)
	}
	return receipt
}

// anchorLaunch records at the attempt's launch the GitHub ids of its pull request under the
// repository id given, as each launch confirmed since placements carry ids does.
func (rig *inclusionCloseRig) anchorLaunch(t *testing.T, attempt string, repositoryID int64) {
	t.Helper()
	seedExec(t, rig.database, "record the pull request's GitHub ids at launch", `update workflow_run_launches
		set placement = jsonb_build_object('workspace', 'worktree', 'place_key', 'default', 'repository', $3::text,
			'pull_request', $4::int, 'repository_id', $5::bigint, 'pull_id', $6::bigint)
		where issue_key = $1 and run_id = $2 and launch = 1`,
		rig.issue, attempt, closeRepo, inclusionPull, repositoryID, testPullID(repositoryID, inclusionPull))
}

func TestAVerifiedCloseWaitsForAHalfBoundReportAtTheExactHead(t *testing.T) {
	t.Parallel()
	t.Run("only the repository was observed", func(t *testing.T) {
		t.Parallel()
		rig := newInclusionCloseRig(t)
		attempt := rig.setup(t, closeRepo, headCommit, mergeCommit, inclusionPull)
		seedExec(t, rig.database, "only the repository ID was observed",
			`update pull_request_heads set pull_request_id = null where repo = $1 and number = $2`, closeRepo, inclusionPull)
		receipt := rig.acceptIdentityProbeReport(t, attempt)
		rig.requireAcceptedPullIDs(t, receipt, 0, 0)
		rig.setRepositoryID(t, closeRepo, inclusionRepoID)
		wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, "not yet known")
		rig.requireDelivered(t, attempt, false)
		rig.requireCompares(t, 0)
	})
}

func (rig *inclusionCloseRig) requireAcceptedPullIDs(t *testing.T, receipt string, repositoryID, pullID int64) {
	t.Helper()
	var matches bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select
		pull_repository_id is not distinct from nullif($2::bigint, 0)
		and pull_request_id is not distinct from nullif($3::bigint, 0)
		from workflow_run_reports where id = $1`, receipt, repositoryID, pullID).Scan(&matches); err != nil {
		t.Fatal(err)
	}
	if !matches {
		t.Fatalf("report %s did not record the expected pull identity (%d, %d)", receipt, repositoryID, pullID)
	}
}

func (rig *inclusionCloseRig) acceptIdentityProbeReport(t *testing.T, attempt string) string {
	t.Helper()
	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(rig.issue)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `delete from workflow_run_reports where issue_key = $1 and run_id = $2`, rig.issue, attempt); err != nil {
		t.Fatal(err)
	}
	identity, err := workflowstore.ReadReportPullIdentity(ctx, tx, rig.issue, closeRepo, inclusionPull)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := workflowstore.InsertRunReport(ctx, tx, report.Receipt{
		Issue: rig.issue, Run: attempt, Launch: 1, Status: report.Accepted,
		Facts: report.Facts{Summary: fmt.Sprintf("Report the accepted head for pull request %d", inclusionPull), Verdict: "pass", Commit: headCommit,
			PullRequest: &report.ResultPullRequest{Repository: closeRepo, Number: inclusionPull}},
	}, "", identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return receipt
}
