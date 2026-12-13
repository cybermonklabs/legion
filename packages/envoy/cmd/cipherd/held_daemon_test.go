// held_daemon_test.go drives the NATS auth service of the REAL compiled broker, booted as
// production boots it, for a Legion daemon whose BROKER_NATS_SERVICES entry holds it to its
// exchange projects ("-"): the proof that cmd/cipherd wires the auth service's exchange list
// (identity.Registry.MappedForAccount) and Dispatch's answers (projectaccess.Client's Access and
// MemberKindAsOf), and not only that natscallout decides with what it is given.
package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// The held daemon's account, which BROKER_NATS_SERVICES lists with "-" and BROKER_EXCHANGE_ACCOUNTS
// maps to PRIV and person, and the audience of its NATS token.
const (
	heldDaemonAccount = "system:serviceaccount:legion-priv:legion-daemon"
	heldNATSAudience  = "example-envoy-nats"
)

// TestTheBrokerBinaryHoldsADaemonToItsExchangeProjects: the compiled broker runs the NATS auth
// service with BROKER_NATS_SERVICES=daemon/-/-=<account>, BROKER_EXCHANGE_ACCOUNTS mapping that
// account to PRIV and person, and its project-access settings at a stand-in of Dispatch that
// answers that person sees PRIV and is a full member, in front of an in-process hub. The daemon's
// token, with its account's own reply prefix (natsgrant.InboxPrefix), is admitted once the
// service's background read of Dispatch has answered, creates legion-go-PRIV-dispatch on its one
// filter, and is refused the create of legion-go-OTHER-dispatch, by name. While the stand-in answers
// every call 503, a new connection made once the service has logged a read of PRIV that Dispatch
// failed is admitted on the answer held about PRIV, well inside projectaccess.KeptAnswerTTL,
// creates legion-go-PRIV-dispatch again and is refused legion-go-OTHER-dispatch again. Then the
// stand-in answers that person no longer sees PRIV, and a new connection is refused once the
// service has read that answer (its client keeps an answer projectaccess.CacheTTL, and the service
// reads again every 20 s), counted project_not_visible. A broker that wired no Exchange, Access or
// MemberKind would refuse the first connection held_to_projects.
func TestTheBrokerBinaryHoldsADaemonToItsExchangeProjects(t *testing.T) {
	t.Parallel()
	const (
		privDispatch  = "legion-go-PRIV-dispatch"
		otherDispatch = "legion-go-OTHER-dispatch"
		issueFilter   = "notifications.dispatch.issue.>"
	)
	cluster := oidctest.New(t)
	signer := cluster.PublishKey(t, "signing-key")
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV": {Visibility: "private", Listed: []string{person}},
	}, map[string]string{person: "full"})
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "dispatch-access-token")
	memorySecretsFile := filepath.Join(dir, "memory-secrets.json")
	for path, body := range map[string]string{tokenFile: dispatch.Token + "\n", memorySecretsFile: `{"secrets": []}`} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	server, hub := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, hub, adminSeed)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	adminJS, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	if _, err := adminJS.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatalf("create %s as the admin: %v", bus.Stream, err)
	}

	broker := startBroker(t, brokerOptions{Env: append(calloutSeedEnv(t, keys),
		"BROKER_DATABASE_URL="+storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+memorySecretsFile,
		"BROKER_K8S_OIDC_ISSUER="+cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE="+enrolmentAudience,
		"BROKER_EXCHANGE_K8S_AUDIENCE="+exchangeAudience,
		"BROKER_EXCHANGE_ACCOUNTS="+heldDaemonAccount+"=PRIV="+person,
		"BROKER_PROJECT_ACCESS_URL="+dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE="+tokenFile,
		"BROKER_NATS_URLS="+hub,
		"BROKER_NATS_SERVICES=daemon/-/-="+heldDaemonAccount,
		"BROKER_NATS_K8S_AUDIENCE="+heldNATSAudience,
	)})
	broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)

	natsToken := func() string {
		claims := cluster.Claims(heldDaemonAccount, heldNATSAudience)
		now := time.Now()
		claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(10*time.Minute).Unix()
		return cluster.Mint(t, signer, claims)
	}
	var violationsMu sync.Mutex
	var violations []string
	connect := func() (*nats.Conn, error) {
		return nats.Connect(hub, nats.UserInfo(natscred.ServiceUser, natsToken()), nats.NoReconnect(), nats.Timeout(5*time.Second),
			nats.CustomInboxPrefix(natsgrant.InboxPrefix(heldDaemonAccount)),
			nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
				violationsMu.Lock()
				defer violationsMu.Unlock()
				violations = append(violations, err.Error())
			}))
	}

	t.Log("--- the held daemon is admitted once the service has read Dispatch's answers")
	type connection struct {
		conn *nats.Conn
		err  error
	}
	conn := testwait.Until(t, "the held daemon of PRIV to be admitted", func() (connection, bool) {
		nc, err := connect()
		return connection{conn: nc, err: err}, err == nil
	}).conn
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	consumer := func(name string) jetstream.ConsumerConfig {
		return jetstream.ConsumerConfig{Durable: name, FilterSubject: issueFilter, AckPolicy: jetstream.AckExplicitPolicy}
	}
	created, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, consumer(privDispatch))
	if err != nil {
		t.Fatalf("the held daemon of PRIV could not create %s on %s: %v", privDispatch, issueFilter, err)
	}
	if info := created.CachedInfo(); info.Name != privDispatch || info.Config.FilterSubject != issueFilter {
		t.Fatalf("the held daemon created %+v, want %s on %s", info.Config, privDispatch, issueFilter)
	}

	t.Log("--- it is refused another project's consumer, by name")
	createCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	createdOther := make(chan error, 1)
	go func() {
		_, err := js.CreateOrUpdateConsumer(createCtx, bus.Stream, consumer(otherDispatch))
		createdOther <- err
	}()
	subject := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + otherDispatch + "." + issueFilter
	wantLog := `Publish Violation - Subject "` + subject + `"`
	testwait.Until(t, "the server to log the refusal of "+subject, func() (string, bool) {
		log := server.Log()
		return log, strings.Contains(log, wantLog)
	})
	cancel()
	if err := testwait.Receive(t, "the refused create of "+otherDispatch+" to return after cancellation", createdOther); err == nil {
		t.Fatalf("the held daemon of PRIV created %s", otherDispatch)
	}
	want := `Permissions Violation for Publish to "` + subject + `"`
	testwait.Until(t, "the connection to receive a violation naming "+subject, func() ([]string, bool) {
		violationsMu.Lock()
		defer violationsMu.Unlock()
		if slices.ContainsFunc(violations, func(violation string) bool { return strings.Contains(violation, want) }) {
			return nil, true
		}
		return slices.Clone(violations), false
	})
	if _, err := adminJS.Consumer(ctx, bus.Stream, otherDispatch); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Fatalf("the admin's read of %s = %v, want it not found", otherDispatch, err)
	}

	t.Log("--- while Dispatch is down, a new connection is admitted on the answer held about PRIV")
	// The stand-in answers 503 only while it is down, and counts each call under the lock it reads
	// down under, so every call past callsAtDown was answered 503, and a kept-answer line whose error
	// names that 503 is a read of PRIV the service made in this outage. The line comes after the
	// refresh has settled what it holds, so a connection made after it is decided on that.
	const keptMessage = "natscallout: Dispatch could not be asked about a project, so the answer held about it is kept"
	dispatch.SetDown(true)
	callsAtDown := dispatch.Calls()
	type outageReading struct {
		callsWhileDown int
		log            string
	}
	testwait.Until(t, "the auth service to log a read of PRIV that Dispatch failed while down", func() (outageReading, bool) {
		log := broker.Log()
		calls := dispatch.Calls() - callsAtDown
		failed := slices.ContainsFunc(recordsWith(log, keptMessage, map[string]any{"question": "project PRIV"}), func(record map[string]any) bool {
			text, _ := record["error"].(string)
			return strings.Contains(text, "/api/v1/access/projects/PRIV 503")
		})
		return outageReading{callsWhileDown: calls, log: log}, calls > 0 && failed
	})
	whileDown, err := connect()
	if err != nil {
		t.Fatalf("a new connection of the held daemon of PRIV, made after Dispatch failed the service's read, = %v; want it admitted on the answer held about PRIV", err)
	}
	defer whileDown.Close()
	whileDownJS, err := jetstream.New(whileDown)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := whileDownJS.CreateOrUpdateConsumer(ctx, bus.Stream, consumer(privDispatch)); err != nil {
		t.Fatalf("the held daemon of PRIV could not create %s on %s again while Dispatch is down: %v", privDispatch, issueFilter, err)
	}
	// The first connection's refusal already left one line naming subject in the server's log and
	// one violation naming it, and its create has returned, so this waits on each count rising past
	// what it was just before this create rather than on its presence.
	violationsNaming := func() ([]string, int) {
		violationsMu.Lock()
		defer violationsMu.Unlock()
		count := 0
		for _, violation := range violations {
			if strings.Contains(violation, want) {
				count++
			}
		}
		return slices.Clone(violations), count
	}
	logged := strings.Count(server.Log(), wantLog)
	_, received := violationsNaming()
	refusedCtx, cancelRefused := context.WithCancel(ctx)
	defer cancelRefused()
	refusedWhileDown := make(chan error, 1)
	go func() {
		_, err := whileDownJS.CreateOrUpdateConsumer(refusedCtx, bus.Stream, consumer(otherDispatch))
		refusedWhileDown <- err
	}()
	testwait.Until(t, "the server to log another refusal of "+subject+", the connection's made while Dispatch is down", func() (string, bool) {
		log := server.Log()
		return log, strings.Count(log, wantLog) > logged
	})
	cancelRefused()
	if err := testwait.Receive(t, "the refused create of "+otherDispatch+" while Dispatch is down to return after cancellation", refusedWhileDown); err == nil {
		t.Fatalf("the held daemon of PRIV created %s while Dispatch is down", otherDispatch)
	}
	testwait.Until(t, "the connection made while Dispatch is down to receive a violation naming "+subject, func() ([]string, bool) {
		seen, count := violationsNaming()
		return seen, count > received
	})
	if _, err := adminJS.Consumer(ctx, bus.Stream, otherDispatch); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Fatalf("the admin's read of %s while Dispatch is down = %v, want it not found", otherDispatch, err)
	}
	whileDown.Close()
	dispatch.SetDown(false)

	t.Log("--- once Dispatch answers that the person no longer sees PRIV, a new connection is refused")
	dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private"})
	testwait.Until(t, "a new connection to be refused after Dispatch revokes access to PRIV", func() (error, bool) {
		next, err := connect()
		if err == nil {
			next.Close()
		}
		return err, errors.Is(err, nats.ErrAuthorization)
	})
	metricsAddr := broker.MetricsAddr(t)
	testwait.Until(t, "broker_nats_callout_decisions_total to count a project_not_visible refusal", func() (float64, bool) {
		notVisible := 0.0
		for labels, value := range scrapeMetric(t, metricsAddr, "broker_nats_callout_decisions_total") {
			if strings.Contains(labels, `reason="project_not_visible"`) {
				notVisible += value
			}
		}
		return notVisible, notVisible >= 1
	})
}
