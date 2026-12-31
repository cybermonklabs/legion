package bus

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheRevisionLeaderReadSendsTheStreamMessageGetAndAnswersAsGetRevisionDoes(t *testing.T) {
	t.Parallel()
	const bucket = "kv_revision_leader"
	stream := "KV_" + bucket
	uri, kv := leaderReadBucket(t, bucket)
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
	ctx := testwait.Context(t)
	marker, err := kv.NewestFromLeader(ctx, "ses_gone")
	if err != nil || marker.Operation() != nats.KeyValueDelete {
		t.Fatalf("the delete marker of ses_gone is %v (%v), want a delete marker", marker, err)
	}

	watcher, err := Connect([]string{uri})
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
	request := requestFor(t, streamMsgGets, stream, testwait.Remaining(t, testwait.Margin()))
	if request == nil {
		t.Fatalf("GetRevisionFromLeader sent no stream message get of %s", stream)
	}
	if want := "$JS.API.STREAM.MSG.GET." + stream; request.Subject != want {
		t.Errorf("GetRevisionFromLeader sent %s, want %s", request.Subject, want)
	}
	if want := `"seq":` + strconv.FormatUint(live, 10); !strings.Contains(string(request.Data), want) {
		t.Errorf("GetRevisionFromLeader asked %s, want it to carry %s", request.Data, want)
	}
	if sent := requestBeforeMarker(t, kv.owner.Connection(), watcher.Connection(), directGets, stream); sent != nil {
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

func TestTheClassifiedRevisionLeaderReadKeepsServerCopiesOutOfValues(t *testing.T) {
	t.Parallel()
	const bucket = "kv_revision_classified"
	_, kv := leaderReadBucket(t, bucket)
	ctx := testwait.Context(t)
	live, err := kv.Put("ses_live", []byte("live"))
	if err != nil {
		t.Fatal(err)
	}
	source, err := kv.Put("ses_source", []byte("source"))
	if err != nil {
		t.Fatal(err)
	}
	copied := testnats.ServerCopiesKey(t, kv.Streams().Conn(), bucket, "ses_copied", bucket, "ses_source")
	if _, err := kv.Put("ses_deleted", []byte("deleted")); err != nil {
		t.Fatal(err)
	}
	if err := kv.Delete("ses_deleted"); err != nil {
		t.Fatal(err)
	}
	marker := testnats.LastSequence(t, kv.Streams().Conn(), bucket, "ses_deleted")
	for _, row := range []struct {
		name     string
		key      string
		revision uint64
		kind     LeaderKind
		value    string
	}{
		{name: "ordinary value", key: "ses_live", revision: live, kind: LeaderPut, value: "live"},
		{name: "server copy", key: "ses_copied", revision: copied, kind: LeaderServerWritten},
		{name: "another key", key: "ses_live", revision: source, kind: LeaderAbsent},
		{name: "delete marker", key: "ses_deleted", revision: marker, kind: LeaderAbsent},
		{name: "missing revision", key: "ses_live", revision: marker + 100, kind: LeaderAbsent},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry, err := kv.ReadRevisionFromLeader(ctx, row.key, row.revision)
			if err != nil || entry.Kind != row.kind || string(entry.Value) != row.value {
				t.Fatalf("read %s at revision %d: %+v, %v; want kind %d, value %q", row.key, row.revision, entry, err, row.kind, row.value)
			}
			if row.kind != LeaderAbsent && entry.Revision != row.revision {
				t.Errorf("the classified record has revision %d, want %d", entry.Revision, row.revision)
			}
			if row.kind == LeaderServerWritten && (entry.Header.Get(nats.JSSequence) == "" || !entry.WrittenByServer()) {
				t.Errorf("the server copy lost its provenance: %+v", entry)
			}
		})
	}
	legacy, err := kv.GetRevisionFromLeader(ctx, "ses_copied", copied)
	if err != nil || legacy.Revision() != copied || string(legacy.Value()) != "source" {
		t.Fatalf("the existing revision getter changed its copied-value contract: %v, %v", legacy, err)
	}
}
