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

// An unowned fact is refused without opening a transaction or writing its processed mark.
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
	y := engine.KindOf(factY{})
	queued := newEngine(t, engine.Config{Owners: owners, Pool: st.PG()})
	noOwners := newEngine(t, engine.Config{Pool: st.PG()})
	alone := engine.Alone(owners)
	for _, row := range []struct {
		name   string
		submit engine.Submitter
		kind   engine.Kind
		repeat engine.Repeat
		want   error
	}{
		{"queued unknown kind", queued, y, engine.Final, engine.ErrUnownedFact},
		{"queued wrong policy", queued, x, engine.Judge, engine.ErrInvalidTask},
		{"queued missing table", noOwners, x, engine.Final, engine.ErrUnownedFact},
		{"alone missing table", engine.Alone(nil), x, engine.Final, engine.ErrUnownedFact},
		{"alone unknown kind", alone, y, engine.Final, engine.ErrUnownedFact},
		{"alone wrong policy", alone, x, engine.Judge, engine.ErrInvalidTask},
		{"queued registered kind", queued, x, engine.Final, nil},
		{"alone registered kind", alone, x, engine.Final, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			opened := false
			_, err := row.submit.Submit(context.Background(), engine.Task{
				Name: row.name, Keys: []engine.Key{engine.Global()}, Root: engine.AllTrees(),
				Fact: &engine.FactMark{Kind: row.kind, Repeat: row.repeat, Source: "test", EventID: row.name},
				Open: func(ctx context.Context) error {
					opened = true
					return engine.Write(st.PG(), func(context.Context, pg.Tx, engine.Turn) (engine.Outcome, error) {
						return engine.Outcome{}, nil
					})(ctx)
				},
			})
			if !errors.Is(err, row.want) || err != nil && !strings.Contains(err.Error(), string(row.kind)) {
				t.Errorf("Submit returned %v, want %v naming %s on refusal", err, row.want, row.kind)
			}
			applied := row.want == nil
			if got := marked(t, st, row.name); opened != applied || got != applied {
				t.Errorf("opened %t, marked %t; want both %t", opened, got, applied)
			}
			if e, ok := row.submit.(*engine.Engine); ok {
				s := e.Series()
				if s.QueuedTasks != 0 || !applied && s.Tasks != 0 {
					t.Errorf("the refused fact took a place or ran: %+v", s)
				}
			}
		})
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
