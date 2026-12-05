package daemon

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedHistory writes the plan's history of other issues and trees beside the rig's own claims
// (pgplan.HistoryFixture): 10,000 retired claims of project legion and 1,000 of project other,
// and with poisoned, 500 of the retired ones carrying a locator scanClaim refuses, so a read that
// returned one of them to Go fails naming its token (pgplan.PoisonClaims).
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

// holdRows is each hold row of issue, oldest first, as `<reason>` for a running streak and
// `<reason>:ended` for an ended one.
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

// openStreak leaves issue a running hold streak, five minutes old, of a reason no pass below
// reads, so a pass that ends the pod's streaks ends it.
func openStreak(t *testing.T, st *store.Store, issue string) {
	t.Helper()
	if err := st.RecordPodHold(context.Background(), store.PodHold{Project: "legion", Issue: issue,
		Reason: workflow.IdleHoldBackgroundWork.String(), At: time.Now().UTC().Add(-5 * time.Minute)}); err != nil {
		t.Fatalf("open a hold streak of %s: %v", issue, err)
	}
}

// endsUnderTheFactLock runs pass while a transaction of the test's own holds the lock every fact
// applies under (holdFactLock), and fails t unless pass ends with the lock still held: a pass that
// took the lock would wait for that transaction for ever.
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
		<-done
		t.Fatal("the pass did not end while another transaction held the fact lock")
	}
	if err := fact.Rollback(context.Background()); err != nil {
		t.Fatalf("let the fact lock go: %v", err)
	}
}

// debugLogged gives w a logger that keeps every line, Debug ones too, and answers what it kept.
func debugLogged(w *workflowRuntime) *syncBuffer {
	logs := &syncBuffer{}
	w.log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logs
}

// The idle tick's three rules — the idle release, the release of a pod no claim owns and the close
// of a left pod — decide a pod whose decision writes no rows on a read-only snapshot alone, so the
// tick ends while another transaction holds the fact lock, on the fixture's history of other
// issues and trees, poisoned; and what each pass records of the pod it kept is what main records:
// a quiet pod under a recordable hold gets its hold row, and a pod that is not quiet has its
// running streak ended (R2 of dispatch://INFRA-7786, cd-idle).
func TestAnIdleTickThatWritesNoRowTakesNoFactLock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rig  func(t *testing.T) *idleRig
		// streak is whether the pod has a running hold streak before the tick.
		streak bool
		want   []string
	}{
		{name: "the idle release of a quiet pod whose image is unread", rig: func(t *testing.T) *idleRig {
			rig := newIdleRig(t)
			rig.rt.mu.Lock()
			rig.rt.image = runtime.PodImageUnread
			rig.rt.mu.Unlock()
			return rig
		}, want: []string{workflow.IdleHoldImage.String()}},
		{name: "the idle release of a pod written a minute ago", rig: func(t *testing.T) *idleRig {
			rig := newIdleRig(t)
			rig.wrote(t, rig.token, 1)
			return rig
		}, streak: true, want: []string{workflow.IdleHoldBackgroundWork.String() + ":ended"}},
		{name: "the release of a pod no claim owns that is not quiet", rig: func(t *testing.T) *idleRig {
			rig := newIdleRig(t)
			rig.stoppedImplementer(t, false)
			rig.wrote(t, rig.token, 1)
			return rig
		}, streak: true, want: []string{workflow.IdleHoldBackgroundWork.String() + ":ended"}},
		{name: "the close of a left pod that is not quiet", rig: func(t *testing.T) *idleRig {
			rig := newLeftPodRig(t, true)
			rig.wrote(t, rig.token, 1)
			return rig
		}, streak: true, want: []string{workflow.IdleHoldBackgroundWork.String() + ":ended"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := tc.rig(t)
			seedHistory(t, rig.pool, true)
			if tc.streak {
				openStreak(t, rig.st, rig.issue.Key)
			}
			before := rig.outboxRows(t)
			endsUnderTheFactLock(t, rig.pool, func() { idlePasses(rig) })
			if after := rig.outboxRows(t); !slices.Equal(after, before) {
				t.Errorf("outbox rows after the tick = %v, want %v: a decision that writes nothing queues nothing", after, before)
			}
			if got := holdRows(t, rig.pool, rig.issue.Key); !slices.Equal(got, tc.want) {
				t.Errorf("the pod's holds after the tick = %q, want %q", got, tc.want)
			}
			var marks int
			if err := rig.pool.QueryRow(context.Background(), `select count(*) from issue_releases where issue = $1`, rig.issue.Key).Scan(&marks); err != nil {
				t.Fatal(err)
			}
			if marks != 0 {
				t.Errorf("the tick marked %d releases of the pod it kept, want none", marks)
			}
		})
	}
}

// putUnownedChild records a child of the rig's root in the workflow at implementing whose one
// claim, its implementer's, failed with no process, so the pod of the child is one no claim owns.
func putUnownedChild(t *testing.T, rig *idleRig, key string) {
	t.Helper()
	parent := rig.issue.Key
	putOutboxIssue(t, rig.pool, rig.issues, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Tree: rig.issue.Tree, Parent: &parent, Title: "child",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
	if err := rig.st.PutClaim(context.Background(), supervise.Claim{Token: mustClaimToken(t, key, claim.RoleImplementer),
		Project: "legion", Tree: rig.issue.Tree, Issue: key, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
		ServingGeneration: 1, State: supervise.StateFailed, Session: "ses-" + key, SessionFile: "/tmp/" + key + ".jsonl",
		PluginContract: api.DaemonAPIVersion()}); err != nil {
		t.Fatalf("seed the failed implementer of %s: %v", key, err)
	}
	if _, err := rig.pool.Exec(context.Background(), `update claims set updated_at = now() - interval '30 minutes' where issue = $1`, key); err != nil {
		t.Fatal(err)
	}
}

// The release of a pod no claim owns passes over a candidate whose Sandbox the runtime no longer
// holds with no idle view and no claims read: it reads whether a hold streak of the pod runs
// (store.OpenPodHold, one read-only transaction) and ends one that does (one write transaction
// that takes no advisory lock), so the pass ends while another transaction holds the fact lock.
// Two such candidates, the root with a streak and its child with none, beside the fixture's
// history, poisoned: the statements the store sends after the candidate answer read no claims,
// begin two read-only transactions and one write transaction, and take no lock; each candidate is
// held as unowned_sandbox_gone, and the root's streak ends as on main (R2 of
// dispatch://INFRA-7786, cd-idle).
func TestAnUnownedPodWhoseSandboxIsGoneReadsNoClaimAndTakesNoFactLock(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	rig.stoppedImplementer(t, false)
	const child = "LEGION-209"
	putUnownedChild(t, rig, child)
	seedHistory(t, rig.pool, true)
	openStreak(t, rig.st, rig.issue.Key)
	leftPodGone(rig)
	trace := &claimsTrace{}
	rig.w.idleStore = tracedStore(t, rig.pool.Config().ConnString(), trace)
	logs := debugLogged(rig.w)

	endsUnderTheFactLock(t, rig.pool, func() { rig.w.releaseUnownedPods(context.Background()) })

	sent := trace.since(0)
	at := slices.IndexFunc(sent, func(statement tracedStatement) bool {
		reads := claimsReads(t, []tracedStatement{statement})
		return len(reads) == 1 && reads[0].is("internal/store Store.UnownedPods 1")
	})
	if at < 0 {
		t.Fatalf("the pass sent no candidate answer (Store.UnownedPods); sent:\n%v", sent)
	}
	after := sent[at+1:]
	if reads := claimsReads(t, after); len(reads) != 0 {
		t.Errorf("the pass read claims for candidates whose Sandbox is gone: %v", reads)
	}
	var readOnly, written int
	for _, statement := range after {
		sql := strings.ToLower(statement.SQL)
		switch {
		case strings.HasPrefix(sql, "begin") && strings.Contains(sql, "read only"):
			readOnly++
		case strings.HasPrefix(sql, "begin"):
			written++
		case strings.Contains(sql, "pg_advisory"):
			t.Errorf("the pass took an advisory lock for a candidate whose Sandbox is gone:\n%s", statement.SQL)
		}
	}
	if readOnly != 2 || written != 1 {
		t.Errorf("the pass began %d read-only and %d write transactions after the candidate answer, want two read-only (one a candidate) and one write (the root's streak)", readOnly, written)
	}
	lines := loggedLines(t, logs.String(), "unowned release: decided every pod of the project no claim owns")
	if len(lines) != 1 || lines[0]["held"] != workflow.IdleHoldUnownedSandboxGone.String()+"=2" || lines[0]["released"] != float64(0) {
		t.Errorf("the pass's line = %v, want two candidates held as %s and none released", lines, workflow.IdleHoldUnownedSandboxGone)
	}
	if got, want := holdRows(t, rig.pool, rig.issue.Key), []string{workflow.IdleHoldBackgroundWork.String() + ":ended"}; !slices.Equal(got, want) {
		t.Errorf("the root's holds = %q, want %q: the pass ends a running streak as main does", got, want)
	}
	if got := holdRows(t, rig.pool, child); len(got) != 0 {
		t.Errorf("the child's holds = %q, want none", got)
	}
}

// sandboxGoneFor is the rig's runtime answering the Sandbox of the issues in gone absent and every
// other issue's as the runtime does.
type sandboxGoneFor struct {
	issuePods
	gone map[string]bool
}

func (s *sandboxGoneFor) IssueSandbox(issue string) (string, bool) {
	if s.gone[issue] {
		return "", false
	}
	return s.issuePods.IssueSandbox(issue)
}

// The close of a left pod passes over a candidate whose Sandbox the runtime no longer holds before
// it reads anything of it: over the traced store, a parked child whose Sandbox is gone, beside a
// parked child whose Sandbox stands and the fixture's history, poisoned, while another transaction
// holds the fact lock, the pass ends; no statement after the candidate answer reads or names the
// gone child (no view, no claims read), one read-only transaction is begun (the standing child's
// snapshot) and none other, no hold of the gone child is written and no line names it, as on main;
// the standing child is still decided, its view read by its own key (R2 of dispatch://INFRA-7786,
// cd-idle).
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
	if err := rig.st.PutClaim(ctx, supervise.Claim{Token: mustClaimToken(t, standing, claim.RolePlanner), Project: "legion",
		Tree: rig.issue.Tree, Issue: standing, Role: claim.RolePlanner, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon, Session: "ses-standing",
		SessionFile: "/tmp/standing.jsonl", PluginContract: api.DaemonAPIVersion()}); err != nil {
		t.Fatalf("seed the standing child's planner: %v", err)
	}
	// The standing child wrote a minute ago, so its decision keeps it and writes nothing.
	if _, err := rig.pool.Exec(ctx, `update claims set updated_at = now() - interval '1 minute' where issue = $1`, standing); err != nil {
		t.Fatal(err)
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
	begins := 0
	for _, statement := range after {
		if strings.HasPrefix(strings.ToLower(statement.SQL), "begin") {
			begins++
			if !strings.Contains(strings.ToLower(statement.SQL), "read only") {
				t.Errorf("the pass began a write transaction for a kept pod:\n%s", statement.SQL)
			}
		}
	}
	if begins != 1 {
		t.Errorf("the pass began %d transactions after the candidate answer, want one, the standing child's snapshot", begins)
	}
	if got := holdRows(t, rig.pool, gone); len(got) != 0 {
		t.Errorf("the gone child's holds = %q, want none", got)
	}
	if strings.Contains(logs.String(), gone) {
		t.Errorf("the pass logged a line naming %s, whose Sandbox is gone:\n%s", gone, logs.String())
	}
}

// commitBeside is a change the test commits on another connection while the tick waits for the fact
// lock, between the tick's first decision and its second.
type commitBeside func(t *testing.T, rig *idleRig)

// pauseLegion opens a pause of the project.
func pauseLegion(t *testing.T, rig *idleRig) { openLegionPause(t, rig.pool, time.Now().UTC()) }

// turnStarts starts a turn of the rig's role: its claim working, written now.
func turnStarts(t *testing.T, rig *idleRig) {
	t.Helper()
	if _, err := rig.pool.Exec(context.Background(), `update claims set state = 'working', last_turn_start = now(), updated_at = now() where token = $1`,
		string(rig.token)); err != nil {
		t.Fatalf("start a turn of %s: %v", rig.token, err)
	}
}

// waitedRelease runs the idle release of the rig's quiet pod, whose first decision releases it,
// while another transaction holds the fact lock: once the release waits on that lock, beside
// commits its change, and the lock goes. It answers what the release queued.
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
		select {
		case <-done:
		case <-time.After(testwait.Bounded(t, 30*time.Second, time.Second)):
			t.Fatal("the release did not end once the fact lock went")
		}
	})
}

// The idle release decides again under the fact lock and writes what that second decision gives:
// a quiet pod whose first decision releases it, while the release waits for the lock, has a pause
// committed beside it (the second decision writes nothing) or a turn started (nothing); with no
// change it queues main's rows, the workspace check, the role stop and the teardown (R2 of
// dispatch://INFRA-7786, cd-idle).
func TestAnIdleTickWritesTheDecisionItReadsAfterTheLock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		beside commitBeside
		want   []string
	}{
		{name: "a pause committed while the release waits", beside: pauseLegion},
		{name: "a turn started while the release waits", beside: turnStarts},
		{name: "nothing changed", want: []string{"issue_bundle", "supervise:release", "issue_release"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIdleRig(t)
			queued := waitedRelease(t, rig, func() { rig.w.releaseIdlePods(context.Background()) }, tc.beside)
			if !slices.Equal(queued, tc.want) {
				t.Errorf("the release queued %v, want %v", queued, tc.want)
			}
		})
	}
}

// Each rule reports the decision that counts, the second, not the first: for each of the three, a
// first decision that writes rows and a second, under the fact lock, that writes none. The idle
// release has a pause committed beside it, and records the pause's hold and logs no release; the
// release of a pod no claim owns has a write of the pod's claim beside it, so the pod is no longer
// quiet, and ends the pod's running streak, counts the pod held and logs no release; the close of
// a left pod finds the Sandbox gone at its second read, and records no hold, keeps the streak the
// close would have ended, and logs no close (R2 of dispatch://INFRA-7786, cd-idle).
func TestEachIdleRuleReportsOnlyItsLastDecision(t *testing.T) {
	t.Parallel()
	t.Run("the idle release", func(t *testing.T) {
		t.Parallel()
		rig := newIdleRig(t)
		logs := debugLogged(rig.w)
		if queued := waitedRelease(t, rig, func() { rig.w.releaseIdlePods(context.Background()) }, pauseLegion); len(queued) != 0 {
			t.Errorf("the release queued %v, want nothing", queued)
		}
		if got, want := holdRows(t, rig.pool, rig.issue.Key), []string{workflow.IdleHoldPaused.String()}; !slices.Equal(got, want) {
			t.Errorf("the pod's holds = %q, want %q: the second decision's hold", got, want)
		}
		if strings.Contains(logs.String(), "idle release: releasing an issue's pod") {
			t.Errorf("the release logged the first decision's release:\n%s", logs.String())
		}
	})
	t.Run("the release of a pod no claim owns", func(t *testing.T) {
		t.Parallel()
		rig := newIdleRig(t)
		rig.stoppedImplementer(t, false)
		openStreak(t, rig.st, rig.issue.Key)
		logs := debugLogged(rig.w)
		wrote := func(t *testing.T, rig *idleRig) { rig.wrote(t, rig.token, 0) }
		if queued := waitedRelease(t, rig, func() { rig.w.releaseUnownedPods(context.Background()) }, wrote); len(queued) != 0 {
			t.Errorf("the release queued %v, want nothing", queued)
		}
		if got, want := holdRows(t, rig.pool, rig.issue.Key), []string{workflow.IdleHoldBackgroundWork.String() + ":ended"}; !slices.Equal(got, want) {
			t.Errorf("the pod's holds = %q, want %q: the second decision ends the streak", got, want)
		}
		lines := loggedLines(t, logs.String(), "unowned release: decided every pod of the project no claim owns")
		if len(lines) != 1 || lines[0]["released"] != float64(0) || lines[0]["held"] != workflow.IdleHoldUnownedNotIdle.String()+"=1" {
			t.Errorf("the pass's line = %v, want the pod held as %s and none released", lines, workflow.IdleHoldUnownedNotIdle)
		}
		if strings.Contains(logs.String(), "unowned release: releasing an issue's pod") {
			t.Errorf("the release logged the first decision's release:\n%s", logs.String())
		}
	})
	t.Run("the close of a left pod", func(t *testing.T) {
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
		if strings.Contains(logs.String(), "left pod close: reading the workspace") || strings.Contains(logs.String(), "left pod close: the pod is kept") {
			t.Errorf("the close logged a line for a pod whose Sandbox went at its second read:\n%s", logs.String())
		}
	})
}
