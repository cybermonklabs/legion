package bus

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The leader's read of one revision is the stream message get of the bucket's stream by sequence,
// which a listener's grant holds, and no direct get, whose by-sequence subject carries no key token
// and is held by no grant. It answers as GetRevision does: the key's value at that revision, and
// nats.ErrKeyNotFound for a revision that holds another key's message, a delete marker, or one a
// later write of the key replaced, which the bucket's history of one removed. After the read, the
// same client sends a marker to the direct gets' subscription, so a direct get the read sent arrives
// ahead of it (requestBeforeMarker).
func TestTheRevisionLeaderReadSendsTheStreamMessageGetAndAnswersAsGetRevisionDoes(t *testing.T) {
	t.Parallel()
	const bucket = "kv_revision_leader"
	// The marker names no existing stream and has no reply subject.
	const directGetMarker = "$JS.API.DIRECT.GET.MARK_" + bucket
	stream := "KV_" + bucket
	uri, kv := leaderReadBucket(t, bucket)
	conn := kv.Streams().Conn()
	put := func(key, value string) uint64 {
		t.Helper()
		revision, err := kv.Put(key, []byte(value))
		if err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		return revision
	}
	live := put("ses_live", "live")
	other := put("ses_other", "other")
	replaced := put("ses_moved", "first")
	put("ses_moved", "second")
	put("ses_gone", "gone")
	if err := kv.Delete("ses_gone"); err != nil {
		t.Fatalf("delete ses_gone: %v", err)
	}
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	marker, err := kv.NewestFromLeader(ctx, "ses_gone")
	if err != nil || marker.Operation() != nats.KeyValueDelete {
		t.Fatalf("the delete marker of ses_gone is %v (%v), want a delete marker", marker, err)
	}

	watcher, err := Connect([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the second connection: %v", err)
	}
	t.Cleanup(watcher.Close)
	directGets, err := watcher.Conn.SubscribeSync("$JS.API.DIRECT.GET.>")
	if err != nil {
		t.Fatalf("subscribe to the direct gets: %v", err)
	}
	streamMsgGets, err := watcher.Conn.SubscribeSync("$JS.API.STREAM.MSG.GET.>")
	if err != nil {
		t.Fatalf("subscribe to the stream message gets: %v", err)
	}
	if err := watcher.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}

	entry, err := kv.GetRevisionFromLeader(ctx, "ses_live", live)
	if err != nil {
		t.Fatalf("GetRevisionFromLeader(ses_live, %d): %v", live, err)
	}
	if entry.Key() != "ses_live" || string(entry.Value()) != "live" || entry.Revision() != live || entry.Operation() != nats.KeyValuePut || entry.Created().IsZero() {
		t.Errorf("GetRevisionFromLeader(ses_live, %d) = %s = %q at %d (%v, created %s), want ses_live = \"live\" at %d, a put with its stored time",
			live, entry.Key(), entry.Value(), entry.Revision(), entry.Operation(), entry.Created(), live)
	}
	request := awaitStreamRequest(t, ctx, streamMsgGets, stream, "the stream message get of "+stream+" from GetRevisionFromLeader(ses_live)")
	if want := "$JS.API.STREAM.MSG.GET." + stream; request.Subject != want {
		t.Errorf("GetRevisionFromLeader sent %s, want %s", request.Subject, want)
	}
	if want := `"seq":` + strconv.FormatUint(live, 10); !strings.Contains(string(request.Data), want) {
		t.Errorf("GetRevisionFromLeader asked %s, want it to carry %s", request.Data, want)
	}
	if sent := requestBeforeMarker(t, ctx, conn, directGets, stream, directGetMarker); sent != nil {
		t.Errorf("GetRevisionFromLeader sent %s, want no direct get at all: no listener's grant holds one by sequence", sent.Subject)
	}

	for _, row := range []struct {
		what     string
		key      string
		revision uint64
	}{
		{"another key's message", "ses_live", other},
		{"a revision a later write of the key replaced", "ses_moved", replaced},
		{"a delete marker", "ses_gone", marker.Revision()},
		{"a revision the stream never stored", "ses_live", marker.Revision() + 100},
	} {
		if _, err := kv.GetRevisionFromLeader(ctx, row.key, row.revision); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Errorf("GetRevisionFromLeader(%s, %d), %s, answered %v, want nats.ErrKeyNotFound", row.key, row.revision, row.what, err)
		}
	}
}
