package admit

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// TestARetainedListingThatFailsRollsBackAloneAndIsDroppedAfterSixPassesInARow holds three retained listings in one owed
// pass, each moving a done root, as a finished run leaves it, back to todo into a live tree (the listings production
// retains: NeedsRetainedListing holds for each). The store refuses the move of one of them. That listing rolls back
// alone: the other moves its issue, the pass admits the tree, and the refused listing stays retained for the next owed
// pass, with a warning per failure. At its sixth failure in a row it is dropped with one error naming the issue, the
// error and the count, admission tells the daemon of the drop once so it lists the issue again, and the owed pass pays.
// The listing after that queues it again, and it applies once the store takes it (INFRA-9179).
func TestARetainedListingThatFailsRollsBackAloneAndIsDroppedAfterSixPassesInARow(t *testing.T) {
	t.Parallel()
	const tree, good, bad, after = "LEGION-168", "LEGION-214", "LEGION-215", "LEGION-216"
	const refused = "the test refuses to move LEGION-215 into a tree"
	listing := func(key, rank string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: key, Parent: tree,
			Rank: rank, HandedOver: handed, StatusChanged: true}
	}
	pool := migratedPool(t)
	logs := &testlog.Buffer{}
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(logs, nil)))
	var told struct {
		sync.Mutex
		drops [][]string
	}
	admission.UseRetainedListingDrop(func(keys []string) {
		told.Lock()
		defer told.Unlock()
		told.drops = append(told.drops, keys)
	})
	drops := func() [][]string {
		told.Lock()
		defer told.Unlock()
		return slices.Clone(told.drops)
	}
	putIssue(t, pool, queuedRoot(tree, "", "A", 1))
	for _, seed := range []struct{ key, rank string }{{good, "B"}, {bad, "C"}, {after, "D"}} {
		done := queuedRoot(seed.key, "", seed.rank, 1)
		done.Phase, done.Generation, done.Status, done.DispatchStatus = phase.Done, 2, record.DoneStatus, record.DoneStatus
		if !NeedsRetainedListing(&done, listing(seed.key, seed.rank)) {
			t.Fatalf("the listing of %s is not one production retains", seed.key)
		}
		putIssue(t, pool, done)
	}
	seedNoRankRoute(t, pool)
	for _, statement := range []string{
		`create function refuse_listing_move() returns trigger language plpgsql as $$ begin raise exception '` + refused + `'; end $$`,
		`create trigger refuse_listing_move before update on issues for each row
			when (new.key = '` + bad + `' and new.parent is distinct from old.parent) execute function refuse_listing_move()`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("make the store refuse the move of %s: %v", bad, err)
		}
	}
	admission.QueueRetainedListings(context.Background(), []intake.DispatchIssue{listing(good, "B"), listing(bad, "C"), listing(after, "D")})
	pass := func(n int) {
		t.Helper()
		if err := store.TransactScoped(t.Context(), testpg.ForProject(pool), "settle the retained trees", treelock.Exclusive(),
			admission.ReconcileRetainedTrees(Handlers(record.NewStore(), testProject, admission.engine, admission)...)); err != nil {
			t.Fatalf("owed pass %d: the retained tree work ended with %v, want the refused listing to roll back alone", n, err)
		}
		_, _, last := admission.OwedPasses()
		applyOwedPass(t, pool, admission, last.Began)
	}
	retained := func() []string {
		admission.mu.Lock()
		defer admission.mu.Unlock()
		var keys []string
		for key := range admission.retainedListings {
			keys = append(keys, key)
		}
		return keys
	}

	pass(1)
	if got := issue(t, pool, good); got.Tree != tree || got.LastDispatchSeq != 2 {
		t.Fatalf("after owed pass 1, %s stands in the tree of %s at seq %d, want %s at seq 2: the listing beside the refused one applies",
			good, got.Tree, got.LastDispatchSeq, tree)
	}
	if got := issue(t, pool, tree); got.Status != "in_progress" {
		t.Fatalf("after owed pass 1, %s is %s, want the pass to have admitted it while the refused listing waits", tree, got.Status)
	}
	if got := issue(t, pool, bad); got.Tree != bad || got.LastDispatchSeq != 1 {
		t.Fatalf("after owed pass 1, %s stands in the tree of %s at seq %d, want its own tree at seq 1: the refused listing rolls back",
			bad, got.Tree, got.LastDispatchSeq)
	}
	if got := issue(t, pool, after); got.Tree != tree || got.LastDispatchSeq != 2 {
		t.Fatalf("after owed pass 1, %s stands in the tree of %s at seq %d, want %s at seq 2: the listing after the refused one applies too",
			after, got.Tree, got.LastDispatchSeq, tree)
	}
	for n := 2; n <= 5; n++ {
		pass(n)
	}
	if keys := retained(); len(keys) != 1 || keys[0] != bad {
		t.Fatalf("after five refused passes the retained listings are %v, want only %s's, kept for the next owed pass", keys, bad)
	}
	if owed, paid, _ := admission.OwedPasses(); owed <= paid {
		t.Fatalf("after five refused passes, owed %d and paid %d, want the pass still owed while %s's listing is retained", owed, paid, bad)
	}
	if got := drops(); len(got) != 0 {
		t.Fatalf("after five refused passes admission told the daemon of the drops %v, want none: the listing is still retained", got)
	}
	warned := loggedAs(t, logs, "admission: a retained listing failed and rolled back alone; it stays retained for the next owed pass")
	if len(warned) != 5 {
		t.Fatalf("five refused passes wrote %d warnings, want one per failure: %s", len(warned), logs.String())
	}
	for i, line := range warned {
		if line["level"] != "WARN" || line["issue"] != bad || line["failures"] != float64(i+1) || line["limit"] != float64(6) ||
			!strings.Contains(line["error"].(string), refused) {
			t.Fatalf("warning %d = %v, want level WARN, issue %s, failures %d, limit 6 and the store's refusal", i+1, line, bad, i+1)
		}
	}

	pass(6)
	if keys := retained(); len(keys) != 0 {
		t.Fatalf("after the sixth refused pass the retained listings are %v, want %s's dropped", keys, bad)
	}
	dropped := loggedAs(t, logs, "admission: a retained listing failed in owed passes in a row and is dropped; a later listing of its issue queues it again")
	if len(dropped) != 1 || dropped[0]["level"] != "ERROR" || dropped[0]["issue"] != bad || dropped[0]["failures"] != float64(6) ||
		!strings.Contains(dropped[0]["error"].(string), refused) {
		t.Fatalf("the sixth refused pass wrote %d drop lines %v, want one error naming %s, six failures and the store's refusal: %s",
			len(dropped), dropped, bad, logs.String())
	}
	if got := drops(); len(got) != 1 || !slices.Equal(got[0], []string{bad}) {
		t.Fatalf("after the sixth refused pass admission told the daemon of the drops %v, want one, of %s alone", got, bad)
	}
	if n := len(loggedAs(t, logs, "admission: a retained listing failed and rolled back alone; it stays retained for the next owed pass")); n != 5 {
		t.Fatalf("the sixth refused pass wrote a warning too (%d in all), want only the drop line", n)
	}
	if owed, paid, _ := admission.OwedPasses(); owed > paid {
		t.Fatalf("after the drop, owed %d and paid %d, want the owed pass paid", owed, paid)
	}

	if _, err := pool.Exec(t.Context(), `drop trigger refuse_listing_move on issues`); err != nil {
		t.Fatalf("let the store take the move of %s: %v", bad, err)
	}
	admission.QueueRetainedListings(context.Background(), []intake.DispatchIssue{listing(bad, "C")})
	if keys := retained(); len(keys) != 1 || keys[0] != bad {
		t.Fatalf("the listing pass after the drop left the retained listings %v, want %s's queued again", keys, bad)
	}
	pass(7)
	if got := issue(t, pool, bad); got.Tree != tree || got.LastDispatchSeq != 2 {
		t.Fatalf("after the listing was queued again, %s stands in the tree of %s at seq %d, want %s at seq 2", bad, got.Tree, got.LastDispatchSeq, tree)
	}
	if keys := retained(); len(keys) != 0 {
		t.Fatalf("after the queued listing applied, the retained listings are %v, want none", keys)
	}
	if owed, paid, _ := admission.OwedPasses(); owed > paid {
		t.Fatalf("after the queued listing applied, owed %d and paid %d, want the owed pass paid", owed, paid)
	}
	if got := drops(); len(got) != 1 {
		t.Fatalf("after the queued listing applied admission told the daemon of %d drops, want still the one", len(got))
	}
	if n := len(loggedAs(t, logs, "admission: a retained listing failed and rolled back alone; it stays retained for the next owed pass")); n != 5 {
		t.Fatalf("the listing queued after the drop wrote %d warnings in all, want the count to start again and stay at the first five", n)
	}
}
