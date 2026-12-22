package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// pushTo matches a push to branch.
func pushTo(branch string) func(intake.Fact) bool {
	return func(fact intake.Fact) bool {
		push, ok := fact.(intake.Push)
		return ok && push.Branch == branch
	}
}

// basePushTo matches a base push of branch.
func basePushTo(branch string) func(intake.Fact) bool {
	return func(fact intake.Fact) bool {
		push, ok := fact.(intake.BasePush)
		return ok && push.Branch == branch
	}
}

// heldLocks is what pid holds while a fact is held: the barrier's modes, whether it holds
// legion.apply_fact, and the tree keys of the rig's roots.
func (r *treesRig) heldLocks(pid int32) string {
	barrier, applyFact := r.lockModes(pid)
	return fmt.Sprintf("barrier %v, legion.apply_fact %v, tree keys %v", barrier, applyFact, r.treeKeysOf(pid))
}

// A push to an issue's branch, legion/<KEY>, takes the shared barrier and KEY's tree key only.
func TestAnIssueBranchPushRunsOnItsTree(t *testing.T) {
	// Not parallel: a daemon's boot sets the process's one fact scope (treelock.UseSerial).
	r := newTreesRig(t, 2, phase.Implementing)
	a := r.roots[0]
	branch := claim.IssueBranch(a.key)
	hold := newTreesFactHold(pushTo(branch))
	r.boot(func(o *overrides) { o.afterFactHandlers = afterFactHolds(t, hold) })

	push := r.publishPush(branch, a.head, strings.Repeat("b", 40))
	hold.await(t, "the push to "+branch)
	pid := r.heldPID(a.key)
	if got, want := r.heldLocks(pid), fmt.Sprintf("barrier [ShareLock granted], legion.apply_fact false, tree keys [%s]", a.key); got != want {
		t.Fatalf("the push holds %s; want %s", got, want)
	}
	hold.let()
	r.awaitApplied("github", push)
}

// A push to a branch that is no issue's and that no issue links, main here, with an open recorded
// pull request based on it, is a base push whose first attempt, with no tree, finds that pull
// request in its transaction (treelock.ErrConditionFailed), so the attempt that commits takes the
// barrier exclusive with legion.apply_fact.
func TestABasePushRunsExclusive(t *testing.T) {
	// Not parallel: a daemon's boot sets the process's one fact scope (treelock.UseSerial).
	r := newTreesRig(t, 2, phase.Implementing)
	hold := newTreesFactHold(basePushTo("main"))
	r.boot(func(o *overrides) { o.afterFactHandlers = afterFactHolds(t, hold) })

	push := r.publishPush("main", strings.Repeat("a", 40), strings.Repeat("c", 40))
	hold.await(t, "the base push of main")
	var pid int32
	testwait.Eventually(r.t, "no backend holds the barrier exclusive", func() bool {
		pid = r.barrierHolder("ExclusiveLock")
		return pid != 0
	})
	if got := r.heldLocks(pid); got != "barrier [ExclusiveLock granted], legion.apply_fact true, tree keys []" {
		t.Fatalf("the base push holds %s; want the barrier exclusive and legion.apply_fact", got)
	}
	hold.let()
	r.awaitApplied("github", push)
	if got := r.fallbacks(); !slices.Equal(got, []string{"intake.BasePush (condition)"}) {
		t.Fatalf("fallbacks %v; want the base push's one, for the pull requests based on main", got)
	}
}

// A push to the branch of an issue the record does not hold writes nothing, since no recorded
// pull request is on that branch, so it takes the shared barrier and no tree key.
func TestAPushToAnUnrecordedIssuesBranchTakesNoTree(t *testing.T) {
	// Not parallel: a daemon's boot sets the process's one fact scope (treelock.UseSerial).
	r := newTreesRig(t, 1, phase.Implementing)
	branch := claim.IssueBranch(r.cfg.Project + "-99")
	hold := newTreesFactHold(pushTo(branch))
	r.boot(func(o *overrides) { o.afterFactHandlers = afterFactHolds(t, hold) })

	push := r.publishPush(branch, strings.Repeat("a", 40), strings.Repeat("d", 40))
	hold.await(t, "the push to "+branch)
	var pid int32
	testwait.Eventually(r.t, "no backend holds the barrier shared", func() bool {
		pid = r.barrierHolder("ShareLock")
		return pid != 0
	})
	if got := r.heldLocks(pid); got != "barrier [ShareLock granted], legion.apply_fact false, tree keys []" {
		t.Fatalf("the push holds %s; want the barrier shared and no tree key", got)
	}
	hold.let()
	r.awaitApplied("github", push)
	if fallbacks := r.fallbacks(); len(fallbacks) != 0 {
		t.Fatalf("the push ran again: %v", fallbacks)
	}
}

// takeLog records the scope and roots of each take a test names, by name, in order.
type takeLog struct {
	mu    sync.Mutex
	takes map[string][]string
}

func (l *takeLog) note(name string, scope treelock.Scope, roots []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.takes == nil {
		l.takes = map[string][]string{}
	}
	kind := map[treelock.Kind]string{treelock.KindExclusive: "exclusive", treelock.KindTrees: "trees", treelock.KindNone: "none"}[scope.Kind]
	l.takes[name] = append(l.takes[name], fmt.Sprintf("%s %v", kind, roots))
}

func (l *takeLog) of(name string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.takes[name])
}

// headTakes is a take hook that logs, under "push", every take whose scope names a head: the
// takes of a linked head's push.
func headTakes(log *takeLog) func(ctx context.Context, scope treelock.Scope, roots []string) error {
	return func(_ context.Context, scope treelock.Scope, roots []string) error {
		if len(scope.Heads) != 0 || scope.Base != nil {
			log.note("push", scope, roots)
		}
		return nil
	}
}

// A push to fix/foo, the head of tree A's pull request #7 that A's issue links, takes the shared
// barrier and A's key only and no legion.apply_fact, and commits while a held fact of an unrelated
// tree B holds B's key. The control gives Push the exclusive scope: the push then waits for B, and
// the test fails.
func TestALinkedHeadPushRunsOnItsPullRequestsTree(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	r := newTreesRig(t, 2, phase.Implementing)
	a, b := r.roots[0], r.roots[1]
	r.recordPullRequest(a.key, 7, "fix/foo", "main", strings.Repeat("7", 40), true)
	takes := &takeLog{}
	useTakeHolds(t, headTakes(takes))
	held := newTreesFactHold(issueFactOf(b))
	r.boot(func(o *overrides) { o.afterFactHandlers = afterFactHolds(t, held) })

	issue := r.publishIssue(b, "in_progress")
	held.await(t, "the Dispatch fact of "+b.key)
	push := r.publishPush("fix/foo", strings.Repeat("7", 40), strings.Repeat("8", 40))
	testwait.Until(r.t, "the push to fix/foo did not commit while B's fact held B's key", func() (string, bool) {
		return fmt.Sprintf("its takes %v, waiters %v", takes.of("push"), r.barrierWaiters()), r.applied("github", push)
	})
	if got := takes.of("push"); !slices.Equal(got, []string{"trees [" + a.key + "]"}) {
		t.Fatalf("the push took %v; want one shared take of A's tree alone", got)
	}
	held.let()
	r.awaitApplied("dispatch", issue)
}

// Trees A and C each record a pull request with head fix/foo, each linked from its issue. The
// push's first take holds both A's and C's keys, writes both pull requests and falls back nowhere.
// The control resolves a head to one row (a limit in the head's lookup): the first take then holds
// one key, the write of the other tree's pull request raises LGT01, and the test fails on its "no
// fallback" assertion.
func TestALinkedHeadPushWithPullRequestsOfTwoTreesTakesBothKeys(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	r := newTreesRig(t, 2, phase.Implementing)
	a, c := r.roots[0], r.roots[1]
	head := strings.Repeat("7", 40)
	r.recordPullRequest(a.key, 7, "fix/foo", "main", head, true)
	r.recordPullRequest(c.key, 8, "fix/foo", "release", head, true)
	takes := &takeLog{}
	useTakeHolds(t, headTakes(takes))
	r.boot(nil)

	after := strings.Repeat("9", 40)
	push := r.publishPush("fix/foo", head, after)
	r.awaitApplied("github", push)
	if got, want := takes.of("push"), []string{"trees " + fmt.Sprint(slices.Sorted(slices.Values([]string{a.key, c.key})))}; !slices.Equal(got, want) {
		t.Fatalf("the push took %v; want one take holding both trees, %v; fallbacks %v", got, want, r.fallbacks())
	}
	if fallbacks := r.fallbacks(); len(fallbacks) != 0 {
		t.Fatalf("the push fell back: %v", fallbacks)
	}
	for _, number := range []int{7, 8} {
		var pushed bool
		if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from pull_requests p where lower(p.repo) = lower($1) and p.number = $2
			and p::text like '%' || $3 || '%')`, liveRepo, number, after).Scan(&pushed); err != nil {
			t.Fatal(err)
		}
		if !pushed {
			t.Fatalf("pull request #%d records no push of %s", number, after)
		}
	}
}

// With no pull request recorded on fix/foo (the decoder's index still holds the link's head), the
// push writes nothing on the head, so it takes no tree (treelock.ForPullRequestHeadIfRecorded): the
// attempt that commits holds the shared barrier, no legion.apply_fact and no tree key, and the push
// falls back nowhere. Its handler reads the head's pull requests in its transaction (the push's
// no-tree condition) and finds none. The control is the head's scope that raises LGT03 where no
// pull request is recorded on it: the push then runs again exclusive, and the test fails on the
// locks and the fallback.
func TestALinkedHeadPushOfAnUnrecordedPullRequestRunsWithNoTree(t *testing.T) {
	// Not parallel: a daemon's boot sets the process's one fact scope (treelock.UseSerial).
	r := newTreesRig(t, 1, phase.Implementing)
	a := r.roots[0]
	r.recordPullRequest(a.key, 7, "fix/foo", "main", strings.Repeat("7", 40), true)
	hold := newTreesFactHold(pushTo("fix/foo"))
	r.boot(func(o *overrides) { o.afterFactHandlers = afterFactHolds(t, hold) })
	// The record of #7 goes, as a clear of the issue's pull requests takes it, while the decoder's
	// index loaded at boot still holds its head.
	if _, err := r.pool.Exec(context.Background(), `delete from pull_requests where lower(repo) = lower($1) and number = 7`, liveRepo); err != nil {
		t.Fatal(err)
	}

	push := r.publishPush("fix/foo", strings.Repeat("7", 40), strings.Repeat("8", 40))
	hold.await(t, "the push to fix/foo")
	var pid int32
	testwait.Eventually(r.t, "no backend holds the barrier", func() bool {
		pid = r.barrierHolder("ShareLock")
		if pid == 0 {
			pid = r.barrierHolder("ExclusiveLock")
		}
		return pid != 0
	})
	if got := r.heldLocks(pid); got != "barrier [ShareLock granted], legion.apply_fact false, tree keys []" {
		t.Fatalf("the attempt of the push that commits holds %s; want the barrier shared, no legion.apply_fact and no tree key", got)
	}
	hold.let()
	r.awaitApplied("github", push)
	if got := r.fallbacks(); len(got) != 0 {
		t.Fatalf("fallbacks %v; want none: a push to a head with no recorded pull request writes nothing on it", got)
	}
}

// stackedWriter is tree B's writer of pull request #9: a planted handler that reads #9's row,
// waits until the test lets it go, and writes the row back whole.
type stackedWriter struct {
	number  int
	read    chan struct{}
	release chan struct{}
}

func (w *stackedWriter) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	records := record.NewStore()
	pr, err := records.PullRequestByNumber(ctx, tx, liveRepo, w.number)
	if err != nil || pr == nil {
		return intake.Result{}, fmt.Errorf("read #%d: %v", w.number, err)
	}
	close(w.read)
	<-w.release
	return intake.Result{}, records.PutPullRequest(ctx, tx, *pr, record.PullRequestWritePut)
}

// Tree B records pull request #9 based on fix/foo, the head of tree A's linked pull request #7.
// B's writer, applied outside the daemon under #9's tree, reads #9 and waits holding B's key. The
// push to fix/foo is also a base push of fix/foo. Its read finds #9 outside its held trees and
// ProjectReadOfIssues refuses the shared attempt before it can write #9. The exclusive request
// waits on B's shared hold, which pg_locks shows. Once B writes its row back and commits, the push
// runs exclusive and sets base_moved. To remove this protection a control must bypass both the
// read guard and the write fence; the push would then finish early and B's write-back would lose
// base_moved.
func TestALinkedHeadPushWithAStackedPullRequestOfAnotherTreeRunsAgainExclusive(t *testing.T) {
	// Not parallel: a daemon's boot sets the process's one fact scope (treelock.UseSerial).
	r := newTreesRig(t, 2, phase.Implementing)
	a, b := r.roots[0], r.roots[1]
	r.recordPullRequest(a.key, 7, "fix/foo", "main", strings.Repeat("7", 40), true)
	r.recordPullRequest(b.key, 9, "legion/"+b.key+"-stacked", "fix/foo", strings.Repeat("9", 40), false)
	r.boot(nil)

	writer := &stackedWriter{number: 9, read: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(writer.release) })
	t.Cleanup(release)
	pool := r.outsidePool()
	written := make(chan error, 1)
	go func() {
		written <- applyOutside(context.Background(), pool, "trees-test", "stacked-writer",
			intake.PullRequestReviewRequests{Repo: liveRepo, Number: 9}, writer)
	}()
	select {
	case <-writer.read:
	case err := <-written:
		t.Fatalf("B's writer ended before it read #9: %v", err)
	}
	after := strings.Repeat("8", 40)
	push := r.publishPush("fix/foo", strings.Repeat("7", 40), after)
	r.waitOn("ExclusiveLock", "the push's exclusive attempt")
	release()
	if err := <-written; err != nil {
		t.Fatalf("B's writer: %v", err)
	}
	r.awaitApplied("github", push)
	if moved := r.pullRequestBaseMoved(9); moved != after {
		t.Fatalf("#9 records its base moved to %q, want %q: a write was lost", moved, after)
	}
	if got := r.fallbacks(); !slices.Equal(got, []string{"intake.Push (needs exclusive)"}) {
		t.Fatalf("fallbacks %v; want one refusal of the push's shared read outside its held trees", got)
	}
}
