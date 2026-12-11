package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// Guidance stays an ordinary store tag on keys of any tier; it selects no route on its own.
func TestCreateAndRetagWithGuidance(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (main.onEachStore, through awstest.Use, gcptest.UseIdentity and main.startSecretBrokerWith, each with t.Setenv); it changes the process's signal handling (its create: main.runCreate, (*pendingCreate).watch, main.watchCreateSignals, signal.Notify); it sets package variables the package's other tests read (main.useStdin, which sets secretStdin; its create's (*pendingCreate).watch, which sets onSignalDeath and onSecondSignal).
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

func TestJudgeTierSecretCLI(t *testing.T) {
	// Not parallel: onEachStoreRig and startSecretBrokerWith use t.Setenv; countingStdin and useStdin replace secretStdin; create changes signal handling and shared signal callbacks (runCreate, watchCreateSignals).
	for _, cap := range []string{"1s", "1.5s", "10m", "15m"} {
		t.Run("create-"+cap, func(t *testing.T) {
			onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
				useStdin(t, "never-print-this-value")
				stdout, stderr, code := runSecretOn(t, store.stores(), "create", "JUDGED_KEY", "--owner", "ada@example.com", "--tier", "judge", "--guidance", "grant the release job", "--max-grant", cap)
				want := map[string]string{policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierJudge, policy.TagGuidance: "grant the release job", policy.TagMaxGrant: cap}
				if code != 0 || !maps.Equal(store.tags(t, "JUDGED_KEY"), want) || store.value(t, "JUDGED_KEY") != "never-print-this-value" {
					t.Fatalf("create: exit %d stdout %q stderr %q, tags %v", code, stdout, stderr, store.tags(t, "JUDGED_KEY"))
				}
				if strings.Contains(stdout+stderr, "never-print-this-value") {
					t.Fatal("create printed the value")
				}
			})
		})
	}
	for _, c := range []struct {
		name, reason string
		flags        []string
	}{
		{"create-no-guidance", policy.ReasonGuidanceRequired, []string{"--max-grant", "15m"}},
		{"create-empty-guidance", policy.ReasonGuidanceRequired, []string{"--max-grant", "15m", "--guidance", ""}},
		{"create-whitespace-guidance", policy.ReasonGuidanceRequired, []string{"--max-grant", "15m", "--guidance", "\u2003 \t"}},
		{"create-long-guidance", policy.ReasonGuidanceTooLong, []string{"--max-grant", "15m", "--guidance", strings.Repeat("界", policy.MaxGuidanceRunes+1)}},
		{"create-no-cap", policy.ReasonJudgeMaxGrantRequired, []string{"--guidance", "grant the release job"}},
		{"create-cap-too-long", policy.ReasonJudgeMaxGrantRequired, []string{"--guidance", "grant the release job", "--max-grant", "15m1s"}},
		{"create-subsecond", "--max-grant", []string{"--guidance", "grant the release job", "--max-grant", "999ms"}},
		{"create-zero-cap", "--max-grant", []string{"--guidance", "grant the release job", "--max-grant", "0s"}},
		{"create-malformed-cap", "--max-grant", []string{"--guidance", "grant the release job", "--max-grant", "not-a-duration"}},
		{"create-admin", policy.ReasonAdminTier, []string{"--guidance", "grant the release job", "--max-grant", "15m", "--admin", "true", "--requesters", "ada@example.com"}},
		{"create-federation", policy.ReasonTypeHumanTier, []string{"--guidance", "grant the release job", "--max-grant", "15m", "--type", policy.TypeAnthropicFederation, "--requesters", "ada@example.com"}},
		{"create-azure", policy.ReasonAzureLoginJudgeTier, []string{"--guidance", "grant the release job", "--max-grant", "15m", "--type", policy.TypeAzureLogin}},
	} {
		t.Run(c.name, func(t *testing.T) {
			onEachStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
				read := countingStdin(t, "unread-value")
				before := store.calls()
				args := append([]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", "judge"}, c.flags...)
				_, stderr, code := runSecretOn(t, store.stores(), args...)
				if code != exitUsageError || !strings.Contains(stderr, c.reason) {
					t.Fatalf("create: exit %d stderr %q; want %s", code, stderr, c.reason)
				}
				if store.calls() != before || read() != 0 || store.has(t, "NEW_KEY") {
					t.Fatal("refused metadata reached the store or read the value")
				}
				if rereads, _ := broker.recorded(); len(rereads) != 0 {
					t.Fatal("refused create asked for a reread")
				}
			})
		})
	}
	t.Run("create-guidance-bound", func(t *testing.T) {
		onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
			guidance := strings.Repeat("界", policy.MaxGuidanceRunes)
			useStdin(t, "value")
			_, stderr, code := runSecretOn(t, store.stores(), "create", "BOUND_KEY", "--owner", "shared", "--tier", "judge", "--guidance", guidance, "--max-grant", "15m")
			if strings.HasSuffix(t.Name(), "/aws") {
				if code != exitUsageError || store.has(t, "BOUND_KEY") || !strings.Contains(stderr, "AWS Secrets Manager") {
					t.Fatalf("AWS bound: exit %d stderr %q", code, stderr)
				}
			} else if code != 0 || store.tags(t, "BOUND_KEY")[policy.TagGuidance] != guidance {
				t.Fatalf("guidance at bound: exit %d stderr %q", code, stderr)
			}
		})
	})
	t.Run("retag-judge-and-remove-after-tier-change", func(t *testing.T) {
		onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
			putSecret(t, store, policytest.Secret("RETAG_KEY", "ada@example.com", policy.TierAgent, "unchanged-value"))
			for _, args := range [][]string{
				{"--tier", "judge", "--guidance", "grant the release job", "--max-grant", "10m"},
				{"--max-grant", "1.5s"},
				{"--guidance", "grant the next release job"},
				{"--tier", "human"},
				{"--guidance", "none"},
				{"--max-grant", "none"},
			} {
				if _, stderr, code := runSecretOn(t, store.stores(), append([]string{"retag", "RETAG_KEY"}, args...)...); code != 0 {
					t.Fatalf("retag %v: exit %d stderr %q", args, code, stderr)
				}
				tags := store.tags(t, "RETAG_KEY")
				if err := checkTagsFor(tags); err != nil {
					t.Fatalf("retag %v left invalid metadata: %v", args, err)
				}
			}
			want := ownerTier("ada@example.com", policy.TierHuman)
			if got := store.tags(t, "RETAG_KEY"); !maps.Equal(got, want) || store.value(t, "RETAG_KEY") != "unchanged-value" {
				t.Fatalf("retag changed unrelated metadata or value: %v", got)
			}
		})
	})
	for _, c := range []struct {
		name, flag, value, reason string
	}{
		{"remove-guidance", "--guidance", "none", policy.ReasonGuidanceRequired},
		{"remove-max-grant", "--max-grant", "none", policy.ReasonJudgeMaxGrantRequired},
		{"retag-blank-guidance", "--guidance", "\u2003", policy.ReasonGuidanceRequired},
		{"retag-widen-cap", "--max-grant", "15m1s", policy.ReasonJudgeMaxGrantRequired},
		{"retag-admin", "--admin", "true", policy.ReasonAdminTier},
		{"retag-azure", "--type", policy.TypeAzureLogin, policy.ReasonAzureLoginJudgeTier},
		{"retag-federation", "--type", policy.TypeAnthropicFederation, policy.ReasonTypeHumanTier},
	} {
		t.Run(c.name, func(t *testing.T) {
			onEachStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
				secret := policytest.Judged(policytest.Secret("JUDGED_KEY", "ada@example.com", policy.TierJudge, "unchanged-value"), 900, "grant the release job")
				putSecret(t, store, secret)
				writes, reads := store.tagWrites(), store.valueReads()
				_, stderr, code := runSecretOn(t, store.stores(), "retag", "JUDGED_KEY", c.flag, c.value)
				if code != exitUsageError || !strings.Contains(stderr, c.reason) {
					t.Fatalf("retag: exit %d stderr %q; want %s", code, stderr, c.reason)
				}
				if store.tagWrites() != writes || store.valueReads() != reads || !maps.Equal(store.tags(t, "JUDGED_KEY"), secret.Tags) {
					t.Fatal("refused retag wrote tags or read a value")
				}
				if rereads, _ := broker.recorded(); len(rereads) != 0 {
					t.Fatal("refused retag asked for a reread")
				}
			})
		})
	}
	t.Run("refused-no-write", func(t *testing.T) {
		onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
			for _, c := range []struct{ tag, value, flag string }{
				{policy.TagTier, "robot", "--tier"},
				{policy.TagOwner, "not an owner", "--owner"},
				{policy.TagMaxGrant, "broken", "--max-grant"},
				{policy.TagAdmin, "false", "--admin"},
				{policy.TagType, "unknown", "--type"},
				{policy.TagScopes, "Cloud-Platform", "--scopes"},
				{policy.TagRequesters, "ada@example.com,bob@example.com", "--requesters"},
				{policy.TagDefaultGrant, "forever", "--default-grant"},
				{policy.TagProject, "lowercase", "--project"},
				{policy.TagProjectChannels, "other", "--project-channels"},
				{policy.TagProxy, "Uppercase", "--proxy"},
				{policy.TagProxyNarrowed, "false", "--proxy-narrowed"},
			} {
				held := ownerTier("ada@example.com", policy.TierHuman)
				held[c.tag] = c.value
				store.put(t, "BROKEN_KEY", held, "unchanged-value")
				writes, reads := store.tagWrites(), store.valueReads()
				_, stderr, code := runSecretOn(t, store.stores(), "retag", "BROKEN_KEY", "--guidance", "new instruction")
				if code != exitUsageError || !strings.Contains(stderr, c.flag) {
					t.Fatalf("stored %s: exit %d stderr %q", c.tag, code, stderr)
				}
				if store.tagWrites() != writes || store.valueReads() != reads || !maps.Equal(store.tags(t, "BROKEN_KEY"), held) {
					t.Fatalf("invalid stored %s did not stop the write", c.tag)
				}
			}
		})
	})
	t.Run("removed-flag", func(t *testing.T) {
		const named = "--judge is gone; use --tier judge with --guidance and --max-grant"
		onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
			for _, args := range [][]string{
				{"create", "KEY", "--owner", "shared", "--tier", "judge", "--judge", "900"},
				{"create", "KEY", "--judge=900"},
				{"retag", "KEY", "--judge", "none"},
				{"retag", "KEY", "--judge=900"},
			} {
				before := store.calls()
				_, stderr, code := runSecretOn(t, store.stores(), args...)
				if code != exitUsageError || store.calls() != before || !strings.Contains(stderr, named) {
					t.Fatalf("removed flag %v: exit %d stderr %q; store calls %d, want %d, and a usage error naming the flag and its replacement, %q", args, code, stderr, store.calls(), before, named)
				}
			}
		})
	})
	for _, show := range []struct{ test, name, source, tier, cap, guidance string }{
		{"show-source", "EXAMPLE_JUDGED_TOKEN", "EXAMPLE_JUDGED_TOKEN", policy.TierJudge, "1.5s", "Grant the example release job"},
		{"show-profile", "EXAMPLE_INHERITED_PROFILE", "EXAMPLE_PROFILE_SOURCE", policy.TierJudge, "15m", "Grant the example profile job"},
		{"show-explicit-profile", "EXAMPLE_EXPLICIT_PROFILE", "EXAMPLE_PROFILE_SOURCE", policy.TierJudge, "15m", "Grant the example profile job"},
		{"show-agent-source", "EXAMPLE_AGENT_SOURCE", "EXAMPLE_AGENT_SOURCE", policy.TierAgent, "15m", "Grant the example agent profile job"},
		// A source judged profiles are served from: its own cap and origin, and each profile's
		// line, sorted.
		{"json", "EXAMPLE_PROFILE_SOURCE", "EXAMPLE_PROFILE_SOURCE", policy.TierJudge, "15m", "Grant the example profile job"},
		{"old-broker", "EXAMPLE_JUDGED_TOKEN", "EXAMPLE_JUDGED_TOKEN", policy.TierJudge, "1.5s", "Grant the example release job"},
	} {
		t.Run(show.test, func(t *testing.T) {
			file := "settings-judge-tier.json"
			if show.test == "old-broker" {
				file = "settings-kinds.json"
			}
			var captured Settings
			if err := json.Unmarshal(readCapture(t, file), &captured); err != nil {
				t.Fatal(err)
			}
			onEachStoreRig(t, func(t *testing.T, rig storeRig) {
				secret := policytest.Secret(show.source, "shared", show.tier, "never-show-this-value")
				secret.Tags[policy.TagMaxGrant], secret.Tags[policy.TagGuidance] = show.cap, show.guidance
				putSecret(t, rig.store, secret)
				rig.store.refuseValueReads(true)
				settings := rig.settings
				// Keep this store rig's connection fields; the judge index is the observed
				// broker metadata, with no reconstructed source or profile entries.
				settings.JudgeKeys = captured.JudgeKeys
				startSecretBrokerWith(t, settings, rig.answer)
				for _, asJSON := range []bool{false, true} {
					args := []string{"show", show.name}
					if asJSON {
						args = append(args, "--json")
					}
					stdout, stderr, code := runSecretOn(t, rig.store.stores(), args...)
					if code != 0 || strings.Contains(stdout+stderr, "never-show-this-value") || rig.store.valueReads() != 0 {
						t.Fatalf("show: exit %d stdout %q stderr %q, value reads %d", code, stdout, stderr, rig.store.valueReads())
					}
					entry, effective := captured.JudgeKeys[show.name]
					var profiles []judgedProfileView
					for _, name := range []string{"EXAMPLE_AGENT_JUDGE_PROFILE", "EXAMPLE_EXPLICIT_PROFILE", "EXAMPLE_INHERITED_PROFILE"} {
						if profile, ok := captured.JudgeKeys[name]; ok && profile.Source == show.name {
							profiles = append(profiles, judgedProfileView{Name: name, JudgeKey: profile})
						}
					}
					if asJSON {
						var got secretView
						if err := json.Unmarshal([]byte(stdout), &got); err != nil {
							t.Fatal(err)
						}
						if got.Name != show.name || got.Tier != show.tier || got.Guidance != show.guidance ||
							got.MaxGrant != show.cap || got.MaxGrantSource != show.source || got.MaxGrantFrom != "source" ||
							(got.Effective != nil) != effective || effective && *got.Effective != entry ||
							!reflect.DeepEqual(got.JudgedProfiles, profiles) || got.Decides == "" {
							t.Fatalf("show --json = %s", stdout)
						}
						wantSource := ""
						if show.name != show.source {
							wantSource = show.source
						}
						if got.Source != wantSource {
							t.Fatalf("profile source = %q, want %q", got.Source, wantSource)
						}
						continue
					}
					wants := []string{"name: " + show.name + "\n", "tier: " + show.tier + "\n", "max_grant: " + show.cap + "\n",
						"max_grant_source: " + show.source + "\n", "max_grant_from: source\n", "guidance: " + show.guidance + "\n"}
					if effective {
						// An entry of a broker from before the effective fields reports no tier and no
						// cap, so those lines say why, and the cap's source and origin print "-".
						for _, field := range []struct{ name, value, unreported string }{
							{"tier", entry.Tier, unreportedOlderEntry}, {"max_grant", entry.MaxGrant, unreportedOlderEntry},
							{"max_grant_source", entry.MaxGrantSource, "-"}, {"max_grant_from", entry.MaxGrantFrom, "-"},
						} {
							wants = append(wants, "effective_"+field.name+": "+cmp.Or(field.value, field.unreported)+"\n")
						}
						wants = append(wants, "reported_seconds: "+strconv.Itoa(int(entry.Seconds))+"\n", "effective_guidance: "+entry.Guidance+"\n")
					} else {
						// This rig's settings carry no judge field, as those of a broker from before
						// it, so a key judge_keys do not list has its stored tier at agent tier, and
						// neither an effective tier at judge tier nor an effective cap.
						tier := show.tier
						if tier == policy.TierJudge {
							tier = unreportedOlderBroker
						}
						wants = append(wants, "effective_tier: "+tier+"\n", "effective_max_grant: "+unreportedOlderBroker+"\neffective_max_grant_source: -\neffective_max_grant_from: -\n")
					}
					last := -1
					for _, profile := range profiles {
						want := "judged_profile: " + profile.Name + " tier=" + profile.Tier + " max_grant=" + profile.MaxGrant +
							" max_grant_source=" + profile.MaxGrantSource + " max_grant_from=" + profile.MaxGrantFrom +
							" seconds=" + strconv.Itoa(int(profile.Seconds)) + " guidance=" + profile.Guidance + "\n"
						at := strings.Index(stdout, want)
						if at <= last {
							t.Fatalf("missing or unsorted profile %s: %s", profile.Name, stdout)
						}
						last = at
					}
					if show.name != show.source {
						wants = append(wants, "source: "+show.source+"\n")
					}
					if show.test == "old-broker" {
						wants = append(wants, "reported by an older broker", "effective cap unknown")
					}
					if show.test == "show-agent-source" {
						wants = append(wants, "decides: nobody, for a session its tags allow; otherwise the model judge for the profiles")
					}
					for _, want := range wants {
						if !strings.Contains(stdout, want) {
							t.Fatalf("show %s lacks %q: %s", show.name, want, stdout)
						}
					}
				}
			})
		})
	}
	// Who decides a judge-tier key that judge_keys do not list beside a broker that runs a judge:
	// its person, on the broker page, as a human-tier key's. Beside settings from before their
	// judge field, show names no controller.
	unreportedDecides := "a person, on the broker page: the broker reports no effective metadata for this key, so the key's person decides it, and a request's lifetime is chosen as a human-tier key's is"
	olderBrokerDecides := unreportedOlderBroker + ", so show cannot say who decides a judge-tier key"
	t.Run("show-no-effective-metadata", func(t *testing.T) {
		onEachStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
			putSecret(t, store, policytest.Judged(policytest.Secret("UNSERVED_KEY", "ada@example.com", policy.TierJudge, "private-value"), 600, "stored guidance"))
			stdout, stderr, code := runSecretOn(t, store.stores(), "show", "UNSERVED_KEY")
			unreported := "\neffective_tier: " + unreportedOlderBroker + "\neffective_max_grant: " + unreportedOlderBroker + "\neffective_max_grant_source: -\neffective_max_grant_from: -\n"
			if code != 0 || !strings.Contains(stdout, unreported) || !strings.Contains(stdout, "\ndecides: "+olderBrokerDecides+"\n") {
				t.Fatalf("show: exit %d stdout %q stderr %q", code, stdout, stderr)
			}
			putSecret(t, store, policytest.Secret("UNTAGGED_KEY", "", "", "private-value"))
			stdout, stderr, code = runSecretOn(t, store.stores(), "show", "UNTAGGED_KEY")
			if code != 0 || strings.Contains(stdout, "effective_") {
				t.Fatalf("untagged show invents metadata: exit %d stdout %q stderr %q", code, stdout, stderr)
			}
		})
	})
	// Each tier's explicit and effective tier and cap, and who decides it, read beside a broker that
	// says whether it runs a judge (settings-judge-runner.json, settings-judge-no-runner.json) and
	// beside the broker before that field (settings-judge-tier.json), which says nothing of its
	// judge, so show states no effective cap that broker's judge_keys do not list.
	const shown = "EXAMPLE_SHOWN_KEY"
	agentDecides := "nobody, for a session its tags allow; otherwise a person, on the broker page"
	for _, show := range []struct {
		test, file, tier, cap, defaultGrant string
		// The effective tier show states; the effective cap, "" for one the broker did not report,
		// where it comes from, and the default lifetime it names beside no cap; why the broker
		// reports no cap, which the cap line prints in place of one; and who decides.
		effectiveTier, effective, source, from, lifetime, why, decides string
	}{
		{"show-human-capped", "settings-judge-runner.json", policy.TierHuman, "1h", "", policy.TierHuman, "1h0m0s", shown, "source", "", "", "a person, on the broker page"},
		{"show-human-uncapped", "settings-judge-runner.json", policy.TierHuman, "", "", policy.TierHuman, "none", "", "", "15m0s", "", "a person, on the broker page"},
		{"show-agent-capped", "settings-judge-runner.json", policy.TierAgent, "30m", "", policy.TierAgent, "30m0s", shown, "source", "", "", agentDecides},
		{"show-agent-uncapped", "settings-judge-runner.json", policy.TierAgent, "", "", policy.TierAgent, "none", "", "", "12h0m0s", "", agentDecides},
		{"show-agent-session-default", "settings-judge-runner.json", policy.TierAgent, "", policy.DefaultGrantSession, policy.TierAgent, "none", "", "", "session", "", agentDecides},
		// A judge-tier key beside a broker that runs no judge: its stored tier and cap, and its person.
		{"show-judge-no-runner", "settings-judge-no-runner.json", policy.TierJudge, "1.5s", "", policy.TierJudge, "1.5s", shown, "source", "", "",
			"a person, on the broker page: this broker runs no model judge, so the key's person decides it, and a request's lifetime is chosen as a human-tier key's is"},
		// A broker that runs a judge and lists no entry for a judge-tier key serves it only through
		// a profile, and reports no effective metadata for it.
		{"show-judge-unlisted", "settings-judge-runner.json", policy.TierJudge, "1.5s", "", unreportedJudgeUnlisted, "", "", "", "", unreportedJudgeUnlisted, unreportedDecides},
		// Tags the broker would refuse leave no effective tier and no cap: it serves no such key.
		{"show-human-refused-tags", "settings-judge-runner.json", policy.TierHuman, "broken", "", unreportedRefused, "", "", "", "", unreportedRefused, "a person, on the broker page"},
		{"show-human-capped-older-broker", "settings-judge-tier.json", policy.TierHuman, "1h", "", policy.TierHuman, "", "", "", "", unreportedOlderBroker, "a person, on the broker page"},
		{"show-agent-uncapped-older-broker", "settings-judge-tier.json", policy.TierAgent, "", "", policy.TierAgent, "", "", "", "", unreportedOlderBroker, agentDecides},
		{"show-judge-older-broker", "settings-judge-tier.json", policy.TierJudge, "1.5s", "", unreportedOlderBroker, "", "", "", "", unreportedOlderBroker, olderBrokerDecides},
	} {
		t.Run(show.test, func(t *testing.T) {
			var captured Settings
			if err := json.Unmarshal(readCapture(t, show.file), &captured); err != nil {
				t.Fatal(err)
			}
			if _, listed := captured.JudgeKeys[shown]; listed {
				t.Fatalf("%s lists %s, which this row shows as a key it does not list", show.file, shown)
			}
			onEachStoreRig(t, func(t *testing.T, rig storeRig) {
				secret := policytest.Secret(shown, "shared", show.tier, "never-show-this-value")
				for tag, value := range map[string]string{policy.TagMaxGrant: show.cap, policy.TagDefaultGrant: show.defaultGrant} {
					if value != "" {
						secret.Tags[tag] = value
					}
				}
				if show.tier == policy.TierJudge {
					secret.Tags[policy.TagGuidance] = "Grant the example release job"
				}
				putSecret(t, rig.store, secret)
				rig.store.refuseValueReads(true)
				settings := rig.settings
				// Keep this store rig's connection fields; the judge members are the observed broker's.
				settings.JudgeKeys, settings.Judge = captured.JudgeKeys, captured.Judge
				startSecretBrokerWith(t, settings, rig.answer)
				stdout, stderr, code := runSecretOn(t, rig.store.stores(), "show", shown)
				if code != 0 || strings.Contains(stdout+stderr, "never-show-this-value") || rig.store.valueReads() != 0 {
					t.Fatalf("show: exit %d stdout %q stderr %q, value reads %d", code, stdout, stderr, rig.store.valueReads())
				}
				capLines := "effective_max_grant: " + show.why + "\neffective_max_grant_source: -\neffective_max_grant_from: -\n"
				switch show.effective {
				case "":
				case "none":
					capLines = "effective_max_grant: none\neffective_max_grant_source: -\neffective_max_grant_from: -\ndefault_lifetime: " + show.lifetime + "\n"
				default:
					capLines = "effective_max_grant: " + show.effective + "\neffective_max_grant_source: " + show.source + "\neffective_max_grant_from: " + show.from + "\n"
				}
				wants := []string{"\ntier: " + show.tier + "\n", "\nmax_grant: " + cmp.Or(show.cap, "-") + "\n", "\neffective_tier: " + show.effectiveTier + "\n" + capLines, "\ndecides: " + show.decides + "\n"}
				if show.cap != "" {
					wants = append(wants, "\nmax_grant_source: "+shown+"\nmax_grant_from: source\n")
				}
				for _, want := range wants {
					if !strings.Contains(stdout, want) {
						t.Fatalf("show lacks %q: %s", want, stdout)
					}
				}
				if show.lifetime == "" && strings.Contains(stdout, "default_lifetime:") {
					t.Fatalf("show names a default lifetime beside a cap or one the broker did not report: %s", stdout)
				}
				jsonOut, stderr, code := runSecretOn(t, rig.store.stores(), "show", shown, "--json")
				var got secretView
				if err := json.Unmarshal([]byte(jsonOut), &got); err != nil || code != 0 {
					t.Fatalf("show --json: exit %d stdout %q stderr %q: %v", code, jsonOut, stderr, err)
				}
				if got.Effective != nil || got.MaxGrant != show.cap || got.EffectiveMaxGrant != show.effective || got.EffectiveMaxGrantSource != show.source ||
					got.EffectiveMaxGrantFrom != show.from || got.DefaultLifetime != show.lifetime || got.Decides != show.decides {
					t.Fatalf("show --json = %s", jsonOut)
				}
			})
		})
	}
	// show of a name the store does not hold and the broker's judge_keys do not list, such as a
	// profile that is not judge tier, whose source GET /v1/settings does not name: exit 1, saying the
	// name is no stored secret of the store and that show of a profile's source prints its policy,
	// with nothing on stdout and no value read. A judge profile the broker lists whose source the
	// store lacks keeps the store's own answer.
	t.Run("show-unlisted-profile", func(t *testing.T) {
		var captured Settings
		if err := json.Unmarshal(readCapture(t, "settings-judge-runner.json"), &captured); err != nil {
			t.Fatal(err)
		}
		const profile, listedProfile = "EXAMPLE_HUMAN_PROFILE", "EXAMPLE_INHERITED_PROFILE"
		if _, listed := captured.JudgeKeys[profile]; listed {
			t.Fatalf("settings-judge-runner.json lists %s, which this row shows as a name it does not list", profile)
		}
		if _, listed := captured.JudgeKeys[listedProfile]; !listed {
			t.Fatalf("settings-judge-runner.json does not list %s", listedProfile)
		}
		onEachStoreRig(t, func(t *testing.T, rig storeRig) {
			putSecret(t, rig.store, policytest.Secret("EXAMPLE_HUMAN_SOURCE", "shared", policy.TierHuman, "never-show-this-value"))
			rig.store.refuseValueReads(true)
			settings := rig.settings
			settings.JudgeKeys, settings.Judge = captured.JudgeKeys, captured.Judge
			startSecretBrokerWith(t, settings, rig.answer)
			refusal := "agent-secrets secret show: " + profile + " is not a stored secret of "
			for _, args := range [][]string{{"show", profile}, {"show", profile, "--json"}} {
				stdout, stderr, code := runSecretOn(t, rig.store.stores(), args...)
				if code != 1 || stdout != "" || !strings.Contains(stderr, refusal) ||
					!strings.Contains(stderr, ", and the broker's settings list no judge profile of that name; if it is a profile, `secret show` of its source prints the source's policy\n") ||
					strings.Contains(stderr, "never-show-this-value") || rig.store.valueReads() != 0 {
					t.Fatalf("%v: exit %d stdout %q stderr %q, value reads %d", args, code, stdout, stderr, rig.store.valueReads())
				}
			}
			stdout, stderr, code := runSecretOn(t, rig.store.stores(), "show", listedProfile)
			if code != 1 || stdout != "" || strings.Contains(stderr, "is not a stored secret of") {
				t.Fatalf("show of a listed profile whose source the store lacks: exit %d stdout %q stderr %q", code, stdout, stderr)
			}
		})
	})
	t.Run("unavailable-broker", func(t *testing.T) {
		for _, status := range []int{http.StatusNotFound, http.StatusServiceUnavailable} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
			t.Cleanup(srv.Close)
			t.Setenv("AGENT_SECRETS_URL", srv.URL)
			stores, opened := storeOpens(t)
			stdout, stderr, code := runSecretOn(t, stores, "show", "KEY")
			if code != 1 || stdout != "" || opened() != 0 || !strings.Contains(stderr, "read the settings") {
				t.Fatalf("unavailable broker: exit %d stdout %q stderr %q, opened %d", code, stdout, stderr, opened())
			}
		}
	})
	t.Run("status-captures", func(t *testing.T) {
		key, err := proof.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		signer := &fileSigner{key: key, enrollmentID: "capture-enrollment"}
		for _, test := range []struct {
			file, state              string
			keys, actionable         int
			held, approval, hasGrant bool
		}{
			{"judge-tier-held-status.json", "pending", 2, 0, true, false, false},
			{"judge-tier-partial-status.json", "pending", 2, 1, false, true, false},
			{"judge-tier-mixed-status.json", "granted", 2, 0, false, false, true},
			{"judge-tier-refused-status.json", "denied", 1, 0, false, false, false},
			{"judge-tier-expired-status.json", "expired", 1, 0, false, false, false},
			{"judge-tier-revoked-status.json", "granted", 2, 0, false, false, false},
		} {
			t.Run(test.file, func(t *testing.T) {
				raw := readCapture(t, test.file)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet || r.URL.Path != "/v1/requests/captured-request" {
						http.NotFound(w, r)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(raw)
				}))
				defer srv.Close()
				c := newClient(cipheraddr.New(srv.URL))
				status, answer, err := c.GetRequest(t.Context(), signer, "captured-request", 0)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(answer, raw) || status.State != test.state || status.DecisionMode != "per-key" ||
					status.JudgeDeciding != test.held || (status.ApproveURL != "") != test.approval ||
					(status.GrantID != nil) != test.hasGrant || len(status.Keys) != test.keys {
					t.Fatalf("status %s = %+v; raw body preserved %t", test.file, status, bytes.Equal(answer, raw))
				}
				encoded, err := json.Marshal(status)
				if err != nil {
					t.Fatal(err)
				}
				var before, after map[string]any
				if err := json.Unmarshal(raw, &before); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(encoded, &after); err != nil {
					t.Fatal(err)
				}
				// Status --json returns answer verbatim. Its typed display must also keep
				// every observed field, including the key objects' omissions and nulls.
				for field, want := range before {
					if got, present := after[field]; !present || !reflect.DeepEqual(got, want) {
						t.Errorf("%s lost %s: got %v, want %v", test.file, field, got, want)
					}
				}
				var printed bytes.Buffer
				printKeyDecisions(&printed, c.baseURL, status.Keys)
				actionable := 0
				for _, key := range status.Keys {
					if key.Actionable {
						actionable++
					}
					for _, value := range []string{key.Name, key.Approver, key.Controller, key.Result, key.Actor} {
						if value != "" && !strings.Contains(printed.String(), value) {
							t.Errorf("key display lost %q: %s", value, printed.String())
						}
					}
				}
				if actionable != test.actionable {
					t.Fatalf("actionable keys = %d, want %d", actionable, test.actionable)
				}
			})
		}
	})
	t.Run("grant-captures", func(t *testing.T) {
		for _, file := range []string{"judge-tier-mixed-operator-grants.json", "judge-tier-mixed-owner-ada-grants.json"} {
			t.Run(file, func(t *testing.T) {
				raw := readCapture(t, file)
				var grants OperatorGrants
				if err := json.Unmarshal(raw, &grants); err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal(grants)
				if err != nil {
					t.Fatal(err)
				}
				var before, after map[string]any
				if err := json.Unmarshal(raw, &before); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(encoded, &after); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(before, after) || len(grants.Grants) != 1 {
					t.Fatalf("grant decoder changed native fields: %s => %s", raw, encoded)
				}
				grant := grants.Grants[0]
				row := grantRow(cipheraddr.New("https://broker.example"), grant)
				for _, key := range grant.Keys {
					if !strings.Contains(cell(t, row, "APPROVER"), key.Name+"="+key.Approver) ||
						!strings.Contains(cell(t, row, "DECIDED_BY"), key.Name+"="+key.Actor+"("+key.Result+","+key.Controller+")") {
						t.Fatalf("grant display lost native actor or result: %v", row)
					}
				}
			})
		}
	})
}

func TestJudgeTierSettingsCaptures(t *testing.T) {
	t.Parallel()
	// judge is what each capture's judge member reads as: absent from the broker before the field.
	for file, judge := range map[string]*bool{"settings-judge-tier.json": nil, "settings-judge-tier-guidance.json": nil, "settings-judge-tier-no-runner.json": nil,
		"settings-judge-runner.json": new(true), "settings-judge-no-runner.json": new(false)} {
		t.Run(file, func(t *testing.T) {
			raw := readCapture(t, file)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/settings" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(raw)
			}))
			defer srv.Close()
			settings, err := newClient(cipheraddr.New(srv.URL)).Settings(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if (settings.Judge == nil) != (judge == nil) || judge != nil && *settings.Judge != *judge {
				t.Fatalf("capture %s reads judge as %v; want %v", file, settings.Judge, judge)
			}
			if strings.HasSuffix(file, "no-runner.json") {
				if len(settings.JudgeKeys) != 0 {
					t.Fatalf("a broker with no judge reported %+v", settings.JudgeKeys)
				}
			} else {
				if len(settings.JudgeKeys) != 4 {
					t.Fatalf("the capture's four effective judge entries changed: %+v", settings.JudgeKeys)
				}
				for name, key := range settings.JudgeKeys {
					cap, err := time.ParseDuration(key.MaxGrant)
					if err != nil || key.Tier != policy.TierJudge || key.MaxGrantSource == "" || (key.MaxGrantFrom != "source" && key.MaxGrantFrom != "profile") ||
						cap < time.Second || key.Seconds != uint32(cap/time.Second) || strings.TrimSpace(key.Guidance) == "" {
						t.Fatalf("capture %s key %s = %+v", file, name, key)
					}
				}
				for _, name := range []string{"EXAMPLE_AGENT_SOURCE", "EXAMPLE_STALE_TAG", "EXAMPLE_PROFILE_SOURCE"} {
					if _, listed := settings.JudgeKeys[name]; listed {
						t.Fatalf("unjudged or unserved source %s became a judge entry", name)
					}
				}
				for _, test := range []struct{ name, cap, source, from, origin, guidance string }{
					{"EXAMPLE_JUDGED_TOKEN", "1.5s", "", "source", "EXAMPLE_JUDGED_TOKEN", "Grant the example release job"},
					{"EXAMPLE_INHERITED_PROFILE", "15m0s", "EXAMPLE_PROFILE_SOURCE", "source", "EXAMPLE_PROFILE_SOURCE", "Grant the example profile job"},
					{"EXAMPLE_EXPLICIT_PROFILE", "10m0s", "EXAMPLE_PROFILE_SOURCE", "profile", "EXAMPLE_EXPLICIT_PROFILE", "Grant the example profile job"},
					{"EXAMPLE_AGENT_JUDGE_PROFILE", "10m0s", "EXAMPLE_AGENT_SOURCE", "profile", "EXAMPLE_AGENT_JUDGE_PROFILE", "Grant the example agent profile job"},
				} {
					key := settings.JudgeKeys[test.name]
					guidance := test.guidance
					if file == "settings-judge-tier-guidance.json" && test.name == "EXAMPLE_JUDGED_TOKEN" {
						guidance += "\ndecides: forged\r\x1b[2J"
					}
					if key.MaxGrant != test.cap || key.Source != test.source || key.MaxGrantFrom != test.from || key.MaxGrantSource != test.origin || key.Guidance != guidance {
						t.Errorf("%s effective metadata = %+v", test.name, key)
					}
				}
			}
			encoded, err := json.Marshal(settings)
			if err != nil {
				t.Fatal(err)
			}
			var before, after map[string]any
			if err := json.Unmarshal(raw, &before); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &after); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("settings fields changed on round trip: %s => %s", raw, encoded)
			}
		})
	}
}

func TestOldJudgeSettingsDoNotInventEffectivePolicy(t *testing.T) {
	t.Parallel()
	raw := readCapture(t, "settings-kinds.json")
	var settings Settings
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.JudgeKeys) == 0 {
		t.Fatal("the old capture has no judge keys")
	}
	settings.answeredBy = cipheraddr.New("https://broker.example")
	for name, key := range settings.JudgeKeys {
		if key.Tier != "" || key.MaxGrant != "" || key.MaxGrantSource != "" || key.MaxGrantFrom != "" || key.Seconds == 0 {
			t.Fatalf("old entry invented effective metadata: %+v", key)
		}
		words := whoDecides(secretView{Name: name, Tier: policy.TierHuman}, settings)
		if !strings.Contains(words, "reported by an older broker") || !strings.Contains(words, "effective cap unknown") {
			t.Fatalf("old entry described as current effective policy: %s", words)
		}
	}
}

// The default lifetimes show names beside no cap are the broker's own.
func TestShowNamesTheBrokersDefaultLifetimes(t *testing.T) {
	t.Parallel()
	if humanDefaultLifetime != requests.DefaultHumanGrantLifetime || agentDefaultLifetime != requests.DefaultGrantLifetime {
		t.Fatalf("show names %s and %s; the broker gives %s and %s", humanDefaultLifetime, agentDefaultLifetime, requests.DefaultHumanGrantLifetime, requests.DefaultGrantLifetime)
	}
}
