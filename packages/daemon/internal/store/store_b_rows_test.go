package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// The one-App cutover and the daemon's legion-verdict check (B) land in parts, and each part
// writes rows a build before B must read: a revert of B's rollout puts each daemon back on its
// build before B, on the database B migrated and wrote (spec R15), and each part meets that rule
// on its own when it merges. This test is the first half of the pair that shows the build before B
// can. It migrates a database, writes there through this build's own code each kind of row it
// writes, and commits them. store_before_b_test.go's TestTheBuildBeforeBReadsBsStore is the second
// half: it is copied into a checkout of a build before B and run there against the same database.
//
// Which database it writes is LEGION_TEST_B_ROWS_DATABASE's (beforeBDatabaseVariable). Where that
// names a database on the server LEGION_TEST_PG_DSN names, the test drops a database of that name
// that an earlier run left, makes it anew and leaves it, rows and all, since the second half runs in
// another checkout, after this process has ended, and finds the database by that name. Where it
// names none, as in CI and in any run on a shared server, the test writes a database of its own
// name, reads it through the second half's checks (beforeBReadsBsStore) in this process, and drops
// it, so two runs at once on one server never meet.
//
// The rows, as this build's code writes them:
//
//   - an issue standing in merging with its pull request, whose recorded push names its pusher and
//     no role, and the reviewer's phases row with the round's decision approved at the head;
//   - a pull request with no Legion issue, at a head (outside_pull_requests), a review of it from
//     the CI reviewer, a review of the Legion head from a person with no submission time
//     (verdict_reviews), the side reviewer a controller named for it (side_reviewers) and that
//     reviewer's verdict, with no issue (verdicts);
//   - the merge queue's group of the Legion pull request, as its merge_group event recorded it
//     (verdict_merge_groups);
//   - the writes of legion-verdict: the daemon's failure on the Legion head, its commit status over
//     another writer's on the outside head, and the merge-group write, a check run on the commit
//     of the merge queue's group (verdict_writes);
//   - one outbox row of each kind this build runs, through record.NewOutboxRow. The test fails when
//     a kind of this build's lanes has no row here, so a kind added to the build is a kind this
//     pair reads too.
func TestRowsForTheBuildBeforeB(t *testing.T) {
	// Not parallel: where LEGION_TEST_B_ROWS_DATABASE names the pair's database, it drops and makes that database anew, which TestTheBuildBeforeBReadsBsStore reads after it in the same run.
	ctx := context.Background()
	dsn := testDSN(t)
	database, url := beforeBDatabase(t, dsn)
	named := database != ""
	var st *Store
	if named {
		st = bRowsNamedStore(ctx, t, dsn, database, url)
	} else {
		st = emptyStore(t)
		database = "this run's own database"
	}
	applied, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("migrate %s: %v", database, err)
	}
	version, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("read the schema version: %v", err)
	}
	t.Logf("migrated %s: %d migrations applied, schema version %d", database, applied, version)

	records := record.NewStore()
	number, outside := beforeBNumber(t), beforeBNumber(t)
	key := fmt.Sprintf("ACME-%d", number)
	const repo = "acme/widgets"
	widgets := ghrepo.MustParse(repo)
	// pushedFrom is the head a push replaced, head the head it left, group the merge queue's group
	// commit for the pull request, and outsideHead the head of the pull request no Legion issue owns.
	pushedFrom, head, group, outsideHead := beforeBSHA(t), beforeBSHA(t), beforeBSHA(t), beforeBSHA(t)
	at := time.Now().UTC().Truncate(time.Microsecond)
	reviewerClaim := claim.Token("legion-acme-" + strings.ToLower(key) + "-reviewer")
	// run is the daemon run the state rows name, as each run of a daemon names its own.
	run := uuid.NewString()
	const summary = "The change does what its plan says, and the tester's pass covers this head."

	payloads := []struct {
		issue   string
		payload record.OutboxPayload
	}{
		{key, record.OrdinaryStatusWrite("in_progress", "testing", "")},
		{key, record.MessagePost{Body: fmt.Sprintf("Pull request %s#%d: legion-verdict is failure at %s.", repo, number, head)}},
		{key, record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing, Summary: summary, Version: 1}},
		{key, record.ControllerNotice{Kind: "held", Role: claim.RoleImplementer, Phase: phase.Implementing, Reason: "escalated"}},
		{key, record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleReviewer, Generation: 1, Task: "Review pull request #" + fmt.Sprint(number) + "."}},
		{key, record.GateSeed{ArtifactID: "artifact-spec", Version: 1}},
		{key, record.PendingBasisSeed{Step: record.DesignStepSpec, ArtifactID: "artifact-spec", BasisArtifactID: "artifact-parent", BasisVersion: 2,
			Ask: "ask-1", Generation: 1, RegisteredAt: at}},
		{key, record.ReparentSeed{Parent: "ACME-1", Tree: "ACME-1", Ran: "it ran as a tree of its own"}},
		{key, record.LingerClose{Generation: 1}},
		{key, record.IssueSuspend{Tree: key, Generation: 1, TreeGeneration: 1}},
		{key, record.WorkspaceRemove{Linger: 1}},
		{key, record.IssueBranch{Generation: 1}},
		{key, record.CheckWakeDue{Look: 1, OpenedAt: at, Reason: "the tester's own wake"}},
		{key, record.CheckLook{Look: 1, OpenedAt: at}},
		{key, record.CheckBound{}},
		{key, record.RoleMessage{Role: "legion.acme." + key + ".reviewer", Body: fmt.Sprintf("Pull request #%d: CI settled at %s.", number, head)}},
		{key, record.PhaseEnded{Role: claim.RoleImplementer, From: phase.Implementing, To: phase.AwaitingChildren, Reason: "ACME-2 is open"}},
		{key, record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing,
			Count: 1, Counts: map[string]int{"reviewing-implementing": 1}, PullRequest: fmt.Sprintf("%s#%d", repo, number),
			Prompt: "Read the reviewer's findings before you write anything."}},
		{key, record.UpdateAsk{Role: claim.RoleTester, Round: "pod:9d3f0c7a", Pod: "9d3f0c7a", Text: "The daemon must replace the pod that runs this issue's roles."}},
		{key, record.IssueWorkspaceCheck{Tree: key, Generation: 1, TreeGeneration: 1, Role: claim.RoleImplementer}},
		{key, record.IssueRelease{Tree: key, Generation: 1, TreeGeneration: 1}},
		{"ACME", record.GatedStepsPublish{Project: "ACME", Steps: []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}}},
		{key, record.ClaimRelease{}},
		{key, record.DesignGatesPublish{Issue: key, Gates: []record.DesignGateDocument{{Step: record.DesignStepSpec, ArtifactID: "artifact-spec"}}}},
		{key, record.DesignNewsReconcile{}},
		{key, record.MergeQueueRead{Number: number, Head: head}},
		{key, record.MergeQueueRemoval{Number: number, Head: head, Unread: true}},
		{key, record.RoleHoldersPublish{Issue: key}},
		{key, record.StepRecord{ID: uuid.NewString(), Task: "default", Step: 2, Kind: "step", Role: "implementer", Type: "implementation",
			Agent: "legion-acme-" + strings.ToLower(key) + "-implementer", Generation: 1, StartedAt: &at}},
		{key, record.ConflictConfirm{Number: number, Head: head, FirstReadAt: at.Add(-time.Minute)}},
		{key, record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: head, Base: "main",
			Phase: phase.Merging, PullRequest: number, Why: record.ConflictCheckNotGreen}},
		{key, record.PlanRecord{ID: uuid.NewString(), Generation: 1, Source: "default",
			Tasks: []record.PlanRecordTask{{ID: "default", Steps: []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}}}}},
		{key, record.RetroBound{Generation: 1}},
		{key, record.StateChange{Project: "ACME", Run: run, Issue: key, Changes: []record.StateFieldChange{
			{Field: record.StateFieldPhase, Old: json.RawMessage(`"reviewing"`), New: json.RawMessage(`"merging"`)}}}},
		{"ACME", record.StateAdmission{Project: "ACME", Run: run, Admission: json.RawMessage(`{"held":[]}`)}},
		{"ACME", record.StateBoot{Project: "ACME", Run: run, Settings: json.RawMessage(`{}`), SchemaVersion: int64(version)}},
	}
	written := map[record.OutboxKind]bool{}
	for _, p := range payloads {
		written[p.payload.OutboxKind()] = true
	}
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			if !written[kind] {
				t.Errorf("this build runs outbox kind %s on its %s lane, and this test writes no row of it: write one, so the build before B is shown to read it", kind, lane)
			}
		}
	}

	// queued is the id of each outbox row this run writes.
	var queued []int64
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, record.Issue{Key: key, Tree: key, Project: "ACME", Title: "A change the build before B reads",
			Phase: phase.Merging, Generation: 1, Status: "in_progress", Repo: repo, DefaultBranch: "main", GitHubRepo: repo}); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: repo, Number: number, Branch: "legion/" + key,
			Base: "main", HeadSHA: head, HeadUpdatedAt: at, State: record.PullRequestOpen, Generation: 1,
			Pushes: []record.ClassifiedPush{{SHA: head, Before: pushedFrom, Sender: "example-legion[bot]"}}}); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: reviewerClaim,
			HandoffCommit: head, Summary: summary, CompletedAt: at, ReviewedHead: head,
			Entry: 1, EntryTask: "Review pull request #" + fmt.Sprint(number) + ".",
			Decision: &record.ReviewDecision{State: "approved", Body: summary, Head: head}}); err != nil {
			return err
		}

		if _, err := RecordOutsidePullRequestTx(ctx, tx, OutsidePullRequest{Repository: widgets, Number: outside, Head: outsideHead, RecordedAt: at}); err != nil {
			return err
		}
		if _, err := RecordVerdictReviewTx(ctx, tx, VerdictReview{Repository: widgets, Number: outside, GitHubID: int64(beforeBNumber(t)), Head: outsideHead,
			Author: "example-ci-review[bot]", State: "approved", SubmittedAt: at, RecordedAt: at}); err != nil {
			return err
		}
		if _, err := RecordVerdictReviewTx(ctx, tx, VerdictReview{Repository: widgets, Number: number, GitHubID: int64(beforeBNumber(t)), Head: head,
			Author: "a-writer", AuthorCanWrite: true, State: "changes_requested", RecordedAt: at}); err != nil {
			return err
		}
		if _, err := RecordSideReviewerTx(ctx, tx, SideReviewer{Repository: widgets, Number: outside, Head: outsideHead, Session: "ses-side", RecordedAt: at}); err != nil {
			return err
		}
		if _, err := RecordVerdictTx(ctx, tx, Verdict{Repository: widgets, Number: outside, Head: outsideHead, Verdict: VerdictApprove,
			Session: "ses-side", RecordedAt: at}); err != nil {
			return err
		}
		if _, err := RecordMergeGroupTx(ctx, tx, MergeGroup{Repository: widgets, Head: group, Number: number, RecordedAt: at}); err != nil {
			return err
		}
		for _, write := range []VerdictWrite{
			{Repository: widgets, Head: head, Kind: VerdictWriteCheckRun, GitHubID: int64(beforeBNumber(t)), Conclusion: VerdictConclusionFailure, WrittenAt: at},
			{Repository: widgets, Head: outsideHead, Kind: VerdictWriteStatus, GitHubID: int64(beforeBNumber(t)), NodeID: "SC_kwDOAToIks8AAAAOAdQl1w",
				Conclusion: VerdictConclusionSuccess, ForeignID: int64(beforeBNumber(t)), WrittenAt: at},
			// The merge-group write: the check run on the commit of the queue's group.
			{Repository: widgets, Head: group, Kind: VerdictWriteCheckRun, GitHubID: int64(beforeBNumber(t)), Conclusion: VerdictConclusionFailure, WrittenAt: at},
		} {
			if _, err := RecordVerdictWriteTx(ctx, tx, write); err != nil {
				return err
			}
		}

		for _, p := range payloads {
			row, err := record.NewOutboxRow(p.issue, p.payload, at)
			if err != nil {
				return fmt.Errorf("NewOutboxRow(%s): %w", p.payload.OutboxKind(), err)
			}
			id, err := records.EnqueueID(ctx, tx, row)
			if err != nil {
				return err
			}
			queued = append(queued, id)
		}
		return nil
	}); err != nil {
		t.Fatalf("write B's rows: %v", err)
	}

	// What was committed reads back through this build's own reads.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if verdict, ok, err := VerdictTx(ctx, tx, widgets, outside, outsideHead); err != nil {
			return err
		} else if !ok || verdict.Session != "ses-side" || verdict.Issue != "" {
			t.Errorf("the side verdict on %s#%d at %s reads back as %+v (found %t)", repo, outside, outsideHead, verdict, ok)
		}
		if pr, ok, err := OutsidePullRequestTx(ctx, tx, widgets, outside); err != nil {
			return err
		} else if !ok || pr.Head != outsideHead {
			t.Errorf("the outside pull request %s#%d reads back as %+v (found %t)", repo, outside, pr, ok)
		}
		if reviews, err := VerdictReviewsTx(ctx, tx, widgets, number); err != nil {
			return err
		} else if len(reviews) != 1 || reviews[0].Head != head || reviews[0].State != "changes_requested" {
			t.Errorf("the reviews of %s#%d read back as %+v; want the person's request for changes at %s", repo, number, reviews, head)
		}
		if writes, err := VerdictWritesTx(ctx, tx, widgets, group); err != nil {
			return err
		} else if len(writes) != 1 || writes[0].Kind != VerdictWriteCheckRun {
			t.Errorf("the merge-group write on %s reads back as %+v", group, writes)
		}
		if recorded, ok, err := MergeGroupTx(ctx, tx, widgets, group); err != nil {
			return err
		} else if !ok || recorded.Number != number {
			t.Errorf("the merge group at %s reads back as %+v (found %t); want pull request #%d's", group, recorded, ok, number)
		}
		phases, err := records.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(phases, func(row record.PhaseRow) bool { return row.Role == claim.RoleReviewer })
		if i < 0 || phases[i].Decision == nil || phases[i].Decision.State != "approved" || phases[i].Decision.Head != head || phases[i].ReviewedHead != head {
			t.Errorf("the phases of %s read back as %+v; want the reviewer's decision approved at %s", key, phases, head)
		}
		var kinds int
		if err := tx.QueryRow(ctx, "select count(distinct kind) from outbox where id = any($1)", queued).Scan(&kinds); err != nil {
			return err
		}
		if kinds != len(written) {
			t.Errorf("the %d outbox rows this run queued hold %d kinds; want %d", len(queued), kinds, len(written))
		}
		return nil
	}); err != nil {
		t.Fatalf("read back B's rows: %v", err)
	}
	t.Logf("wrote issue %s with pull request %s#%d at %s, a person's refusal there, outside pull request #%d at %s, its side reviewer and verdict, its merge group at %s and the three writes of legion-verdict, the merge group's among them, and %d outbox rows of %d kinds, in %s",
		key, repo, number, head, outside, outsideHead, group, len(payloads), len(written), database)
	if named {
		t.Logf("left %s for TestTheBuildBeforeBReadsBsStore, which reads it with the same LEGION_TEST_PG_DSN and %s", database, beforeBDatabaseVariable)
		return
	}
	beforeBReadsBsStore(ctx, t, st, database)
}

// bRowsNamedStore makes database, the pair's database that beforeBDatabaseVariable names, anew on
// the server dsn names, dropping a database of that name an earlier run left, and opens a store on
// it at url, closed at the test's end. The database stays: the second half of the pair reads it
// after this process has ended.
func bRowsNamedStore(ctx context.Context, t *testing.T, dsn, database, url string) *Store {
	t.Helper()
	admin, err := testdb.DatabaseURL(dsn, "postgres")
	if err != nil {
		t.Fatalf("%v", err)
	}
	server, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect to the admin database of the server LEGION_TEST_PG_DSN names: %v", err)
	}
	var left bool
	if err := server.QueryRow(ctx, "select exists (select 1 from pg_database where datname = $1)", database).Scan(&left); err != nil {
		t.Fatalf("read whether an earlier run left %s: %v", database, err)
	}
	if left {
		if err := testdb.Drop(ctx, server, database); err != nil {
			t.Fatalf("drop the %s an earlier run left: %v", database, err)
		}
	}
	// A file copy of template1 with JIT off, as emptyStore's (docs/testing.md, "A database a Go test creates").
	if _, err := server.Exec(ctx, "create database "+database+" strategy file_copy"); err != nil {
		t.Fatalf("create %s: %v", database, err)
	}
	if _, err := server.Exec(ctx, testdb.WithoutJIT(database)); err != nil {
		t.Fatalf("turn JIT off on %s: %v", database, err)
	}
	if err := server.Close(ctx); err != nil {
		t.Fatalf("close the admin connection: %v", err)
	}
	t.Logf("made %s anew (an earlier run's dropped: %t)", database, left)
	st, err := Open(ctx, url)
	if err != nil {
		t.Fatalf("open %s: %v", database, err)
	}
	t.Cleanup(st.Close)
	return st
}
