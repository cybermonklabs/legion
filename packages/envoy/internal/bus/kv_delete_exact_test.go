package bus

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// heardKey is what a second connection to the server hears while a call runs: each message
// published to one key's subject (a write or a delete of the key) and each read of the bucket's
// stream (a stream message get from its leader, or a direct get), in the order each came.
type heardKey struct {
	writes, reads []*nats.Msg
}

// hearKey runs call while conn, a connection of the call's account of its own, hears everything
// sent in the account, and answers what it heard of key of bucket: every message up to a quiet of
// noRequestFor once call has returned, since what call sent has reached the server by then.
func hearKey(t *testing.T, conn *nats.Conn, bucket, key string, call func()) heardKey {
	t.Helper()
	sub, err := conn.SubscribeSync(">")
	if err != nil {
		t.Fatalf("hear the account: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the hearing: %v", err)
	}
	call()
	stream := "KV_" + bucket
	var heard heardKey
	for {
		msg, err := sub.NextMsg(noRequestFor)
		if errors.Is(err, nats.ErrTimeout) {
			return heard
		}
		if err != nil {
			t.Fatalf("read what the account heard: %v", err)
		}
		switch subject := msg.Subject; {
		case subject == "$KV."+bucket+"."+key:
			heard.writes = append(heard.writes, msg)
		case subject == "$JS.API.STREAM.MSG.GET."+stream, subject == "$JS.API.DIRECT.GET."+stream,
			strings.HasPrefix(subject, "$JS.API.DIRECT.GET."+stream+"."):
			heard.reads = append(heard.reads, msg)
		}
	}
}

// requireOneDeleteAt fails the test unless heard holds exactly one write of the key, a delete
// fenced at revision, marked with mark (the zero mark: with none), and no read of the bucket.
func requireOneDeleteAt(t *testing.T, heard heardKey, revision uint64, mark WriterMark) {
	t.Helper()
	if len(heard.writes) != 1 || len(heard.reads) != 0 {
		t.Fatalf("heard %d writes and %d reads of the bucket, want one delete and no read", len(heard.writes), len(heard.reads))
	}
	sent := heard.writes[0].Header
	if sent.Get(kvOperationHeader) != kvDeleteMarker || sent.Get(nats.ExpectedLastSubjSeqHdr) != strconv.FormatUint(revision, 10) ||
		sent.Get(WriterHeader) != mark.String() {
		t.Fatalf("the one write sent carries %v, want a delete fenced at %d marked %q", sent, revision, mark)
	}
}

// One strict delete at the caller's revision (DeleteExact), on an unmarked handle and on a marked
// one. Over a key a newer message replaced, the delete is refused with the stream's conflict
// returned unchanged, and the newer message stays, a writer's record as much as one the server
// stored by a RePublish, whose headers name another stream's sequence. The wire, heard from a
// second connection, shows one delete fenced at the caller's revision and no read of the key and
// no second delete after it. The control is DeleteAt at the same revision over the server's
// message, which reads the key from the stream's leader and deletes that newer message at the
// sequence it is stored at: what a request delete must not do. A DeleteExact at the key's newest
// revision deletes it with the same one delete, and one at revision 0 is refused with nothing
// sent.
func TestDeleteExactSendsOneDeleteAtTheCallersRevision(t *testing.T) {
	t.Parallel()
	const bucket = "kv_delete_exact"
	uri, plain := leaderReadBucket(t, bucket)
	wire := testnats.Connect(t, uri)
	conn := plain.Conn()
	for _, tc := range []struct {
		name, suffix string
		mark         WriterMark
	}{
		{"an unmarked handle", "plain", WriterMark{}},
		{"a marked handle", "marked", IntakeProcessorMark},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kv := plain.MarkedBy(tc.mark)
			suffix := tc.suffix

			// A writer's newer record.
			key := "exact_" + suffix
			answered, err := kv.Put(key, []byte("the request answered"))
			if err != nil {
				t.Fatalf("put %s: %v", key, err)
			}
			newer, err := kv.Put(key, []byte("a newer request"))
			if err != nil {
				t.Fatalf("put %s again: %v", key, err)
			}
			heard := hearKey(t, wire, bucket, key, func() { err = kv.DeleteExact(key, answered) })
			var apiErr *nats.APIError
			if !IsCASConflict(err) || !errors.Is(err, nats.ErrKeyRevisionMismatch) || !errors.As(err, &apiErr) ||
				apiErr.ErrorCode != nats.JSErrCodeStreamWrongLastSequence {
				t.Fatalf("DeleteExact(%s, %d) over the newer record at %d = %v, want the stream's wrong last sequence returned as it came", key, answered, newer, err)
			}
			requireOneDeleteAt(t, heard, answered, tc.mark)
			if entry, err := kv.Get(key); err != nil || entry.Revision() != newer || string(entry.Value()) != "a newer request" {
				t.Fatalf("%s after the refused delete is %v (%v), want the newer record kept at %d", key, entry, err, newer)
			}

			// A newer message the server stored, which DeleteAt's recovery would take.
			served := "exact_server_" + suffix
			read, err := kv.Put(served, []byte("the request answered"))
			if err != nil {
				t.Fatalf("put %s: %v", served, err)
			}
			republished := testnats.RepublishesKey(t, conn, bucket, served, []byte("a newer request the server stored"))
			heard = hearKey(t, wire, bucket, served, func() { err = kv.DeleteExact(served, read) })
			if !IsCASConflict(err) {
				t.Fatalf("DeleteExact(%s, %d) over the server's message at %d = %v, want the conflict", served, read, republished, err)
			}
			requireOneDeleteAt(t, heard, read, tc.mark)
			if stored := testnats.LastSequence(t, conn, bucket, served); stored != republished {
				t.Fatalf("%s's newest message is at %d after the refused delete, want the server's message kept at %d", served, stored, republished)
			}
			var deletedAt uint64
			heard = hearKey(t, wire, bucket, served, func() { deletedAt, err = kv.DeleteAt(t.Context(), served, read) })
			if err != nil || deletedAt != republished {
				t.Fatalf("control: DeleteAt(%s, %d) = %d, %v; want the server's message deleted at %d", served, read, deletedAt, err, republished)
			}
			if len(heard.writes) != 2 || len(heard.reads) == 0 {
				t.Fatalf("control: DeleteAt sent %d writes and %d reads, want the refused delete, the leader's read and the delete at the stored sequence",
					len(heard.writes), len(heard.reads))
			}

			// The key's newest revision, and revision 0.
			heard = hearKey(t, wire, bucket, key, func() { err = kv.DeleteExact(key, newer) })
			if err != nil {
				t.Fatalf("DeleteExact(%s, %d) at its newest revision: %v", key, newer, err)
			}
			requireOneDeleteAt(t, heard, newer, tc.mark)
			if _, err := kv.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("Get(%s) after the delete = %v, want %v", key, err, nats.ErrKeyNotFound)
			}
			kept, err := kv.Put(key, []byte("a request after the delete"))
			if err != nil {
				t.Fatalf("put %s after the delete: %v", key, err)
			}
			heard = hearKey(t, wire, bucket, key, func() { err = kv.DeleteExact(key, 0) })
			if !errors.Is(err, ErrRefused) || !errors.Is(err, ErrNoRevision) {
				t.Fatalf("DeleteExact(%s, 0) = %v, want %v", key, err, ErrNoRevision)
			}
			if len(heard.writes) != 0 || len(heard.reads) != 0 {
				t.Fatalf("DeleteExact(%s, 0) sent %d writes and %d reads, want nothing sent", key, len(heard.writes), len(heard.reads))
			}
			if entry, err := kv.Get(key); err != nil || entry.Revision() != kept {
				t.Fatalf("%s after the refused delete at revision 0 is %v (%v), want its record kept at %d", key, entry, err, kept)
			}
		})
	}
}
