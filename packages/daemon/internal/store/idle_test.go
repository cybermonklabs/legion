package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheIdleViewReadsTheStoredActivityReportAndTheQueuedRows(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	now := time.Now().UTC().Truncate(time.Millisecond)

	token := claim.Token("legion-legion-legion-208-implementer")
	c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
		State: supervise.StateIdle, PluginContract: 47}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into pending_task_deliveries
		(claim_token, delivery_id, task, queued_at, delivered_at, confirmed_at, phase, generation)
		values ($1, 'd-1', 'implement it', $2, $3, $4, 'implementing', 1)`,
		string(token), now.Add(-time.Hour), now.Add(-50*time.Minute), now.Add(-45*time.Minute)); err != nil {
		t.Fatal(err)
	}
	reminder := now.Add(-5 * time.Minute)
	reported := claim.SessionActivity{
		At:             now.Add(-40 * time.Minute),
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job", "subagent"}},
		Phase:          claim.PhaseActivity{NextReminderAt: &reminder},
	}
	if wrote, err := st.PutClaimActivity(ctx, token, c.Generation, reported); err != nil || !wrote {
		t.Fatalf("PutClaimActivity = %t, %v", wrote, err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(31, 'supervise', $1, '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now(), ''),
		(32, 'dispatch_status', $1, '{"status":"testing","observedStatus":"in_progress"}', 0, now(), '')`, rootIssue); err != nil {
		t.Fatal(err)
	}

	view := idleViewOf(t, st, rootIssue)
	if !view.Found || view.Tree != rootIssue || view.Phase != phase.Implementing || view.Generation != 1 || view.Status != "in_progress" {
		t.Fatalf("view = %+v, want the running issue", view)
	}
	if !view.IsRoot() || view.Root.AwaitingPerson || view.Root.LingerUntil != nil {
		t.Fatalf("root = %+v, want the running root", view.Root)
	}
	if len(view.Claims) != 1 {
		t.Fatalf("claims = %+v, want the one claim", view.Claims)
	}
	got := view.Claims[0]
	if got.Role != claim.RoleImplementer || got.State != supervise.StateIdle || got.PluginContract != 47 || got.ServingGeneration != 1 {
		t.Fatalf("claim = %+v, want the stored implementer", got)
	}
	if !got.Live() {
		t.Fatalf("claim %+v reads as not live", got)
	}
	if !got.ActivityAt.Equal(reported.At) || !got.ActivityBackground ||
		len(got.ActivityKinds) != 2 || got.ActivityKinds[0] != "async-job" || got.ActivityKinds[1] != "subagent" ||
		!got.ActivityNextReminderAt.Equal(reminder) {
		t.Fatalf("activity = %+v, want the session's own report", got)
	}
	if !got.LastTurnAt.Equal(now.Add(-45 * time.Minute)) {
		t.Fatalf("last turn = %s, want the delivery's confirmation %s", got.LastTurnAt, now.Add(-45*time.Minute))
	}
	if claim.ReadSessionWork(got.ActivityAt, got.LastTurnAt, got.ActivityBackground) == claim.WorkUnreported {
		t.Fatalf("claim %+v reads as unreported, though its report is newer than its turn", got)
	}
	if since, ok := got.ActivityAt, got.UpdatedAt.IsZero(); ok || got.UpdatedAt.Before(since) {
		t.Fatalf("updated_at = %s, want it at or after the report at %s", got.UpdatedAt, since)
	}
	if !view.Waiting {
		t.Fatal("the view reads nothing waiting, though a start of the pod's tester is queued")
	}
	if view.Releasing {
		t.Fatal("the view reports a release in progress with no mark written")
	}

	markRelease(t, st, 30, 31, 32, 0)
	if marked := idleViewOf(t, st, rootIssue); !marked.Releasing {
		t.Fatalf("view after the mark = %+v, want it releasing", marked.Releasing)
	}
}

func TestTheIdleViewReadsTheDeclinedReleaseTheTurnStartAndTheRunningHoldStreak(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	now := time.Now().UTC().Truncate(time.Millisecond)
	turn := now.Add(-2 * time.Hour)
	if err := st.PutClaim(ctx, supervise.Claim{Token: "legion-legion-legion-208-architect", Project: "legion", Tree: rootIssue,
		Issue: rootIssue, Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
		State: supervise.StateIdle, LastStartRow: 12, LastTurnStart: turn}); err != nil {
		t.Fatal(err)
	}

	view := idleViewOf(t, st, rootIssue)
	if view.Declined != (pods.IdleDecline{}) || view.Holding {
		t.Fatalf("view = %+v, want no declined release and no running streak", view)
	}
	if len(view.Claims) != 1 || !view.Claims[0].LastTurnStart.Equal(turn) {
		t.Fatalf("claims = %+v, want the architect's turn start %s", view.Claims, turn)
	}

	markRelease(t, st, 18, 20, 22, 12)
	if declined, err := st.DeclineIssueRelease(ctx, "legion", rootIssue, IdleReleaseDecline{At: now, Role: claim.RoleArchitect,
		Reason: pods.DeclineUnpushedWork, Head: "abc", Commits: 1, PodUID: "pod-a"}, resumeRow, record.OutOfWorkflow, ReleaseCancelPause{At: now}); err != nil || !declined.Declined {
		t.Fatalf("decline the release of %s = %+v, %v; want it declined", rootIssue, declined, err)
	}
	if err := st.RecordPodHold(ctx, PodHold{Project: "legion", Issue: rootIssue, Reason: "unpushed_work", At: now}); err != nil {
		t.Fatalf("record a hold of %s: %v", rootIssue, err)
	}
	view = idleViewOf(t, st, rootIssue)
	want := pods.IdleDecline{At: now, CheckedAt: now, Reason: pods.DeclineUnpushedWork, StartedRow: 12, PodUID: "pod-a"}
	if !view.Declined.At.Equal(want.At) || !view.Declined.CheckedAt.Equal(want.CheckedAt) || view.Declined.Reason != want.Reason ||
		view.Declined.StartedRow != want.StartedRow || view.Declined.PodUID != want.PodUID || view.PodUID != "" || !view.Holding {
		t.Fatalf("view = %+v, want the decline %+v, no pod of the runtime's (the daemon's pass reads that), and the running streak", view, want)
	}
	if view.Releasing {
		t.Fatal("the view reads a release in progress after its decline deleted the mark")
	}

	if err := st.EndPodHoldStreaks(ctx, "legion", rootIssue); err != nil {
		t.Fatalf("end the hold streaks of %s: %v", rootIssue, err)
	}
	if err := st.ForgetIdleDecline(ctx, "legion", rootIssue); err != nil {
		t.Fatalf("forget the declined release of %s: %v", rootIssue, err)
	}
	if view := idleViewOf(t, st, rootIssue); view.Declined != (pods.IdleDecline{}) || view.Holding {
		t.Fatalf("view = %+v, want the forgotten decline and the ended streak gone from it", view)
	}
}

func TestTheIdleViewReadsTheEntryServedAndTheRecordOfEachClaimsRole(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	st.ReadIdleRecordsWith(func(ctx context.Context, tx pgx.Tx, issue string, generation uint64, standing pods.StepStanding, claims []pods.IdleClaim) error {
		return record.FillIdleClaims(ctx, record.NewStore(), tx, issue, generation, standing, claims)
	})
	moveRunIssue(t, st, rootIssue, phase.Testing, nil)
	token := claim.Token("legion-legion-legion-208-tester")
	tester := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleTester, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: supervise.StateIdle}
	if err := st.PutClaim(ctx, tester); err != nil {
		t.Fatal(err)
	}
	if got := idleViewOf(t, st, rootIssue).Claims[0]; got.ServingEntry != 0 || got.RowEntry != 0 || got.RowCompleted || got.MergedInMerging {
		t.Fatalf("claim = %+v, want no entry served, no phases row and no merged pull request", got)
	}

	tester.ServedEntry = 2
	if err := st.PutClaim(ctx, tester); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := st.Pool().Exec(ctx, `insert into pending_task_deliveries
		(claim_token, delivery_id, task, queued_at, delivered_at, confirmed_at, phase, generation, entry)
		values ($1, 'd-3', 'test it', $2, $2, $2, 'testing', 1, 3)`, string(token), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: rootIssue, Role: claim.RoleTester, Claim: token,
			HandoffCommit: "c0de"}); err != nil {
			return err
		}
		if _, err := recordtest.SeedEntry(ctx, tx, records, rootIssue, claim.RoleTester, record.RunEntry{Entry: 4}, time.Time{}); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: rootIssue,
			Repo: "acme/widgets", Number: 42, Branch: "legion/" + rootIssue, HeadSHA: "c0de", Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the tester's row, its entry and the pull request of %s: %v", rootIssue, err)
	}
	if got := idleViewOf(t, st, rootIssue).Claims[0]; got.ServingEntry != 3 || got.RowEntry != 4 || !got.RowCompleted || got.MergedInMerging {
		t.Fatalf("claim = %+v, want entry 3 served, its row on entry 4 with its completion, and the pull request open", got)
	}

	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := moveIssueTx(ctx, tx, rootIssue, phase.Merging, nil); err != nil {
			return err
		}
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: rootIssue,
			Repo: "acme/widgets", Number: 42, Branch: "legion/" + rootIssue, HeadSHA: "c0de", Failing: []string{}})
	}); err != nil {
		t.Fatalf("move %s into merging on its merged pull request: %v", rootIssue, err)
	}
	if got := idleViewOf(t, st, rootIssue).Claims[0]; !got.MergedInMerging {
		t.Fatalf("claim = %+v, want the merging finished by the merged pull request", got)
	}

	merger := claim.Token("legion-legion-legion-208-merger")
	if err := st.PutClaim(ctx, supervise.Claim{Token: merger, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleMerger, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into pending_task_deliveries
		(claim_token, delivery_id, task, queued_at, phase, generation, entry)
		values ($1, 'd-merge', 'merge it', $2, 'merging', 1, 2)`, string(merger), now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	var read *pods.IdleClaim
	for _, c := range idleViewOf(t, st, rootIssue).Claims {
		if c.Role == claim.RoleMerger {
			read = &c
		}
	}
	if read == nil || read.ServingGeneration != 1 || read.ServingEntry != 2 {
		t.Fatalf("the merger = %+v, want run 1 and entry 2 served: it has retired no run and holds the task of that run, phase and entry", read)
	}
}

func TestTheIdleViewUsesOnlyTheClaimsTasksMerge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), record.NewStore()
	if _, err := st.OpenTreeLifecycle(ctx, "legion", rootIssue, "workflow"); err != nil {
		t.Fatal(err)
	}
	const delivery = claim.Token("legion-legion-legion-208-implementer")
	const sibling = claim.Token("legion-legion-legion-208-implementer-2")
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	test := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: rootIssue, Tree: rootIssue, Project: "LEGION", Title: "root", Phase: phase.Merging,
			Generation: 1, Status: "in_progress", Rank: "A", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
		now := time.Now().UTC()
		v := record.PlanVersion{Issue: rootIssue, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenAt: now,
			ArtifactID: "plan-artifact", GivenBy: "legion-legion-legion-208-architect"}
		tasks := []record.PlanTask{
			{Issue: rootIssue, Generation: 1, PlanVersion: 1, Task: "delivery", Merges: true, State: record.TaskRunning, Place: merge},
			{Issue: rootIssue, Generation: 1, PlanVersion: 1, Task: "sibling", Merges: true, State: record.TaskRunning, Place: merge},
		}
		steps := []record.PlanStep{
			{Issue: rootIssue, Generation: 1, Task: "delivery", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Issue: rootIssue, Generation: 1, Task: "sibling", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if _, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Merging); err != nil {
			return err
		}
		for _, tc := range []struct {
			task  string
			token claim.Token
			pull  record.PullRequest
		}{
			{"delivery", delivery, record.PullRequest{Number: 42, State: record.PullRequestMerged, HeadSHA: "delivery-head", MergeSHA: "landed"}},
			{"sibling", sibling, record.PullRequest{Number: 45, State: record.PullRequestOpen, HeadSHA: "sibling-head"}},
		} {
			task := storedTaskID(t, tx, records, rootIssue, 1, tc.task)
			branch, err := records.AssignTaskBranch(ctx, tx, task)
			if err != nil {
				return err
			}
			pr := tc.pull
			pr.Issue, pr.Repo, pr.Branch, pr.Base, pr.Failing = rootIssue, issue.Repo, branch, issue.DefaultBranch, []string{}
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
			run, err := records.StartRun(ctx, tx, task, test, record.RunStart{
				Claim: tc.token, StartedAt: now, Entry: record.RunEntry{Entry: 2}, Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{Task: ref.Task().String(), Kind: ref.Kind(), Step: ref.Position(), Role: "implementer", Type: "implementation"}
				},
			})
			if err != nil {
				return err
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the two tasks and their distinct merge outcomes: %v", err)
	}
	for _, token := range []claim.Token{delivery, sibling} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, ServedEntry: 2, State: supervise.StateIdle}); err != nil {
			t.Fatal(err)
		}
	}
	st.ReadIdleRecordsWith(func(ctx context.Context, tx pgx.Tx, issue string, generation uint64, standing pods.StepStanding, claims []pods.IdleClaim) error {
		return record.FillIdleClaims(ctx, records, tx, issue, generation, standing, claims)
	})
	view := idleViewOf(t, st, rootIssue)
	if len(view.Claims) != 2 {
		t.Fatalf("claims = %+v; want both implementers", view.Claims)
	}
	for _, c := range view.Claims {
		if c.RowEntry != 2 || c.MergedInMerging != (c.Token == delivery) {
			t.Errorf("claim = %+v; want entry 2 and a merge only for %s", c, delivery)
		}
	}
}

func idleViewOf(t *testing.T, st *Store, issue string) pods.IdleView {
	t.Helper()
	ctx := context.Background()
	var view pods.IdleView
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = readIdleView(ctx, tx, "legion", issue, st.idleRecordsOf())
		return err
	}); err != nil {
		t.Fatalf("read the idle view of %s: %v", issue, err)
	}
	return view
}

func TestAClaimWriteAfterAReportLeavesTheReportStanding(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	token := claim.Token("legion-legion-legion-208-implementer")
	c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateWorking}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	reported := claim.SessionActivity{At: time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)}
	if _, err := st.PutClaimActivity(ctx, token, c.Generation, reported); err != nil {
		t.Fatal(err)
	}
	c.State = supervise.StateIdle
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	view := idleViewOf(t, st, rootIssue)
	if got := view.Claims[0]; !got.ActivityAt.Equal(reported.At) {
		t.Fatalf("activity_at = %s after the machine's write, want the report's %s", got.ActivityAt, reported.At)
	}
}

func TestReleaseIdleIssueWritesItsRowsAndItsMarkTogether(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	token := claim.Token("legion-legion-legion-208-implementer")
	if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle}); err != nil {
		t.Fatal(err)
	}

	kept, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, func(pods.IdleView) (IdleReleaseMark, error) {
		return IdleReleaseMark{}, nil
	}, nil)
	if err != nil || kept {
		t.Fatalf("a decision that releases nothing = %t, %v; want no release", kept, err)
	}
	var rows int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1`, rootIssue).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("outbox rows = %d, want none written by a decision that released nothing", rows)
	}

	var seen pods.IdleView
	marked, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, func(view pods.IdleView) (IdleReleaseMark, error) {
		seen = view
		return IdleReleaseMark{Generation: view.Generation, Role: claim.RoleImplementer, Rows: []IdleReleaseRow{
			{Kind: "issue_bundle", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"implementer"}`)},
			{Kind: "supervise", Payload: []byte(`{"op":"release","tree":"LEGION-208","role":"implementer","generation":1}`), Boundary: true},
			{Kind: "issue_release", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1}`)},
		}}, nil
	}, nil)
	if err != nil || !marked {
		t.Fatalf("ReleaseIdleIssue = %t, %v; want the release marked", marked, err)
	}
	if len(seen.Claims) != 1 || seen.Claims[0].Role != claim.RoleImplementer {
		t.Fatalf("the decision saw %+v, want the issue's one claim", seen.Claims)
	}

	var ids []int64
	var kinds []string
	queued, err := st.Pool().Query(ctx, `select id, kind from outbox where issue = $1 order by id`, rootIssue)
	if err != nil {
		t.Fatal(err)
	}
	for queued.Next() {
		var id int64
		var kind string
		if err := queued.Scan(&id, &kind); err != nil {
			t.Fatal(err)
		}
		ids, kinds = append(ids, id), append(kinds, kind)
	}
	queued.Close()
	if len(kinds) != 3 || kinds[0] != "issue_bundle" || kinds[1] != "supervise" || kinds[2] != "issue_release" ||
		ids[1] <= ids[0] || ids[2] <= ids[1] {
		t.Fatalf("queued rows = %v (%v), want the workspace check, then the role stop, then the teardown", kinds, ids)
	}
	var first, boundary, last, generation int64
	var role string
	if err := st.Pool().QueryRow(ctx, `select first_row, boundary_row, last_row, generation, role from issue_releases
		where project='legion' and issue=$1`, rootIssue).Scan(&first, &boundary, &last, &generation, &role); err != nil {
		t.Fatal(err)
	}
	if first != ids[0] || boundary != ids[1] || last != ids[2] || generation != 1 || role != "implementer" {
		t.Fatalf("mark = rows %d..%d boundary %d, generation %d, role %s; want the rows %v", first, last, boundary, generation, role, ids)
	}

	again, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, func(view pods.IdleView) (IdleReleaseMark, error) {
		if !view.Releasing {
			t.Error("the second decision was handed a view that does not report the release in progress")
		}
		return IdleReleaseMark{Generation: 1, Role: claim.RoleImplementer, Rows: []IdleReleaseRow{
			{Kind: "supervise", Payload: []byte(`{"op":"release","tree":"LEGION-208","role":"implementer","generation":1}`), Boundary: true},
		}}, nil
	}, nil)
	if err != nil || again {
		t.Fatalf("a second release = %t, %v; want none", again, err)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1`, rootIssue).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 3 {
		t.Fatalf("outbox rows = %d, want the first release's three alone", rows)
	}

	if err := st.ClearIssueRelease(ctx, "legion", rootIssue); err != nil {
		t.Fatal(err)
	}
	if cleared := idleViewOf(t, st, rootIssue); cleared.Releasing {
		t.Fatalf("view after the mark was cleared = %t, want no release in progress", cleared.Releasing)
	}
}

func TestTheIdleReleaseQueuesNoRowOfAnotherProjectsIssue(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	const theirs = "OTHERPROJECT-9"
	marked, err := st.ReleaseIdleIssue(ctx, "legion", theirs, func(pods.IdleView) (IdleReleaseMark, error) {
		return IdleReleaseMark{Generation: 1, Role: claim.RoleArchitect, Rows: []IdleReleaseRow{
			{Kind: "issue_bundle", Payload: []byte(`{"tree":"OTHERPROJECT-9","generation":1,"treeGeneration":1,"role":"architect"}`)},
			{Kind: "supervise", Payload: []byte(`{"op":"release","tree":"OTHERPROJECT-9","role":"architect","generation":1}`), Boundary: true},
		}}, nil
	}, nil)
	if !errors.Is(err, claim.ErrKeyOfAnotherProject) || marked {
		t.Errorf("the release of %s = %t, %v; want it refused with claim.ErrKeyOfAnotherProject: its rows are keyed by OTHERPROJECT's issue",
			theirs, marked, err)
	}
	var rows, marks int
	if err := st.Pool().QueryRow(ctx, `select (select count(*) from outbox where issue = $1),
		(select count(*) from issue_releases where issue = $1)`, theirs).Scan(&rows, &marks); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || marks != 0 {
		t.Errorf("after the release of %s the outbox holds %d rows keyed by it and %d marks of it, want none", theirs, rows, marks)
	}
	releaseThroughTheStore(t, st, rootIssue)
}

func TestAReleaseThatSuspendsNoRoleMarksItsKindAndNamesNoRole(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	teardown := IdleReleaseRow{Kind: "issue_release",
		Payload:  []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1}`),
		Boundary: true}

	refused, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, func(view pods.IdleView) (IdleReleaseMark, error) {
		return IdleReleaseMark{Generation: view.Generation, Rows: []IdleReleaseRow{teardown}}, nil
	}, nil)
	if err == nil || refused {
		t.Fatalf("a mark naming neither a role nor the second rule = %t, %v; want it refused before anything is written", refused, err)
	}
	var rows int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1`, rootIssue).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("outbox rows = %d, want none written by a mark the store refused", rows)
	}

	marked, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, func(view pods.IdleView) (IdleReleaseMark, error) {
		return IdleReleaseMark{Generation: view.Generation, SuspendsNoRole: true, Rows: []IdleReleaseRow{teardown}}, nil
	}, nil)
	if err != nil || !marked {
		t.Fatalf("ReleaseIdleIssue = %t, %v; want the release of the pod no role can use marked", marked, err)
	}
	var kind, role string
	var last int64
	if err := st.Pool().QueryRow(ctx, `select kind, role, last_row from issue_releases
		where project = 'legion' and issue = $1`, rootIssue).Scan(&kind, &role, &last); err != nil {
		t.Fatal(err)
	}
	if kind != "unowned" || role != "" {
		t.Fatalf("mark = kind %q role %q, want the unowned kind and no role: that release suspends none", kind, role)
	}

	decision, err := st.IssueRelease(ctx, "legion",
		IssueReleased{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: last},
		record.OutOfWorkflow)
	if err != nil || !decision.SuspendsNoRole {
		t.Fatalf("the teardown's decision = %+v, %v; want it to carry the release that suspends no role", decision, err)
	}

	cancelled, err := st.CancelIssueRelease(ctx, "legion", rootIssue, resumeRow, record.OutOfWorkflow, ReleaseCancelPause{At: time.Now()})
	if err != nil || !cancelled.SuspendsNoRole || len(cancelled.Resumed) != 0 {
		t.Fatalf("the cancel = %+v, %v; want no role resumed and the release named as the one that suspends none",
			cancelled, err)
	}
}

func TestIdlePodsListsOnlyIssuesWithALiveClaim(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	for _, c := range []supervise.Claim{
		{Token: claim.Token("legion-legion-legion-208-implementer"), Issue: rootIssue, Role: claim.RoleImplementer, State: supervise.StateIdle},
		{Token: claim.Token("legion-legion-legion-208-tester"), Issue: rootIssue, Role: claim.RoleTester, State: supervise.StateSuspended},
		{Token: claim.Token("legion-legion-legion-209-implementer"), Issue: childIssue, Role: claim.RoleImplementer, State: supervise.StateRetired},
	} {
		c.Project, c.Tree, c.TreeEpoch, c.Generation = "legion", rootIssue, 1, 1
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	pods, err := st.IdlePods(ctx, "legion")
	if err != nil {
		t.Fatal(err)
	}
	if len(pods) != 1 || pods[0] != rootIssue {
		t.Fatalf("pods = %v, want %s alone", pods, rootIssue)
	}
}

func TestTheCandidateAnswerForIssuesWithNoLiveClaim(t *testing.T) {
	t.Parallel()
	const (
		lingeringRoot  = "LEGION-300"
		unowned        = "LEGION-301"
		underLinger    = "LEGION-302"
		phaseDone      = "LEGION-303"
		closedLongAgo  = "LEGION-304"
		stillLive      = "LEGION-305"
		retroRoot      = "LEGION-306"
		retroOpen      = "LEGION-307"
		retroEnded     = "LEGION-308"
		retroJustDone  = "LEGION-309"
		checkRunsAgain = "LEGION-310"
		checkVerifying = "LEGION-311"
		checkClosed    = "LEGION-312"
		checkParked    = "LEGION-313"
	)
	st := migratedStore(t)
	ctx := context.Background()
	soon := time.Now().Add(time.Hour)
	for _, seeded := range []record.Issue{
		{Key: lingeringRoot, Tree: lingeringRoot, Title: "a tree lingering after its close", Phase: phase.Done, Status: "done", Rank: "A", LingerUntil: &soon},
		{Key: unowned, Tree: unowned, Title: "a pod whose claims have all stopped", Phase: phase.Implementing, Status: "in_progress", Rank: "B"},
		{Key: underLinger, Tree: lingeringRoot, Title: "a member of the lingering tree", Phase: phase.Implementing, Status: "in_progress", Rank: "C"},
		{Key: phaseDone, Tree: phaseDone, Title: "an issue whose own phase is done", Phase: phase.Done, Status: "in_progress", Rank: "D"},
		{Key: closedLongAgo, Tree: closedLongAgo, Title: "an issue closed long ago", Phase: phase.Done, Status: "done", Rank: "E"},
		{Key: stillLive, Tree: stillLive, Title: "a pod a live claim still holds", Phase: phase.Implementing, Status: "in_progress", Rank: "F"},
		{Key: retroRoot, Tree: retroRoot, Title: "a lingering root whose child's retro after its close is open", Phase: phase.Done, Status: "done", Rank: "G",
			LingerUntil: &soon},
		{Key: retroOpen, Tree: retroRoot, Title: "a closed child whose retro after its close is open", Phase: phase.Done, Status: "done", Rank: "H"},
		{Key: retroEnded, Tree: retroEnded, Title: "an issue whose retro after its close ended over an hour ago", Phase: phase.Done, Status: "done", Rank: "I"},
		{Key: retroJustDone, Tree: retroJustDone, Title: "a lingering root whose own retro after its close ended a minute ago", Phase: phase.Done, Status: "done",
			Rank: "J", LingerUntil: &soon},
		{Key: checkRunsAgain, Tree: lingeringRoot, Title: "a member of the lingering tree running again with its earlier check open", Phase: phase.Implementing,
			Generation: 2, Status: "in_progress", Rank: "K"},
		{Key: checkVerifying, Tree: lingeringRoot, Title: "a member of the lingering tree verifying with its check open", Phase: phase.Verifying,
			Status: "in_progress", Rank: "L"},
		{Key: checkClosed, Tree: checkClosed, Title: "an issue closed with its check open", Phase: phase.Done, Status: "done", Rank: "M"},
		{Key: checkParked, Tree: checkParked, Title: "an issue moved to backlog while it ran again, its check open", Phase: phase.Implementing,
			Generation: 2, Status: "backlog", Rank: "N"},
	} {
		seeded.Project, seeded.Generation, seeded.LastDispatchSeq = "LEGION", max(seeded.Generation, 1), 1
		putRunIssue(t, st, seeded)
	}
	if _, err := st.Pool().Exec(ctx, `insert into run_retros
		(issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, ended_at, outcome, ended_by) values
		($1, 1, $2, now() - interval '2 hours', now() - interval '1 hour', now() - interval '1 hour', now() + interval '23 hours',
			'legion-legion-legion-307-implementer', null, '', ''),
		($3, 1, $3, now() - interval '4 hours', now() - interval '3 hours', now() - interval '3 hours', now() + interval '21 hours',
			'legion-legion-legion-308-implementer', now() - interval '2 hours', 'passed', 'report'),
		($4, 1, $4, now() - interval '2 hours', now() - interval '1 hour', now() - interval '1 hour', now() + interval '23 hours',
			'legion-legion-legion-309-implementer', now() - interval '1 minute', 'passed', 'report')`,
		retroOpen, retroRoot, retroEnded, retroJustDone); err != nil {
		t.Fatalf("seed the retros after a close: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at) values
		($1, 'LEGION', $4, 'acme/widgets', 310, 'a310', now(), now() + interval '336 hours'),
		($2, 'LEGION', $4, 'acme/widgets', 311, 'a311', now(), now() + interval '336 hours'),
		($3, 'LEGION', $3, 'acme/widgets', 312, 'a312', now(), now() + interval '336 hours'),
		($5, 'LEGION', $5, 'acme/widgets', 313, 'a313', now(), now() + interval '336 hours')`,
		checkRunsAgain, checkVerifying, checkClosed, lingeringRoot, checkParked); err != nil {
		t.Fatalf("seed the open production checks: %v", err)
	}
	for _, c := range []supervise.Claim{
		{Token: claim.Token("legion-legion-legion-301-implementer"), Issue: unowned, Tree: unowned, Role: claim.RoleImplementer, State: supervise.StateFailed},
		{Token: claim.Token("legion-legion-legion-301-tester"), Issue: unowned, Tree: unowned, Role: claim.RoleTester, State: supervise.StateSuspended},
		{Token: claim.Token("legion-legion-legion-302-implementer"), Issue: underLinger, Tree: lingeringRoot, Role: claim.RoleImplementer, State: supervise.StateRetired},
		{Token: claim.Token("legion-legion-legion-303-implementer"), Issue: phaseDone, Tree: phaseDone, Role: claim.RoleImplementer, State: supervise.StateRetired},
		{Token: claim.Token("legion-legion-legion-304-implementer"), Issue: closedLongAgo, Tree: closedLongAgo, Role: claim.RoleImplementer, State: supervise.StateSuspended},
		{Token: claim.Token("legion-legion-legion-305-implementer"), Issue: stillLive, Tree: stillLive, Role: claim.RoleImplementer, State: supervise.StateIdle},
		{Token: claim.Token("legion-legion-legion-306-architect"), Issue: retroRoot, Tree: retroRoot, Role: claim.RoleArchitect, State: supervise.StateSuspended},
		{Token: claim.Token("legion-legion-legion-307-implementer"), Issue: retroOpen, Tree: retroRoot, Role: claim.RoleImplementer, State: supervise.StateSuspended},
		{Token: claim.Token("legion-legion-legion-308-implementer"), Issue: retroEnded, Tree: retroEnded, Role: claim.RoleImplementer, State: supervise.StateRetired},
		{Token: claim.Token("legion-legion-legion-309-architect"), Issue: retroJustDone, Tree: retroJustDone, Role: claim.RoleArchitect, State: supervise.StateSuspended},
		{Token: claim.Token("legion-legion-legion-310-tester"), Issue: checkRunsAgain, Tree: lingeringRoot, Role: claim.RoleTester, State: supervise.StateSuspended},
		{Token: claim.Token("legion-legion-legion-311-tester"), Issue: checkVerifying, Tree: lingeringRoot, Role: claim.RoleTester, State: supervise.StateSuspended},
		{Token: claim.Token("legion-legion-legion-312-tester"), Issue: checkClosed, Tree: checkClosed, Role: claim.RoleTester, State: supervise.StateSuspended},
		{Token: claim.Token("legion-legion-legion-313-tester"), Issue: checkParked, Tree: checkParked, Role: claim.RoleTester, State: supervise.StateSuspended},
	} {
		c.Project, c.TreeEpoch, c.Generation = "legion", 1, 1
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	candidates, err := st.UnownedPods(ctx, "LEGION", "legion", record.OutOfWorkflowStatuses)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{unowned, retroRoot, retroOpen, retroJustDone, checkVerifying, checkClosed, checkParked}; !slices.Equal(candidates, want) {
		t.Fatalf("the candidates = %v, want %v: the pod no claim owns under a tree the workflow still runs, the two pods an open retro after a close holds, the root whose own retro ended within the hour, and the verifying, closed and parked issues whose open check the gate counts", candidates, want)
	}
}

func TestACancelRacingAParkLeavesNoResumeAboveTheClose(t *testing.T) {
	t.Parallel()
	const first, boundary, last = 18, 20, 22
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	releasedClaim(t, st, claim.RoleImplementer)
	markRelease(t, st, first, boundary, last, 0, claim.RoleImplementer)

	park, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = park.Rollback(ctx) }()
	if err := takeExclusiveForTest(ctx, park); err != nil {
		t.Fatal(err)
	}
	if err := moveIssueTx(ctx, park, rootIssue, phase.Done, func(root *record.Issue) {
		until := time.Now().Add(time.Hour)
		root.Status, root.LingerUntil = "backlog", &until
	}); err != nil {
		t.Fatalf("park the root: %v", err)
	}
	var closeRow int64
	if err := park.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ('issue_suspend', $1, '{"tree":"LEGION-208","generation":1,"treeGeneration":1}', 0, now(), '', '')
		returning id`, rootIssue).Scan(&closeRow); err != nil {
		t.Fatalf("queue the close's own row: %v", err)
	}

	type cancelled struct {
		roles []claim.Role
		err   error
	}
	done := make(chan cancelled, 1)
	go func() {
		answer, err := st.CancelIssueRelease(ctx, "legion", rootIssue, resumeRow, record.OutOfWorkflow, ReleaseCancelPause{At: time.Now()})
		done <- cancelled{roles: answer.Resumed, err: err}
	}()

	var got cancelled
	var finished bool
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case got = <-done:
			finished = true
		default:
		}
		if finished || waitingOnTheSerializer(t, st) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the cancel neither finished nor waited for the park's serializer")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := park.Commit(ctx); err != nil {
		t.Fatalf("commit the park: %v", err)
	}
	if !finished {
		got = testwait.Receive(t, "the cancel to answer once the park committed", done)
	}
	if got.err != nil {
		t.Fatalf("carry the cancel out: %v", got.err)
	}

	if len(got.roles) != 0 {
		t.Fatalf("resumed = %v, want none: the claims of an issue a park took out of the workflow are its close's", got.roles)
	}
	var above int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and id > $2`, rootIssue, closeRow).Scan(&above); err != nil {
		t.Fatal(err)
	}
	if above != 0 {
		t.Fatalf("%d resume rows stand above the close's row %d; the close is superseded, its Sandbox is never deleted, and the parked issue's roles run on in it", above, closeRow)
	}
	if releaseMarked(t, st) {
		t.Fatal("the cancel left its mark behind; every later decision would read a release that is over")
	}

	act, err := st.IssueSuspension(ctx, "legion",
		IssueClose{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: closeRow},
		record.OutOfWorkflow)
	if err != nil || !act {
		t.Fatalf("the close after the race = %t, %v; want it to act", act, err)
	}
}

func TestACancelWhileThePauseHoldsABackstopAndNoBackstopRuleIsRefused(t *testing.T) {
	t.Parallel()
	const openWorkerRule, getsBackstopRule = "ReleaseCancelPause.OpenWorkers", "ReleaseCancelPause.GetsBackstop"
	at := pausedAt.Add(time.Minute)
	for _, act := range []struct {
		name     string
		declines bool
		run      func(st *Store, paused ReleaseCancelPause) (ReleaseCancelled, error)
	}{
		{name: "a cancel", run: func(st *Store, paused ReleaseCancelPause) (ReleaseCancelled, error) {
			return st.CancelIssueRelease(context.Background(), "legion", rootIssue, resumeRow, record.OutOfWorkflow, paused)
		}},
		{name: "a decline", declines: true, run: func(st *Store, paused ReleaseCancelPause) (ReleaseCancelled, error) {
			return st.DeclineIssueRelease(context.Background(), "legion", rootIssue, IdleReleaseDecline{At: at,
				Role: claim.RoleImplementer, Reason: pods.DeclineUnpushedWork, Head: "abc", Commits: 1, PodUID: "pod-a"},
				resumeRow, record.OutOfWorkflow, paused)
		}},
	} {
		t.Run(act.name, func(t *testing.T) {
			ctx := context.Background()
			st := migratedStore(t)
			openRunningTree(t, st)
			servingReleasedClaim(t, st, claim.RoleImplementer)
			markRelease(t, st, 18, 20, 22, 0, claim.RoleImplementer)
			pause, _ := pauseLegion(t, st, pausedAt)

			for _, refused := range []struct {
				name    string
				paused  ReleaseCancelPause
				missing []string
			}{
				{name: "no GetsBackstop", paused: ReleaseCancelPause{At: at, Backstop: time.Hour, OpenWorkers: openWorkers},
					missing: []string{getsBackstopRule}},
				{name: "no OpenWorkers", paused: ReleaseCancelPause{At: at, Backstop: time.Hour, GetsBackstop: getsBackstop},
					missing: []string{openWorkerRule}},
				{name: "neither rule", paused: ReleaseCancelPause{At: at, Backstop: time.Hour},
					missing: []string{openWorkerRule, getsBackstopRule}},
			} {
				_, err := act.run(st, refused.paused)
				if err == nil {
					t.Fatalf("%s with a backstop and %s while paused went through, want it refused naming the rule it lacks",
						act.name, refused.name)
				}
				for _, rule := range []string{openWorkerRule, getsBackstopRule} {
					if named, want := strings.Contains(err.Error(), rule), slices.Contains(refused.missing, rule); named != want {
						t.Fatalf("%s with a backstop and %s = %v; names %s %t, want %t", act.name, refused.name, err, rule, named, want)
					}
				}
				if !releaseMarked(t, st) {
					t.Fatalf("%s with a backstop and %s was refused and deleted the release's mark, want it standing",
						act.name, refused.name)
				}
				for what, n := range map[string]int{
					"stops":     pauseCount(t, st, `select count(*) from project_pause_stops where issue = $1`, rootIssue),
					"backstops": pauseCount(t, st, `select count(*) from pod_wake_backstops where issue = $1`, rootIssue),
					"declines":  pauseCount(t, st, `select count(*) from idle_release_declines where issue = $1`, rootIssue),
					"starts":    len(startRows(t, st)),
				} {
					if n != 0 {
						t.Fatalf("%s with a backstop and %s was refused and recorded %d %s, want none: a refused cancel writes nothing",
							act.name, refused.name, n, what)
					}
				}
				if hold, held, err := st.PausePodHoldOf(ctx, "LEGION", rootIssue); err != nil || held {
					t.Fatalf("%s with a backstop and %s was refused and the pod's hold = %+v, %t, %v; want none",
						act.name, refused.name, hold, held, err)
				}
			}

			cancelled, err := act.run(st, ReleaseCancelPause{At: at, Backstop: time.Hour, OpenWorkers: openWorkers,
				GetsBackstop: getsBackstop})
			if err != nil || cancelled.Pause != pause.ID || cancelled.Declined != act.declines ||
				!slices.Equal(cancelled.Stopped, []claim.Role{claim.RoleImplementer}) {
				t.Fatalf("%s with both rules while paused = %+v, %v; want pause %d, the implementer stopped and declined %t",
					act.name, cancelled, err, pause.ID, act.declines)
			}
			if releaseMarked(t, st) {
				t.Fatalf("%s with both rules left the release's mark standing", act.name)
			}
			if n := pauseCount(t, st, `select count(*) from project_pause_stops where pause_id = $1 and issue = $2
				and role = 'implementer' and ended_as = 'stopped'`, pause.ID, rootIssue); n != 1 {
				t.Fatalf("%s with both rules recorded %d stops of the implementer by pause %d, want 1", act.name, n, pause.ID)
			}
			if n := pauseCount(t, st, `select count(*) from pod_wake_backstops where issue = $1 and role = 'implementer'
				and not fired and due_at = $2`, rootIssue, at.Add(time.Hour)); n != 1 {
				t.Fatalf("%s with both rules armed %d backstops of the implementer due an hour after it, want 1", act.name, n)
			}
			if hold, held, err := st.PausePodHoldOf(ctx, "LEGION", rootIssue); err != nil || !held || hold.Pause != pause.ID {
				t.Fatalf("%s with both rules left the pod's hold = %+v, %t, %v; want pause %d's", act.name, hold, held, err, pause.ID)
			}
		})
	}
}

func TestEveryRoleMessageKindWaitsForARoleOfThePod(t *testing.T) {
	t.Parallel()
	for _, kind := range record.LaneKinds(record.LaneRoleMessage) {
		if !slices.Contains(idleWaitingKinds, string(kind)) {
			t.Errorf("the role-message kind %q stands in no idleWaitingKinds %v: a release would stop the role before it reads the row", kind, idleWaitingKinds)
		}
	}
}

func TestAStartQueuedForNewsAloneHoldsNoPodAndCancelsNoRelease(t *testing.T) {
	t.Parallel()
	const newsOnly = `{"op":"start","tree":"LEGION-208","role":"architect","generation":1,"news":true}`
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	token := claim.Token("legion-legion-legion-208-architect")
	if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle}); err != nil {
		t.Fatal(err)
	}
	queue := func(payload string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', $1, $2, 3, now() + interval '1 minute', 'a delivery is already pending')`, rootIssue, payload); err != nil {
			t.Fatal(err)
		}
	}

	queue(newsOnly)
	if view := idleViewOf(t, st, rootIssue); view.Waiting {
		t.Fatal("the view reads a row waiting for a role of the pod, though the only one queued is a start of news alone")
	}

	_, boundary, _ := releaseThroughTheStore(t, st, rootIssue)
	queue(newsOnly)
	decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary)
	if err != nil {
		t.Fatalf("IssueReleaseStop: %v", err)
	}
	if decision.Act != ReleaseActs {
		t.Fatalf("the boundary = %s for %s with only starts of news alone queued beside the release, want %s", decision.Act, decision.Cause, ReleaseActs)
	}

	queue(`{"op":"start","tree":"LEGION-208","role":"architect","generation":1,"task":"Continue."}`)
	if view := idleViewOf(t, st, rootIssue); !view.Waiting {
		t.Fatal("the view reads nothing waiting, though a start carrying a task is queued for the pod's architect")
	}
	if decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary); err != nil || decision.Act != ReleaseCancel {
		t.Fatalf("the boundary = %s (%v) with a start carrying a task queued after the mark, want %s", decision.Act, err, ReleaseCancel)
	}
}

type keptRoleMessageRow struct {
	kind    string
	role    claim.Role
	carries claim.Agent
	payload record.OutboxPayload
}

func (m keptRoleMessageRow) claimOf(project string) claim.Token {
	agent := claim.Agent(m.role)
	if m.carries != "" {
		agent = m.carries
	}
	return claim.Token("legion-" + project + "-legion-208-" + string(agent))
}

var keptRoleMessageRows = []keptRoleMessageRow{
	{kind: "a hook prompt", role: claim.RoleImplementer, payload: record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer,
		From: "reviewing", To: "implementing", Count: 1, Counts: map[string]int{"reviewing-implementing": 1}, Prompt: "Read the review."}},
	{kind: "a phase-ended message", role: claim.RoleTester, payload: record.PhaseEnded{Role: claim.RoleTester, From: "testing",
		To: "awaiting_children", Reason: "the admission pass stopped the tester's testing phase"}},
	{kind: "the review round cap's prompt", role: claim.RoleImplementer, carries: claim.Agent(claim.RolePlanner),
		payload: record.CapPrompt{Role: claim.RoleImplementer, Claim: "legion-legion-legion-208-planner", Body: "Agree on one list."}},
}

func queueWaitingKeptRow(t *testing.T, st *Store, payload record.OutboxPayload) {
	t.Helper()
	row, err := record.NewOutboxRow(rootIssue, payload, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3, 3, now() + interval '1 minute', 'no live session holds the role')`,
		string(row.Kind), rootIssue, row.Payload); err != nil {
		t.Fatal(err)
	}
}

func TestAKeptRoleMessageHoldsThePodOnlyWhileItsClaimIsOneThisPodAnswers(t *testing.T) {
	t.Parallel()
	for _, message := range keptRoleMessageRows {
		for _, tc := range []struct {
			name      string
			unclaimed bool
			state     supervise.ClaimState
			by        supervise.SuspendSource
			holds     bool
		}{
			{name: "an idle claim", state: supervise.StateIdle, holds: true},
			{name: "a claim an idle release suspended", state: supervise.StateSuspended, by: supervise.SuspendedByReleased, holds: true},
			{name: "no claim", unclaimed: true},
			{name: "a claim the daemon suspended", state: supervise.StateSuspended, by: supervise.SuspendedByDaemon},
			{name: "a failed claim", state: supervise.StateFailed},
			{name: "a retired claim", state: supervise.StateRetired},
		} {
			t.Run(message.kind+" to a role with "+tc.name, func(t *testing.T) {
				st := migratedStore(t)
				ctx := context.Background()
				openRunningTree(t, st)
				claims := []supervise.Claim{{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion", Tree: rootIssue,
					Issue: rootIssue, Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: supervise.StateIdle}}
				if !tc.unclaimed {
					claims = append(claims, supervise.Claim{Token: message.claimOf("legion"), Project: "legion",
						Tree: rootIssue, Issue: rootIssue, Role: message.role, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
						State: tc.state, SuspendedBy: tc.by})
				}
				for _, c := range claims {
					if err := st.PutClaim(ctx, c); err != nil {
						t.Fatal(err)
					}
				}
				queueWaitingKeptRow(t, st, message.payload)

				if view := idleViewOf(t, st, rootIssue); view.Waiting != tc.holds {
					t.Fatalf("the view reads a row waiting for a role of the pod = %t, with %s to a %s with %s, want %t", view.Waiting, message.kind, message.role, tc.name, tc.holds)
				}
				_, boundary, _ := releaseThroughTheStore(t, st, rootIssue)
				decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary)
				if err != nil {
					t.Fatalf("IssueReleaseStop: %v", err)
				}
				want := ReleaseActs
				if tc.holds {
					want = ReleaseCancel
				}
				if decision.Act != want {
					t.Fatalf("the boundary = %s for %s, with %s to a %s with %s queued before the mark, want %s", decision.Act, decision.Cause, message.kind, message.role, tc.name, want)
				}
			})
		}
	}
}

type rootRun struct {
	task     string
	position int
	claim    claim.Token
	open     bool
}

func (r rootRun) place() record.TaskPlace {
	return record.TaskPlace{Kind: record.PlaceStep, Position: max(r.position, 1)}
}

func seedRootRuns(t *testing.T, st *Store, role claim.Role, runs ...rootRun) {
	t.Helper()
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Microsecond)
	records := record.NewStore()
	stepType := record.BuiltinDeployment.Roles[string(role)].Type
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: rootIssue, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: claim.Token("legion-legion-legion-208-architect"), GivenAt: at}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, r := range runs {
			if slices.ContainsFunc(tasks, func(task record.PlanTask) bool { return task.Task == r.task }) {
				continue
			}
			tasks = append(tasks, record.PlanTask{Issue: rootIssue, Generation: 1, Task: r.task, PlanVersion: 1, BlockText: "Build the widget.",
				State: record.TaskRunning, Place: r.place()})
			for position := range r.place().Position {
				steps = append(steps, record.PlanStep{Issue: rootIssue, Generation: 1, Task: r.task, Position: position + 1, Role: string(role), Type: stepType})
			}
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, rootIssue, 1)
		if err != nil {
			return err
		}
		for _, r := range runs {
			task, _ := stored.TaskOf(r.task)
			place := r.place()
			started, err := records.StartRun(ctx, tx, task.ID, place, record.RunStart{Claim: r.claim, StartedAt: at,
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: r.task, Step: place.Position, Kind: record.PlaceStep, Agent: string(r.claim), Generation: 1, StartedAt: &at}
				}})
			if err != nil {
				return err
			}
			if !r.open {
				if _, _, err := records.EndRun(ctx, tx, started.Ref, ""); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan and the runs of %s: %v", rootIssue, err)
	}
}

func openRunningTreeOnRuns(t *testing.T, st *Store, role claim.Role, runs ...rootRun) {
	t.Helper()
	seedRootRuns(t, st, role, runs...)
	openRunningTreeAt(t, st, plan.RunsAs(string(role)))
}

func TestAKeptRowIsDecidedByTheOneClaimItIsFor(t *testing.T) {
	t.Parallel()
	for _, message := range keptRoleMessageRows {
		own := claim.Token("legion-legion-legion-208-" + string(message.role))
		keyed := claim.Token("legion-legion-legion-208-" + string(message.role) + "-2")
		if message.carries != "" {
			keyed = message.claimOf("legion")
		}
		for _, tc := range []struct {
			name      string
			ownRole   claim.Role
			ownState  supervise.ClaimState
			keyed     supervise.ClaimState
			ran, open bool
			holds     bool
		}{
			{name: "the role's own claim failed and a keyed agent's claim on the role is idle",
				ownRole: message.role, ownState: supervise.StateFailed, keyed: supervise.StateIdle},
			{name: "the same, with the keyed agent's run of the role's step ended",
				ownRole: message.role, ownState: supervise.StateFailed, keyed: supervise.StateIdle, ran: true},
			{name: "the role's own claim is idle on a reviewer's step and the keyed agent's claim on the role failed",
				ownRole: claim.RoleReviewer, ownState: supervise.StateIdle, keyed: supervise.StateFailed, holds: true},
			{name: "the role's step is the keyed agent's, whose claim is idle, and the role's own claim failed",
				ownRole: message.role, ownState: supervise.StateFailed, keyed: supervise.StateIdle, ran: true, open: true},
			{name: "the role's step is the keyed agent's, whose claim failed, and the role's own claim is idle",
				ownRole: message.role, ownState: supervise.StateIdle, keyed: supervise.StateFailed, ran: true, open: true, holds: true},
		} {
			t.Run(message.kind+": "+tc.name, func(t *testing.T) {
				st := migratedStore(t)
				ctx := context.Background()
				if tc.ran {
					openRunningTreeOnRuns(t, st, message.role, rootRun{task: "a", claim: keyed, open: tc.open})
				} else {
					openRunningTree(t, st)
				}
				for _, c := range []supervise.Claim{
					{Token: claim.Token("legion-legion-legion-208-architect"), Role: claim.RoleArchitect, State: supervise.StateIdle},
					{Token: own, Role: tc.ownRole, State: tc.ownState},
					{Token: keyed, Role: message.role, State: tc.keyed},
				} {
					c.Project, c.Tree, c.Issue, c.TreeEpoch, c.Generation, c.ServingGeneration = "legion", rootIssue, rootIssue, 1, 1, 1
					if err := st.PutClaim(ctx, c); err != nil {
						t.Fatal(err)
					}
				}
				queueWaitingKeptRow(t, st, message.payload)

				holds := tc.holds
				if message.carries != "" {
					holds = tc.keyed == supervise.StateIdle
				}
				if view := idleViewOf(t, st, rootIssue); view.Waiting != holds {
					t.Fatalf("the view reads a row waiting for a role of the pod = %t, with %s to a %s where %s, want %t", view.Waiting, message.kind, message.role, tc.name, holds)
				}
				_, boundary, _ := releaseThroughTheStore(t, st, rootIssue)
				decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary)
				if err != nil {
					t.Fatalf("IssueReleaseStop: %v", err)
				}
				want := ReleaseActs
				if holds {
					want = ReleaseCancel
				}
				if decision.Act != want {
					t.Fatalf("the boundary = %s for %s, with %s to a %s where %s queued before the mark, want %s", decision.Act, decision.Cause, message.kind, message.role, tc.name, want)
				}
			})
		}
	}
}

func TestTheIdleViewKeepsEveryClaimsOpenRun(t *testing.T) {
	t.Parallel()
	own := claim.Token("legion-legion-legion-208-implementer")
	keyed := claim.Token("legion-legion-legion-208-implementer-2")
	for _, tc := range []struct {
		name    string
		runs    []rootRun
		carried claim.Token
	}{
		{name: "the open run's claim decides over an ended run of the failed own claim",
			runs: []rootRun{{task: "a", claim: own}, {task: "b", claim: keyed, open: true}}, carried: keyed},
		{name: "two open runs: the first in task order decides",
			runs: []rootRun{{task: "a", claim: own, open: true}, {task: "b", claim: keyed, open: true}}, carried: own},
		{name: "two open runs at different steps: the first in task order decides, not the earlier step",
			runs: []rootRun{{task: "a", position: 2, claim: keyed, open: true}, {task: "b", claim: own, open: true}}, carried: keyed},
		{name: "no open run: none is carried",
			runs: []rootRun{{task: "a", claim: keyed}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			st.ReadIdleRecordsWith(func(ctx context.Context, tx pgx.Tx, issue string, generation uint64, standing pods.StepStanding, claims []pods.IdleClaim) error {
				return record.FillIdleClaims(ctx, record.NewStore(), tx, issue, generation, standing, claims)
			})
			openRunningTreeOnRuns(t, st, claim.RoleImplementer, tc.runs...)
			for _, c := range []supervise.Claim{
				{Token: claim.Token("legion-legion-legion-208-architect"), Role: claim.RoleArchitect, State: supervise.StateIdle},
				{Token: own, Role: claim.RoleImplementer, State: supervise.StateFailed},
				{Token: keyed, Role: claim.RoleImplementer, State: supervise.StateIdle},
			} {
				c.Project, c.Tree, c.Issue, c.TreeEpoch, c.Generation, c.ServingGeneration = "legion", rootIssue, rootIssue, 1, 1, 1
				if err := st.PutClaim(ctx, c); err != nil {
					t.Fatal(err)
				}
			}
			view := idleViewOf(t, st, rootIssue)
			expected := 0
			for _, run := range tc.runs {
				if !run.open {
					continue
				}
				expected++
				index := slices.IndexFunc(view.Claims, func(c pods.IdleClaim) bool { return c.Token == run.claim })
				if index < 0 || view.Claims[index].WorkTask != run.task || view.Claims[index].WorkRole != claim.RoleImplementer {
					t.Fatalf("the idle claims %+v lost the open run of task %s on %s", view.Claims, run.task, run.claim)
				}
			}
			actual := 0
			for _, c := range view.Claims {
				if c.WorkTask != "" {
					actual++
				}
			}
			if actual != expected {
				t.Fatalf("the idle view projects %d open runs, want all %d: %+v", actual, expected, view.Claims)
			}
			first, err := ReadOnly(ctx, st.Pool(), "read the open runs of "+rootIssue, func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
				open, err := record.NewStore().OpenRuns(ctx, tx, []string{rootIssue})
				run, _ := recordtest.RunOfRole(open, rootIssue, claim.RoleImplementer)
				return run.Claim, err
			})
			if err != nil || first != tc.carried {
				t.Fatalf("the first stored implementer run names %q (%v), want %q in canonical task order", first, err, tc.carried)
			}
		})
	}
}

func TestAHookPromptNamingAClaimIsDecidedByTheClaimItNames(t *testing.T) {
	t.Parallel()
	worker := claim.Token("legion-legion-legion-208-implementer-2")
	named := claim.Token("legion-legion-legion-208-implementer-3")
	for _, row := range []struct {
		kind    string
		payload record.OutboxPayload
	}{
		{"a hook prompt", record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, Claim: named,
			From: "reviewing", To: "implementing", Count: 1, Counts: map[string]int{"reviewing-implementing": 1}, Prompt: "Read the review."}},
		{"a phase-ended message", record.PhaseEnded{Role: claim.RoleImplementer, Claim: named, From: "implementing",
			To: "awaiting_children", Reason: "the admission pass stopped the implementer's implementing phase"}},
	} {
		for _, tc := range []struct {
			name                string
			workerState, nState supervise.ClaimState
			holds               bool
		}{
			{name: "the claim it names failed and the step's worker is idle", workerState: supervise.StateIdle, nState: supervise.StateFailed},
			{name: "the claim it names is idle and the step's worker failed", workerState: supervise.StateFailed, nState: supervise.StateIdle, holds: true},
		} {
			t.Run(row.kind+": "+tc.name, func(t *testing.T) {
				st := migratedStore(t)
				ctx := context.Background()
				openRunningTreeOnRuns(t, st, claim.RoleImplementer, rootRun{task: "a", claim: worker, open: true})
				for _, c := range []supervise.Claim{
					{Token: claim.Token("legion-legion-legion-208-architect"), Role: claim.RoleArchitect, State: supervise.StateIdle},
					{Token: worker, Role: claim.RoleImplementer, State: tc.workerState},
					{Token: named, Role: claim.RoleImplementer, State: tc.nState},
				} {
					c.Project, c.Tree, c.Issue, c.TreeEpoch, c.Generation, c.ServingGeneration = "legion", rootIssue, rootIssue, 1, 1, 1
					if err := st.PutClaim(ctx, c); err != nil {
						t.Fatal(err)
					}
				}
				queueWaitingKeptRow(t, st, row.payload)

				if view := idleViewOf(t, st, rootIssue); view.Waiting != tc.holds {
					t.Fatalf("the view reads a row waiting for a role of the pod = %t where %s, want %t", view.Waiting, tc.name, tc.holds)
				}
				_, boundary, _ := releaseThroughTheStore(t, st, rootIssue)
				decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary)
				if err != nil {
					t.Fatalf("IssueReleaseStop: %v", err)
				}
				want := ReleaseActs
				if tc.holds {
					want = ReleaseCancel
				}
				if decision.Act != want {
					t.Fatalf("the boundary = %s for %s where %s, want %s", decision.Act, decision.Cause, tc.name, want)
				}
			})
		}
	}
}

func TestAKeptRowIsHeldByNoClaimOfAnotherProjectOnItsIssue(t *testing.T) {
	t.Parallel()
	for _, message := range keptRoleMessageRows {
		for _, tc := range []struct {
			name  string
			own   supervise.ClaimState
			holds bool
		}{
			{name: "the role's own claim failed", own: supervise.StateFailed},
			{name: "the role has no claim of its own"},
			{name: "the role's own claim is idle", own: supervise.StateIdle, holds: true},
		} {
			t.Run(message.kind+": "+tc.name+", and another project's claim of the role is idle", func(t *testing.T) {
				st := migratedStore(t)
				ctx := context.Background()
				openRunningTree(t, st)
				claims := []supervise.Claim{
					{Token: "legion-legion-legion-208-architect", Project: "legion", Tree: rootIssue, Role: claim.RoleArchitect, State: supervise.StateIdle},
					{Token: message.claimOf("acme"), Project: "acme", Tree: "ACME-1", Role: message.role,
						Session: "ses-acme", State: supervise.StateIdle},
				}
				if tc.own != "" {
					claims = append(claims, supervise.Claim{Token: message.claimOf("legion"), Project: "legion",
						Tree: rootIssue, Role: message.role, State: tc.own})
				}
				for _, c := range claims {
					c.Issue, c.TreeEpoch, c.Generation, c.ServingGeneration = rootIssue, 1, 1, 1
					if err := st.PutClaim(ctx, c); err != nil {
						t.Fatal(err)
					}
				}
				queueWaitingKeptRow(t, st, message.payload)

				if view := idleViewOf(t, st, rootIssue); view.Waiting != tc.holds {
					t.Fatalf("the view reads a row waiting for a role of the pod = %t, with %s to a %s where %s, want %t", view.Waiting, message.kind, message.role, tc.name, tc.holds)
				}
				_, boundary, _ := releaseThroughTheStore(t, st, rootIssue)
				decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary)
				if err != nil {
					t.Fatalf("IssueReleaseStop: %v", err)
				}
				want := ReleaseActs
				if tc.holds {
					want = ReleaseCancel
				}
				if decision.Act != want {
					t.Fatalf("the boundary = %s for %s, with %s to a %s where %s queued before the mark, want %s", decision.Act, decision.Cause, message.kind, message.role, tc.name, want)
				}
			})
		}
	}
}

func TestAPhaseEndedMessageToARoleWhoseStartWaitsForItsSlotHoldsThePodByItsOwnRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		by    supervise.SuspendSource
		holds bool
	}{
		{name: "the tester's claim an idle release suspended", by: supervise.SuspendedByReleased, holds: true},
		{name: "the tester's claim the daemon suspended", by: supervise.SuspendedByDaemon},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			if err := st.PutClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-208-tester"), Project: "legion",
				Tree: rootIssue, Issue: rootIssue, Role: claim.RoleTester, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
				State: supervise.StateSuspended, SuspendedBy: tc.by}); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('supervise', $1, '{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"phase":"testing","task":"Continue.","needsSlot":true}', 0, now(), '')`,
				rootIssue); err != nil {
				t.Fatal(err)
			}
			if view := idleViewOf(t, st, rootIssue); view.Waiting {
				t.Fatal("UNKNOWN: the start that waits for its slot alone holds the pod, so the phase-ended row tests nothing")
			}
			queueWaitingKeptRow(t, st, keptRoleMessageRows[1].payload)

			if view := idleViewOf(t, st, rootIssue); view.Waiting != tc.holds {
				t.Fatalf("the view reads a row waiting for a role of the pod = %t, with %s, a start waiting for its slot and a phase-ended message, want %t", view.Waiting, tc.name, tc.holds)
			}
			if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, rootIssue); err != nil {
				t.Fatal(err)
			}
			if view := idleViewOf(t, st, rootIssue); !view.Waiting {
				t.Fatalf("the view reads nothing waiting once the slot came, with %s: the start is due and holds the pod", tc.name)
			}
		})
	}
}

func TestAStartWaitingForItsSlotHoldsNoPodUntilTheSlotComes(t *testing.T) {
	t.Parallel()
	type release struct {
		st                    *Store
		ctx                   context.Context
		worker                supervise.Claim
		first, boundary, last int64
	}
	setUp := func(t *testing.T) release {
		st := migratedStore(t)
		ctx := context.Background()
		openRunningTree(t, st)
		worker := supervise.Claim{Token: claim.Token("legion-legion-legion-208-implementer"), Project: "legion",
			Tree: rootIssue, Issue: rootIssue, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle}
		if err := st.PutClaim(ctx, worker); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', $1, '{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"phase":"implementing","task":"Continue.","needsSlot":true}', 0, now(), '')`,
			rootIssue); err != nil {
			t.Fatal(err)
		}
		if view := idleViewOf(t, st, rootIssue); view.Waiting {
			t.Fatal("the view reads a row waiting for a role of the pod, though the only one queued is a start that waits for an admission slot the issue does not hold")
		}
		first, boundary, last := releaseRoleThroughTheStore(t, st, rootIssue, claim.RoleImplementer)
		return release{st: st, ctx: ctx, worker: worker, first: first, boundary: boundary, last: last}
	}
	stopRan := func(t *testing.T, r release) {
		if _, err := r.st.Pool().Exec(r.ctx, `delete from outbox where id in ($1, $2)`, r.first, r.boundary); err != nil {
			t.Fatal(err)
		}
		r.worker.State, r.worker.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
		if err := r.st.PutClaim(r.ctx, r.worker); err != nil {
			t.Fatal(err)
		}
	}
	slotComes := func(t *testing.T, r release) {
		if _, err := r.st.Pool().Exec(r.ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, rootIssue); err != nil {
			t.Fatal(err)
		}
		if view := idleViewOf(t, r.st, rootIssue); !view.Waiting {
			t.Fatal("the view reads nothing waiting, though the issue now holds its slot and its start is due for a role of the pod")
		}
	}
	boundaryDecides := func(t *testing.T, r release, act ReleaseAct, cause ReleaseCause) {
		decision, err := r.st.IssueReleaseStop(r.ctx, "legion", rootIssue, r.boundary)
		if err != nil || decision.Act != act || decision.Cause != cause {
			t.Fatalf("the boundary = %s for %s, %v; want %s for %s", decision.Act, decision.Cause, err, act, cause)
		}
	}
	teardownDecides := func(t *testing.T, r release, act ReleaseAct, cause ReleaseCause) {
		decision, err := r.st.IssueRelease(r.ctx, "legion",
			IssueReleased{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: r.last}, record.OutOfWorkflow)
		if err != nil || decision.Act != act || decision.Cause != cause {
			t.Fatalf("the teardown = %s for %s, %v; want %s for %s", decision.Act, decision.Cause, err, act, cause)
		}
	}

	t.Run("no slot comes", func(t *testing.T) {
		t.Parallel()
		r := setUp(t)
		boundaryDecides(t, r, ReleaseActs, ReleaseCauseNone)
		stopRan(t, r)
		teardownDecides(t, r, ReleaseActs, ReleaseCauseNone)
	})
	t.Run("the slot comes before the boundary runs", func(t *testing.T) {
		t.Parallel()
		r := setUp(t)
		slotComes(t, r)
		boundaryDecides(t, r, ReleaseCancel, ReleaseCauseOvertaken)
	})
	t.Run("the slot comes after the boundary ran", func(t *testing.T) {
		t.Parallel()
		r := setUp(t)
		boundaryDecides(t, r, ReleaseActs, ReleaseCauseNone)
		stopRan(t, r)
		slotComes(t, r)
		teardownDecides(t, r, ReleaseCancel, ReleaseCauseOvertaken)
	})
}

func TestTheIdleRuleAndTheOutboxAgreeOnAStartWaitingForItsSlot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		needsSlot bool
	}{
		{name: "a start marked to wait for its slot", needsSlot: true},
		{name: "an ordinary start", needsSlot: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			row, err := record.NewOutboxRow(rootIssue, record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: claim.RoleImplementer,
				Generation: 1, Phase: phase.Implementing, Task: "Continue.", NeedsSlot: tc.needsSlot}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			var id int64
			if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
				id, err = record.NewStore().EnqueueID(ctx, tx, row)
				return err
			}); err != nil {
				t.Fatalf("queue the start: %v", err)
			}
			check := func(slot bool) {
				t.Helper()
				var due, waits bool
				if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
					rows, err := record.NewStore().DueRows(ctx, tx, "LEGION", rootIssue, []record.OutboxKind{record.OutboxKindSupervise}, time.Now().Add(time.Minute))
					if err != nil {
						return err
					}
					due = slices.ContainsFunc(rows, func(r record.OutboxRow) bool { return r.ID == id })
					waits, err = record.NewStore().WaitsForItsSlot(ctx, tx, rootIssue)
					return err
				}); err != nil {
					t.Fatalf("read the outbox: %v", err)
				}
				held := tc.needsSlot && !slot
				view := idleViewOf(t, st, rootIssue)
				if due == held || waits != held || view.Waiting == held {
					t.Fatalf("with a slot %t: due %t, waits for its slot %t, the idle view waiting %t; want due %t, waits %t, waiting %t",
						slot, due, waits, view.Waiting, !held, held, !held)
				}
			}

			check(false)
			if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, rootIssue); err != nil {
				t.Fatal(err)
			}
			check(true)
		})
	}
}

func TestASlotWaitIgnoresTheCustomStepTheTaskHasLeft(t *testing.T) {
	t.Parallel()
	const checker, linter = claim.Role("checker"), claim.Role("linter")
	const token claim.Token = "legion-legion-legion-208-linter"
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTreeOnRuns(t, st, linter, rootRun{task: "a", claim: token, open: true})
	records := record.NewStore()
	for _, role := range []claim.Role{checker, linter} {
		inTx(t, st, func(tx pgx.Tx) error {
			row, err := record.NewOutboxRow(rootIssue, record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: role,
				Generation: 1, Phase: phase.Step, PlanTask: "a", Task: "Continue.", NeedsSlot: true}, time.Now())
			if err != nil {
				return err
			}
			if err := records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
			waits, err := records.WaitsForItsSlot(ctx, tx, rootIssue)
			if err != nil {
				return err
			}
			if want := role == linter; waits != want {
				t.Fatalf("after queuing %s at the linter's open run, waits for its slot = %t, want %t", role, waits, want)
			}
			return nil
		})
	}
}

func TestAPendingStepRecordHoldsNoIdlePod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		attempts int
		nextAt   string
	}{
		{name: "due now", nextAt: "now()"},
		{name: "backing off behind a Dispatch that is down", attempts: 6, nextAt: "now() + interval '1 hour'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			if err := st.PutClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"),
				Project: "legion", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect, TreeEpoch: 1,
				Generation: 1, ServingGeneration: 1, State: supervise.StateIdle}); err != nil {
				t.Fatal(err)
			}
			started := time.Now().UTC()
			queueRecord := func() {
				t.Helper()
				row, err := record.NewOutboxRow(rootIssue, record.StepRecord{ID: "0b9e5c2a-7f43-5d1e-9a6b-3c4d5e6f7a8b",
					Task: "default", Step: 2, Kind: "step", Role: "implementer", Type: "implementation",
					Agent: "legion-legion-legion-208-implementer", Generation: 1, StartedAt: &started}, started)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
					values ($1, $2, $3, $4, `+tc.nextAt+`, 'Dispatch is unreachable')`,
					string(row.Kind), rootIssue, row.Payload, tc.attempts); err != nil {
					t.Fatal(err)
				}
			}

			queueRecord()
			if view := idleViewOf(t, st, rootIssue); view.Waiting {
				t.Fatal("the idle view reads a step record as waiting for a role of the pod, which would keep the idle pod standing")
			}
			candidates, err := st.IdlePods(ctx, "legion")
			if err != nil || !slices.Contains(candidates, rootIssue) {
				t.Fatalf("IdlePods = %v, %v; want %s, whose claim is live, a candidate", candidates, err, rootIssue)
			}
			_, boundary, _ := releaseThroughTheStore(t, st, rootIssue)
			queueRecord()
			decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary)
			if err != nil || decision.Act != ReleaseActs {
				t.Fatalf("the boundary with step records queued below and above the release's rows = %s for %s, %v; want %s",
					decision.Act, decision.Cause, err, ReleaseActs)
			}

			if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('supervise', $1, '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now(), '')`,
				rootIssue); err != nil {
				t.Fatal(err)
			}
			if view := idleViewOf(t, st, rootIssue); !view.Waiting {
				t.Fatal("control: the idle view reads nothing waiting, though a start of the pod's tester is queued")
			}
			decision, err = st.IssueReleaseStop(ctx, "legion", rootIssue, boundary)
			if err != nil || decision.Act != ReleaseCancel || decision.Cause != ReleaseCauseOvertaken {
				t.Fatalf("control: the boundary with a start of the tester queued = %s for %s, %v; want %s for %s",
					decision.Act, decision.Cause, err, ReleaseCancel, ReleaseCauseOvertaken)
			}
		})
	}
}

func waitingOnTheSerializer(t *testing.T, st *Store) bool {
	t.Helper()
	var waiting bool
	if err := st.Pool().QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid()
		and `+lockwaittest.WaitingOn("advisory")+`)`).Scan(&waiting); err != nil {
		t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
	}
	return waiting
}

func TestStandsForUnstartedClaim(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	if _, err := st.Pool().Exec(ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, rank, linger_until, last_dispatch_seq) values
		('LEGION-301', 'LEGION-301', 'LEGION', 'an issue in the workflow', 'implementing', 1, 'in_progress', 'A', null, 1),
		('LEGION-302', 'LEGION-302', 'LEGION', 'an issue that left the workflow', 'done', 1, 'done', 'B', null, 1),
		('LEGION-300', 'LEGION-300', 'LEGION', 'a root lingering after its close', 'done', 1, 'done', 'C', now() + interval '1 hour', 1),
		('LEGION-303', 'LEGION-300', 'LEGION', 'a member of the lingering tree', 'implementing', 1, 'in_progress', 'D', null, 1),
		('LEGION-304', 'LEGION-304', 'LEGION', 'a closed issue whose production check is open', 'done', 1, 'done', 'E', null, 1),
		('LEGION-305', 'LEGION-305', 'LEGION', 'a closed issue whose retro after its close is open', 'done', 1, 'done', 'F', null, 1)`); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at)
		values ('LEGION-304', 'LEGION', 'LEGION-304', 'acme/widgets', 304, 'abc', now(), now() + interval '336 hours')`); err != nil {
		t.Fatalf("seed the open production check: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into run_retros
		(issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, ended_at, outcome, ended_by) values
		('LEGION-305', 1, 'LEGION-305', now() - interval '2 hours', now() - interval '1 hour', now() - interval '1 hour', now() + interval '23 hours',
			'legion-legion-legion-305-implementer', null, '', '')`); err != nil {
		t.Fatalf("seed the open retro: %v", err)
	}
	for _, tc := range []struct {
		name   string
		issue  string
		stands bool
	}{
		{name: "an issue in the workflow stands", issue: "LEGION-301", stands: true},
		{name: "an issue that left the workflow does not stand", issue: "LEGION-302", stands: false},
		{name: "a member of a lingering tree does not stand", issue: "LEGION-303", stands: false},
		{name: "a closed issue whose production check is open stands", issue: "LEGION-304", stands: true},
		{name: "a closed issue whose retro after its close is open does not stand", issue: "LEGION-305", stands: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stands bool
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var e error
				stands, e = StandsForUnstartedClaim(ctx, tx, tc.issue, record.OutOfWorkflow)
				return e
			}); err != nil {
				t.Fatalf("read whether %s stands: %v", tc.issue, err)
			}
			if stands != tc.stands {
				t.Fatalf("StandsForUnstartedClaim(%s) = %t, want %t", tc.issue, stands, tc.stands)
			}
		})
	}
}

func TestASlotWaitFollowsTheQueuedTasksOwnRunAndClaim(t *testing.T) {
	t.Parallel()
	const reviewer claim.Token = "legion-legion-legion-208-reviewer-2"
	for _, tc := range []struct {
		name string
		vary string
		want bool
	}{
		{name: "b reviewing beside a implementing", want: true},
		{name: "a legacy start naming no task", vary: "legacy", want: true},
		{name: "the queued claim runs a different task", vary: "task"},
		{name: "another claim of the same role", vary: "claim"},
		{name: "an earlier generation", vary: "generation"},
		{name: "another phase", vary: "phase"},
		{name: "the selected run ended", vary: "ended"},
		{name: "the selected task is held", vary: "held"},
		{name: "the selected task is stopped", vary: "stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, st := context.Background(), migratedStore(t)
			records := record.NewStore()
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				at := time.Now().UTC()
				version := record.PlanVersion{Issue: rootIssue, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-208-architect", GivenAt: at}
				tasks := []record.PlanTask{
					{Issue: rootIssue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build a.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					{Issue: rootIssue, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Review b.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Needs: []string{"a"}, Merges: true},
				}
				steps := []record.PlanStep{
					{Issue: rootIssue, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
					{Issue: rootIssue, Generation: 1, Task: "b", Position: 1, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer-2"},
				}
				if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
					return err
				}
				for _, seed := range []struct {
					task  string
					token claim.Token
				}{{"a", "legion-legion-legion-208-implementer"}, {"b", reviewer}} {
					place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
					if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, rootIssue, 1, seed.task), place,
						record.RunStart{Claim: seed.token, StartedAt: at, Record: func(record.StepRef) record.StepRecord {
							return record.StepRecord{Task: seed.task, Step: 1, Kind: record.PlaceStep, Generation: 1, Agent: string(seed.token), StartedAt: &at}
						}}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			openRunningTree(t, st)
			start := record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: claim.RoleReviewer, Claim: reviewer,
				Generation: 1, Phase: phase.Reviewing, PlanTask: "b", Task: "Review b.", NeedsSlot: true}
			switch tc.vary {
			case "legacy":
				start.PlanTask = ""
			case "task":
				start.PlanTask = "a"
			case "claim":
				start.Claim = ""
			case "generation":
				start.Generation = 0
			case "phase":
				start.Phase = phase.Implementing
			}
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				task := storedTaskID(t, tx, records, rootIssue, 1, "b")
				switch tc.vary {
				case "ended":
					run, found, err := records.LatestRun(ctx, tx, rootIssue, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1})
					if err != nil || !found {
						t.Fatalf("read b's run: %v, found %t", err, found)
					}
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
					if err := records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskDone); err != nil {
						return err
					}
				case "held":
					if err := recordtest.SeedHeldTask(ctx, tx, task, record.HoldEscalated); err != nil {
						return err
					}
				case "stopped":
					if err := records.StopTask(ctx, tx, task, "the owner stopped b"); err != nil {
						return err
					}
				}
				row, err := record.NewOutboxRow(rootIssue, start, time.Now())
				if err != nil {
					return err
				}
				return records.Enqueue(ctx, tx, row)
			}); err != nil {
				t.Fatal(err)
			}
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				issue, err := records.Issue(ctx, tx, rootIssue)
				if err != nil || issue == nil || issue.Phase != phase.Implementing {
					t.Fatalf("premise: the issue is %+v (%v), want its aggregate phase implementing", issue, err)
				}
				waits, err := records.WaitsForItsSlot(ctx, tx, rootIssue)
				if err != nil {
					return err
				}
				owed, err := records.OwedStarts(ctx, tx, "LEGION")
				if err != nil {
					return err
				}
				if len(owed) != 1 || owed[0].Stands != tc.want || waits != tc.want {
					t.Fatalf("the projected owed rows %+v and slot wait %t disagree with b's task/run fence %t", owed, waits, tc.want)
				}
				token, err := start.ClaimOf("legion", rootIssue)
				if err != nil || owed[0].Claim != token || owed[0].WriteMark == 0 {
					t.Fatalf("the owed row %+v projects claim %s (%v), want the payload's claim and its write mark", owed[0], token, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
