package daemon

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/pgplan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func seedHistory(t *testing.T, pool *store.Pool, poisoned bool) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, pgplan.HistoryFixture); err != nil {
		t.Fatalf("seed the history of other issues and trees: %v", err)
	}
	if !poisoned {
		return
	}
	if _, err := pool.Exec(ctx, pgplan.PoisonClaims); err != nil {
		t.Fatalf("poison the history: %v", err)
	}
}

func holdRows(t *testing.T, pool *store.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select reason, ended from pod_holds where issue = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("read the holds of %s: %v", issue, err)
	}
	defer rows.Close()
	var holds []string
	for rows.Next() {
		var reason string
		var ended bool
		if err := rows.Scan(&reason, &ended); err != nil {
			t.Fatal(err)
		}
		if ended {
			reason += ":ended"
		}
		holds = append(holds, reason)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return holds
}

func openStreak(t *testing.T, st *store.Store, issue string) {
	t.Helper()
	if err := st.RecordPodHold(context.Background(), store.PodHold{Project: "legion", Issue: issue,
		Reason: workflow.IdleHoldBackgroundWork.String(), At: time.Now().UTC().Add(-5 * time.Minute)}); err != nil {
		t.Fatalf("open a hold streak of %s: %v", issue, err)
	}
}

func endsUnderTheFactLock(t *testing.T, pool *store.Pool, pass func()) {
	t.Helper()
	fact := holdFactLock(t, pool)
	done := make(chan struct{})
	go func() {
		defer close(done)
		pass()
	}()
	select {
	case <-done:
	case <-time.After(testwait.Bounded(t, 30*time.Second, time.Second)):
		_ = fact.Rollback(context.Background())
		testwait.Receive(t, "the pass to end once the fact lock is let go", done)
		t.Fatal("the pass did not end while another transaction held the fact lock")
	}
	if err := fact.Rollback(context.Background()); err != nil {
		t.Fatalf("let the fact lock go: %v", err)
	}
}

func debugLogged(w *workflowRuntime) *syncBuffer {
	logs := &syncBuffer{}
	w.log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logs
}

func TestAnIdleTickThatWritesNoRowTakesNoFactLock(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, true)
	pauseLegion(t, rig)
	seedHistory(t, rig.pool, true)
	openStreak(t, rig.st, rig.issue.Key)
	before := rig.outboxRows(t)
	endsUnderTheFactLock(t, rig.pool, func() { idlePasses(rig) })
	if after := rig.outboxRows(t); !slices.Equal(after, before) {
		t.Errorf("outbox rows after the tick = %v, want %v: a decision that writes nothing queues nothing", after, before)
	}
	want := []string{workflow.IdleHoldBackgroundWork.String() + ":ended", workflow.IdleHoldPaused.String()}
	if got := holdRows(t, rig.pool, rig.issue.Key); !slices.Equal(got, want) {
		t.Errorf("the pod's holds after the tick = %q, want %q", got, want)
	}
}

func (s *sandboxGoneFor) IssueSandbox(issue string) (string, bool) {
	if s.gone[issue] {
		return "", false
	}
	return s.issuePods.IssueSandbox(issue)
}

type sandboxGoneFor struct {
	issuePods
	gone map[string]bool
}

func TestALeftPodWhoseSandboxIsGoneIsPassedOverWithNoRead(t *testing.T) {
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

type commitBeside func(t *testing.T, rig *idleRig)

func pauseLegion(t *testing.T, rig *idleRig) { openLegionPause(t, rig.pool, time.Now().UTC()) }

func turnStarts(t *testing.T, rig *idleRig) {
	t.Helper()
	if _, err := rig.pool.Exec(context.Background(), `update claims set state = 'working', last_turn_start = now(), updated_at = now() where token = $1`,
		string(rig.token)); err != nil {
		t.Fatalf("start a turn of %s: %v", rig.token, err)
	}
}

func waitedRelease(t *testing.T, rig *idleRig, pass func(), beside commitBeside) []string {
	t.Helper()
	return rig.queuedBy(t, func() {
		fact := holdFactLock(t, rig.pool)
		done := make(chan struct{})
		go func() {
			defer close(done)
			pass()
		}()
		awaitOneLockWaiter(t, rig.pool, "the release to wait on the fact lock its first decision needs")
		if beside != nil {
			beside(t, rig)
		}
		if err := fact.Rollback(context.Background()); err != nil {
			t.Fatalf("let the fact lock go: %v", err)
		}
		testwait.Receive(t, "the release to end once the fact lock went", done)
	})
}

func TestALeftPodCloseWritesTheDecisionItReadsAfterTheLock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		beside commitBeside
		want   []string
	}{
		{name: "a pause committed while the close waits", beside: pauseLegion},
		{name: "a turn started while the close waits", beside: turnStarts},
		{name: "nothing changed", want: []string{"issue_suspend"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLeftPodRig(t, true)
			queued := waitedRelease(t, rig, func() { rig.w.closeLeftPods(context.Background()) }, tc.beside)
			if !slices.Equal(queued, tc.want) {
				t.Errorf("the close queued %v, want %v", queued, tc.want)
			}
		})
	}
}

func TestALeftPodCloseReportsOnlyItsLastDecision(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, true)
	openStreak(t, rig.st, rig.issue.Key)
	logs := debugLogged(rig.w)
	gone := func(t *testing.T, rig *idleRig) { leftPodGone(rig) }
	if queued := waitedRelease(t, rig, func() { rig.w.closeLeftPods(context.Background()) }, gone); len(queued) != 0 {
		t.Errorf("the close queued %v, want nothing", queued)
	}
	if got, want := holdRows(t, rig.pool, rig.issue.Key), []string{workflow.IdleHoldBackgroundWork.String()}; !slices.Equal(got, want) {
		t.Errorf("the pod's holds = %q, want %q: a Sandbox gone at the second read records nothing and ends nothing", got, want)
	}
	if strings.Contains(logs.String(), "left pod close:") {
		t.Errorf("the close logged a line for a pod whose Sandbox went at its second read:\n%s", logs.String())
	}
}
