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

// The idle view is one read per issue and it reads the four activity columns from the store, not
// from a machine: a report that arrived between a machine's writes is exactly the fact the rule
// turns on, and putClaim never carries it. It also reads the pending delivery's turn marks, the
// claims' states and contracts, the rows queued for a role of the pod, and the issue's place in
// the workflow beside its root's.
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
	// The report arrives the way the route sends it, after the machine's own last write.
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
	// The start waits for a role of the pod; the Dispatch status write reaches no session, so
	// the view would read nothing waiting without it.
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

// The view carries three facts beside the rule's own conditions: the release the daemon last
// declined for the issue, with its last check's moment, the newest start row of its claims at that
// check and the pod it read; each claim's newest turn start, which a decline is ended by
// (pods.IdleDecline.Stands); and whether a hold streak of the pod is running, which is what the
// daemon's pass reads before it ends one. The last is in the view because the pass already takes
// this read, and ending streaks a pod does not have would cost a write transaction per pod per
// tick.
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

// The view gives each claim what the reminder hold asks of a claim that works the open phase
// (record.PhaseOwed): the run and the entry the claim serves, by supervise.Claim.ServingAt's rule
// (pods.IdleClaim.ReadServing), and, through the record's reader the daemon hands the store
// (ReadIdleRecordsWith, record.FillIdleClaims), the entry its role stands on, which the run whose
// start raised it holds (record.RoleEntryRun), whether the row of that run's step records a
// completion, whether a merge forward of the issue's pull request holds the role, and whether that
// pull request is merged while the issue stands in merging. A claim that has served no entry, a
// role with no row and no entry and an issue with no pull request read 0 and false. A claim that
// has retired no run and holds a task of the issue's run and phase that its agent neither read nor
// confirmed reads that task's run and entry, where its claims row records run 0.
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
	if got := idleViewOf(t, st, rootIssue).Claims[0]; got.ServingEntry != 0 || got.RowEntry != 0 || got.RowCompleted ||
		got.MergeForwardHeld || got.MergedInMerging {
		t.Fatalf("claim = %+v, want no entry served, no phases row, no merge forward and no merged pull request", got)
	}

	// The tester left entry 2 behind and a turn confirmed the task of entry 3, which is the entry
	// it serves; its run stands on entry 4 and its row records a completion, and the daemon asked
	// the implementer in testing to merge the base forward onto the head the pull request stands at.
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
			Repo: "acme/widgets", Number: 42, Branch: "legion/" + rootIssue, HeadSHA: "c0de", Failing: []string{},
			MergeForward: &record.MergeForward{Head: "c0de", Base: "main", Phase: phase.Testing, AskedAt: now}})
	}); err != nil {
		t.Fatalf("record the tester's row, its entry and the pull request of %s: %v", rootIssue, err)
	}
	if got := idleViewOf(t, st, rootIssue).Claims[0]; got.ServingEntry != 3 || got.RowEntry != 4 || !got.RowCompleted ||
		!got.MergeForwardHeld || got.MergedInMerging {
		t.Fatalf("claim = %+v, want entry 3 served, its row on entry 4 with its completion, the merge forward holding it and the pull request open", got)
	}

	// The issue moves into merging and its pull request merges: the claim reads the merging
	// finished (record.MergedInMerging), and the ask made in testing does not hold the tester,
	// which works no phase in merging.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := moveIssueTx(ctx, tx, rootIssue, phase.Merging, nil); err != nil {
			return err
		}
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: rootIssue,
			Repo: "acme/widgets", Number: 42, Branch: "legion/" + rootIssue, HeadSHA: "c0de", Failing: []string{},
			MergeForward: &record.MergeForward{Head: "c0de", Base: "main", Phase: phase.Testing, AskedAt: now}})
	}); err != nil {
		t.Fatalf("move %s into merging on its merged pull request: %v", rootIssue, err)
	}
	if got := idleViewOf(t, st, rootIssue).Claims[0]; !got.MergedInMerging || got.MergeForwardHeld {
		t.Fatalf("claim = %+v, want the merging finished by the merged pull request and no merge forward holding it", got)
	}

	// The merger has retired no run, and holds the task of run 1 and merging at entry 2 that its
	// agent neither read nor confirmed, as a send that failed before any turn leaves it.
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

// idleViewOf is the pod's view as the release's own transaction reads it (readIdleView, which
// ReleaseIdleIssue hands to the rule): the store serves no view of its own, because nothing but
// that decision reads one.
func idleViewOf(t *testing.T, st *Store, issue string) pods.IdleView {
	t.Helper()
	ctx := context.Background()
	var view pods.IdleView
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = readIdleView(ctx, tx, "legion", issue, record.OutOfWorkflowStatuses, st.idleRecordsOf())
		return err
	}); err != nil {
		t.Fatalf("read the idle view of %s: %v", issue, err)
	}
	return view
}

// A machine's own claim write never carries the activity report, which is why an idle decision
// reads it from the store: this pins that a PutClaim after a report leaves the four columns
// standing, so a view taken later still sees what the session said.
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
	// The machine, which never read the report, persists its next state.
	c.State = supervise.StateIdle
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	view := idleViewOf(t, st, rootIssue)
	if got := view.Claims[0]; !got.ActivityAt.Equal(reported.At) {
		t.Fatalf("activity_at = %s after the machine's write, want the report's %s", got.ActivityAt, reported.At)
	}
}

// The release's one transaction: the view it decides on, the rows it queues and the mark that
// records it commit together, and the mark's boundary is the first row's id. A decision that
// releases nothing writes nothing, and a second release never starts behind the first.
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

	kept, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, record.OutOfWorkflowStatuses, func(pods.IdleView) (IdleReleaseMark, error) {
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
	marked, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, record.OutOfWorkflowStatuses, func(view pods.IdleView) (IdleReleaseMark, error) {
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
	// The mark names its own rows: the workspace check, the role stop that is its boundary, and the
	// teardown, which is how a row of this release is told from a row of one that is over.
	if first != ids[0] || boundary != ids[1] || last != ids[2] || generation != 1 || role != "implementer" {
		t.Fatalf("mark = rows %d..%d boundary %d, generation %d, role %s; want the rows %v", first, last, boundary, generation, role, ids)
	}

	// A second release never starts behind the first: the decision is asked, sees the mark, and
	// nothing more is written.
	again, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, record.OutOfWorkflowStatuses, func(view pods.IdleView) (IdleReleaseMark, error) {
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

// The idle release queues no row keyed by another project's issue (insertOutboxRow,
// claim.KeyOfProject): an operator's spawn of that issue runs under this project's token, so its
// pod is one the release reads, but a row keyed by the issue is run only by the other project's
// daemon, against that daemon's own claims. A release whose rows are keyed so is refused whole
// (claim.ErrKeyOfAnotherProject), with neither a row nor its mark written. The same release of this
// project's own issue is marked.
func TestTheIdleReleaseQueuesNoRowOfAnotherProjectsIssue(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	const theirs = "OTHERPROJECT-9"
	marked, err := st.ReleaseIdleIssue(ctx, "legion", theirs, record.OutOfWorkflowStatuses, func(pods.IdleView) (IdleReleaseMark, error) {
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

// The release of a pod no role can use (workflow.UnownedPodRelease) suspends no role and reads
// no workspace, so its mark names no role and records the rule that wrote it instead: every row of
// that release, and the cancel that ends it, read the kind to know what the release did. A mark
// that names no role and is not that release is the rule's own fault, and is refused before
// anything is written.
func TestAReleaseThatSuspendsNoRoleMarksItsKindAndNamesNoRole(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	teardown := IdleReleaseRow{Kind: "issue_release",
		Payload:  []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1}`),
		Boundary: true}

	refused, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, record.OutOfWorkflowStatuses, func(view pods.IdleView) (IdleReleaseMark, error) {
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

	marked, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, record.OutOfWorkflowStatuses, func(view pods.IdleView) (IdleReleaseMark, error) {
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

	// Every row of the release reads the kind back out of the mark, whatever the fences then
	// decide for the row itself.
	decision, err := st.IssueRelease(ctx, "legion",
		IssueReleased{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: last},
		record.OutOfWorkflowStatuses)
	if err != nil || !decision.SuspendsNoRole {
		t.Fatalf("the teardown's decision = %+v, %v; want it to carry the release that suspends no role", decision, err)
	}

	cancelled, err := st.CancelIssueRelease(ctx, "legion", rootIssue, resumeRow, record.OutOfWorkflow, ReleaseCancelPause{At: time.Now()})
	if err != nil || !cancelled.SuspendsNoRole || len(cancelled.Resumed) != 0 {
		t.Fatalf("the cancel = %+v, %v; want no role resumed and the release named as the one that suspends none",
			cancelled, err)
	}
}

// IdlePods is the tick's candidate list: every issue of the project with a live claim, and no
// issue whose roles have all stopped — there is no role there to read the workspace through and
// no claim to suspend.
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

// UnownedPods is the other candidate list: the issues whose claims have all stopped and whose
// pod no role can take a turn in, which is what the second release rule acts on. The claim
// states alone are not the answer — every issue of the deployment whose roles ever stopped
// would be one, and each candidate costs a transaction that takes the daemon's global fact
// serializer — so the workflow filter is read here beside them: the member of a lingering tree,
// the issue whose own phase is done and the one closed long ago all hold claims that have
// stopped and are no candidates, and the pod with a live claim is the idle rule's. The one
// exception to the filter is a pod a retro after a close holds: a closed child whose retro after
// its close is open, and its lingering tree's root, whose architect that retro's finding wakes,
// are candidates; so is a lingering root whose own retro after its close ended a minute ago, since
// the wake of a finding that retro published stands for the hour Envoy keeps the message
// (pods.RetroWakeWindow); and a closed issue whose retro after its close ended over that hour ago
// is not. An open production check is the other exception, only where the gate counts it: an issue
// verifying, closed, or out of the workflow by its status at a phase short of done (moved to
// backlog in the middle of a run), with its check open, is a candidate even under a linger, and a
// member of a lingering tree that runs again while its earlier run's check stays open is not,
// since the gate (pods.InWorkflowNotLingering) would hold it as unowned_tree_not_live on every pass.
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
		// Each issue stands at its phase as its walk leaves it there (putRunIssue).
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

// A cancel and a park of the same issue in flight together cannot end with a resume standing
// above the close. The park is the act production runs: one fact transaction that takes the
// issue out of the workflow and queues the close's own row together, under the shared
// serializer. The cancel reads the issue's standing and takes its resume's id from the same
// outbox sequence, so with no lock of its own it can read the status from before that
// transaction and still insert above the row it queued. The resume then supersedes the close:
// the close's suspension finishes without acting, the issue's Sandbox is never deleted, and the
// roles of a parked issue run on in it with their launcher tokens and `gh` credentials.
//
// The interleaving is driven, not hoped for: the park holds its transaction open with its row
// already queued while the cancel runs, which is the whole window. Without
// the project barrier at the head of the cancel's transaction the cancel runs straight
// through it — nothing it reads or writes meets a row the park holds — and the close stops
// acting; with it the cancel waits for the park's commit and reads the issue as one that left.
// Both outcomes are read here rather than only the wait, so the failure the lock prevents is
// reported as the end state it leaves.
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
	// The park stands the root at done with its tree lingering (moveIssueTx, which ends its runs), in
	// the park's own transaction.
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

	// The consequence itself: the close's own suspension acts, which is what deletes the issue's
	// Sandbox and takes the pod's role Secrets with it.
	act, err := st.IssueSuspension(ctx, "legion",
		IssueClose{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: closeRow},
		record.OutOfWorkflow)
	if err != nil || !act {
		t.Fatalf("the close after the race = %t, %v; want it to act", act, err)
	}
}

// A paused cancel whose ReleaseCancelPause carries a backstop and lacks a rule of who gets it, the
// workflow's open steps' workers (OpenWorkers) or whether such a worker gets one (GetsBackstop), is
// refused with an error that names each rule it lacks, before it reads or writes anything
// (checkBackstopRules): the release stays marked, and no stop, pod hold, backstop, decline or start
// is recorded. Where the cancel skipped the backstop in silence instead, it armed none for a worker
// that gets one (dispatch://INFRA-2746 R1). A workspace check's decline is a cancel
// (DeclineIssueRelease), and it is refused the same way. The control is the same cancel, and the
// same decline, with both rules: each records the implementer stopped by the pause, holds the pod
// and arms the implementer's backstop.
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

			// The control: the same act with both rules records the implementer stopped by the
			// pause, holds the pod and arms the implementer's backstop an hour after the cancel.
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

// The idle rule holds an issue's pod for every row of the role-message lane: each of those rows
// speaks to a role of that pod, and a release stops the role that the row was written for. The
// lane's own list is record.LaneKinds(record.LaneRoleMessage) and idleWaitingKinds writes its
// kinds out as the strings the SQL compares, so nothing but this test holds the two together: a
// kind added to the lane and left out of the idle list lets the daemon release the pod out from
// under a row nobody has read yet.
func TestEveryRoleMessageKindWaitsForARoleOfThePod(t *testing.T) {
	t.Parallel()
	for _, kind := range record.LaneKinds(record.LaneRoleMessage) {
		if !slices.Contains(idleWaitingKinds, string(kind)) {
			t.Errorf("the role-message kind %q stands in no idleWaitingKinds %v: a release would stop the role before it reads the row", kind, idleWaitingKinds)
		}
	}
}

// A start queued for news of the approved design alone (record.SuperviseRequest.News) holds no
// pod and cancels no release (idleWaitingRow). It reaches only a claim already given its phase,
// and a claim an idle release suspended is one: the start resumes it, so the role comes back with
// its news. It can also wait for a long time: a merger's waits for the whole time its tree's design
// gate stays closed. So a pod whose only queued row for a role is such a start reads nothing
// waiting, and such a start queued after the release was marked does not cancel it at its
// boundary. A start that carries a task of the phase still does both.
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
	decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary, record.OutOfWorkflowStatuses)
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
	if decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary, record.OutOfWorkflowStatuses); err != nil || decision.Act != ReleaseCancel {
		t.Fatalf("the boundary = %s (%v) with a start carrying a task queued after the mark, want %s", decision.Act, err, ReleaseCancel)
	}
}

// keptRoleMessageRow is one row the daemon publishes with keep to a role of rootIssue and no source
// session (keptRoleMessageRows).
type keptRoleMessageRow struct {
	kind string
	role claim.Role
	// carries is the agent whose claim of rootIssue the row carries and is for, whatever the run
	// its role works and its role's own claim say (record.CapPrompt.Claim, the daemon's capPrompt),
	// and "" for a row whose claim is its role's worker, the claim of the open run it works.
	carries claim.Agent
	payload record.OutboxPayload
}

// claimOf is project's claim of rootIssue that the row is for while its role works no open run:
// the claim it carries, else its role's own claim.
func (m keptRoleMessageRow) claimOf(project string) claim.Token {
	agent := claim.Agent(m.role)
	if m.carries != "" {
		agent = m.carries
	}
	return claim.Token("legion-" + project + "-legion-208-" + string(agent))
}

// keptRoleMessageRows are the three kinds of row the daemon publishes with keep to a role and no
// source session, each to a role of rootIssue: a hook prompt to the implementer, a phase-ended
// message to the tester, and the review round cap's prompt to the implementer, which carries the
// planner's claim, the worker on the implementer's step when the cap was reached (workflow's
// capAgents).
var keptRoleMessageRows = []keptRoleMessageRow{
	{kind: "a hook prompt", role: claim.RoleImplementer, payload: record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer,
		From: "reviewing", To: "implementing", Count: 1, Counts: map[string]int{"reviewing-implementing": 1}, Prompt: "Read the review."}},
	{kind: "a phase-ended message", role: claim.RoleTester, payload: record.PhaseEnded{Role: claim.RoleTester, From: "testing",
		To: "awaiting_children", Reason: "the admission pass stopped the tester's testing phase"}},
	{kind: "the review round cap's prompt", role: claim.RoleImplementer, carries: claim.Agent(claim.RolePlanner),
		payload: record.CapPrompt{Role: claim.RoleImplementer, Claim: "legion-legion-legion-208-planner", Body: "Agree on one list."}},
}

// queueWaitingKeptRow queues payload's row on rootIssue as a row that has waited three attempts for
// a session to hold its role (the daemon's publishKeptToRole).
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

// A kept role message's row waits for a session to hold its role until its hour ends (the daemon's
// publishKeptToRole), and it holds the issue's pod for that wait, and cancels a release at its
// boundary, only while the claim it is for is one this pod answers: one that runs or is starting,
// or one an idle release suspended, which the row's own first attempt wakes. With no open run of
// its role, that claim is the role's own for a hook prompt and a phase-ended message, and
// for the review round cap's prompt the claim the row carries, the planner's, which works the
// implementer's step here (keptRoleMessageRows). A claim that is missing, or that failed, was
// retired or was suspended for another cause, comes back only by a start or a resume, the
// operator's or the controller's, and either brings a pod of its own, so such a row holds no pod
// and cancels no release (idleWaitingRow). The rows are each other's control: a term that let
// every such row go would fail the rows that hold, and the predicate before the term, which held
// the pod for every such row, fails the rest. The cap's prompt's rows are the control of the claim
// it carries: a predicate that read that row's claim from its role, as it reads a hook prompt's,
// finds no claim under the implementer's own token (`legion-legion-legion-208-implementer`), holds
// the pod in none of them, and fails the two that hold.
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
				decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary, record.OutOfWorkflowStatuses)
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

// rootRun is one run of a step of a task of rootIssue's plan: the task, the position of the step,
// the task's first where it names none, the claim that runs it and whether it is open, or ended.
type rootRun struct {
	task     string
	position int
	claim    claim.Token
	open     bool
}

// place is the place of the step r is a run of.
func (r rootRun) place() record.TaskPlace {
	return record.TaskPlace{Kind: record.PlaceStep, Position: max(r.position, 1)}
}

// seedRootRuns gives rootIssue, at generation 1, a plan of a task for each of runs, each running
// at the step of its run, which role works, as it works each step before it, and starts each run
// as the daemon's start writes it, ending each that is not open: so a run names the claim of the
// step role works (record's runRoleSQL). It is written before the root's seed (openRunningTreeOnRuns),
// which places the root in this plan and opens no run of its own there, as an owner's plan is taken
// only before the issue's work.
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

// openRunningTreeOnRuns is openRunningTree over the plan and the runs seedRootRuns writes first:
// the root stands at the phase role's step runs as (plan.RunsAs), in that plan (openRunningTreeAt).
func openRunningTreeOnRuns(t *testing.T, st *Store, role claim.Role, runs ...rootRun) {
	t.Helper()
	seedRootRuns(t, st, role, runs...)
	openRunningTreeAt(t, st, plan.RunsAs(string(role)))
}

// A hook prompt or a phase-ended message that names no claim is for its role's own claim, whose
// token is the role's own (claim.NewToken), whatever role that claim is on now: a writer names the
// claim wherever it is not that token (record.HookPrompt.Claim, record.PhaseEnded.Claim), and the
// daemon's executor delivers a row that names none to that token (record.ClaimOrOwn). Two claims
// can hold one role - a keyed agent on a step of that role beside the role's own claim from an
// earlier version of the plan - and a claim takes the role of each step its agent runs. So the row
// holds the pod, and cancels a release at its boundary, only while its role's own claim is one
// this pod answers (heldMessageForNoClaimThisPodAnswers), whichever other claim holds its role or
// runs its step.
//
// The cases are each other's control. The first, the second and the fourth plant the role's own
// claim failed beside an idle claim of a keyed agent on its role: with no run of the keyed agent,
// the root standing on the task default, whose implementer's step runs on the implementer's own
// claim (openRunningTree), so a tester's row finds no run of its role's step and an implementer's
// row finds the run of the role's own claim; with the keyed agent's run of the role's step ended;
// and with that run open. The third plants the role's own claim idle on a reviewer's step beside
// the keyed agent's failed claim on the role, and the fifth the role's own claim idle beside the
// keyed agent's failed claim, whose run of the role's step is open. A predicate that matched any
// claim on the row's role holds the pod in the first, the second and the fourth, and holds nothing
// in the third. A predicate that read the claim of the step's open run for a row naming none fails
// the last two, whose open run is the keyed agent's.
//
// The review round cap's prompt is for the claim it carries, whatever the run its role works and
// its role's own claim say (record.CapPrompt.Claim, the daemon's capPrompt). Its keyed agent is the
// planner, the worker the prompt was written for on the implementer's step, so its row holds the
// pod, and cancels a release, exactly while the planner's claim is idle: in the first, the second
// and the fourth case. A predicate that read the row's claim from its role fails the first two,
// where the role's own failed claim decides, the first on the task default, where the open run of
// the implementer's step is that claim's own, and the second where the keyed agent's run of it
// ended; and it fails the third, where the role's own claim is idle.
func TestAKeptRowIsDecidedByTheOneClaimItIsFor(t *testing.T) {
	t.Parallel()
	for _, message := range keptRoleMessageRows {
		own := claim.Token("legion-legion-legion-208-" + string(message.role))
		keyed := claim.Token("legion-legion-legion-208-" + string(message.role) + "-2")
		if message.carries != "" {
			keyed = message.claimOf("legion")
		}
		for _, tc := range []struct {
			name     string
			ownRole  claim.Role
			ownState supervise.ClaimState
			keyed    supervise.ClaimState
			// ran is whether the keyed agent ran the role's step, and open whether that run is
			// open. Without ran the keyed agent has no run, and the root stands on the task
			// default, where the implementer's own claim runs its step (openRunningTree).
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
				// The keyed agent's run, where it ran, is of a plan written before the root's seed
				// (openRunningTreeOnRuns); the root of every other case stands on the task default.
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

				// holds is the case's answer for a row whose claim is its role's worker, and for a
				// row that carries its claim whether that claim, the keyed agent's, is idle.
				holds := tc.holds
				if message.carries != "" {
					holds = tc.keyed == supervise.StateIdle
				}
				if view := idleViewOf(t, st, rootIssue); view.Waiting != holds {
					t.Fatalf("the view reads a row waiting for a role of the pod = %t, with %s to a %s where %s, want %t", view.Waiting, message.kind, message.role, tc.name, holds)
				}
				_, boundary, _ := releaseThroughTheStore(t, st, rootIssue)
				decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary, record.OutOfWorkflowStatuses)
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

// All open runs remain visible through their actual claims, even when a role works two tasks.
// The store's batched run order stays task-first; the idle view never collapses it to one worker.
func TestTheIdleViewKeepsEveryClaimsOpenRun(t *testing.T) {
	t.Parallel()
	own := claim.Token("legion-legion-legion-208-implementer")
	keyed := claim.Token("legion-legion-legion-208-implementer-2")
	for _, tc := range []struct {
		name string
		runs []rootRun
		// carried is the first claim in the store's batched open-run order, empty for none.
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

// A hook prompt or a phase-ended message that names its claim (record.HookPrompt.Claim,
// record.PhaseEnded.Claim) is for that claim, which the daemon delivers it to, not the claim that
// works the step of its role when the idle rule reads it. Here the implementer's open run of its
// step is the run of one numbered agent's claim, `…-implementer-2`, and the row names another's,
// `…-implementer-3`, the worker of the round the move opened or of the phase the move ended; the
// two stand in opposite states. The row holds the pod, and cancels a release at its boundary, only
// while the claim it names is one this pod answers (heldMessageForNoClaimThisPodAnswers). The cases
// are each other's control: the first plants the claim the row names failed beside the step's
// worker idle, and the second the claim it names idle beside the step's worker failed, so a
// predicate that read the step's worker decides both the other way.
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
				decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary, record.OutOfWorkflowStatuses)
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

// A hook prompt or a phase-ended message on an issue of this project is for a claim of this
// project. Another project's operator spawn can make a claim of the issue under that project's
// token, `legion-acme-legion-208-<role>`, which this pod does not answer. So with ACME's claim of
// the row's role idle, the row holds the pod, and cancels a release at its boundary, only while
// the role's own claim is one this pod answers (heldMessageForNoClaimThisPodAnswers). The cases
// are each other's control: the first plants the role's own claim failed and the second no claim
// of its own, each beside ACME's idle claim of the role, and the third the role's own claim idle,
// so a predicate that read a claim of any project on the issue holds the pod in the first two, and
// one that let every such row go fails the third.
// For the review round cap's prompt each case's claim is the one the row carries, the planner's,
// in the role's own claim's place. ACME's claim of the planner, `legion-acme-legion-208-planner`,
// is another token than the one the row carries, so no predicate that reads the carried claim
// matches it, with the project's term or without it: the cap's prompt's rows are the control of
// the carried claim alone. A predicate that read that row's claim from its role finds no claim
// under the implementer's own token and fails the third case.
func TestAKeptRowIsHeldByNoClaimOfAnotherProjectOnItsIssue(t *testing.T) {
	t.Parallel()
	for _, message := range keptRoleMessageRows {
		for _, tc := range []struct {
			name string
			// own is the state of the role's own claim, "" for a role with no claim of its own.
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
				decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary, record.OutOfWorkflowStatuses)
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

// The idle rule's two exemptions meet on one role: a tester owed a start of its phase that waits for
// its issue's admission slot (slotWaitingStart), and a phase-ended message to that tester waiting
// for a session to hold its role (heldMessageForNoClaimThisPodAnswers). Each term decides its own
// row. The start holds no pod while no slot stands, whatever the claim, and the phase-ended row
// holds the pod while the tester's claim is one this pod answers. So with the claim an idle release
// suspended, the pod is held, by the phase-ended row alone; with the claim the daemon suspended,
// nothing holds it. Once the slot comes, the start holds the pod too. Each row is the other's
// control: a predicate that let the slot term exempt the phase-ended row would fail the first, and
// one that let the claim term hold the start would fail the second.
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

// A worker start that waits for its issue's admission slot (record.SuperviseRequest.NeedsSlot)
// holds no pod and cancels no release while no slot of its issue stands (idleWaitingRow). The
// outbox holds such a start back until then (record's outboxInOrder), and an issue whose work came
// back waits in the admission line for as long as its blocker stays open or the line is ahead of
// it: hours, and for a blocked issue days. A pod held for it would stand idle all that time. Once
// the slot comes the start runs, and it wakes the worker a release suspended as any start does. So
// with the slot given, the same row holds the pod and cancels a release as any start that carries
// a task does: at the boundary when the slot comes before it, and at the teardown when it comes
// after the boundary ran, since a start left out there that has come due since is the pod about
// to be used again.
func TestAStartWaitingForItsSlotHoldsNoPodUntilTheSlotComes(t *testing.T) {
	t.Parallel()
	type release struct {
		st                    *Store
		ctx                   context.Context
		worker                supervise.Claim
		first, boundary, last int64
	}
	// setUp is an issue whose one live role is its implementer, idle in the pod, owed a start of
	// its phase that waits for the issue's admission slot, and the release of that pod marked.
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
	// stopRan is the release's check and its role stop having run: the lane finished both rows,
	// and the stop suspended the worker as released.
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
		decision, err := r.st.IssueReleaseStop(r.ctx, "legion", rootIssue, r.boundary, record.OutOfWorkflowStatuses)
		if err != nil || decision.Act != act || decision.Cause != cause {
			t.Fatalf("the boundary = %s for %s, %v; want %s for %s", decision.Act, decision.Cause, err, act, cause)
		}
	}
	teardownDecides := func(t *testing.T, r release, act ReleaseAct, cause ReleaseCause) {
		decision, err := r.st.IssueRelease(r.ctx, "legion",
			IssueReleased{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: r.last}, record.OutOfWorkflowStatuses)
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

// The store's rule for a start that waits for its admission slot (slotWaitingStart, read by the
// idle view) repeats record's outboxInOrder, which holds such a start back until the slot comes,
// and which record's WaitsForItsSlot reads. For a current start marked to wait: without a slot the
// outbox lists no due start, the idle view reads nothing waiting, and the issue waits for its
// slot. With a slot the start is due, the idle view reads it as waiting, and the issue no longer
// waits. An ordinary start holds the pod and makes no slot wait, whether a slot stands or not.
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

// A re-admission's real taskless accepting-role resume cannot carry needsSlot, whose shape
// requires a task. Its permit wait must nevertheless agree across listing, claiming, held-row,
// idle and backstop readers. Invalidated rows remain drainable by the existing executor fences.
func TestATasklessAcceptingResumeWaitsOnlyForItsCurrentFirstAdmission(t *testing.T) {
	t.Parallel()
	type testCase struct {
		name                string
		edit                func(*record.SuperviseRequest)
		sql                 string
		wait                bool
		member              bool
		status              string
		rootStatus          string
		customOutOfWorkflow []string
		customWait          bool
	}
	cases := []testCase{
		{name: "current unpermitted run", wait: true},
		{name: "current unpermitted member run", member: true, wait: true},
		{name: "custom list excludes the member's status", member: true, status: "todo", wait: true,
			customOutOfWorkflow: []string{"todo"}},
		{name: "custom list excludes the root's status", member: true, rootStatus: "todo", wait: true,
			customOutOfWorkflow: []string{"todo"}},
		{name: "custom list leaves the member's canonical outside status in workflow", member: true, status: "triage",
			customOutOfWorkflow: []string{"todo"}, customWait: true},
		{name: "custom list leaves the root's canonical outside status in workflow", member: true, rootStatus: "triage",
			customOutOfWorkflow: []string{"todo"}, customWait: true},
		{name: "an old permit is not current permission", sql: `update issues set run_permit_generation = 1,
			run_permit_granted_at = now(), run_permit_source = 'admission' where key = $1`, wait: true},
		{name: "an old slot is not current permission", sql: `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, wait: true},
		{name: "root architect start with no phase", edit: func(r *record.SuperviseRequest) { r.Role, r.Phase = claim.RoleArchitect, "" }},
		{name: "no current re-admission", sql: `update issues set readmitted_generation = 0 where key = $1`},
		{name: "stale member generation", edit: func(r *record.SuperviseRequest) { r.Generation = 1 }},
		{name: "stale tree re-admission", edit: func(r *record.SuperviseRequest) { r.Readmission.Seq = 6 }},
		{name: "unrelated taskless start", edit: func(r *record.SuperviseRequest) { r.Readmission = nil }},
		{name: "moved phase", sql: `update issues set phase = 'implementing' where key = $1`},
		{name: "closed issue", sql: `update issues set status = 'done' where key = $1`},
		{name: "unreturned tree", sql: `update issues set members_owed = true where key = $1`},
		// The issue rows still name the current run; only the tree's independent lifetime ended
		// or was never the workflow's. Each such row stays drainable by the executor's fences.
		{name: "cleanup-reserved lifecycle", sql: `update tree_lifecycles set cleanup_started = true where tree = $1`},
		{name: "cleanup-confirmed lifecycle", sql: `update tree_lifecycles set cleanup_started = true,
			cleanup_confirmed_at = now() where tree = $1`},
		{name: "operator-owned lifecycle", sql: `update tree_lifecycles set authority = 'operator' where tree = $1`},
		{name: "absent lifecycle", sql: `delete from tree_lifecycles where tree = $1`},
	}
	for _, status := range record.OutOfWorkflowStatuses {
		cases = append(cases,
			testCase{name: "member outside workflow at " + status, member: true, status: status},
			testCase{name: "root outside workflow at " + status, member: true, rootStatus: status})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := t.Context()
			openRunningTree(t, st)
			if _, err := st.Pool().Exec(ctx, `update issues set phase = 'accepting', status = 'needs_review',
				generation = 2, tree_generation = 2, readmitted_generation = 2, readmitted_seq = 7,
				members_owed = false where key = $1`, rootIssue); err != nil {
				t.Fatal(err)
			}
			issue := rootIssue
			if tc.member {
				issue = childIssue
				if _, err := st.Pool().Exec(ctx, `insert into issues
					(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
					values ($1, $2, 'LEGION', 'member', 'accepting', 2, 'needs_review', 'B', 1)`,
					issue, rootIssue); err != nil {
					t.Fatal(err)
				}
			}
			if tc.status != "" {
				if _, err := st.Pool().Exec(ctx, `update issues set status = $2 where key = $1`, issue, tc.status); err != nil {
					t.Fatal(err)
				}
			}
			if tc.rootStatus != "" {
				if _, err := st.Pool().Exec(ctx, `update issues set status = $2 where key = $1`, rootIssue, tc.rootStatus); err != nil {
					t.Fatal(err)
				}
			}
			request := record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: claim.RoleImplementer,
				Generation: 2, Phase: phase.Accepting, Readmission: &record.Readmission{Issue: rootIssue, Seq: 7}}
			if tc.edit != nil {
				tc.edit(&request)
			}
			row, err := record.NewOutboxRow(issue, request, time.Now())
			if err != nil {
				t.Fatalf("the existing taskless resume shape was refused: %v", err)
			}
			if tc.sql != "" {
				if _, err := st.Pool().Exec(ctx, tc.sql, rootIssue); err != nil {
					t.Fatal(err)
				}
			}
			records := record.NewStore()
			var id int64
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				id, err = records.EnqueueID(ctx, tx, row)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			check := func(wait bool) {
				t.Helper()
				if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					due, err := records.DueRows(ctx, tx, "LEGION", issue, []record.OutboxKind{record.OutboxKindSupervise}, time.Now().Add(time.Minute))
					if err != nil {
						return err
					}
					held, err := records.HeldRows(ctx, tx, "LEGION", issue, time.Now().Add(time.Minute))
					if err != nil {
						return err
					}
					waits, err := records.WaitsForItsSlot(ctx, tx, issue)
					if err != nil {
						return err
					}
					owed, err := records.OwedStarts(ctx, tx, "LEGION")
					if err != nil {
						return err
					}
					isDue := slices.ContainsFunc(due, func(row record.OutboxRow) bool { return row.ID == id })
					isHeld := slices.ContainsFunc(held, func(row record.HeldRow) bool { return row.ID == id })
					isOwed := slices.ContainsFunc(owed, func(row record.OwedStart) bool { return row.ID == id && row.FirstAdmission })
					if isDue == wait || isHeld || waits != wait || isOwed != wait {
						t.Fatalf("due %t, held behind a running row %t, backstop wait %t, owed %t; want admission wait %t and no running-row hold", isDue, isHeld, waits, isOwed, wait)
					}
					if wait {
						if _, taken, err := records.ClaimRow(ctx, tx, id, time.Now().Add(time.Minute), time.Minute); err != nil || taken {
							t.Fatalf("claim before first admission = %t, %v, want no lease", taken, err)
						}
						var attempts int
						var lease string
						if err := tx.QueryRow(ctx, `select attempts, lease_token from outbox where id = $1`, id).Scan(&attempts, &lease); err != nil {
							return err
						}
						if attempts != 0 || lease != "" {
							t.Fatalf("unadmitted resume spent attempts %d or lease %q", attempts, lease)
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if view := idleViewOf(t, st, issue); view.Waiting == wait {
					t.Fatalf("idle waiting = %t, want %t", view.Waiting, !wait)
				}
			}
			// The idle reader takes the list of outside statuses as its caller binds it, so a
			// custom list moves the shared predicate there; the backstop's reader binds the
			// canonical list (record.OutOfWorkflowStatuses) and is checked by check below.
			if tc.customOutOfWorkflow != nil {
				if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					view, err := readIdleView(ctx, tx, "legion", issue, tc.customOutOfWorkflow, st.idleRecordsOf())
					if err != nil {
						return err
					}
					if view.Waiting == tc.customWait {
						t.Fatalf("with custom outside statuses %v: idle waiting %t; want admission wait %t",
							tc.customOutOfWorkflow, view.Waiting, tc.customWait)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			check(tc.wait)
			if !tc.wait {
				return
			}
			// This is the same atomic grant admission makes. It must release the original
			// resumes, not replace them or infer a grant from their phase or an old row.
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return records.PutSlot(ctx, tx, record.Slot{Issue: issue, Index: 0, AdmittedAt: time.Now()})
			}); err != nil {
				t.Fatal(err)
			}
			check(false)
		})
	}
}

// A queued start of an earlier custom step must not silence a backstop merely because its phase
// still reads step. Only the claim of the task's current open run can make the issue wait.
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

// A step record is history: its row reaches no session of the pod, so a record Dispatch has not
// taken yet, due now or backing off for an hour behind a Dispatch that is down, keeps no idle pod
// standing and cancels no release at its boundary, whether it was queued before the release's rows
// or after them. A start of a role of the pod queued beside it does both, which shows the reads
// see the queue at all.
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
			decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary, record.OutOfWorkflowStatuses)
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
			decision, err = st.IssueReleaseStop(ctx, "legion", rootIssue, boundary, record.OutOfWorkflowStatuses)
			if err != nil || decision.Act != ReleaseCancel || decision.Cause != ReleaseCauseOvertaken {
				t.Fatalf("control: the boundary with a start of the tester queued = %s for %s, %v; want %s for %s",
					decision.Act, decision.Cause, err, ReleaseCancel, ReleaseCauseOvertaken)
			}
		})
	}
}

// waitingOnTheSerializer is whether a backend of this test's database other than the reader waits
// on an advisory lock: the project barrier (treelock) is the only one the store
// takes by that name outside a migration, so a waiter here is a transaction held at its head. The
// wait is read from pg_locks (lockwaittest.WaitingOn, whose package comment says why not from the
// wait event).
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

// StandsForUnstartedClaim is whether an issue still asks a claim no start has run against to stand,
// so the outbox's start retires it where it no longer does (internal/daemon's
// retireUnstartedOfLeftIssue). An issue in the workflow stands, and its own root's; one that left
// it, and a member of a tree that lingers, do not. An open production check keeps its issue
// standing, so a look's unstarted tester claim is not retired by another start. A retro after the
// close is not counted: a workflow claim of a closed issue a retro holds is retired, since the
// retro's own start, not a workflow start, runs after the close.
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

// A queued start waits for its selected task's open run, not the issue's aggregate phase.
// The same projected fence must drive admission's owed-row repair and the backstop's slot wait.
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
					if err := records.HoldTask(ctx, tx, task, record.HoldEscalated); err != nil {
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
