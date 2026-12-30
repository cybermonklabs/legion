package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestSessionWakeOutcomeThroughListener(t *testing.T) {
	if project := os.Getenv("LEGION_WAKE_PROOF_PROJECT"); project != "" {
		serveWakeOutcomeProof(t, project)
		return
	}
	dir := t.TempDir()
	broker := startSessionWakeBroker(t, dir, -1)
	port := broker.Addr().(*net.TCPAddr).Port
	rig := newGateRigOn(t, newCopiesRigOn(t, broker.ClientURL(), bus.WithPullClock(clock.Real())))
	entry := legionAgentEntry(gateReplaced, "INFRA-204", "architect")
	withLegionAgent(t, rig.deps, entry)
	recipient := registerWakeSession(t, rig)
	grantRoleClaim(t, rig.mux, gateReplaced, entry.RoleToken, replacedProcess, false)
	const daemon = "outcome-test-daemon"
	rig.broker.Says(daemon, daemonAnswer("INFRA", gatePerson, rig.caller.JKT()))

	post := func(token string, request listenerwire.SessionWakeRequest, status int) listenerwire.SessionWakeResponse {
		t.Helper()
		wire, err := json.Marshal(request.ForHTTP())
		if err != nil {
			t.Fatal(err)
		}
		response := rig.postOn(t, token, listenerwire.SessionWakeRoute, string(wire))
		if response.Code != status {
			t.Fatalf("%s %s: HTTP %d, want %d: %s", request.Action, request.Delivery.Key, response.Code, status, response.Body)
		}
		var result listenerwire.SessionWakeResponse
		if status == http.StatusOK {
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.DeliveryDigest != request.Delivery.Digest() {
				t.Fatalf("the %s reply does not bind the exact delivery", request.Action)
			}
		}
		if status == http.StatusUnprocessableEntity {
			var refusal listenerwire.APIError
			if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeWakeRefused {
				t.Fatalf("the original wake refusal was not typed: %s", response.Body)
			}
		}
		return result
	}
	request := func(row int) listenerwire.SessionWakeRequest {
		return listenerwire.SessionWakeRequest{
			Action: listenerwire.WakePrepare,
			Delivery: listenerwire.SessionWakeDelivery{Sender: "legion-daemon:INFRA", Session: gateReplaced,
				Key: fmt.Sprintf("legion-outbox:%d:1798471208157347", row), Text: "Apply the saved decision."},
		}
	}
	post(daemon, request(51), http.StatusServiceUnavailable)
	person := rig.personToken(gateReplaced, gatePerson)
	post(person, request(51), http.StatusForbidden)
	legacy, err := bus.Connect([]string{strings.Replace(broker.ClientURL(), "nats://", "nats://prior-listener:fixture-password@", 1)}, heldClient(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(legacy.Close)
	oldDeps := *rig.deps
	oldDeps.client = legacy
	oldRoutes := http.NewServeMux()
	oldRoutes.HandleFunc("/v1/messages/send", sendHandler(&oldDeps, rig.harness.config.logger))
	old := rig.frontOf(oldRoutes)
	oldRequest := func(path, body string) *httptest.ResponseRecorder {
		t.Helper()
		reply := httptest.NewRecorder()
		old.ServeHTTP(reply, brokerTokenRequest(t, rig.caller, http.MethodPost, path, daemon, body))
		return reply
	}
	body, err := json.Marshal(request(51))
	if err != nil {
		t.Fatal(err)
	}
	if reply := oldRequest(listenerwire.SessionWakeRoute, string(body)); reply.Code != http.StatusNotFound {
		t.Fatalf("prior listener on the enrollment route: %d %s", reply.Code, reply.Body)
	}
	js, err := jetstream.New(rig.harness.client.Connection())
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(rig.ctx, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	topology := stream.CachedInfo()
	rig.deps.sessionWakeFencedStream = topology.Created.UTC().Format(wakeStreamTimeFormat)
	post(daemon, request(51), http.StatusServiceUnavailable)
	cfg := topology.Config
	cfg.AllowAtomicPublish = true
	if _, err := js.UpdateStream(rig.ctx, cfg); err != nil {
		t.Fatal(err)
	}

	fallback := request(51)
	fallback.Guard = post(daemon, fallback, http.StatusOK).Guard
	fallback.Action = listenerwire.WakeFallback
	won := post(daemon, fallback, http.StatusOK)
	legacyWake := `{"target_session":"` + gateReplaced + `","source":"agent","source_session":"legion-daemon:INFRA","message":"Apply the saved decision.","connected_only":true,"idempotency_key":"legion-outbox:51:1798471208157347"}`
	if reply := oldRequest("/v1/messages/send", legacyWake); reply.Code != http.StatusForbidden || !strings.Contains(reply.Body.String(), listenerwire.PublishDeniedPrefix) {
		t.Fatalf("prior writer did not reach the broker's publish refusal: %d %s", reply.Code, reply.Body)
	}
	if _, err := legacy.PublishRetained(rig.ctx, bus.SessionWakeOutcomeSubject(fallback.Delivery), []byte(`{"state":"original"}`), "forged-session-wake"); !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("the prior writer could forge a terminal outcome: %v", err)
	}
	fallback.Action = listenerwire.WakeOriginal
	if lost := post(daemon, fallback, http.StatusOK); won.State != listenerwire.WakeFallback || lost != won {
		t.Fatalf("fallback-first chose %+v; delayed original read %+v", won, lost)
	}

	oversized := request(54)
	oversized.Delivery.Text = strings.Repeat("a", 2<<20)
	oversized.Guard = post(daemon, oversized, http.StatusOK).Guard
	oversized.Action = listenerwire.WakeOriginal
	post(daemon, oversized, http.StatusUnprocessableEntity)
	oversized.Action = listenerwire.WakeFallback
	if result := post(daemon, oversized, http.StatusOK); result.State != listenerwire.WakeFallback {
		t.Fatalf("broker refusal did not allow a guarded fallback: %+v", result)
	}

	overHTTP := request(55)
	overHTTP.Delivery.Text = strings.Repeat("a", apiBodyLimit)
	overHTTP.Guard = post(daemon, overHTTP, http.StatusOK).Guard
	overHTTP.Action = listenerwire.WakeOriginal
	post(daemon, overHTTP, http.StatusRequestEntityTooLarge)
	overHTTP.Action = listenerwire.WakeFallback
	if result := post(daemon, overHTTP, http.StatusOK); result.State != listenerwire.WakeFallback {
		t.Fatalf("HTTP body refusal did not allow a guarded fallback: %+v", result)
	}
	if msg, err := stream.GetLastMsgForSubject(rig.ctx, contracts.LegacyAgentSubject(gateReplaced)); !errors.Is(err, jetstream.ErrMsgNotFound) {
		t.Fatalf("fallback-first stored an original wake: %+v, %v", msg, err)
	}

	original := request(52)
	original.Guard = post(daemon, original, http.StatusOK).Guard
	retargeted := original
	retargeted.Action = listenerwire.WakeFallback
	retargeted.Delivery.Session = gateClaimant
	post(daemon, retargeted, http.StatusServiceUnavailable)
	empty := request(53)
	empty.Action, empty.Guard = listenerwire.WakeFallback, original.Guard
	post(daemon, empty, http.StatusServiceUnavailable)
	if _, err := stream.GetLastMsgForSubject(rig.ctx, bus.SessionWakeOutcomeSubject(empty.Delivery)); !errors.Is(err, jetstream.ErrMsgNotFound) {
		t.Fatalf("terminal request created an open record for an unknown key: %v", err)
	}
	original.Action = listenerwire.WakeOriginal
	_ = post(daemon, original, http.StatusOK) // Discard the response to the first publish.
	original.Action = listenerwire.WakeFallback
	won = post(daemon, original, http.StatusOK)
	if won.State != listenerwire.WakeOriginal || won.EventID == "" {
		t.Fatalf("original-first chose %+v", won)
	}
	frames := receiveFrames(t, recipient, 1)
	seqs := copiesSeqs(t, frames, won.EventID)
	seq := seqs[won.EventID]
	if seq == 0 || frames[0].item.PayloadSummary != original.Delivery.Text {
		t.Fatalf("original session received the wrong wake: %+v", frames)
	}
	account, relaySubject := broker.GlobalAccount(), bus.DeliverSubject(gateReplaced)
	if !account.SubscriptionInterest(relaySubject) {
		t.Fatal("the original session did not subscribe on the private broker before its crash")
	}
	recipient.silent.Store(true)
	recipient.close()
	testwait.Eventually(t, "the private broker to lose the original session's relay subscription", func() bool {
		return !account.SubscriptionInterest(relaySubject)
	})
	awaitAckState(t, rig.consumers, gateReplaced, 1, 0)
	backConn := testnats.Connect(t, rig.url, func(opts *nats.Options) error {
		opts.AllowReconnect = true
		return nil
	})
	back := startSessionStandInOn(t, backConn, gateReplaced, answerDone)
	registration := `{"session_id":"` + gateReplaced + `","self_subscribed":true,"client_instance_id":"` + replacedProcess +
		`","topics":[],"capabilities":["aside","btw","steer"],"delivery":{"consumer":true,"epoch":"reconnected-` + gateReplaced + `"}}`
	if reply := rig.postOn(t, person, "/v1/interests/subscribe", registration); reply.Code != http.StatusOK {
		t.Fatalf("recipient reconnect: %d %s", reply.Code, reply.Body)
	}
	again := copiesSeqs(t, receiveFrames(t, back, 1), won.EventID)
	if again[won.EventID] != seq {
		t.Fatalf("lost acknowledgement redelivered at %d, want %d", again[won.EventID], seq)
	}
	awaitAckState(t, rig.consumers, gateReplaced, 0, seq)

	broker.Shutdown()
	broker.WaitForShutdown()
	restarted := startSessionWakeBroker(t, dir, port)
	testwait.Eventually(t, "the listener to read the same stream after its file server restarts", func() bool {
		info, err := rig.harness.client.JS().StreamInfo(bus.Stream, nats.MaxWait(250*time.Millisecond))
		return err == nil && info.Created.UTC().Format(wakeStreamTimeFormat) == original.Guard.Stream
	})
	original.Action = listenerwire.WakeRead
	if got := post(daemon, original, http.StatusOK); got != won {
		t.Fatalf("the original outcome changed after the file store restarted: %+v != %+v", got, won)
	}
	fallback.Action = listenerwire.WakeRead
	if got := post(daemon, fallback, http.StatusOK); got.State != listenerwire.WakeFallback {
		t.Fatalf("the fallback outcome changed after the file store restarted: %+v", got)
	}
	js, err = jetstream.New(rig.harness.client.Connection())
	if err != nil {
		t.Fatal(err)
	}
	stream, err = js.Stream(rig.ctx, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}

	subject := bus.SessionWakeOutcomeSubject(original.Delivery)
	stored, err := stream.GetLastMsgForSubject(rig.ctx, subject)
	if err != nil || stored.Sequence == original.Guard.Sequence {
		t.Fatalf("terminal witness: %+v, %v", stored, err)
	}
	open, err := stream.GetMsg(rig.ctx, original.Guard.Sequence)
	if err != nil || open.Subject != subject || !open.Time.Before(stored.Time) {
		t.Fatalf("the open record must precede the terminal witness: open %+v, terminal %+v, %v", open, stored, err)
	}
	cfg = stream.CachedInfo().Config
	cfg.MaxAge, cfg.Duplicates = 500*time.Millisecond, 250*time.Millisecond
	stream, err = js.UpdateStream(rig.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the original witness to expire in the file stream", func() bool {
		_, err := stream.GetLastMsgForSubject(rig.ctx, subject)
		return errors.Is(err, jetstream.ErrMsgNotFound)
	})
	if _, err := stream.GetMsg(rig.ctx, original.Guard.Sequence); !errors.Is(err, jetstream.ErrMsgNotFound) {
		t.Fatalf("expiry left the old open record readable: %v", err)
	}
	original.Action = listenerwire.WakeFallback
	post(daemon, original, http.StatusServiceUnavailable)
	original.Action = listenerwire.WakeOriginal
	post(daemon, original, http.StatusServiceUnavailable)
	if _, err := stream.GetLastMsgForSubject(rig.ctx, subject); !errors.Is(err, jetstream.ErrMsgNotFound) {
		t.Fatalf("a delayed terminal request recreated the witness: %v", err)
	}
	cfg.MaxAge, cfg.Duplicates = topology.Config.MaxAge, topology.Config.Duplicates
	if _, err := js.UpdateStream(rig.ctx, cfg); err != nil {
		t.Fatal(err)
	}

	if old := daemonWakeRequest(t, rig, original.Delivery.Key); old.Code != http.StatusServiceUnavailable {
		t.Fatalf("unversioned wake on fenced listener: HTTP %d: %s", old.Code, old.Body)
	}
	testwait.Eventually(t, "the same recipient's relay subscription on the restarted broker", func() bool {
		return back.conn.IsConnected() && restarted.GlobalAccount().SubscriptionInterest(relaySubject)
	})
	ordinary := `{"target_session":"` + gateReplaced + `","source":"agent","source_session":"` + gateClaimant + `","message":"Ordinary direct traffic."}`
	if response := rig.postOn(t, rig.personToken(gateClaimant, gatePerson), "/v1/messages/send", ordinary); response.Code != http.StatusOK {
		t.Fatalf("ordinary send: HTTP %d: %s", response.Code, response.Body)
	}
	msg := testwait.Until(t, "the ordinary message on the session inbox", func() (*nats.RawStreamMsg, bool) {
		msg, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(gateReplaced))
		return msg, err == nil && msg.Sequence > seq
	})
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil || item.PayloadSummary != "Ordinary direct traffic." {
		t.Fatalf("unexpected last direct message: %s, %v", msg.Data, err)
	}
	frame := receiveFrames(t, back, 1)[0]
	if frame.seq != msg.Sequence || frame.item.EventID != item.EventID {
		t.Fatalf("after restart, the recipient got sequence %d event %q, want %d %q", frame.seq, frame.item.EventID, msg.Sequence, item.EventID)
	}
	awaitAckState(t, rig.consumers, gateReplaced, 0, msg.Sequence)
}

func startSessionWakeBroker(t *testing.T, dir string, port int) *server.Server {
	t.Helper()
	prior := &server.User{Username: "prior-listener", Password: "fixture-password", Permissions: &server.Permissions{
		Publish: &server.SubjectPermission{Deny: []string{
			"notifications.agent." + gateReplaced, "notifications.agent.*." + gateReplaced, "envoy.private.direct_send.handled.wake_outcome.>",
		}},
	}}
	broker, err := server.NewServer(&server.Options{
		Host: "127.0.0.1", Port: port, JetStream: true, StoreDir: dir, NoLog: true, NoSigs: true,
		MaxPayload: 1 << 20,
		NoAuthUser: "active-listener", Users: []*server.User{{Username: "active-listener"}, prior},
	})
	if err != nil {
		t.Fatal(err)
	}
	go broker.Start()
	if !broker.ReadyForConnections(8 * time.Second) {
		t.Fatal("the private file broker did not come up")
	}
	t.Cleanup(func() {
		broker.Shutdown()
		broker.WaitForShutdown()
	})
	return broker
}

func serveWakeOutcomeProof(t *testing.T, project string) {
	t.Helper()
	rig := newGateRig(t)
	entry := legionAgentEntry(gateReplaced, project+"-1", "implementer")
	entry.LegionProject = legionclaim.ProjectToken(project)
	entry.RoleToken = legionclaim.RoleToken(entry.LegionProject, entry.Issue, entry.Role)
	withLegionAgent(t, rig.deps, entry)
	recipient := registerWakeSession(t, rig)
	grantRoleClaim(t, rig.mux, gateReplaced, entry.RoleToken, replacedProcess, false)
	const daemonToken = "combined-wake-proof"
	rig.broker.Says(daemonToken, daemonAnswer(project, gatePerson, rig.caller.JKT()))
	js, err := jetstream.New(rig.harness.client.Connection())
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(rig.ctx, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	info := stream.CachedInfo()
	cfg := info.Config
	cfg.AllowAtomicPublish = true
	if _, err := js.UpdateStream(rig.ctx, cfg); err != nil {
		t.Fatal(err)
	}
	rig.deps.sessionWakeFencedStream = info.Created.UTC().Format(wakeStreamTimeFormat)
	mux := http.NewServeMux()
	mux.HandleFunc(listenerwire.SessionWakeRoute, func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, apiBodyLimit))
		if err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		rig.front.ServeHTTP(w, brokerTokenRequest(t, rig.caller, r.Method, r.URL.Path, daemonToken, string(data)))
	})
	mux.HandleFunc("/wake-proof/inbox", func(w http.ResponseWriter, r *http.Request) {
		subject := contracts.LegacyAgentSubject(gateReplaced)
		msg, err := rig.harness.client.NextStoredMessage(r.Context(), subject, 1)
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			w.WriteHeader(http.StatusNotFound)
		case err != nil:
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		default:
			_, nextErr := rig.harness.client.NextStoredMessage(r.Context(), subject, msg.Sequence+1)
			if nextErr == nil {
				http.Error(w, "a second original inbox message was stored", http.StatusConflict)
				return
			}
			if !errors.Is(nextErr, nats.ErrMsgNotFound) {
				http.Error(w, nextErr.Error(), http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write(msg.Data)
		}
	})
	mux.HandleFunc("/wake-proof/delivered", func(w http.ResponseWriter, r *http.Request) {
		select {
		case frame := <-recipient.frames:
			writeJSON(w, http.StatusOK, frame.item)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	bridge := httptest.NewServer(mux)
	defer bridge.Close()
	fmt.Printf("session-wake-listener %s\n", bridge.URL)
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}
