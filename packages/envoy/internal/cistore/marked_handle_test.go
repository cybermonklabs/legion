package cistore

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The handles a row writes through: the processor's marked one, and an unmarked one as the
// control.
var handleKinds = []struct {
	name string
	mark bus.WriterMark
}{
	{"the processor's marked handle", bus.IntakeProcessorMark},
	{"control: an unmarked handle", bus.WriterMark{}},
}

// handleRig is one row's CI state bucket on a NATS account of its own, made as the listener's Open
// makes it; a handle of it opened as a caller of WithKeyValue opens one, marked with mark; the
// listener's store and Dispatch's writer each opened on that handle, with no connection of their
// own; and a second connection that hears the account and reads the bucket's stream from its
// leader.
type handleRig struct {
	conn, wire *natsgo.Conn
	reads      natsgo.JetStreamContext
	store      *Store
	writer     *Writer
}

func newHandleRig(t *testing.T, mark bus.WriterMark) *handleRig {
	t.Helper()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	makeCIBucket(t, conn)
	handle := openedHandle(t, conn, bus.CIStateBucket).MarkedBy(mark)
	store, err := Open(t.Context(), nil, logging.New("test"), WithKeyValue(handle))
	if err != nil {
		t.Fatalf("open the store on the handle: %v", err)
	}
	t.Cleanup(store.StopWatch)
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("cache not ready: %v", err)
	}
	writer, err := OpenWriter(nil, nil, logging.New("writer"), newVerifyWatch(t), WithWriterKeyValue(handle))
	if err != nil {
		t.Fatalf("open the writer on the handle: %v", err)
	}
	wire := testnats.Connect(t, uri)
	reads, err := wire.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return &handleRig{conn: conn, wire: wire, reads: reads, store: store, writer: writer}
}

// makeCIBucket makes the CI state bucket on conn as the listener's Open makes it for a test
// (openStore): file storage, one copy, an hour's TTL.
func makeCIBucket(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: natsgo.FileStorage, TTL: time.Hour})
}

// openedHandle is bucket's handle on conn as a process that opens it itself opens it, with no mark.
func openedHandle(t *testing.T, conn *natsgo.Conn, bucket string) bus.KeyValue {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := bus.OpenKeyValue(t.Context(), conn, js, bucket)
	if err != nil {
		t.Fatalf("open KV bucket %s: %v", bucket, err)
	}
	return kv
}

// newest is key's newest message in the CI bucket's stream, with the headers it is stored with,
// read from the stream's leader.
func (r *handleRig) newest(t *testing.T, key string) *natsgo.RawStreamMsg {
	t.Helper()
	msg, err := r.reads.GetLastMsg("KV_"+bus.CIStateBucket, testnats.KVSubject(bus.CIStateBucket, key))
	if err != nil {
		t.Fatalf("read the newest message of %s: %v", key, err)
	}
	return msg
}

// heardKey is what the second connection heard while a call ran: each message published to one
// key's subject (a write or a delete of the key), each read of the bucket's stream from its
// leader (a stream message get), and each direct get of it.
type heardKey struct {
	writes                  []*natsgo.Msg
	leaderReads, directGets int
}

// hear runs call while the second connection hears the row's account, and answers what it heard
// of key: every message up to a quiet of half a second once call has returned, since what call
// sent has reached the server by then. A consumer's delivery carries the stored message's subject
// too, so one with a $JS.ACK reply is a delivery, not another publish of the key.
func (r *handleRig) hear(t *testing.T, key string, call func()) heardKey {
	t.Helper()
	sub, err := r.wire.SubscribeSync(">")
	if err != nil {
		t.Fatalf("hear the account: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := r.wire.Flush(); err != nil {
		t.Fatalf("flush the hearing: %v", err)
	}
	call()
	stream := "KV_" + bus.CIStateBucket
	var heard heardKey
	for {
		msg, err := sub.NextMsg(500 * time.Millisecond)
		if errors.Is(err, natsgo.ErrTimeout) {
			return heard
		}
		if err != nil {
			t.Fatalf("read what the account heard: %v", err)
		}
		switch subject := msg.Subject; {
		case subject == testnats.KVSubject(bus.CIStateBucket, key) && !strings.HasPrefix(msg.Reply, "$JS.ACK."):
			heard.writes = append(heard.writes, msg)
		case subject == "$JS.API.STREAM.MSG.GET."+stream:
			heard.leaderReads++
		case subject == "$JS.API.DIRECT.GET."+stream, strings.HasPrefix(subject, "$JS.API.DIRECT.GET."+stream+"."):
			heard.directGets++
		}
	}
}

// wantWritten fails the test unless header, a write's headers as it was sent or stored, names
// mark's writer (none for the zero mark), the KV operation op ("" for a put) and the expected last
// subject sequence fence ("" for none).
func wantWritten(t *testing.T, what string, header natsgo.Header, mark bus.WriterMark, op, fence string) {
	t.Helper()
	if got := header.Get(bus.WriterHeader); got != mark.String() {
		t.Fatalf("%s: written by %q, want %q", what, got, mark)
	}
	if got := header.Get("KV-Operation"); got != op {
		t.Fatalf("%s: the KV operation %q, want %q", what, got, op)
	}
	if got := header.Get(natsgo.ExpectedLastSubjSeqHdr); got != fence {
		t.Fatalf("%s: written at the expected revision %q, want %q", what, got, fence)
	}
}

// serverStoresRequest stores body as key's newest message the way a RePublish stores one: a
// stream of the row's own RePublishes the message it stores on a subject of its own to key's
// subject, so the bucket's stream stores body with that stream's Nats-Stream, Nats-Subject and
// Nats-Sequence headers, which name that stream's own sequence and not the one the bucket stores it
// at. It answers the sequence the bucket stores it at, read from the stream's leader once it is
// there.
func serverStoresRequest(t *testing.T, conn *natsgo.Conn, key string, body []byte) uint64 {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	const stream, subject = "REPUBLISH_NEWER_REQUEST", "republish.newer.request"
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: natsgo.MemoryStorage,
		RePublish: &natsgo.RePublish{Source: subject, Destination: testnats.KVSubject(bus.CIStateBucket, key)}}); err != nil {
		t.Fatalf("create the republishing stream: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteStream(stream) })
	before := testnats.LastSequence(t, conn, bus.CIStateBucket, key)
	if _, err := js.Publish(subject, body); err != nil {
		t.Fatalf("publish the newer request to %s: %v", subject, err)
	}
	return testwait.Until(t, "the RePublish of a newer request to be stored under "+key, func() (uint64, bool) {
		stored := testnats.LastSequence(t, conn, bus.CIStateBucket, key)
		return stored, stored > before
	})
}

// A head's second read request is written once Dispatch has answered and deleted the first: over
// the delete marker that delete left, at the marker's revision, through the processor's marked
// handle, and through an unmarked one as the control. The first request is a create at revision 0;
// Dispatch's DoneReading deletes it at the revision it listed; the second create is refused at
// revision 0 by the marker, reads the key's newest message, and writes over the marker. Every write
// through the marked handle carries the processor's mark, and its read of the marker is a stream
// message get from the stream's leader, never a direct get, so a grant that holds no direct get
// writes the second request too. The unmarked handle's is nats.go's own Create, whose read is a
// direct get, which the wire reading sees.
func TestASecondReadRequestOfAHeadIsWrittenAfterTheFirstWasAnswered(t *testing.T) {
	for _, kind := range handleKinds {
		t.Run(kind.name, func(t *testing.T) {
			r := newHandleRig(t, kind.mark)
			ctx := t.Context()
			h := head{"example-org", "example-repo", "61", "5e1d000000000000000000000000000000000061"}
			ciHead := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
			key := readKey(h.owner, h.repo, h.number, h.sha)

			if written, err := r.store.requestRead(ctx, ciHead); err != nil || !written {
				t.Fatalf("write the first read request: %t, %v", written, err)
			}
			first := r.newest(t, key)
			wantWritten(t, "the first read request", first.Header, kind.mark, "", "0")
			requests, err := r.writer.ReadRequests(ctx)
			if err != nil || len(requests) != 1 || requests[0].Revision != first.Sequence {
				t.Fatalf("the read listing answered %+v (%v), want the first request at %d", requests, err, first.Sequence)
			}
			if err := r.writer.DoneReading(ctx, ciHead, first.Sequence); err != nil {
				t.Fatalf("delete the answered request: %v", err)
			}
			marker := r.newest(t, key)
			wantWritten(t, "the answered request's delete", marker.Header, kind.mark, "DEL", strconv.FormatUint(first.Sequence, 10))

			var written bool
			heard := r.hear(t, key, func() { written, err = r.store.requestRead(ctx, ciHead) })
			if err != nil || !written {
				t.Fatalf("write the second read request over the answered one's marker: %t, %v", written, err)
			}
			second := r.newest(t, key)
			wantWritten(t, "the second read request", second.Header, kind.mark, "", strconv.FormatUint(marker.Sequence, 10))
			if string(second.Data) != string(first.Data) {
				t.Fatalf("the second read request holds %s, want the head's request %s", second.Data, first.Data)
			}
			if len(heard.writes) != 2 {
				var sent []string
				for _, msg := range heard.writes {
					sent = append(sent, fmt.Sprintf("%v %q", msg.Header, msg.Data))
				}
				t.Fatalf("the second request sent %d writes of its key (%s), want the create refused at revision 0 and the write over the marker",
					len(heard.writes), strings.Join(sent, "; "))
			}
			for i, fence := range []uint64{0, marker.Sequence} {
				wantWritten(t, "the second request's write "+strconv.Itoa(i+1), heard.writes[i].Header, kind.mark, "", strconv.FormatUint(fence, 10))
			}
			if kind.mark == bus.IntakeProcessorMark {
				if heard.directGets != 0 || heard.leaderReads == 0 {
					t.Fatalf("the marked create read the marker with %d direct gets and %d stream message gets, want stream message gets alone", heard.directGets, heard.leaderReads)
				}
			} else if heard.directGets == 0 {
				t.Fatal("control: nats.go's create sent no direct get, so the wire reading cannot see one")
			}
			if requests, err := r.writer.ReadRequests(ctx); err != nil || len(requests) != 1 || requests[0].Revision != second.Sequence {
				t.Fatalf("the read listing after the second request answered %+v (%v), want it at %d", requests, err, second.Sequence)
			}
		})
	}
}

// Each of cistore's three request deletes - Dispatch's DoneReading of a read request, the summary
// loop's dropRequest of its own verify request, and Dispatch's DoneVerifying - leaves a newer
// request that replaced the revision its caller answered, through the processor's marked handle
// and through an unmarked one. The newer request is one whose message carries headers the server
// wrote, stored by a RePublish, whose Nats-Sequence names another stream's sequence: what DeleteAt
// would read from the stream's leader and delete at the sequence it is stored at. The delete is
// refused, its conflict answered as no error, as each of the three answers a request written
// since, and the newer request stays the key's newest message, the read listing listing it at
// its own revision. The wire, heard from a second connection, shows one delete, fenced at the
// revision answered and marked as the handle marks, and no read of the bucket after it.
func TestARequestDeleteNeverRemovesANewerRequest(t *testing.T) {
	ctx := t.Context()
	h := head{"example-org", "example-repo", "62", "5e1d000000000000000000000000000000000062"}
	ciHead := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	encode := func(t *testing.T, request any) []byte {
		t.Helper()
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatalf("encode the newer request: %v", err)
		}
		return body
	}
	for _, del := range []struct {
		name string
		key  string
		// request writes the request the delete answers, and answers the value of a newer one.
		request func(t *testing.T, r *handleRig) []byte
		// remove deletes the request at revision, as the caller that answered it deletes it.
		remove func(t *testing.T, r *handleRig, revision uint64)
	}{
		{
			name: "Dispatch's DoneReading of a read request",
			key:  readKey(h.owner, h.repo, h.number, h.sha),
			request: func(t *testing.T, r *handleRig) []byte {
				if written, err := r.store.requestRead(ctx, ciHead); err != nil || !written {
					t.Fatalf("write the read request: %t, %v", written, err)
				}
				return encode(t, readRequest{Kind: readKeyPrefix, Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha})
			},
			remove: func(t *testing.T, r *handleRig, revision uint64) {
				if err := r.writer.DoneReading(ctx, ciHead, revision); err != nil {
					t.Fatalf("DoneReading at %d: %v", revision, err)
				}
			},
		},
		{
			name: "the summary loop's dropRequest of its verify request",
			key:  verifyKey(h.owner, h.repo, h.number, h.sha),
			request: func(t *testing.T, r *handleRig) []byte {
				if _, err := r.store.requestVerify(ctx, ciHead, 1, "claim-1"); err != nil {
					t.Fatalf("write the verify request: %v", err)
				}
				return encode(t, verifyRequest{Kind: verifyKeyPrefix, Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Generation: 2})
			},
			remove: func(t *testing.T, r *handleRig, revision uint64) { r.store.dropRequest(t.Context(), h.key(), revision) },
		},
		{
			name: "Dispatch's DoneVerifying of a verify request",
			key:  verifyKey(h.owner, h.repo, h.number, h.sha),
			request: func(t *testing.T, r *handleRig) []byte {
				if _, err := r.store.requestVerify(ctx, ciHead, 1, "claim-1"); err != nil {
					t.Fatalf("write the verify request: %v", err)
				}
				return encode(t, verifyRequest{Kind: verifyKeyPrefix, Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Generation: 2})
			},
			remove: func(t *testing.T, r *handleRig, revision uint64) {
				if err := r.writer.DoneVerifying(ctx, ciHead, revision); err != nil {
					t.Fatalf("DoneVerifying at %d: %v", revision, err)
				}
			},
		},
	} {
		for _, kind := range handleKinds {
			t.Run(del.name+" through "+kind.name, func(t *testing.T) {
				r := newHandleRig(t, kind.mark)
				newerBody := del.request(t, r)
				answered := r.newest(t, del.key).Sequence
				newer := serverStoresRequest(t, r.conn, del.key, newerBody)
				if stored := r.newest(t, del.key); stored.Header.Get(natsgo.JSSequence) == "" || stored.Sequence != newer {
					t.Fatalf("the newer request is %+v, want a message at %d carrying the server's headers", stored.Header, newer)
				}

				heard := r.hear(t, del.key, func() { del.remove(t, r, answered) })
				if len(heard.writes) != 1 || heard.leaderReads != 0 || heard.directGets != 0 {
					t.Fatalf("the delete sent %d writes of %s, %d stream message gets and %d direct gets, want one delete and no read",
						len(heard.writes), del.key, heard.leaderReads, heard.directGets)
				}
				wantWritten(t, "the delete", heard.writes[0].Header, kind.mark, "DEL", strconv.FormatUint(answered, 10))
				if stored := r.newest(t, del.key); stored.Sequence != newer || string(stored.Data) != string(newerBody) {
					t.Fatalf("%s's newest message after the delete is %d holding %s, want the newer request at %d", del.key, stored.Sequence, stored.Data, newer)
				}
				if del.key == readKey(h.owner, h.repo, h.number, h.sha) {
					if requests, err := r.writer.ReadRequests(ctx); err != nil || len(requests) != 1 || requests[0].Revision != newer {
						t.Fatalf("the read listing after the delete answered %+v (%v), want the newer request at %d", requests, err, newer)
					}
				}
			})
		}
	}
}

// A store opened on a handle its caller gives (WithKeyValue) and a writer bound to one
// (WithWriterKeyValue) make no bucket and read nothing of a connection: over a bucket deleted under
// the handle neither makes it again, and the listener's connection-based Open refuses it. A handle
// that is not open, or that is of another bucket, is refused. A store on the processor's marked
// handle writes marked, a record through its write path at the revision each attempt read and a
// mark of that record through its compare-and-swap (casState), and still writes marked once a
// Rewatch has moved its cache watcher to a handle the watcher opened unmarked on the connection
// (bus.OpenKeyValue): the mark is the store's, not the first handle's.
func TestAStoreOnAGivenHandleMakesNoBucketAndWritesMarkedAfterARewatch(t *testing.T) {
	conn := testnats.Connect(t, testnats.URL(t))
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	logger := logging.New("test")
	makeCIBucket(t, conn)
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: "envoy_other_state", Storage: natsgo.MemoryStorage})
	other := openedHandle(t, conn, "envoy_other_state")
	for _, refused := range []struct {
		name   string
		handle bus.KeyValue
	}{
		{"a handle that is not open", bus.KeyValue{}},
		{"a handle of another bucket", other.MarkedBy(bus.IntakeProcessorMark)},
	} {
		if _, err := Open(t.Context(), nil, logger, WithKeyValue(refused.handle)); err == nil {
			t.Fatalf("Open took %s", refused.name)
		}
		if _, err := OpenWriter(nil, nil, logger, newVerifyWatch(t), WithWriterKeyValue(refused.handle)); err == nil {
			t.Fatalf("OpenWriter took %s", refused.name)
		}
	}

	gone := openedHandle(t, conn, bus.CIStateBucket).MarkedBy(bus.IntakeProcessorMark)
	if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
		t.Fatalf("delete the CI bucket: %v", err)
	}
	given, err := Open(t.Context(), nil, logger, WithKeyValue(gone))
	if err != nil {
		t.Fatalf("open a store on the handle of the deleted bucket: %v", err)
	}
	given.StopWatch()
	if _, err := OpenWriter(nil, nil, logger, newVerifyWatch(t), WithWriterKeyValue(gone)); err != nil {
		t.Fatalf("bind a writer to the handle of the deleted bucket: %v", err)
	}
	if _, err := js.StreamInfo("KV_" + bus.CIStateBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the CI bucket's stream after a store and a writer on a given handle: %v, want %v", err, natsgo.ErrStreamNotFound)
	}
	if control, err := Open(t.Context(), conn, logger); !errors.Is(err, bus.ErrBucketMissing) {
		if control != nil {
			control.StopWatch()
		}
		t.Fatalf("control: the listener's own Open returned %v, want %v", err, bus.ErrBucketMissing)
	}
	if _, err := js.StreamInfo("KV_" + bus.CIStateBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("control: the CI bucket's stream after the listener's own Open: %v, want %v", err, natsgo.ErrStreamNotFound)
	}
	makeCIBucket(t, conn)

	r := &handleRig{conn: conn, reads: js}
	store, err := Open(t.Context(), nil, logger, WithKeyValue(openedHandle(t, conn, bus.CIStateBucket).MarkedBy(bus.IntakeProcessorMark)))
	if err != nil {
		t.Fatalf("open the store on the marked handle: %v", err)
	}
	t.Cleanup(store.StopWatch)
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("cache not ready: %v", err)
	}
	h := head{"example-org", "example-repo", "63", "5e1d000000000000000000000000000000000063"}
	if err := record(store, h.check("build", 6301, "in_progress", "", "2026-12-09T10:00:00Z")); err != nil {
		t.Fatalf("record the running check: %v", err)
	}
	created := r.newest(t, h.key())
	wantWritten(t, "the record's create", created.Header, bus.IntakeProcessorMark, "", "0")

	if err := store.Rewatch(t.Context(), conn); err != nil {
		t.Fatalf("rewatch the store on its connection: %v", err)
	}
	if mark := store.watcher.KV().Mark(); mark != (bus.WriterMark{}) {
		t.Fatalf("the watcher's handle after the rewatch marks %q, want the unmarked handle the rewatch opened", mark)
	}
	if err := record(store, h.check("build", 6301, "completed", "success", "2026-12-09T10:05:00Z")); err != nil {
		t.Fatalf("record the finished check after the rewatch: %v", err)
	}
	updated := r.newest(t, h.key())
	wantWritten(t, "the record's update after the rewatch", updated.Header, bus.IntakeProcessorMark, "", strconv.FormatUint(created.Sequence, 10))
	if err := store.markOverflowed(h.key()); err != nil {
		t.Fatalf("mark the record overflowed after the rewatch: %v", err)
	}
	overflowed := r.newest(t, h.key())
	wantWritten(t, "the record's compare-and-swap after the rewatch", overflowed.Header, bus.IntakeProcessorMark, "", strconv.FormatUint(updated.Sequence, 10))
	var st State
	if err := json.Unmarshal(overflowed.Data, &st); err != nil || !st.Overflowed {
		t.Fatalf("the record after its compare-and-swap is %s (%v), want it marked overflowed", overflowed.Data, err)
	}
}
