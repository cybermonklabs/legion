package main

import (
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// Guidance stays an ordinary store tag on keys of any tier; it selects no route on its own.
func TestCreateAndRetagWriteGuidance(t *testing.T) {
	// Not parallel: t.Setenv through onEachStore; swaps secretStdin (useStdin); create changes the process's signal handling (runCreate, watchCreateSignals).
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		useStdin(t, "probe-value")
		if _, stderr, code := runSecretOn(t, store.stores(), "create", "GUIDED_KEY", "--owner", "ada@example.com", "--tier", "human", "--guidance", "grant k14-grant"); code != 0 {
			t.Fatalf("create --guidance: exit %d, stderr %q", code, stderr)
		}
		want := map[string]string{policy.TagGuidance: "grant k14-grant", policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierHuman}
		if got := store.tags(t, "GUIDED_KEY"); !maps.Equal(got, want) {
			t.Fatalf("created tags = %v; want %v", got, want)
		}
		store.put(t, "API_KEY", map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierHuman, policy.TagMaxGrant: "1h"}, "v1")
		if _, stderr, code := runSecretOn(t, store.stores(), "retag", "API_KEY", "--guidance", "grant for the release job"); code != 0 {
			t.Fatalf("retag guidance: exit %d, stderr %q", code, stderr)
		}
		before := store.tags(t, "API_KEY")
		if before[policy.TagGuidance] != "grant for the release job" || before[policy.TagMaxGrant] != "1h" {
			t.Fatalf("retagged tags = %v", before)
		}
		if _, stderr, code := runSecretOn(t, store.stores(), "retag", "API_KEY", "--guidance", "none", "--tier", "agent"); code != exitUsageError || !strings.Contains(stderr, "a retag of its own") {
			t.Fatalf("combined removal: exit %d, stderr %q", code, stderr)
		}
		if got := store.tags(t, "API_KEY"); !maps.Equal(got, before) {
			t.Fatalf("refused retag changed tags: %v", got)
		}
		if _, stderr, code := runSecretOn(t, store.stores(), "retag", "API_KEY", "--guidance", "none"); code != 0 {
			t.Fatalf("remove guidance: exit %d, stderr %q", code, stderr)
		}
		delete(before, policy.TagGuidance)
		if got := store.tags(t, "API_KEY"); !maps.Equal(got, before) {
			t.Fatalf("guidance removal changed other tags: %v; want %v", got, before)
		}
	})
}

func TestNumericJudgeFlagIsRemoved(t *testing.T) {
	// Not parallel: onEachStore changes the environment through t.Setenv.
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		for _, args := range [][]string{
			{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--judge", "900"},
			{"retag", "API_KEY", "--judge", "none"},
		} {
			before := store.calls()
			_, stderr, code := runSecretOn(t, store.stores(), args...)
			if code != exitUsageError {
				t.Fatalf("%q: exit %d stderr %q; want removed flag refused", args, code, stderr)
			}
			if store.calls() != before {
				t.Fatal("removed flag reached the store")
			}
		}
	})
}

func TestInvalidGuidanceIsRefusedBeforeWriting(t *testing.T) {
	// Not parallel: onEachStore changes the environment through t.Setenv; useStdin swaps secretStdin.
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		putSecret(t, store, policytest.Secret("API_KEY", "ada@example.com", policy.TierHuman, "v1"))
		long := strings.Repeat("g", policy.MaxGuidanceRunes+1)
		for _, c := range []struct {
			args            []string
			reason, private string
		}{
			{[]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--guidance", "none"}, "a retag", ""},
			{[]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--guidance", long}, policy.ReasonGuidanceTooLong, long},
			{[]string{"retag", "API_KEY", "--guidance", long}, policy.ReasonGuidanceTooLong, long},
		} {
			useStdin(t, "probe-value")
			before := store.calls()
			_, stderr, code := runSecretOn(t, store.stores(), c.args...)
			if code != exitUsageError || !strings.Contains(stderr, "--guidance") || !strings.Contains(stderr, c.reason) {
				t.Fatalf("guidance refusal: exit %d stderr %q", code, stderr)
			}
			if c.private != "" && strings.Contains(stderr, strconv.Quote(c.private)) {
				t.Fatal("refusal prints rejected guidance")
			}
			if store.calls() != before || store.has(t, "NEW_KEY") {
				t.Fatal("invalid guidance reached the store")
			}
		}
	})
}
