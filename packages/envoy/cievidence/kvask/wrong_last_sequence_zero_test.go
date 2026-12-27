package kvask_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cievidence/kvask"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWrongLastSequenceZeroAnswersUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("A11", func(t *testing.T) {
		head := cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "5e1d000000000000000000000000000000000072"}
		url, expected := serverRefusingAtZero(t, "$KV."+cievidence.BucketName+"."+cievidence.AskKey(head))
		conn := testnats.Connect(t, url)
		js, err := jetstream.New(conn, testnats.RequestTimeout(t))
		if err != nil {
			t.Fatal(err)
		}
		ctx := testnats.Context(t)
		kv, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: cievidence.BucketName, History: 1, Storage: jetstream.FileStorage})
		if err != nil {
			t.Fatal(err)
		}
		request := cievidence.ReadRequest{Head: head, Reason: "backfill", AskedAt: time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)}
		put, err := kvask.Ask(ctx, conn, kv, request)
		if put || !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, jetstream.ErrKeyExists) {
			t.Fatalf("the ask refused at sequence 0 answered put %t, %v; want the store unavailable (bus.ErrUnreadableSubject), not an ask already waiting", put, err)
		}
		if header := testwait.Receive(t, "the ask the server refused", expected); header != "0" {
			t.Fatalf("the ask expected the subject's last sequence %q, want 0", header)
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
