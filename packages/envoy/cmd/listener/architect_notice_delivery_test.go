package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestDefaultEnvoyDeliversDaemonsArchitectNotices(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_ARCHITECT_NOTICE_DELIVERY") != "1" {
		t.Skip("run the architect notice proof in scripts/e2e/docs/daemon-go-job.md")
	}
	artifacts := os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	if !filepath.IsAbs(artifacts) {
		t.Fatal("the proof needs the daemon's captures in the Go Job's absolute artifact directory")
	}
	for _, tc := range []struct{ kind, role, issue, project string }{
		{"merge-unread", "legion-acme-acme-1-architect", "ACME-1", "ACME"},
		{"production-check-held", "legion-legion-legion-208-architect", "LEGION-208", "LEGION"},
		{"event-given-up", "legion-legion-legion-2-architect", "LEGION-2", "LEGION"},
		{"closed-check-failed", "legion-legion-legion-1-architect", "LEGION-1", "LEGION"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			topic := "notifications.role." + tc.role
			body, kept := readArchitectNoticeCapture(t, artifacts, tc.kind, topic, tc.kind+" on "+tc.issue, true)
			t.Run("vacant", func(t *testing.T) {
				rig, handler, request := architectNoticeListener(t, tc.project)
				proveArchitectNoticeRefusals(t, rig, handler, request, tc.role, body, kept)

				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, request(body))
				var accepted keptPublishAnswer
				if err := json.Unmarshal(answer.Body.Bytes(), &accepted); answer.Code != http.StatusAccepted || err != nil || !accepted.Kept || accepted.KeptReason != "unclaimed" || accepted.EventID == "" {
					t.Fatalf("daemon publish = %d %s (%v), want 202 kept for the vacant role", answer.Code, answer.Body.String(), err)
				}
				client := rig.harness.client
				stored, err := client.LastStoredMessage(t.Context(), bus.KeptRoleForSubject(time.Hour, tc.role))
				if err != nil {
					t.Fatalf("read the one-hour lane: %v", err)
				}
				var item contracts.Envelope
				if err := json.Unmarshal(stored.Data, &item); err != nil || stored.Keep.For != time.Hour || item.SourceSession != "legion-daemon:"+tc.project ||
					item.EventID != accepted.EventID || item.DedupeKey != kept.DedupeKey || item.Topic != topic || item.Payload != *kept.Payload {
					t.Fatalf("kept notice = %+v, retention %v, error %v; want the daemon's copy of %s for one hour", item, stored.Keep.For, err, accepted.EventID)
				}
				assertNothingKept(t, client, tc.role)

				const holder = "ses_replacement_architect"
				receiver := claimArchitectNoticeRole(t, rig, holder, tc.role)
				frame := receiver.receive(t, 1)[0]
				if frame.item.EventID != accepted.EventID {
					t.Fatalf("next holder received event %s, want retained event %s", frame.item.EventID, accepted.EventID)
				}
				ackArchitectNotice(t, rig, receiver, holder, frame, kept)
				t.Logf("HTTP 202 retained event %s; next holder acknowledged it once at sequence %d", accepted.EventID, frame.seq)
			})
			t.Run("live", func(t *testing.T) {
				rig, handler, request := architectNoticeListener(t, tc.project)
				const holder = "ses_live_architect"
				receiver := claimArchitectNoticeRole(t, rig, holder, tc.role)
				liveBody, live := body, kept
				if tc.kind == "merge-unread" {
					liveBody, live = readArchitectNoticeCapture(t, artifacts, tc.kind+"-direct", topic, tc.kind+" on "+tc.issue, false)
				}
				result := make(chan *httptest.ResponseRecorder, 1)
				req := request(liveBody)
				go func() {
					answer := httptest.NewRecorder()
					handler.ServeHTTP(answer, req)
					result <- answer
				}()
				frame := receiver.receive(t, 1)[0]
				ackArchitectNotice(t, rig, receiver, holder, frame, live)
				ctx := testwait.Context(t)
				select {
				case answer := <-result:
					var delivered listenerwire.PublishResponse
					if err := json.Unmarshal(answer.Body.Bytes(), &delivered); answer.Code != http.StatusOK || err != nil || delivered.EventID != frame.item.EventID {
						t.Fatalf("daemon publish = %d %s (%v), want 200 for received event %s", answer.Code, answer.Body.String(), err, frame.item.EventID)
					}
				case <-ctx.Done():
					t.Fatal("live publish did not answer after the holder acknowledged it")
				}
				assertNoArchitectNoticeKept(t, rig.harness.client, tc.role)
				t.Logf("live holder acknowledged event %s once at sequence %d; HTTP 200", frame.item.EventID, frame.seq)
			})
		})
	}
}

func architectNoticeListener(t *testing.T, project string) (*relayRig, http.Handler, func([]byte) *http.Request) {
	t.Helper()
	rig := newRelayRig(t)
	withPublishRoute(t, rig.deps)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const token = "architect-notice-test-token"
	broker.Says(token, daemonAnswer(project, "ada@example.com", caller.JKT()))
	account := filepath.Join(t.TempDir(), "listener-token")
	if err := os.WriteFile(account, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: broker.Server.URL, AccountTokenFile: account, Origin: listenerBrokerOrigin})
	if err := tokens.open(t.Context(), rig.harness.client.Conn, 1, withSpentProofRequestWait(untilGiveUp(t))); err != nil {
		t.Fatal(err)
	}
	auth := listenerAPIAuth{brokers: tokens, logger: listenerRigLogger(t, "architect notice delivery")}
	auth.brokerRequired = listenerRequiresBrokerToken(config.Service{ListenHost: "0.0.0.0"}, auth, "")
	return rig, apiAuth(auth, v1Routes(t, rig.deps)), func(body []byte) *http.Request {
		return brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, string(body)).WithContext(t.Context())
	}
}

func readArchitectNoticeCapture(t *testing.T, dir, name, topic, message string, keep bool) ([]byte, listenerwire.PublishRequest) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if err != nil {
		t.Fatalf("read the daemon's %s request: %v", name, err)
	}
	var wire listenerwire.PublishRequest
	if err := json.Unmarshal(body, &wire); err != nil || wire.Topic != topic || wire.Message != message || wire.DedupeKey == "" ||
		wire.Payload == nil || wire.Keep == nil || *wire.Keep != keep {
		t.Fatalf("wrong daemon request in %s: %s (%v)", name, body, err)
	}
	return body, wire
}

func proveArchitectNoticeRefusals(t *testing.T, rig *relayRig, handler http.Handler, request func([]byte) *http.Request, role string, body []byte, wire listenerwire.PublishRequest) {
	t.Helper()
	if answer := postMessage(handler, "publish", rigSharedToken, body); answer.Code != http.StatusUnauthorized {
		t.Fatalf("bearer control = %d %s, want 401 from the default listener", answer.Code, answer.Body.String())
	}
	assertNoArchitectNoticeKept(t, rig.harness.client, role)

	legacy := wire
	legacy.SourceSession, legacy.KeepFor = "", ""
	legacyBody, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	staticAuth := listenerAPIAuth{token: rigSharedToken, logger: listenerRigLogger(t, "architect notice legacy control")}
	staticAuth.brokerRequired = listenerRequiresBrokerToken(config.Service{ListenHost: "0.0.0.0"}, staticAuth, "")
	legacyAnswer := postMessage(apiAuth(staticAuth, v1Routes(t, rig.deps)), "publish", rigSharedToken, legacyBody)
	requireUnclaimedArchitectNotice(t, legacyAnswer, "authorized bearer without a source session", "names no source_session")
	assertNoArchitectNoticeKept(t, rig.harness.client, role)

	no := false
	withoutKeep := wire
	withoutKeep.Keep, withoutKeep.KeepFor = &no, ""
	withoutSender := wire
	withoutSender.SourceSession = ""
	for _, control := range []struct {
		name, reason string
		wire         listenerwire.PublishRequest
	}{
		{"no retention", "", withoutKeep},
		{"no source session", "names no source_session", withoutSender},
	} {
		mutated, err := json.Marshal(control.wire)
		if err != nil {
			t.Fatal(err)
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request(mutated))
		requireUnclaimedArchitectNotice(t, answer, control.name, control.reason)
		assertNoArchitectNoticeKept(t, rig.harness.client, role)
	}
}

func requireUnclaimedArchitectNotice(t *testing.T, answer *httptest.ResponseRecorder, name, reason string) {
	t.Helper()
	var refusal listenerwire.RoleRefusal
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); answer.Code != http.StatusNotFound || err != nil || refusal.Reason != "unclaimed" ||
		!strings.Contains(refusal.Error, reason) {
		t.Fatalf("%s control = %d %s (%v), want 404 unclaimed %s", name, answer.Code, answer.Body.String(), err, reason)
	}
}

func assertNoArchitectNoticeKept(t *testing.T, client *bus.Client, role string) {
	t.Helper()
	assertNothingKept(t, client, role)
	if _, err := client.LastStoredMessage(t.Context(), bus.KeptRoleForSubject(time.Hour, role)); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the one-hour lane of %s did not return message-not-found: %v", role, err)
	}
}

func claimArchitectNoticeRole(t *testing.T, rig *relayRig, holder, role string) *sessionStandIn {
	t.Helper()
	receiver := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	rig.post(t, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+role+`"}`)
	return receiver
}

func ackArchitectNotice(t *testing.T, rig *relayRig, receiver *sessionStandIn, holder string, frame relayedFrame, wire listenerwire.PublishRequest) {
	t.Helper()
	if frame.item.Topic != wire.Topic || frame.item.PayloadSummary != wire.Message || frame.item.Payload != *wire.Payload {
		t.Fatalf("forwarded notice = %+v, want the daemon's %s on %s", frame.item, wire.Message, wire.Topic)
	}
	stored, err := rig.harness.client.JS().GetMsg(bus.Stream, frame.seq)
	if err != nil || !bytes.Equal(frame.msg.Data, stored.Data) {
		t.Fatalf("read the exact forwarded bytes at sequence %d: %v", frame.seq, err)
	}
	receiver.reply(frame, bus.RelayReplyReceived)
	receiver.reply(frame, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, holder, frame.seq)
	marker := rig.noneThroughMarker(t, receiver, holder)
	receiver.reply(marker, bus.RelayReplyReceived)
	receiver.reply(marker, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, holder, marker.seq)
}
