package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARoleWakeNamesAKeptMessageOnlyAfterItsCopyIsStored holds that a kept role send raises one
// wake report, after its copy is stored and marked kept: no report goes out while the keep is
// under way, and none beside the kept one.
func TestARoleWakeNamesAKeptMessageOnlyAfterItsCopyIsStored(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	useDispatchPrincipal(d, rigDispatchPrincipal)
	wakes := reportWakes(t, d)
	role := legionclaim.RoleToken("infra", "INFRA-301", "tester")
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	original := d.delivery.keepPublish
	d.delivery.keepPublish = func(ctx context.Context, caller bus.JetStreamCaller, subject string, item contracts.Envelope, id string, keep bus.Keep) (bus.StoredAck, error) {
		once.Do(func() { close(entered) })
		select {
		case <-release:
			return original(ctx, caller, subject, item, id, keep)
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

// roleWakeCounts reads the wake reports pending on wakes and answers how many are role reports of
// role, and how many of those are marked kept.
func roleWakeCounts(t *testing.T, conn *nats.Conn, wakes *nats.Subscription, role string) (kept, all int) {
	t.Helper()
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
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
