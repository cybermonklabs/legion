package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestARoleWakeNamesAKeptMessageOnlyAfterItsCopyIsStored(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	useDispatchPrincipal(d, rigDispatchPrincipal)
	wakes := reportWakes(t, d)
	role := legionclaim.RoleToken("infra", "INFRA-301", "tester")
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	original := d.delivery.keepPublish
	d.delivery.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, id string, keep bus.Keep) (bus.StoredAck, error) {
		once.Do(func() { close(entered) })
		select {
		case <-release:
			return original(ctx, subject, item, id, keep)
		case <-ctx.Done():
			return bus.StoredAck{}, ctx.Err()
		}
	}
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	issuer := newClusterIssuer(t)
	routes := http.NewServeMux()
	routes.Handle("/v1/messages/publish", publishHandler(d, listenerRigLogger(t, "first-message")))
	listener := apiAuth(listenerAPIAuth{token: rigSharedToken, verifier: issuer.verifier,
		accounts: []string{rigDispatchPrincipal}, logger: listenerRigLogger(t, "first-message auth")}, routes)
	body, err := json.Marshal(dispatchRolePublish(role))
	if err != nil {
		t.Fatal(err)
	}
	token := issuer.token(t, rigDispatchPrincipal)
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() { answers <- publishAs(listener, body, "Bearer "+token) }()
	select {
	case <-entered:
	case <-testwait.Context(t).Done():
		t.Fatal("the publish never reached its retained-copy write")
	}
	awaitNoWakeInFlight(t, d.wakes)
	if kept, all := roleWakeCounts(t, client.Conn, wakes, role); kept != 0 || all != 0 {
		t.Fatalf("wake reports before the copy was stored = %d, %d of them kept; want none", all, kept)
	}
	unblock()
	var answer *httptest.ResponseRecorder
	select {
	case answer = <-answers:
	case <-testwait.Context(t).Done():
		t.Fatal("the publish did not finish after its retained-copy write")
	}
	if answer.Code != http.StatusAccepted {
		t.Fatalf("publish = %d %s, want 202", answer.Code, answer.Body.String())
	}
	if _, err := client.LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role)); err != nil {
		t.Fatalf("read the retained copy: %v", err)
	}
	awaitNoWakeInFlight(t, d.wakes)
	if kept, all := roleWakeCounts(t, client.Conn, wakes, role); kept != 1 || all != 1 {
		t.Fatalf("wake reports after storage = %d, %d of them kept; want one, marked kept", all, kept)
	}
}

func TestARoleWakeCarriesOnlyTheStoredAuthenticatedPublication(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	const sender = "ses_finding_sender"
	for _, row := range []struct {
		issue string
		auth  bool
	}{{"INFRA-302", false}, {"INFRA-303", true}} {
		role := legionclaim.RoleToken("infra", row.issue, "architect")
		payload, err := json.Marshal(map[string]string{
			"topic": contracts.RoleTopicPrefix + role, "source": "agent",
			"source_session": sender, "message": "a finding",
		})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(string(payload)))
		request.Header.Set("Content-Type", "application/json")
		if row.auth {
			request = request.WithContext(withBrokerCaller(request.Context(), ciphertoken.Caller{Session: sender, Projects: []string{"INFRA"}}))
		}
		answer := httptest.NewRecorder()
		publishHandler(d, listenerRigLogger(t, "finding")).ServeHTTP(answer, request)
		if answer.Code != http.StatusAccepted {
			t.Fatalf("publish to %s = %d %s", role, answer.Code, answer.Body)
		}
		awaitNoWakeInFlight(t, d.wakes)
		stored, err := client.LastStoredMessage(testwait.Context(t), bus.LegionWakeTopic)
		var envelope contracts.Envelope
		var report listenerwire.LegionWakeReport
		if err != nil || json.Unmarshal(stored.Data, &envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &report) != nil || report.Role != role || !report.Kept {
			t.Fatalf("read the kept role wake for %s: %+v, %v", role, report, err)
		}
		if !row.auth {
			if report.Publication != nil {
				t.Fatalf("an unauthenticated envelope manufactured publication proof: %+v", report.Publication)
			}
			continue
		}
		copy, err := client.LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role))
		ref := report.Publication
		var item contracts.Envelope
		if err != nil || json.Unmarshal(copy.Data, &item) != nil || ref == nil || ref.ID != item.EventID ||
			ref.Session != sender || ref.At != bus.KeptCopyStart(copy).UnixMilli() ||
			ref.Until != bus.KeptCopyDeadline(copy, listenerRoleKeepWindow).UnixMilli() {
			t.Fatalf("wake proof is not the original stored publication: %+v, %v", ref, err)
		}
	}
}

func TestASweepWakesForBothProvenAndOlderCopiesOfOneRole(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	cfg := *d.delivery
	role := legionclaim.RoleToken("infra", "INFRA-304", "architect")
	const sender = "ses_finding_sender"
	var first uint64
	for _, arm := range []struct {
		text   string
		sender string
	}{{"finding with proof", sender}, {"older finding", ""}} {
		kept, err := keepRoleMessage(cfg, role, listenerCopy(role, sender, arm.text), bus.Keep{AuthenticatedSender: arm.sender})
		if err != nil || kept.sequence == 0 {
			t.Fatalf("store %s: %v", arm.text, err)
		}
		if first == 0 {
			first = kept.sequence
		}
	}
	wakes := reportWakes(t, d)
	raiseKeptRoleWake(testwait.Context(t), cfg, role, []keptLaneWait{{lane: keptLane{role: role}, from: first}})
	if kept, all := roleWakeCounts(t, client.Conn, wakes, role); kept != 2 || all != 2 {
		t.Fatalf("a mixed lane produced %d wakes, %d kept; want one for each authority", all, kept)
	}
}

func roleWakeCounts(t *testing.T, conn *nats.Conn, wakes *nats.Subscription, role string) (kept, all int) {
	t.Helper()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the wake subscriber: %v", err)
	}
	pending, _, err := wakes.Pending()
	if err != nil {
		t.Fatalf("read pending wakes: %v", err)
	}
	for range pending {
		msg, err := wakes.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read a pending wake: %v", err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatalf("decode wake envelope: %v", err)
		}
		var report struct {
			Kind string `json:"kind"`
			Role string `json:"role"`
			Kept bool   `json:"kept"`
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &report); err != nil {
			t.Fatalf("decode wake payload: %v", err)
		}
		if report.Kind == wakeKindRole && report.Role == role {
			all++
			if report.Kept {
				kept++
			}
		}
	}
	return kept, all
}
