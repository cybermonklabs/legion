package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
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

	rows, err := rig.pool.Query(ctx, `select id, kind, payload, coalesce(payload->>'podUid', '') from outbox
		where issue = $1 and kind in ('supervise', 'issue_suspend') order by id`, rig.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var stopped []claim.Role
	var suspensions int
	for rows.Next() {
		row := record.OutboxRow{Issue: rig.issue.Key}
		var kind, podUID string
		if err := rows.Scan(&row.ID, &kind, &row.Payload, &podUID); err != nil {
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
			if err != nil || token != mustClaimToken(t, rig.issue.Key, p.Role) || podUID != pod ||
				p.Tree != rig.issue.Tree || p.Generation != rig.issue.Generation ||
				p.TurnStart == nil || !p.TurnStart.Equal(turnAt) {
				t.Errorf("stop for %s: %+v in pod %q resolves to %s (%v); want its own claim in pod %s at tree %s, generation %d, turn %v",
					p.Role, p, podUID, token, err, pod, rig.issue.Tree, rig.issue.Generation, turnAt)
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

func TestALeftPodWhoseSandboxIsGoneIsPassedOverWithNoReadBesideAQueuedStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newLeftPodRig(t, true)
	gone := rig.issue.Key
	const standing = "LEGION-210"
	parent := rig.issue.Tree
	putOutboxIssue(t, rig.pool, rig.issues, record.Issue{Key: standing, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Tree: rig.issue.Tree, Parent: &parent, Title: "child",
		Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "W", LastDispatchSeq: 1})
	if _, err := rig.st.PutClaim(ctx, supervise.Claim{Token: mustClaimToken(t, standing, claim.RolePlanner), Project: "legion",
		Tree: rig.issue.Tree, Issue: standing, Role: claim.RolePlanner, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
		State: supervise.StateQueued, Session: "ses-standing",
		SessionFile: "/tmp/standing.jsonl", PluginContract: api.DaemonAPIVersion()}); err != nil {
		t.Fatalf("seed the standing child's planner: %v", err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, jsonb_build_object('op', 'end_session', 'tree', $2::text, 'role', 'planner', 'generation', 1),
		0, now() + interval '1 hour', '')`, standing, rig.issue.Tree); err != nil {
		t.Fatalf("queue the standing child's close stop: %v", err)
	}
	seedHistory(t, rig.pool, true)
	rig.w.idleRuntime = &sandboxGoneFor{issuePods: rig.rt, gone: map[string]bool{gone: true}}
	trace := &claimsTrace{}
	rig.w.idleStore = tracedStore(t, rig.pool.Config().ConnString(), trace)
	logs := debugLogged(rig.w)

	endsUnderTheFactLock(t, rig.pool, func() { rig.w.closeLeftPods(ctx) })

	sent := trace.since(0)
	at := slices.IndexFunc(sent, func(statement tracedStatement) bool {
		reads := claimsReads(t, []tracedStatement{statement})
		return len(reads) == 1 && reads[0].is("internal/store Store.LeftPods 1")
	})
	if at < 0 {
		t.Fatalf("the pass sent no candidate answer (Store.LeftPods); sent:\n%v", sent)
	}
	after := sent[at+1:]
	viewed := false
	for _, read := range claimsReads(t, after) {
		if read.argNames(gone) {
			t.Errorf("the pass read the claims of %s, whose Sandbox is gone: %v", gone, read)
		}
		viewed = viewed || read.argNames(standing)
	}
	if !viewed {
		t.Errorf("the pass read no claim of %s, whose Sandbox stands: it is still decided", standing)
	}
	snapshots := 0
	for _, statement := range after {
		if sql := strings.ToLower(statement.SQL); strings.HasPrefix(sql, "begin") && strings.Contains(sql, "read only") {
			snapshots++
		}
	}
	if snapshots != 1 {
		t.Errorf("the pass began %d read-only snapshots after the candidate answer, want one, the standing child's", snapshots)
	}
	if got, want := holdRows(t, rig.pool, standing), []string{workflow.IdleHoldTreeNotLive.String()}; !slices.Equal(got, want) {
		t.Errorf("the standing child's holds = %q, want %q: its queued close stop keeps it", got, want)
	}
	if got := holdRows(t, rig.pool, gone); len(got) != 0 {
		t.Errorf("the gone child's holds = %q, want none", got)
	}
	if strings.Contains(logs.String(), gone) {
		t.Errorf("the pass logged a line naming %s, whose Sandbox is gone:\n%s", gone, logs.String())
	}
}
