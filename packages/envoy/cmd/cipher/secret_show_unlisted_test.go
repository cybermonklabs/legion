package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// TestShowOfAJudgeSourceTheBrokerDoesNotListPrintsNoBareUnknown: a broker that runs a judge serves
// a judge-tier source that has a profile of another name only through that profile, so its
// judge_keys list neither name (settings-judge-runner.json lists no EXAMPLE_SHOWN_KEY). show of
// the source prints the source's explicit cap and says the broker reports no effective cap for
// it: no effective line is the bare word unknown, and none states the source's own cap as the
// broker's.
func TestShowOfAJudgeSourceTheBrokerDoesNotListPrintsNoBareUnknown(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStoreRig and
	// main.startSecretBrokerWith, each with t.Setenv).
	const shown = "EXAMPLE_SHOWN_KEY"
	var captured Settings
	if err := json.Unmarshal(readCapture(t, "settings-judge-runner.json"), &captured); err != nil {
		t.Fatal(err)
	}
	if _, listed := captured.JudgeKeys[shown]; listed || captured.Judge == nil || !*captured.Judge {
		t.Fatalf("settings-judge-runner.json must run a judge and list no %s", shown)
	}
	onEachStoreRig(t, func(t *testing.T, rig storeRig) {
		secret := policytest.Secret(shown, "shared", policy.TierJudge, "never-show-this-value")
		secret.Tags[policy.TagMaxGrant] = "10m"
		secret.Tags[policy.TagGuidance] = "Grant the example release job"
		putSecret(t, rig.store, secret)
		settings := rig.settings
		settings.JudgeKeys, settings.Judge = captured.JudgeKeys, captured.Judge
		startSecretBrokerWith(t, settings, rig.answer)
		stdout, stderr, code := runSecretOn(t, rig.store.stores(), "show", shown)
		if code != 0 {
			t.Fatalf("show: exit %d stdout %q stderr %q", code, stdout, stderr)
		}
		for _, want := range []string{"\nmax_grant: 10m\n", "\nmax_grant_source: " + shown + "\nmax_grant_from: source\n"} {
			if !strings.Contains(stdout, want) {
				t.Fatalf("show lacks the source's explicit cap %q: %s", want, stdout)
			}
		}
		for _, line := range strings.Split(stdout, "\n") {
			name, value, _ := strings.Cut(line, ": ")
			if strings.HasPrefix(name, "effective_") && value == "unknown" {
				t.Fatalf("show prints the bare %q where the broker reports no effective cap: %s", line, stdout)
			}
			if name == "effective_max_grant" && value == "10m0s" {
				t.Fatalf("show states the source's own cap as the broker's effective cap: %s", stdout)
			}
		}
	})
}
