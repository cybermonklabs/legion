package policy_test

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

func judgeSource(tier string) memory.Secret {
	s := policytest.Secret("JUDGED_KEY", owner, tier, "v")
	s.Tags[policy.TagGuidance] = "grant for the release job"
	s.Tags[policy.TagMaxGrant] = "15m"
	return s
}

func TestJudgeTierRequiresGuidanceAndExplicitCap(t *testing.T) {
	for _, c := range []struct {
		name, field, value, reason string
		absent                     bool
	}{
		{"guidance-absent", "guidance", "", "guidance-required", true},
		{"guidance-empty", "guidance", "", "guidance-required", false},
		{"guidance-whitespace", "guidance", " \t\n\u2003\u00a0", "guidance-required", false},
		// A format character (category Cf) renders as nothing, so guidance of only such
		// characters, or of them and white space, is blank; beside visible text it is guidance.
		{"guidance-zero-width-space", "guidance", "\u200b", "guidance-required", false},
		{"guidance-byte-order-mark", "guidance", "\ufeff", "guidance-required", false},
		{"guidance-word-joiner", "guidance", "\u2060", "guidance-required", false},
		{"guidance-format-and-spaces", "guidance", " \u200b\t\ufeff\u00a0\u2060\n\u2003", "guidance-required", false},
		// A control character (category Cc) shows as nothing or acts on the terminal or page that
		// shows it, so guidance of only such characters, or of them and white space, is blank too.
		{"guidance-escape", "guidance", "\x1b", "guidance-required", false},
		{"guidance-nul", "guidance", "\x00", "guidance-required", false},
		{"guidance-delete", "guidance", "\x7f", "guidance-required", false},
		{"guidance-controls-and-spaces", "guidance", " \x1b\t\x00\u2003\x7f\n\u00a0", "guidance-required", false},
		{"guidance-controls-beside-text", "guidance", "\x1bgrant\x00 for the release job\x7f", "", false},
		{"guidance-format-beside-text", "guidance", "\u200bgrant\u2060 for the release job\ufeff", "", false},
		{"guidance-2000", "guidance", strings.Repeat("é", 2000), "", false},
		{"guidance-2001", "guidance", strings.Repeat("é", 2001), "guidance-too-long", false},
		{"guidance-2000-and-a-format-character", "guidance", strings.Repeat("é", 2000) + "\u200b", "guidance-too-long", false},
		{"cap-absent", "max-grant", "", "judge-max-grant-required", true},
		{"cap-malformed", "max-grant", "private-rejected-duration", "max-grant-malformed", false},
		{"cap-zero", "max-grant", "0s", "max-grant-malformed", false},
		{"cap-subsecond", "max-grant", "999ms", "max-grant-malformed", false},
		{"cap-1s", "max-grant", "1s", "", false},
		{"cap-1.5s", "max-grant", "1.5s", "", false},
		{"cap-10m", "max-grant", "10m", "", false},
		{"cap-15m", "max-grant", "15m", "", false},
		{"cap-15m1s", "max-grant", "15m1s", "judge-max-grant-required", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := judgeSource("judge")
			if c.absent {
				delete(s.Tags, c.field)
			} else {
				s.Tags[c.field] = c.value
			}
			set, err := policytest.Loader(memory.New(s)).Load(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if c.reason != "" {
				r := set.Refused[policytest.ID("JUDGED_KEY")]
				if r.Reason != c.reason {
					t.Fatalf("refusal = %+v; want %s for %s", r, c.reason, c.field)
				}
				if strings.Contains(r.Detail, "private-rejected") || strings.Contains(r.Detail, "é") {
					t.Fatalf("refusal echoes rejected text: %+v", r)
				}
				return
			}
			got, ok := set.Secrets["JUDGED_KEY"]
			if !ok || got.Tier != "judge" || got.Guidance != s.Tags[policy.TagGuidance] {
				t.Fatalf("served = %+v, refusals %+v", got, set.Refused)
			}
			cap, _ := time.ParseDuration(s.Tags[policy.TagMaxGrant])
			if seconds, eligible := set.JudgeSeconds("JUDGED_KEY"); !eligible || seconds != uint32(cap/time.Second) || got.MaxGrant != cap {
				t.Fatalf("JudgeSeconds = %d, %t, max-grant %s; want %s", seconds, eligible, got.MaxGrant, cap)
			}
		})
	}
}

func TestServiceOwnedApprovalTierIsRefused(t *testing.T) {
	for _, tier := range []string{"human", "judge"} {
		t.Run("source-"+tier, func(t *testing.T) {
			s := judgeSource(tier)
			s.Tags[policy.TagOwner] = daemonService
			set, err := policytest.Loader(memory.New(s), daemonService).Load(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got := set.Refused[policytest.ID("JUDGED_KEY")]; got.Reason != policy.ReasonServiceOwnerHumanTier {
				t.Fatalf("refusal = %+v; want service-owned approval tier refused", got)
			}
		})
		t.Run("profile-"+tier, func(t *testing.T) {
			s := judgeSource("agent")
			s.Tags[policy.TagOwner] = daemonService
			cur, _ := profiled(t, []memory.Secret{s}, `{"name":"JUDGED_PROFILE","source":"JUDGED_KEY","tier":"`+tier+`","proxy":"example"}`)
			refusedProfile(t, cur.Get(), "JUDGED_PROFILE", policy.ReasonServiceOwnerHumanTier)
		})
	}
}

func TestAJudgeTierAzureLoginKeyIsRefused(t *testing.T) {
	for _, form := range []string{"source", "profile", "agent-source"} {
		t.Run(form, func(t *testing.T) {
			s := policytest.Proxied(policytest.TypeSecret("AZURE_KEY", owner, "agent", policy.TypeAzureLogin, policytest.TypeValue(policy.TypeAzureLogin)), "azure")
			s.Tags[policy.TagGuidance], s.Tags[policy.TagMaxGrant] = "grant the deployment", "10m"
			var profiles []string
			if form == "source" {
				s.Tags[policy.TagTier] = "judge"
			}
			if form == "profile" {
				profiles = append(profiles, `{"name":"AZURE_PROFILE","source":"AZURE_KEY","tier":"judge"}`)
			}
			file := policytest.KindsFileOf(`[{"name":"azure","hosts":["login.microsoftonline.com","management.azure.com"],"headers":["Authorization"],"ways":["exchange"]}]`, profiles...)
			cur := policytest.ProfiledCurrent(t, memory.New(s), file)
			set := cur.Get()
			p := policytest.Profiles(t, file)
			offline, offlineReason, _ := p.SecretOfTags("AZURE_KEY", memory.Source(s.Name), s.Tags)
			switch form {
			case "source":
				if got := set.Refused[policytest.ID("AZURE_KEY")]; got.Reason != "azure-login-judge-tier" {
					t.Fatalf("refusal = %+v; want Azure-specific judge refusal", got)
				}
				if offlineReason != "azure-login-judge-tier" {
					t.Fatalf("offline Azure source refusal = %s; want Azure-specific judge refusal", offlineReason)
				}
			case "profile":
				refusedProfile(t, set, "AZURE_PROFILE", "azure-login-judge-tier")
				faults := p.ProxyFaults(p.Lookup("AZURE_PROFILE"), &offline)
				if offlineReason != "" || len(faults) != 1 || faults[0].Reason != "azure-login-judge-tier" {
					t.Fatalf("offline Azure profile = %s, %+v; want only the Azure-specific judge refusal", offlineReason, faults)
				}
			case "agent-source":
				if got, ok := set.Secrets["AZURE_KEY"]; !ok || got.Tier != policy.TierAgent || len(set.Refused) != 0 {
					t.Fatalf("agent Azure source = %+v; refused %+v", got, set.Refused)
				}
				if offlineReason != "" {
					t.Fatalf("offline agent Azure source refused: %s", offlineReason)
				}
			}
		})
	}
}

func TestNumericJudgeTagIsIgnoredByTheLoader(t *testing.T) {
	for _, tier := range []string{"agent", "human"} {
		for _, value := range []string{"900", "0", "malformed", "", "-1"} {
			t.Run(tier+"-"+value, func(t *testing.T) {
				s := policytest.Secret("STALE_KEY", owner, tier, "v")
				s.Tags["judge"] = value
				s.Tags[policy.TagGuidance] = "guidance alone chooses nothing"
				set, err := policytest.Loader(memory.New(s)).Load(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if got, ok := set.Secrets["STALE_KEY"]; !ok || got.Tier != tier {
					t.Fatalf("source = %+v; refused %+v", got, set.Refused)
				}
				if seconds, eligible := set.JudgeSeconds("STALE_KEY"); eligible || seconds != 0 {
					t.Fatalf("stale numeric tag selects judge: %d, %t", seconds, eligible)
				}
			})
		}
	}
}

func TestJudgeTierAuthorityExcludesGuidance(t *testing.T) {
	version := func(tags map[string]string) string {
		t.Helper()
		s := judgeSource("judge")
		maps.Copy(s.Tags, tags)
		set, err := policytest.Loader(memory.New(s)).Load(context.Background())
		if err != nil || len(set.Refused) != 0 {
			t.Fatalf("Load: %v; refused %+v", err, set.Refused)
		}
		return set.Version
	}
	base := version(nil)
	if version(map[string]string{policy.TagGuidance: "another valid instruction"}) != base {
		t.Error("guidance moved Version")
	}
	if version(map[string]string{policy.TagMaxGrant: "10m"}) == base {
		t.Error("cap did not move Version")
	}
	if version(map[string]string{policy.TagTier: "human"}) == base {
		t.Error("tier did not move Version")
	}
	for form, row := range map[string]string{
		"kind":   `{"name":"JUDGE_PROFILE","source":"JUDGED_KEY","proxy":"example"}`,
		"legacy": `{"name":"JUDGE_PROFILE","source":"JUDGED_KEY","proxy":{"hosts":["api.example.com"]}}`,
	} {
		t.Run(form, func(t *testing.T) {
			read := func(tags map[string]string) policy.Secret {
				t.Helper()
				s := judgeSource("judge")
				maps.Copy(s.Tags, tags)
				file := policytest.KindsFile(row)
				if form == "legacy" {
					file = policytest.ProfilesFile(row)
				}
				cur := policytest.ProfiledCurrent(t, memory.New(s), file)
				return servedProfile(t, cur.Get(), "JUDGE_PROFILE")
			}
			before := read(nil)
			if got := read(map[string]string{policy.TagGuidance: "another instruction"}); got.ProfileDigest != before.ProfileDigest {
				t.Error("guidance moved profile authority")
			}
			for _, edit := range []map[string]string{{policy.TagTier: "human"}, {policy.TagMaxGrant: "10m"}} {
				if got := read(edit); got.ProfileDigest == before.ProfileDigest {
					t.Errorf("%v did not move effective profile authority", edit)
				}
			}
		})
	}
}

func TestJudgeTierOfflineProfileCheckParity(t *testing.T) {
	for _, c := range []struct{ name, tier, guidance, cap, profile, reason string }{
		{"source-guidance", "judge", "", "10m", "", "guidance-required"},
		{"source-cap", "judge", "grant", "", "", "judge-max-grant-required"},
		{"source-valid", "judge", "grant", "10m", "", ""},
		{"profile-guidance", "agent", "", "10m", `"tier":"judge"`, "guidance-required"},
		{"profile-cap", "agent", "grant", "", `"tier":"judge"`, "judge-max-grant-required"},
		{"profile-valid", "agent", "grant", "10m", `"tier":"judge"`, ""},
		{"profile-widening", "human", "grant", "10m", `"tier":"judge"`, policy.ReasonProfileLooser},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := policytest.Proxied(policytest.Secret("CHECK_SOURCE", appOwner, c.tier, "v"), "example")
			s.Tags[policy.TagGuidance] = c.guidance
			if c.cap != "" {
				s.Tags[policy.TagMaxGrant] = c.cap
			}
			var rows []string
			if c.profile != "" {
				rows = append(rows, `{"name":"CHECK_PROFILE","source":"CHECK_SOURCE",`+c.profile+`}`)
			}
			p := policytest.Profiles(t, policytest.KindsFile(rows...))
			loader := policytest.Loader(memory.New(s))
			loader.Profiles = p
			cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			set := cur.Get()
			source, reason, detail := p.SecretOfTags("CHECK_SOURCE", memory.Source(s.Name), s.Tags)
			if c.profile == "" {
				if got := set.Refused[s.Name]; reason != c.reason || reason != got.Reason || detail != got.Detail {
					t.Fatalf("offline source refusal = %s, %s; load = %+v; want %s", reason, detail, got, c.reason)
				}
				if reason == "" && (source.Tier != c.tier || source.MaxGrant != 10*time.Minute || source.Guidance != c.guidance) {
					t.Fatalf("offline source policy = %+v", source)
				}
				return
			}
			if reason != "" {
				t.Fatalf("offline source refused: %s, %s", reason, detail)
			}
			faults := p.ProxyFaults(p.Lookup("CHECK_PROFILE"), &source)
			if c.reason == "" {
				if len(faults) != 0 {
					t.Fatalf("offline valid profile faults = %+v", faults)
				}
				servedProfile(t, set, "CHECK_PROFILE")
			} else {
				got := refusedProfile(t, set, "CHECK_PROFILE", c.reason)
				if len(faults) == 0 || faults[0].Reason != got.Reason || faults[0].Detail != got.Detail {
					t.Fatalf("offline faults = %+v; load = %+v", faults, got)
				}
			}
		})
	}
}

func TestGuidanceAloneDoesNotSelectJudge(t *testing.T) {
	for _, tier := range []string{policy.TierAgent, policy.TierHuman} {
		s := judgeSource(tier)
		set, err := policytest.Loader(memory.New(s)).Load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := set.Secrets["JUDGED_KEY"]; !ok {
			t.Fatalf("guidance-only source refused: %+v", set.Refused)
		}
		if seconds, eligible := set.JudgeSeconds("JUDGED_KEY"); eligible || seconds != 0 {
			t.Fatalf("guidance alone selects judge: %d, %t", seconds, eligible)
		}
	}
}

// TestAHumanProfileKeepsItsFingerprintWhenOnlyItsSourceTierMovesToOrFromJudge: a human-tier
// profile's authority is its own tier and its cap, and the judge never decides it. When its
// source's tier moves to or from judge while the profile's effective tier, cap, owner,
// requesters and kind stay the same, the profile's fingerprint (Secret.ProfileDigest, which a
// request freezes and each release compares) stays the same, so no live person-approved grant
// of the profile ends over a change that does not affect it.
func TestAHumanProfileKeepsItsFingerprintWhenOnlyItsSourceTierMovesToOrFromJudge(t *testing.T) {
	read := func(t *testing.T, sourceTier string) policy.Secret {
		t.Helper()
		// The same guidance and the same 15m cap on every tier, so only the tier moves.
		s := judgeSource(sourceTier)
		file := policytest.KindsFile(`{"name":"HUMAN_PROFILE","source":"JUDGED_KEY","tier":"human","proxy":"example"}`)
		cur := policytest.ProfiledCurrent(t, memory.New(s), file)
		return servedProfile(t, cur.Get(), "HUMAN_PROFILE")
	}
	for _, c := range []struct{ from, to string }{
		{policy.TierHuman, policy.TierJudge},
		{policy.TierAgent, policy.TierJudge},
		{policy.TierJudge, policy.TierHuman},
		{policy.TierJudge, policy.TierAgent},
	} {
		t.Run(c.from+"-to-"+c.to, func(t *testing.T) {
			before, after := read(t, c.from), read(t, c.to)
			if before.Tier != policy.TierHuman || after.Tier != policy.TierHuman || before.MaxGrant != after.MaxGrant ||
				before.Owner != after.Owner || before.Requesters != after.Requesters || before.Proxy != after.Proxy {
				t.Fatalf("fixture: the profile's effective policy moved: %+v -> %+v", before, after)
			}
			if after.ProfileDigest != before.ProfileDigest {
				t.Fatalf("source tier %s -> %s moved HUMAN_PROFILE's fingerprint %s -> %s; its tier (human) and cap (%s) did not change, so its live grants must not end",
					c.from, c.to, before.ProfileDigest, after.ProfileDigest, after.MaxGrant)
			}
		})
	}
}
