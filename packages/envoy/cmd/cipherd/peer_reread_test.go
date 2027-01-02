package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

type abandoningCall struct {
	*memory.Store
	cut    string
	cancel context.CancelFunc
}

func (s *abandoningCall) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	if s.cut == "Read" {
		s.cancel()
		return "", fmt.Errorf("operation error Secrets Manager: GetSecretValue, %w", ctx.Err())
	}
	return s.Store.Read(ctx, source, secretstore.ReadOptions{})
}

func (s *abandoningCall) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	if s.cut == "Describe" {
		s.cancel()
		return secretstore.Listing{}, fmt.Errorf("operation error Secrets Manager: DescribeSecret, %w", ctx.Err())
	}
	return s.Store.Describe(ctx, id, opts)
}

// TestAPeersRereadThatMergedTheTagsItReadRan: the reread listener's Refresh (peerReread) answers
// a reread whose context ended during its value read alone (policy.ErrValueUnchecked) as one that
// ran, since it put the tags it read in force on this pod, so the listener writes no "did not run"
// line for it; a reread whose context ended during its metadata read merged nothing and is that
// context's error, which the listener logs. The first merged a new version of the App's value, so
// it drops the name from the airlock proxy's cache; the second merged no version, so it drops
// nothing (policy.Lookup.Moved).
//
// The named revert: peerReread returns RefreshOne's error whole; the value-read row then answers
// ErrValueUnchecked and this test fails.
func TestAPeersRereadThatMergedTheTagsItReadRan(t *testing.T) {
	t.Parallel()
	driven := 0
	for _, row := range []struct {
		name    string
		cut     string
		ran     bool
		dropped []string
	}{
		{"its value read", "Read", true, []string{"APP_KEY"}},
		{"its metadata read", "Describe", false, nil},
	} {
		t.Run("ended during "+row.name, func(t *testing.T) {
			driven++
			local := memory.New(policytest.TypeSecret("APP_KEY", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
			store := &abandoningCall{Store: local}
			loader := policytest.Loader(store)
			loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile("APP_KEY")))
			current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			local.Put(policytest.TypeSecret("APP_KEY", "ada@example.com", policy.TierHuman, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)+" "))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			store.cut, store.cancel = row.cut, cancel
			var dropped []string
			err = peerReread(current, func(name string) { dropped = append(dropped, name) })(ctx, "APP_KEY")

			if !slices.Equal(dropped, row.dropped) {
				t.Errorf("dropped %q from the airlock proxy's cache, want %q", dropped, row.dropped)
			}
			tier := current.Get().Secrets["APP_KEY"].Tier
			switch {
			case row.ran && (err != nil || tier != policy.TierHuman):
				t.Fatalf("a peer's reread whose context ended during %s = %v, serving tier %q; want nil, a reread that ran, serving tier %q", row.name, err, tier, policy.TierHuman)
			case !row.ran && (!errors.Is(err, context.Canceled) || errors.Is(err, policy.ErrValueUnchecked) || tier != policy.TierAgent):
				t.Fatalf("a peer's reread whose context ended during %s = %v, serving tier %q; want its context's error alone, a reread that did not run, serving tier %q", row.name, err, tier, policy.TierAgent)
			}
		})
	}
	if driven != 2 {
		t.Fatalf("the table drove %d rows, want 2", driven)
	}
}

func TestAPeersRereadDropsEveryNameServedFromTheValueItRead(t *testing.T) {
	t.Parallel()
	local := memory.New(policytest.Proxied(policytest.Secret("STORED_TOKEN", "ada@example.com", policy.TierAgent, "stored-v1"), "example"))
	loader := policytest.Loader(local)
	loader.Profiles = policytest.Profiles(t, policytest.KindsFile(
		`{"name": "STORED_TOKEN_READ", "source": "STORED_TOKEN"}`,
		`{"name": "STORED_TOKEN_SECOND", "source": "STORED_TOKEN"}`,
	))
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	local.Put(policytest.Proxied(policytest.Secret("STORED_TOKEN", "ada@example.com", policy.TierAgent, "stored-v2"), "example"))
	want := []string{"STORED_TOKEN", "STORED_TOKEN_READ", "STORED_TOKEN_SECOND"}
	for _, name := range []string{"STORED_TOKEN", "STORED_TOKEN_READ"} {
		var dropped []string
		if err := peerReread(current, func(name string) { dropped = append(dropped, name) })(t.Context(), name); err != nil {
			t.Fatalf("a peer's reread of %s = %v", name, err)
		}
		if got := slices.Sorted(slices.Values(dropped)); !slices.Equal(got, want) {
			t.Errorf("a peer's reread of %s dropped %q from the airlock proxy's cache; want %q", name, got, want)
		}
	}
}

func TestAPeersRereadDropsAMintedSourcesNamesOnlyWhenItMovedTheValueVersion(t *testing.T) {
	t.Parallel()
	local := memory.New(
		policytest.TypeSecret("APP_KEY", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
		policytest.Proxied(policytest.Secret("STORED_TOKEN", "ada@example.com", policy.TierAgent, "stored-v1"), "example"))
	loader := policytest.Loader(local)
	loader.Profiles = policytest.Profiles(t, policytest.KindsFile(
		policytest.AppProfile("APP_KEY"),
		`{"name": "APP_READ", "source": "APP_KEY", "github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}}}`,
		`{"name": "STORED_TOKEN_READ", "source": "STORED_TOKEN"}`,
	))
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	reread := func(name string) []string {
		t.Helper()
		var dropped []string
		if err := peerReread(current, func(name string) { dropped = append(dropped, name) })(t.Context(), name); err != nil {
			t.Fatalf("a peer's reread of %s = %v", name, err)
		}
		return slices.Sorted(slices.Values(dropped))
	}
	app := []string{"APP_KEY", "APP_READ"}
	stored := []string{"STORED_TOKEN", "STORED_TOKEN_READ"}

	for _, name := range app {
		if dropped := reread(name); len(dropped) != 0 {
			t.Errorf("a peer's reread of %s, whose source's value version did not move, dropped %q from the airlock proxy's cache; want nothing", name, dropped)
		}
	}
	for _, name := range stored {
		if dropped := reread(name); !slices.Equal(dropped, stored) {
			t.Errorf("a peer's reread of %s, a stored value's, dropped %q; want %q: its reread is the only signal of a new value", name, dropped, stored)
		}
	}
	local.Put(policytest.TypeSecret("APP_KEY", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)+" "))
	if dropped := reread("APP_READ"); !slices.Equal(dropped, app) {
		t.Errorf("a peer's reread of APP_READ that moved its source's value version dropped %q; want %q", dropped, app)
	}
}
