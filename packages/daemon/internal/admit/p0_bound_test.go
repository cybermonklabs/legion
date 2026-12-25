package admit

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func p0BoundChange(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string, mode store.P0BoundMode, bound int) {
	t.Helper()
	change := intake.P0BoundChanged{Change: store.P0BoundChange{Mode: mode, Bound: bound,
		By: store.PauseActor{Kind: store.PauseByOperator}, Reason: "the gateway refuses whole sessions", At: fixedNow}}
	if _, err := applyRankedFact(t, context.Background(), pool, "api", eventID, change, engineStub{}, admission); err != nil {
		t.Fatalf("apply the P0 bound change %s: %v", eventID, err)
	}
}

const (
	p0P1Holder = "LEGION-1"
	p0P1Queued = "LEGION-80"
)

func p0P0Holders(held int) []string {
	keys := make([]string, held)
	for i := range keys {
		keys[i] = "LEGION-" + string(rune('2'+i))
	}
	return keys
}

func p0P0Waiting(waiting int) []string {
	keys := make([]string, waiting)
	for i := range keys {
		keys[i] = "LEGION-9" + string(rune('0'+i))
	}
	return keys
}

func p0Line(t *testing.T, pool *pgxpool.Pool, held, waiting int) []string {
	t.Helper()
	p0Holder(t, pool, p0P1Holder, "A", record.P1)
	for i, key := range p0P0Holders(held) {
		p0Holder(t, pool, key, "B"+string(rune('a'+i)), record.P0)
	}
	p0Queued(t, pool, p0P1Queued, "C", record.P1, nil)
	keys := p0P0Waiting(waiting)
	for i, key := range keys {
		p0Queued(t, pool, key, "D"+string(rune('a'+i)), record.P0, nil)
	}
	return keys
}

func p0HoldersNow(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return holdersNow(t, pool).P0
}

func TestWithNoBoundEveryP0IssueStarts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	waiting := p0Line(t, pool, 4, 5)

	tick(t, pool, admission, "tick")

	for _, key := range waiting {
		if !holdsSlot(t, pool, key) {
			t.Errorf("%s, at P0 with no bound, holds no slot", key)
		}
	}
	if holdsSlot(t, pool, "LEGION-80") {
		t.Error("LEGION-80, at P1 at a full cap, holds a slot")
	}
	if got := p0HoldersNow(t, pool); got != 9 {
		t.Fatalf("%d P0 issues hold a slot, want all 9", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestAtTheBoundAP0IssueWaitsFirstInTheLineAndTheRefusalIsLogged(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
	admission.UseP0Bound(new(2))
	waiting := p0Line(t, pool, 2, 1)

	tick(t, pool, admission, "tick")

	if holdsSlot(t, pool, waiting[0]) {
		t.Fatalf("%s holds a slot with two P0 holders at a bound of 2", waiting[0])
	}
	want := append(p0P0Holders(2), waiting...)
	want = append(want, p0P1Holder, p0P1Queued)
	if line := waitingLine(t, pool, testProject); !reflect.DeepEqual(line, want) {
		t.Fatalf("the waiting line is %v, want %v: a P0 issue at the bound waits ahead of every P1, behind the P0 rows held", line, want)
	}
	refusals := loggedAs(t, &logged, p0BoundRefusalMessage)
	if len(refusals) != 1 || refusals[0]["issue"] != waiting[0] || refusals[0]["p0_bound"] != float64(2) || refusals[0]["p0_holders"] != float64(2) {
		t.Fatalf("the refusals logged = %v, want one naming %s, p0_bound 2 and p0_holders 2; the log:\n%s", refusals, waiting[0], logged.String())
	}
}

const p0BoundRefusalMessage = "admission holds a P0 issue at the P0 bound"

func TestABoundSetLiveReplacesTheConfiguredOneUntilItIsCleared(t *testing.T) {
	t.Parallel()
	t.Run("a number", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		admission.UseP0Bound(new(2))
		waiting := p0Line(t, pool, 2, 2)
		tick(t, pool, admission, "tick")
		if got := p0HoldersNow(t, pool); got != 2 {
			t.Fatalf("%d P0 issues hold a slot under legion.yaml's bound of 2, want 2", got)
		}

		p0BoundChange(t, pool, admission, "set-3", store.P0BoundSet, 3)
		if got := p0HoldersNow(t, pool); got != 3 || !holdsSlot(t, pool, waiting[0]) {
			t.Fatalf("%d P0 issues hold a slot after a live bound of 3, want 3, %s among them", got, waiting[0])
		}

		p0BoundChange(t, pool, admission, "clear", store.P0BoundCleared, 0)
		tick(t, pool, admission, "after-clear")
		if got := p0HoldersNow(t, pool); got != 3 || holdsSlot(t, pool, waiting[1]) {
			t.Fatalf("%d P0 issues hold a slot after the clear, %s among them = %v; want 3, it not among them",
				got, waiting[1], holdsSlot(t, pool, waiting[1]))
		}
	})

	t.Run("none", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		admission.UseP0Bound(new(2))
		waiting := p0Line(t, pool, 2, 2)
		tick(t, pool, admission, "tick")
		if got := p0HoldersNow(t, pool); got != 2 {
			t.Fatalf("%d P0 issues hold a slot under legion.yaml's bound of 2, want 2", got)
		}

		p0BoundChange(t, pool, admission, "unbounded", store.P0BoundUnbounded, 0)
		for _, key := range waiting {
			if !holdsSlot(t, pool, key) {
				t.Errorf("%s holds no slot after the bound was set to none, whatever legion.yaml says", key)
			}
		}
		if holdsSlot(t, pool, "LEGION-80") {
			t.Error("LEGION-80, at P1 at a full cap, holds a slot")
		}
	})

	t.Run("a lower number stops nothing", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		p0Line(t, pool, 3, 1)
		tick(t, pool, admission, "tick")
		if got := p0HoldersNow(t, pool); got != 4 {
			t.Fatalf("%d P0 issues hold a slot with no bound, want 4", got)
		}

		p0BoundChange(t, pool, admission, "set-1", store.P0BoundSet, 1)
		if got := p0HoldersNow(t, pool); got != 4 {
			t.Fatalf("%d P0 issues hold a slot after a bound of 1, want the 4 that held one: a bound takes no slot back", got)
		}
	})
}
