//go:build unix

package main

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

// namedNATSAudience is BROKER_NATS_K8S_AUDIENCE where the named issuers' services connect to the
// hub, the audience a service's projected token for the hub carries, another than the one the pods
// enroll with (enrolmentAudience).
const namedNATSAudience = "envoy-nats"

// natsToken is account's projected token whose iss is cluster's, signed with key, for
// namedNATSAudience, issued a few seconds ago, living an hour and bound to no pod: the token a
// service presents to the hub.
func natsToken(t *testing.T, cluster *oidctest.Issuer, key *oidctest.Key, account string) string {
	t.Helper()
	claims := cluster.Claims(account, namedNATSAudience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	return cluster.Mint(t, key, claims)
}

// connectService connects to the hub at url as user presenting token, as natscred's service and
// step-down credentials do, logs the answer, and answers the connect's error, nil where the hub
// admitted it.
func connectService(t *testing.T, url, user, token string) error {
	t.Helper()
	nc, err := nats.Connect(url, nats.UserInfo(user, token), nats.NoReconnect(), nats.Timeout(5*time.Second))
	if err != nil {
		t.Logf("> CONNECT %s as %s\n< %v", url, user, err)
		return err
	}
	t.Logf("> CONNECT %s as %s\n< admitted", url, user)
	nc.Close()
	return nil
}

// TestANatsServiceIsAdmittedFromTheIssuersItsEntryNames: with two named issuers, A and B, a
// BROKER_NATS_SERVICES entry that names no issuer admits its subject's token of A, the first
// issuer, and refuses its subject's token of B; an entry that names A and B admits both; and a
// subject no entry lists is refused with a token of either. One account holds a stepdown entry that
// names B beside a jsread entry that names none, so A: the user stepdown is admitted with its token
// of B and refused its token of A, and the user service is admitted with its token of A and refused
// its token of B, since the auth service picks the entry by the user before it judges the issuer.
// Each refusal is the auth service's service_not_listed, the refusal of a subject no entry lists,
// and none is a token it could not verify: each refused token verifies, against its issuer's keys,
// for BROKER_NATS_K8S_AUDIENCE, which the broker reads through the issuer set its pod routes read.
func TestANatsServiceIsAdmittedFromTheIssuersItsEntryNames(t *testing.T) {
	t.Parallel()
	const (
		namingNone = "system:serviceaccount:legion-system:legion-daemon-one"
		namingBoth = "system:serviceaccount:legion-system:legion-daemon-both"
		steppingB  = "system:serviceaccount:legion-system:legion-stepdown"
		stranger   = "system:serviceaccount:example-ns:example-stranger"
	)
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	a, b := oidctest.New(t), oidctest.New(t)
	aKey, bKey := a.PublishKey(t, "a-key"), b.PublishKey(t, "b-key")
	broker := startBroker(t, brokerOptions{Env: namedIssuersEnv(t, storetest.URL(t), bothIssuers(a, b), append(calloutSeedEnv(t, keys),
		"BROKER_NATS_URLS="+hub,
		"BROKER_NATS_SERVICES=daemon/-/*="+namingNone+" daemon/-/*="+namingBoth+"=a,b"+
			" stepdown/-/*="+steppingB+"=b jsread/-/*="+steppingB,
		"BROKER_NATS_K8S_AUDIENCE="+namedNATSAudience,
	)...)})
	broker.Await(t, "broker: the NATS auth service is answering")
	tokenOf := map[string]func(t *testing.T, account string) string{
		"A": func(t *testing.T, account string) string { return natsToken(t, a, aKey, account) },
		"B": func(t *testing.T, account string) string { return natsToken(t, b, bKey, account) },
	}

	refused := 0
	for _, c := range []struct {
		name, account, user, issuer string
		admitted                    bool
	}{
		{"the entry naming no issuer admits its subject's token of A", namingNone, natscred.ServiceUser, "A", true},
		{"the entry naming no issuer refuses its subject's token of B", namingNone, natscred.ServiceUser, "B", false},
		{"the entry naming A and B admits its subject's token of A", namingBoth, natscred.ServiceUser, "A", true},
		{"the entry naming A and B admits its subject's token of B", namingBoth, natscred.ServiceUser, "B", true},
		{"a subject no entry lists is refused from A", stranger, natscred.ServiceUser, "A", false},
		{"a subject no entry lists is refused from B", stranger, natscred.ServiceUser, "B", false},
		{"the stepdown entry naming B admits the user stepdown's token of B", steppingB, natscred.StepDownUser, "B", true},
		{"the stepdown entry naming B refuses the user stepdown's token of A", steppingB, natscred.StepDownUser, "A", false},
		{"the same account's jsread entry naming no issuer admits the user service's token of A", steppingB, natscred.ServiceUser, "A", true},
		{"the same account's jsread entry naming no issuer refuses the user service's token of B", steppingB, natscred.ServiceUser, "B", false},
	} {
		if !c.admitted {
			refused++
		}
		t.Run(c.name, func(t *testing.T) {
			err := connectService(t, hub, c.user, tokenOf[c.issuer](t, c.account))
			switch {
			case c.admitted && err != nil:
				t.Fatalf("the connect = %v, want it admitted", err)
			case !c.admitted && err == nil:
				t.Fatal("the hub admitted the connection, want it refused")
			case !c.admitted && !errors.Is(err, nats.ErrAuthorization):
				t.Fatalf("the connect = %v, want the hub's authorization refusal", err)
			}
		})
	}

	const (
		notListed   = `kind="service",outcome="refused",reason="service_not_listed"`
		notVerified = `kind="service",outcome="refused",reason="service_token_not_verified"`
	)
	decisions := testwait.UntilPolling(t, 100*time.Millisecond, fmt.Sprintf("broker_nats_callout_decisions_total to count %d refusals %s", refused, notListed), func() (map[string]float64, bool) {
		decisions := scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_decisions_total")
		return decisions, decisions[notListed] >= float64(refused)
	})
	if decisions[notListed] != float64(refused) || decisions[notVerified] != 0 {
		t.Fatalf("broker_nats_callout_decisions_total = %v, want %d refusals %s and none %s", decisions, refused, notListed, notVerified)
	}
}

func TestProtectedConsumerStartLineNamesBothLists(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	a, b := oidctest.New(t), oidctest.New(t)
	a.PublishKey(t, "example-a")
	b.PublishKey(t, "example-b")
	broker := startBroker(t, brokerOptions{Env: namedIssuersEnv(t, storetest.URL(t), bothIssuers(a, b),
		append(calloutSeedEnv(t, keys),
			"BROKER_NATS_URLS="+hub,
			"BROKER_NATS_SERVICES=daemon/-/*=system:serviceaccount:example-ns:example-daemon",
			"BROKER_NATS_K8S_AUDIENCE="+namedNATSAudience,
			"BROKER_NATS_LEGION_PROJECTS=INFRA AB2",
			"BROKER_NATS_LISTENER_MACHINE_IDS=other-machine example-machine",
		)...)})
	record := broker.AwaitRecord(t, "NATS auth service", map[string]any{"state": "on"})
	want := map[string]any{
		"legion_projects":      []any{"INFRA", "AB2"},
		"listener_machine_ids": []any{"other-machine", "example-machine"},
	}
	if !carries(record, want) {
		t.Fatalf("the auth service start line = %v, want %v", record, want)
	}
	broker.Await(t, "broker: the NATS auth service is answering")
}
