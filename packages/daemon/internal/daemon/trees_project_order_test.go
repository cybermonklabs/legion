package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// projectOrderBound is how soon after its start each transaction of the cross-project order test
// commits, a bound chosen for that check.
const projectOrderBound = 10 * time.Second

// advisoryLock is one advisory lock of a backend as pg_locks shows it.
type advisoryLock struct {
	classid, objid int64
	objsubid       int
	granted        bool
	mode           string
}

// orderRank places a lock in the one order every transaction takes its locks in: the project
// barriers first (namespace 1208004), by their keys ascending; then the key every exclusive holder
// shares (legion.apply_fact, a single bigint key); then the tree and issue keys (namespace 1208003),
// by their keys ascending. A key is the int4 PostgreSQL's hashtext gave, which pg_locks shows as an
// unsigned objid.
func (l advisoryLock) orderRank() (int, int64) {
	key := l.objid
	if key >= 1<<31 {
		key -= 1 << 32
	}
	switch {
	case l.objsubid == 2 && l.classid == 1208004:
		return 0, key
	case l.objsubid == 1:
		return 1, key
	case l.objsubid == 2 && l.classid == 1208003:
		return 2, key
	}
	return 3, key
}

// before says whether l comes before m in the one order.
func (l advisoryLock) before(m advisoryLock) bool {
	lr, lk := l.orderRank()
	mr, mk := m.orderRank()
	return lr < mr || (lr == mr && lk < mk)
}

func (l advisoryLock) String() string {
	rank, key := l.orderRank()
	name := map[int]string{0: "barrier", 1: "legion.apply_fact", 2: "tree key", 3: "other"}[rank]
	return fmt.Sprintf("%s %d %s", name, key, l.mode)
}

// orderSampler reads pg_locks every 10 ms while a case runs, and judges each waiting advisory
// request of a backend of the test's database: it must be for a lock that comes after every
// advisory lock that backend holds, in the one order (advisoryLock.before). It counts the waits
// it saw, so a case in which it saw none fails as a sampler that saw nothing.
type orderSampler struct {
	pool       *store.Pool
	mu         sync.Mutex
	waits      int
	violations []string
	stop       chan struct{}
	done       chan struct{}
}

func startOrderSampler(t *testing.T, pool *store.Pool) *orderSampler {
	t.Helper()
	s := &orderSampler{pool: pool, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
			}
			s.sample()
		}
	}()
	t.Cleanup(s.end)
	return s
}

func (s *orderSampler) sample() {
	rows, err := s.pool.Query(context.Background(), `select pid, classid::bigint, objid::bigint, objsubid::int, granted, mode from pg_locks
		where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())`)
	if err != nil {
		return
	}
	byPID := map[int32][]advisoryLock{}
	for rows.Next() {
		var pid int32
		var lock advisoryLock
		if rows.Scan(&pid, &lock.classid, &lock.objid, &lock.objsubid, &lock.granted, &lock.mode) == nil {
			byPID[pid] = append(byPID[pid], lock)
		}
	}
	rows.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	for pid, locks := range byPID {
		for _, waiting := range locks {
			if waiting.granted {
				continue
			}
			s.waits++
			for _, held := range locks {
				if held.granted && !held.before(waiting) {
					s.violations = append(s.violations, fmt.Sprintf("backend %d waits on %s while it holds %s", pid, waiting, held))
				}
			}
		}
	}
}

// end stops the sampler.
func (s *orderSampler) end() {
	select {
	case <-s.stop:
	default:
		close(s.stop)
	}
	<-s.done
}

// awaitSampled waits, within crossWait, until the sampler has judged n waiting requests, so a
// wait the test confirmed in pg_locks is judged before the test lets its holder go.
func (s *orderSampler) awaitSampled(t *testing.T, n int) {
	t.Helper()
	testwait.WithinPolling(t, crossWait, 10*time.Millisecond, fmt.Sprintf("the sampler to judge %d waits", n), func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.waits >= n
	})
}

func (s *orderSampler) judge(t *testing.T, what string) {
	t.Helper()
	s.end()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waits == 0 {
		t.Errorf("%s: the sampler saw no waiting request in pg_locks, so it judged nothing", what)
	}
	if len(s.violations) != 0 {
		t.Errorf("%s: %d waits out of the one order, the first %v", what, len(s.violations), s.violations[:min(len(s.violations), 5)])
	}
}

// projectOrderWorld is one database that projects INFRA and BET share, and every fact the test
// applied, with its start, end and outcome. Each fact applies on a store pool of its own, of its
// project's: two facts of one pool would meet first at that pool's fact gate, where pg_locks shows
// no wait, and the facts of this test must meet only at PostgreSQL's locks.
type projectOrderWorld struct {
	t     *testing.T
	pool  *store.Pool
	mu    sync.Mutex
	facts []*timedFact
}

// timedFact is one fact the test applied: its name, when it started and ended, and its outcome.
type timedFact struct {
	name    string
	started time.Time
	ended   time.Time
	outcome factOutcome
	done    chan struct{}
}

// newProjectOrderWorld records each issue key, a root of its key's project in a tree of its own.
func newProjectOrderWorld(t *testing.T, issues ...string) *projectOrderWorld {
	t.Helper()
	pool := isolatedOutboxPool(t)
	w := &projectOrderWorld{t: t, pool: pool}
	records := record.NewStore()
	for _, key := range issues {
		putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: projectOf(key), Title: key, Phase: phase.Planning, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: key, HandedOver: true, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo})
	}
	return w
}

// apply applies fact through intake.ApplyFact on a pool of its own of project, on a goroutine of
// its own.
func (w *projectOrderWorld) apply(name, project string, fact intake.Fact, handlers ...intake.Handler) *timedFact {
	pool := secondPool(w.t, w.pool, project)
	f := &timedFact{name: name, started: time.Now(), done: make(chan struct{})}
	w.mu.Lock()
	w.facts = append(w.facts, f)
	w.mu.Unlock()
	outcome := applyingOutcome(w.t.Context(), pool, "trees-test", name, fact, handlers...)
	go func() {
		f.outcome = <-outcome
		f.ended = time.Now()
		close(f.done)
	}()
	return f
}

// finish waits for every fact applied and fails on one that erred, was refused, or took longer
// than projectOrderBound from its start to its end.
func (w *projectOrderWorld) finish() {
	w.t.Helper()
	w.mu.Lock()
	facts := slices.Clone(w.facts)
	w.mu.Unlock()
	for _, f := range facts {
		select {
		case <-f.done:
		case <-time.After(crossWait):
			w.t.Fatalf("%s did not end", f.name)
		}
		if f.outcome.err != nil || f.outcome.result.Refusal != nil {
			w.t.Errorf("%s: %+v, %v", f.name, f.outcome.result.Refusal, f.outcome.err)
		}
		if took := f.ended.Sub(f.started); took > projectOrderBound {
			w.t.Errorf("%s committed %s after its start, want within %s", f.name, took.Round(time.Millisecond), projectOrderBound)
		}
	}
}

// waiters are the backends of the world's database that wait on an advisory lock, with the lock.
func (w *projectOrderWorld) waiters() map[int32]string {
	w.t.Helper()
	rows, err := w.pool.Query(context.Background(), `select pid, classid::bigint || '/' || objid::bigint || ' ' || mode from pg_locks
		where locktype = 'advisory' and not granted and database = (select oid from pg_database where datname = current_database())`)
	if err != nil {
		w.t.Fatalf("read the waits: %v", err)
	}
	defer rows.Close()
	got := map[int32]string{}
	for rows.Next() {
		var pid int32
		var lock string
		if err := rows.Scan(&pid, &lock); err != nil {
			w.t.Fatal(err)
		}
		got[pid] = lock
	}
	return got
}

// awaitWaiters waits, within crossWait, until n backends wait on an advisory lock, and answers the
// waiters; at the bound it fails naming the waiters it saw and each fact that has ended.
func (w *projectOrderWorld) awaitWaiters(n int, what string) map[int32]string {
	w.t.Helper()
	var got map[int32]string
	for deadline := time.Now().Add(crossWait); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if got = w.waiters(); len(got) >= n {
			return got
		}
	}
	w.mu.Lock()
	var ended []string
	for _, f := range w.facts {
		select {
		case <-f.done:
			ended = append(ended, fmt.Sprintf("%s: %+v, %v", f.name, f.outcome.result.Refusal, f.outcome.err))
		default:
		}
	}
	w.mu.Unlock()
	var locks []string
	if err := w.pool.QueryRow(context.Background(), `select coalesce(array_agg(pid || ' ' || classid::bigint || '/' || objid::bigint || '/' || objsubid || ' ' || mode || ' ' || granted
		order by pid), '{}') from pg_locks where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())`).Scan(&locks); err != nil {
		locks = []string{err.Error()}
	}
	w.t.Fatalf("%s: %d backends wait (%v), want %d; facts ended: %v; advisory locks: %v", what, len(got), got, n, ended, locks)
	return nil
}

// barriersOf is each barrier of INFRA and BET that backend pid holds or waits on, as
// "<project> <mode> <granted>".
func (w *projectOrderWorld) barriersOf(pid int32) []string {
	w.t.Helper()
	var got []string
	if err := w.pool.QueryRow(context.Background(), `select coalesce(array_agg(p.name || ' ' || l.mode || ' ' || l.granted order by p.name), '{}')
		from pg_locks l join unnest(array['BET', 'INFRA']) p(name) on l.objid::bigint = (hashtext(p.name)::bigint & 4294967295)
		where l.pid = $1 and l.locktype = 'advisory' and l.classid = 1208004 and l.objsubid = 2`, pid).Scan(&got); err != nil {
		w.t.Fatalf("read the barriers of %d: %v", pid, err)
	}
	return got
}

// registrationOn is a registration of a step of root whose basis is the approval of ancestor, an
// issue of another project: a fact that holds ancestor's tree and its issue key beside root's
// (intake.ScopeOf), and so the barriers of both projects.
func registrationOn(root, ancestor string) intake.GateRegistered {
	return intake.GateRegistered{Issue: root, ArtifactID: "artifact-" + strings.ToLower(root), Version: 1,
		Basis: &record.GateBasis{Issue: ancestor, ArtifactID: "artifact-" + strings.ToLower(ancestor), Version: 1}}
}

// pidHold is a fact's last planted handler: it records its transaction's backend, then holds there
// until the test lets it go.
type pidHold struct {
	hold *treesHold
	pid  *atomic.Int32
}

func (h pidHold) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	var pid int32
	if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
		return intake.Result{}, err
	}
	h.pid.Store(pid)
	h.hold.hold()
	return intake.Result{}, nil
}

// heldFact applies fact on project's pool held after its handlers, and answers its backend once it
// is held, and the hold.
func (w *projectOrderWorld) heldFact(name, project string, fact intake.Fact) (int32, *treesHold) {
	w.t.Helper()
	hold := newTreesHold()
	w.t.Cleanup(hold.let)
	var pid atomic.Int32
	w.apply(name, project, fact, pidHold{hold: hold, pid: &pid})
	hold.await(w.t, name)
	return pid.Load(), hold
}

// Projects INFRA and BET share one database, and each applies its facts through intake.ApplyFact on
// store pools of its own, one for each fact, so the transactions meet only at PostgreSQL's locks
// (projectOrderWorld) and every wait is one pg_locks shows. Each project's
// shared fact is a registration of a step whose basis is an issue of the other project
// (GateRegistered), which holds the barriers of both projects. Each project's two exclusive
// operations are an admission pass (ControllerTick), which names no tree, and a registration of the
// same kind whose planted write outside its held trees makes it fall back after its shared attempt,
// so it runs again as an exclusive operation that keeps the other project. Three cases are forced
// with holds, each wait confirmed in pg_locks before the next fact is delivered or a held one let go:
//
//   - two shared facts: the two shared registrations, one of each project, whose trees overlap:
//     while one is held, the other holds both barriers in shared mode and waits on the shared tree's
//     key; both commit.
//   - exclusive operations against the other project's shared fact: one project's shared
//     registration is held; the other project's admission pass and exclusive registration ask for
//     their barriers, and that project's shared registration follows them; then the held fact is let
//     go. The case runs again with the projects exchanged.
//   - two exclusive operations that resolve each other's trees: a shared fact of each project is
//     held; the two exclusive registrations, met after their shared attempts so both run again
//     exclusive, ask for their barriers and both wait; the held facts are let go one after the other.
//
// In every case each transaction commits within 10 s of its start and none falls back for, or ends
// with, SQLSTATE 40P01; a sampler of pg_locks finds at least one waiting request, and every waiting
// request comes after every advisory lock its backend holds, in the one order: the barriers by their
// keys, then legion.apply_fact, then the tree keys by theirs.
//
// The negative controls: each transaction takes its own project's barrier first and the other's
// after it, so in the third case each exclusive registration holds its own barrier and waits on the
// other's, the sampler finds the wait out of order, and PostgreSQL ends one with 40P01 or the bound
// passes; and a shared fact takes its tree keys before its barriers, so in the second case the
// following shared registration holds its keys while it waits on a barrier behind the exclusive
// requests, and the sampler finds that wait.
func TestTwoProjectsTakeTheirBarriersInOneOrder(t *testing.T) {
	// Not parallel: the default logger, where the runner logs its fallbacks, is the process's.
	t.Run("two shared facts", func(t *testing.T) {
		w := newProjectOrderWorld(t, "INFRA-2", "BET-1", "BET-2")
		fallbacks := fallbackLines(t)
		sampler := startOrderSampler(t, w.pool)
		infra, hold := w.heldFact("INFRA's registration", "INFRA", registrationOn("INFRA-2", "BET-1"))
		w.apply("BET's registration", "BET", registrationOn("BET-2", "INFRA-2"))
		var bet int32
		for pid := range w.awaitWaiters(1, "BET's registration to wait on INFRA-2's key") {
			bet = pid
		}
		for name, pid := range map[string]int32{"INFRA's held registration": infra, "BET's waiting registration": bet} {
			if got, want := w.barriersOf(pid), []string{"BET ShareLock true", "INFRA ShareLock true"}; !slices.Equal(got, want) {
				t.Errorf("%s holds barriers %v, want %v", name, got, want)
			}
		}
		sampler.awaitSampled(t, 1)
		hold.let()
		w.finish()
		sampler.judge(t, "two shared facts")
		judgeNoDeadlock(t, fallbacks())
	})
	for _, pair := range [][2]string{{"INFRA", "BET"}, {"BET", "INFRA"}} {
		held, other := pair[0], pair[1]
		t.Run("exclusive operations against "+held+"'s shared fact", func(t *testing.T) {
			w := newProjectOrderWorld(t, held+"-1", held+"-2", held+"-5", other+"-1", other+"-2", other+"-3", other+"-4")
			fallbacks := fallbackLines(t)
			sampler := startOrderSampler(t, w.pool)
			heldPID, hold := w.heldFact(held+"'s registration", held, registrationOn(held+"-2", other+"-1"))
			w.apply(other+"'s admission pass", other, intake.ControllerTick{})
			t.Logf("%s's registration, backend %d, holds %v; waiting: %v", held, heldPID, w.barriersOf(heldPID),
				w.awaitWaiters(1, other+"'s admission pass to wait on "+other+"'s barrier"))
			w.apply(other+"'s exclusive registration", other, registrationOn(other+"-3", held+"-1"),
				treesHeldWrite{key: other + "-4", title: "written outside the held trees"})
			w.awaitWaiters(2, other+"'s exclusive registration to wait on a barrier")
			w.apply(other+"'s shared registration", other, registrationOn(other+"-2", held+"-5"))
			w.awaitWaiters(3, other+"'s shared registration to wait on a barrier")
			sampler.awaitSampled(t, 3)
			hold.let()
			w.finish()
			sampler.judge(t, "exclusive operations against "+held+"'s shared fact")
			judgeNoDeadlock(t, fallbacks())
			if got := fallbacks(); !slices.Equal(got, []string{"intake.GateRegistered (fence)"}) {
				t.Errorf("fallbacks %v, want the exclusive registration's one, for the fence", got)
			}
		})
	}
	t.Run("two exclusive operations that resolve each other's trees", func(t *testing.T) {
		w := newProjectOrderWorld(t, "INFRA-2", "INFRA-3", "INFRA-4", "INFRA-5", "INFRA-6", "BET-1", "BET-2", "BET-3", "BET-4", "BET-6")
		fallbacks := fallbackLines(t)
		sampler := startOrderSampler(t, w.pool)
		_, holdINFRA := w.heldFact("INFRA's shared registration", "INFRA", registrationOn("INFRA-2", "BET-1"))
		_, holdBET := w.heldFact("BET's shared registration", "BET", registrationOn("BET-2", "INFRA-5"))
		// Each exclusive registration's planted write meets the other's before it writes, so both
		// shared attempts are taken before either asks for a barrier exclusive.
		meeting := newRendezvous(2)
		w.apply("INFRA's exclusive registration", "INFRA", registrationOn("INFRA-3", "BET-6"),
			crossWrite{own: "INFRA's exclusive registration", other: "INFRA-4", meeting: meeting})
		w.apply("BET's exclusive registration", "BET", registrationOn("BET-3", "INFRA-6"),
			crossWrite{own: "BET's exclusive registration", other: "BET-4", meeting: meeting})
		testwait.WithinPolling(t, crossWait, 10*time.Millisecond, "both exclusive registrations to wait on a barrier exclusive", func() bool {
			n := 0
			for _, lock := range w.waiters() {
				if strings.HasSuffix(lock, " ExclusiveLock") {
					n++
				}
			}
			return n == 2
		})
		if together, arrived := meeting.wereTogether(); !together {
			t.Fatalf("the exclusive registrations' shared attempts never met: %v", arrived)
		}
		sampler.awaitSampled(t, 2)
		holdINFRA.let()
		w.awaitFact("INFRA's shared registration")
		holdBET.let()
		w.finish()
		sampler.judge(t, "two exclusive operations that resolve each other's trees")
		judgeNoDeadlock(t, fallbacks())
	})
}

// awaitFact waits for the fact named name to end.
func (w *projectOrderWorld) awaitFact(name string) {
	w.t.Helper()
	w.mu.Lock()
	i := slices.IndexFunc(w.facts, func(f *timedFact) bool { return f.name == name })
	w.mu.Unlock()
	if i < 0 {
		w.t.Fatalf("no fact %s", name)
	}
	select {
	case <-w.facts[i].done:
	case <-time.After(crossWait):
		w.t.Fatalf("%s did not end", name)
	}
}

// judgeNoDeadlock fails on a fallback for a deadlock (SQLSTATE 40P01).
func judgeNoDeadlock(t *testing.T, fallbacks []string) {
	t.Helper()
	for _, line := range fallbacks {
		if strings.HasSuffix(line, "(deadlock)") {
			t.Errorf("a transaction ended with SQLSTATE 40P01 and ran again: fallbacks %v", fallbacks)
			return
		}
	}
}
