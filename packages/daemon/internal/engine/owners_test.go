package engine_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

type (
	factX struct{}
	factY struct{}
	factK struct{}
)

// A vocabulary kind no row owns is refused at boot, naming it; an engine with an owner table
// refuses, before it opens anything, a fact whose kind the table does not list.
func TestAnUnownedFactIsRefusedAtBootAndAtRunTime(t *testing.T) {
	t.Parallel()
	x := engine.KindOf(factX{})
	if _, err := engine.NewOwners([]engine.Kind{x}, nil); !errors.Is(err, engine.ErrUnowned) || !strings.Contains(err.Error(), string(x)) {
		t.Fatalf("NewOwners of an unowned kind returned %v, want ErrUnowned naming %s", err, x)
	}
	owners, err := engine.NewOwners([]engine.Kind{x}, []engine.Owned{engine.Own[factX]("workflow", engine.Final)})
	if err != nil {
		t.Fatalf("NewOwners: %v", err)
	}
	st := storeRig(t, "")
	e := newEngine(t, engine.Config{Owners: owners, Pool: st.PG()})
	y := engine.KindOf(factY{})
	opened := false
	if marked(t, st, "1") {
		t.Fatal("the fresh database already has the mark")
	}
	_, err = e.Submit(context.Background(), engine.Task{
		Name: "unowned", Keys: []engine.Key{engine.Global()}, Root: engine.AllTrees(),
		Fact: &engine.FactMark{Kind: y, Repeat: engine.Final, Source: "test", EventID: "1"},
		Open: engine.Write(st.PG(), func(context.Context, pg.Tx, engine.Turn) (engine.Outcome, error) {
			opened = true
			return engine.Outcome{}, nil
		}),
	})
	if !errors.Is(err, engine.ErrUnownedFact) || !strings.Contains(err.Error(), string(y)) {
		t.Fatalf("Submit of an unowned fact returned %v, want ErrUnownedFact naming %s", err, y)
	}
	if opened {
		t.Fatal("the unowned fact's task was opened")
	}
	if marked(t, st, "1") {
		t.Fatal("the refused unowned fact wrote a processed_events row")
	}
	if s := e.Series(); s.QueuedTasks != 0 || s.Tasks != 0 {
		t.Fatalf("the unowned fact took a place or ran: %+v", s)
	}
	_, err = e.Submit(context.Background(), engine.Task{
		Name: "owned, other policy", Keys: []engine.Key{engine.Global()}, Root: engine.AllTrees(),
		Fact: &engine.FactMark{Kind: x, Repeat: engine.Judge, Source: "test", EventID: "1"},
		Open: func(context.Context) error { opened = true; return nil },
	})
	if !errors.Is(err, engine.ErrInvalidTask) || opened {
		t.Fatalf("Submit of a fact marked with a policy its owner row does not say returned %v (opened %t), want ErrInvalidTask", err, opened)
	}
}

// A kind listed under two owners is refused at boot, naming the kind and both owners.
func TestAFactWithTwoOwnersIsRefusedAtBoot(t *testing.T) {
	t.Parallel()
	k := engine.KindOf(factK{})
	_, err := engine.NewOwners([]engine.Kind{k}, []engine.Owned{
		engine.Own[factK]("a", engine.Final),
		engine.Own[factK]("b", engine.Final),
	})
	if !errors.Is(err, engine.ErrTwoOwners) {
		t.Fatalf("NewOwners of a kind with two owners returned %v, want ErrTwoOwners", err)
	}
	for _, name := range []string{string(k), " a ", " b"} {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("the refusal %q does not name %q", err, name)
		}
	}
}

// A row whose kind the vocabulary does not name, or with no repeat policy, is refused at boot,
// naming its kind; a full table checks each kind it lists.
func TestAnOwnerRowOutsideTheVocabularyOrWithoutAPolicyIsRefused(t *testing.T) {
	t.Parallel()
	x, k := engine.KindOf(factX{}), engine.KindOf(factK{})
	if _, err := engine.NewOwners([]engine.Kind{x}, []engine.Owned{
		engine.Own[factX]("workflow", engine.Final), engine.Own[factK]("workflow", engine.Final),
	}); !errors.Is(err, engine.ErrNotAFact) || !strings.Contains(err.Error(), string(k)) {
		t.Fatalf("NewOwners of a row outside the vocabulary returned %v, want ErrNotAFact naming %s", err, k)
	}
	if _, err := engine.NewOwners([]engine.Kind{x}, []engine.Owned{engine.Own[factX]("workflow", 0)}); !errors.Is(err, engine.ErrNoPolicy) || !strings.Contains(err.Error(), string(x)) {
		t.Fatalf("NewOwners of a row with no policy returned %v, want ErrNoPolicy naming %s", err, x)
	}
	if _, err := engine.NewOwners([]engine.Kind{x}, []engine.Owned{engine.Own[factX]("", engine.Final)}); !errors.Is(err, engine.ErrUnowned) {
		t.Fatalf("NewOwners of a row with no owner returned %v, want ErrUnowned", err)
	}
	owners, err := engine.NewOwners([]engine.Kind{x, k}, []engine.Owned{
		engine.Own[factX]("workflow", engine.Judge), engine.Own[factK]("mirror", engine.RetryUnspent),
	})
	if err != nil {
		t.Fatalf("NewOwners of a full table: %v", err)
	}
	if row, err := owners.Check(k); err != nil || row.Owner != "mirror" || row.Repeat != engine.RetryUnspent {
		t.Fatalf("Check(%s) = %+v, %v; want mirror, retry-unspent", k, row, err)
	}
}
