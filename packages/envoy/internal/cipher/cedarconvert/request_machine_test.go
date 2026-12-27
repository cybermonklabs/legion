package cedarconvert

import (
	"errors"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestLegacyRequestMachineJudgeLifetimes(t *testing.T) {
	const owner = "ada@example.com"
	const audience = "https://broker.example.com"
	const untagged = "EXAMPLE_UNTAGGED"
	const judgeSeconds = 60
	file := policytest.ProfilesFile(policytest.AppProfile(testApp), policytest.AppProfile(untagged))
	profiles := policytest.Profiles(t, file)
	for _, tc := range []struct {
		name, tier, state   string
		admin, withheld     bool
		withoutTag, withTag int
	}{
		{"automatic", policy.TierAgent, "granted", false, false, 43200, 43200},
		{"admin", policy.TierHuman, "pending", true, false, 900, 900},
		{"withheld", policy.TierAgent, "pending", false, true, 43200, 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := storetest.Open(t)
			appIDs := map[string]string{testApp: testAppID, untagged: testAppID}
			local := memory.New()
			for _, name := range []string{testApp, untagged} {
				raw := policytest.Secret(name, owner, tc.tier, kmsValue)
				raw.Tags[policy.TagType] = policy.TypeGitHubAppKMS
				raw.Tags[policy.TagGitHubOwners] = "acme ada"
				if name == testApp {
					raw.Tags[policy.TagJudge] = strconv.Itoa(judgeSeconds)
				}
				if tc.admin {
					raw.Tags[policy.TagAdmin] = policy.AdminTrue
					raw.Tags[policy.TagRequesters] = owner
					raw.Tags[policy.TagMaxGrant] = "1h"
				}
				local.Put(raw)
			}
			current := policytest.BoundProfiled(t, local, db, file)
			loader := policytest.Loader(local)
			loader.Profiles = profiles
			listed, err := loader.Load(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			sources, unserved := listed.GitHubAppConversionSources(policytest.Prefix, current.Get())
			for _, name := range []string{testApp, untagged} {
				if s, known := sources[name]; !known || unserved[name] != "" || s.Tier != tc.tier || s.Admin != tc.admin || (s.Judge != 0) != (name == testApp) {
					t.Fatalf("the conversion reads %s as %+v, unserved %q; want the %s-tier App whose tags this case sets", name, s, unserved[name], tc.tier)
				}
			}
			enr := &enroll.Service{Store: db}
			machine := &requests.Machine{Store: db, Policy: current, Secrets: local, Persons: enr, Replay: enr.Replay, Audience: audience, Skew: time.Minute, PendingTTL: time.Hour, Judge: func(requests.PendingRequest) {}}
			machine.Chain = requests.NewChainVerifier(db, audience, time.Minute, current)
			enrollment, key := ciphertest.InsertSession(t, db.Pool, owner)
			principal := ciphertest.Principal(t, machine, enrollment)
			if tc.withheld {
				if _, err := db.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id,name) values ($1,$2),($1,$3)`, enrollment, testApp, untagged); err != nil {
					t.Fatal(err)
				}
			}
			owners := map[string]string{testApp: owner, untagged: owner}
			rows := converted(t, Inputs{Set: current.Get(), Profiles: profiles, Sources: sources, Owners: owners, AppIDs: appIDs})
			snapshot, err := cedarpolicy.NewSnapshot(1, rows)
			if err != nil {
				t.Fatal(err)
			}
			for _, test := range []struct {
				name string
				want int
			}{{untagged, tc.withoutTag}, {testApp, tc.withTag}} {
				compact, err := record.Sign(key, audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: test.name, Actions: []string{"inject"}}}, "test a credential's lifetime", "", nil, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				reply, err := machine.Create(t.Context(), principal, compact, "")
				if err != nil || reply.State != tc.state || reply.LifetimeSeconds == nil || *reply.LifetimeSeconds != test.want {
					got := 0
					if reply.LifetimeSeconds != nil {
						got = *reply.LifetimeSeconds
					}
					t.Fatalf("%s: state %q, lifetime %d, error %v; want state %q and lifetime %d", test.name, reply.State, got, err, tc.state, test.want)
				}
				seconds, ok := snapshot.JudgeSeconds(test.name)
				if test.name == testApp && !tc.admin {
					if !ok || seconds != judgeSeconds {
						t.Fatalf("converted bound = %d, %t; want %d seconds", seconds, ok, judgeSeconds)
					}
					if tc.withheld && int(seconds) != *reply.LifetimeSeconds {
						t.Fatalf("converted bound = %d; legacy used %d", seconds, *reply.LifetimeSeconds)
					}
				} else if ok || seconds != 0 {
					t.Fatalf("a dead or absent judge tag produced a converted bound: %d, %t", seconds, ok)
				}
			}
		})
	}
}

// TestConvertedFieldAgreesWithTheRequestMachine asks the broker's own request route, with the github_app
// field, for one App the route serves untagged, one it serves with the proxy tag alone, and the four
// kinds it refuses: tagged proxy-narrowed, tagged project-channels, served by its own name with no
// profile, and superseded by another App whose profile has its name. The converted policy must answer
// each as that route does.
func TestConvertedFieldAgreesWithTheRequestMachine(t *testing.T) {
	const owner = "ada@example.com"
	const audience = "https://broker.example.com"
	const github = `"github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}}`
	const profile = `{"name": "EXAMPLE_READ", "source": "EXAMPLE_APP", ` + github
	const unservable = testApp + " is no github-app profile the field may narrow"
	for _, tc := range []struct {
		name     string
		profiles []string
		tags     map[string]string
		ownName  bool
		refusal  string // "" where the route serves the field
	}{
		{name: "untagged", profiles: []string{profile + `}`}},
		{name: "proxy tag alone", profiles: []string{profile + `}`}, tags: map[string]string{policy.TagProxy: "github"}},
		{name: "proxy-narrowed", profiles: []string{profile + `, "proxy": "github", "allow": [{"method": "GET", "pathPrefix": "/repos/acme/"}]}`},
			tags: map[string]string{policy.TagProxyNarrowed: policy.ProxyNarrowedTrue}, refusal: unservable},
		{name: "project-channels", profiles: []string{profile + `}`}, tags: map[string]string{policy.TagProjectChannels: policy.ProjectChannelsSlack}, refusal: unservable},
		{name: "served by its own name", profiles: []string{`{"name": "EXAMPLE_LOGIN", "source": "EXAMPLE_APP", "loginAlias": true}`}, ownName: true, refusal: unservable},
		{name: "superseded", profiles: []string{profile + `}`, `{"name": "EXAMPLE_APP", "source": "OTHER_APP", ` + github + `}`},
			tags: map[string]string{policy.TagSupersededBy: "OTHER_APP"}, refusal: testApp + " is a profile of OTHER_APP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := storetest.Open(t)
			var stored []memory.Secret
			for _, name := range []string{testApp, "OTHER_APP"} {
				raw := policytest.Secret(name, owner, policy.TierAgent, kmsValue)
				raw.Tags[policy.TagType] = policy.TypeGitHubAppKMS
				raw.Tags[policy.TagGitHubOwners] = "acme"
				stored = append(stored, raw)
			}
			maps.Copy(stored[0].Tags, tc.tags)
			local := memory.New(stored...)
			file := policytest.KindsFile(tc.profiles...)
			profiles := policytest.Profiles(t, file)
			current := policytest.BoundProfiled(t, local, db, file)
			loader := policytest.Loader(local)
			loader.Profiles = profiles
			listed, err := loader.Load(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			sources, unserved := listed.GitHubAppConversionSources(policytest.Prefix, current.Get())
			name := "EXAMPLE_READ"
			if tc.ownName {
				name = testApp
			}
			entry, listedByName := current.Get().Secrets[name]
			if _, known := sources[testApp]; !known || unserved[testApp] != "" || !listedByName || (entry.Profile == nil) != tc.ownName {
				t.Fatalf("the policy does not serve the App as %s: %q, refused %+v", name, unserved[testApp], current.Get().Refused)
			}
			enr := &enroll.Service{Store: db}
			machine := &requests.Machine{Store: db, Policy: current, Secrets: local, Persons: enr, Replay: enr.Replay, Audience: audience, Skew: time.Minute, PendingTTL: time.Hour, GitHubAppFieldSecrets: []string{testApp}}
			machine.Chain = requests.NewChainVerifier(db, audience, time.Minute, current)
			enrollment, key := ciphertest.InsertSession(t, db.Pool, owner)
			compact, err := record.Sign(key, audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: testApp, Actions: []string{"inject"}}}, "ask with the github_app field", "", nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			reply, err := machine.CreateNarrowed(t.Context(), ciphertest.Principal(t, machine, enrollment), compact, "", requests.GitHubAppNarrowing{Owner: "acme", Repositories: []string{"widgets"}}, "")
			served := err == nil && reply.State == "granted"
			refused := tc.refusal != "" && errors.Is(err, requests.ErrGitHubAppFieldRefused) && strings.Contains(err.Error(), tc.refusal)
			if served != (tc.refusal == "") || served == refused {
				t.Fatalf("the broker answered the field with state %q and error %v; want the refusal %q, or the field served where that is empty", reply.State, err, tc.refusal)
			}

			in := Inputs{Set: current.Get(), Profiles: profiles, Sources: sources, Unserved: unserved, Owners: make(map[string]string), AppIDs: make(map[string]string)}
			for name := range sources {
				in.Owners[name], in.AppIDs[name] = owner, testAppID
			}
			in.Legacy.FieldSecrets = []string{testApp}
			snapshot, err := cedarpolicy.NewSnapshot(1, converted(t, in))
			if err != nil {
				t.Fatal(err)
			}
			answer := snapshot.Compiled().Authorize(cedarpolicy.Request{Action: policy.ActionAppField, Name: testApp, Requester: policy.Requester{Holder: enrollment, Operator: owner}, Groups: administrationTestGroups{}, Decision: policy.Automatic})
			if answer.Err != nil || len(answer.Errors) != 0 || (answer.Kind == policy.Automatic) != served {
				t.Fatalf("the converted policy answers the field %+v; the broker served it: %t", answer, served)
			}
		})
	}
}
