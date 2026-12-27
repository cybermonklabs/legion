package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestAPassDuringAReleasesWriteReadsTheChildAtTheStatusTheReleaseWrites(t *testing.T) {
	t.Parallel()
	const child = "LEGION-219"
	a := newAdoptionHarness(t, 2)
	a.observe(child, 1, "icebox", adoptionTree, false)
	a.shows(child, "backlog", adoptionTree, 2, false)
	copied := func() string {
		t.Helper()
		var status string
		if err := a.store.Pool().QueryRow(context.Background(), `select status from dispatch_issues where key = $1`, child).Scan(&status); err != nil {
			t.Fatalf("read the copy of %s: %v", child, err)
		}
		return status
	}
	var during string
	var before int64
	if err := a.store.Pool().QueryRow(context.Background(), `select coalesce(max(id), 0) from outbox`).Scan(&before); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	if a.statuses.before == nil {
		a.statuses.before = map[string]func(){}
	}
	a.statuses.before[child] = func() {
		a.apply("pass-while-the-write-is-held", intake.ControllerTick{})
		during = copied()
	}

	if recorder := a.release(child); recorder.Code != http.StatusOK {
		t.Fatalf("release of %s = %d %s, want released", child, recorder.Code, recorder.Body)
	}
	if during != "todo" {
		t.Fatalf("while the release's write of %s was held, the copy of Dispatch the admission pass read showed %q, want todo, the status the release writes", child, during)
	}
	rows, err := a.store.Pool().Query(context.Background(), `select payload::text from outbox where id > $1 and payload::text like '%' || $2 || ' (%'`, before, child)
	if err != nil {
		t.Fatalf("read the outbox rows that name %s: %v", child, err)
	}
	defer rows.Close()
	atTodo := 0
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read an outbox row: %v", err)
		}
		if strings.Contains(payload, child+" (backlog)") {
			t.Fatalf("a row queued while the write was held names %s at the status the write replaces: %s", child, payload)
		}
		if strings.Contains(payload, child+" (todo)") {
			atTodo++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox rows that name %s: %v", child, err)
	}
	if atTodo == 0 {
		t.Fatalf("no row queued during the release names %s (todo): the pass while the write was held held %s on no child, and this test proves nothing", child, adoptionTree)
	}
}

func TestARefusedReleaseWritePutsTheReadStatusBackInTheCopy(t *testing.T) {
	t.Parallel()
	const child = "LEGION-219"
	a := newAdoptionHarness(t, 2)
	a.observe(child, 1, "backlog", adoptionTree, false)
	a.shows(child, "backlog", adoptionTree, 1, false)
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
