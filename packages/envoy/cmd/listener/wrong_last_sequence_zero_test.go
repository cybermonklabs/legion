package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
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
		client := bustest.HeldClient(t, url)
		lane := &roleKeepLaneCursor{
			cfg:     listenerDeliveryHandlerConfig{client: client, logger: logging.NewWithWriter("test", &cmdtest.LockedBuffer{})},
			role:    role,
			subject: subject,
		}
		var expectedSequence uint64
		requireDrainFailed := func(write string, refused error) {
			t.Helper()
			end, err := roleKeepWriteFailed(refused)
			if end != roleKeepDrainFailed || !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, bus.ErrCursorMoved) {
				t.Fatalf("%s refused at sequence 0 ended the drain %d with %v; want the drain failed (%d) on bus.ErrUnreadableSubject, not the lane left to another listener", write, end, err, roleKeepDrainFailed)
			}
			if lane.seq != expectedSequence {
				t.Fatalf("the walk names cursor sequence %d after %s was refused, want %d", lane.seq, write, expectedSequence)
			}
			if header := testwait.Receive(t, write+" the server refused", expected); header != strconv.FormatUint(expectedSequence, 10) {
				t.Fatalf("%s expected the subject's last sequence %q, want %d", write, header, expectedSequence)
			}
		}
		requireDrainFailed("the walk's first claim", lane.write(testwait.Context(t), bus.KeptRoleCursor{Claiming: 1}))

		older := storeOlderCursor(t, client.JS(), subject, bus.KeptRoleCursor{Kept: 1, EndID: "an-earlier-walks-end"})
		if older.Sequence == 0 {
			t.Fatal("the older cursor has no stored revision")
		}
		expectedSequence, lane.seq = older.Sequence, older.Sequence
		requireDrainFailed("the walk's end over an older cursor", lane.end(testwait.Context(t), 2))
		held, err := client.JS().GetLastMsg(bus.Stream, subject)
		if err != nil || held.Sequence != older.Sequence || string(held.Data) != string(older.Data) {
			t.Fatalf("the cursor after the refused end is %v (read error %v), want the unchanged older cursor %v", held, err, older)
		}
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

// The server refuses publishes to the cursor subject, so the seed reaches it through the stream's
// transform rather than the account's publish mapping.
func storeOlderCursor(t *testing.T, js natsgo.JetStreamContext, subject string, cursor bus.KeptRoleCursor) *natsgo.RawStreamMsg {
	t.Helper()
	seed := bus.KeptRoleCursorSubject("seeds-the-older-cursor")
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s before seeding its cursor: %v", bus.Stream, err)
	}
	config := info.Config
	config.SubjectTransform = &natsgo.SubjectTransformConfig{Source: seed, Destination: subject}
	if _, err := js.UpdateStream(&config); err != nil {
		t.Fatalf("set %s's seed transform from %s to %s: %v", bus.Stream, seed, subject, err)
	}
	body, err := json.Marshal(cursor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(seed, body); err != nil {
		t.Fatalf("store the older cursor: %v", err)
	}
	held, err := js.GetLastMsg(bus.Stream, subject)
	if err != nil || string(held.Data) != string(body) {
		t.Fatalf("%s holds %v (read error %v), want the older cursor %s", subject, held, err, body)
	}
	if _, err := js.UpdateStream(&info.Config); err != nil {
		t.Fatalf("restore %s's configuration after seeding its cursor: %v", bus.Stream, err)
	}
	return held
}
