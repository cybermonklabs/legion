package daemon

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The log lines of the deletion of a branch beside a fix: a deletion, an absence GitHub answered
// 404 to the delete, an absence the exact read confirmed after a 422, a deletion that failed for
// good or transiently, a ref GitHub listed outside the prefix asked, the row dropped with its
// architect told, and the outbox's line of a row whose run failed and that it keeps for its retry.
const (
	besideDeletedLine = "outbox deleted a branch beside a fix"
	beside404Line     = "outbox found a branch beside a fix already absent: GitHub answered its delete 404"
	beside422Line     = "outbox found a branch beside a fix already absent: GitHub answered its delete 422 and its ref 404"
	besideFailedLine  = "outbox could not delete a branch beside a fix; the row keeps it for its retry"
	besideForGoodLine = "outbox could not delete a branch beside a fix; GitHub refused it for good"
	besideRefusedLine = "outbox refused a ref GitHub listed outside the branches beside a fix; it deletes nothing for it"
	besideDroppedLine = "outbox beside-branches delete refused and dropped; its architect is told"
	rowFailedLine     = "outbox row failed"
)

// besideBranches is the branches the rig plants: three beside fix 1 of the task default, one
// beside fix 2, one beside fix 1 of another task, and the issue's own branch.
type besideBranches struct {
	fix1        []string
	fix2, other string
	issue       string
}

func besideBranchesOf(t *testing.T, key string) besideBranches {
	t.Helper()
	branch := func(task string, fix int, role claim.Role) string {
		t.Helper()
		name, err := claim.BesideBranch(key, 1, task, fix, role)
		if err != nil {
			t.Fatalf("the branch beside fix %d of %s for %s: %v", fix, task, role, err)
		}
		return name
	}
	return besideBranches{
		fix1: []string{branch("default", 1, claim.RoleArchitect), branch("default", 1, claim.RoleImplementer), branch("default", 1, claim.RoleTester)},
		fix2: branch("default", 2, claim.RoleTester), other: branch("other-task", 1, claim.RoleTester), issue: "legion/" + key,
	}
}

// besideDaemon is a whole daemon (ciDaemon) whose GitHub holds the branches of besideBranchesOf
// on the issue's repository (refs, beside the reads every boot makes, ciGitHub), the issue in
// reviewing, booted. It reports UNKNOWN and fails where the planting holds no branch of fix 1,
// since a deletion of nothing would then pass every assertion below.
func besideDaemon(t *testing.T) (*ciDaemon, *githubtest.Refs, besideBranches) {
	t.Helper()
	d := newCIDaemon(t)
	refs := githubtest.NewRefs()
	branches := besideBranchesOf(t, d.key)
	for i, name := range append(slices.Clone(branches.fix1), branches.fix2, branches.other, branches.issue) {
		refs.Set(liveRepo, name, string(rune('a'+i))+"000000000000000000000000000000000000000")
	}
	prefix, err := claim.BesideFixPrefix(d.key, 1, "default", 1)
	if err != nil {
		t.Fatalf("fix 1's prefix: %v", err)
	}
	if planted := refs.Branches(liveRepo, prefix); len(planted) != 3 {
		t.Fatalf("UNKNOWN: the planting holds %d branches beside fix 1, want 3: a deletion would delete nothing and every check would pass", len(planted))
	}
	d.o.githubAPI = ciGitHub(t, refs)
	d.seedIssue(phase.Reviewing, 1, ciHeadX)
	d.boot()
	return d, refs, branches
}

// heldBranches is which of names refs still holds.
func heldBranches(refs *githubtest.Refs, names ...string) []string {
	var held []string
	for _, name := range names {
		if slices.Contains(refs.Branches(liveRepo, name), name) {
			held = append(held, name)
		}
	}
	return held
}

// besideLines is the indexes, in the daemon's log, of the lines of msg that name branch, oldest
// first, so a test can read how many there are and in what order they came.
func (d *ciDaemon) besideLines(msg, branch string) []int {
	var at []int
	for i, line := range d.lines(msg) {
		if line["branch"] == branch {
			at = append(at, i)
		}
	}
	return at
}

// requestsOf is each status refs answered to method on the path that ends with branch, in order.
func requestsOf(refs *githubtest.Refs, method, branch string) []int {
	var statuses []int
	for _, request := range refs.Requests() {
		if request.Method == method && strings.HasSuffix(request.Path, "/"+branch) {
			statuses = append(statuses, request.Status)
		}
	}
	return statuses
}

// The deletion of the branches beside the fixes of a task, through fix 1, deletes the three beside
// fix 1 and no other: the branch beside fix 2, which a fix the task opened later in the generation
// pushed (a later version adds the task again, or a move back takes it out of its retro), the one
// beside another task and the issue's own branch stand, and GitHub is asked no delete of fix 2's. A
// delete GitHub answers 404 finishes that branch as absent with a line of its own. The row through
// fix 2 then deletes the branch beside fix 2 too, and leaves the other task's and the issue's. A
// delete GitHub answers 422 is read again by the branch's exact ref: where the ref reads 404, the
// branch finishes as absent, not as deleted; where the ref still stands, a 422 is a refusal for
// good that ends the row without retry and tells the issue's architect. A non-rate-limited 403 and
// a listed ref outside the prefix are refusals for good too, each ending the row without retry and
// telling the architect while still deleting fix 1's valid branches. A transient 500 keeps the row
// for its retry while younger than besideBranchesDeleteBound, and at or after that bound ends the
// row and tells the architect. A branch whose name holds a character a URL path reads as its own
// syntax, a `#` or a `%`, is asked of GitHub by its own name, escaped as a path, and deleted. Each
// runs on a whole daemon (besideDaemon), the row on its role-message lane. The red of the fence is
// a row that listed the whole task's prefix, which deleted fix 2's branch with fix 1's.
func TestTheBranchesBesideAFixAreDeleted(t *testing.T) {
	t.Parallel()
	t.Run("the row through fix 1 takes fix 1's branches, a 404 is an absence, and the row through fix 2 the task's rest", func(t *testing.T) {
		t.Parallel()
		d, refs, b := besideDaemon(t)
		refs.Fail(http.MethodDelete, liveRepo, b.fix1[0], http.StatusNotFound, true)
		id := d.queue(record.BesideBranchesDelete{Generation: 1, Task: "default", Through: 1})
		d.until("", "fix 1's row to finish", func() bool { return !d.rowLeft(id) })
		if held := heldBranches(refs, b.fix1...); len(held) != 0 {
			t.Fatalf("after the row through fix 1 %v of fix 1 stand, want none", held)
		}
		deletes := 0
		for _, request := range refs.Requests() {
			if request.Method == http.MethodDelete {
				deletes++
			}
		}
		if deletes != 3 {
			t.Fatalf("the row asked %d deletes, want the 3 the list named", deletes)
		}
		if len(d.besideLines(beside404Line, b.fix1[0])) != 1 || len(d.besideLines(besideDeletedLine, b.fix1[0])) != 0 ||
			len(d.besideLines(besideDeletedLine, b.fix1[1])) != 1 || len(d.besideLines(besideDeletedLine, b.fix1[2])) != 1 {
			t.Fatalf("the lines of fix 1's branches: absent %v %v %v, deleted %v %v %v; want the 404 one absent and the other two deleted",
				d.besideLines(beside404Line, b.fix1[0]), d.besideLines(beside404Line, b.fix1[1]), d.besideLines(beside404Line, b.fix1[2]),
				d.besideLines(besideDeletedLine, b.fix1[0]), d.besideLines(besideDeletedLine, b.fix1[1]), d.besideLines(besideDeletedLine, b.fix1[2]))
		}
		if held := heldBranches(refs, b.fix2, b.other, b.issue); len(held) != 3 {
			t.Fatalf("after the row through fix 1 %v stand, want fix 2's, the other task's and the issue's", held)
		}
		if deletes := requestsOf(refs, http.MethodDelete, b.fix2); len(deletes) != 0 {
			t.Fatalf("GitHub answered the deletes of %s %v, want none: the row through fix 1 never names fix 2", b.fix2, deletes)
		}
		task := d.queue(record.BesideBranchesDelete{Generation: 1, Task: "default", Through: 2})
		d.until("", "the task's row to finish", func() bool { return !d.rowLeft(task) })
		if held := heldBranches(refs, b.fix2, b.other, b.issue); !slices.Equal(held, []string{b.other, b.issue}) {
			t.Fatalf("after the task's row %v stand, want the other task's and the issue's alone", held)
		}
	})
	t.Run("a 422 whose ref still stands is refused for good and tells the architect", func(t *testing.T) {
		t.Parallel()
		d, refs, b := besideDaemon(t)
		architect := d.token(d.key, claim.RoleArchitect)
		d.listener.hold(architect)
		refs.Fail(http.MethodDelete, liveRepo, b.fix1[2], http.StatusUnprocessableEntity, false)
		id := d.queue(record.BesideBranchesDelete{Generation: 1, Task: "default", Through: 1})
		d.until(architect, "the row to finish refused and tell its architect", func() bool {
			return !d.rowLeft(id) && len(d.listener.takenTo(architect, "")) >= 1
		})
		if deletes, reads := requestsOf(refs, http.MethodDelete, b.fix1[2]), requestsOf(refs, http.MethodGet, b.fix1[2]); len(deletes) != 1 ||
			deletes[0] != http.StatusUnprocessableEntity || len(reads) != 1 || reads[0] != http.StatusOK {
			t.Fatalf("GitHub answered the deletes of %s %v and its exact reads %v, want one 422 and one 200 read with no retry", b.fix1[2], deletes, reads)
		}
		if len(d.besideLines(besideForGoodLine, b.fix1[2])) != 1 || len(d.ciLines(besideDroppedLine, id)) != 1 || len(d.ciLines(rowFailedLine, id)) != 0 {
			t.Fatalf("for-good lines %v, dropped lines %v, retry-failed lines %v; want one permanent refusal, one drop line, and no retry",
				d.besideLines(besideForGoodLine, b.fix1[2]), d.ciLines(besideDroppedLine, id), d.ciLines(rowFailedLine, id))
		}
		notices := d.listener.takenTo(architect, "")
		if len(notices) != 1 || notices[0].message != "message-refused on "+d.key || !strings.Contains(notices[0].payload, b.fix1[2]) {
			t.Fatalf("architect notices = %+v, want one message-refused on %s naming %s", notices, d.key, b.fix1[2])
		}
		if held := heldBranches(refs, b.fix1...); !slices.Equal(held, []string{b.fix1[2]}) {
			t.Fatalf("after the refusal %v of fix 1 stand, want only the refused branch %s", held, b.fix1[2])
		}
	})
	t.Run("a 403 is refused for good and tells the architect", func(t *testing.T) {
		t.Parallel()
		d, refs, b := besideDaemon(t)
		architect := d.token(d.key, claim.RoleArchitect)
		d.listener.hold(architect)
		refs.Fail(http.MethodDelete, liveRepo, b.fix1[1], http.StatusForbidden, false)
		id := d.queue(record.BesideBranchesDelete{Generation: 1, Task: "default", Through: 1})
		d.until(architect, "the 403 row to finish refused and tell its architect", func() bool {
			return !d.rowLeft(id) && len(d.listener.takenTo(architect, "")) >= 1
		})
		if deletes := requestsOf(refs, http.MethodDelete, b.fix1[1]); len(deletes) != 1 || deletes[0] != http.StatusForbidden {
			t.Fatalf("GitHub answered the deletes of %s %v, want one 403 with no retry", b.fix1[1], deletes)
		}
		if len(d.besideLines(besideForGoodLine, b.fix1[1])) != 1 || len(d.ciLines(besideDroppedLine, id)) != 1 || len(d.ciLines(rowFailedLine, id)) != 0 {
			t.Fatalf("for-good lines %v, dropped lines %v, retry-failed lines %v; want one permanent refusal, one drop line, and no retry",
				d.besideLines(besideForGoodLine, b.fix1[1]), d.ciLines(besideDroppedLine, id), d.ciLines(rowFailedLine, id))
		}
		notices := d.listener.takenTo(architect, "")
		if len(notices) != 1 || notices[0].message != "message-refused on "+d.key || !strings.Contains(notices[0].payload, "403") {
			t.Fatalf("architect notices = %+v, want one message-refused on %s naming 403", notices, d.key)
		}
		if held := heldBranches(refs, b.fix1...); !slices.Equal(held, []string{b.fix1[1]}) {
			t.Fatalf("after the 403 %v of fix 1 stand, want only %s", held, b.fix1[1])
		}
	})
	t.Run("a 422 whose ref reads 404 finishes as absent", func(t *testing.T) {
		t.Parallel()
		d, refs, b := besideDaemon(t)
		refs.Fail(http.MethodDelete, liveRepo, b.fix1[2], http.StatusUnprocessableEntity, true)
		id := d.queue(record.BesideBranchesDelete{Generation: 1, Task: "default", Through: 1})
		d.until("", "the row to finish", func() bool { return !d.rowLeft(id) })
		if len(d.besideLines(beside422Line, b.fix1[2])) != 1 || len(d.besideLines(besideDeletedLine, b.fix1[2])) != 0 || len(d.ciLines(rowFailedLine, id)) != 0 {
			t.Fatalf("after a 422 of a branch gone: absence lines %v, deletion lines %v, %d failures of the row; want one absence line, no deletion line and no failure",
				d.besideLines(beside422Line, b.fix1[2]), d.besideLines(besideDeletedLine, b.fix1[2]), len(d.ciLines(rowFailedLine, id)))
		}
	})
	t.Run("a 500 keeps the row for its retry inside the bound", func(t *testing.T) {
		t.Parallel()
		d, refs, b := besideDaemon(t)
		refs.Fail(http.MethodDelete, liveRepo, b.fix1[1], http.StatusInternalServerError, false)
		id := d.queue(record.BesideBranchesDelete{Generation: 1, Task: "default", Through: 1})
		d.until("", "the row's retry to finish it", func() bool { return !d.rowLeft(id) })
		if deletes := requestsOf(refs, http.MethodDelete, b.fix1[1]); len(deletes) != 2 || deletes[0] != http.StatusInternalServerError || len(d.besideLines(besideFailedLine, b.fix1[1])) != 1 || len(d.ciLines(rowFailedLine, id)) == 0 {
			t.Fatalf("GitHub answered the deletes of %s %v, failed lines %v, the row failed %d times; want a 500 that kept the row, then its retry's delete",
				b.fix1[1], deletes, d.besideLines(besideFailedLine, b.fix1[1]), len(d.ciLines(rowFailedLine, id)))
		}
		if held := heldBranches(refs, b.fix1...); len(held) != 0 {
			t.Fatalf("after the retry %v of fix 1 stand, want none", held)
		}
	})
	t.Run("a transient 500 past besideBranchesDeleteBound ends the row and tells the architect", func(t *testing.T) {
		t.Parallel()
		d, refs, b := besideDaemon(t)
		architect := d.token(d.key, claim.RoleArchitect)
		d.listener.hold(architect)
		// Two planned 500s: the first runs inside the bound and keeps the row; once the row's
		// created_at is aged past besideBranchesDeleteBound, the second ends the row and tells the
		// architect.
		refs.Fail(http.MethodDelete, liveRepo, b.fix1[1], http.StatusInternalServerError, false)
		refs.Fail(http.MethodDelete, liveRepo, b.fix1[1], http.StatusInternalServerError, false)
		id := d.queue(record.BesideBranchesDelete{Generation: 1, Task: "default", Through: 1})
		d.until("", "the first 500 inside the bound to fail and keep the row", func() bool {
			return len(d.ciLines(rowFailedLine, id)) >= 1
		})
		if !d.rowLeft(id) || len(d.listener.takenTo(architect, "")) != 0 {
			t.Fatalf("after the first 500 inside the bound: rowLeft=%t notices=%+v; want row kept and no architect notice yet",
				d.rowLeft(id), d.listener.takenTo(architect, ""))
		}
		if _, err := d.pool.Exec(d.ctx, `update outbox set created_at = created_at - interval '3 minutes', next_at = now() where id = $1`, id); err != nil {
			t.Fatalf("age beside_branches_delete row %d past its bound: %v", id, err)
		}
		d.wake(record.OutboxKindBesideBranchesDelete)
		d.until(architect, "the aged row to finish at the bound and tell its architect", func() bool {
			return !d.rowLeft(id) && len(d.listener.takenTo(architect, "")) >= 1
		})
		if deletes := requestsOf(refs, http.MethodDelete, b.fix1[1]); len(deletes) != 2 || deletes[0] != http.StatusInternalServerError || deletes[1] != http.StatusInternalServerError {
			t.Fatalf("GitHub answered the deletes of %s %v, want two 500s (one retry inside the bound, then stopped at the bound)", b.fix1[1], deletes)
		}
		if len(d.ciLines(besideDroppedLine, id)) != 1 {
			t.Fatalf("dropped lines = %v, want one at the bound", d.ciLines(besideDroppedLine, id))
		}
		notices := d.listener.takenTo(architect, "")
		if len(notices) != 1 || notices[0].message != "message-refused on "+d.key || !strings.Contains(notices[0].payload, "500") {
			t.Fatalf("architect notices = %+v, want one message-refused on %s naming 500", notices, d.key)
		}
	})
	t.Run("a listed ref outside the prefix is refused for good, nothing is deleted for it, and the architect is told", func(t *testing.T) {
		t.Parallel()
		d, refs, b := besideDaemon(t)
		architect := d.token(d.key, claim.RoleArchitect)
		d.listener.hold(architect)
		prefix, err := claim.BesideFixPrefix(d.key, 1, "default", 1)
		if err != nil {
			t.Fatalf("fix 1's prefix: %v", err)
		}
		issueRef, tagRef := "refs/heads/"+b.issue, "refs/tags/"+b.fix1[1]
		refs.ListAlso(liveRepo, prefix, issueRef, "f000000000000000000000000000000000000000")
		refs.ListAlso(liveRepo, prefix, tagRef, "f100000000000000000000000000000000000000")
		id := d.queue(record.BesideBranchesDelete{Generation: 1, Task: "default", Through: 1})
		d.until(architect, "the refused row to finish and tell its architect", func() bool {
			return !d.rowLeft(id) && len(d.listener.takenTo(architect, "")) >= 1
		})
		if held := heldBranches(refs, b.issue); len(held) != 1 {
			t.Fatalf("after the row the issue's own branch %s stands %v, want it standing: GitHub listed it outside fix 1's prefix", b.issue, held)
		}
		var deletes []string
		for _, request := range refs.Requests() {
			if request.Method == http.MethodDelete {
				deletes = append(deletes, request.Path)
			}
		}
		var want []string
		for _, branch := range b.fix1 {
			want = append(want, "/git/refs/heads/"+branch)
		}
		slices.Sort(deletes)
		slices.Sort(want)
		if !slices.Equal(deletes, want) {
			t.Fatalf("GitHub was asked the deletes %v, want fix 1's three alone, %v", deletes, want)
		}
		for _, outside := range []string{issueRef, tagRef} {
			var refused []map[string]any
			for _, line := range d.ciLines(besideRefusedLine, id) {
				if line["ref"] == outside {
					refused = append(refused, line)
				}
			}
			if len(refused) == 0 || refused[0]["level"] != "WARN" {
				t.Fatalf("the refusal lines of %s = %v, want one at WARN naming the ref", outside, refused)
			}
		}
		if held := heldBranches(refs, b.fix1...); len(held) != 0 {
			t.Fatalf("after the row %v of fix 1 stand, want none: the refusal leaves the list's own branches to their deletes", held)
		}
		if len(d.ciLines(besideDroppedLine, id)) != 1 || len(d.ciLines(rowFailedLine, id)) != 0 {
			t.Fatalf("after the refusal: dropped lines %v, retry-failed lines %v; want one drop line and no retry",
				d.ciLines(besideDroppedLine, id), d.ciLines(rowFailedLine, id))
		}
		notices := d.listener.takenTo(architect, "")
		if len(notices) != 1 || notices[0].message != "message-refused on "+d.key || !strings.Contains(notices[0].payload, issueRef) || !strings.Contains(notices[0].payload, tagRef) {
			t.Fatalf("architect notices = %+v, want one message-refused on %s naming %s and %s", notices, d.key, issueRef, tagRef)
		}
	})
	t.Run("a branch whose name holds a character of a URL's own syntax is deleted by its own name", func(t *testing.T) {
		t.Parallel()
		d, refs, b := besideDaemon(t)
		// A `#` would end the path at the fragment, and a `%41` would reach GitHub as `A`: each
		// asks GitHub about another branch, b.fix1[2] or one nobody holds, unless the name is
		// escaped as a path (ghbranch.RefPath).
		odd := []string{b.fix1[2] + "#2", b.fix1[2] + "%41"}
		for i, name := range odd {
			refs.Set(liveRepo, name, string(rune('e'+i))+"100000000000000000000000000000000000000")
		}
		id := d.queue(record.BesideBranchesDelete{Generation: 1, Task: "default", Through: 1})
		d.until("", "the row to finish", func() bool { return !d.rowLeft(id) })
		if held := heldBranches(refs, append(slices.Clone(b.fix1), odd...)...); len(held) != 0 {
			t.Fatalf("after the row %v of fix 1 stand, want none: each delete names the branch GitHub listed", held)
		}
		for _, name := range odd {
			if deletes := requestsOf(refs, http.MethodDelete, name); len(deletes) != 1 || deletes[0] != http.StatusNoContent ||
				len(d.besideLines(besideDeletedLine, name)) != 1 {
				t.Fatalf("GitHub answered the deletes of %s %v, and the daemon logged %d deletions of it; want one delete answered 204, logged once",
					name, deletes, len(d.besideLines(besideDeletedLine, name)))
			}
		}
		if held := heldBranches(refs, b.fix2, b.other, b.issue); len(held) != 3 {
			t.Fatalf("after the row %v stand, want every branch outside fix 1's", held)
		}
	})
}
