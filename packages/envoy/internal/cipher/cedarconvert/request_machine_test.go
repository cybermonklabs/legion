package cedarconvert

import (
	"strconv"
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
	const service = "example-service"
	const account = "system:serviceaccount:example:worker"
	const audience = "https://broker.example.com"
	const untagged = "EXAMPLE_UNTAGGED"
	const judgeSeconds = 60
	file := policytest.ProfilesFile(policytest.AppProfile(testApp), policytest.AppProfile(untagged))
	profiles := policytest.Profiles(t, file, service)
	for _, tc := range []struct {
		name, owner, tier, state string
		admin, withheld          bool
		withoutTag, withTag      int
	}{
		{"service", service, policy.TierAgent, "granted", false, false, 43200, 43200},
		{"admin", owner, policy.TierHuman, "pending", true, false, 900, 900},
		{"withheld", policy.OwnerShared, policy.TierAgent, "pending", false, true, 43200, 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := storetest.Open(t)
			sources := make(map[string]policy.Secret, 2)
			values := map[string]string{testApp: kmsValue, untagged: kmsValue}
			local := memory.New()
			for _, name := range []string{testApp, untagged} {
				raw := policytest.Secret(name, tc.owner, tc.tier, kmsValue)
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
				source, reason, detail := profiles.SecretOfTags(name, raw.Name, raw.Tags)
				if reason != "" {
					t.Fatalf("fixture source %s: %s %s", name, reason, detail)
				}
				sources[name] = source
			}
			current := policytest.BoundProfiled(t, local, db, file, service)
			enr := &enroll.Service{Store: db}
			machine := &requests.Machine{Store: db, Policy: current, Secrets: local, Persons: enr, Replay: enr.Replay, Audience: audience, Skew: time.Minute, PendingTTL: time.Hour, ServicesByAccount: map[string]string{account: service}, Judge: func(requests.PendingRequest) {}}
			machine.Chain = requests.NewChainVerifier(db, audience, time.Minute, current)
			enrollment, key := ciphertest.InsertSession(t, db.Pool, owner)
			if tc.owner == service {
				if _, err := db.Pool.Exec(t.Context(), `update launcher_credentials set service=$1 where id=(select launcher_credential_id from enrollments where id=$2)`, service, enrollment); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Pool.Exec(t.Context(), `update enrollments set kind='pod', subject=$1 where id=$2`, account, enrollment); err != nil {
					t.Fatal(err)
				}
			}
			if tc.withheld {
				if _, err := db.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id,name) values ($1,$2),($1,$3)`, enrollment, testApp, untagged); err != nil {
					t.Fatal(err)
				}
			}
			rows := converted(t, Inputs{Set: current.Get(), Profiles: profiles, Sources: sources, Values: values})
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
				reply, err := machine.Create(t.Context(), enrollment, compact, "")
				if err != nil || reply.State != tc.state || reply.LifetimeSeconds == nil || *reply.LifetimeSeconds != test.want {
					got := 0
					if reply.LifetimeSeconds != nil {
						got = *reply.LifetimeSeconds
					}
					t.Fatalf("%s: state %q, lifetime %d, error %v; want state %q and lifetime %d", test.name, reply.State, got, err, tc.state, test.want)
				}
				seconds, ok := snapshot.JudgeSeconds(test.name)
				if tc.withheld && test.name == testApp {
					if !ok || seconds != judgeSeconds || int(seconds) != *reply.LifetimeSeconds {
						t.Fatalf("converted bound = %d, %t; legacy used %d", seconds, ok, *reply.LifetimeSeconds)
					}
				} else if ok || seconds != 0 {
					t.Fatalf("a dead or absent judge tag produced a converted bound: %d, %t", seconds, ok)
				}
			}
		})
	}
}
