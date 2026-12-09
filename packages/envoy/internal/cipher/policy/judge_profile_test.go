package policy_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

func TestAJudgeProfileOfAHumanSource(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sourceName, secretType, sourceTier, tier, guidance, target, block, reason string
		narrowed, second, ownSecond, admin                                              bool
	}{
		{name: "candidate", tier: "human", guidance: "profile instruction", target: record.TargetGitHubRepository, narrowed: true, block: `"allow":[{"method":"GET","pathPrefix":"/repos/"}]`},
		{name: "guidance, no narrowing", tier: "human", guidance: "profile instruction", target: record.TargetGitHubRepository, reason: "guidance-not-candidate"},
		{name: "guidance, no target kind", tier: "human", guidance: "profile instruction", narrowed: true, block: `"allow":[{"method":"GET","pathPrefix":"/repos/"}]`, reason: "guidance-not-candidate"},
		{name: "allow", narrowed: true, block: `"allow":[{"method":"GET","pathPrefix":"/repos/"}]`},
		{name: "no narrowing", reason: "judge-profile-not-narrowed"},
		{name: "allow with no tag", block: `"allow":[{"method":"GET","pathPrefix":"/repos/"}]`, reason: policy.ReasonProfileAllowNotNarrowed},
		{name: "a second profile", narrowed: true, second: true, block: `"allow":[{"method":"GET","pathPrefix":"/repos/"}]`, reason: policy.ReasonProxyNarrowedProfiles},
		{name: "candidate second profile", tier: policy.TierHuman, narrowed: true, second: true, block: `"allow":[]`, reason: policy.ReasonProxyNarrowedProfiles},
		{name: "installation token", secretType: policy.TypeGitHubApp, block: `"github":{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"installations"}`},
		{name: "github-app source stays profile-only", secretType: policy.TypeGitHubApp, block: `"github":{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"token"}`},
		{name: "github-app candidate", tier: policy.TierHuman, secretType: policy.TypeGitHubApp, block: `"github":{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"token"}`},
		{name: "github-app dotted source keeps access words", sourceName: "github.sami", secretType: policy.TypeGitHubApp, block: `"github":{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"token"}`},
		{name: "github-app second profile", secretType: policy.TypeGitHubApp, second: true, block: `"github":{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"installations"}`, reason: policy.ReasonProxyNarrowedProfiles},
		{name: "github-installations source stays profile-only", secretType: policy.TypeGitHubInstallations, block: `"github":{"accounts":["acme"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}`},
		{name: "github-installations candidate", tier: policy.TierHuman, secretType: policy.TypeGitHubInstallations, block: `"github":{"accounts":["acme"],"permissions":{"contents":"read","metadata":"read"},"value":"token"}`},
		{name: "github-installations second profile", secretType: policy.TypeGitHubInstallations, second: true, block: `"github":{"accounts":["acme"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}`, reason: policy.ReasonProxyNarrowedProfiles},
		{name: "app JWT", secretType: policy.TypeGitHubApp, block: `"github":{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"app"}`, reason: "judge-profile-not-narrowed"},
		{name: "fewer Google scopes", secretType: policy.TypeGoogleServiceAccount, block: `"google":{"scopes":["bigquery"]}`},
		{name: "Google second profile", secretType: policy.TypeGoogleServiceAccount, second: true, block: `"google":{"scopes":["bigquery"]}`, reason: policy.ReasonProxyNarrowedProfiles},
		{name: "Google second own-name profile", secretType: policy.TypeGoogleServiceAccount, second: true, ownSecond: true, block: `"google":{"scopes":["bigquery"]}`, reason: policy.ReasonProxyNarrowedProfiles},
		{name: "all Google scopes", secretType: policy.TypeGoogleServiceAccount, block: `"google":{"scopes":["bigquery","cloud-platform"]}`, reason: "judge-profile-not-narrowed"},
		{name: "admin source", admin: true, narrowed: true, block: `"allow":[]`, reason: policy.ReasonAdminTier},
		{name: "federation source", secretType: policy.TypeAnthropicFederation, narrowed: true, block: `"allow":[]`, reason: policy.ReasonTypeHumanTier},
		{name: "no guidance", guidance: " ", narrowed: true, block: `"allow":[]`, reason: policy.ReasonGuidanceRequired},
		{name: "source guidance is not own guidance", guidance: "absent", narrowed: true, block: `"allow":[]`, reason: policy.ReasonGuidanceRequired},
		{name: "16m cap", narrowed: true, block: `"allow":[]`, reason: policy.ReasonJudgeMaxGrantRequired},
		{name: "agent profile of judge source", sourceTier: policy.TierJudge, tier: policy.TierAgent, block: `"allow":[]`, narrowed: true, reason: policy.ReasonProfileLooser},
		{name: "a judge profile with no target", target: "none", narrowed: true, block: `"allow":[]`, reason: policy.ReasonJudgeScopeNoTarget},
		{name: "a judge profile of the probe's source with no target", target: "none", narrowed: true, block: `"allow":[]`, reason: policy.ReasonJudgeScopeNoTarget},
		{name: "a judge-tier source with no target tag", sourceTier: policy.TierJudge, target: "none", reason: policy.ReasonJudgeScopeNoTarget},
		{name: "the probe with none", sourceTier: policy.TierJudge, target: "none"},
	} {
		t.Run(row.name, func(t *testing.T) {
			name := "PROFILE_SOURCE"
			if row.sourceName != "" {
				name = row.sourceName
			}
			if strings.Contains(row.name, "probe") {
				name = "AIRLOCK_JUDGE_PROBE"
			}
			tier := row.sourceTier
			if tier == "" {
				tier = policy.TierHuman
			}
			value := "stored-value"
			if row.secretType != "" {
				value = policytest.TypeValue(row.secretType)
			}
			source := policytest.TypeSecret(name, owner, tier, row.secretType, value)
			source.Tags[policy.TagGuidance] = "source instruction"
			source.Tags[policy.TagProxy] = "example"
			if row.sourceName != "" {
				source.Tags[policy.TagProxy] = "github"
			}
			source.Tags[policy.TagMaxGrant] = "1h"
			if row.narrowed {
				source.Tags[policy.TagProxyNarrowed] = policy.ProxyNarrowedTrue
			}
			if row.admin {
				source.Tags[policy.TagAdmin], source.Tags[policy.TagRequesters] = policy.AdminTrue, owner
			}
			if row.secretType == policy.TypeGoogleServiceAccount {
				source.Tags[policy.TagScopes] = "bigquery cloud-platform"
			}
			if tier == policy.TierJudge {
				source.Tags[policy.TagMaxGrant], source.Tags[policy.TagGuidance] = "15m", "source instruction"
				if row.target != "none" {
					source.Tags[policy.TagTarget] = record.TargetGitHubRepository
				}
			}
			profileTier := row.tier
			if profileTier == "" {
				profileTier = policy.TierJudge
			}
			guidance := row.guidance
			if guidance == "" {
				guidance = "profile instruction"
			}
			if profileTier == policy.TierAgent {
				guidance = ""
			}
			if guidance == "absent" {
				guidance = ""
			}
			target := row.target
			if target == "" {
				target = record.TargetGitHubRepository
			}
			if target == "none" || row.name == "guidance, no target kind" {
				target = ""
			}
			cap := "10m"
			if row.name == "16m cap" {
				cap = "16m"
			}
			encoded, _ := json.Marshal(map[string]any{"name": "PROFILE_READ", "source": name, "tier": profileTier, "maxGrant": cap, "guidance": guidance, "target": target})
			entry := strings.TrimSuffix(string(encoded), "}")
			if row.block != "" {
				entry += "," + row.block
			}
			entry += "}"
			entries := []string{entry}
			secondName := "PROFILE_OTHER"
			if row.ownSecond {
				secondName = name
			}
			if row.second {
				entries = append(entries, strings.Replace(entry, "PROFILE_READ", secondName, 1))
			}
			if row.name == "a judge-tier source with no target tag" || row.name == "the probe with none" {
				entries = nil
			}
			file := policytest.KindsFile(entries...)
			set := policytest.ProfiledCurrent(t, memory.New(source), file).Get()
			if entries == nil {
				if row.reason != "" {
					if got := set.Refused[source.Name].Reason; got != row.reason {
						t.Fatalf("source refusal = %s; want %s", got, row.reason)
					}
				} else if _, ok := set.Secrets[name]; !ok {
					t.Fatalf("probe refused: %+v", set.Refused)
				}
				return
			}
			if row.reason != "" {
				refusedProfile(t, set, "PROFILE_READ", row.reason)
				if row.second {
					refusedProfile(t, set, secondName, row.reason)
					if _, ok := set.Secrets[name]; ok {
						t.Fatal("two profiles left source served")
					}
				}
				if row.second && row.secretType == policy.TypeGitHubApp {
					refusedSecret(t, set, name, policy.ReasonGitHubAppByName)
				} else if row.second {
					refusedSecret(t, set, name, policy.ReasonProxyNarrowedProfiles)
				}
				return
			}
			got := servedProfile(t, set, "PROFILE_READ")
			if got.Tier != profileTier || got.Guidance != guidance || got.TargetKind != target {
				t.Fatalf("profile = %+v", got)
			}
			if policy.ServesGitHubTokens(row.secretType) {
				if _, ok := set.Secrets[name]; ok {
					t.Fatal("profile-only source was served by its own name")
				}
				if refusal, refused := set.Refused[policytest.ID(name)]; refused {
					t.Fatalf("valid profile-only source entered Set.Refused: %+v", refusal)
				}
				_, err := set.Evaluate(name, policy.Requester{Operator: owner})
				if row.sourceName != "" {
					if !errors.Is(err, policy.ErrProfileRefused) || !strings.Contains(err.Error(), policy.ReasonGitHubAppByName) {
						t.Fatalf("dotted App own name = %v; want its existing access-word refusal", err)
					}
					for _, word := range policy.AccessWords() {
						entry := servedProfile(t, set, name+"."+word)
						if entry.Tier != policy.TierHuman {
							t.Fatalf("access word %s changed tier to %s", word, entry.Tier)
						}
					}
				} else if !errors.Is(err, policy.ErrServedOnlyAsProfiles) {
					t.Fatalf("stored profile-only source = %v; want its existing profile-only outcome", err)
				}
			} else if tier == policy.TierHuman {
				whole, ok := set.Secrets[name]
				if !ok || whole.Tier != policy.TierHuman || whole.TargetKind != "" {
					t.Fatalf("whole source = %+v, served %t", whole, ok)
				}
			}
			p := policytest.Profiles(t, file)
			changed := policytest.Profiles(t, strings.Replace(file, "profile instruction", "different instruction", 1))
			if p.Digest("PROFILE_READ") != changed.Digest("PROFILE_READ") {
				t.Fatal("guidance changed fingerprint")
			}
			otherTarget := policytest.Profiles(t, strings.Replace(file, `"target":"`+target+`"`, `"target":"tailscale-device"`, 1))
			if target != "tailscale-device" && p.Digest("PROFILE_READ") == otherTarget.Digest("PROFILE_READ") {
				t.Fatal("target did not change fingerprint")
			}
		})
	}
	for _, tier := range []string{policy.TierJudge, policy.TierHuman} {
		name := "own-name judge-tier profile"
		if tier == policy.TierHuman {
			name = "own-name candidate profile"
		}
		t.Run(name, func(t *testing.T) {
			const sourceName = "OWNED_SOURCE"
			source := policytest.TypeSecret(sourceName, owner, policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
			source.Tags[policy.TagScopes] = "bigquery cloud-platform"
			file := policytest.KindsFile(`{"name":"OWNED_SOURCE","tier":"` + tier + `","maxGrant":"10m","guidance":"profile guidance","target":"google-project","google":{"scopes":["bigquery"]}}`)
			set := policytest.ProfiledCurrent(t, memory.New(source), file).Get()
			if refusal := set.Refused["profile:"+sourceName]; refusal.Reason != policy.ReasonJudgeProfileTakesSourceName {
				t.Fatalf("colliding profile refusal = %+v", refusal)
			}
			whole, ok := set.Secrets[sourceName]
			if !ok || whole.Tier != policy.TierHuman || whole.Profile != nil || whole.Guidance != "" || whole.TargetKind != "" {
				t.Fatalf("colliding profile changed source authority: %+v, served %t", whole, ok)
			}
			decision, err := set.Evaluate(sourceName, policy.Requester{Operator: owner})
			if err != nil || decision.Outcome != policy.Approval || decision.Approver != owner {
				t.Fatalf("whole source = %+v, %v", decision, err)
			}
			if _, judge := set.JudgeSeconds(sourceName); judge {
				t.Fatal("colliding profile gave the source judge authority")
			}
		})
	}
	for _, onlyFault := range []bool{true, false} {
		name := "own-name sole profile only name fault"
		if !onlyFault {
			name = "own-name independent narrowed refusal"
		}
		t.Run(name, func(t *testing.T) {
			const sourceName = "NARROWED_SOURCE"
			source := policytest.Proxied(policytest.Secret(sourceName, owner, policy.TierHuman, "value"), "example")
			source.Tags[policy.TagProxyNarrowed] = policy.ProxyNarrowedTrue
			source.Tags[policy.TagMaxGrant] = "15m"
			allow := ""
			if onlyFault {
				allow = `,"allow":[]`
			}
			set := policytest.ProfiledCurrent(t, memory.New(source), policytest.KindsFile(`{"name":"NARROWED_SOURCE","tier":"judge","maxGrant":"10m","guidance":"profile guidance","target":"github-repository"`+allow+`}`)).Get()
			if onlyFault {
				if refusal := set.Refused["profile:"+sourceName]; refusal.Reason != policy.ReasonJudgeProfileTakesSourceName {
					t.Fatalf("sole colliding profile refusal = %+v", refusal)
				}
				whole, ok := set.Secrets[sourceName]
				if !ok || whole.Tier != policy.TierHuman || whole.Profile != nil || whole.Guidance != "" || whole.TargetKind != "" {
					t.Fatalf("sole name fault withdrew or changed the human source: %+v, served %t", whole, ok)
				}
			} else {
				if _, ok := set.Secrets[sourceName]; ok {
					t.Fatal("name preservation bypassed the independent narrowed rule")
				}
				refusedSecret(t, set, sourceName, policy.ReasonProxyNarrowedProfiles)
				refusedProfile(t, set, sourceName, policy.ReasonProxyNarrowedProfiles)
			}
		})
	}
	t.Run("github-installations without profile", func(t *testing.T) {
		source := policytest.TypeSecret("STORED_INSTALLATIONS", owner, policy.TierHuman, policy.TypeGitHubInstallations, policytest.TypeValue(policy.TypeGitHubInstallations))
		set := policytest.ProfiledCurrent(t, memory.New(source), policytest.KindsFile()).Get()
		refusedSecret(t, set, "STORED_INSTALLATIONS", policy.ReasonGitHubInstallationsNoProfile)
		if _, ok := set.Secrets["STORED_INSTALLATIONS"]; ok {
			t.Fatal("stored tokens acquired an own-name release")
		}
	})
	t.Run("guidance excluded and empty target omitted", func(t *testing.T) {
		data, err := json.Marshal(policy.Profile{Name: "PLAIN_PROFILE", Source: "PLAIN_SOURCE", Guidance: "not authority"})
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		if _, ok := fields["guidance"]; ok {
			t.Fatal("guidance entered fingerprint form")
		}
		if _, ok := fields["target"]; ok {
			t.Fatal("empty target changed old fingerprint form")
		}
	})
}

func TestJudgeTierAzureLoginRequiresAirlockExchangeAndAzureTarget(t *testing.T) {
	t.Parallel()
	const kinds = `[{"name":"azure","hosts":["login.microsoftonline.com","management.azure.com"],"ways":["exchange"]},{"name":"wrongway","hosts":["management.azure.com"],"ways":["swap"]}]`
	for _, form := range []string{"source", "agent profile", "human profile"} {
		for _, row := range []struct {
			name, proxy, target, reason string
			admin                       bool
		}{
			{"valid", "azure", record.TargetAzureResourceGroup, "", false},
			{"without proxy", "", record.TargetAzureResourceGroup, policy.ReasonAzureLoginJudgeTier, false},
			{"unknown kind", "unknown", record.TargetAzureResourceGroup, policy.ReasonProxyKindUnknown, false},
			{"non-exchange", "wrongway", record.TargetAzureResourceGroup, policy.ReasonProxyWay, false},
			{"without target", "azure", "", policy.ReasonAzureLoginJudgeTier, false},
			{"wrong target", "azure", record.TargetGitHubRepository, policy.ReasonAzureLoginJudgeTier, false},
			{"admin", "azure", record.TargetAzureResourceGroup, policy.ReasonAdminTier, true},
		} {
			t.Run(form+"/"+row.name, func(t *testing.T) {
				tier := policy.TierJudge
				if form == "agent profile" {
					tier = policy.TierAgent
				}
				if form == "human profile" {
					tier = policy.TierHuman
				}
				source := policytest.TypeSecret("AZURE_SOURCE", owner, tier, policy.TypeAzureLogin, policytest.TypeValue(policy.TypeAzureLogin))
				source.Tags[policy.TagMaxGrant], source.Tags[policy.TagGuidance] = "15m", "source instruction"
				var entries []string
				name := "AZURE_SOURCE"
				if form == "source" {
					if row.proxy != "" {
						source.Tags[policy.TagProxy] = row.proxy
					}
					if row.target != "" {
						source.Tags[policy.TagTarget] = row.target
					}
				} else {
					name = "AZURE_PROFILE"
					entry := map[string]any{"name": name, "source": "AZURE_SOURCE", "tier": "judge", "maxGrant": "10m", "guidance": "profile instruction", "target": row.target}
					if row.proxy != "" {
						source.Tags[policy.TagProxy] = row.proxy
					}
					if form == "human profile" {
						source.Tags[policy.TagProxyNarrowed] = policy.ProxyNarrowedTrue
						entry["allow"] = []any{}
					}
					data, _ := json.Marshal(entry)
					entries = []string{string(data)}
				}
				if row.admin {
					source.Tags[policy.TagAdmin], source.Tags[policy.TagRequesters] = policy.AdminTrue, owner
				}
				p := policytest.Profiles(t, policytest.KindsFileOf(kinds, entries...))
				loader := policytest.Loader(memory.New(source))
				loader.Profiles = p
				current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				set := current.Get()
				offline, reason, _ := p.SecretOfTags("AZURE_SOURCE", memory.Source(source.Name), source.Tags)
				if form == "source" {
					if reason != row.reason || set.Refused[source.Name].Reason != row.reason {
						t.Fatalf("offline %s, load %+v; want %s", reason, set.Refused, row.reason)
					}
				} else if reason == "" {
					faults := p.ProxyFaults(p.Lookup(name), &offline)
					if row.reason == "" {
						if len(faults) != 0 {
							t.Fatalf("offline faults %+v", faults)
						}
					} else if len(faults) == 0 || faults[0].Reason != row.reason {
						t.Fatalf("offline faults %+v; want %s", faults, row.reason)
					}
					if row.reason != "" {
						refusedProfile(t, set, name, row.reason)
					}
				} else {
					// A source with an unresolved kind or forbidden admin tier is refused before profiles.
					if reason != row.reason {
						t.Fatalf("source refusal %s; want %s", reason, row.reason)
					}
					direct := policy.Secret{Name: "AZURE_SOURCE", Source: policy.TypeSource(policy.TypeAzureLogin, memory.Source(source.Name)), Owner: owner, Tier: tier, MaxGrant: 15 * time.Minute, Guidance: "source instruction", Proxy: row.proxy, ProxyNarrowed: form == "human profile", Admin: row.admin}
					if row.admin {
						direct.Requesters = owner
					}
					faults := p.ProxyFaults(p.Lookup(name), &direct)
					if len(faults) == 0 || faults[0].Reason != row.reason {
						t.Fatalf("direct profile faults %+v; want %s", faults, row.reason)
					}
				}
				if row.reason == "" {
					if _, ok := set.Secrets[name]; !ok {
						t.Fatalf("valid scope refused: %+v", set.Refused)
					}
				}
			})
		}
	}
	t.Run("agent source and human profile", func(t *testing.T) {
		source := policytest.Proxied(policytest.TypeSecret("AZURE_SOURCE", owner, policy.TierAgent, policy.TypeAzureLogin, policytest.TypeValue(policy.TypeAzureLogin)), "azure")
		set := policytest.ProfiledCurrent(t, memory.New(source), policytest.KindsFileOf(kinds, `{"name":"AZURE_PROFILE","source":"AZURE_SOURCE","tier":"human"}`)).Get()
		if set.Secrets["AZURE_PROFILE"].Tier != policy.TierHuman {
			t.Fatalf("human profile refused: %+v", set.Refused)
		}
		plain := policytest.ProfiledCurrent(t, memory.New(source), policytest.KindsFileOf(kinds)).Get()
		if plain.Secrets["AZURE_SOURCE"].Tier != policy.TierAgent {
			t.Fatalf("agent source refused: %+v", plain.Refused)
		}
	})
}

func TestJudgeTierOfflineProfileCheckParity(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, tier, guidance, cap, reason string
		profile                           bool
	}{
		{"source guidance", policy.TierJudge, "", "10m", policy.ReasonGuidanceRequired, false},
		{"source cap", policy.TierJudge, "grant", "", policy.ReasonJudgeMaxGrantRequired, false},
		{"source valid", policy.TierJudge, "grant", "10m", "", false},
		{"profile guidance", policy.TierAgent, "", "10m", policy.ReasonGuidanceRequired, true},
		{"profile cap", policy.TierAgent, "grant", "", policy.ReasonJudgeMaxGrantRequired, true},
		{"profile valid", policy.TierAgent, "grant", "10m", "", true},
		{"no narrowing", policy.TierHuman, "grant", "10m", "judge-profile-not-narrowed", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := policytest.Proxied(policytest.Secret("CHECK_SOURCE", owner, row.tier, "value"), "example")
			source.Tags[policy.TagGuidance] = row.guidance
			if row.cap != "" {
				source.Tags[policy.TagMaxGrant] = row.cap
			}
			if row.tier == policy.TierJudge {
				source.Tags[policy.TagTarget] = record.TargetGitHubRepository
			}
			var entries []string
			if row.profile {
				data, _ := json.Marshal(map[string]string{"name": "CHECK_PROFILE", "source": "CHECK_SOURCE", "tier": "judge", "target": record.TargetGitHubRepository, "guidance": row.guidance})
				entries = []string{string(data)}
			}
			file := policytest.KindsFile(entries...)
			p := policytest.Profiles(t, file)
			set := policytest.ProfiledCurrent(t, memory.New(source), file).Get()
			offline, reason, _ := p.SecretOfTags("CHECK_SOURCE", memory.Source(source.Name), source.Tags)
			if !row.profile {
				if reason != row.reason || set.Refused[source.Name].Reason != row.reason {
					t.Fatalf("source offline=%s, load=%+v; want %s", reason, set.Refused, row.reason)
				}
				return
			}
			if reason != "" {
				t.Fatalf("profile source refused: %s", reason)
			}
			faults := p.ProxyFaults(p.Lookup("CHECK_PROFILE"), &offline)
			if row.reason == "" {
				if len(faults) != 0 {
					t.Fatalf("valid profile faults %+v", faults)
				}
				servedProfile(t, set, "CHECK_PROFILE")
			} else {
				refusedProfile(t, set, "CHECK_PROFILE", row.reason)
				if len(faults) == 0 || faults[0].Reason != row.reason {
					t.Fatalf("profile faults %+v; want %s", faults, row.reason)
				}
			}
		})
	}
}
