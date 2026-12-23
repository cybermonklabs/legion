//go:build natslive

// The named key-value writes of kv_keys.go, made by a Client on its connection against the
// in-process nats-server v2.15.1 packages/envoy/go.mod links. The catch-up service makes them on
// envoy_context_records, and Verification checks of that service rely on them, so the file sits
// behind the natslive tag, as subject_messages_live_test.go does.

package bus

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keyBucket creates the stream of a bucket named bucket of one version for each key, as nats.go's
// CreateKeyValue makes it, in the test's own account, and answers a client of that account and a
// JetStream handle on a connection of the test's own.
func keyBucket(t *testing.T, bucket string) (*Client, jetstream.JetStream) {
	t.Helper()
	return streamOn(t, testnats.URL(t), jetstream.StreamConfig{
		Name: "KV_" + bucket, Subjects: []string{"$KV." + bucket + ".>"}, MaxMsgsPerSubject: 1,
		Storage: jetstream.MemoryStorage, AllowDirect: true, AllowRollup: true, DenyDelete: true, AllowMsgTTL: true,
	})
}

// UpdateKey stores a value only at the key's own last revision, 0 while the key holds no message:
// a write at 0 over a stored value, and one at a revision a later write replaced, are each
// ErrWrongLastSequence and store nothing; a write at a delete marker's revision stores over it. No
// write carries a Nats-Msg-Id, and a key outside nats.go's alphabet is refused before anything is
// sent.
func TestUpdateKeyStoresOnlyAtTheKeysOwnLastRevision(t *testing.T) {
	t.Parallel()
	const bucket = "keys_update"
	client, js := keyBucket(t, bucket)
	ctx := testwait.Context(t)

	first, err := client.UpdateKey(ctx, bucket, "h.a", []byte("first"), 0)
	if err != nil {
		t.Fatalf("the write at 0 of a key that holds nothing: %v", err)
	}
	if _, err := client.UpdateKey(ctx, bucket, "h.b", []byte("sibling"), 0); err != nil {
		t.Fatalf("a sibling key's write at 0: %v", err)
	}
	second, err := client.UpdateKey(ctx, bucket, "h.a", []byte("second"), first)
	if err != nil {
		t.Fatalf("the write at the key's revision %d, behind a sibling's write: %v", first, err)
	}
	for _, stale := range []uint64{0, first} {
		if _, err := client.UpdateKey(ctx, bucket, "h.a", []byte("stale"), stale); !errors.Is(err, ErrWrongLastSequence) {
			t.Fatalf("the write at the stale revision %d = %v, want ErrWrongLastSequence", stale, err)
		}
	}
	held, err := client.LastBySubject(ctx, "KV_"+bucket, "$KV."+bucket+".h.a")
	if err != nil || held.Sequence != second || string(held.Data) != "second" {
		t.Fatalf("the key holds %+v, %v; want \"second\" at %d: a refused write stores nothing", held, err, second)
	}
	if ids, ok := held.Header[jetstream.MsgIDHeader]; ok {
		t.Errorf("the stored value carries %s %q, want none", jetstream.MsgIDHeader, ids)
	}

	marker := storeMessage(t, js, "$KV."+bucket+".h.a", map[string][]string{"KV-Operation": {"DEL"}}, "")
	if _, err := client.UpdateKey(ctx, bucket, "h.a", []byte("over 0"), 0); !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the write at 0 over a delete marker = %v, want ErrWrongLastSequence", err)
	}
	if _, err := client.UpdateKey(ctx, bucket, "h.a", []byte("over the marker"), marker); err != nil {
		t.Fatalf("the write at the delete marker's revision %d: %v", marker, err)
	}

	writes := watchSubject(t, client.Connection(), "$KV."+bucket+".>")
	if _, err := client.UpdateKey(ctx, bucket, "ses:bad", []byte("value"), 0); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("the write of the key ses:bad = %v, want ErrInvalidKey", err)
	}
	if sent := heldBefore(t, client.Connection(), writes); len(sent) != 0 {
		t.Errorf("the refused write sent %d messages, want none", len(sent))
	}
}

// UpdateKeyAck answers the stream's whole acknowledgement: a write the stream stores comes back with
// its revision and not Duplicate, and one that a test's answer in the stream's place
// (AnswerStoresForTest) flags Duplicate comes back to the caller flagged so. The answer sees the
// store's stream, subject and expected revision, and once it is put back the stream answers again.
func TestUpdateKeyAckAnswersTheStreamsWholeAcknowledgement(t *testing.T) {
	t.Parallel()
	const bucket = "keys_update_ack"
	client, _ := keyBucket(t, bucket)
	ctx := testwait.Context(t)
	first, err := client.UpdateKeyAck(ctx, bucket, "s.a", []byte("first"), 0)
	if err != nil || first.Sequence == 0 || first.Duplicate {
		t.Fatalf("the write at 0 = %+v, %v; want a stored revision, not Duplicate", first, err)
	}
	var seen []StoredWrite
	restore := client.AnswerStoresForTest(func(write StoredWrite, stream func() (StoredAck, error)) (StoredAck, error) {
		seen = append(seen, write)
		ack, err := stream()
		ack.Duplicate = true
		return ack, err
	})
	flagged, err := client.UpdateKeyAck(ctx, bucket, "s.a", []byte("first"), first.Sequence)
	restore()
	if err != nil || !flagged.Duplicate || flagged.Sequence <= first.Sequence {
		t.Fatalf("the write the answer flags = %+v, %v; want Duplicate at a revision past %d", flagged, err, first.Sequence)
	}
	if len(seen) != 1 || seen[0].Stream != "KV_"+bucket || seen[0].Subject != "$KV."+bucket+".s.a" ||
		!slices.Equal(seen[0].Header[jetstream.ExpectedLastSubjSeqHeader], []string{strconv.FormatUint(first.Sequence, 10)}) {
		t.Errorf("the answer saw %+v, want one store on $KV.%s.s.a of KV_%s expecting %d", seen, bucket, bucket, first.Sequence)
	}
	after, err := client.UpdateKeyAck(ctx, bucket, "s.a", []byte("third"), flagged.Sequence)
	if err != nil || after.Duplicate || after.Sequence <= flagged.Sequence {
		t.Fatalf("the write once the answer is put back = %+v, %v; want a stored revision past %d, not Duplicate", after, err, flagged.Sequence)
	}
}

// PutKey stores a value whatever the key holds, with no Nats-Msg-Id, at a revision past the one
// before.
func TestPutKeyStoresWhateverTheKeyHolds(t *testing.T) {
	t.Parallel()
	const bucket = "keys_put"
	client, _ := keyBucket(t, bucket)
	ctx := testwait.Context(t)
	first, err := client.PutKey(ctx, bucket, "h.sync", []byte("first"))
	if err != nil {
		t.Fatalf("the first put: %v", err)
	}
	second, err := client.PutKey(ctx, bucket, "h.sync", []byte("second"))
	if err != nil || second <= first {
		t.Fatalf("the second put = %d, %v; want a revision past %d", second, err, first)
	}
	held, err := client.LastBySubject(ctx, "KV_"+bucket, "$KV."+bucket+".h.sync")
	if err != nil || held.Sequence != second || string(held.Data) != "second" {
		t.Fatalf("the key holds %+v, %v; want \"second\" at %d", held, err, second)
	}
	if ids, ok := held.Header[jetstream.MsgIDHeader]; ok {
		t.Errorf("the stored value carries %s %q, want none", jetstream.MsgIDHeader, ids)
	}
}

// PutKeyIfSubjectAt stores a value under its key only while another subject of the bucket's
// stream, the head its key's context lives under, holds the sequence it names: writes of other keys
// leave it able to store, over its key's own value too; a write of the named subject refuses it
// with ErrWrongLastSequence, and it stores nothing; and a store at 0 sends nothing, since a head that
// holds nothing takes no store under it. Each stored value carries both expectations and no
// Nats-Msg-Id.
func TestPutKeyIfSubjectAtIsRefusedOnlyByAWriteOfItsSubject(t *testing.T) {
	t.Parallel()
	const bucket = "keys_subject_fence"
	client, _ := keyBucket(t, bucket)
	ctx := testwait.Context(t)
	stream, head, text := "KV_"+bucket, "$KV."+bucket+".h.a", "$KV."+bucket+".c.topic.t"
	at, err := client.UpdateKey(ctx, bucket, "h.a", []byte("head"), 0)
	if err != nil {
		t.Fatalf("the head's creation: %v", err)
	}
	for _, other := range []string{"h.b", "c.topic.u"} {
		if _, err := client.UpdateKey(ctx, bucket, other, []byte("another key"), 0); err != nil {
			t.Fatalf("the write of %s: %v", other, err)
		}
	}
	stored, err := client.PutKeyIfSubjectAt(ctx, bucket, "c.topic.t", []byte("text"), head, at)
	if err != nil {
		t.Fatalf("the store under the head at %d after writes of other keys: %v", at, err)
	}
	again, err := client.PutKeyIfSubjectAt(ctx, bucket, "c.topic.t", []byte("text again"), head, at)
	if err != nil || again <= stored {
		t.Fatalf("the store again over the key's own value = %d, %v; want a revision past %d", again, err, stored)
	}
	held, err := client.LastBySubject(ctx, stream, text)
	if err != nil || held.Sequence != again || string(held.Data) != "text again" {
		t.Fatalf("the key holds %+v, %v; want \"text again\" at %d", held, err, again)
	}
	if got := held.Header[jetstream.ExpectedLastSubjSeqHeader]; len(got) != 1 || got[0] != strconv.FormatUint(at, 10) {
		t.Errorf("the stored value carries %s %q, want %d", jetstream.ExpectedLastSubjSeqHeader, got, at)
	}
	if got := held.Header[jetstream.ExpectedLastSubjSeqSubjHeader]; len(got) != 1 || got[0] != head {
		t.Errorf("the stored value carries %s %q, want %s", jetstream.ExpectedLastSubjSeqSubjHeader, got, head)
	}
	if ids, ok := held.Header[jetstream.MsgIDHeader]; ok {
		t.Errorf("the stored value carries %s %q, want none", jetstream.MsgIDHeader, ids)
	}

	if _, err := client.UpdateKey(ctx, bucket, "h.a", []byte("moved"), at); err != nil {
		t.Fatalf("the head's rewrite: %v", err)
	}
	if _, err := client.PutKeyIfSubjectAt(ctx, bucket, "c.topic.t", []byte("stale"), head, at); !errors.Is(err, ErrWrongLastSequence) || errors.Is(err, ErrSubjectInFlight) {
		t.Fatalf("the store under the head's earlier revision %d = %v, want ErrWrongLastSequence", at, err)
	}
	if held, err := client.LastBySubject(ctx, stream, text); err != nil || held.Sequence != again {
		t.Fatalf("the key holds %+v, %v; want its value at %d: a refused store stores nothing", held, err, again)
	}

	writes := watchSubject(t, client.Connection(), "$KV."+bucket+".>")
	if _, err := client.PutKeyIfSubjectAt(ctx, bucket, "c.topic.t", []byte("at 0"), head, 0); !errors.Is(err, ErrZeroRevision) {
		t.Fatalf("the store under a head at 0 = %v, want ErrZeroRevision", err)
	}
	if sent := heldBefore(t, client.Connection(), writes); len(sent) != 0 {
		t.Errorf("the store under a head at 0 sent %d messages, want none", len(sent))
	}
}

// A bucket's stream at its byte limit refuses a PutKey, an UpdateKey and a conditional write on a
// key's subject, each as ErrBucketFull beside ErrStreamRefused, and stores none of them; the same
// limit of ENVOY_NOTIFICATIONS is still ErrStreamFull alone.
func TestAKeyWriteToAFullBucketIsErrBucketFull(t *testing.T) {
	t.Parallel()
	const bucket = "keys_full"
	stream := "KV_" + bucket
	client, js := streamOn(t, testnats.URL(t), jetstream.StreamConfig{
		Name: stream, Subjects: []string{"$KV." + bucket + ".>"}, MaxMsgsPerSubject: 1, MaxBytes: 16 << 10, Discard: jetstream.DiscardNew,
		Storage: jetstream.MemoryStorage, AllowDirect: true, AllowRollup: true, DenyDelete: true, AllowMsgTTL: true,
	})
	ctx := testwait.Context(t)
	revision, err := client.PutKey(ctx, bucket, "h.a", []byte("before the fill"))
	if err != nil {
		t.Fatalf("the put before the fill: %v", err)
	}
	legacy, err := js.Conn().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.FillStream(t, legacy, stream, "$KV."+bucket+".fill")
	last := func() uint64 {
		t.Helper()
		status, err := client.StreamStatus(ctx, stream, "")
		if err != nil {
			t.Fatalf("read %s's last sequence: %v", stream, err)
		}
		return status.LastSequence
	}
	filled := last()
	for _, write := range []struct {
		what string
		send func() error
	}{
		{"a PutKey", func() error {
			_, err := client.PutKey(ctx, bucket, "h.b", []byte("after the fill"))
			return err
		}},
		{"an UpdateKey", func() error {
			_, err := client.UpdateKey(ctx, bucket, "h.a", []byte("after the fill"), revision)
			return err
		}},
		{"a conditional write on the key's subject", func() error {
			_, err := client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: "$KV." + bucket + ".h.a", Data: []byte("after the fill")}, "", revision)
			return err
		}},
	} {
		err := write.send()
		if !errors.Is(err, ErrBucketFull) || !errors.Is(err, ErrStreamRefused) || errors.Is(err, ErrStreamFull) || errors.Is(err, ErrUnacknowledged) {
			t.Errorf("%s to the full bucket = %v, want ErrBucketFull beside ErrStreamRefused", write.what, err)
		}
	}
	if got := last(); got != filled {
		t.Errorf("the refused writes moved %s's last sequence from %d to %d", stream, filled, got)
	}

	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: Stream, Subjects: []string{"notifications.>"}, Storage: jetstream.MemoryStorage, MaxBytes: 16 << 10, Discard: jetstream.DiscardNew}); err != nil {
		t.Fatalf("create %s: %v", Stream, err)
	}
	testnats.FillStream(t, legacy, Stream, "notifications.github.fill")
	_, err = client.PublishIfLastSubjectSequence(ctx, Stream, SubjectWrite{Subject: "notifications.agent.ses_a", Data: []byte("at the byte limit")}, "", 0)
	if !errors.Is(err, ErrStreamFull) || errors.Is(err, ErrBucketFull) || errors.Is(err, ErrStreamRefused) {
		t.Errorf("the write into the full %s = %v, want ErrStreamFull alone", Stream, err)
	}
}

// PutKeyIfSubjectEmpty stores a key, whatever the key holds, only while the subject it names holds
// no message: one publish carrying Nats-Expected-Last-Subject-Sequence 0 and that subject, with no
// Nats-Msg-Id. A write of another subject refuses nothing; any message on the named subject, a value
// or a delete marker, refuses it with ErrWrongLastSequence and it stores nothing.
func TestPutKeyIfSubjectEmptyStoresOnlyWhileTheSubjectHoldsNothing(t *testing.T) {
	t.Parallel()
	const bucket = "keys_subject_empty"
	client, js := keyBucket(t, bucket)
	ctx := testwait.Context(t)
	stream, head, fence := "KV_"+bucket, "$KV."+bucket+".h.a", "$KV."+bucket+".r.a"
	if _, err := client.UpdateKey(ctx, bucket, "h.b", []byte("another head"), 0); err != nil {
		t.Fatalf("the write of h.b: %v", err)
	}
	stored, err := client.PutKeyIfSubjectEmpty(ctx, bucket, "r.a", nil, head)
	if err != nil {
		t.Fatalf("the store while %s holds nothing: %v", head, err)
	}
	again, err := client.PutKeyIfSubjectEmpty(ctx, bucket, "r.a", nil, head)
	if err != nil || again <= stored {
		t.Fatalf("the store again over the key's own value = %d, %v; want a revision past %d", again, err, stored)
	}
	held, err := client.LastBySubject(ctx, stream, fence)
	if err != nil || held.Sequence != again || len(held.Data) != 0 {
		t.Fatalf("the key holds %+v, %v; want an empty value at %d", held, err, again)
	}
	if got := held.Header[jetstream.ExpectedLastSubjSeqHeader]; len(got) != 1 || got[0] != "0" {
		t.Errorf("the stored value carries %s %q, want 0", jetstream.ExpectedLastSubjSeqHeader, got)
	}
	if got := held.Header[jetstream.ExpectedLastSubjSeqSubjHeader]; len(got) != 1 || got[0] != head {
		t.Errorf("the stored value carries %s %q, want %s", jetstream.ExpectedLastSubjSeqSubjHeader, got, head)
	}
	if ids, ok := held.Header[jetstream.MsgIDHeader]; ok {
		t.Errorf("the stored value carries %s %q, want none", jetstream.MsgIDHeader, ids)
	}

	if _, err := client.UpdateKey(ctx, bucket, "h.a", []byte("head"), 0); err != nil {
		t.Fatalf("the head's creation: %v", err)
	}
	if _, err := client.PutKeyIfSubjectEmpty(ctx, bucket, "r.a", nil, head); !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the store while %s holds a value = %v, want ErrWrongLastSequence", head, err)
	}
	storeMessage(t, js, head, map[string][]string{"KV-Operation": {"DEL"}}, "")
	if _, err := client.PutKeyIfSubjectEmpty(ctx, bucket, "r.a", nil, head); !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the store while %s holds a delete marker = %v, want ErrWrongLastSequence", head, err)
	}
	if held, err := client.LastBySubject(ctx, stream, fence); err != nil || held.Sequence != again {
		t.Fatalf("the key holds %+v, %v; want its value at %d: a refused store stores nothing", held, err, again)
	}
}
