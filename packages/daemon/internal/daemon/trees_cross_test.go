package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// crossWait bounds every wait of the cross-tree subtests.
const crossWait = 30 * time.Second

// waitsBehindTreeFacts holds testpg.Project's barrier in shared mode and the key of every tree the
// store records, in a transaction of pool's own, as facts of every tree at once would hold them
// (legion_take_trees), runs write on a goroutine of its own, and answers whether a transaction of
// write's waited behind that holder's backend (pg_blocking_pids) within testpg.BarrierWaitBound.
// Then it ends write's context and lets the keys go, and waits for write to return. A writer that
// returned while the keys were held answers false.
func waitsBehindTreeFacts(t *testing.T, pool store.TxPool, write func(context.Context) error) bool {
	t.Helper()
	ctx := context.Background()
	holder, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = holder.Rollback(context.Background())
		}
	}
	defer release()
	var held []string
	if err := holder.QueryRow(ctx, `select roots from legion_take_trees($1, '{}'::text[], '{}'::text[],
		(select coalesce(array_agg(distinct tree), array['TEST-1']) from issues), '{}'::text[], '{}'::int[], '{}'::text[], '{}'::text[], '{}'::text[],
		'{}'::text[], '{}'::text[])`,
		testpg.Project).Scan(&held); err != nil {
		t.Fatalf("hold every tree's key: %v", err)
	}
	var pid int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	writing, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- fmt.Errorf("panic: %v", p)
			}
		}()
		done <- write(writing)
	}()
	deadline := time.Now().Add(testpg.BarrierWaitBound)
	waited := false
	for !waited && time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Logf("the writer returned while every tree's key (%v) was held: %v", held, err)
			return false
		default:
		}
		if err := holder.QueryRow(ctx, `select exists (select from pg_locks where not granted and $1::int = any(pg_blocking_pids(pid)))`, pid).Scan(&waited); err != nil {
			t.Fatalf("read the waits behind the tree keys: %v", err)
		}
		if !waited {
			time.Sleep(10 * time.Millisecond)
		}
	}
	cancel()
	release()
	select {
	case err := <-done:
		t.Logf("the writer answered, once its context ended and the keys were let go: %v", err)
	case <-time.After(crossWait):
		t.Fatal("the writer did not return once its context ended and the keys were let go")
	}
	return waited
}

// crossIssue is what the cross-tree subtests read of an issue's record.
type crossIssue struct {
	tree, title string
	generation  int64
	phase       string
}

func readCrossIssue(t *testing.T, pool *store.Pool, key string) crossIssue {
	t.Helper()
	var got crossIssue
	if err := pool.QueryRow(context.Background(), `select tree, title, generation, phase from issues where key = $1`, key).Scan(
		&got.tree, &got.title, &got.generation, &got.phase); err != nil {
		t.Fatalf("read the record of %s: %v", key, err)
	}
	return got
}

// treesHeldWrite is a fact's one planted handler: it sets the title of the issue key to title, then
// waits on hold until the test lets it go (a nil hold waits on nothing).
type treesHeldWrite struct {
	key, title string
	hold       *treesHold
}

func (h treesHeldWrite) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	if h.key != "" {
		if _, err := tx.Exec(ctx, `update issues set title = $2 where key = $1`, h.key, h.title); err != nil {
			return intake.Result{}, err
		}
	}
	if h.hold != nil {
		h.hold.hold()
	}
	return intake.Result{}, nil
}

// receive is what receiveOutcome answers read as one error, a refusal among them: the callers that
// judge only whether the fact applied.
func receive(t *testing.T, what string, done <-chan factOutcome) error {
	t.Helper()
	outcome := receiveOutcome(t, what, done)
	if outcome.err == nil && outcome.result.Refusal != nil {
		return fmt.Errorf("refused: %#v", outcome.result.Refusal)
	}
	return outcome.err
}

// secondPool is a pool of pool's database apart from it, for project: facts applied on it meet
// pool's facts at the database's barrier alone, not at pool's fact gate.
func secondPool(t *testing.T, pool *store.Pool, project string) *store.Pool {
	t.Helper()
	st, err := testpg.OpenStore(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open a second store: %v", err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject(project)
	return st.Pool()
}

// treesCopyRuntime uses the copy board but sets the pool's project before driving any facts:
// a test of CAPTURE's barrier cannot rely on the fixture pool's default project.
func treesCopyRuntime(t *testing.T, pool *store.Pool, slots int) *workflowRuntime {
	t.Helper()
	w := copyRuntime(t, pool, &copyBoard{}, slots)
	w.pool.UseProject(w.dispatchProject)
	return w
}

// fallbackLines captures the runner's fallback lines (treelock.NoteFallback writes them to the
// process's default logger) until the test ends, and answers a reader of them as "<operation>
// (<reason>)". The default logger is the process's, so a test that calls it is not parallel.
func fallbackLines(t *testing.T) func() []string {
	t.Helper()
	logs := &syncBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return func() []string {
		var lines []string
		for line := range bytes.Lines([]byte(logs.String())) {
			var entry map[string]any
			if json.Unmarshal(line, &entry) != nil || entry["msg"] != "tree lock: retrying transaction" {
				continue
			}
			lines = append(lines, fallbackName(entry))
		}
		return lines
	}
}

// takeRecord records the scope kind and roots of each take of a context marked by name
// (markHold), in order.
type takeRecord struct {
	mu    sync.Mutex
	takes map[string][]string
	at    map[string]time.Time
}

func (r *takeRecord) hook(ctx context.Context, scope treelock.Scope, roots []string) error {
	name, _ := ctx.Value(holdKey{}).(string)
	if name == "" {
		return nil
	}
	kind := map[treelock.Kind]string{treelock.KindExclusive: "exclusive", treelock.KindTrees: "trees", treelock.KindNone: "none"}[scope.Kind]
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.takes == nil {
		r.takes, r.at = map[string][]string{}, map[string]time.Time{}
	}
	r.takes[name] = append(r.takes[name], fmt.Sprintf("%s %v", kind, roots))
	if _, seen := r.at[name]; !seen {
		r.at[name] = time.Now()
	}
	return nil
}

func (r *takeRecord) of(name string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.takes[name])
}

func (r *takeRecord) firstAt(name string) (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.at[name]
	return at, ok
}

// TestCrossTreeOperationsStayCorrect holds, for each operation that spans trees, that its end
// state is the state of one serial order of it and the facts it races. Each subtest names its
// interleaving and its order.
func TestCrossTreeOperationsStayCorrect(t *testing.T) {
	// Not parallel: treelock.UseHooks and the default logger are the process's.
	const tree, queued, other = "CAPTURE-1", "CAPTURE-2", "CAPTURE-3"
	adoption := intake.ChildAdoption{Tree: tree, Children: []intake.AdoptedChild{{Issue: queued, Parent: tree, Status: "todo", Seq: 4}}}

	// adoption: an adoption that moves X (a queued root, tree A = X) into tree B starts while a
	// fact of tree A holds A's key; the adoption waits for that fact, and both commit in that
	// order. The fact writes no row the adoption writes, so no row lock orders the two: only the
	// barrier does.
	t.Run("adoption", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := treesCopyRuntime(t, pool, 2)
		seedLiveTree(t, pool, tree)
		seedWaitingRoot(t, pool, queued, "B")
		held := newTreesHold()
		t.Cleanup(held.let)
		fact := applyingOutcome(t.Context(), w.pool, "test", "x-held", labelledUpdate(queued), treesHeldWrite{hold: held})
		held.await(t, "the fact of tree A")
		adopted := applyingOutcome(t.Context(), secondPool(t, pool, w.pool.Project()), "api", "waves/adopt", adoption, w.handlers...)
		testwait.Eventually(t, "the adoption to wait on the barrier or end", func() bool {
			return barrierWaiting(t, pool, w.pool.Project(), "ExclusiveLock") || len(adopted) != 0
		})
		if len(adopted) != 0 {
			t.Fatal("the adoption ended while the fact of the old tree held its key")
		}
		if got := readCrossIssue(t, pool, queued); got.tree != queued {
			t.Fatalf("%s is in tree %s while the fact of its tree is held, want %s: the adoption did not wait", queued, got.tree, queued)
		}
		held.let()
		if err := receive(t, "the fact of tree A", fact); err != nil {
			t.Fatalf("the fact of tree A: %v", err)
		}
		if err := receive(t, "the adoption", adopted); err != nil {
			t.Fatalf("the adoption: %v", err)
		}
		if got := readCrossIssue(t, pool, queued); got.tree != tree {
			t.Fatalf("%s = %+v, want it in tree %s", queued, got, tree)
		}
	})

	// moved-issue: a fact of X that arrives while the adoption holds the exclusive barrier waits
	// on the barrier, reads X's tree again after the adoption commits, takes tree B's key alone and
	// writes there. legion_take_trees resolves the scope before the barriers, to know their
	// projects, and again after the keys, so the late fact's first take ends with LGT02 and its
	// second, the same scope resolved again, holds tree B's key: the record of takes holds that one.
	// The late fact is a Dispatch event of X the record already holds (sequence 1, the record's),
	// so the parent it shows (none) moves nothing (record.Issue.Outdates); a newer event showing no
	// parent would remove the adopted parent, a move between trees, and begin exclusive (tree_move).
	t.Run("moved-issue", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := treesCopyRuntime(t, pool, 2)
		seedLiveTree(t, pool, tree)
		seedWaitingRoot(t, pool, queued, "B")
		takes := &takeRecord{}
		adopting := newTreesTakeHold(marked("adoption"))
		useTakeHolds(t, takes.hook, adopting)
		fallbacks := fallbackLines(t)
		adopted := applyingOutcome(markHold(t.Context(), "adoption"), w.pool, "api", "waves/adopt", adoption, w.handlers...)
		adopting.await(t, "the adoption")
		// The late fact runs on a pool of its own, under the copy runtime's pool's project, so it
		// meets the adoption at the database's barrier, where pg_locks shows its wait.
		lateFact := intake.DispatchIssue{Key: queued, Status: "todo", HandedOver: true, Seq: 1}
		late := applyingOutcome(markHold(t.Context(), "late"), secondPool(t, pool, w.pool.Project()), "test", "x-late", lateFact,
			treesHeldWrite{key: queued, title: "written by the late fact"})
		testwait.Eventually(t, "the late fact of X to wait on the barrier", func() bool { return barrierWaiting(t, pool, w.pool.Project(), "ShareLock") })
		adopting.let()
		if err := receive(t, "the adoption", adopted); err != nil {
			t.Fatalf("the adoption: %v", err)
		}
		if err := receive(t, "the late fact of X", late); err != nil {
			t.Fatalf("the late fact of X: %v", err)
		}
		if got := fallbacks(); slices.ContainsFunc(got, func(line string) bool { return strings.HasPrefix(line, "intake.ChildAdoption ") }) {
			t.Fatalf("the adoption fell back %v: its first attempt let the barrier go before it committed, so the late fact ran first", got)
		}
		if got := takes.of("late"); !slices.Equal(got, []string{"trees [" + tree + "]"}) {
			t.Fatalf("the late fact of X took %v, want tree %s's key alone: it read X's tree before the adoption committed; fallbacks %v",
				got, tree, fallbacks())
		}
		if got := readCrossIssue(t, pool, queued); got.tree != tree || got.title != "written by the late fact" {
			t.Fatalf("%s = %+v, want it in tree %s with the late fact's write", queued, got, tree)
		}
	})

	// pause-start: a pause and a start authorization (AdmitClaim) of a claim of tree B, forced in
	// both orders by holding the first after its take. Admitted first, the claim is among those
	// the pause asks to stop; paused first, the start is authorized only after the pause committed
	// and the claim is not among them, so it meets the open pause. Either way no start escapes it.
	for _, pauseFirst := range []bool{false, true} {
		name := "pause-start/the start first"
		if pauseFirst {
			name = "pause-start/the pause first"
		}
		t.Run(name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			pool.UseProject(testpg.Project)
			// The pause and the start run on two stores of the one database, as two daemons'
			// writers would, so they meet at its barrier, where pg_locks shows the second's wait,
			// and not at one pool's fact gate.
			stores := make([]*store.Store, 2)
			for i := range stores {
				opened, err := testpg.OpenStore(t.Context(), pool.Config().ConnString())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(opened.Close)
				opened.Pool().UseProject(testpg.Project)
				stores[i] = opened
			}
			st := stores[0]
			token, err := claim.ProjectToken(testpg.Project)
			if err != nil {
				t.Fatal(err)
			}
			// The claim's tree is of the pool's project, as a daemon's claims are of its own: an
			// exclusive write holds its own project's barrier alone (spec R2).
			root := testpg.Project + "-1"
			if _, err := st.OpenTreeLifecycle(t.Context(), token, root, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			started := supervise.Claim{Token: claim.Token("legion-" + token + "-" + strings.ToLower(root) + "-implementer"), Project: token, Tree: root, Issue: root,
				Role: claim.RoleImplementer, State: supervise.StateQueued}
			first, second := "admit", "pause"
			if pauseFirst {
				first, second = "pause", "admit"
			}
			hold := newTreesTakeHold(marked(first))
			useTakeHolds(t, nil, hold)
			var stops []store.PauseStopClaim
			storeOf := map[string]*store.Store{first: stores[0], second: stores[1]}
			pauseOp := func(ctx context.Context) error {
				var err error
				_, stops, err = storeOf["pause"].Pause(ctx, store.PauseRequest{Project: testpg.Project, By: store.PauseActor{Kind: store.PauseByOperator},
					Reason: "pause-start", At: time.Now(), StopRow: pause.StopRow})
				return err
			}
			admit := func(ctx context.Context) error {
				_, err := storeOf["admit"].AdmitClaim(ctx, started)
				return err
			}
			run := map[string]func(context.Context) error{"admit": admit, "pause": pauseOp}
			done := map[string]chan factOutcome{"admit": make(chan factOutcome, 1), "pause": make(chan factOutcome, 1)}
			for _, op := range []string{first, second} {
				if op == second {
					hold.await(t, "the "+first)
				}
				go func() { done[op] <- factOutcome{err: run[op](markHold(t.Context(), op))} }()
			}
			// The second waits on the barrier the first holds; where nothing orders them it ends
			// while the first is held, and the outcome below shows what that cost.
			testwait.Eventually(t, "the "+second+" to wait on the barrier or to end", func() bool {
				return barrierWaiting(t, pool, testpg.Project, "ExclusiveLock") || len(done[second]) > 0
			})
			hold.let()
			for _, op := range []string{first, second} {
				if err := receive(t, "the "+op, done[op]); err != nil {
					t.Fatalf("the %s: %v", op, err)
				}
			}
			stopped := slices.ContainsFunc(stops, func(stop store.PauseStopClaim) bool { return stop.Claim == started.Token })
			if stopped == pauseFirst {
				t.Fatalf("the pause asks to stop %v; the claim admitted %s is among them: %t, want %t", stops, map[bool]string{true: "after it", false: "before it"}[pauseFirst],
					stopped, !pauseFirst)
			}
		})
	}

	// grant-last-slot: two facts of two different trees each lead to an admission grant with one
	// slot left; one grant takes it and the other waits in the line, so the slots stay within the
	// cap. And a grant binds the granted tree at its current generation: a fact of that tree that
	// moves it to a new generation holds its key while the grant waits for the exclusive barrier,
	// and the grant then binds the new generation.
	//
	// The grants race: the two trees' Dispatch facts record them waiting, and two admission passes
	// (controller ticks), on two pools so they meet at the database's barrier, each find a slot to
	// grant. The first is held after its take, holding the barrier exclusive and having read
	// nothing; the second asks for the barrier and waits, which pg_locks shows. Then the first
	// grants the slot and commits, and the second, reading the cap once it holds the barrier,
	// finds it full. The Dispatch project serves no delivery-rank route, so a pass promotes the
	// line in its stored order with no rank read (record.RankReasonNoRoute). The negative control
	// lets the grant count the slots from a read made before it holds the exclusive barrier: the
	// second pass then counts the slot free that the first took, and the slots pass the cap.
	t.Run("grant-last-slot", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := treesCopyRuntime(t, pool, 1)
		seedWaitingRoot(t, pool, queued, "A")
		seedTickMirror(t, pool, queued, "todo", 1)
		seedWaitingRoot(t, pool, other, "B")
		seedTickMirror(t, pool, other, "todo", 1)
		var dones []<-chan factOutcome
		for _, key := range []string{queued, other} {
			dones = append(dones, applyingOutcome(t.Context(), w.pool, "dispatch", "todo-"+key, intake.DispatchIssue{Key: key, Seq: 2, Type: "issue.updated",
				Status: "todo", Title: key, Rank: map[string]string{queued: "A", other: "B"}[key], ResolvedRepo: "acme/widgets", HandedOver: true}, w.handlers...))
		}
		for _, done := range dones {
			if err := receive(t, "a fact of a waiting tree", done); err != nil {
				t.Fatalf("a fact of a waiting tree: %v", err)
			}
		}
		if slotted := tickSlotted(t, pool); len(slotted) != 0 {
			t.Fatalf("slots = %v before any pass ran, want none", slotted)
		}
		// Dispatch serves the project no delivery-rank route, so a pass moves the line in its stored
		// order with no rank read (record.RankReasonNoRoute), whatever the facts above stored.
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutRankState(ctx, tx, "CAPTURE",
				record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: time.Now()}})
		}); err != nil {
			t.Fatalf("seed the rank state of a Dispatch with no delivery-rank route: %v", err)
		}
		held := newTreesTakeHold(marked("first pass"))
		useTakeHolds(t, nil, held)
		first := applyingOutcome(markHold(t.Context(), "first pass"), w.pool, "controller", "tick-first", intake.ControllerTick{}, w.handlers...)
		held.await(t, "the first pass")
		second := applyingOutcome(t.Context(), secondPool(t, pool, w.pool.Project()), "controller", "tick-second", intake.ControllerTick{}, w.handlers...)
		testwait.Eventually(t, "the second pass to wait on the barrier, or to end", func() bool {
			return barrierWaiting(t, pool, w.pool.Project(), "ExclusiveLock") || len(second) > 0
		})
		waited := len(second) == 0
		held.let()
		for name, done := range map[string]<-chan factOutcome{"the first pass": first, "the second pass": second} {
			if err := receive(t, name, done); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if slotted := tickSlotted(t, pool); !slices.Equal(slotted, []string{queued}) {
			t.Fatalf("slots = %v with a cap of 1 and two passes racing, want %s alone: two grants took the last slot, or none was made", slotted, queued)
		}
		if !waited {
			t.Fatal("the second pass ended while the first held the barrier")
		}
	})
	t.Run("grant-last-slot/the stale generation", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := treesCopyRuntime(t, pool, 1)
		seedWaitingRoot(t, pool, queued, "A")
		seedTickMirror(t, pool, queued, "todo", 1)
		// The fact that moves the generation is held after its take and before its write, so it
		// holds the tree's key and no row lock: only the key orders the grant behind it.
		held := newTreesTakeHold(marked("bump"))
		useTakeHolds(t, nil, held)
		bump := applyingOutcome(markHold(t.Context(), "bump"), w.pool, "test", "x-generation", labelledUpdate(queued), generationBump{key: queued})
		held.await(t, "the fact that moves the granted tree's generation")
		// The grant comes of a Dispatch fact of the granted tree, run on a pool of its own so it
		// meets the held fact at the database alone: it waits for the tree's key, so it has not
		// committed while that fact is held.
		granted := applyingOutcome(t.Context(), secondPool(t, pool, w.pool.Project()), "dispatch", "grant", intake.DispatchIssue{Key: queued, Seq: 2,
			Type: "issue.updated", Status: "todo", Title: queued, Rank: "A", ResolvedRepo: "acme/widgets", HandedOver: true}, w.handlers...)
		testwait.Eventually(t, "the grant to wait on the tree key or barrier, or end", func() bool {
			return treeKeyWaiting(t, pool, queued) || barrierWaiting(t, pool, w.pool.Project(), "ExclusiveLock") || len(granted) != 0
		})
		var committed bool
		if err := pool.QueryRow(t.Context(), `select exists (select 1 from processed_events where source = 'dispatch' and event_id = 'grant')`).Scan(&committed); err != nil {
			t.Fatal(err)
		}
		if committed || len(granted) != 0 {
			t.Fatal("the grant ended while the fact that moves the granted tree's generation was held")
		}
		held.let()
		if err := receive(t, "the fact that moves the generation", bump); err != nil {
			t.Fatalf("the fact that moves the generation: %v", err)
		}
		if err := receive(t, "the grant", granted); err != nil {
			t.Fatalf("the grant: %v", err)
		}
		drainFixtureRank(t, w.pool, w.admission, w.dispatch, w.handlers...)
		got := readCrossIssue(t, pool, queued)
		if got.generation != 2 {
			t.Fatalf("%s = %+v after the grant, want generation 2: the grant bound the generation it read before the fact that moved it committed", queued, got)
		}
		if slotted := tickSlotted(t, pool); !slices.Equal(slotted, []string{queued}) {
			t.Fatalf("slots = %v, want %s granted", slotted, queued)
		}
	})

	// no-upgrade: two facts, of trees A and B, each write the other tree's issue; each ends its
	// transaction on the write fence and runs again exclusive, and both commit with no deadlock.
	t.Run("no-upgrade", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := treesCopyRuntime(t, pool, 2)
		seedWaitingRoot(t, pool, queued, "A")
		seedWaitingRoot(t, pool, other, "B")
		takes := &takeRecord{}
		useTakeHolds(t, takes.hook)
		fallbacks := fallbackLines(t)
		meeting := newRendezvous(2)
		var dones []<-chan factOutcome
		for _, pair := range [][2]string{{queued, other}, {other, queued}} {
			name := "fact of " + pair[0]
			dones = append(dones, applyingOutcome(markHold(t.Context(), name), w.pool, "test", name, labelledUpdate(pair[0]),
				crossWrite{own: pair[0], other: pair[1], meeting: meeting}))
		}
		for _, done := range dones {
			if err := receive(t, "a fact that writes the other tree", done); err != nil {
				t.Fatalf("a fact that writes the other tree: %v", err)
			}
		}
		for _, key := range []string{queued, other} {
			if got := readCrossIssue(t, pool, key); got.title != "written across" {
				t.Fatalf("%s = %+v, want the other fact's write", key, got)
			}
		}
		got := fallbacks()
		slices.Sort(got)
		if want := []string{"intake.DispatchIssue (fence)", "intake.DispatchIssue (fence)"}; !slices.Equal(got, want) {
			t.Fatalf("fallbacks %v, want each fact's one, for the fence; takes %v and %v", got, takes.of("fact of "+queued), takes.of("fact of "+other))
		}
	})

	// resting: a registration of a step of tree B whose basis is the approval of X in tree A, and
	// the sign-off of X, each held in turn after its handlers while the other waits; exactly one is
	// refused, as one serial order refuses it (restingRun). The three runs: A and B in one project;
	// B in another project with an exclusive sign-off of A's; B in another project with a
	// registration that falls back and runs exclusive of B's project, keeping A's.
	for _, variant := range restingVariants {
		for _, registrationFirst := range []bool{true, false} {
			order := "the sign-off first"
			if registrationFirst {
				order = "the registration first"
			}
			t.Run("resting/"+variant.name+"/"+order, func(t *testing.T) { restingRun(t, variant, registrationFirst) })
		}
	}

	// unnamed-write: an exclusive operation of INFRA writes a pull request of BET's tree that it
	// does not name while a shared fact of BET holds that tree; it runs again holding BET's barrier,
	// and no write is lost (unnamedWriteRun).
	t.Run("unnamed-write", unnamedWriteRun)

	// writers: each writer R3 names races a fact of every tree the store records at once: facts
	// that hold every tree's key under the shared barrier, and the writer's transaction waits
	// behind them, so the two never interleave and neither write is lost. The one writer that
	// takes no tree key, the record of a redelivered fact (recordDuplicate, treelock.None), writes
	// no row of a tree, only the fact's mark, and returns while they are held.
	for _, row := range writerRows {
		t.Run("writers/"+row.name, func(t *testing.T) {
			pool, write := row.prepare(t)
			waits := !strings.Contains(row.name, "(recordDuplicate)")
			if got := waitsBehindTreeFacts(t, pool, write); got != waits {
				t.Errorf("%s waited for the facts holding every tree's key: %t, want %t", row.name, got, waits)
			}
		})
	}

	// not-starved: while facts of other trees keep arriving, an exclusive operation holds the
	// barrier within 5 s of its request (the chosen bound of c-cross-tree-conflict).
	t.Run("not-starved", func(t *testing.T) {
		r := newTreesRig(t, 4, phase.Implementing)
		takes := &takeRecord{}
		useTakeHolds(t, takes.hook)
		r.boot(nil)
		stop := make(chan struct{})
		var published sync.WaitGroup
		published.Go(func() {
			for n := 2; ; n++ {
				select {
				case <-stop:
					return
				case <-time.After(20 * time.Millisecond):
				}
				r.publishIssue(r.roots[n%len(r.roots)], "in_progress")
			}
		})
		time.Sleep(time.Second)
		asked := time.Now()
		adopted := adoptOutside(r, "exclusive")
		err := receive(t, "the exclusive operation", adopted)
		close(stop)
		published.Wait()
		if err != nil {
			t.Fatalf("the exclusive operation: %v", err)
		}
		held, ok := takes.firstAt("exclusive")
		if !ok {
			t.Fatal("the exclusive operation's take was never recorded")
		}
		if waited := held.Sub(asked); waited > 5*time.Second {
			t.Fatalf("the exclusive operation held the barrier %s after its request, want within 5s", waited.Round(time.Millisecond))
		}
	})
}

// labelledUpdate is a Dispatch update of key in todo that carries the legion label: a fact that
// takes key's tree (intake.ScopeOf), where an update without the label runs exclusive.
func labelledUpdate(key string) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, Status: "todo", HandedOver: true}
}

// generationBump is a fact's one planted handler: it moves the issue key to its next generation.
type generationBump struct {
	key string
}

func (g generationBump) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	_, err := tx.Exec(ctx, `update issues set generation = generation + 1 where key = $1`, g.key)
	return intake.Result{}, err
}

// crossWrite is a fact's one planted handler that writes another tree: it waits until both facts
// of the no-upgrade subtest have taken their keys (meeting, once each), then sets the title of the
// issue other. A write the fence refuses ends the attempt, and the runner runs the fact again
// exclusive, where it meets nobody.
type crossWrite struct {
	own, other string
	meeting    *rendezvous
}

func (c crossWrite) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	c.meeting.meet(c.own)
	_, err := tx.Exec(ctx, `update issues set title = 'written across' where key = $1`, c.other)
	return intake.Result{}, err
}
