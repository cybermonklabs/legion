package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestALeftChildCloseWithLiveRolesQueuesItsStopsWithNoRead(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, true)
	resumeAsOperator(t, rig)
	turnAt := turnedBeforeQuiet(t, rig)

	const pod = "left-child-pod"
	tester := mustClaimToken(t, rig.issue.Key, claim.RoleTester)
	if _, err := rig.st.PutClaim(context.Background(), supervise.Claim{
		Token: tester, Project: "legion", Tree: rig.issue.Tree, Issue: rig.issue.Key,
		Role: claim.RoleTester, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
		State: supervise.StateIdle, Session: "ses-tester", SessionFile: "/tmp/tester.jsonl",
		Locator: podUpdateLocator(tester, rig.issue.Key, pod), LastTurnStart: turnAt.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("seed the child's second live role: %v", err)
	}
	quietPod(t, rig)
	requireSandboxCutoverClose(t, rig, pod, turnAt, claim.RolePlanner, claim.RoleTester)
}

func TestALeftChildCloseWithNoRoleQueuesItsSuspensionWithNoRead(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, true)
	turnAt := time.Now().UTC().Add(-40 * time.Minute).Truncate(time.Microsecond)
	if _, err := rig.pool.Exec(context.Background(), `update claims set last_turn_start = $1 where token = $2`, turnAt, string(rig.token)); err != nil {
		t.Fatalf("record the parked planner's last turn: %v", err)
	}
	requireSandboxCutoverClose(t, rig, "left-child-pod", turnAt)
}

func requireSandboxCutoverClose(t *testing.T, rig *idleRig, pod string, turnAt time.Time, roles ...claim.Role) {
	t.Helper()
	ctx := context.Background()
	rig.rt.ScriptIssuePod(rig.issue.Key, pod)
	var want []string
	for range roles {
		want = append(want, "supervise:end_session")
	}
	want = append(want, "issue_suspend")
	queued := rig.queuedBy(t, func() { rig.w.closeLeftPods(ctx) })
	if !slices.Equal(queued, want) {
		t.Fatalf("left-child close queued %v, want %v from the close pass itself", queued, want)
	}

	rows, err := rig.pool.Query(ctx, `select id, kind, payload from outbox
		where issue = $1 and kind in ('supervise', 'issue_suspend') order by id`, rig.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var stopped []claim.Role
	var suspensions int
	for rows.Next() {
		row := record.OutboxRow{Issue: rig.issue.Key}
		var kind string
		if err := rows.Scan(&row.ID, &kind, &row.Payload); err != nil {
			t.Fatal(err)
		}
		row.Kind = record.OutboxKind(kind)
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatal(err)
		}
		switch p := payload.(type) {
		case record.SuperviseRequest:
			stopped = append(stopped, p.Role)
			token, err := p.ClaimOf("legion", rig.issue.Key)
			if err != nil || token != mustClaimToken(t, rig.issue.Key, p.Role) ||
				p.Tree != rig.issue.Tree || p.Generation != rig.issue.Generation ||
				p.PodUID != pod || p.TurnStart == nil || !p.TurnStart.Equal(turnAt) {
				t.Errorf("stop for %s: %+v resolves to %s (%v); want its own claim in pod %s at tree %s, generation %d, turn %v",
					p.Role, p, token, err, pod, rig.issue.Tree, rig.issue.Generation, turnAt)
			}
		case record.IssueSuspend:
			suspensions++
			if p.Tree != rig.issue.Tree || p.Generation != rig.issue.Generation || p.TreeGeneration != 1 ||
				p.PodUID != pod || p.TurnStart == nil || !p.TurnStart.Equal(turnAt) {
				t.Errorf("suspension = %+v, want pod %s at tree %s (generation 1), issue generation %d, turn %v",
					p, pod, rig.issue.Tree, rig.issue.Generation, turnAt)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(stopped)
	if !slices.Equal(stopped, roles) || suspensions != 1 {
		t.Errorf("left-child close stops %v and queues %d suspensions, want stops for %v and one suspension", stopped, suspensions, roles)
	}
}
