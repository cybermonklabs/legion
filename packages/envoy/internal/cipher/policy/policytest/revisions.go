package policytest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// FixturePeriod is the scheduled period of every Current Bound makes: a hundred years, aligned to
// the Unix epoch, so no fixture's clock, the wall clock or a fake moved by hours, reaches a period
// boundary during a test, and no fixture lists the store for a scheduled load it did not ask for.
// A test of the scheduled loader starts its own Current on the period it means.
const FixturePeriod = 100 * 365 * 24 * time.Hour

// Bind configures a loader before its first load: its revisions are st's, and a configuration
// that names no store is the fixture's memory store, under the configuration's prefix. A test of
// another store or other options sets them in the loader's Configuration, which the loader runs
// with and the descriptor covers, as a real boot takes config.Load's. A loader that names no
// claimant gets a fresh UUID, so each fixture Current claims as a process of its own.
func Bind(loader policy.Loader, st *store.Store) policy.Loader {
	loader.Revisions = st
	if loader.Configuration.StoreProvider == "" {
		loader.Configuration.StoreProvider = memory.Name
		loader.Configuration.SourcePrefix = "memory:" + loader.Configuration.Prefix
	}
	if loader.Claimant == "" {
		loader.Claimant = uuid.NewString()
	}
	return loader
}

// Bound loads a serving fixture on st's revision head, using the request machine's clock for
// listing starts and pending values as well as its scheduled loader, on FixturePeriod. Nil keeps
// the real clock.
func Bound(t testing.TB, loader policy.Loader, st *store.Store, clk clock.Clock) *policy.Current {
	t.Helper()
	current, err := policy.NewCurrentOn(t.Context(), Bind(loader, st), FixturePeriod, clk)
	if err != nil {
		t.Fatalf("bound policy: %v", err)
	}
	return current
}

// BoundCurrent is a bound memory-store policy with no profiles file.
func BoundCurrent(t testing.TB, secrets secretstore.Store, st *store.Store, services ...string) *policy.Current {
	t.Helper()
	return Bound(t, Loader(secrets, services...), st, nil)
}

// BoundProfiled is a bound memory-store policy with the exact file bytes a fixture deploys.
func BoundProfiled(t testing.TB, secrets secretstore.Store, st *store.Store, file string, services ...string) *policy.Current {
	t.Helper()
	loader := Loader(secrets, services...)
	loader.Profiles = Profiles(t, file, services...)
	return Bound(t, loader, st, nil)
}

// BoundMetered wires the broker's policy metrics: broker_policy_store_reads_total and
// broker_policy_full_loads_total before the first committed load (policy.NewStoreReads,
// policy.NewFullLoads), broker_policy_revision, broker_policy_age_seconds and
// broker_policy_loader_served_period_start_seconds after it (policy.NewPolicyGauges), and
// broker_unservable_secrets beside them (policy.NewUnservableSecrets).
func BoundMetered(t testing.TB, loader policy.Loader, st *store.Store, registry *metrics.Registry, clk clock.Clock) *policy.Current {
	t.Helper()
	loader.StoreReads = policy.NewStoreReads(registry)
	loader.FullLoads = policy.NewFullLoads(registry)
	current := Bound(t, loader, st, clk)
	policy.NewPolicyGauges(registry, current)
	policy.NewUnservableSecrets(registry, current)
	return current
}

// Roll deploys file through a new bound Current at the next generation, even for a rollback.
func Roll(t testing.TB, current *policy.Current, secrets secretstore.Store, st *store.Store, file string, services ...string) *policy.Current {
	t.Helper()
	return BoundProfiled(t, secrets, st, NextGeneration(t, current, file), services...)
}

// NextGeneration keeps file's entries but activates them at a generation above the published
// head, including when restoring earlier content. Its bytes are then parsed by the real reader.
func NextGeneration(t testing.TB, current *policy.Current, file string) string {
	t.Helper()
	var document map[string]json.RawMessage
	if err := json.Unmarshal([]byte(file), &document); err != nil {
		t.Fatal(err)
	}
	document["generation"] = json.RawMessage(fmt.Sprint(current.Get().Head.ProfileGeneration + 1))
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// CommitThrough runs change, an edit of the store ahead reads, and ahead's full load, which
// commits the revision it makes and so moves st's head past the one every other replica on st
// publishes, and answers that head. It fails nothing itself, for a hook that runs off the test's
// goroutine: a load that commits no new revision is its error.
func CommitThrough(ctx context.Context, st *store.Store, ahead *policy.Current, change func()) (policyrev.Head, error) {
	before, err := store.ReadPolicyIdentity(ctx, st.Pool)
	if err != nil {
		return policyrev.Head{}, err
	}
	change()
	if err := ahead.Refresh(ctx); err != nil {
		return policyrev.Head{}, err
	}
	head, err := store.ReadPolicyIdentity(ctx, st.Pool)
	if err != nil {
		return policyrev.Head{}, err
	}
	if head.Revision <= before.Revision {
		return policyrev.Head{}, errors.New("the other replica's load committed no new revision")
	}
	return head, nil
}
