package requests

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// headInMemory is a policy.Revisions with no database: one committed head, which a load commits
// over as store.CommitPolicyRevision does, and which a test moves as another process would, and the
// receipt of the last activation.
type headInMemory struct {
	mu              sync.Mutex
	head, activated policyrev.Head
	// overtaken makes the next commit find that another process committed first (overtake).
	overtaken bool
}

func (h *headInMemory) PolicyHead(context.Context) (policyrev.Head, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.head, nil
}

func (h *headInMemory) PolicyIdentity(ctx context.Context) (policyrev.Head, error) {
	head, err := h.PolicyHead(ctx)
	head.Snapshot = nil
	return head, err
}

func (h *headInMemory) CommitPolicyRevision(_ context.Context, candidate policyrev.Candidate) (policyrev.Head, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.overtaken {
		h.overtaken = false
		h.next()
	}
	if candidate.Base != h.head.Revision {
		return policyrev.Head{}, policyrev.ErrHeadMoved
	}
	if candidate.SnapshotDigest != h.head.SnapshotDigest {
		h.commit(candidate)
	}
	if candidate.Full {
		h.head.ValidatedRevision, h.head.ValidatedAt = h.head.Revision, candidate.Started
	}
	return h.head, nil
}

// commit makes candidate the next revision. The caller holds mu.
func (h *headInMemory) commit(candidate policyrev.Candidate) {
	h.head.Revision++
	h.head.SnapshotDigest, h.head.Snapshot = candidate.SnapshotDigest, candidate.Snapshot
	h.head.ProfileGeneration, h.head.ProfileFileDigest = candidate.ProfileGeneration, candidate.ProfileFileDigest
	h.head.ConfigurationDigest, h.head.DescriptorVersion = candidate.ConfigurationDigest, candidate.DescriptorVersion
}

// activate commits candidate over whatever the head is, validated at, as store.ActivatePolicy
// does once every address holds it.
func (h *headInMemory) activate(candidate policyrev.Candidate, at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.commit(candidate)
	h.head.ValidatedRevision, h.head.ValidatedAt = h.head.Revision, at
	h.activated = h.head
	h.activated.Snapshot, h.activated.ValidatedRevision, h.activated.ValidatedAt = nil, 0, time.Time{}
}

// ActivatedRevision answers the last activation where it is generation's.
func (h *headInMemory) ActivatedRevision(_ context.Context, generation int64) (policyrev.Head, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.activated, h.activated.Revision != 0 && h.activated.ProfileGeneration == generation, nil
}

// advance commits another process's newer revision of the head's own generation, profile file and
// configuration, which no full load has validated.
func (h *headInMemory) advance() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next()
}

// next is advance for a caller that holds mu.
func (h *headInMemory) next() {
	h.head.Revision++
	h.head.SnapshotDigest = fmt.Sprintf("another process's revision %d", h.head.Revision)
}

// overtake has another process commit a revision (advance) while the next load lists, before that
// load commits.
func (h *headInMemory) overtake() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.overtaken = true
}

// unvalidate leaves the head's revision with no full validation, as the commit of a load whose
// List the store answered from its last result does.
func (h *headInMemory) unvalidate() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.head.ValidatedRevision, h.head.ValidatedAt = 0, time.Time{}
}

// headTx is a transaction that answers store.SharePolicyHead's two reads from revisions. Every
// other method is the nil pgx.Tx's, so a fence that calls one panics.
type headTx struct {
	pgx.Tx
	revisions *headInMemory
}

func (tx headTx) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	head, _ := tx.revisions.PolicyIdentity(ctx)
	return headRow(head)
}

type headRow policyrev.Head

// Scan fills the share lock's one column, or the eight store.ReadPolicyIdentity reads, in its
// order. A destination of another type panics.
func (r headRow) Scan(dest ...any) error {
	if len(dest) == 1 {
		*dest[0].(*int) = 1
		return nil
	}
	*dest[0].(**int64) = &r.Revision
	*dest[1].(*string) = r.SnapshotDigest
	*dest[2].(*int64) = r.ProfileGeneration
	*dest[3].(*string) = r.ProfileFileDigest
	*dest[4].(*string) = r.ConfigurationDigest
	*dest[5].(*int) = r.DescriptorVersion
	*dest[6].(**int64) = &r.ValidatedRevision
	*dest[7].(**time.Time) = &r.ValidatedAt
	return nil
}

// preparedRig is a Machine whose process serves profile generation 1 and has loaded generation 2
// of the same secrets, with the head and the secrets in memory.
type preparedRig struct {
	m         *Machine
	revisions *headInMemory
	secrets   *memory.Store
	candidate policyrev.Candidate
	runs      int
}

// newPreparedRig is the rig whose process holds generation 2 prepared where holds is true, and
// otherwise holds nothing prepared, as a process whose deployment mounted no candidate does.
func newPreparedRig(t *testing.T, holds bool) *preparedRig {
	t.Helper()
	r := &preparedRig{revisions: &headInMemory{}, secrets: memory.New(policytest.Secret("DEEL_API_KEY", policy.OwnerShared, policy.TierAgent, "v"))}
	loader := func(generation int) policy.Loader {
		loader := policytest.Loader(r.secrets)
		loader.Revisions = r.revisions
		loader.Configuration.StoreProvider, loader.Configuration.SourcePrefix = memory.Name, "memory:"+policytest.Prefix
		loader.Profiles = policytest.Profiles(t, fmt.Sprintf(`{"generation":%d,"profiles":[]}`, generation))
		return loader
	}
	serving, err := policy.NewCurrentOn(t.Context(), loader(1), 24*time.Hour, nil)
	if err != nil {
		t.Fatalf("load the served policy: %v", err)
	}
	next, err := policy.NewCandidateOn(t.Context(), loader(2), nil)
	if err != nil {
		t.Fatalf("load the candidate policy: %v", err)
	}
	candidate, _, held := next.PreparedCandidate()
	if !held {
		t.Fatal("the candidate's load prepared nothing")
	}
	r.candidate = candidate
	if holds {
		serving.HoldCandidate(t.Context(), next, nil)
	}
	r.m = &Machine{Policy: serving}
	return r
}

func (r *preparedRig) activate() { r.revisions.activate(r.candidate, time.Now()) }

// selectPrepared publishes the prepared policy as another operation of the process would.
func (r *preparedRig) selectPrepared(t *testing.T) {
	t.Helper()
	head, _ := r.revisions.PolicyIdentity(t.Context())
	if selected, err := r.m.Policy.SelectPrepared(t.Context(), head); err != nil || !selected {
		t.Fatalf("another operation's SelectPrepared = %t, %v; want the prepared policy published", selected, err)
	}
}

// catchUp takes the process to the head on another operation's budget, as that operation would.
func (r *preparedRig) catchUp(t *testing.T) {
	t.Helper()
	if err := r.m.Policy.CatchUp(policy.OneCatchUp(t.Context())); err != nil {
		t.Fatalf("another operation's CatchUp = %v; want this process at the head", err)
	}
}

// spentBudget is a context whose catch-up budget is spent before the operation runs, as a
// miss-path reread inside the operation spends it. The process is at the head, so nothing loads.
func (r *preparedRig) spentBudget(t *testing.T) context.Context {
	t.Helper()
	ctx := policy.OneCatchUp(t.Context())
	if err := r.m.Policy.CatchUp(ctx); err != nil {
		t.Fatalf("spend the catch-up budget at the head: %v", err)
	}
	return ctx
}

// operation is one fenced operation that answers the profile generation it decided under. Each
// run captures the live set, calls captured, fences that set and calls refused, each with the
// run's number; a nil hook does nothing. A hook is where another process's commit or another
// operation of this one lands, at the moment of the run this operation is held to.
func (r *preparedRig) operation(aged bool, captured, refused func(run int)) func(context.Context) (int64, error) {
	return func(ctx context.Context) (int64, error) {
		r.runs++
		set := r.m.Policy.Get()
		if captured != nil {
			captured(r.runs)
		}
		err := r.m.fence(ctx, headTx{revisions: r.revisions}, set, aged)
		if refused != nil {
			refused(r.runs)
		}
		if err != nil {
			return 0, err
		}
		return set.Head.ProfileGeneration, nil
	}
}

// TestAnOperationAnActivationOvertakesDecidesUnderThePreparedPolicy: a generation activates after
// an operation captured its set, on a process that holds that generation prepared. The operation,
// aged (an approval or a release) or not, runs once more and decides under the new generation,
// with no call of the secret store and with its catch-up budget unspent: a catch-up on the same
// budget still runs, and finds the head published and validated.
// If this test fails because it is brittle, delete it.
func TestAnOperationAnActivationOvertakesDecidesUnderThePreparedPolicy(t *testing.T) {
	t.Parallel()
	for _, aged := range []bool{false, true} {
		t.Run(fmt.Sprintf("aged=%t", aged), func(t *testing.T) {
			t.Parallel()
			r := newPreparedRig(t, true)
			calls := r.secrets.Calls("")
			ctx := policy.OneCatchUp(t.Context())
			generation, err := fenced(ctx, r.m, r.operation(aged, func(run int) {
				if run == 1 {
					r.activate()
				}
			}, nil))
			if err != nil || generation != 2 || r.runs != 2 {
				t.Fatalf("the operation = generation %d, %v after %d runs; want generation 2 after 2", generation, err, r.runs)
			}
			if got := r.secrets.Calls("") - calls; got != 0 {
				t.Fatalf("the operation called the secret store %d times; want none", got)
			}
			if err := r.m.Policy.CatchUp(ctx); err != nil {
				t.Fatalf("a catch-up on the operation's budget answered %v; want the budget unspent", err)
			}
		})
	}
}

// TestAnOperationDecidesWhereAnotherPublishedThePreparedPolicy: one operation of the process
// publishes the prepared policy, which leaves none prepared, while another holds the old set:
// before that one's fence, or between its fence and its own selection. It runs once more and
// decides under the new generation rather than refuse.
// If this test fails because it is brittle, delete it.
func TestAnOperationDecidesWhereAnotherPublishedThePreparedPolicy(t *testing.T) {
	t.Parallel()
	for _, beforeFence := range []bool{true, false} {
		t.Run(fmt.Sprintf("beforeFence=%t", beforeFence), func(t *testing.T) {
			t.Parallel()
			r := newPreparedRig(t, true)
			generation, err := fenced(t.Context(), r.m, r.operation(false, func(run int) {
				if run == 1 {
					r.activate()
					if beforeFence {
						r.selectPrepared(t)
					}
				}
			}, func(run int) {
				if run == 1 && !beforeFence {
					r.selectPrepared(t)
				}
			}))
			if err != nil || generation != 2 || r.runs != 2 {
				t.Fatalf("the operation = generation %d, %v after %d runs; want generation 2 after 2", generation, err, r.runs)
			}
		})
	}
}

// TestAnActivationAfterTheCatchUpIsSelectedToo: an operation behind a newer revision of its own
// generation takes its catch-up load, and the next generation activates before it runs again. That
// run finds the head prepared, and the operation decides under it on a third run.
// If this test fails because it is brittle, delete it.
func TestAnActivationAfterTheCatchUpIsSelectedToo(t *testing.T) {
	t.Parallel()
	r := newPreparedRig(t, true)
	lists := r.secrets.Calls("list")
	generation, err := fenced(t.Context(), r.m, r.operation(false, func(run int) {
		switch run {
		case 1:
			r.revisions.advance()
		case 2:
			r.activate()
		}
	}, nil))
	if err != nil || generation != 2 || r.runs != 3 {
		t.Fatalf("the operation = generation %d, %v after %d runs; want generation 2 after 3", generation, err, r.runs)
	}
	if got := r.secrets.Calls("list") - lists; got != 1 {
		t.Fatalf("the operation listed the secret store %d times; want its one catch-up load", got)
	}
}

// TestAnOperationCatchesUpUnderThePreparedPolicy: the run under the prepared policy is behind
// again, the head at a later revision of the new generation, which another process committed, or,
// for an approval or a release, holding no full validation. The operation has not spent its
// catch-up load, takes it there and decides under the new generation on a third run.
// If this test fails because it is brittle, delete it.
func TestAnOperationCatchesUpUnderThePreparedPolicy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		aged  bool
		moves func(*headInMemory)
	}{
		{"a later revision", false, (*headInMemory).advance},
		{"a later revision, for an approval or a release", true, (*headInMemory).advance},
		{"no full validation, for an approval or a release", true, (*headInMemory).unvalidate},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPreparedRig(t, true)
			calls := r.secrets.Calls("")
			ctx := policy.OneCatchUp(t.Context())
			generation, err := fenced(ctx, r.m, r.operation(row.aged, func(run int) {
				switch run {
				case 1:
					r.activate()
				case 2:
					row.moves(r.revisions)
				}
			}, nil))
			if err != nil || generation != 2 || r.runs != 3 {
				t.Fatalf("the operation = generation %d, %v after %d runs; want generation 2 after 3", generation, err, r.runs)
			}
			if got := r.secrets.Calls("") - calls; got != 1 {
				t.Fatalf("the operation called the secret store %d times; want the one List of its catch-up load", got)
			}
			if err := r.m.Policy.CatchUp(ctx); !errors.Is(err, policy.ErrPolicyStale) {
				t.Fatalf("a second catch-up on the operation's budget answered %v; want the budget spent", err)
			}
		})
	}
}

// TestAnOperationFollowsAnotherToALaterRevisionOfThePreparedPolicy: the run under the prepared
// policy finds a later revision of the new generation, and another operation of the process
// catches up to it first. An operation that needs no full validation runs again under it with no
// load of its own, whether or not it took its catch-up load before the activation, and still has
// the one it is given under the new policy.
// If this test fails because it is brittle, delete it.
func TestAnOperationFollowsAnotherToALaterRevisionOfThePreparedPolicy(t *testing.T) {
	t.Parallel()
	for _, spent := range []bool{false, true} {
		t.Run(fmt.Sprintf("spent=%t", spent), func(t *testing.T) {
			t.Parallel()
			r := newPreparedRig(t, true)
			ctx := policy.OneCatchUp(t.Context())
			if spent {
				ctx = r.spentBudget(t)
			}
			calls := r.secrets.Calls("")
			generation, err := fenced(ctx, r.m, r.operation(false, func(run int) {
				switch run {
				case 1:
					r.activate()
				case 2:
					r.revisions.advance()
				}
			}, func(run int) {
				if run == 2 {
					r.catchUp(t)
				}
			}))
			if err != nil || generation != 2 || r.runs != 3 {
				t.Fatalf("the operation = generation %d, %v after %d runs; want generation 2 after 3", generation, err, r.runs)
			}
			if got := r.secrets.Calls("") - calls; got != 1 {
				t.Fatalf("the secret store was called %d times; want the other operation's one List", got)
			}
			if err := r.m.Policy.CatchUp(ctx); err != nil {
				t.Fatalf("a catch-up on the operation's budget answered %v; want its load under the new policy unspent", err)
			}
		})
	}
}

// TestAnActivationGivesAnOperationACatchUpOfItsOwn: an operation, a create (aged false) or a release
// (aged true), spends its catch-up load before the next generation activates under it. An owner's
// change then lands right after the activation, so the operation is behind once more under the new
// policy. It takes one load there and decides, and a second one there is refused.
//
// Control: keep one budget for the whole operation, and every row is refused.
func TestAnActivationGivesAnOperationACatchUpOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, aged := range []bool{false, true} {
		for _, row := range []struct {
			name        string
			reread      bool
			activates   int
			runs, loads int
		}{
			{"by the operation's own catch-up", false, 2, 4, 2},
			{"by a reread inside it", true, 1, 3, 1},
		} {
			t.Run(fmt.Sprintf("spent %s, aged=%t", row.name, aged), func(t *testing.T) {
				t.Parallel()
				r := newPreparedRig(t, true)
				ctx := policy.OneCatchUp(t.Context())
				if row.reread {
					ctx = r.spentBudget(t)
				}
				calls := r.secrets.Calls("")
				generation, err := fenced(ctx, r.m, r.operation(aged, func(run int) {
					switch {
					case run == row.activates:
						r.activate()
					case run <= row.activates+1:
						r.revisions.advance()
					}
				}, nil))
				if err != nil || generation != 2 || r.runs != row.runs {
					t.Fatalf("the operation = generation %d, %v after %d runs; want generation 2 after %d", generation, err, r.runs, row.runs)
				}
				if got := r.secrets.Calls("") - calls; got != row.loads {
					t.Fatalf("the operation called the secret store %d times; want one List for each of its %d loads", got, row.loads)
				}
				if err := r.m.Policy.CatchUp(ctx); !errors.Is(err, policy.ErrPolicyStale) {
					t.Fatalf("a second catch-up under the new policy = %v; want it refused", err)
				}
			})
		}
	}
}

// TestAnOldValidationThatCameWithTheSwitchIsRenewed: the activation stamps a validation PolicyAgeLimit
// old. An approval or a release that finds it takes a load, or finds the one the switch started
// done, and decides: the store is listed once whichever of the two gets there first. On a process
// that did not switch, a validation that old is refused with no load.
//
// Control: drop SwitchedSince from the fence, and the operation is refused until the background
// load has renewed the validation.
func TestAnOldValidationThatCameWithTheSwitchIsRenewed(t *testing.T) {
	t.Parallel()
	t.Run("stamped by the activation", func(t *testing.T) {
		t.Parallel()
		r := newPreparedRig(t, true)
		calls := r.secrets.Calls("")
		generation, err := fenced(t.Context(), r.m, r.operation(true, func(run int) {
			if run == 1 {
				r.revisions.activate(r.candidate, time.Now().Add(-PolicyAgeLimit))
			}
		}, nil))
		if err != nil || generation != 2 || r.runs > 3 {
			t.Fatalf("the operation = generation %d, %v after %d runs; want generation 2 after at most 3", generation, err, r.runs)
		}
		if got := r.secrets.Calls("") - calls; got != 1 {
			t.Fatalf("the secret store was called %d times; want one List", got)
		}
	})
	t.Run("on a process that did not switch", func(t *testing.T) {
		t.Parallel()
		r := newPreparedRig(t, false)
		calls := r.secrets.Calls("")
		r.revisions.mu.Lock()
		r.revisions.head.ValidatedAt = time.Now().Add(-PolicyAgeLimit)
		r.revisions.mu.Unlock()
		if _, err := fenced(t.Context(), r.m, r.operation(true, nil, nil)); !errors.Is(err, policy.ErrPolicyStale) || r.runs != 1 {
			t.Fatalf("the operation = %v after %d runs; want policy.ErrPolicyStale after 1", err, r.runs)
		}
		if got := r.secrets.Calls("") - calls; got != 0 {
			t.Fatalf("the secret store was called %d times; want none", got)
		}
	})
}

// TestAnOperationStillBehindUnderThePreparedPolicyIsRefused: under the prepared policy the
// operation is refused policy.ErrPolicyStale where its one catch-up load there does not bring it to
// the head, since the head moved once more inside that generation. It runs no more often than each
// case says, and the secret store is called once for each load.
// If this test fails because it is brittle, delete it.
func TestAnOperationStillBehindUnderThePreparedPolicyIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		captured    func(r *preparedRig, run int)
		runs, loads int
	}{
		{"the head moves again after the catch-up load", func(r *preparedRig, run int) {
			if run == 1 {
				r.activate()
			} else {
				r.revisions.advance()
			}
		}, 3, 1},
		{"the head moves again during the catch-up load", func(r *preparedRig, run int) {
			if run == 1 {
				r.activate()
			} else {
				r.revisions.advance()
				r.revisions.overtake()
			}
		}, 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPreparedRig(t, true)
			calls := r.secrets.Calls("")
			_, err := fenced(t.Context(), r.m, r.operation(false, func(run int) { row.captured(r, run) }, nil))
			if !errors.Is(err, policy.ErrPolicyStale) || errors.Is(err, errPolicyBehind) || r.runs != row.runs {
				t.Fatalf("the operation answered %v after %d runs; want policy.ErrPolicyStale after %d", err, r.runs, row.runs)
			}
			if got := r.secrets.Calls("") - calls; got != row.loads {
				t.Fatalf("the operation called the secret store %d times; want one List for each of its %d loads", got, row.loads)
			}
		})
	}
}

// TestAnOperationRunsAtMostThreeTimesUnderEachPolicy: the head moves during every run, the
// generation during the third, and another operation of the process catches up during the first and
// the fourth, so fenced takes every run it can under each of the two policies: one, one again with
// no load, and one after the operation's own catch-up load. The sixth run is refused.
// If this test fails because it is brittle, delete it.
func TestAnOperationRunsAtMostThreeTimesUnderEachPolicy(t *testing.T) {
	t.Parallel()
	r := newPreparedRig(t, true)
	calls := r.secrets.Calls("")
	_, err := fenced(t.Context(), r.m, r.operation(false, func(run int) {
		if run == 3 {
			r.activate()
		} else {
			r.revisions.advance()
		}
	}, func(run int) {
		if run == 1 || run == 4 {
			r.catchUp(t)
		}
	}))
	if !errors.Is(err, policy.ErrPolicyStale) || errors.Is(err, errPolicyBehind) || r.runs != 6 {
		t.Fatalf("the operation answered %v after %d runs; want policy.ErrPolicyStale after 6", err, r.runs)
	}
	if got := r.secrets.Calls("") - calls; got != 4 {
		t.Fatalf("the secret store was called %d times; want one List for each other operation's catch-up and two for this one's", got)
	}
}

// TestAProcessWithNothingPreparedRefusesAnActivation: on a process that holds nothing prepared an
// activation refuses the operation policy.ErrPolicyStale after its one run, not errPreparedAhead,
// with no call of the secret store, and the process goes on publishing the generation it had.
// If this test fails because it is brittle, delete it.
func TestAProcessWithNothingPreparedRefusesAnActivation(t *testing.T) {
	t.Parallel()
	r := newPreparedRig(t, false)
	calls := r.secrets.Calls("")
	r.activate()
	_, err := fenced(t.Context(), r.m, r.operation(false, nil, nil))
	if !errors.Is(err, policy.ErrPolicyStale) || errors.Is(err, errPreparedAhead) || r.runs != 1 {
		t.Fatalf("the operation answered %v after %d runs; want policy.ErrPolicyStale alone after 1", err, r.runs)
	}
	if got := r.secrets.Calls("") - calls; got != 0 {
		t.Fatalf("the operation called the secret store %d times; want none", got)
	}
	if got := r.m.Policy.Get().Head.ProfileGeneration; got != 1 {
		t.Fatalf("the process publishes generation %d; want the 1 it served", got)
	}
}

// TestAnOperationAtTheHeadLeavesThePreparedPolicyUnpublished: before any activation, an operation
// whose captured set is the head runs once under it, and the process goes on holding the next
// generation prepared.
// If this test fails because it is brittle, delete it.
func TestAnOperationAtTheHeadLeavesThePreparedPolicyUnpublished(t *testing.T) {
	t.Parallel()
	r := newPreparedRig(t, true)
	generation, err := fenced(t.Context(), r.m, r.operation(true, nil, nil))
	if err != nil || generation != 1 || r.runs != 1 {
		t.Fatalf("the operation = generation %d, %v after %d runs; want generation 1 after 1", generation, err, r.runs)
	}
	r.activate()
	if head, _ := r.revisions.PolicyIdentity(t.Context()); !r.m.Policy.Prepared(head) {
		t.Fatal("the process no longer holds the next generation prepared")
	}
}
