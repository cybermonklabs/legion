package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestWrongLastSequenceZeroAnswersUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("A3", func(t *testing.T) {
		t.Parallel()
		const role = "refused-at-zero-role"
		subject := bus.KeptRoleCursorSubject(role)
		url, expected := serverRefusingAtZero(t, subject)
		bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{Replicas: 1})
		lane := &roleKeepLaneCursor{
			cfg:     listenerDeliveryHandlerConfig{client: bustest.HeldClient(t, url), logger: logging.NewWithWriter("test", &cmdtest.LockedBuffer{})},
			role:    role,
			subject: subject,
		}
		end, err := roleKeepWriteFailed(lane.write(testwait.Context(t), bus.KeptRoleCursor{Claiming: 1}))
		if end != roleKeepDrainFailed || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("the walk's first claim refused at sequence 0 ended the drain %d with %v; want the drain failed (%d) on bus.ErrUnreadableSubject, not the lane left to another listener", end, err, roleKeepDrainFailed)
		}
		if lane.seq != 0 {
			t.Fatalf("the walk names cursor sequence %d after its refused claim, want 0", lane.seq)
		}
		if header := testwait.Receive(t, "the cursor write the server refused", expected); header != "0" {
			t.Fatalf("the cursor write expected the subject's last sequence %q, want 0", header)
		}
	})
	t.Run("A12", func(t *testing.T) {
		t.Parallel()
		const jti, htu = "jti-refused-at-zero", "https://envoy.example/v1/sessions"
		sum := sha256.Sum256([]byte(jti + "\x00" + htu))
		url, expected := serverRefusingAtZero(t, "$KV."+bus.DPoPProofBucket+"."+hex.EncodeToString(sum[:]))
		client := bustest.HeldClient(t, url)
		kv, err := ensureSpentProofBucket(testwait.Context(t), client.Connection(), client.JS(), 1)
		if err != nil {
			t.Fatalf("open the spent-proof bucket: %v", err)
		}
		spent, err := spentProofs{kv: kv}.CheckAndSetDPoPProofUsed(testwait.Context(t), jti, "", "", http.MethodGet, htu, time.Time{})
		if spent || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("the spent proof's create refused at sequence 0 answered spent %t, %v; want the store unavailable (bus.ErrUnreadableSubject), not a replay", spent, err)
		}
		if header := testwait.Receive(t, "the spent proof's create the server refused", expected); header != "0" {
			t.Fatalf("the spent proof's create expected the subject's last sequence %q, want 0", header)
		}
	})
}

func serverRefusingAtZero(t *testing.T, subject string) (string, <-chan string) {
	t.Helper()
	const refused = "refused.write"
	_, url := testnats.StartConfig(t, fmt.Sprintf("mappings: {%q: %q}\n", subject, refused), []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	expected := make(chan string, 1)
	if _, err := conn.Subscribe(refused, func(msg *natsgo.Msg) {
		select {
		case expected <- msg.Header.Get(natsgo.ExpectedLastSubjSeqHdr):
		default:
		}
		_ = msg.Respond([]byte(`{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 0"}}`))
	}); err != nil {
		t.Fatalf("answer the writes to %s: %v", subject, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("answer the writes to %s: %v", subject, err)
	}
	return url, expected
}
