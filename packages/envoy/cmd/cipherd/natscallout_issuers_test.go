//go:build unix

package main

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

const namedNATSAudience = "envoy-nats"

func natsToken(t *testing.T, cluster *oidctest.Issuer, key *oidctest.Key, account string) string {
	t.Helper()
	claims := cluster.Claims(account, namedNATSAudience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	return cluster.Mint(t, key, claims)
}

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
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: namedIssuersEnv(t, storetest.URL(t), bothIssuers(a, b), append(calloutSeedEnv(t, keys), giveUp,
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

	// A callout decision reads a key set within natscallout's 1.5 s decideBudget, so a token login
	// of each issuer reads its keys first, on the test's give-up.
	client := namedClient{t: t, base: "http://" + broker.Addr}
	for _, issuer := range []struct{ name, token string }{
		{"A", clusterToken(t, a, aKey, stranger, "")},
		{"B", clusterToken(t, b, bKey, stranger, "")},
	} {
		if got, _ := client.tokenLogin(issuer.token, proofKey(t)); got.status != http.StatusForbidden || got.code != "ACCOUNT_NOT_LISTED" {
			t.Fatalf("a token login of %s's token = %s, want 403 ACCOUNT_NOT_LISTED once %s's keys verify it", issuer.name, got, issuer.name)
		}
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
	broker.AwaitRecord(t, "NATS connection cut", map[string]any{"state": "off"})
	broker.Await(t, "broker: the NATS auth service is answering")
}
