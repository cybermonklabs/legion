package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func listenerAccessService(t *testing.T, rig *privateRig, handle func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error)) {
	t.Helper()
	service := setupPublishTestClientOn(t, rig.url)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), service, handle)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	access := bus.NewDispatchSessionAccess(rig.harness.client)
	rig.deps.receivingReports = newReceivingReports(rig.harness.client, access, rig.harness.config.logger)
	rig.deps.delivery.sessionAccess = access
	rig.relays.cfg.sessionAccess = access
	rigPrivacyAnswer(t, rig, bus.PrivacyAnswerRestricted)
	if err := service.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
}

func TestARegistrationAnswersWhileItsSessionUseReportIsPending(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var reports atomic.Int32
	listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Item == nil {
			reports.Add(1)
			arrived <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return bus.DispatchSessionAccessAnswer{}, ctx.Err()
			}
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	token := rig.namedToken(privIntruder, "INFRA")
	answer := make(chan int, 1)
	go func() { answer <- rig.subscribe(t, token, privIntruder, infraEvent).Code }()
	testwait.Receive(t, "the background session-use request", arrived)
	if got := testwait.Receive(t, "the registration answer before the report finishes", answer); got != http.StatusOK {
		t.Fatalf("registration status = %d, want 200", got)
	}
	entry, revision, found := rig.deps.sessions.CachedWithRevision(privIntruder)
	if !found || entry.Receiving == nil || entry.Receiving.Settled {
		t.Fatalf("pending report lost or settled the receiving credential: %+v", entry)
	}
	marker, _ := rig.storeEvent(t, infraEvent)
	if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != marker.EventID {
		t.Fatalf("first frame = %s, want %s", got, marker.EventID)
	}
	unblock()
	awaitReceivingReports(t, rig)
	if current, currentRevision, found := rig.deps.sessions.CachedWithRevision(privIntruder); !found || currentRevision != revision || current.Receiving == nil || current.Receiving.Settled || entry.Receiving.Settled {
		t.Fatalf("background completion rewrote or mutated the registration: %+v revision=%d want=%d", current, currentRevision, revision)
	}
	for range 2 {
		requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, "the identical heartbeat")
	}
	current, _, found := rig.deps.sessions.CachedWithRevision(privIntruder)
	if !found || current.Receiving == nil || !current.Receiving.Settled {
		t.Fatalf("the next heartbeat did not store the completed report: %+v", current)
	}
	if got := reports.Load(); got != 1 {
		t.Fatalf("identical settled credential reported %d uses, want one", got)
	}
}

func TestAFailedSessionUseReportKeepsItsCredentialAndRetries(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"failed", "refused", "unsettled", "settled"} {
		t.Run(outcome, func(t *testing.T) {
			rig := newPrivateRig(t)
			var reports atomic.Int32
			listenerAccessService(t, rig, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				reports.Add(1)
				switch outcome {
				case "failed":
					return bus.DispatchSessionAccessAnswer{}, errors.New("database unavailable")
				case "refused":
					return bus.DispatchSessionAccessAnswer{Settled: true}, nil
				case "unsettled":
					return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
				default:
					return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
				}
			})
			token := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, "the first registration")
			awaitReceivingReports(t, rig)
			requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, "the identical heartbeat")
			awaitReceivingReports(t, rig)
			wantReports := int32(2)
			if outcome == "settled" {
				wantReports = 1
			}
			if got := reports.Load(); got != wantReports {
				t.Errorf("reports = %d, want %d", got, wantReports)
			}
			entry, state := rig.deps.sessions.Lookup(privIntruder)
			credential, known := entry.ReceivingCredential()
			if state != session.Live || !known || !credential.Equal(listenerwire.SessionCredential{Person: "outside@example.com", Projects: []string{"INFRA"}, Broker: true, HeldTo: "INFRA"}) {
				t.Fatalf("the report outcome lost the live receiving credential: %+v state=%s", entry, state)
			}
			if entry.Receiving.Settled != (outcome == "settled") {
				t.Errorf("stored settled = %t after %s", entry.Receiving.Settled, outcome)
			}
		})
	}
}

func TestAnUnsettledReportLeavesTheNextListenerToReportTheCredential(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		settled bool
		want    int32
	}{
		{"an edge's report, which Dispatch never settles", false, 1},
		{"a settled report", true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newPrivateRig(t)
			var reports atomic.Int32
			listenerAccessService(t, rig, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				reports.Add(1)
				return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: row.settled}, nil
			})
			token := rig.namedToken(privIntruder, "INFRA")
			for _, call := range []string{"the registration at the first listener", "the heartbeat that stores the answer"} {
				requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, call)
				awaitReceivingReports(t, rig)
			}
			rig.deps.receivingReports.stop()
			rig.deps.receivingReports = newReceivingReports(rig.harness.client, rig.deps.receivingReports.access, rig.harness.config.logger)
			reports.Store(0)
			requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, "the registration at a listener that shares only the stores")
			awaitReceivingReports(t, rig)
			if got := reports.Load(); got != row.want {
				t.Errorf("the next listener reported the credential %d times, want %d", got, row.want)
			}
		})
	}
}

// TestARegistrationWithFewerProjectsReportsItsOwnCredential: the use of a credential with three
// projects is reported and stored so. A registration whose token names two of them narrows the stored
// credential to those two before it is admitted, and still reports the use of its own.
func TestARegistrationWithFewerProjectsReportsItsOwnCredential(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	reported := make(chan listenerwire.SessionCredential, 4)
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Item == nil {
			reported <- request.Credential.Clone()
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	credential := func(projects ...string) listenerwire.SessionCredential {
		return listenerwire.SessionCredential{Person: "outside@example.com", Projects: projects, Broker: true}
	}
	register := func(what string, projects ...string) {
		t.Helper()
		token := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", projects...)
		requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, what)
		awaitReceivingReports(t, rig)
	}
	wide, narrow := []string{"INFRA", "OPS", "PRIV"}, []string{"INFRA", "OPS"}
	register("the registration with three projects", wide...)
	register("the heartbeat that stores its report", wide...)
	if got := testwait.Receive(t, "the report of three projects", reported); !got.Equal(credential(wide...)) {
		t.Fatalf("the first registration reported %+v, want %+v", got, credential(wide...))
	}
	if entry, _ := rig.deps.sessions.Lookup(privIntruder); entry.Receiving == nil || !entry.Receiving.Settled || len(reported) != 0 {
		t.Fatalf("precondition: the entry receives under %+v with %d reports more, want one report, stored", entry.Receiving, len(reported))
	}

	register("the registration with two projects", narrow...)

	select {
	case got := <-reported:
		if !got.Equal(credential(narrow...)) {
			t.Errorf("the registration with two projects reported %+v, want %+v", got, credential(narrow...))
		}
	default:
		t.Error("the registration with two projects reported no use of its credential")
	}
}

func TestARegistrationRefusedAfterItsAdmissionReportsNoUse(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	var withoutToken atomic.Int32
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Item == nil && !request.Credential.Broker {
			withoutToken.Add(1)
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner, privTopic), http.StatusOK, "the registration with a token")
	records, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := records.Delete(privOwner); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, sessionID string
		status          int
		reports         int32
	}{
		{"a registration without a token over the token's entry", privOwner, http.StatusForbidden, 0},
		{"control: one of a new session", "ses_registers_without_a_token", http.StatusOK, 1},
	} {
		requireStatus(t, rig.callShared(t, http.MethodPost, subscribeRoute, consumerRegistration(row.sessionID, "epoch-1")), row.status, row.name)
		awaitReceivingReports(t, rig)
		if got := withoutToken.Load(); got != row.reports {
			t.Errorf("after %s, %d uses without a token were reported, want %d", row.name, got, row.reports)
		}
	}
}

func TestReceivingReportsReadOnlyTheCachedPriorCredential(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	token := rig.namedToken(privIntruder, "INFRA")
	requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the receiving registration")
	entry, state := rig.deps.sessions.Lookup(privIntruder)
	held, known := entry.ReceivingCredential()
	if state != session.Live || !known {
		t.Fatalf("the registration supplied no receiving credential: %+v state=%s", entry, state)
	}
	arrived := make(chan listenerwire.SessionCredential, 2)
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		arrived <- request.Credential.Clone()
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	})
	var reads atomic.Int32
	faultSessionReads(t, rig.deps.consumers, rig.deps.sessions, func(string) error {
		reads.Add(1)
		return errors.New("the session store cannot answer")
	})
	same := rig.deps.reportReceiving(t.Context(), privIntruder, *held)
	if receivingChanged(same) {
		t.Fatal("an unchanged cached credential was treated as a credential change")
	}
	awaitReceivingReports(t, rig)
	testwait.Receive(t, "the cached credential's use report", arrived)
	next := held.Clone()
	next.HeldTo = "PRIV"
	changed := rig.deps.reportReceiving(t.Context(), privIntruder, next)
	if !receivingChanged(changed) {
		t.Fatal("a changed credential did not trigger receiving-change handling")
	}
	awaitReceivingReports(t, rig)
	testwait.Receive(t, "the changed credential's use report", arrived)
	if got := reads.Load(); got != 0 {
		t.Fatalf("use reporting read the session bucket %d times, want none", got)
	}
}

func awaitReceivingReports(t *testing.T, rig *privateRig) {
	t.Helper()
	testwait.Eventually(t, "the receiving reports to finish", func() bool {
		reports := rig.deps.receivingReports
		reports.mu.Lock()
		defer reports.mu.Unlock()
		return len(reports.pending) == 0
	})
}

func TestASessionWhoseReportGetsNoAnswerDropsNoOtherSessionsReport(t *testing.T) {
	t.Parallel()
	type report struct {
		session  string
		question *natsgo.Msg
	}
	rig := newPrivateRig(t)
	reported := make(chan report, 4*receivingReportWorkers)
	service := setupPublishTestClientOn(t, rig.url).Connection()
	if _, err := service.Subscribe(bus.DispatchSessionAccessSubject, func(question *natsgo.Msg) {
		var request bus.DispatchSessionAccessRequest
		if err := json.Unmarshal(question.Data, &request); err != nil {
			t.Errorf("read a report of use: %v", err)
		}
		reported <- report{request.Session, question}
	}); err != nil {
		t.Fatal(err)
	}
	if err := service.Flush(); err != nil {
		t.Fatal(err)
	}
	rig.deps.receivingReports = newReceivingReports(rig.harness.client, bus.NewDispatchSessionAccess(rig.harness.client), rig.harness.config.logger)
	rigPrivacyAnswer(t, rig, bus.PrivacyAnswerRestricted)
	use := func(sessionID string) {
		rig.deps.reportReceiving(t.Context(), sessionID, listenerwire.SessionCredential{Person: "alice@example.com", Projects: []string{"INFRA"}, Broker: true})
	}
	answer := func(held report) {
		t.Helper()
		if err := held.question.Respond([]byte(`{"allowed":true,"settled":true}`)); err != nil {
			t.Fatal(err)
		}
	}
	use("slow")
	slow := testwait.Receive(t, "the report that gets no answer", reported)
	var sent []report
	for i := range receivingReportWorkers - 1 {
		use(fmt.Sprintf("sent-%02d", i))
		sent = append(sent, testwait.Receive(t, "a report beside the one without an answer", reported))
	}
	var waiting []string
	for i := range receivingReportWorkers {
		waiting = append(waiting, fmt.Sprintf("waiting-%02d", i))
		use(waiting[i])
	}
	for _, held := range sent {
		answer(held)
	}
	var arrived []string
	for range waiting {
		next := testwait.Receive(t, "the report of a session that had to wait for another's", reported)
		arrived = append(arrived, next.session)
		answer(next)
	}
	slices.Sort(arrived)
	if !slices.Equal(arrived, waiting) {
		t.Errorf("Dispatch got the reports of %q, want one of each of %q", arrived, waiting)
	}
	answer(slow)
	awaitReceivingReports(t, rig)
}

func TestAReceivingUseReportDoesNotDelayRegistrationSideEffects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, person, proof string
		status              int
		failed              bool
	}{
		{"same principal/committed", "outside@example.com", "", http.StatusOK, false},
		{"same principal/failed", "outside@example.com", "", http.StatusOK, true},
		{"proven principal change/committed", "next@example.com", "current", http.StatusOK, false},
		{"proven principal change/failed", "next@example.com", "current", http.StatusOK, true},
		{"unproven principal change/missing proof", "next@example.com", "", http.StatusForbidden, false},
		{"unproven principal change/wrong proof", "next@example.com", "not-the-current-proof", http.StatusForbidden, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newPrivateRig(t)
			rig.handler = apiAuth(listenerAPIAuth{
				brokers: rig.brokers, edgeProjects: []string{"INFRA", "PRIV"}, logger: rig.harness.config.logger,
			}, rig.mux)
			arrived := make(chan listenerwire.SessionCredential, 1)
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			var delayed atomic.Bool
			var reports atomic.Int32
			listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item == nil {
					reports.Add(1)
					if delayed.Load() && row.status != http.StatusForbidden {
						arrived <- request.Credential.Clone()
						select {
						case <-release:
						case <-ctx.Done():
							return bus.DispatchSessionAccessAnswer{}, ctx.Err()
						}
						if row.failed {
							return bus.DispatchSessionAccessAnswer{}, errors.New("database unavailable")
						}
					}
				}
				return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
			})
			const oldTopic = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
			first := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA", "PRIV")
			initial := rig.subscribe(t, first, privIntruder, oldTopic)
			requireStatus(t, initial, http.StatusOK, "the original registration")
			var original listenerwire.SubscribeResponse
			if err := json.Unmarshal(initial.Body.Bytes(), &original); err != nil || original.RegistrationProof == "" {
				t.Fatalf("the original registration supplied no continuity proof: %s (%v)", initial.Body.String(), err)
			}
			requireStatus(t, rig.claimAs(t, first, privIntruder, privRole), http.StatusOK, "the original role claim")
			awaitReceivingReports(t, rig)
			ctx := testwait.Context(t)
			beforeKnown, found, err := rig.deps.known.Read(ctx, privIntruder)
			if err != nil || !found || !beforeKnown.PrincipalRecorded || beforeKnown.Principal != "person:outside@example.com" {
				t.Fatalf("the original known registration = %+v, found=%t err=%v", beforeKnown, found, err)
			}
			beforeRevision := testnats.LastSequence(t, rig.harness.client.Conn, bus.KnownSessionBucket, privIntruder)
			beforeClaim, err := rig.deps.registry.RoleClaimFromLeader(ctx, privRole)
			if err != nil || beforeClaim.HolderSessionID != privIntruder {
				t.Fatalf("the original role claim = %+v (%v)", beforeClaim, err)
			}
			_, beforeInterest, err := rig.deps.registry.FromLeader(ctx, privIntruder)
			if err != nil {
				t.Fatal(err)
			}
			beforeEntry, found, err := rig.deps.sessions.StoredByWriter(ctx, privIntruder)
			if err != nil || !found {
				t.Fatalf("the original live registration = %+v, found=%t err=%v", beforeEntry, found, err)
			}
			beforeProjects, admitted := rig.deps.consumers.admissions.of(privIntruder)
			if !admitted || !slices.Equal(beforeProjects, []string{"INFRA", "PRIV"}) {
				t.Fatalf("the original consumer admission = %v, admitted=%t", beforeProjects, admitted)
			}
			beforeConsumer, err := rig.deps.consumers.consumers.Info(ctx, privIntruder)
			if err != nil {
				t.Fatal(err)
			}
			requireUnchanged := func(stage string) {
				t.Helper()
				known, found, err := rig.deps.known.Read(ctx, privIntruder)
				revision := testnats.LastSequence(t, rig.harness.client.Conn, bus.KnownSessionBucket, privIntruder)
				if err != nil || !found || revision != beforeRevision || !reflect.DeepEqual(known, beforeKnown) {
					t.Errorf("%s: the known registration changed: %+v, found=%t revision=%d want=%d err=%v", stage, known, found, revision, beforeRevision, err)
				}
				claim, err := rig.deps.registry.RoleClaimFromLeader(ctx, privRole)
				if err != nil || !reflect.DeepEqual(claim, beforeClaim) {
					t.Errorf("%s: the role claim changed: %+v (%v)", stage, claim, err)
				}
				if interest, revision, err := rig.deps.registry.FromLeader(ctx, privIntruder); err != nil || revision != beforeInterest {
					t.Errorf("%s: the interest row changed: %+v revision=%d want=%d err=%v", stage, interest, revision, beforeInterest, err)
				}
				entry, found, err := rig.deps.sessions.StoredByWriter(ctx, privIntruder)
				if err != nil || !found || !reflect.DeepEqual(entry, beforeEntry) {
					t.Errorf("%s: the live registration changed: %+v, found=%t err=%v", stage, entry, found, err)
				}
				if projects, admitted := rig.deps.consumers.admissions.of(privIntruder); !admitted || !slices.Equal(projects, beforeProjects) {
					t.Errorf("%s: the consumer admission changed: projects=%v admitted=%t", stage, projects, admitted)
				}
				consumer, err := rig.deps.consumers.consumers.Info(ctx, privIntruder)
				if err != nil {
					t.Fatalf("%s: read the session consumer: %v", stage, err)
				}
				if consumer.Name != beforeConsumer.Name || !reflect.DeepEqual(consumer.Config, beforeConsumer.Config) {
					t.Errorf("%s: the session consumer changed: %+v", stage, consumer.Config)
				}
			}
			nextCaller := rig.caller
			if row.person != "outside@example.com" {
				nextCaller = ciphertokentest.NewCaller(t)
			}
			const nextToken = "replacement-receiving-credential"
			claims := sessionAnswer(privIntruder, row.person, nextCaller.JKT())
			claims.Projects = []string{"INFRA"}
			rig.broker.Says(nextToken, claims)
			proof := row.proof
			if proof == "current" {
				proof = original.RegistrationProof
			}
			body, err := json.Marshal(listenerwire.SubscribeRequest{
				SessionID: privIntruder, Topics: []string{infraEvent}, SelfSubscribed: true, RegistrationProof: proof,
				Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
			})
			if err != nil {
				t.Fatal(err)
			}
			request := brokerTokenRequest(t, nextCaller, http.MethodPost, "/v1/interests/subscribe", nextToken, string(body))
			beforeReports := reports.Load()
			delayed.Store(true)
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, request)
				answer <- response
			}()
			if row.status != http.StatusForbidden {
				reported := testwait.Receive(t, "the replacement credential's delayed use report", arrived)
				want := listenerwire.SessionCredential{Person: row.person, Projects: []string{"INFRA"}, Broker: true}
				if !reported.Equal(want) {
					t.Fatalf("the replacement use report = %+v, want %+v", reported, want)
				}
			}
			response := testwait.Receive(t, "the replacement registration's answer", answer)
			requireStatus(t, response, row.status, "the replacement registration")
			if row.status == http.StatusOK {
				unblock()
				awaitReceivingReports(t, rig)
			}
			wantReports := int32(1)
			if row.status == http.StatusForbidden {
				wantReports = 0
			}
			if count := reports.Load() - beforeReports; count != wantReports {
				t.Errorf("the replacement registration reported %d uses, want %d", count, wantReports)
			}
			if row.status != http.StatusOK {
				requireUnchanged("after the refused registration")
				return
			}
			known, found, err := rig.deps.known.Read(ctx, privIntruder)
			if err != nil || !found || !known.PrincipalRecorded || known.Principal != "person:"+row.person || known.KeyThumbprint != nextCaller.JKT() {
				t.Errorf("the committed registration did not replace its known principal and key: %+v, found=%t err=%v", known, found, err)
			}
			if claim, err := rig.deps.registry.RoleClaimFromLeader(ctx, privRole); err != nil || claim.HolderSessionID != "" {
				t.Errorf("the committed registration did not release its refused role: %+v (%v)", claim, err)
			}
			if projects, admitted := rig.deps.consumers.admissions.of(privIntruder); !admitted || !slices.Equal(projects, []string{"INFRA"}) {
				t.Errorf("the committed registration did not narrow its consumer admission: projects=%v admitted=%t", projects, admitted)
			}
			current, found, err := rig.deps.sessions.StoredByWriter(ctx, privIntruder)
			credential, knownCredential := current.ReceivingCredential()
			want := listenerwire.SessionCredential{Person: row.person, Projects: []string{"INFRA"}, Broker: true}
			if err != nil || !found || !knownCredential || !credential.Equal(want) || current.AdmissionToken == beforeEntry.AdmissionToken {
				t.Errorf("the committed registration did not install its receiving credential: %+v, found=%t err=%v", current, found, err)
			}
			consumer, err := rig.deps.consumers.consumers.Info(ctx, privIntruder)
			if err != nil {
				t.Fatal(err)
			}
			filters := append(slices.Clone(consumer.Config.FilterSubjects), consumer.Config.FilterSubject)
			if !slices.Contains(filters, infraEvent) || slices.Contains(filters, oldTopic) {
				t.Errorf("the committed registration's consumer filters = %v, want %s and not %s", filters, infraEvent, oldTopic)
			}
			receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
			marker, _ := rig.storeEvent(t, infraEvent)
			if frame := receiveFrames(t, receiver, 1)[0]; frame.item.EventID != marker.EventID {
				t.Errorf("the committed registration received %s, want %s", frame.item.EventID, marker.EventID)
			}
		})
	}
}

func TestReceivingReportsKeepCredentialOrderWithoutTheOperationDeadline(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	arrived := make(chan listenerwire.SessionCredential, 8)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var attempts atomic.Int32
	listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		arrived <- request.Credential.Clone()
		if attempts.Add(1) == 1 {
			select {
			case <-release:
				return bus.DispatchSessionAccessAnswer{}, errors.New("the first report failed")
			case <-ctx.Done():
				return bus.DispatchSessionAccessAnswer{}, ctx.Err()
			}
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	first := listenerwire.SessionCredential{Person: "first@example.com", Projects: []string{"INFRA"}}
	second := listenerwire.SessionCredential{Person: "second@example.com", Projects: []string{"PRIV"}}
	third := listenerwire.SessionCredential{Person: "third@example.com", Projects: []string{"NEXT"}}
	reported := rig.deps.reportReceiving(ctx, privIntruder, first)
	if got := testwait.Receive(t, "the first report despite the canceled operation", arrived); !got.Equal(first) {
		t.Fatalf("first report = %+v, want %+v", got, first)
	}
	for _, credential := range []listenerwire.SessionCredential{first, second, second, first, third} {
		rig.deps.reportReceiving(ctx, privIntruder, credential)
	}
	select {
	case got := <-arrived:
		t.Fatalf("later credential overtook the first report: %+v", got)
	default:
	}
	unblock()
	for _, want := range []listenerwire.SessionCredential{second, first, third} {
		if got := testwait.Receive(t, "the next ordered report", arrived); !got.Equal(want) {
			t.Errorf("report = %+v, want %+v", got, want)
		}
	}
	awaitReceivingReports(t, rig)
	if receivingFromContext(reported).Settled {
		t.Fatal("background completion mutated the operation's credential")
	}
	next := rig.deps.reportReceiving(t.Context(), privIntruder, third)
	if !receivingFromContext(next).Settled {
		t.Fatal("the next matching use did not consume its successful report")
	}
	select {
	case got := <-arrived:
		t.Fatalf("a duplicate queued or settled credential was reported: %+v", got)
	default:
	}
}

func TestAStaleReportSuccessDoesNotSettleALaterFailedCredential(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	first := listenerwire.SessionCredential{Person: "first@example.com", Projects: []string{"INFRA"}}
	second := listenerwire.SessionCredential{Person: "second@example.com", Projects: []string{"PRIV"}}
	arrived, release := make(chan listenerwire.SessionCredential, 4), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		arrived <- request.Credential.Clone()
		if request.Credential.Equal(first) {
			select {
			case <-release:
				return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
			case <-ctx.Done():
				return bus.DispatchSessionAccessAnswer{}, ctx.Err()
			}
		}
		return bus.DispatchSessionAccessAnswer{}, errors.New("the later credential report failed")
	})
	rig.deps.reportReceiving(t.Context(), privIntruder, first)
	testwait.Receive(t, "the delayed first credential report", arrived)
	pending := rig.deps.reportReceiving(t.Context(), privIntruder, second)
	unblock()
	if got := testwait.Receive(t, "the later credential's failed report", arrived); !got.Equal(second) {
		t.Fatalf("later report = %+v, want %+v", got, second)
	}
	awaitReceivingReports(t, rig)
	retry := rig.deps.reportReceiving(t.Context(), privIntruder, second)
	if receivingFromContext(pending).Settled || receivingFromContext(retry).Settled {
		t.Fatal("the first credential's success settled the later failed credential")
	}
	if got := testwait.Receive(t, "the later credential's next use report", arrived); !got.Equal(second) {
		t.Fatalf("retry = %+v, want %+v", got, second)
	}
	awaitReceivingReports(t, rig)
}

func TestReceivingReportsBoundPendingWorkAndStopWithTheListener(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	arrived := make(chan struct{}, receivingReportWorkers)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	listenerAccessService(t, rig, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		arrived <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return bus.DispatchSessionAccessAnswer{}, ctx.Err()
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	for index := range receivingReportWorkers {
		rig.deps.reportReceiving(t.Context(), fmt.Sprintf("bounded-%d", index), listenerwire.SessionCredential{Person: "alice"})
	}
	for range receivingReportWorkers {
		testwait.Receive(t, "an occupied listener report worker", arrived)
	}
	for index := range receivingReportLimit + 1 {
		ctx := rig.deps.reportReceiving(t.Context(), "bounded-0", listenerwire.SessionCredential{Person: fmt.Sprintf("queued-%d", index)})
		if receivingFromContext(ctx).Settled {
			t.Fatal("queued work was marked settled")
		}
	}
	overflow := rig.deps.reportReceiving(t.Context(), "overflow", listenerwire.SessionCredential{Person: "overflow"})
	if receivingFromContext(overflow).Settled {
		t.Fatal("work refused by the listener bound was marked settled")
	}
	reports := rig.deps.receivingReports
	reports.mu.Lock()
	workers, queued := len(reports.pending), reports.queued
	reports.mu.Unlock()
	if workers != receivingReportWorkers || queued != receivingReportLimit {
		t.Fatalf("report work = %d workers and %d queued, want %d and %d", workers, queued, receivingReportWorkers, receivingReportLimit)
	}
	reports.stop()
	awaitReceivingReports(t, rig)
	unblock()
	rig.deps.reportReceiving(t.Context(), "after-stop", listenerwire.SessionCredential{Person: "after-stop"})
	reports.mu.Lock()
	defer reports.mu.Unlock()
	if len(reports.pending) != 0 || reports.queued != 0 {
		t.Fatalf("stopped listener accepted report work: %+v", reports.pending)
	}
}

func TestReceivingRegistrationKeepsCredentialWithoutDispatch(t *testing.T) {
	t.Parallel()
	for _, configured := range []bool{false, true} {
		t.Run(fmt.Sprintf("configured=%t", configured), func(t *testing.T) {
			rig := newPrivateRig(t)
			if configured {
				rig.deps.receivingReports = newReceivingReports(rig.harness.client, bus.NewDispatchSessionAccess(rig.harness.client), rig.harness.config.logger)
			}
			token := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the standalone registration")
			entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privIntruder)
			credential, known := entry.ReceivingCredential()
			if err != nil || !found || !known || credential.Person != "outside@example.com" || entry.Receiving.Settled {
				t.Fatalf("standalone registration lost or settled its credential: %+v found=%t err=%v", entry, found, err)
			}
		})
	}
}

func TestAServiceClaimOnATokensRegistrationNeedsNoReceivingStorage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, mode string
		broker     bool
		want       int
	}{
		{"public service", bus.PrivacyAnswerOpen, false, http.StatusOK},
		{"restricted service", bus.PrivacyAnswerRestricted, false, http.StatusOK},
		{"unknown service, whose session's project the list does not hold", "", false, http.StatusServiceUnavailable},
		{"public broker", bus.PrivacyAnswerOpen, true, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newPrivateRig(t)
			listenerAccessService(t, rig, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
			})
			answer := listenerPrivacyAnswer(t, rig.harness.client, cmp.Or(row.mode, bus.PrivacyAnswerOpen))
			attachPrivacyAnswer(rig, answer)
			requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the receiving registration")
			awaitReceivingReports(t, rig)
			if row.mode == "" {
				losePrivacyAnswer(t, answer)
			}
			const role = "receiving-store-failure"
			var failures atomic.Int32
			faultSessionReads(t, rig.deps.consumers, rig.deps.sessions, func(key string) error {
				claim, err := rig.deps.registry.RoleClaimFromLeader(t.Context(), role)
				if err == nil && key == privIntruder && claim.HolderSessionID == privIntruder {
					failures.Add(1)
					return errors.New("receiving storage unavailable after the claim")
				}
				return nil
			})
			var response *httptest.ResponseRecorder
			if row.broker {
				response = rig.claimAs(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, role)
			} else {
				response = rig.callShared(t, http.MethodPost, "/v1/roles/set",
					fmt.Sprintf(`{"session_id":%q,"role":%q}`, privIntruder, role))
			}
			requireStatus(t, response, row.want, "the claim with failed receiving storage")
			if row.mode == "" {
				requireEdgeRefusal(t, response, row.want, privateProjectsUnknown, "the claim under an unread privacy answer")
			}
			if row.broker && failures.Load() == 0 {
				t.Fatal("the claim did not reach the receiving storage failure")
			}
			entry, _ := rig.deps.sessions.Lookup(privIntruder)
			credential, known := entry.ReceivingCredential()
			if !known || !credential.Equal(listenerwire.SessionCredential{Person: "outside@example.com", Projects: []string{"INFRA"}, Broker: true, HeldTo: "INFRA"}) {
				t.Errorf("the claim left the registration %+v, want the credential its token registered with", entry)
			}
		})
	}
}

func TestAServiceClaimKeepsTheScopeAndCredentialOfATokensRegistration(t *testing.T) {
	t.Parallel()
	const missing, role = "ses_no_such_session", "lead-reviewer"
	rig := newPrivateRig(t)
	ctx := testwait.Context(t)
	registered := listenerwire.SessionCredential{Person: "outside@example.com", Projects: []string{"PRIV"}, Broker: true, HeldTo: "PRIV"}
	uses, judged := make(chan listenerwire.SessionCredential, 8), make(chan listenerwire.SessionCredential, 1)
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Item == nil {
			uses <- request.Credential.Clone()
			return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
		}
		var credential listenerwire.SessionCredential
		if request.Credential != nil {
			credential = request.Credential.Clone()
		}
		select {
		case judged <- credential:
		default:
		}
		return bus.DispatchSessionAccessAnswer{Allowed: credential.Equal(registered)}, nil
	})
	requireNoUse := func(after string) {
		t.Helper()
		awaitReceivingReports(t, rig)
		select {
		case use := <-uses:
			t.Errorf("%s reported a use of PRIV's session by %+v, want none", after, use)
		default:
		}
	}
	rig.makePrivate(t, "PRIV")
	receiver := startSessionStandIn(t, rig.url, privOwner, answerDone)
	owner := rig.namedToken(privOwner, "PRIV")
	registration, err := json.Marshal(listenerwire.SubscribeRequest{
		SessionID: privOwner, Title: unplacedTitle, Dir: unplacedDir, Topics: []string{privEvent}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	register := func() *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPost, owner, "/v1/interests/subscribe", string(registration))
	}
	requireStatus(t, register(), http.StatusOK, "PRIV's session's registration")
	if use := testwait.Receive(t, "the report of the registration's use", uses); !use.Equal(registered) {
		t.Errorf("the registration reported %+v, want %+v", use, registered)
	}
	claim := fmt.Sprintf(`{"session_id":%q,"role":%q}`, privOwner, role)
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/roles/set", claim), http.StatusNotFound, "the shared bearer's claim of a free role for PRIV's session")
	requireStatus(t, rig.callDispatch(t, http.MethodPost, "/v1/roles/set", claim), http.StatusOK, "Dispatch's claim of a free role for PRIV's session")
	if holder := rig.holder(t, role); holder != privOwner {
		t.Fatalf("the claim of %s names %q, want %s", role, holder, privOwner)
	}
	requireNoUse("Dispatch's claim")

	entry, found, err := rig.deps.sessions.StoredByWriter(ctx, privOwner)
	credential, recorded := entry.ReceivingCredential()
	if err != nil || !found || !entry.BrokerToken || !slices.Equal(entry.Projects, []string{"PRIV"}) || !recorded || !credential.Equal(registered) {
		t.Errorf("Dispatch's claim left the registration %+v (found=%t err=%v), want its token's projects, broker mark and credential", entry, found, err)
	}
	record, found, err := rig.deps.known.Read(ctx, privOwner)
	if err != nil || !found || !record.ScopeRecorded() || !slices.Equal(record.ScopeProjects(), []string{"PRIV"}) {
		t.Errorf("Dispatch's claim left the known-session record %+v (found=%t err=%v), want PRIV's scope", record, found, err)
	}

	outsider, reader := rig.namedToken(privIntruder, "INFRA"), rig.personToken("ses_priv_reader", "INFRA", "PRIV")
	send := func(target string) *httptest.ResponseRecorder { return rig.sendTo(t, outsider, target) }
	requireShown := func(path string) {
		t.Helper()
		read := rig.call(t, http.MethodGet, reader, path, "")
		if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), unplacedTitle) {
			t.Errorf("GET %s with a token that names PRIV answers %d %s, want the session's title", path, read.Code, read.Body.String())
		}
	}
	requireAsMissing(t, "the INFRA token's read of the live session", http.StatusNotFound, privOwner, missing, rig.reads(t, outsider, "/v1/registry/%s"))
	requireAsMissing(t, "the INFRA token's list of the live session", http.StatusOK, privOwner, missing, rig.reads(t, outsider, "/v1/sessions?ids=%s"))
	requireAsMissing(t, "the INFRA token's send to the live session", http.StatusNotFound, privOwner, missing, send)
	requireShown("/v1/registry/" + privOwner)

	item := routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", "for PRIV's session")), privEvent, "")
	if _, err := rig.harness.client.JS().Publish(privEvent, item); err != nil {
		t.Fatalf("store PRIV's item: %v", err)
	}
	if got := testwait.Receive(t, "the listener's question about PRIV's item", judged); !got.Equal(registered) {
		t.Fatalf("PRIV's item is judged by %+v, want the credential of the registration, %+v", got, registered)
	}
	if frame := receiveFrames(t, receiver, 1)[0]; frame.item.Source != "dispatch" || frame.item.Topic != privEvent {
		t.Errorf("PRIV's session received %+v, want PRIV's item", frame.item)
	}

	requireStatus(t, register(), http.StatusOK, "the next registration of PRIV's session")
	requireNoUse("the next registration under the reported credential")
	if entry, _ := rig.deps.sessions.Lookup(privOwner); entry.Receiving == nil || !entry.Receiving.Settled || !entry.Receiving.Credential.Equal(registered) {
		t.Errorf("the next registration stored %+v, want its token's credential with its use reported", entry)
	}

	stopSession(t, rig.mux, privOwner, "")
	testwait.Eventually(t, "the copy of the stopped session's record", func() bool {
		copied, held := rig.deps.known.Get(privOwner)
		stored, found, err := rig.deps.known.Read(ctx, privOwner)
		return held && found && err == nil && slices.Equal(copied.ScopeProjects(), stored.ScopeProjects())
	})
	requireAsMissing(t, "the INFRA token's read of the stopped session", http.StatusNotFound, privOwner, missing, rig.reads(t, outsider, "/v1/registry/%s?include=stopped"))
	requireAsMissing(t, "the INFRA token's send to the stopped session", http.StatusNotFound, privOwner, missing, send)
	requireShown("/v1/registry/" + privOwner + "?include=stopped")
}

func TestTheReceivingCredentialViewIsDispatchOnly(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the registration")
	response := rig.callShared(t, http.MethodGet, "/v1/registry/"+privIntruder+"?view="+listenerwire.SessionAccessView, "")
	if response.Code != http.StatusForbidden {
		t.Fatalf("shared caller read receiving credential: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestAKnownSessionRecordDoesNotAuthorizeACurrentReceivingCredential(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	listenerAccessService(t, rig, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	token := rig.namedToken(privIntruder, "INFRA")
	requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the receiving registration")
	view := func(sessionID string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/v1/registry/"+sessionID+"?view="+listenerwire.SessionAccessView, nil)
		request = request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
		response := httptest.NewRecorder()
		rig.mux.ServeHTTP(response, request)
		return response
	}
	read := func() listenerwire.SessionAccessRegistration {
		t.Helper()
		response := view(privIntruder)
		requireStatus(t, response, http.StatusOK, "Dispatch's authenticated receiving-credential read")
		var registration listenerwire.SessionAccessRegistration
		if err := json.Unmarshal(response.Body.Bytes(), &registration); err != nil {
			t.Fatal(err)
		}
		return registration
	}
	if current := read(); current.Credential == nil || current.Registration == "" {
		t.Fatalf("the live registration has no authenticated credential identity: %+v", current)
	}
	requireStatus(t, rig.call(t, http.MethodDelete, token, "/v1/sessions/"+privIntruder, ""), http.StatusOK, "the clean stop")
	if historical := read(); historical.Credential != nil || historical.Registration != "" {
		t.Fatalf("the known-only record authorized a current receiving credential: %+v", historical)
	}
	requireStatus(t, view("ses_never_registered"), http.StatusNotFound, "Dispatch's read of a session that never registered")
}
