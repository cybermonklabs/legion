package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestBaseAncestryReadKeepsOnlyCurrentHeldHeads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		held  bool
		moved bool
	}{
		{name: "held", held: true},
		{name: "not held"},
		{name: "head moves during comparison", held: true, moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTaskBranchRig(t, plannedTask{id: "a"})
			head := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "work"}, "work")
			if tc.held {
				fixturegit.Isolated(t, t.TempDir()).Run(r.github.Dir(), "git", "update-ref", "refs/heads/main", head)
			}
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", head)
			}); err != nil {
				t.Fatal(err)
			}
			if tc.moved {
				r.serve(t, func(w http.ResponseWriter, req *http.Request) bool {
					if !strings.Contains(req.URL.Path, "/compare/") {
						return false
					}
					if err := store.Transact(req.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
						return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", "new-head")
					}); err != nil {
						t.Errorf("move passed head during compare: %v", err)
						w.WriteHeader(http.StatusInternalServerError)
						return true
					}
					return false
				})
			}
			row, err := record.NewOutboxRow(taskBranchIssue.Key, record.BaseAncestryRead{Generation: 1}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			row.ID = 431
			if err := r.runner.run(t.Context(), row); err != nil {
				t.Fatalf("read base ancestry: %v", err)
			}
			got := r.task(t, "a")
			want := ""
			if tc.held && !tc.moved {
				want = head
			}
			if got.PassedHeadOnBase != want {
				t.Fatalf("base-held head = %q, want %q (passed head %q)", got.PassedHeadOnBase, want, got.PassedHead)
			}
			if tc.moved && got.PassedHead != "new-head" {
				t.Fatalf("passed head = %q, want moved head", got.PassedHead)
			}
		})
	}
}

func TestBaseAncestryReadReturnsGitHubFailureForRetry(t *testing.T) {
	t.Parallel()
	r := newTaskBranchRig(t, plannedTask{id: "a"})
	head := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "work"}, "work")
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", head)
	}); err != nil {
		t.Fatal(err)
	}
	r.serve(t, func(w http.ResponseWriter, req *http.Request) bool {
		if !strings.Contains(req.URL.Path, "/compare/") {
			return false
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"message":"unavailable"}`)
		return true
	})
	row, err := record.NewOutboxRow(taskBranchIssue.Key, record.BaseAncestryRead{Generation: 1}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.runner.run(t.Context(), row); err == nil {
		t.Fatal("failed GitHub comparison finished the row instead of retrying")
	}
	if got := r.task(t, "a").PassedHeadOnBase; got != "" {
		t.Fatalf("failed read recorded %q, want no head", got)
	}
}

// C needs A, so C's pull request goes to A's branch; D needs nothing, so its pull request goes to
// main, which holds D's passed head. A base that cannot hold C's head (A's branch deleted once a
// person merged A, or a compare that names a commit GitHub does not have) is C's "not held": the read
// goes on, D's fact is written and the row is done. A transient GitHub failure on C still writes
// D's fact, and fails the row so C is read again.
//
// The fault it catches is a read that stops at C's answer, so D, and every task after C, never
// reads as on main while the row retries for ever.
func TestBaseAncestryReadGoesOnPastATaskWhoseBaseCannotHoldIt(t *testing.T) {
	t.Parallel()
	const unknown = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	for _, tc := range []struct {
		name      string
		aBranch   bool
		cHead     string
		transient bool
	}{
		{name: "C's base branch is gone"},
		{name: "the compare names a commit GitHub does not have", aBranch: true, cHead: unknown},
		{name: "a transient GitHub failure on C fails the row", aBranch: true, transient: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}}, plannedTask{id: "d"})
			git := fixturegit.Isolated(t, t.TempDir())
			cHead := r.github.Commit(t, r.branch(t, "c"), map[string]string{"c.txt": "work"}, "c")
			if tc.aBranch {
				git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/"+r.branch(t, "a"), "refs/heads/main")
			}
			if tc.cHead != "" {
				cHead = tc.cHead
			}
			dHead := r.github.Commit(t, r.branch(t, "d"), map[string]string{"d.txt": "work"}, "d")
			git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/main", dHead)
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "c", cHead); err != nil {
					return err
				}
				return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "d", dHead)
			}); err != nil {
				t.Fatal(err)
			}
			if tc.transient {
				r.serve(t, func(w http.ResponseWriter, req *http.Request) bool {
					if !strings.Contains(req.URL.Path, "/compare/"+cHead+"...") {
						return false
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					fmt.Fprint(w, `{"message":"unavailable"}`)
					return true
				})
			}
			row, err := record.NewOutboxRow(taskBranchIssue.Key, record.BaseAncestryRead{Generation: 1}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			row.ID = 433
			err = r.runner.run(t.Context(), row)
			if tc.transient != (err != nil) {
				t.Fatalf("the read answered %v; want an error %t", err, tc.transient)
			}
			if c, d := r.task(t, "c"), r.task(t, "d"); c.PassedHeadOnBase != "" || d.PassedHeadOnBase != dHead {
				t.Fatalf("after the read C's base-held head = %q and D's = %q; want none for C and %q for D", c.PassedHeadOnBase, d.PassedHeadOnBase, dHead)
			}
		})
	}
}

// A rate limit another row met holds the base ancestry read, which spends the same REST budgets as
// a task branch row's comparisons; a row that spends no GitHub budget is not held.
func TestARateLimitDefersTheBaseAncestryRead(t *testing.T) {
	t.Parallel()
	now := time.Now()
	limits := map[githubrest.Budget]rateLimit{githubrest.BudgetCore: {row: 1, until: now.Add(time.Minute)}}
	for kind, want := range map[record.OutboxKind]bool{
		record.OutboxKindBaseAncestryRead: true,
		record.OutboxKindTaskBranch:       true,
		record.OutboxKindNotice:           false,
	} {
		if _, deferred := standingLimit(limits, kind, now); deferred != want {
			t.Errorf("a standing REST core limit defers %s: %t, want %t", kind, deferred, want)
		}
	}
}

// readBases runs a base ancestry read of taskBranchIssue's first generation once, as row id, as a
// lane does, and fails the test where the read answers an error. Each read of a test takes an id of
// its own, so the facts two reads apply carry two keys.
func (rig *taskBranchRig) readBases(t *testing.T, id int64) {
	t.Helper()
	row, err := record.NewOutboxRow(taskBranchIssue.Key, record.BaseAncestryRead{Generation: 1}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	row.ID = id
	if err := rig.runner.run(t.Context(), row); err != nil {
		t.Fatalf("read the bases of %s: %v", taskBranchIssue.Key, err)
	}
}

// applyGitHub applies fact, what a GitHub event or read tells, under key through the rig's
// workflow, as the intake applies one. It runs on the fake's goroutine too, so it answers its
// failure rather than failing the test.
func (rig *taskBranchRig) applyGitHub(ctx context.Context, key string, fact intake.Fact) error {
	result, err := intake.ApplyFact(ctx, rig.pool, "github", key, fact, rig.runner.handlers...)
	if err == nil && result.Refusal != nil {
		err = fmt.Errorf("the fact %s was refused: %+v", key, result.Refusal)
	}
	return err
}

// passedOnMain makes a commit of task's work on its branch, moves main to it, records it as task's
// passed head and reads the bases once as row id, so the record holds that main holds the head. It
// answers the head.
func (rig *taskBranchRig) passedOnMain(t *testing.T, task string, id int64) string {
	t.Helper()
	head := rig.github.Commit(t, rig.branch(t, task), map[string]string{task + ".txt": "work"}, task)
	fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "update-ref", "refs/heads/main", head)
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, task, head)
	}); err != nil {
		t.Fatal(err)
	}
	rig.readBases(t, id)
	if got := rig.task(t, task).PassedHeadOnBase; got != head {
		t.Fatalf("%s's base-held head after the read of main = %q, want %q: main holds it", task, got, head)
	}
	return head
}

// A's own pull request targets main, which holds A's passed head, so the read records that A's work
// is on main. GitHub then names another base for the pull request with its head unchanged, a
// retarget, which a merge-state read records (TestARetargetedPullRequestIsFollowedOnTheBaseGitHubNames).
// The answer was of main, so it stands no longer, and the read of the new base decides: release
// lacks the head, so A's work is not on main. The control retargets onto a base that holds the head
// too, which the read of that base finds again.
//
// The fault it catches is an answer kept by its head alone, of the plan's base, so a pull request
// moved off the base that holds its work still reads as on main.
func TestARetargetedPullRequestsWorkIsOnMainOnlyWhereItsNewBaseHoldsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		held bool
	}{
		{name: "the new base lacks the passed head"},
		{name: "control: the new base holds the passed head", held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTaskBranchRig(t, plannedTask{id: "a"})
			git := fixturegit.Isolated(t, t.TempDir())
			git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/release", "refs/heads/main")
			head := r.passedOnMain(t, "a", 441)
			pr := record.PullRequest{Issue: taskBranchIssue.Key, Repo: taskBranchIssue.Repo, Number: 7, Branch: r.branch(t, "a"), Base: "main",
				HeadSHA: head, State: record.PullRequestOpen, Failing: []string{}}
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.records.PutPullRequest(ctx, tx, pr)
			}); err != nil {
				t.Fatal(err)
			}
			if tc.held {
				git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/release", head)
			}
			if err := r.applyGitHub(t.Context(), "retarget-7", intake.PullRequestMergeability{Repo: pr.Repo, Number: pr.Number, Base: "release",
				HeadSHA: head, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}); err != nil {
				t.Fatal(err)
			}
			r.readBases(t, 442)
			want := ""
			if tc.held {
				want = head
			}
			if got := r.task(t, "a").PassedHeadOnBase; got != want {
				t.Fatalf("after A's pull request moved to release A's base-held head = %q, want %q", got, want)
			}
		})
	}
}

// Main holds A's passed head, and the read records it at the commit main stands at. A push then
// moves main. A rewrite, which leaves main at a commit that does not descend from the one read, can
// drop the head, so the answer of the old commit stands no longer: the read of the commit main
// stands at now finds the head gone, and A's work is not on main. The control is a fast-forward
// push, which keeps every commit main held, so the head stays held.
//
// The fault it catches is an answer cached for its head alone, which no push of its base reads
// again, so work a rewrite took off main still reads as on main.
func TestARewriteOfTheBaseTakesThePassedHeadOffMainAndAFastForwardKeepsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		rewrite bool
	}{
		{name: "a rewrite of main drops the head", rewrite: true},
		{name: "control: a fast-forward push of main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTaskBranchRig(t, plannedTask{id: "a"})
			// The rewritten main is a commit of main as it stood before A's work: it lacks the head.
			after := r.github.Commit(t, "rewrite", map[string]string{"other.txt": "other"}, "other")
			head := r.passedOnMain(t, "a", 451)
			if tc.rewrite {
				fixturegit.Isolated(t, t.TempDir()).Run(r.github.Dir(), "git", "update-ref", "refs/heads/main", after)
			} else {
				after = r.github.Commit(t, "main", map[string]string{"more.txt": "more"}, "more")
			}
			if err := r.applyGitHub(t.Context(), "push-main", intake.BasePush{Repo: taskBranchIssue.Repo, Branch: "main", Before: head, After: after}); err != nil {
				t.Fatal(err)
			}
			r.readBases(t, 452)
			want := head
			if tc.rewrite {
				want = ""
			}
			if got := r.task(t, "a").PassedHeadOnBase; got != want {
				t.Fatalf("after the push of main to %s A's base-held head = %q, want %q", after, got, want)
			}
		})
	}
}

// The read of main begins before a rewrite of main: it reads the commit main stood at, which holds
// A's passed head, and the push of the rewrite is applied while the read is still out. The read's
// answer is of a commit main no longer stands at, so it records nothing; the read the push asked
// for decides, and the rewritten main lacks the head.
//
// The fault it catches is a late answer of the superseded commit recorded after the push, which
// leaves work the rewrite took off main as on main.
func TestABaseAncestryAnswerOfACommitARewriteSupersededIsDropped(t *testing.T) {
	t.Parallel()
	r := newTaskBranchRig(t, plannedTask{id: "a"})
	rewritten := r.github.Commit(t, "rewrite", map[string]string{"other.txt": "other"}, "other")
	head := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "work"}, "a")
	// GitHub already holds the rewrite; the read's first request answers the commit main stood at
	// when the read began, and the push is applied before that answer reaches the read.
	fixturegit.Isolated(t, t.TempDir()).Run(r.github.Dir(), "git", "update-ref", "refs/heads/main", rewritten)
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", head)
	}); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	r.serve(t, func(w http.ResponseWriter, req *http.Request) bool {
		if !strings.HasSuffix(req.URL.Path, "/git/ref/heads/main") {
			return false
		}
		answered := false
		once.Do(func() {
			answered = true
			if err := r.applyGitHub(req.Context(), "push-main-rewrite", intake.BasePush{Repo: taskBranchIssue.Repo, Branch: "main",
				Before: head, After: rewritten}); err != nil {
				t.Errorf("apply the push of the rewrite: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, head)
		})
		return answered
	})
	r.readBases(t, 461)
	if got := r.task(t, "a").PassedHeadOnBase; got != "" {
		t.Fatalf("after the late answer of main's superseded commit A's base-held head = %q, want none", got)
	}
	r.readBases(t, 462)
	if got := r.task(t, "a").PassedHeadOnBase; got != "" {
		t.Fatalf("after the read of the rewritten main A's base-held head = %q, want none", got)
	}
}

// C needs A, so C's pull request goes to A's branch, which holds C's passed head (a person merged C
// there), and the read records it. GitHub then deletes A's branch, as a repository that deletes a
// merged pull request's branch does after A's merge, and the intake applies the deletion as a push
// of no commit to it: the branch the answer was of is gone, so C's work is on main no longer, and
// the read of a base GitHub no longer has records nothing. The control deletes D's branch, which is
// no base of C's.
//
// The fault it catches is an answer whose branch's deletion reads nothing again.
func TestTheDeletionOfANeedsBranchTakesTheWorkItHeldOffMain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		control bool
	}{
		{name: "A's branch is deleted"},
		{name: "control: D's branch is deleted", control: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}}, plannedTask{id: "d"})
			git := fixturegit.Isolated(t, t.TempDir())
			head := r.github.Commit(t, r.branch(t, "c"), map[string]string{"c.txt": "work"}, "c")
			git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/"+r.branch(t, "a"), head)
			dHead := r.github.Commit(t, r.branch(t, "d"), map[string]string{"d.txt": "work"}, "d")
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "c", head)
			}); err != nil {
				t.Fatal(err)
			}
			r.readBases(t, 471)
			if got := r.task(t, "c").PassedHeadOnBase; got != head {
				t.Fatalf("before the deletion C's base-held head = %q, want %q on A's branch", got, head)
			}
			deleted, before := r.branch(t, "a"), head
			if tc.control {
				deleted, before = r.branch(t, "d"), dHead
			}
			git.Run(r.github.Dir(), "git", "update-ref", "-d", "refs/heads/"+deleted)
			if err := r.applyGitHub(t.Context(), "delete-"+deleted, intake.BasePush{Repo: taskBranchIssue.Repo, Branch: deleted, Before: before,
				After: strings.Repeat("0", 40)}); err != nil {
				t.Fatal(err)
			}
			r.readBases(t, 472)
			want := ""
			if tc.control {
				want = head
			}
			if got := r.task(t, "c").PassedHeadOnBase; got != want {
				t.Fatalf("after the deletion of %s C's base-held head = %q, want %q", deleted, got, want)
			}
		})
	}
}

// A passed head is a full commit id in every write the workflow makes of one, but a report can carry
// a shorter name, and GitHub's compare reads an abbreviated commit id, as a branch's name, as the
// commit it names. The read records that the base holds a passed head only where that head is a
// full commit id, so the answer names the commit it was read of. The control is the same read of
// the full id, which is recorded.
//
// The fault it catches is an answer recorded for a name GitHub resolved to some commit, which a
// later reader takes as the commit the passed head names.
func TestABaseAncestryReadRecordsNoAnswerOfAPassedHeadThatIsNoFullCommitID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		abbreviate bool
	}{
		{name: "an abbreviated commit id", abbreviate: true},
		{name: "control: the full commit id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTaskBranchRig(t, plannedTask{id: "a"})
			head := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "work"}, "a")
			fixturegit.Isolated(t, t.TempDir()).Run(r.github.Dir(), "git", "update-ref", "refs/heads/main", head)
			passed := head
			if tc.abbreviate {
				passed = head[:12]
			}
			// GitHub's compare takes an abbreviated id for the commit it names; the fake takes a full
			// id alone, so the answer GitHub gives for the abbreviation is given here.
			r.serve(t, func(w http.ResponseWriter, req *http.Request) bool {
				if !tc.abbreviate || !strings.Contains(req.URL.Path, "/compare/"+passed+"...") {
					return false
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"status":"identical"}`)
				return true
			})
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", passed)
			}); err != nil {
				t.Fatal(err)
			}
			r.readBases(t, 481)
			want := head
			if tc.abbreviate {
				want = ""
			}
			if got := r.task(t, "a").PassedHeadOnBase; got != want {
				t.Fatalf("after the read of passed head %q A's base-held head = %q, want %q", passed, got, want)
			}
		})
	}
}
