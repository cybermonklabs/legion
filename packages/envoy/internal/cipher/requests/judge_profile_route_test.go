package requests

import (
	"crypto/ecdsa"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

func narrowedHumanFixture(t *testing.T, tier string) (*Machine, string, *ecdsa.PrivateKey) {
	t.Helper()
	m, enr, key, _ := newFixture(t)
	source := policytest.Proxied(policytest.Secret("PERSON_SOURCE", fixtureOperator, policy.TierHuman, "person-source-token"), "github")
	source.Tags[policy.TagProxyNarrowed], source.Tags[policy.TagMaxGrant] = policy.ProxyNarrowedTrue, "15m"
	fixtureStore(m).Put(source)
	rollProfiles(t, m, policytest.KindsFile(`{"name":"PERSON_READ","source":"PERSON_SOURCE","tier":"`+tier+`","maxGrant":"10m","guidance":"grant the issue's status write","target":"github-repository","allow":[{"method":"POST","pathPrefix":"/repos/"}]}`))
	m.JudgeRemote = true
	m.AirlockProxyURL, m.ProxyRoots = testProxyURL, func() string { return testCACertificate }
	return m, enr, key
}

func TestTheSourceOfANarrowedJudgeProfileStaysWithItsPerson(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, tier, ask string
		held            bool
	}{
		{"source beside judge", policy.TierJudge, "PERSON_SOURCE", false},
		{"judge profile", policy.TierJudge, "PERSON_READ", true},
		{"source beside candidate", policy.TierHuman, "PERSON_SOURCE", false},
		{"candidate", policy.TierHuman, "PERSON_READ", false},
		{"source after failed replay", policy.TierHuman, "PERSON_SOURCE", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, enr, key := narrowedHumanFixture(t, row.tier)
			whole, ok := m.Policy.Get().Secrets["PERSON_SOURCE"]
			if !ok || whole.Tier != policy.TierHuman || whole.TargetKind != "" {
				t.Fatalf("source = %+v, served %t", whole, ok)
			}
			if _, judge := m.Policy.Get().JudgeSeconds("PERSON_SOURCE"); judge {
				t.Fatal("source inherited judge tier")
			}
			var locations []string
			if row.ask == "PERSON_READ" {
				locations = []string{policytest.JudgedTarget}
			}
			req, err := m.Create(t.Context(), enr, signAzureReleaseRequest(t, m, key, row.ask, locations...), "")
			if err != nil || req.State != "pending" || req.RecordID == nil || req.JudgeDeciding != row.held {
				t.Fatalf("Create = %+v, %v; held %t", req, err, row.held)
			}
			held := heldRecords(t, m)
			if row.held {
				if len(held) != 1 || held[0].RequestID != req.ID {
					t.Fatalf("judge held %+v", held)
				}
			} else if len(held) != 0 {
				t.Fatalf("owner request reached judge: %+v", held)
			}
			if !row.held && (req.Approver == nil || *req.Approver != fixtureOperator) {
				t.Fatalf("owner request = %+v", req)
			}
		})
	}
	for _, row := range []struct {
		secretType, sourceName string
	}{
		{policy.TypeGitHubApp, "PERSON_APP"},
		{policy.TypeGitHubInstallations, "PERSON_APP"},
		{policy.TypeGitHubApp, "github." + strings.Split(fixtureOperator, "@")[0]},
	} {
		secretType := row.secretType
		dotted := row.sourceName != "PERSON_APP"
		rowName := secretType + " source stays profile-only"
		tiers := []string{policy.TierJudge, policy.TierHuman}
		if dotted {
			rowName = "github-app dotted source keeps access words"
			tiers = tiers[:1]
		}
		t.Run(rowName, func(t *testing.T) {
			for _, tier := range tiers {
				t.Run(tier, func(t *testing.T) {
					m, enr, key, _ := newFixture(t)
					source := policytest.TypeSecret(row.sourceName, fixtureOperator, policy.TierHuman, secretType, policytest.TypeValue(secretType))
					source.Tags[policy.TagMaxGrant] = "15m"
					fixtureStore(m).Put(source)
					rollProfiles(t, m, policytest.KindsFile(`{"name":"PERSON_APP_READ","source":"`+row.sourceName+`","tier":"`+tier+`","maxGrant":"10m","guidance":"grant the repository read","target":"github-repository","github":{"accounts":["acme"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}}`))
					m.JudgeRemote = true
					stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 7}, Permissions: map[string]map[string]string{"acme": {"contents": "read", "metadata": "read"}}})
					service := standServiceForCandidate(t, stand)
					if secretType == policy.TypeGitHubApp {
						m.Minters = map[string]Minter{secretType: secrets.GitHubApp{Base: service.URL()}.Mint}
					} else {
						m.Minters = map[string]Minter{secretType: (secrets.GitHubInstallations{}).Mint}
					}
					_, err := m.Create(t.Context(), enr, signAzureReleaseRequest(t, m, key, row.sourceName), "")
					if dotted {
						if !errors.Is(err, policy.ErrProfileRefused) || !strings.Contains(err.Error(), policy.ReasonGitHubAppByName) {
							t.Fatalf("dotted App request = %v", err)
						}
						for _, word := range policy.AccessWords() {
							wordName := row.sourceName + "." + word
							entry, served := m.Policy.Get().Secrets[wordName]
							if !served || entry.Tier != policy.TierHuman {
								t.Fatalf("access word %s = %+v, served %t", wordName, entry, served)
							}
							if _, judged := m.judgeKey(m.Policy.Get(), wordName); judged {
								t.Fatalf("access word %s entered the judge tier", wordName)
							}
						}
					} else if !errors.Is(err, policy.ErrServedOnlyAsProfiles) {
						t.Fatalf("stored profile-only source request = %v", err)
					}
					if refusal, refused := m.Policy.Get().Refused[policytest.ID(row.sourceName)]; refused {
						t.Fatalf("valid profile-only source entered Set.Refused: %+v", refusal)
					}
					if len(heldRecords(t, m)) != 0 || len(service.Requests()) != 0 {
						t.Fatal("profile-only source reached judge or minter")
					}
					if source.Tags[policy.TagTier] != policy.TierHuman || source.Tags[policy.TagTarget] != "" {
						t.Fatal("source tags were widened")
					}
					target := "https://github.com/acme/widgets"
					if secretType == policy.TypeGitHubInstallations {
						target = "https://github.com/acme"
					}
					req, err := m.Create(t.Context(), enr, signAzureReleaseRequest(t, m, key, "PERSON_APP_READ", target), "")
					if err != nil || req.State != "pending" || req.JudgeDeciding != (tier == policy.TierJudge) {
						t.Fatalf("narrowed profile = %+v, %v", req, err)
					}
					if tier == policy.TierHuman && len(heldRecords(t, m)) != 0 {
						t.Fatal("candidate entered the model's held answer")
					}
				})
			}
		})
	}
	for _, tier := range []string{policy.TierJudge, policy.TierHuman} {
		name := "own-name judge-tier profile"
		if tier == policy.TierHuman {
			name = "own-name candidate profile"
		}
		t.Run(name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			source := policytest.TypeSecret("OWNED_SOURCE", fixtureOperator, policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
			source.Tags[policy.TagScopes] = "bigquery cloud-platform"
			fixtureStore(m).Put(source)
			rollProfiles(t, m, policytest.KindsFile(`{"name":"OWNED_SOURCE","tier":"`+tier+`","maxGrant":"10m","guidance":"profile guidance","target":"google-project","google":{"scopes":["bigquery"]}}`))
			m.JudgeRemote = true
			if got := m.Policy.Get().Refused["profile:OWNED_SOURCE"].Reason; got != policy.ReasonJudgeProfileTakesSourceName {
				t.Fatalf("own-name profile refusal = %s", got)
			}
			whole := m.Policy.Get().Secrets["OWNED_SOURCE"]
			if whole.Tier != policy.TierHuman || whole.Profile != nil || whole.Guidance != "" || whole.TargetKind != "" {
				t.Fatalf("whole source = %+v", whole)
			}
			req, err := m.Create(t.Context(), enr, signAzureReleaseRequest(t, m, key, "OWNED_SOURCE"), "")
			if err != nil || req.State != "pending" || req.JudgeDeciding || req.Approver == nil || *req.Approver != fixtureOperator || len(heldRecords(t, m)) != 0 {
				t.Fatalf("own-name source request = %+v, %v", req, err)
			}
		})
	}
}

func TestACandidateProfileReachesItsPersonWithNoModelCall(t *testing.T) {
	t.Parallel()
	m, enr, key := narrowedHumanFixture(t, policy.TierHuman)
	req, err := m.Create(t.Context(), enr, signAzureReleaseRequest(t, m, key, "PERSON_READ", policytest.JudgedTarget), "")
	if err != nil || req.State != "pending" || req.JudgeDeciding || req.RecordID == nil {
		t.Fatalf("candidate = %+v, %v", req, err)
	}
	if len(heldRecords(t, m)) != 0 {
		t.Fatal("candidate entered model's held answer")
	}
	if _, ok := m.judgeKey(m.Policy.Get(), "PERSON_READ"); ok {
		t.Fatal("candidate has judge authority")
	}
	scope, err := m.JudgeScope(t.Context(), "PERSON_READ")
	if err != nil || scope.Tier != policy.TierHuman || scope.Guidance != "grant the issue's status write" {
		t.Fatalf("candidate scope = %+v, %v", scope, err)
	}
	if _, err := m.ApplyDecision(t.Context(), *req.RecordID, true, fixtureOperator); err != nil {
		t.Fatal(err)
	}
}

func TestACandidateRequestNamesItsTarget(t *testing.T) {
	t.Parallel()
	m, enr, key := narrowedHumanFixture(t, policy.TierHuman)
	if _, err := m.Create(t.Context(), enr, signAzureReleaseRequest(t, m, key, "PERSON_READ"), ""); !errors.Is(err, ErrTargetRequired) || !strings.Contains(err.Error(), "target-required") {
		t.Fatalf("targetless candidate = %v", err)
	}
	req, err := m.Create(t.Context(), enr, signAzureReleaseRequest(t, m, key, "PERSON_READ", policytest.JudgedTarget), "")
	if err != nil || req.RecordID == nil {
		t.Fatalf("targeted candidate = %+v, %v", req, err)
	}
	dec, err := m.ApplyDecision(t.Context(), *req.RecordID, true, fixtureOperator)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("approve candidate = %+v, %v", dec, err)
	}
	release, err := m.Values(t.Context(), dec.GrantID, enr, ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values = %+v, %v", release, err)
	}
	connection, err := m.AirlockConnection(t.Context(), release.Airlock.Names["PERSON_READ"].Slots[SlotValue])
	if err != nil {
		t.Fatal(err)
	}
	values, _, err := m.AirlockValues(t.Context(), dec.GrantID)
	if err != nil {
		t.Fatal(err)
	}
	want := &proxyrules.Target{Kind: record.TargetGitHubRepository, Resources: []string{"acme-org/widgets"}}
	if connection.Judged || !reflect.DeepEqual(values["PERSON_READ"].Target, want) || connection.Names["PERSON_READ"].TargetKind != want.Kind {
		t.Fatalf("candidate projections = %+v / %+v", connection, values)
	}
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Logins: map[string]string{"person-source-token": "acme-org"}})
	service := standServiceForCandidate(t, stand)
	for _, repo := range []string{"widgets", "gadgets"} {
		path := "/repos/acme-org/" + repo + "/statuses/" + proxyrulestest.GitHubCommitSHA
		request := &proxyrules.Request{ConnectHost: "api.github.com", ConnectPort: 443, SNI: "api.github.com", HostHeader: "api.github.com", Method: http.MethodPost, Path: path, RawPath: path}
		_, _, why := proxyrules.Admit(m.Policy.Get().ProxyRules(), proxyrules.Grant{Secret: "PERSON_READ", Placeholder: "placeholder", Target: values["PERSON_READ"].Target}, request)
		if repo == "gadgets" {
			if why != proxyrules.ReasonOtherResource+"acme-org/gadgets" {
				t.Fatalf("other repository admitted: %s", why)
			}
			continue
		}
		if why != "" {
			t.Fatal(why)
		}
		upstream, err := http.NewRequest(http.MethodPost, service.URL()+path, strings.NewReader(`{"state":"success"}`))
		if err != nil {
			t.Fatal(err)
		}
		upstream.Header.Set("Authorization", "Bearer person-source-token")
		upstream.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(upstream)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusCreated {
			t.Fatalf("target write = %d", response.StatusCode)
		}
	}
}

func standServiceForCandidate(t *testing.T, stand *proxyrulestest.GitHubStand) *proxyrulestest.Service {
	t.Helper()
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(stand.Answer)
	return service
}
