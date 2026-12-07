package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// TestCreateAndRetagWriteTheJudgeTags: create and retag --judge SECONDS, --guidance TEXT and
// --target-kind KIND write the secret's judge, guidance and target tags beside its owner and tier,
// on each store, and keep every other tag; show prints the target kind beside the judge tags, as a
// target_kind: line and as --json's target_kind. --judge none, --guidance none and --target-kind
// none each remove their tag, as every other none removes its own, and a removal beside another
// change is refused before anything is written, since it is a retag of its own.
func TestCreateAndRetagWriteTheJudgeTags(t *testing.T) {
	// Not parallel: t.Setenv through onEachStore (startSecretBrokerWith, awstest.Use, gcptest.UseIdentity); swaps secretStdin (useStdin); its create changes the process's signal handling and sets onSignalDeath and onSecondSignal (runCreate, (*pendingCreate).watch, watchCreateSignals, signal.Notify)
	onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		useStdin(t, "probe-value")
		if _, stderr, code := runSecretOn(t, store.stores(), "create", "JUDGED_KEY", "--owner", "ada@example.com", "--tier", "human", "--judge", "900", "--guidance", "grant k14-grant", "--target-kind", record.TargetGitHubRepository); code != 0 {
			t.Fatalf("create --judge 900 --guidance --target-kind: exit %d, stderr %q", code, stderr)
		}
		tags := store.tags(t, "JUDGED_KEY")
		if tags[policy.TagJudge] != "900" || tags[policy.TagGuidance] != "grant k14-grant" || tags[policy.TagTarget] != record.TargetGitHubRepository || tags[policy.TagOwner] != "ada@example.com" || tags[policy.TagTier] != policy.TierHuman || len(tags) != 5 {
			t.Fatalf("JUDGED_KEY's tags = %v, want judge=900, its guidance and its target kind beside its owner and tier alone", tags)
		}
		showsTargetKind(t, store, "JUDGED_KEY", record.TargetGitHubRepository)

		store.put(t, "API_KEY", map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierHuman, policy.TagMaxGrant: "1h"}, "v1")
		if _, stderr, code := runSecretOn(t, store.stores(), "retag", "API_KEY", "--judge", "600", "--guidance", "grant for the release job", "--target-kind", record.TargetAzureResourceGroup); code != 0 {
			t.Fatalf("retag --judge 600 --guidance --target-kind: exit %d, stderr %q", code, stderr)
		}
		tags = store.tags(t, "API_KEY")
		if tags[policy.TagJudge] != "600" || tags[policy.TagGuidance] != "grant for the release job" || tags[policy.TagTarget] != record.TargetAzureResourceGroup || tags[policy.TagMaxGrant] != "1h" || tags[policy.TagOwner] != "ada@example.com" {
			t.Fatalf("tags after retag --judge 600 = %v, want the judge, guidance and target kind beside the kept max-grant and owner", tags)
		}
		if _, stderr, code := runSecretOn(t, store.stores(), "retag", "API_KEY", "--target-kind", record.TargetGoogleProject); code != 0 {
			t.Fatalf("retag --target-kind %s: exit %d, stderr %q", record.TargetGoogleProject, code, stderr)
		}
		if tags = store.tags(t, "API_KEY"); tags[policy.TagTarget] != record.TargetGoogleProject || tags[policy.TagJudge] != "600" || tags[policy.TagGuidance] != "grant for the release job" {
			t.Fatalf("tags after retag --target-kind %s = %v, want the new kind beside the kept judge and guidance", record.TargetGoogleProject, tags)
		}

		_, stderr, code := runSecretOn(t, store.stores(), "retag", "API_KEY", "--judge", "none", "--tier", "agent")
		if code != exitUsageError || !strings.Contains(stderr, "a retag of its own") {
			t.Fatalf("retag --judge none --tier agent: exit %d stderr %q; want a usage error saying a removal is a retag of its own", code, stderr)
		}
		if got := store.tags(t, "API_KEY"); got[policy.TagJudge] != "600" || got[policy.TagTier] != policy.TierHuman {
			t.Fatalf("a refused retag changed the tags to %v", got)
		}

		if _, stderr, code := runSecretOn(t, store.stores(), "retag", "API_KEY", "--judge", "none"); code != 0 {
			t.Fatalf("retag --judge none: exit %d, stderr %q", code, stderr)
		}
		if _, stderr, code := runSecretOn(t, store.stores(), "retag", "API_KEY", "--guidance", "none"); code != 0 {
			t.Fatalf("retag --guidance none: exit %d, stderr %q", code, stderr)
		}
		if _, stderr, code := runSecretOn(t, store.stores(), "retag", "API_KEY", "--target-kind", "none"); code != 0 {
			t.Fatalf("retag --target-kind none: exit %d, stderr %q", code, stderr)
		}
		tags = store.tags(t, "API_KEY")
		if _, judged := tags[policy.TagJudge]; judged {
			t.Fatalf("tags after --judge none = %v, want no judge tag", tags)
		}
		if _, kinded := tags[policy.TagTarget]; kinded {
			t.Fatalf("tags after --target-kind none = %v, want no target tag", tags)
		}
		if _, guided := tags[policy.TagGuidance]; guided || tags[policy.TagMaxGrant] != "1h" || tags[policy.TagOwner] != "ada@example.com" {
			t.Fatalf("tags after --guidance none = %v, want no guidance tag and the rest unchanged", tags)
		}
		showsTargetKind(t, store, "API_KEY", "")
	})

	t.Run("a value the broker would refuse is refused before any write", func(t *testing.T) {
		onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
			putSecret(t, store, policytest.Secret("API_KEY", "ada@example.com", policy.TierHuman, "v1"))
			longGuidance := strings.Repeat("g", policy.MaxGuidanceRunes+1)
			// A refused --target-kind names the four kinds the loader reads the tag as.
			kinds := "--target-kind is one of " + strings.Join(record.TargetKinds, ", ")
			for _, c := range []struct {
				args   []string
				flag   string
				reason string
				quoted string // a value the refusal must not print
			}{
				{[]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--judge", "1800"}, "--judge", policy.ReasonJudgeOutOfRange, "1800"},
				{[]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--judge", "0"}, "--judge", policy.ReasonJudgeOutOfRange, ""},
				{[]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--judge", "15m"}, "--judge", policy.ReasonJudgeOutOfRange, "15m"},
				{[]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--judge", "none"}, "--judge", policy.ReasonJudgeOutOfRange, ""},
				{[]string{"retag", "API_KEY", "--judge", "901"}, "--judge", policy.ReasonJudgeOutOfRange, "901"},
				{[]string{"retag", "API_KEY", "--judge", "-900"}, "--judge", policy.ReasonJudgeOutOfRange, "-900"},
				{[]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--guidance", "none"}, "--guidance", "a retag", ""},
				{[]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--judge", "300", "--guidance", longGuidance}, "--guidance", policy.ReasonGuidanceTooLong, longGuidance},
				{[]string{"retag", "API_KEY", "--guidance", longGuidance}, "--guidance", policy.ReasonGuidanceTooLong, longGuidance},
				{[]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--judge", "300", "--target-kind", "github"}, kinds, policy.ReasonTargetMalformed, "github"},
				{[]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--judge", "300", "--target-kind", "GitHub-Repository"}, kinds, policy.ReasonTargetMalformed, "GitHub-Repository"},
				{[]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--target-kind", "none"}, kinds, policy.ReasonTargetMalformed, ""},
				{[]string{"retag", "API_KEY", "--target-kind", "ada/proofs"}, kinds, policy.ReasonTargetMalformed, "ada/proofs"},
				{[]string{"retag", "API_KEY", "--target-kind", "https://api.tailscale.com/api/v2/device/n1"}, kinds, policy.ReasonTargetMalformed, "https://api.tailscale.com/api/v2/device/n1"},
			} {
				useStdin(t, "probe-value")
				_, stderr, code := runSecretOn(t, store.stores(), c.args...)
				if code != exitUsageError || !strings.Contains(stderr, c.flag) || !strings.Contains(stderr, c.reason) {
					t.Errorf("%q: exit %d stderr %q; want %d naming %s and %s", c.args, code, stderr, exitUsageError, c.flag, c.reason)
				}
				if c.quoted != "" && strings.Contains(stderr, strconv.Quote(c.quoted)) {
					t.Errorf("%q: stderr %q prints the value it refused", c.args, stderr)
				}
			}
			if calls := store.calls(); calls != 0 {
				t.Fatalf("refused commands made %d store calls; want none: no tag read and no write", calls)
			}
			if store.has(t, "NEW_KEY") {
				t.Fatal("a refused create made NEW_KEY")
			}
		})
	})

	t.Run("a judge tag with no target kind is refused before any write, except on the two names the loader exempts", func(t *testing.T) {
		onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
			putSecret(t, store, policytest.Secret("API_KEY", "ada@example.com", policy.TierHuman, "v1"))
			putSecret(t, store, policytest.Judged(policytest.Secret("KINDED_KEY", "ada@example.com", policy.TierHuman, "v1"), 600, "grant for the release job"))
			// HELD_KEY holds a judge tag and no target kind, as a tag written by hand leaves it,
			// which the broker refuses as judge-scope-no-target.
			held := policytest.Secret("HELD_KEY", "ada@example.com", policy.TierHuman, "v1")
			held.Tags[policy.TagJudge] = "600"
			putSecret(t, store, held)
			for _, args := range [][]string{
				{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "human", "--judge", "900", "--guidance", "grant k14-grant"},
				{"retag", "API_KEY", "--judge", "600"},
				{"retag", "KINDED_KEY", "--target-kind", "none"},
				{"retag", "HELD_KEY", "--max-grant", "1h"},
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

			// The loader serves AIRLOCK_JUDGE_PROBE and DATADOG_DISPATCH_RUM_READ with no target
			// kind, by their own names alone, and an administrator's key, which the judge never
			// decides, whatever its judge tag says: none of them is refused.
			useStdin(t, "probe-value")
			if _, stderr, code := runSecretOn(t, store.stores(), "create", "AIRLOCK_JUDGE_PROBE", "--owner", "ada@example.com", "--tier", "human", "--judge", "900", "--guidance", "grant the stack probe runs"); code != 0 {
				t.Fatalf("create AIRLOCK_JUDGE_PROBE --judge 900 with no target kind: exit %d, stderr %q", code, stderr)
			}
			putSecret(t, store, policytest.Secret("DATADOG_DISPATCH_RUM_READ", "ada@example.com", policy.TierHuman, "v1"))
			if _, stderr, code := runSecretOn(t, store.stores(), "retag", "DATADOG_DISPATCH_RUM_READ", "--judge", "600"); code != 0 {
				t.Fatalf("retag DATADOG_DISPATCH_RUM_READ --judge 600 with no target kind: exit %d, stderr %q", code, stderr)
			}
			for name, judge := range map[string]string{"AIRLOCK_JUDGE_PROBE": "900", "DATADOG_DISPATCH_RUM_READ": "600"} {
				if tags := store.tags(t, name); tags[policy.TagJudge] != judge || tags[policy.TagTarget] != "" {
					t.Fatalf("%s's tags = %v, want judge=%s and no target kind", name, tags, judge)
				}
			}
			useStdin(t, "probe-value")
			if _, stderr, code := runSecretOn(t, store.stores(), "create", "ADMIN_KEY", "--owner", "ada@example.com", "--tier", "human", "--admin", "true", "--requesters", "ada@example.com", "--max-grant", "1h", "--judge", "900"); code != 0 {
				t.Fatalf("create ADMIN_KEY --admin true --judge 900 with no target kind: exit %d, stderr %q", code, stderr)
			}

			// A kind fixes the secret the broker refuses.
			if _, stderr, code := runSecretOn(t, store.stores(), "retag", "HELD_KEY", "--target-kind", record.TargetTailscaleDevice); code != 0 {
				t.Fatalf("retag HELD_KEY --target-kind %s: exit %d, stderr %q", record.TargetTailscaleDevice, code, stderr)
			}
			if tags := store.tags(t, "HELD_KEY"); tags[policy.TagTarget] != record.TargetTailscaleDevice || tags[policy.TagJudge] != "600" {
				t.Fatalf("HELD_KEY's tags = %v, want its judge tag beside the kind", tags)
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
