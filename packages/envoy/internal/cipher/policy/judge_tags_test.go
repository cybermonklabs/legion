package policy_test

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

func judgeSource(tier string) memory.Secret {
	s := policytest.Secret("JUDGED_KEY", owner, tier, "v")
	s.Tags[policy.TagGuidance] = "grant for the release job"
	s.Tags[policy.TagMaxGrant] = "15m"
	s.Tags[policy.TagTarget] = record.TargetGitHubRepository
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
		{"guidance-2000", "guidance", strings.Repeat("é", 2000), "", false},
		{"guidance-2001", "guidance", strings.Repeat("é", 2001), "guidance-too-long", false},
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
		"kind":   `{"name":"JUDGE_PROFILE","source":"JUDGED_KEY","proxy":"example","target":"github-repository"}`,
		"legacy": `{"name":"JUDGE_PROFILE","source":"JUDGED_KEY","target":"github-repository","proxy":{"hosts":["api.example.com"]}}`,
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

// Profiles keep the source identity but declare their own target and guidance.
func TestAProfileTakesItsSourcesJudgeAndGuidance(t *testing.T) {
	source := policytest.Judged(policytest.Secret("RELEASE_PAT", owner, policy.TierHuman, "v"), 600, "source instruction")
	set := policytest.ProfiledCurrent(t, memory.New(source), policytest.KindsFile(
		`{"name": "RELEASE_READ", "source": "RELEASE_PAT", "proxy": "github", "guidance":"grant for the release job", "target":"azure-resource-group"}`,
	)).Get()
	profile, served := set.Secrets["RELEASE_READ"]
	if !served {
		t.Fatalf("RELEASE_READ was not served: %+v", set.Refused)
	}
	if seconds, judged := set.JudgeSeconds("RELEASE_READ"); seconds != 600 || !judged || profile.Guidance != "grant for the release job" || profile.TargetKind != record.TargetAzureResourceGroup {
		t.Errorf("RELEASE_READ is judged %d, %v with guidance %q and target kind %q; want its source's 600 seconds, guidance and kind", seconds, judged, profile.Guidance, profile.TargetKind)
	}
}

// TestAJudgeTierKeyDeclaresItsTargetKind: a key the judge decides declares the kind of target a
// request for it names (R12), in its target tag, one of record.TargetKinds. The loader refuses a
// judge-tier key with no target tag (judge-scope-no-target) and a target tag of any other value
// (target-malformed), but for AIRLOCK_JUDGE_PROBE and DATADOG_DISPATCH_RUM_READ, each by its own
// name alone, which it serves with no kind. A key the judge does not decide, an administrator's
// with a judge tag among them, needs none, and keeps a kind it declares; a profile takes its
// source's kind.
func TestAJudgeTierKeyDeclaresItsTargetKind(t *testing.T) {
	judged := func(name, target string) memory.Secret {
		s := policytest.Judged(policytest.Secret(name, owner, policy.TierHuman, "v"), 600, "grant")
		delete(s.Tags, policy.TagTarget)
		if target != "" {
			s.Tags[policy.TagTarget] = target
		}
		return s
	}
	admin := policytest.ListedSecret("ADMIN_JUDGED", owner, policy.TierHuman, owner, "v")
	admin.Tags[policy.TagAdmin], admin.Tags[policy.TagMaxGrant] = policy.AdminTrue, "1h"
	kinded := policytest.Secret("PERSON_KINDED", owner, policy.TierHuman, "v")
	kinded.Tags[policy.TagTarget] = record.TargetTailscaleDevice
	unknown := policytest.Secret("PERSON_UNKNOWN_KIND", owner, policy.TierHuman, "v")
	unknown.Tags[policy.TagTarget] = "aws-account"
	empty := judged("JUDGED_EMPTY_KIND", "")
	empty.Tags[policy.TagTarget] = ""
	store := memory.New(
		judged("JUDGED_NO_TARGET", ""),
		judged("JUDGED_UNKNOWN_KIND", "github"),
		empty,
		judged("JUDGED_GITHUB", record.TargetGitHubRepository),
		judged("JUDGED_AZURE", record.TargetAzureResourceGroup),
		judged("JUDGED_GOOGLE", record.TargetGoogleProject),
		judged("JUDGED_TAILSCALE", record.TargetTailscaleDevice),
		judged("AIRLOCK_JUDGE_PROBE", ""),
		judged("DATADOG_DISPATCH_RUM_READ", ""),
		judged("GOOGLE_SOURCE", record.TargetGoogleProject),
		admin, kinded, unknown,
	)
	set := policytest.ProfiledCurrent(t, store, policytest.KindsFile(
		`{"name": "GOOGLE_READ", "source": "GOOGLE_SOURCE", "proxy": "github", "target":"google-project"}`,
	)).Get()
	wantRefused := map[string]policy.Refusal{
		policytest.ID("JUDGED_NO_TARGET"):    {Reason: policy.ReasonJudgeScopeNoTarget, Owner: owner},
		policytest.ID("JUDGED_UNKNOWN_KIND"): {Reason: policy.ReasonTargetMalformed, Owner: owner},
		policytest.ID("JUDGED_EMPTY_KIND"):   {Reason: policy.ReasonTargetMalformed, Owner: owner},
		policytest.ID("PERSON_UNKNOWN_KIND"): {Reason: policy.ReasonTargetMalformed, Owner: owner},
	}
	if !maps.Equal(set.Refused, wantRefused) {
		t.Errorf("Load refused\n%+v\nwant\n%+v", set.Refused, wantRefused)
	}
	for name, kind := range map[string]string{
		"JUDGED_GITHUB": record.TargetGitHubRepository, "JUDGED_AZURE": record.TargetAzureResourceGroup,
		"JUDGED_GOOGLE": record.TargetGoogleProject, "JUDGED_TAILSCALE": record.TargetTailscaleDevice,
		"GOOGLE_READ": record.TargetGoogleProject, "PERSON_KINDED": record.TargetTailscaleDevice,
		"AIRLOCK_JUDGE_PROBE": "", "DATADOG_DISPATCH_RUM_READ": "", "ADMIN_JUDGED": "",
	} {
		if secret, served := set.Secrets[name]; !served || secret.TargetKind != kind {
			t.Errorf("%s served %v with target kind %q; want it served with %q", name, served, secret.TargetKind, kind)
		}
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
