package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
		url, expected := testnats.StartRefusingAtZero(t, subject)
		bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{Replicas: 1})
		index := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream)
		client := bustest.HeldClient(t, index.URL())
		lane := &roleKeepLaneCursor{
			cfg:     listenerDeliveryHandlerConfig{client: client, logger: logging.NewWithWriter("test", &cmdtest.LockedBuffer{})},
			role:    role,
			subject: subject,
		}
		requireDrainFailed := func(write string, refused error) {
			t.Helper()
			end, err := roleKeepWriteFailed(refused)
			if end != roleKeepDrainFailed || !errors.Is(err, bus.ErrUnreadableSubject) {
				t.Fatalf("%s refused at sequence 0 ended the drain %d with %v; want the drain failed (%d) on bus.ErrUnreadableSubject, not the lane left to another listener", write, end, err, roleKeepDrainFailed)
			}
			if lane.seq != 0 {
				t.Fatalf("the walk names cursor sequence %d after %s was refused, want 0", lane.seq, write)
			}
			if header := testwait.Receive(t, write+" the server refused", expected); header != "0" {
				t.Fatalf("%s expected the subject's last sequence %q, want 0", write, header)
			}
		}
		requireDrainFailed("the walk's first claim", lane.write(testwait.Context(t), bus.KeptRoleCursor{Claiming: 1}))

		storeOlderCursor(t, client.JS(), subject, bus.KeptRoleCursor{Kept: 1, EndID: "an-earlier-walks-end"})
		server := testnats.Connect(t, url)
		if _, err := server.Subscribe("cursor.not.listed", func(msg *natsgo.Msg) {
			_ = msg.Respond([]byte(`{"config":{"num_replicas":1},"state":{"messages":0},"cluster":{"leader":"n1"}}`))
		}); err != nil {
			t.Fatalf("answer the guard's first read of %s: %v", subject, err)
		}
		if err := server.Flush(); err != nil {
			t.Fatalf("answer the guard's first read of %s: %v", subject, err)
		}
		index.Misdirect(0, 1, "cursor.not.listed")
		requireDrainFailed("the walk's end over an older cursor", lane.end(testwait.Context(t), 2))
	})
	t.Run("A12", func(t *testing.T) {
		t.Parallel()
		const jti, htu = "jti-refused-at-zero", "https://envoy.example/v1/sessions"
		sum := sha256.Sum256([]byte(jti + "\x00" + htu))
		url, expected := testnats.StartRefusingAtZero(t, "$KV."+bus.DPoPProofBucket+"."+hex.EncodeToString(sum[:]))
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

func storeOlderCursor(t *testing.T, js natsgo.JetStreamContext, subject string, cursor bus.KeptRoleCursor) {
	t.Helper()
	seed := bus.KeptRoleCursorSubject("seeds-the-older-cursor")
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	info.Config.SubjectTransform = &natsgo.SubjectTransformConfig{Source: seed, Destination: subject}
	testnats.UpdateStream(t, js, info.Config)
	body, err := json.Marshal(cursor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(seed, body); err != nil {
		t.Fatalf("store the older cursor: %v", err)
	}
	if held, err := js.GetLastMsg(bus.Stream, subject); err != nil || string(held.Data) != string(body) {
		t.Fatalf("%s holds %v (read error %v), want the older cursor %s", subject, held, err, body)
	}
}
