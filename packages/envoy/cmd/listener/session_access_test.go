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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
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
	rig.deps.sessionAccess = access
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
			use := oauthwire.NumberedUse{
				Kind: oauthwire.UseRecord, Session: privIntruder, Principal: new("account:original"),
				TokenUse: oauthwire.TokenUse{
					Person: new("Outside@Example.com"), Service: new(""), HeldFor: new("Original Holder"),
					ProjectScope: new(ciphertoken.ProjectScopeConsented),
				},
				Principals: []string{}, CoveredBy: []int64{},
			}
			listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Session != privIntruder || !reflect.DeepEqual(request.Credential.SessionUse, &use) {
					t.Errorf("reported session-use evidence = %+v for %s, want the exact authenticated record %+v", request.Credential.SessionUse, request.Session, use)
				}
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
			const token = "exact-receiving-credential"
			claims := sessionAnswer(privIntruder, "Outside@Example.com", rig.caller.JKT())
			claims.ProjectScope, claims.Scope = ciphertoken.ProjectScopeConsented, oauthwire.ScopePerson
			claims.SignIn, claims.SessionUse = "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d11", &use
			rig.broker.Says(token, claims)
			requireStatus(t, rig.subscribe(t, token, "another-session"), http.StatusForbidden, "a registration outside the authenticated session")
			requireStatus(t, rig.claimAs(t, token, "another-session", "another-sessions-role"), http.StatusForbidden, "a claim outside the authenticated session")
			if reports.Load() != 0 {
				t.Fatal("a refused registration or claim reported another session's use")
			}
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
			if state != session.Live || !known || !credential.Equal(bus.SessionCredential{
				Person: "outside@example.com", Projects: []string{}, Broker: true, SessionUse: &use,
			}) {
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
			rig.deps.receivingReports = nil
			rig.deps.initReceivingReports(rig.harness.config.logger)
			reports.Store(0)
			requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, "the registration at a listener that shares only the stores")
			awaitReceivingReports(t, rig)
			if got := reports.Load(); got != row.want {
				t.Errorf("the next listener reported the credential %d times, want %d", got, row.want)
			}
		})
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
	arrived := make(chan bus.SessionCredential, 2)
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

func TestReceivingCredentialCopiesTheAuthenticatedRawEvidence(t *testing.T) {
	t.Parallel()
	projects := []string{"INFRA"}
	raw := &oauthwire.NumberedUse{
		Kind: oauthwire.UseRecord, Session: privIntruder, Principal: new("account:original"),
		TokenUse: oauthwire.TokenUse{
			Person: new("Outside@Example.com"), Service: new(""), HeldFor: new("Original Holder"),
			ProjectScope: new(oauthwire.ProjectScopeReadNamed), Projects: &projects,
		},
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", nil)
	request = request.WithContext(withBrokerCaller(request.Context(), ciphertoken.Caller{
		Session: privIntruder, Person: "Outside@Example.com", Projects: []string{"INFRA"},
		ProjectScope: ciphertoken.ProjectScopeNamed, SessionUse: raw,
	}))
	first := receivingCredential(request)
	want := first.Clone()
	if first.Person != "outside@example.com" || first.HeldTo != "INFRA" || !reflect.DeepEqual(first.SessionUse, raw) {
		t.Fatalf("captured credential = %+v, want normalized registration facts and exact raw evidence %+v", first, raw)
	}
	*raw.HeldFor = "Later Holder"
	(*raw.Projects)[0] = "NEXT"
	current := receivingCredential(request)
	*current.SessionUse.Person = "current@example.com"
	*current.SessionUse.ProjectScope = "person"
	if !reflect.DeepEqual(first, want) || *raw.Person != "Outside@Example.com" ||
		*raw.ProjectScope != oauthwire.ProjectScopeReadNamed || *current.SessionUse.HeldFor != "Later Holder" {
		t.Fatal("a later capture or caller mutation rewrote earlier authenticated evidence")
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
			arrived := make(chan bus.SessionCredential, 1)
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
				want := bus.SessionCredential{Person: row.person, Projects: []string{"INFRA"}, Broker: true}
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
			want := bus.SessionCredential{Person: row.person, Projects: []string{"INFRA"}, Broker: true}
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
	arrived := make(chan bus.SessionCredential, 8)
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
	first := bus.SessionCredential{
		Person: "same@example.com", Projects: []string{"INFRA"}, Broker: true,
		SessionUse: &oauthwire.NumberedUse{
			Kind: oauthwire.UseRecord, Session: privIntruder, Principal: new("account:original"),
			TokenUse: oauthwire.TokenUse{HeldFor: new("first"), ProjectScope: new("person")},
			Principals: []string{}, CoveredBy: []int64{},
		},
	}
	second := first.Clone()
	second.SessionUse.HeldFor = new("second")
	third := second.Clone()
	third.SessionUse.Projects = new([]string{})
	reported := rig.deps.reportReceiving(ctx, privIntruder, first)
	if got := testwait.Receive(t, "the first report despite the canceled operation", arrived); !reflect.DeepEqual(got, first) {
		t.Fatalf("first report = %+v, want %+v", got, first)
	}
	for _, credential := range []bus.SessionCredential{first, second, second, first, third} {
		rig.deps.reportReceiving(ctx, privIntruder, credential)
	}
	wantFirst, wantSecond, wantThird := first.Clone(), second.Clone(), third.Clone()
	*first.SessionUse.HeldFor = "changed after capture"
	*second.SessionUse.HeldFor = "changed after queuing"
	*third.SessionUse.ProjectScope = "changed after queuing"
	select {
	case got := <-arrived:
		t.Fatalf("later credential overtook the first report: %+v", got)
	default:
	}
	unblock()
	for _, want := range []bus.SessionCredential{wantSecond, wantFirst, wantThird} {
		if got := testwait.Receive(t, "the next ordered report", arrived); !reflect.DeepEqual(got, want) {
			t.Errorf("report = %+v, want %+v", got, want)
		}
	}
	awaitReceivingReports(t, rig)
	if receivingFromContext(reported).Settled {
		t.Fatal("background completion mutated the operation's credential")
	}
	if !reflect.DeepEqual(receivingFromContext(reported).Credential, wantFirst) {
		t.Fatal("later source changes rewrote the operation's original evidence")
	}
	next := rig.deps.reportReceiving(t.Context(), privIntruder, wantThird)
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
	first := bus.SessionCredential{
		Person: "same@example.com", Projects: []string{"INFRA"}, Broker: true,
		SessionUse: &oauthwire.NumberedUse{
			Kind: oauthwire.UseRecord, Session: privIntruder,
			TokenUse: oauthwire.TokenUse{HeldFor: new("first")},
		},
	}
	second := first.Clone()
	second.SessionUse.HeldFor = new("second")
	arrived, release := make(chan bus.SessionCredential, 4), make(chan struct{})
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
		rig.deps.reportReceiving(t.Context(), fmt.Sprintf("bounded-%d", index), bus.SessionCredential{Person: "alice"})
	}
	for range receivingReportWorkers {
		testwait.Receive(t, "an occupied listener report worker", arrived)
	}
	for index := range receivingReportLimit + 1 {
		ctx := rig.deps.reportReceiving(t.Context(), "bounded-0", bus.SessionCredential{Person: fmt.Sprintf("queued-%d", index)})
		if receivingFromContext(ctx).Settled {
			t.Fatal("queued work was marked settled")
		}
	}
	overflow := rig.deps.reportReceiving(t.Context(), "overflow", bus.SessionCredential{Person: "overflow"})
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
	rig.deps.reportReceiving(t.Context(), "after-stop", bus.SessionCredential{Person: "after-stop"})
	reports.mu.Lock()
	defer reports.mu.Unlock()
	if len(reports.pending) != 0 || reports.queued != 0 {
		t.Fatalf("stopped listener accepted report work: %+v", reports.pending)
	}
}

func TestReceivingRegistrationKeepsCredentialWithoutDispatch(t *testing.T) {
	t.Parallel()
	for _, configured := range []bool{false, true} {
		for _, evidence := range []string{"absent", "another session"} {
			t.Run(fmt.Sprintf("configured=%t/evidence=%s", configured, evidence), func(t *testing.T) {
				rig := newPrivateRig(t)
				if configured {
					rig.deps.sessionAccess = bus.NewDispatchSessionAccess(rig.harness.client)
				}
				const token = "legacy-or-mismatched-evidence"
				answer := sessionAnswer(privIntruder, "outside@example.com", rig.caller.JKT())
				answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopeNamed, []string{"INFRA"}
				if evidence == "another session" {
					answer.SessionUse = &oauthwire.NumberedUse{
						Kind: oauthwire.UseRecord, Session: "another-session", Principal: new("account:other"),
						TokenUse: oauthwire.TokenUse{
							Person: new(answer.Person), Service: new(answer.Service),
							ProjectScope: new(answer.ProjectScope), Projects: new([]string{"INFRA"}),
						},
					}
				}
				rig.broker.Says(token, answer)
				requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the standalone registration")
				entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privIntruder)
				credential, known := entry.ReceivingCredential()
				if err != nil || !found || !known || credential.Person != "outside@example.com" ||
					credential.SessionUse != nil || entry.Receiving.Settled {
					t.Fatalf("standalone registration lost or settled its credential: %+v found=%t err=%v", entry, found, err)
				}
			})
		}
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
		{"unknown service", "", false, http.StatusOK},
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
			if row.broker && failures.Load() == 0 {
				t.Fatal("the claim did not reach the receiving storage failure")
			}
			entry, _ := rig.deps.sessions.Lookup(privIntruder)
			credential, known := entry.ReceivingCredential()
			if !known || !credential.Equal(bus.SessionCredential{Person: "outside@example.com", Projects: []string{"INFRA"}, Broker: true, HeldTo: "INFRA"}) {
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
	registered := bus.SessionCredential{Person: "outside@example.com", Projects: []string{"PRIV"}, Broker: true, HeldTo: "PRIV"}
	uses, judged := make(chan bus.SessionCredential, 8), make(chan bus.SessionCredential, 1)
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Item == nil {
			uses <- request.Credential.Clone()
			return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
		}
		var credential bus.SessionCredential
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
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, privOwner, role)),
		http.StatusOK, "the shared bearer's claim of a free role for PRIV's session")
	if holder := rig.holder(t, role); holder != privOwner {
		t.Fatalf("the claim of %s names %q, want %s", role, holder, privOwner)
	}
	requireNoUse("the shared bearer's claim")

	entry, found, err := rig.deps.sessions.StoredByWriter(ctx, privOwner)
	credential, recorded := entry.ReceivingCredential()
	if err != nil || !found || !entry.BrokerToken || !slices.Equal(entry.Projects, []string{"PRIV"}) || !recorded || !credential.Equal(registered) {
		t.Errorf("the shared bearer's claim left the registration %+v (found=%t err=%v), want its token's projects, broker mark and credential", entry, found, err)
	}
	record, found, err := rig.deps.known.Read(ctx, privOwner)
	if err != nil || !found || !record.ScopeRecorded() || !slices.Equal(record.ScopeProjects(), []string{"PRIV"}) {
		t.Errorf("the shared bearer's claim left the known-session record %+v (found=%t err=%v), want PRIV's scope", record, found, err)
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
	token := listenerCredentialToken(t, rig, privIntruder, "outside@example.com", "INFRA")
	sources := json.RawMessage(`{"kind":"sessions","sessions":["original-session"]}`)
	body, err := json.Marshal(listenerwire.SubscribeRequest{
		SessionID: privIntruder, Topics: []string{}, SelfSubscribed: true, TranscriptSources: sources,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(body)), http.StatusOK, "the receiving registration")
	view := func(sessionID string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/v1/registry/"+sessionID+"?view="+listenerwire.SessionAccessView, nil)
		request = request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
		response := httptest.NewRecorder()
		rig.mux.ServeHTTP(response, request)
		return response
	}
	read := func() bus.SessionAccessRegistration {
		t.Helper()
		response := view(privIntruder)
		requireStatus(t, response, http.StatusOK, "Dispatch's authenticated receiving-credential read")
		var registration bus.SessionAccessRegistration
		if err := json.Unmarshal(response.Body.Bytes(), &registration); err != nil {
			t.Fatal(err)
		}
		return registration
	}
	current := read()
	want := &oauthwire.NumberedUse{
		Kind: oauthwire.UseRecord, Session: privIntruder, Principal: new("listener-fixture-principal"),
		TokenUse: oauthwire.TokenUse{
			Person: new("outside@example.com"), Service: new(""), ProjectScope: new("person"), Projects: new([]string{"INFRA"}),
		},
	}
	if current.Credential == nil || current.Registration == "" || !reflect.DeepEqual(current.Credential.SessionUse, want) ||
		current.RegisteredAt == 0 || current.TranscriptSourcesAt != current.RegisteredAt ||
		string(current.TranscriptSources) != string(sources) {
		t.Fatalf("the live registration lost exact credential evidence or transcript provenance: %+v", current)
	}
	requireStatus(t, rig.call(t, http.MethodDelete, token, "/v1/sessions/"+privIntruder, ""), http.StatusOK, "the clean stop")
	if historical := read(); historical.Credential != nil || historical.Registration != "" {
		t.Fatalf("the known-only record authorized a current receiving credential: %+v", historical)
	}
	requireStatus(t, view("ses_never_registered"), http.StatusNotFound, "Dispatch's read of a session that never registered")
}
