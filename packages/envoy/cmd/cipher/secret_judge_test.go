package main

import (
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// Guidance stays an ordinary store tag on keys of any tier; it selects no route on its own.
func TestCreateAndRetagWriteGuidance(t *testing.T) {
	// Not parallel: t.Setenv through onEachStore; swaps secretStdin (useStdin); create changes the process's signal handling (runCreate, watchCreateSignals).
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		useStdin(t, "probe-value")
		if _, stderr, code := runSecretOn(t, store.stores(), "create", "GUIDED_KEY", "--owner", "ada@example.com", "--tier", "human", "--guidance", "grant k14-grant", "--target-kind", record.TargetGitHubRepository); code != 0 {
			t.Fatalf("create --guidance --target-kind: exit %d, stderr %q", code, stderr)
		}
		want := map[string]string{policy.TagGuidance: "grant k14-grant", policy.TagTarget: record.TargetGitHubRepository, policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierHuman}
		if got := store.tags(t, "GUIDED_KEY"); !maps.Equal(got, want) {
			t.Fatalf("created tags = %v; want %v", got, want)
		}
		showsTargetKind(t, store, "GUIDED_KEY", record.TargetGitHubRepository)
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

	t.Run("judge tier requires a target except the two exempt source names", func(t *testing.T) {
		onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
			putSecret(t, store, policytest.Secret("API_KEY", "ada@example.com", policy.TierHuman, "v1"))
			putSecret(t, store, policytest.Judged(policytest.Secret("KINDED_KEY", "ada@example.com", policy.TierHuman, "v1"), 600, "grant for the release job"))
			held := policytest.Judged(policytest.Secret("HELD_KEY", "ada@example.com", policy.TierHuman, "v1"), 600, "grant")
			delete(held.Tags, policy.TagTarget)
			putSecret(t, store, held)
			for _, args := range [][]string{
				{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "judge", "--max-grant", "15m", "--guidance", "grant k14-grant"},
				{"retag", "API_KEY", "--tier", "judge", "--max-grant", "10m", "--guidance", "grant"},
				{"retag", "KINDED_KEY", "--target-kind", "none"},
				{"retag", "HELD_KEY", "--max-grant", "10m"},
			} {
				useStdin(t, "probe-value")
				_, stderr, code := runSecretOn(t, store.stores(), args...)
				if code != exitUsageError || !strings.Contains(stderr, "--target-kind") || !strings.Contains(stderr, policy.ReasonJudgeScopeNoTarget) {
					t.Errorf("%q: exit %d stderr %q; want %d naming --target-kind and %s", args, code, stderr, exitUsageError, policy.ReasonJudgeScopeNoTarget)
				}
			}
			if writes := store.tagWrites(); writes != 0 {
				t.Fatalf("refused retags made %d tag writes, want none", writes)
			}
			if store.has(t, "NEW_KEY") {
				t.Fatal("a refused create made NEW_KEY")
			}
			if tags := store.tags(t, "KINDED_KEY"); tags[policy.TagTarget] != record.TargetGitHubRepository {
				t.Fatalf("a refused --target-kind none changed KINDED_KEY's tags to %v", tags)
			}

			// These two source names alone may omit a target; administrators remain human.
			useStdin(t, "probe-value")
			if _, stderr, code := runSecretOn(t, store.stores(), "create", "AIRLOCK_JUDGE_PROBE", "--owner", "ada@example.com", "--tier", "judge", "--max-grant", "15m", "--guidance", "grant the stack probe runs"); code != 0 {
				t.Fatalf("create AIRLOCK_JUDGE_PROBE: exit %d, stderr %q", code, stderr)
			}
			putSecret(t, store, policytest.Secret("DATADOG_DISPATCH_RUM_READ", "ada@example.com", policy.TierHuman, "v1"))
			if _, stderr, code := runSecretOn(t, store.stores(), "retag", "DATADOG_DISPATCH_RUM_READ", "--tier", "judge", "--max-grant", "10m", "--guidance", "grant"); code != 0 {
				t.Fatalf("retag DATADOG_DISPATCH_RUM_READ: exit %d, stderr %q", code, stderr)
			}
			for _, name := range []string{"AIRLOCK_JUDGE_PROBE", "DATADOG_DISPATCH_RUM_READ"} {
				if tags := store.tags(t, name); tags[policy.TagTier] != policy.TierJudge || tags[policy.TagTarget] != "" {
					t.Fatalf("%s's tags = %v; want judge tier and no target", name, tags)
				}
			}
			useStdin(t, "probe-value")
			if _, stderr, code := runSecretOn(t, store.stores(), "create", "ADMIN_KEY", "--owner", "ada@example.com", "--tier", "human", "--admin", "true", "--requesters", "ada@example.com", "--max-grant", "1h"); code != 0 {
				t.Fatalf("create ADMIN_KEY: exit %d, stderr %q", code, stderr)
			}

			// A kind fixes the secret the broker refuses.
			if _, stderr, code := runSecretOn(t, store.stores(), "retag", "HELD_KEY", "--target-kind", record.TargetTailscaleDevice); code != 0 {
				t.Fatalf("retag HELD_KEY --target-kind %s: exit %d, stderr %q", record.TargetTailscaleDevice, code, stderr)
			}
			if tags := store.tags(t, "HELD_KEY"); tags[policy.TagTarget] != record.TargetTailscaleDevice || tags[policy.TagTier] != policy.TierJudge {
				t.Fatalf("HELD_KEY's tags = %v; want judge tier beside its target", tags)
			}
		})
	})
}

// showsTargetKind fails t unless show prints name's target kind, kind ("" for none), as its
// target_kind: line ("-" for none) and as --json's target_kind.
func showsTargetKind(t *testing.T, store typeStore, name, kind string) {
	t.Helper()
	line := kind
	if line == "" {
		line = "-"
	}
	stdout, stderr, code := runSecretOn(t, store.stores(), "show", name)
	if code != 0 || !strings.Contains(stdout, "\ntarget_kind: "+line+"\n") {
		t.Fatalf("show %s: exit %d stdout %q stderr %q; want the line target_kind: %s", name, code, stdout, stderr, line)
	}
	jsonOut, stderr, code := runSecretOn(t, store.stores(), "show", name, "--json")
	var view map[string]any
	if code != 0 || json.Unmarshal([]byte(jsonOut), &view) != nil || view["target_kind"] != kind {
		t.Fatalf("show %s --json: exit %d stdout %s stderr %q; want target_kind %q", name, code, jsonOut, stderr, kind)
	}
}

func TestJudgeTierAzureLoginCLITagValidation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, proxy, target, flag string }{
		{"valid", "azure", record.TargetAzureResourceGroup, ""},
		{"unknown kind is broker-resolved", "unknown", record.TargetAzureResourceGroup, ""},
		{"without proxy", "", record.TargetAzureResourceGroup, "--proxy"},
		{"without target", "azure", "", "--target-kind"},
		{"wrong target", "azure", record.TargetGitHubRepository, "--target-kind"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := checkOwnerTier("ada@example.com", policy.TierJudge); err != nil {
				t.Fatal(err)
			}
			tags := map[string]string{policy.TagOwner: "ada@example.com", policy.TagType: policy.TypeAzureLogin, policy.TagTier: policy.TierJudge, policy.TagMaxGrant: "15m", policy.TagGuidance: "grant the read", policy.TagProxy: row.proxy, policy.TagTarget: row.target}
			err := checkTagsFor("AZURE_LOGIN", tags)
			if row.flag == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), row.flag) || !strings.Contains(err.Error(), policy.ReasonAzureLoginJudgeTier) {
				t.Fatalf("CLI refusal = %v; want %s and %s", err, row.flag, policy.ReasonAzureLoginJudgeTier)
			}
		})
	}
}
