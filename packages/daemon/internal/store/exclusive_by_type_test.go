package store

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// TestAFactCountsByItsTypeOnceWhenItCommitsExclusive drives the producer of the minute line's
// exclusiveByType through the runner: a fact that commits exclusive by its scope counts once, a fact
// that commits exclusive after a fallback from its shared first attempt counts once, a shared
// commit, an exclusive fact that rolls back and an exclusive write that is no fact count nothing,
// and the next minute reads {}.
//
// Not parallel: the minute reading is process-wide, and a parallel test's commit would count in it.
func TestAFactCountsByItsTypeOnceWhenItCommitsExclusive(t *testing.T) {
	pool := migratedStore(t).Pool()
	pool.UseProject("project")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	nothing := func(context.Context, pgx.Tx) error { return nil }
	treelock.Minute(time.Now())

	if err := TransactScoped(treelock.WithFact(ctx, "BasePush", true), pool, "base push", treelock.Exclusive(), nothing); err != nil {
		t.Fatal(err)
	}
	attempt := 0
	if err := TransactScoped(treelock.WithFact(ctx, "GateRegistered", true), pool, "registration", treelock.ForTrees("A"), func(context.Context, pgx.Tx) error {
		if attempt++; attempt == 1 {
			return treelock.ErrNeedsExclusive
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := TransactScoped(treelock.WithFact(ctx, "ClaimReady", true), pool, "ready", treelock.ForTrees("B"), nothing); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("planted refusal")
	if err := TransactScoped(treelock.WithFact(ctx, "BasePush", true), pool, "base push that rolls back", treelock.Exclusive(), func(context.Context, pgx.Tx) error {
		return refused
	}); !errors.Is(err, refused) {
		t.Fatalf("rolled-back write: %v, want the planted refusal", err)
	}
	if err := TransactScoped(ctx, pool, "a writer that is no fact", treelock.Exclusive(), nothing); err != nil {
		t.Fatal(err)
	}

	want := map[string]int{"BasePush": 1, "GateRegistered": 1}
	if got := treelock.Minute(time.Now()).ExclusiveByType; !maps.Equal(got, want) {
		t.Fatalf("exclusiveByType = %v, want %v", got, want)
	}
	if got := treelock.Minute(time.Now()).ExclusiveByType; got == nil || len(got) != 0 {
		t.Fatalf("exclusiveByType of a minute with no exclusive fact = %#v, want an empty map", got)
	}
}
