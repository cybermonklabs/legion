package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	if _, err := st.PutClaim(ctx, c); err != nil {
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
	if !view.IsRoot() || view.Root.Phase == phase.AwaitingPerson || view.Root.LingerUntil != nil {
		t.Fatalf("root = %+v, want the running root", view.Root)
	}
	if len(view.Claims) != 1 {
		t.Fatalf("claims = %+v, want the one claim", view.Claims)
	}
	got := view.Claims[0]
	if got.Role != claim.RoleImplementer || got.State != supervise.StateIdle {
		t.Fatalf("claim = %+v, want the stored implementer", got)
	}
	if !got.Live() {
		t.Fatalf("claim %+v reads as not live", got)
	}
	if !got.ActivityAt.Equal(reported.At) || !got.ActivityBackground ||
		len(got.ActivityKinds) != 2 || got.ActivityKinds[0] != "async-job" || got.ActivityKinds[1] != "subagent" {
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
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: "legion-legion-legion-208-architect", Project: "legion", Tree: rootIssue,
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
		Reason: pods.DeclineUnpushedWork, Head: "abc", Commits: 1, PodUID: "pod-a"}); err != nil || !declined.Declined {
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

func idleViewOf(t *testing.T, st *Store, issue string) pods.IdleView {
	t.Helper()
	ctx := context.Background()
	var view pods.IdleView
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = readIdleView(ctx, tx, "legion", issue)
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
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	reported := claim.SessionActivity{At: time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)}
	if _, err := st.PutClaimActivity(ctx, token, c.Generation, reported); err != nil {
		t.Fatal(err)
	}
	c.State = supervise.StateIdle
	if _, err := st.PutClaim(ctx, c); err != nil {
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
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateQueued}); err != nil {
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

	teardown := IdleReleaseRow{Kind: "issue_release", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1}`), Boundary: true}
	var seen pods.IdleView
	marked, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, func(view pods.IdleView) (IdleReleaseMark, error) {
		seen = view
		return IdleReleaseMark{Generation: view.Generation, Rows: []IdleReleaseRow{
			{Kind: "issue_bundle", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1,"launcher":true}`)},
			teardown,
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
	if len(kinds) != 2 || kinds[0] != "issue_bundle" || kinds[1] != "issue_release" || ids[1] <= ids[0] {
		t.Fatalf("queued rows = %v (%v), want the workspace check, then the teardown", kinds, ids)
	}
	var first, boundary, last, generation int64
	var role, kind string
	if err := st.Pool().QueryRow(ctx, `select first_row, boundary_row, last_row, generation, role, kind from issue_releases
		where project='legion' and issue=$1`, rootIssue).Scan(&first, &boundary, &last, &generation, &role, &kind); err != nil {
		t.Fatal(err)
	}
	if first != ids[0] || boundary != ids[1] || last != ids[1] || generation != 1 || role != "" || kind != "unowned" {
		t.Fatalf("mark = rows %d..%d boundary %d, generation %d, role %q, kind %q; want the rows %v, no role and the unowned kind",
			first, last, boundary, generation, role, kind, ids)
	}

	again, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, func(view pods.IdleView) (IdleReleaseMark, error) {
		if !view.Releasing {
			t.Error("the second decision was handed a view that does not report the release in progress")
		}
		return IdleReleaseMark{Generation: 1, Rows: []IdleReleaseRow{teardown}}, nil
	}, nil)
	if err != nil || again {
		t.Fatalf("a second release = %t, %v; want none", again, err)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1`, rootIssue).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("outbox rows = %d, want the first release's two alone", rows)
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
		return IdleReleaseMark{Generation: 1, Rows: []IdleReleaseRow{
			{Kind: "issue_bundle", Payload: []byte(`{"tree":"OTHERPROJECT-9","generation":1,"treeGeneration":1,"role":"architect"}`)},
			{Kind: "issue_release", Payload: []byte(`{"tree":"OTHERPROJECT-9","generation":1,"treeGeneration":1}`), Boundary: true},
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

	marked, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, func(view pods.IdleView) (IdleReleaseMark, error) {
		return IdleReleaseMark{Generation: view.Generation, Rows: []IdleReleaseRow{teardown}}, nil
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
	if err != nil || decision.Act != ReleaseActs {
		t.Fatalf("the teardown's decision = %+v, %v; want the unowned release authorized", decision, err)
	}

	if _, err := st.CancelIssueRelease(ctx, "legion", rootIssue); err != nil {
		t.Fatalf("the cancel of the release that suspends no role: %v", err)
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
		{Token: claim.Token("legion-legion-legion-301-tester"), Issue: unowned, Tree: unowned, Role: claim.RoleTester, State: supervise.StateQueued},
		{Token: claim.Token("legion-legion-legion-302-implementer"), Issue: underLinger, Tree: lingeringRoot, Role: claim.RoleImplementer, State: supervise.StateQueued},
		{Token: claim.Token("legion-legion-legion-303-implementer"), Issue: phaseDone, Tree: phaseDone, Role: claim.RoleImplementer, State: supervise.StateQueued},
		{Token: claim.Token("legion-legion-legion-304-implementer"), Issue: closedLongAgo, Tree: closedLongAgo, Role: claim.RoleImplementer, State: supervise.StateQueued},
		{Token: claim.Token("legion-legion-legion-305-implementer"), Issue: stillLive, Tree: stillLive, Role: claim.RoleImplementer, State: supervise.StateIdle},
		{Token: claim.Token("legion-legion-legion-306-architect"), Issue: retroRoot, Tree: retroRoot, Role: claim.RoleArchitect, State: supervise.StateQueued},
		{Token: claim.Token("legion-legion-legion-307-implementer"), Issue: retroOpen, Tree: retroRoot, Role: claim.RoleImplementer, State: supervise.StateQueued},
		{Token: claim.Token("legion-legion-legion-308-implementer"), Issue: retroEnded, Tree: retroEnded, Role: claim.RoleImplementer, State: supervise.StateQueued},
		{Token: claim.Token("legion-legion-legion-309-architect"), Issue: retroJustDone, Tree: retroJustDone, Role: claim.RoleArchitect, State: supervise.StateQueued},
		{Token: claim.Token("legion-legion-legion-310-tester"), Issue: checkRunsAgain, Tree: lingeringRoot, Role: claim.RoleTester, State: supervise.StateQueued},
		{Token: claim.Token("legion-legion-legion-311-tester"), Issue: checkVerifying, Tree: lingeringRoot, Role: claim.RoleTester, State: supervise.StateQueued},
		{Token: claim.Token("legion-legion-legion-312-tester"), Issue: checkClosed, Tree: checkClosed, Role: claim.RoleTester, State: supervise.StateQueued},
		{Token: claim.Token("legion-legion-legion-313-tester"), Issue: checkParked, Tree: checkParked, Role: claim.RoleTester, State: supervise.StateQueued},
	} {
		c.Project, c.TreeEpoch, c.Generation = "legion", 1, 1
		if _, err := st.PutClaim(ctx, c); err != nil {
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

func TestEveryRoleMessageKindWaitsForARoleOfThePod(t *testing.T) {
	t.Parallel()
	for _, kind := range record.LaneKinds(record.LaneRoleMessage) {
		if !slices.Contains(idleWaitingKinds, string(kind)) {
			t.Errorf("the role-message kind %q stands in no idleWaitingKinds %v: a release would stop the role before it reads the row", kind, idleWaitingKinds)
		}
	}
}

func TestAStartQueuedForNewsAloneHoldsNoPod(t *testing.T) {
	t.Parallel()
	const newsOnly = `{"op":"start","tree":"LEGION-208","role":"architect","generation":1,"news":true}`
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	token := claim.Token("legion-legion-legion-208-architect")
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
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

	queue(`{"op":"start","tree":"LEGION-208","role":"architect","generation":1,"task":"Continue."}`)
	if view := idleViewOf(t, st, rootIssue); !view.Waiting {
		t.Fatal("the view reads nothing waiting, though a start carrying a task is queued for the pod's architect")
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
			holds     bool
		}{
			{name: "an idle claim", state: supervise.StateIdle, holds: true},
			{name: "no claim", unclaimed: true},
			{name: "a claim whose session the daemon ended", state: supervise.StateQueued},
			{name: "a failed claim", state: supervise.StateFailed},
			{name: "a retired claim", state: supervise.StateQueued},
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
						State: tc.state})
				}
				for _, c := range claims {
					if _, err := st.PutClaim(ctx, c); err != nil {
						t.Fatal(err)
					}
				}
				queueWaitingKeptRow(t, st, message.payload)

				if view := idleViewOf(t, st, rootIssue); view.Waiting != tc.holds {
					t.Fatalf("the view reads a row waiting for a role of the pod = %t, with %s to a %s with %s, want %t", view.Waiting, message.kind, message.role, tc.name, tc.holds)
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
					if _, err := st.PutClaim(ctx, c); err != nil {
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
			})
		}
	}
}

func TestOpenRunsKeepTaskOrder(t *testing.T) {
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
			openRunningTreeOnRuns(t, st, claim.RoleImplementer, tc.runs...)
			for _, c := range []supervise.Claim{
				{Token: claim.Token("legion-legion-legion-208-architect"), Role: claim.RoleArchitect, State: supervise.StateIdle},
				{Token: own, Role: claim.RoleImplementer, State: supervise.StateFailed},
				{Token: keyed, Role: claim.RoleImplementer, State: supervise.StateIdle},
			} {
				c.Project, c.Tree, c.Issue, c.TreeEpoch, c.Generation, c.ServingGeneration = "legion", rootIssue, rootIssue, 1, 1, 1
				if _, err := st.PutClaim(ctx, c); err != nil {
					t.Fatal(err)
				}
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
					if _, err := st.PutClaim(ctx, c); err != nil {
						t.Fatal(err)
					}
				}
				queueWaitingKeptRow(t, st, row.payload)

				if view := idleViewOf(t, st, rootIssue); view.Waiting != tc.holds {
					t.Fatalf("the view reads a row waiting for a role of the pod = %t where %s, want %t", view.Waiting, tc.name, tc.holds)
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
					if _, err := st.PutClaim(ctx, c); err != nil {
						t.Fatal(err)
					}
				}
				queueWaitingKeptRow(t, st, message.payload)

				if view := idleViewOf(t, st, rootIssue); view.Waiting != tc.holds {
					t.Fatalf("the view reads a row waiting for a role of the pod = %t, with %s to a %s where %s, want %t", view.Waiting, message.kind, message.role, tc.name, tc.holds)
				}
			})
		}
	}
}

func TestAPhaseEndedMessageToARoleWhoseStartWaitsForItsSlotHoldsThePodByItsOwnRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		holds bool
	}{
		{name: "the tester's claim whose session the daemon ended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			if _, err := st.PutClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-208-tester"), Project: "legion",
				Tree: rootIssue, Issue: rootIssue, Role: claim.RoleTester, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
				State: supervise.StateQueued}); err != nil {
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
				var due bool
				if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
					rows, err := record.NewStore().DueRows(ctx, tx, "LEGION", rootIssue, []record.OutboxKind{record.OutboxKindSupervise}, time.Now().Add(time.Minute))
					if err != nil {
						return err
					}
					due = slices.ContainsFunc(rows, func(r record.OutboxRow) bool { return r.ID == id })
					return nil
				}); err != nil {
					t.Fatalf("read the outbox: %v", err)
				}
				held := tc.needsSlot && !slot
				view := idleViewOf(t, st, rootIssue)
				if due == held || view.Waiting == held {
					t.Fatalf("with a slot %t: due %t, the idle view waiting %t; want due %t, waiting %t",
						slot, due, view.Waiting, !held, !held)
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

func TestAnOwedStartOfTheCustomStepTheTaskHasLeftDoesNotStand(t *testing.T) {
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
			owed, err := records.OwedStarts(ctx, tx, "LEGION")
			if err != nil {
				return err
			}
			at := slices.IndexFunc(owed, func(o record.OwedStart) bool { return o.Role == role })
			if at < 0 {
				t.Fatalf("the owed starts %+v hold none of %s", owed, role)
			}
			if want := role == linter; owed[at].Stands != want {
				t.Fatalf("the owed start of %s at the linter's open run stands %t, want %t", role, owed[at].Stands, want)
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
			if _, err := st.PutClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"),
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

			if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('supervise', $1, '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now(), '')`,
				rootIssue); err != nil {
				t.Fatal(err)
			}
			if view := idleViewOf(t, st, rootIssue); !view.Waiting {
				t.Fatal("control: the idle view reads nothing waiting, though a start of the pod's tester is queued")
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
				owed, err := records.OwedStarts(ctx, tx, "LEGION")
				if err != nil {
					return err
				}
				if len(owed) != 1 || owed[0].Stands != tc.want {
					t.Fatalf("the projected owed rows %+v disagree with b's task/run fence %t", owed, tc.want)
				}
				token, err := start.ClaimOf("legion", rootIssue)
				if err != nil || owed[0].Claim != token {
					t.Fatalf("the owed row %+v projects claim %s (%v), want the payload's claim", owed[0], token, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
