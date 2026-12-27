package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The outbox's store holds a supervise start row while a project_pauses row is open
// (record/outbox.go:171, through outboxPauseFree at record/store.go:988 and its clause at
// record/store.go:1000-1002), so a pause that begins before the row is claimed never reaches the
// claim. These tests open no project_pauses row: the machine's pause gate reads a pause that began
// after the store let the row through and before the claim's machine handled its start.

// owedStartRig runs the outbox rows of one issue as the daemon's sweep does, at one clock the test
// moves for the outbox and the claims' machines alike, whose timers it never fires, through
// supervisors that share one claim store and whose project pause the test sets.
type owedStartRig struct {
	t        *testing.T
	pool     *store.Pool
	records  record.Store
	issue    record.Issue
	clock    *hourClock
	claims   *outboxClaimStore
	refusal  atomic.Pointer[error]
	pause    atomic.Int64
	sup      *supervisor
	runtimes []*fake.Runtime
	runner   *outbox
	payloads map[int64]string
}

// owedStartStore is the rig's claim store, whose launch check answers the refusal the test sets.
type owedStartStore struct {
	*outboxClaimStore
	rig *owedStartRig
}

func (s owedStartStore) CheckLaunch(context.Context, supervise.Claim) error {
	if refused := s.rig.refusal.Load(); refused != nil {
		return *refused
	}
	return nil
}

func newOwedStartRig(t *testing.T, issue record.Issue) *owedStartRig {
	t.Helper()
	r := &owedStartRig{t: t, pool: isolatedOutboxPool(t), records: record.NewStore(), issue: issue, clock: &hourClock{},
		claims: &outboxClaimStore{}, payloads: map[int64]string{}}
	putOutboxIssue(t, r.pool, r.records, issue)
	r.boot()
	return r
}

func (r *owedStartRig) now() time.Time { return r.clock.Now() }

func (r *owedStartRig) pass(d time.Duration) { r.clock.pass(d) }

func (r *owedStartRig) refuseLaunches(err error) {
	if err == nil {
		r.refusal.Store(nil)
		return
	}
	r.refusal.Store(&err)
}

func (r *owedStartRig) paused() (int64, bool) {
	pause := r.pause.Load()
	return pause, pause != 0
}

// boot starts a supervisor and an outbox of their own over the shared stores, as a daemon does at
// its boot. A supervisor it booted before is left unfed, as a daemon that ended leaves its claims.
func (r *owedStartRig) boot() {
	r.t.Helper()
	sup, rt := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	sup.deps.Store, sup.deps.Clock, sup.deps.Paused = owedStartStore{outboxClaimStore: r.claims, rig: r}, r.clock, r.paused
	r.sup, r.runtimes = sup, append(r.runtimes, rt)
	r.runner = &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: r.pool, records: r.records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: r.t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: r.t.TempDir(), Bookmark: "legion/" + r.issue.Key}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.now, now: r.now}
}

func (r *owedStartRig) enqueue(payload record.SuperviseRequest) int64 {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, r.issue.Key, payload, r.now()))
	var id int64
	if err := r.pool.QueryRow(context.Background(), `select max(id) from outbox where issue = $1 and kind = 'supervise'`, r.issue.Key).Scan(&id); err != nil {
		r.t.Fatalf("read the start's row: %v", err)
	}
	r.payloads[id] = r.row(id).payload
	return id
}

func (r *owedStartRig) runOnce() {
	r.t.Helper()
	if err := r.runner.RunOnce(context.Background()); err != nil {
		r.t.Fatalf("run the due outbox rows: %v", err)
	}
	testwait.Returns(r.t, "the machines' decisions in flight to end", func() {
		for _, machine := range r.sup.supervised() {
			machine.Wait()
		}
	})
}

type owedStartRow struct {
	found     bool
	kind      string
	attempts  int
	nextAt    time.Time
	lastError string
	payload   string
}

func (r *owedStartRig) row(id int64) owedStartRow {
	r.t.Helper()
	var got owedStartRow
	err := r.pool.QueryRow(context.Background(), `select kind, attempts, next_at, coalesce(last_error, ''), payload::text from outbox where id = $1`, id).
		Scan(&got.kind, &got.attempts, &got.nextAt, &got.lastError, &got.payload)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return owedStartRow{}
	case err != nil:
		r.t.Fatalf("read outbox row %d: %v", id, err)
	}
	got.found = true
	return got
}

func (r *owedStartRig) starts() int {
	started := 0
	for _, rt := range r.runtimes {
		started += len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume"))
	}
	return started
}

func (r *owedStartRig) claim(token claim.Token) supervise.Claim {
	r.t.Helper()
	c, found, err := r.claims.ReadClaim(context.Background(), token)
	if err != nil || !found {
		r.t.Fatalf("read claim %s: found %t, %v", token, found, err)
	}
	return c
}

// wantOwed fails the test unless the row is kept as the outbox keeps a row whose start is owed:
// unfinished, its kind and payload as queued, and delivered again after its retry delay.
func (r *owedStartRig) wantOwed(id int64, why string) {
	r.t.Helper()
	got := r.row(id)
	if !got.found || got.kind != string(record.OutboxKindSupervise) || got.attempts == 0 || !got.nextAt.After(r.now()) ||
		!strings.Contains(got.lastError, "is owed") || got.payload != r.payloads[id] {
		r.t.Fatalf("%s: the start's row reads %+v at %s; want a supervise row unfinished with its payload as queued (%s), delivered again after its retry delay, its last error naming the owed start",
			why, got, r.now(), r.payloads[id])
	}
}

func (r *owedStartRig) wantFinished(id int64, why string) {
	r.t.Helper()
	if got := r.row(id); got.found {
		r.t.Fatalf("%s: the start's row is still in the outbox: %+v", why, got)
	}
}

// afterTheRetry passes the longest retry delay of the outbox, so a kept row is due again.
func (r *owedStartRig) afterTheRetry() { r.pass(2 * time.Minute) }

func plannedIssue() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress"}
}

func (r *owedStartRig) plannerStart() record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RolePlanner, Task: "Plan it.", Generation: r.issue.Generation}
}

func plannerToken(t *testing.T, issue record.Issue) claim.Token {
	t.Helper()
	token, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// A start that reaches its claim while a project pause holds every launch stays owed: the outbox
// keeps its row as queued, delivers it again at its retry delay with no write to the claim's
// generation, and the start runs once when the pause is over.
func TestAStartAPauseHoldsStaysOwedAndStartsOnceThePauseEnds(t *testing.T) {
	t.Parallel()
	r := newOwedStartRig(t, plannedIssue())
	token := plannerToken(t, r.issue)
	r.pause.Store(7)
	id := r.enqueue(r.plannerStart())

	r.runOnce()
	r.wantOwed(id, "the start a pause holds")
	held := r.claim(token)
	r.afterTheRetry()
	r.runOnce()
	r.wantOwed(id, "the start a pause holds, delivered again")
	if got := r.claim(token); got.Generation != held.Generation || got.Launched() || r.starts() != 0 {
		t.Fatalf("the owed start left the claim at generation %d, launched %t, after %d runtime starts; want generation %d, unlaunched, and none",
			got.Generation, got.Launched(), r.starts(), held.Generation)
	}

	r.pause.Store(0)
	r.afterTheRetry()
	r.runOnce()
	r.wantFinished(id, "the start once the pause ended")
	r.runOnce()
	if got := r.claim(token); r.starts() != 1 || got.Generation != held.Generation+1 {
		t.Fatalf("the start owed through the pause made %d runtime starts and left the claim at generation %d; want one start at generation %d",
			r.starts(), got.Generation, held.Generation+1)
	}
}

// A daemon that restarts while the start's row is owed restores the claim from its store and
// delivers the row again: it stays owed while the pause holds, with no new generation, and starts
// once when the pause is over.
func TestAnOwedStartStartsOnceAfterARestartWithNoNewGeneration(t *testing.T) {
	t.Parallel()
	r := newOwedStartRig(t, plannedIssue())
	token := plannerToken(t, r.issue)
	r.pause.Store(7)
	id := r.enqueue(r.plannerStart())
	r.runOnce()
	r.wantOwed(id, "the start a pause holds before the restart")
	held := r.claim(token)

	r.boot()
	if _, _, err := createPinnedForTest(t, r.sup, context.Background(), held); err != nil {
		t.Fatalf("restore claim %s at the boot: %v", token, err)
	}
	r.afterTheRetry()
	r.runOnce()
	r.wantOwed(id, "the start a pause holds after the restart")
	if got := r.claim(token); got.Generation != held.Generation || r.starts() != 0 {
		t.Fatalf("the owed start after the restart left the claim at generation %d after %d runtime starts; want generation %d and none",
			got.Generation, r.starts(), held.Generation)
	}

	r.pause.Store(0)
	r.afterTheRetry()
	r.runOnce()
	r.wantFinished(id, "the start once the pause ended after the restart")
	if got := r.claim(token); got.Generation != held.Generation+1 || r.starts() != 1 {
		t.Fatalf("the start after the restart left the claim at generation %d after %d runtime starts; want one start at generation %d",
			got.Generation, r.starts(), held.Generation+1)
	}
}

// A production check look's start owed through a pause meets a refusal at its claim's launch check
// once the pause is over. A judged refusal, the tree lifecycle closed under an issue out of the
// workflow, finishes the row with no start; a transient refusal keeps it, and the start runs once
// the check answers.
func TestAnOwedStartFinishesOnAJudgedRefusalAndStaysOwedOnATransientOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		refusal  error
		finishes bool
	}{
		{name: "judged", refusal: treelifecycle.ErrLifecycleClosed, finishes: true},
		{name: "transient", refusal: errors.New("the tree lifecycle store did not answer")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := checkRoot()
			r := newOwedStartRig(t, root)
			putProductionCheck(t, r.pool, r.records, openCheck(root, "a1b2c3d4"))
			r.pause.Store(7)
			queuedImplementer(t, r.sup, root)
			id := r.enqueue(record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer, Generation: root.Generation,
				CheckLook: 1, LookID: checkLookID, Task: "Production check of " + root.Key})
			r.runOnce()
			r.wantOwed(id, "the look's start a pause holds")

			r.refuseLaunches(tc.refusal)
			r.pause.Store(0)
			r.afterTheRetry()
			r.runOnce()

			if tc.finishes {
				r.wantFinished(id, "the look's start whose launch the closed lifecycle refused")
				if r.starts() != 0 {
					t.Fatalf("the refused start made %d runtime starts, want none", r.starts())
				}
				return
			}
			if got := r.row(id); !got.found || got.attempts < 2 || r.starts() != 0 {
				t.Fatalf("the start whose launch check did not answer left its row %+v after %d runtime starts; want it kept, delivered again, with no start",
					got, r.starts())
			}
			r.refuseLaunches(nil)
			r.afterTheRetry()
			r.runOnce()
			r.wantFinished(id, "the look's start once the launch check answered")
			if r.starts() != 1 {
				t.Fatalf("the start kept through the refusal made %d runtime starts, want one", r.starts())
			}
		})
	}
}
