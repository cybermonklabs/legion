package kvask_test

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cievidence/kvask"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// TestAskPutsOneRequestWhereNoneWaits asks reads of heads on a real NATS server's CI store over
// the public jetstream API: the first ask of a head puts its request at its key, a second keeps
// the request that waits and puts none, an ask after the request was answered and deleted puts
// one again, a head named with dots gets its own key, and a store that is gone is Ask's error.
func TestAskPutsOneRequestWhereNoneWaits(t *testing.T) {
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)
	kv, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: cievidence.BucketName, History: 1, Storage: jetstream.FileStorage})
	if err != nil {
		t.Fatal(err)
	}
	asked := time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC)
	head := cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "cbbfe0f2a3b4c5d6e7f8091a2b3c4d5e6f708192"}
	first := cievidence.ReadRequest{Head: head, Reason: "backfill", AskedAt: asked}

	stored := func(head cievidence.Head) (cievidence.ReadRequest, uint64) {
		t.Helper()
		entry, err := kv.Get(ctx, cievidence.AskKey(head))
		if err != nil {
			t.Fatalf("read the request of %s: %v", head, err)
		}
		var request cievidence.ReadRequest
		if err := json.Unmarshal(entry.Value(), &request); err != nil {
			t.Fatalf("the request of %s is %s: %v", head, entry.Value(), err)
		}
		return request, entry.Revision()
	}

	if put, err := kvask.Ask(ctx, kv, first); err != nil || !put {
		t.Fatalf("the first ask of %s put %t (%v), want a request put", head, put, err)
	}
	got, revision := stored(head)
	if got != first {
		t.Fatalf("the request stored is %+v, want %+v", got, first)
	}
	if got.Seq != 0 {
		t.Fatalf("a reader's request holds seq %d, want none: Dispatch deletes it only at the revision it listed", got.Seq)
	}

	second := first
	second.Reason, second.AskedAt = "a held run", asked.Add(time.Minute)
	if put, err := kvask.Ask(ctx, kv, second); err != nil || put {
		t.Fatalf("a second ask while the first waits put %t (%v), want none put", put, err)
	}
	if got, again := stored(head); got != first || again != revision {
		t.Fatalf("after a second ask the request is %+v at revision %d, want the first, %+v at %d", got, again, first, revision)
	}

	if err := kv.Delete(ctx, cievidence.AskKey(head)); err != nil {
		t.Fatal(err)
	}
	if put, err := kvask.Ask(ctx, kv, second); err != nil || !put {
		t.Fatalf("an ask after the request was answered put %t (%v), want a request put", put, err)
	}
	if got, _ := stored(head); got != second {
		t.Fatalf("the request asked again is %+v, want %+v", got, second)
	}

	dotted := cievidence.ReadRequest{Head: cievidence.Head{Owner: "sjawhar", Repo: ".github..v2.", SHA: head.SHA}, Reason: "backfill", AskedAt: asked}
	if put, err := kvask.Ask(ctx, kv, dotted); err != nil || !put {
		t.Fatalf("the ask of %s put %t (%v), want a request put", dotted.Head, put, err)
	}
	if got, _ := stored(dotted.Head); got != dotted {
		t.Fatalf("the request of %s is %+v, want %+v", dotted.Head, got, dotted)
	}

	if _, err := kvask.Ask(ctx, kv, cievidence.ReadRequest{Head: head, AskedAt: asked}); err == nil {
		t.Error("an ask that names no reason is put")
	}

	if err := js.DeleteKeyValue(ctx, cievidence.BucketName); err != nil {
		t.Fatal(err)
	}
	gone := cievidence.ReadRequest{Head: cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "72bdb00e0000000000000000000000000000000a"}, Reason: "backfill", AskedAt: asked}
	put, err := kvask.Ask(ctx, kv, gone)
	if err == nil || put || errors.Is(err, jetstream.ErrKeyExists) {
		t.Fatalf("an ask on a store that is gone answers %t, %v; want its failure", put, err)
	}
}
