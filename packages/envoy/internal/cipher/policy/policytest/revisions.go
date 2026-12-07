package policytest

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Bind configures a loader before its first load. The descriptor covers the fixture's memory
// store and all of this loader's construction options. A test of other authorization options
// supplies its own Configuration after Bind, as a real boot takes config.Load's descriptor.
func Bind(loader policy.Loader, st *store.Store) policy.Loader {
	loader.Revisions = st
	if loader.Configuration.StoreProvider == "" {
		loader.Configuration = policy.Configuration{StoreProvider: memory.Name, Prefix: loader.Prefix, SourcePrefix: "memory:" + loader.Prefix,
			RegisteredServices: loader.Services, ServiceAccounts: loader.ServiceAccounts, ProjectChecks: loader.ProjectChecks, UppercaseNamesOff: loader.UppercaseNamesOff}
	}
	return loader
}

// Bound loads a serving fixture on st's revision head, using the request machine's clock for
// listing starts and pending values as well as its ticker. Nil keeps the real clock.
func Bound(t testing.TB, loader policy.Loader, st *store.Store, clk clock.Clock) *policy.Current {
	t.Helper()
	current, err := policy.NewCurrentOn(t.Context(), Bind(loader, st), 24*time.Hour, clk)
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

// BoundMetered wires the broker's four policy metrics: broker_policy_store_reads_total before the
// first committed load (policy.NewStoreReads), and broker_policy_revision,
// broker_policy_age_seconds and broker_unservable_secrets after it (policy.NewUnservableSecrets).
func BoundMetered(t testing.TB, loader policy.Loader, st *store.Store, registry *metrics.Registry, clk clock.Clock) *policy.Current {
	t.Helper()
	loader.StoreReads = policy.NewStoreReads(registry)
	current := Bound(t, loader, st, clk)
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
