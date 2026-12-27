package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

type releaseWindow struct {
	copied   string
	recorded bool
	named    []string
}

func releaseWithAPassInItsWriteWindow(t *testing.T, a *adoptionHarness, child string) releaseWindow {
	t.Helper()
	ctx := context.Background()
	var before int64
	if err := a.store.Pool().QueryRow(ctx, `select coalesce(max(id), 0) from outbox`).Scan(&before); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	var window releaseWindow
	if a.statuses.before == nil {
		a.statuses.before = map[string]func(){}
	}
	a.statuses.before[child] = func() {
		a.apply("pass-while-the-write-is-held", intake.ControllerTick{})
		if err := a.store.Pool().QueryRow(ctx, `select status from dispatch_issues where key = $1`, child).Scan(&window.copied); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the copy of %s: %v", child, err)
		}
		if err := a.store.Pool().QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, child).Scan(&window.recorded); err != nil {
			t.Fatalf("read whether %s is recorded: %v", child, err)
		}
		rows, err := a.store.Pool().Query(ctx, `select payload::text from outbox where id > $1 and payload::text like '%' || $2 || ' (%'`, before, child)
		if err != nil {
			t.Fatalf("read the outbox rows that name %s: %v", child, err)
		}
		defer rows.Close()
		for rows.Next() {
			var payload string
			if err := rows.Scan(&payload); err != nil {
				t.Fatalf("read an outbox row: %v", err)
			}
			window.named = append(window.named, payload)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the outbox rows that name %s: %v", child, err)
		}
	}
	if recorder := a.release(child); recorder.Code != http.StatusOK {
		t.Fatalf("release of %s = %d %s, want released", child, recorder.Code, recorder.Body)
	}
	return window
}

func TestAPassDuringAReleasesWriteReadsARecordedChildAtTheStatusTheReleaseWrites(t *testing.T) {
	t.Parallel()
	const child = "LEGION-219"
	a := newAdoptionHarness(t, 2)
	// The daemon records a child under a live tree when Dispatch shows it at todo; a person then moves it
	// back to backlog, where its record stays, and the architect releases it again.
	a.observe(child, 1, "todo", adoptionTree, false)
	a.observe(child, 2, "backlog", adoptionTree, false)
	a.shows(child, "backlog", adoptionTree, 2, false)

	window := releaseWithAPassInItsWriteWindow(t, a, child)
	if !window.recorded {
		t.Fatalf("%s was not recorded before its release's write: this case needs a recorded child", child)
	}
	if window.copied != "todo" {
		t.Fatalf("while the release's write of %s was held, the copy of Dispatch the admission pass read showed %q, want todo, the status the release writes", child, window.copied)
	}
	atTodo := 0
	for _, payload := range window.named {
		if strings.Contains(payload, child+" (backlog)") {
			t.Fatalf("a row queued while the write was held names %s at the status the write replaces: %s", child, payload)
		}
		if strings.Contains(payload, child+" (todo)") {
			atTodo++
		}
	}
	if atTodo == 0 {
		t.Fatalf("no row queued while the write was held names %s (todo), want the parent's hold computed on todo; rows: %v", child, window.named)
	}
}

// The parent-waits e2e test (parent_waits_live_test.go:219-235) requires, after an architect releases a
// child the daemon has not recorded, that the parent's worker is told the issue waits in
// awaiting_children on the child at todo, that the parent waits on it, and that the child is recorded
// in the parent's tree. A pass that runs while the release's write is held judges the parent on the
// status the write sets, never on the one it replaces (the lead's ruling of 2026-12-27, release side 2).
func TestAPassDuringAReleasesWriteHoldsTheParentOnAnUnrecordedChildAtTheStatusTheReleaseWrites(t *testing.T) {
	t.Parallel()
	const child = "LEGION-219"
	a := newAdoptionHarness(t, 2)
	a.shows(child, "backlog", adoptionTree, 2, false)

	window := releaseWithAPassInItsWriteWindow(t, a, child)
	if window.recorded {
		t.Fatalf("%s was recorded before its release's write: this case needs a child the daemon has not recorded", child)
	}
	atTodo := 0
	for _, payload := range window.named {
		if strings.Contains(payload, child+" (backlog)") {
			t.Fatalf("a row queued while the release's write was held names %s at backlog, the status the write replaces: %s; want the parent told it waits on %s (todo), "+
				"as parent_waits_live_test.go:219-235 requires (the lead's ruling of 2026-12-27, release side 2)", child, payload, child)
		}
		if strings.Contains(payload, child+" (todo)") {
			atTodo++
		}
	}
	if atTodo == 0 {
		t.Fatalf("no row queued while the release's write was held names %s (todo); want %s told it waits in awaiting_children on %s (todo), "+
			"as parent_waits_live_test.go:219-235 requires (the lead's ruling of 2026-12-27, release side 2); rows: %v", child, adoptionTree, child, window.named)
	}
	if parent := a.record(adoptionTree); parent.ChildrenWait == nil || !slices.Contains(parent.ChildrenWait.Children, child) {
		t.Fatalf("%s after the release waits on %+v, want it in awaiting_children on %s, as parent_waits_live_test.go:219-235 requires", adoptionTree, parent.ChildrenWait, child)
	}
	if got := a.record(child); got.Tree != adoptionTree {
		t.Fatalf("%s after the release is recorded in the tree of %q, want %s's, as parent_waits_live_test.go:219-235 requires", child, got.Tree, adoptionTree)
	}
}

func TestARefusedReleaseWritePutsTheReadStatusBackInTheCopy(t *testing.T) {
	t.Parallel()
	const child = "LEGION-219"
	a := newAdoptionHarness(t, 2)
	a.observe(child, 1, "todo", adoptionTree, false)
	a.observe(child, 2, "backlog", adoptionTree, false)
	a.shows(child, "backlog", adoptionTree, 2, false)
	var recorded bool
	if err := a.store.Pool().QueryRow(context.Background(), `select exists (select 1 from issues where key = $1)`, child).Scan(&recorded); err != nil || !recorded {
		t.Fatalf("%s recorded before its release = %t (%v), want it recorded: this case covers a recorded child; an unrecorded one is TestARefusedReleaseWriteOfAnUnrecordedChildLeavesNoTodoDispatchDidNotTake", child, recorded, err)
	}
	a.statuses.writeBackErr = &dispatch.Error{Status: http.StatusUnprocessableEntity, Code: "INVALID_STATUS", Message: "todo is refused for this issue"}
	if recorder := a.release(child); recorder.Code == http.StatusOK {
		t.Fatalf("release of %s with its write refused = %d %s, want the refusal answered", child, recorder.Code, recorder.Body)
	}
	var status string
	if err := a.store.Pool().QueryRow(context.Background(), `select status from dispatch_issues where key = $1`, child).Scan(&status); err != nil {
		t.Fatalf("read the copy of %s: %v", child, err)
	}
	if status != "backlog" {
		t.Fatalf("after Dispatch refused the release's write of %s, the copy shows %q, want backlog: the copy keeps no status Dispatch never took", child, status)
	}
}

// Option A (the lead's ruling of 2026-12-27, release side 2) enters a child the daemon has not
// recorded into the copy at todo before the release writes it. When Dispatch refuses that write, the
// copy shows the child at the status Dispatch holds, no row names it at todo, the parent is judged on
// that status, and the daemon keeps nothing Dispatch did not take.
func TestARefusedReleaseWriteOfAnUnrecordedChildLeavesNoTodoDispatchDidNotTake(t *testing.T) {
	t.Parallel()
	const child = "LEGION-219"
	ctx := context.Background()
	a := newAdoptionHarness(t, 2)
	a.shows(child, "backlog", adoptionTree, 2, false)
	var recorded bool
	if err := a.store.Pool().QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, child).Scan(&recorded); err != nil || recorded {
		t.Fatalf("%s recorded before its release = %t (%v), want it unrecorded: this case needs a child the daemon has not recorded", child, recorded, err)
	}
	var before int64
	if err := a.store.Pool().QueryRow(ctx, `select coalesce(max(id), 0) from outbox`).Scan(&before); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	// Dispatch refuses the keyed write and names its key back (Echoed): a refusal it stored, so the
	// write never lands. A 4xx that names no key back is unsettled, and its asker rightly stays.
	a.statuses.writeBackErr = &dispatch.Error{Status: http.StatusUnprocessableEntity, Code: "INVALID_STATUS", Message: "todo is refused for this issue", Echoed: true}
	if recorder := a.release(child); recorder.Code == http.StatusOK {
		t.Fatalf("release of %s with its write refused = %d %s, want the refusal answered", child, recorder.Code, recorder.Body)
	}
	a.apply("pass-after-the-refusal", intake.ControllerTick{})

	var status string
	if err := a.store.Pool().QueryRow(ctx, `select status from dispatch_issues where key = $1`, child).Scan(&status); err != nil {
		t.Fatalf("read the copy of %s after Dispatch refused the release's write: %v; want it at backlog, the status Dispatch holds", child, err)
	}
	if status != "backlog" {
		t.Fatalf("after Dispatch refused the release's write of unrecorded %s, the copy shows %q, want backlog: the copy keeps no status Dispatch never took", child, status)
	}
	var named []string
	rows, err := a.store.Pool().Query(ctx, `select payload::text from outbox where id > $1 and payload::text like '%' || $2 || ' (todo)%'`, before, child)
	if err != nil {
		t.Fatalf("read the outbox rows that name %s (todo): %v", child, err)
	}
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read an outbox row: %v", err)
		}
		named = append(named, payload)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox rows that name %s (todo): %v", child, err)
	}
	if len(named) != 0 {
		t.Fatalf("after Dispatch refused the release's write of %s, rows name it at todo, a status that never landed: %v; want the parent judged on backlog, as Dispatch shows it", child, named)
	}
	var kept string
	if err := a.store.Pool().QueryRow(ctx, `select status from issues where key = $1`, child).Scan(&kept); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the record of %s: %v", child, err)
	}
	if kept == "todo" {
		t.Fatalf("after Dispatch refused the release's write of %s, the daemon records it at todo, want no record of a status Dispatch did not take", child)
	}
	var askers int
	if err := a.store.Pool().QueryRow(ctx, `select count(*) from own_write_askers where issue = $1 and status = 'todo'`, child).Scan(&askers); err != nil || askers != 0 {
		t.Fatalf("after Dispatch refused the release's write of %s, own_write_askers holds %d rows of its todo write (%v), want none: Dispatch did not take it", child, askers, err)
	}
}
