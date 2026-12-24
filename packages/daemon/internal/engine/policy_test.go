package engine_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type (
	factFinal struct{}
	factRetry struct{}
	factJudge struct{}
)

// policyRig is an engine whose owner table holds one fact type of each policy, over a clone with
// a table of the facts' writes.
type policyRig struct {
	e  *engine.Engine
	st *store.Store
}

func newPolicyRig(t *testing.T) *policyRig {
	t.Helper()
	owners, err := engine.NewOwners(
		[]engine.Kind{engine.KindOf(factFinal{}), engine.KindOf(factRetry{}), engine.KindOf(factJudge{})},
		[]engine.Owned{
			engine.Own[factFinal]("workflow", engine.Final),
			engine.Own[factRetry]("workflow", engine.RetryUnspent),
			engine.Own[factJudge]("workflow", engine.Judge),
		})
	if err != nil {
		t.Fatal(err)
	}
	st := storeRig(t, `create table applied (v text not null)`)
	return &policyRig{e: newEngine(t, engine.Config{Pool: st.PG(), Owners: owners}), st: st}
}

// deliver submits one delivery of a fact of kind under eventID. Where the turn applies, the body
// writes eventID to applied, unless unspent, in which case it writes nothing and leaves the fact
// unspent. It returns the turn the body saw.
func (r *policyRig) deliver(t *testing.T, fact any, repeat engine.Repeat, eventID string, unspent bool) (engine.Done, engine.Turn, error) {
	t.Helper()
	var seen engine.Turn
	done, err := r.e.Submit(context.Background(), engine.Task{
		Name: "deliver " + eventID, Keys: []engine.Key{engine.Global()}, Root: engine.AllTrees(),
		Fact: &engine.FactMark{Kind: engine.KindOf(fact), Repeat: repeat, Source: "test", EventID: eventID},
		Open: engine.Write(r.st.PG(), func(ctx context.Context, tx pg.Tx, turn engine.Turn) (engine.Outcome, error) {
			seen = turn
			if !turn.Applies {
				return engine.Outcome{}, nil
			}
			if unspent {
				return engine.Outcome{Unspent: true}, nil
			}
			return engine.Outcome{}, insert(ctx, tx, "applied", eventID)
		}),
	})
	return done, seen, err
}

func (r *policyRig) applied(t *testing.T, eventID string) int {
	t.Helper()
	return count(t, r.st, `select count(*) from applied where v = $1`, eventID)
}

// A Final fact applies on its first delivery and marks its id; the second delivery of the id runs
// its body with Applies false and writes nothing.
func TestAFinalFactAppliesOnce(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t)
	first, seen, err := r.deliver(t, factFinal{}, engine.Final, "f1", false)
	if err != nil || !first.Ran || first.Turn != (engine.Turn{Applies: true, FirstSeen: true}) || seen != first.Turn {
		t.Fatalf("first delivery: done %+v, body saw %+v, err %v; want it applied and first seen", first, seen, err)
	}
	second, seen, err := r.deliver(t, factFinal{}, engine.Final, "f1", false)
	if err != nil || second.Turn.Applies || second.Turn.FirstSeen || seen.Applies {
		t.Fatalf("second delivery: done %+v, body saw %+v, err %v; want it not applied", second, seen, err)
	}
	if got := r.applied(t, "f1"); got != 1 || !marked(t, r.st, "f1") {
		t.Fatalf("after two deliveries the fact applied %d times (marked %t), want once and marked", got, marked(t, r.st, "f1"))
	}
}

// A Final fact its body leaves unspent fails its task and commits nothing: no mark and no write.
func TestAFinalFactLeftUnspentCommitsNothing(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t)
	if _, _, err := r.deliver(t, factFinal{}, engine.Final, "f2", true); !errors.Is(err, engine.ErrFinalLeftUnspent) {
		t.Fatalf("a Final fact left unspent returned %v, want ErrFinalLeftUnspent", err)
	}
	if marked(t, r.st, "f2") {
		t.Fatal("the Final fact left unspent is marked")
	}
	if _, seen, err := r.deliver(t, factFinal{}, engine.Final, "f2", false); err != nil || !seen.Applies {
		t.Fatalf("the next delivery of the failed fact: body saw %+v, err %v; want it applied", seen, err)
	}
}

// A RetryUnspent fact its body leaves unspent keeps no mark, so its next delivery applies; once a
// delivery spends it, it is marked and the one after is a duplicate.
func TestARetryUnspentRefusalAppliesOnItsNextDelivery(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t)
	if _, seen, err := r.deliver(t, factRetry{}, engine.RetryUnspent, "r1", true); err != nil || !seen.Applies {
		t.Fatalf("first delivery: body saw %+v, err %v; want it applied", seen, err)
	}
	if marked(t, r.st, "r1") {
		t.Fatal("the unspent RetryUnspent fact kept its mark")
	}
	if _, seen, err := r.deliver(t, factRetry{}, engine.RetryUnspent, "r1", false); err != nil || seen != (engine.Turn{Applies: true, FirstSeen: true}) {
		t.Fatalf("second delivery: body saw %+v, err %v; want it applied and first seen", seen, err)
	}
	if !marked(t, r.st, "r1") || r.applied(t, "r1") != 1 {
		t.Fatalf("after the spending delivery: marked %t, applied %d; want marked, applied once", marked(t, r.st, "r1"), r.applied(t, "r1"))
	}
	if _, seen, err := r.deliver(t, factRetry{}, engine.RetryUnspent, "r1", false); err != nil || seen.Applies {
		t.Fatalf("third delivery: body saw %+v, err %v; want a duplicate", seen, err)
	}
}

// A Judge fact applies on every delivery: the second sees Applies with FirstSeen false, and leaving
// it unspent then keeps the mark the first made.
func TestAJudgeFactIsJudgedAgain(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t)
	if _, seen, err := r.deliver(t, factJudge{}, engine.Judge, "j1", false); err != nil || seen != (engine.Turn{Applies: true, FirstSeen: true}) {
		t.Fatalf("first delivery: body saw %+v, err %v; want it applied and first seen", seen, err)
	}
	if _, seen, err := r.deliver(t, factJudge{}, engine.Judge, "j1", true); err != nil || seen != (engine.Turn{Applies: true}) {
		t.Fatalf("second delivery: body saw %+v, err %v; want it applied, not first seen", seen, err)
	}
	if !marked(t, r.st, "j1") {
		t.Fatal("leaving a judged fact unspent on a later delivery dropped the first delivery's mark")
	}
}
