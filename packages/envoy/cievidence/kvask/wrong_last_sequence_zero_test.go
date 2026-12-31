package kvask_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cievidence/kvask"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestWrongLastSequenceZeroAnswersUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("A11", func(t *testing.T) {
		head := cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "5e1d000000000000000000000000000000000072"}
		url, expected := testnats.StartRefusingAtZero(t, "$KV."+cievidence.BucketName+"."+cievidence.AskKey(head))
		js, err := jetstream.New(testnats.Connect(t, url), testnats.RequestTimeout(t))
		if err != nil {
			t.Fatal(err)
		}
		ctx := testnats.Context(t)
		kv, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: cievidence.BucketName, History: 1, Storage: jetstream.FileStorage})
		if err != nil {
			t.Fatal(err)
		}
		request := cievidence.ReadRequest{Head: head, Reason: "backfill", AskedAt: time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)}
		put, err := kvask.Ask(ctx, kv, request)
		if put || err == nil || errors.Is(err, jetstream.ErrKeyExists) {
			t.Fatalf("the ask refused at sequence 0 answered put %t, %v; want an error that is not jetstream.ErrKeyExists, not an ask already waiting", put, err)
		}
		if header := testwait.Receive(t, "the ask the server refused", expected); header != "0" {
			t.Fatalf("the ask expected the subject's last sequence %q, want 0", header)
		}
	})
}
