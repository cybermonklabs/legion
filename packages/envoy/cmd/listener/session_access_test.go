package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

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
	rig.deps.sessionAccess = access
	rig.deps.delivery.sessionAccess = access
	rig.relays.cfg.sessionAccess = access
	if err := service.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
}

func TestARegistrationWaitsForCommittedSessionUseBeforeItsFirstFrame(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	arrived, release := make(chan struct{}, 1), make(chan struct{})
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
	testwait.Receive(t, "the synchronous session-use request", arrived)
	if _, state := rig.deps.sessions.Lookup(privIntruder); state == session.Live {
		t.Fatal("the registration became live before the use report committed")
	}
	select {
	case frame := <-receiver.frames:
		t.Fatalf("a frame preceded the use report: %s", frame.item.EventID)
	default:
	}
	close(release)
	if got := testwait.Receive(t, "the registration answer", answer); got != http.StatusOK {
		t.Fatalf("registration status = %d, want 200", got)
	}
	marker, _ := rig.storeEvent(t, infraEvent)
	if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != marker.EventID {
		t.Fatalf("first frame = %s, want %s", got, marker.EventID)
	}
	requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, "the identical heartbeat")
	if got := reports.Load(); got != 1 {
		t.Fatalf("identical settled credential reported %d uses, want one", got)
	}
}

func TestAFailedSessionUseReportPublishesNoReceivingRegistration(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	listenerAccessService(t, rig, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{}, errors.New("database unavailable")
	})
	response := rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, infraEvent)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed report status = %d body=%s, want 503", response.Code, response.Body.String())
	}
	if entry, state := rig.deps.sessions.Lookup(privIntruder); state == session.Live {
		t.Fatalf("failed report published live entry %+v", entry)
	}
}

func TestAReceivingUseReportPrecedesRegistrationSideEffects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, person, proof string
		status              int
	}{
		{"same principal/committed", "outside@example.com", "", http.StatusOK},
		{"same principal/failed", "outside@example.com", "", http.StatusServiceUnavailable},
		{"proven principal change/committed", "next@example.com", "current", http.StatusOK},
		{"proven principal change/failed", "next@example.com", "current", http.StatusServiceUnavailable},
		{"unproven principal change/missing proof", "next@example.com", "", http.StatusForbidden},
		{"unproven principal change/wrong proof", "next@example.com", "not-the-current-proof", http.StatusForbidden},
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
						if row.status == http.StatusServiceUnavailable {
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
				requireUnchanged("while the use report is delayed")
				unblock()
			}
			response := testwait.Receive(t, "the replacement registration's answer", answer)
			requireStatus(t, response, row.status, "the replacement registration")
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
	read := func() listenerwire.SessionAccessRegistration {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/v1/registry/"+privIntruder+"?view="+listenerwire.SessionAccessView, nil)
		request = request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
		response := httptest.NewRecorder()
		rig.mux.ServeHTTP(response, request)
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
}
