package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// pullEvent is one GitHub pull_request webhook of the rig's repository as Envoy relays it
// (intake/testdata/github/pr-*.json): its action, the pull request's number, head branch and base,
// the head it names, the head it moved from (a synchronize's before), and GitHub's updated_at.
type pullEvent struct {
	action  string
	number  int
	branch  string
	base    string
	head    string
	before  string
	updated time.Time
}

// eventID is the event's id on the stream: its action, number, head and clock, so each event is
// its own.
func (e pullEvent) eventID() string {
	return fmt.Sprintf("pr-%d-%s-%s-%d", e.number, e.action, e.head, e.updated.UnixNano())
}

// publishPull publishes e on the subject Envoy relays a pull request's events on, and answers its
// event id.
func (r *treesRig) publishPull(e pullEvent) string {
	r.t.Helper()
	payload, err := json.Marshal(map[string]string{
		"action": e.action, "author": "author", "base_ref": e.base, "before": e.before, "body": "", "head_ref": e.branch,
		"head_repo": liveRepo, "head_sha": e.head, "kind": "pr", "merged": "false", "number": strconv.Itoa(e.number), "repo": liveRepo,
		"sender": "author", "title": "a pull request", "updated_at": e.updated.UTC().Format(time.RFC3339),
		"url": fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, e.number),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d", strings.ReplaceAll(liveRepo, "/", "."), e.number)
	return r.publish(subject, "github", e.eventID(), "", string(payload))
}

// requireKeptFact checks the durable row for this delivery, not just its processed mark.
func (r *treesRig) requireKeptFact(root treesRoot, eventID, kind string) {
	r.t.Helper()
	var matches int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from kept_pull_request_facts
		where project = $1 and lower(repo) = lower($2) and number = $3 and source = 'github'
		and event_id = $4 and kind = $5 and stream_seq > 0`,
		r.cfg.Project, liveRepo, root.number, eventID, kind).Scan(&matches); err != nil || matches != 1 {
		r.t.Fatalf("kept %s of #%d for %s: %d rows, %v; want one", kind, root.number, eventID, matches, err)
	}
}

// forgetPullRequest deletes the record of root's pull request, as a clear of an issue's pull
// requests takes it: the daemon then records no pull request of that number.
func (r *treesRig) forgetPullRequest(root treesRoot) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), `delete from pull_requests where lower(repo) = lower($1) and number = $2`, liveRepo, root.number); err != nil {
		r.t.Fatalf("forget the pull request of %s: %v", root.key, err)
	}
}

// treeMark is what a fact of root could have written by a moment: every recorded pull request,
// and the newest outbox row of root that is not the state projection's.
type treeMark struct {
	prs    string
	outbox int64
}

func (r *treesRig) markTree(root treesRoot) treeMark {
	r.t.Helper()
	var mark treeMark
	if err := r.pool.QueryRow(context.Background(), `select coalesce(json_agg(to_jsonb(p) order by p.number)::text, '[]') from pull_requests p`).Scan(&mark.prs); err != nil {
		r.t.Fatalf("read the pull requests: %v", err)
	}
	if err := r.pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from outbox
		where issue = $1 and kind not in ('state_change', 'state_admission', 'state_boot')`, root.key).Scan(&mark.outbox); err != nil {
		r.t.Fatalf("read the outbox of %s: %v", root.key, err)
	}
	return mark
}

// wroteSince is what a fact of root wrote after mark: the pull requests where they changed, and
// root's outbox rows newer than mark's, by kind; "" for nothing. The outbox's own lanes deliver and
// drop older rows meanwhile, so only newer rows count.
func (r *treesRig) wroteSince(root treesRoot, mark treeMark) string {
	r.t.Helper()
	now := r.markTree(root)
	var wrote []string
	if now.prs != mark.prs {
		wrote = append(wrote, fmt.Sprintf("pull requests %s, were %s", now.prs, mark.prs))
	}
	var kinds string
	if err := r.pool.QueryRow(context.Background(), `select coalesce(string_agg(kind, ',' order by id), '') from outbox
		where issue = $1 and id > $2 and kind not in ('state_change', 'state_admission', 'state_boot')`, root.key, mark.outbox).Scan(&kinds); err != nil {
		r.t.Fatalf("read the outbox of %s: %v", root.key, err)
	}
	if kinds != "" {
		wrote = append(wrote, "outbox rows "+kinds)
	}
	return strings.Join(wrote, "; ")
}

// pullRequestRow is the head and state the record holds of pull request number, "" for none.
func (r *treesRig) pullRequestRow(number int) string {
	r.t.Helper()
	var row string
	if err := r.pool.QueryRow(context.Background(), `select coalesce((select head_sha || ' ' || state from pull_requests
		where lower(repo) = lower($1) and number = $2), '')`, liveRepo, number).Scan(&row); err != nil {
		r.t.Fatalf("read pull request #%d: %v", number, err)
	}
	return row
}

// outboxKinds is the kind of each outbox row of root that is not the state projection's, oldest
// first.
func (r *treesRig) outboxKinds(root treesRoot) []string {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select kind from outbox where issue = $1 and kind not in ('state_change', 'state_admission', 'state_boot') order by id`, root.key)
	if err != nil {
		r.t.Fatalf("read the outbox of %s: %v", root.key, err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			r.t.Fatal(err)
		}
		kinds = append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return kinds
}

// heldBy is the backend that holds the barrier for a held fact, in whichever mode, once one does.
func (r *treesRig) heldBy() int32 {
	r.t.Helper()
	var pid int32
	testwait.Eventually(r.t, "no backend holds the barrier", func() bool {
		if pid = r.barrierHolder("ExclusiveLock"); pid == 0 {
			pid = r.barrierHolder("ShareLock")
		}
		return pid != 0
	})
	return pid
}

// recordWhenTaken is a take hook that, once armed, records root's pull request at head, open on
// root's branch onto main, on the first shared take that holds no tree key: the take of a fact with
// no tree, before that fact's handlers read whether the pull request is recorded. It records it on
// a connection of its own, which commits at once.
type recordWhenTaken struct {
	r     *treesRig
	root  treesRoot
	head  string
	armed atomic.Bool
}

func (h *recordWhenTaken) take(_ context.Context, scope treelock.Scope, roots []string) error {
	if scope.Kind == treelock.KindExclusive || len(roots) != 0 || !h.armed.CompareAndSwap(true, false) {
		return nil
	}
	_, err := h.r.pool.Exec(context.Background(), `insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at,
		failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
		values ($1, $2, $3, $4, 'main', $5, now() - interval '1 hour', '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`,
		h.root.key, liveRepo, h.root.number, claim.IssueBranch(h.root.key), h.head)
	return err
}

// A fact with no tree reads its condition inside its own transaction, under the shared barrier
// (spec R2). A base push of a branch on which no open recorded pull request is based holds the
// shared barrier, no tree key and no legion.apply_fact, writes nothing and commits. With an open
// recorded pull request based on the branch, the push's read in its transaction finds it, the
// attempt ends with no write (its fallback names the condition, not the write fence), and the push
// runs again exclusive, holding legion.apply_fact, and sets base_moved on that pull request. The
// synchronize of a pull request runs the same two cases: with no recorded pull request, it holds
// the shared barrier and no tree key and writes only its kept fact; with the pull request recorded
// after the take resolved it as unrecorded, the transaction finds it and retries exclusively.
// The opened fact of an unrecorded pull request holds legion.apply_fact in the attempt that commits.
//
// Controls (c-no-tree-order): let a fact whose read finds its condition false commit with no write
// in place of running again, and the based pull request has no base_moved and the recorded one no
// new head; let the opened fact of an unrecorded pull request run shared, and it holds no
// legion.apply_fact.
func TestAFactWithNoTreeReadsItsConditionInItsTransaction(t *testing.T) {
	// Not parallel: treelock.UseHooks and a daemon's boot set the process's state.
	t.Run("base push", func(t *testing.T) {
		r := newTreesRig(t, 1, phase.Implementing)
		a := r.roots[0]
		release := newTreesFactHold(basePushTo("release"))
		main := newTreesFactHold(basePushTo("main"))
		defer release.let()
		defer main.let()
		r.boot(func(o *overrides) { o.afterFactHandlers = afterFactHolds(t, release, main) })

		mark := r.markTree(a)
		push := r.publishPush("release", strings.Repeat("a", 40), strings.Repeat("b", 40))
		release.await(t, "the base push of release")
		if got := r.heldLocks(r.heldBy()); got != "barrier [ShareLock granted], legion.apply_fact false, tree keys []" {
			t.Fatalf("the base push of release, a branch no pull request is based on, holds %s; want the barrier shared, no tree key and no legion.apply_fact", got)
		}
		release.let()
		r.awaitApplied("github", push)
		if wrote := r.wroteSince(a, mark); wrote != "" {
			t.Fatalf("the base push of release wrote %s", wrote)
		}
		if got := r.fallbacks(); len(got) != 0 {
			t.Fatalf("the base push of release ran again: %v", got)
		}

		after := strings.Repeat("c", 40)
		push = r.publishPush("main", strings.Repeat("a", 40), after)
		main.await(t, "the base push of main")
		if got := r.heldLocks(r.heldBy()); got != "barrier [ExclusiveLock granted], legion.apply_fact true, tree keys []" {
			t.Fatalf("the attempt of the base push of main that commits holds %s; want the barrier exclusive and legion.apply_fact", got)
		}
		main.let()
		r.awaitApplied("github", push)
		if got := r.fallbacks(); !slices.Equal(got, []string{"intake.BasePush (condition)"}) {
			t.Fatalf("fallbacks %v; want the base push's one, for the pull request based on main its read found", got)
		}
		if got := r.pullRequestBaseMoved(a.number); got != after {
			t.Fatalf("#%d records its base moved to %q; want %s, the push's exclusive run's write", a.number, got, after)
		}
	})

	t.Run("synchronize", func(t *testing.T) {
		r := newTreesRig(t, 1, phase.Implementing)
		a := r.roots[0]
		hook := &recordWhenTaken{r: r, root: a, head: a.head}
		useTakeHolds(t, hook.take)
		synchronized := func(fact intake.Fact) bool {
			f, ok := fact.(intake.PullRequestSynchronized)
			return ok && f.Number == a.number
		}
		unrecorded := newTreesFactHold(synchronized)
		late := newTreesFactHold(synchronized)
		r.boot(func(o *overrides) { o.afterFactHandlers = afterFactHolds(t, unrecorded, late) })
		defer unrecorded.let()
		defer late.let()
		r.forgetPullRequest(a)
		synchronize := func(head string) pullEvent {
			return pullEvent{action: "synchronize", number: a.number, branch: claim.IssueBranch(a.key), base: "main", before: a.head,
				head: head, updated: time.Now()}
		}

		mark := r.markTree(a)
		id := r.publishPull(synchronize(strings.Repeat("1", 40)))
		unrecorded.await(t, "the synchronize of the unrecorded pull request")
		if got := r.heldLocks(r.heldBy()); got != "barrier [ShareLock granted], legion.apply_fact false, tree keys []" {
			t.Fatalf("the synchronize of a pull request the daemon does not record holds %s; want the barrier shared, no tree key and no legion.apply_fact", got)
		}
		unrecorded.let()
		r.awaitApplied("github", id)
		r.requireKeptFact(a, id, "synchronize")
		if wrote := r.wroteSince(a, mark); wrote != "" {
			t.Fatalf("the synchronize of the unrecorded pull request wrote %s", wrote)
		}
		if got := r.fallbacks(); len(got) != 0 {
			t.Fatalf("the synchronize of the unrecorded pull request ran again: %v", got)
		}

		hook.armed.Store(true)
		head := strings.Repeat("2", 40)
		id = r.publishPull(synchronize(head))
		testwait.Eventually(t, "the late synchronize reaching its hold or committing without it", func() bool {
			return late.isHeld() || r.applied("github", id)
		})
		if !late.isHeld() {
			t.Fatalf("the late synchronize committed before its handler held the exclusive barrier: #%d records %q, want %s open",
				a.number, r.pullRequestRow(a.number), head)
		}
		if got := r.heldLocks(r.heldBy()); got != "barrier [ExclusiveLock granted], legion.apply_fact true, tree keys []" {
			t.Fatalf("the late synchronize's committing attempt holds %s; want the barrier exclusive and legion.apply_fact", got)
		}
		late.let()
		r.awaitApplied("github", id)
		if hook.armed.Load() {
			t.Fatalf("the synchronize took no shared take with no tree key, so nothing recorded #%d during its transaction; fallbacks %v", a.number, r.fallbacks())
		}
		if got := r.pullRequestRow(a.number); got != head+" open" {
			t.Fatalf("after the synchronize of #%d, recorded during its transaction, #%d records %q; want it open at %s; fallbacks %v",
				a.number, a.number, got, head, r.fallbacks())
		}
		if n := keptOf(t, r.pool, a.number); n != 1 {
			t.Fatalf("#%d has %d kept facts; want only the first synchronize", a.number, n)
		}
		if got := r.fallbacks(); !slices.Equal(got, []string{"intake.PullRequestSynchronized (condition)"}) {
			t.Fatalf("fallbacks %v; want the synchronize's one, its read finding #%d recorded", got, a.number)
		}
	})

	t.Run("opened", func(t *testing.T) {
		r := newTreesRig(t, 1, phase.Implementing)
		a := r.roots[0]
		opened := newTreesFactHold(func(fact intake.Fact) bool {
			f, ok := fact.(intake.PullRequestOpened)
			return ok && f.Number == a.number
		})
		defer opened.let()
		r.boot(func(o *overrides) { o.afterFactHandlers = afterFactHolds(t, opened) })
		r.forgetPullRequest(a)

		id := r.publishPull(pullEvent{action: "opened", number: a.number, branch: claim.IssueBranch(a.key), base: "main", head: a.head, updated: time.Now()})
		opened.await(t, "the opened of the unrecorded pull request")
		if got := r.heldLocks(r.heldBy()); got != "barrier [ExclusiveLock granted], legion.apply_fact true, tree keys []" {
			t.Fatalf("the attempt of the opened of an unrecorded pull request that commits holds %s; want the barrier exclusive and legion.apply_fact", got)
		}
		opened.let()
		r.awaitApplied("github", id)
		if got := r.pullRequestRow(a.number); got != a.head+" open" {
			t.Fatalf("#%d records %q after its opened; want it open at %s", a.number, got, a.head)
		}
	})
}

// A durable close or dequeue of a pull request the daemon does not record keeps only its fact,
// under the shared barrier with no tree key. Neither takes the exclusive key nor queues work
// for an unlinked pull request. The linked and replay cases are covered by the kept-fact tests.
func TestACloseAndADequeueOfAnUnrecordedPullRequestRunShared(t *testing.T) {
	// Not parallel: a daemon's boot sets the process's state.
	for _, tc := range []struct {
		action string
		match  func(number int) func(intake.Fact) bool
	}{
		{"closed", func(number int) func(intake.Fact) bool {
			return func(fact intake.Fact) bool { f, ok := fact.(intake.PullRequestClosed); return ok && f.Number == number }
		}},
		{"dequeued", func(number int) func(intake.Fact) bool {
			return func(fact intake.Fact) bool {
				f, ok := fact.(intake.PullRequestDequeued)
				return ok && f.Number == number
			}
		}},
	} {
		t.Run(tc.action, func(t *testing.T) {
			r := newTreesRig(t, 1, phase.Merging)
			a := r.roots[0]
			held := newTreesFactHold(tc.match(a.number))
			r.boot(func(o *overrides) { o.afterFactHandlers = afterFactHolds(t, held) })
			defer held.let()
			r.forgetPullRequest(a)

			mark := r.markTree(a)
			id := r.publishPull(pullEvent{action: tc.action, number: a.number, branch: claim.IssueBranch(a.key), base: "main", head: a.head,
				updated: time.Now()})
			held.await(t, "the "+tc.action+" of the unrecorded pull request")
			if got := r.heldLocks(r.heldBy()); got != "barrier [ShareLock granted], legion.apply_fact false, tree keys []" {
				t.Fatalf("the %s of an unrecorded pull request holds %s; want the shared barrier, no tree key and no legion.apply_fact", tc.action, got)
			}
			held.let()
			r.awaitApplied("github", id)
			r.requireKeptFact(a, id, tc.action)
			if got := r.fallbacks(); len(got) != 0 {
				t.Fatalf("the %s of an unrecorded pull request fell back: %v", tc.action, got)
			}
			if wrote := r.wroteSince(a, mark); wrote != "" {
				t.Fatalf("the %s of the unrecorded pull request wrote %s", tc.action, wrote)
			}
		})
	}
}
