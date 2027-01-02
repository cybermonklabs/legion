//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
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

var errDaemonSwitchSnapshot = errors.New("the switching process cannot read the policy snapshot")

type daemonSwitchRevisions struct {
	*store.Store
	failSnapshot atomic.Bool
}

func (s *daemonSwitchRevisions) PolicyHead(ctx context.Context) (policyrev.Head, error) {
	if s.failSnapshot.Load() {
		return policyrev.Head{}, errDaemonSwitchSnapshot
	}
	return s.Store.PolicyHead(ctx)
}

func TestAScopedDaemonCannotSignInAfterThePolicySwitchFails(t *testing.T) {
	t.Parallel()
	const (
		scoped = "system:serviceaccount:example-ns:scoped-daemon"
		whole  = "system:serviceaccount:example-ns:whole-daemon"
		reader = "system:serviceaccount:example-ns:stream-reader"
	)
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	cluster := oidctest.New(t)
	key := cluster.PublishKey(t, "cluster-key")
	cfg := vmConfigWith(t, cluster.URL(), "", settingsOf(append(calloutSeedEnv(t, keys),
		"BROKER_NATS_URLS="+hub,
		"BROKER_NATS_K8S_AUDIENCE="+namedNATSAudience,
		"BROKER_NATS_SERVICES=daemon/-/-="+scoped+" daemon/-/*="+whole+" jsread/-/*="+reader,
		"BROKER_EXCHANGE_K8S_AUDIENCE=fixture-exchange",
		"BROKER_EXCHANGE_JOB_ACCOUNTS="+scoped+"=EXAMPLE",
	)))
	registry := openIdentities(t, cfg)

	st := storetest.Open(t)
	revisions := &daemonSwitchRevisions{Store: st}
	first := policytest.Bind(policytest.Loader(memory.New()), st)
	first.Profiles = policytest.Profiles(t, `{"generation":1,"profiles":[]}`)
	first.Revisions = revisions
	current, err := policy.NewCurrent(t.Context(), first, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	nextSecrets := memory.New()
	next := first
	next.Profiles = policytest.Profiles(t, `{"generation":2,"profiles":[]}`)
	next.Store = nextSecrets
	next.Revisions = st
	held, err := policy.NewCandidateOn(t.Context(), next, nil)
	if err != nil {
		t.Fatal(err)
	}
	current.HoldCandidate(t.Context(), held, nil)
	prepared, _, ok := held.PreparedCandidate()
	if !ok {
		t.Fatal("generation 2 did not prepare its policy")
	}
	candidate := policyIdentity{
		generation: prepared.ProfileGeneration, file: prepared.ProfileFileDigest, configuration: prepared.ConfigurationDigest,
	}
	generationAt := func(id policyIdentity) *generation {
		return &generation{policyBundle: policyBundle{identity: id, cfg: cfg}}
	}
	gens := &generations{
		served: generationAt(headIdentity(current.Get().Head)),
		held:   generationAt(candidate),
	}
	tokens := natscallout.PlatformTokens{Verifiers: registry.Callers(identity.UseNATS)}
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: cfg.NATS.URLs, SeedFile: cfg.NATS.SeedFile, IssuerSeedFile: cfg.NATS.IssuerSeedFile,
		XKeySeedFile: cfg.NATS.XKeySeedFile, Services: cfg.NATS.Services, Protected: cfg.NATS.Protected,
	}, natscallout.Deps{
		ServiceToken:         tokens.Verify,
		DaemonProjects:       registry.ProjectsForAccount,
		DaemonProjectsAtHead: gens.daemonProjects(current, registry),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	if err := service.Ready(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}

	login := func(account string) error {
		return connectService(t, hub, natscred.ServiceUser, natsToken(t, cluster, key, account))
	}
	if err := login(scoped); err != nil {
		t.Fatalf("scoped daemon login under generation 1: %v", err)
	}
	if err := policytest.ActivateGeneration(t.Context(), next, st, nil); err != nil {
		t.Fatal(err)
	}
	nextSecrets.Put(policytest.Secret("AFTER_ACTIVATION", policy.OwnerShared, policy.TierAgent, "fixture"))
	peer := policytest.Bound(t, next, st, nil)
	head := peer.Get().Head
	if head.ProfileGeneration != 2 || head.SnapshotDigest == prepared.SnapshotDigest {
		t.Fatalf("committed generation = %d, snapshot = %s; want generation 2 with the peer's later snapshot", head.ProfileGeneration, head.SnapshotDigest)
	}
	revisions.failSnapshot.Store(true)
	if err := current.FollowHead(t.Context()); !errors.Is(err, errDaemonSwitchSnapshot) || current.Get().Head.ProfileGeneration != 1 {
		t.Fatalf("following the committed head returned %v and serves generation %d; want the snapshot read to fail and generation 1 to remain", err, current.Get().Head.ProfileGeneration)
	}

	for _, account := range []string{whole, reader} {
		if err := login(account); err != nil {
			t.Errorf("login for %s after the switch failed: %v", account, err)
		}
	}
	if err := login(scoped); !errors.Is(err, nats.ErrAuthorization) {
		t.Errorf("scoped daemon login through generation 1 after the switch to committed generation 2 failed = %v, want the hub's authorization refusal", err)
	}

	revisions.failSnapshot.Store(false)
	if err := current.FollowHead(t.Context()); err != nil || current.Get().Head.ProfileGeneration != 2 {
		t.Fatalf("following the recovered head returned %v and serves generation %d; want generation 2", err, current.Get().Head.ProfileGeneration)
	}
	if err := login(scoped); err != nil {
		t.Fatalf("scoped daemon login after recovering the switch: %v", err)
	}
}

func TestBrokerBinaryRefusesAScopedDaemonWhileItCannotFollowActivation(t *testing.T) {
	t.Parallel()
	const (
		retiring = "retiring-daemon@example-project.iam.gserviceaccount.com"
		incoming = "incoming-daemon@example-project.iam.gserviceaccount.com"
		whole    = "whole-daemon@example-project.iam.gserviceaccount.com"
		audience = "fixture-nats"
	)
	databaseURL := storetest.URL(t)
	db := connectTo(t, databaseURL)
	through, oldDatabaseURL, backend := awayFrom(t, databaseURL)
	through.route(backend)

	keys := testnats.NewCalloutKeys(t)
	oldHub := testnats.StartWithCallout(t, keys)
	nextHub := testnats.StartWithCallout(t, keys)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "google-key")
	common := append(calloutSeedEnv(t, keys),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=https://broker.example",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+emptyMemoryFile(t),
		"BROKER_GOOGLE_OIDC_ISSUER="+issuer.URL(),
		"BROKER_GOOGLE_OIDC_AUDIENCE=fixture-machines",
		"BROKER_NATS_GOOGLE_AUDIENCE="+audience,
		"BROKER_NATS_SERVICES=daemon/-/-=google:"+retiring+" daemon/-/-=google:"+incoming+" daemon/-/*=google:"+whole,
		"BROKER_VM_EXCHANGE_JOB_ACCOUNTS="+retiring+"=EXAMPLE "+incoming+"=FIXTURE",
	)
	next := newRollout(t, append([]string{emptyProfilesAt(t, 2), "BROKER_VM_SERVICES=incoming=" + incoming}, common...))
	serving := append([]string{emptyProfilesAt(t, 1), "BROKER_VM_SERVICES=retiring=" + retiring}, common...)
	serving = append(serving, next.Env...)
	binary := buildBroker(t)
	launch := func(hub, database string) *brokerProcess {
		t.Helper()
		env := append([]string{"BROKER_NATS_URLS=" + hub, "BROKER_DATABASE_URL=" + database}, serving...)
		broker := startBroker(t, brokerOptions{Binary: binary, Env: env})
		broker.Await(t, loginAnswering)
		return broker
	}
	old := launch(oldHub, oldDatabaseURL)
	peer := launch(nextHub, databaseURL)
	login := func(t *testing.T, hub, account string) error {
		t.Helper()
		claims := issuer.Claims(account, audience)
		claims["email"], claims["email_verified"] = account, true
		now := time.Now()
		claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(10*time.Minute).Unix()
		return connectService(t, hub, natscred.ServiceUser, issuer.Mint(t, key, claims))
	}
	if err := login(t, oldHub, retiring); err != nil {
		t.Fatalf("generation 1 refused its scoped daemon: %v", err)
	}
	if err := login(t, oldHub, incoming); !errors.Is(err, nats.ErrAuthorization) {
		t.Errorf("generation 1 login for the candidate's scoped daemon = %v, want authorization refusal", err)
	}
	testwait.Until(t, "both serving brokers to offer generation 2", func() (int, bool) {
		count := countRows(t, db, `select count(*) from policy_replicas
			where serving and profile_generation = 1 and prepared_generation = 2 and prepared_snapshot_digest <> ''`)
		return count, count == 2
	})
	before, err := store.ReadPolicyIdentity(t.Context(), db)
	if err != nil || before.ProfileGeneration != 1 {
		t.Fatalf("head before activation = generation %d, %v; want generation 1", before.ProfileGeneration, err)
	}

	through.takeAway(false)
	defer through.route(backend)
	next.publish(t)
	if _, err := db.Exec(t.Context(), `select pg_notify($1, '')`, store.PolicyActivationChannel); err != nil {
		t.Fatal(err)
	}
	peer.AwaitRecord(t, policyActivationCommittedMessage, map[string]any{"request_id": next.request.ID})
	committed, err := store.ReadPolicyIdentity(t.Context(), db)
	if err != nil || committed.ProfileGeneration != 2 || committed.Revision <= before.Revision {
		t.Fatalf("head after activation = generation %d, revision %d, %v; want a new revision of generation 2",
			committed.ProfileGeneration, committed.Revision, err)
	}
	if err := login(t, oldHub, whole); err != nil {
		t.Fatalf("the stale broker refused the fixed whole grant: %v", err)
	}
	if revision := scrapeMetric(t, old.MetricsAddr(t), "broker_policy_revision")[""]; revision != float64(before.Revision) {
		t.Fatalf("the faulted broker serves revision %v; want generation 1's revision %d", revision, before.Revision)
	}
	t.Run("stale_scoped_login", func(t *testing.T) {
		if err := login(t, oldHub, retiring); !errors.Is(err, nats.ErrAuthorization) {
			t.Errorf("scoped daemon login at the stale broker after generation 2 committed = %v, want authorization refusal", err)
		}
	})

	through.route(backend)
	old.Await(t, policy.CandidateAdoptedMessage)
	if err := login(t, oldHub, incoming); err != nil {
		t.Errorf("generation 2 refused its scoped daemon after the switch: %v", err)
	}
	if err := login(t, oldHub, retiring); !errors.Is(err, nats.ErrAuthorization) {
		t.Errorf("generation 2 login for the retired scoped daemon = %v, want authorization refusal", err)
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
