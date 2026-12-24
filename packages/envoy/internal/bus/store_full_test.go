package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// provisionedOnSharedServer applies the table to the test's own account of the package's shared
// server (testnats.URL) through the provisioning step's fixture (testnats.Provisioned), at one copy,
// with changes, and returns the account's URL. Every byte limit is capped at testStreamMaxBytes:
// the shared server's file store is 75% of its disk's free space, which a small disk gives less of
// than the table's limits sum to, and the server refuses a store whose limit it cannot reserve. A
// row's own limit set in changes wins over the cap.
func provisionedOnSharedServer(t *testing.T, changes ...testnats.ProvisionOption) string {
	t.Helper()
	uri := testnats.URL(t)
	testnats.Provisioned(t, uri, append([]testnats.ProvisionOption{testnats.WithMaxBytesCap(testStreamMaxBytes)}, changes...)...)
	return uri
}

// provisionedClient connects a client that owns no store to uri, a server the provisioning step
// provisioned, as a program whose stores that step makes connects (Connect), closed when the test
// ends.
func provisionedClient(t *testing.T, uri string) *Client {
	t.Helper()
	client, err := Connect([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect to the provisioned server: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	return client
}

// requireStoreFull fails the test unless err, the answer to what, is the kind of ErrStoreFull whose
// text names store, matching nats-server's own refusal with description, and is no ErrRefused, and
// unless FullStoreName names the store's stream: Stream for "stream "+Stream, KV_<bucket> for
// "bucket <bucket>", the name every count of a full store's refusals labels it with.
func requireStoreFull(t *testing.T, what string, err error, store, description string) {
	t.Helper()
	var apiErr *nats.APIError
	if !errors.Is(err, ErrStoreFull) || errors.Is(err, ErrRefused) || !errors.As(err, &apiErr) ||
		apiErr.ErrorCode != jsStreamStoreFailed || apiErr.Description != description || !strings.Contains(err.Error(), store+" is full") {
		t.Fatalf("%s = %v, want ErrStoreFull naming %s and matching the server's error %d %q, and no ErrRefused", what, err, store, jsStreamStoreFailed, description)
	}
	want := strings.TrimPrefix(store, "stream ")
	if bucket, ok := strings.CutPrefix(store, "bucket "); ok {
		want = "KV_" + bucket
	}
	if name, full := FullStoreName(err); !full || name != want {
		t.Fatalf("FullStoreName(%s) = %q, %t, want %q, true", what, name, full, want)
	}
	if _, full := FullStoreName(apiErr); full {
		t.Fatalf("FullStoreName names a store for the server's bare refusal %v, which no bus call named full", apiErr)
	}
}

// A bucket the provisioning step made with a small byte limit takes puts until it holds that limit,
// and then refuses each write that would add a message, a put, a create, and a delete or a purge of
// a key it holds no record of, with ErrStoreFull naming the bucket, which is no ErrStreamFull and
// no ErrRefused. It stores nothing of them, and every key it took reads back. The fill puts values
// of one byte, so the room left is smaller than any marker: a delete or purge marker of a key the
// bucket holds is stored in that key's place when the record it replaces is no smaller
// (nats-server's DiscardNew), so a key never written is the one each refused marker names.
func TestABucketAtItsByteLimitRefusesAPutAndADeleteAsAFullStore(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	stream := "KV_" + InterestBucket
	client := provisionedClient(t, provisionedOnSharedServer(t, testnats.WithRowMaxBytes(stream, limit)))
	kv, err := OpenKeyValue(t.Context(), client.Conn, client.JS(), InterestBucket)
	if err != nil {
		t.Fatalf("open the provisioned bucket %s: %v", InterestBucket, err)
	}
	key := func(i int) string { return fmt.Sprintf("k%04d", i) }
	value := func(i int) []byte { return []byte{byte('a' + i%26)} }
	const most = 1 << 10
	stored := 0
	var full error
	for ; stored < most; stored++ {
		if _, full = kv.Put(key(stored), value(stored)); full != nil {
			break
		}
	}
	if stored == 0 || stored == most {
		t.Fatalf("%d of %d puts stored within %d bytes, want the bucket to fill part way", stored, most, limit)
	}
	requireStoreFull(t, fmt.Sprintf("put %d into the full bucket", stored), full, "bucket "+InterestBucket, maxBytesExceeded)
	if errors.Is(full, ErrStreamFull) {
		t.Fatalf("the full bucket's refusal %v names the notification stream full", full)
	}
	t.Logf("put into the full bucket: %v", full)
	before, err := client.JS().StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	if before.State.Msgs != uint64(stored) {
		t.Fatalf("the bucket's stream holds %d messages, want the %d puts it took", before.State.Msgs, stored)
	}

	const unwritten = "never-written"
	_, putErr := kv.Put(key(stored+1), value(stored+1))
	_, createErr := kv.Create(key(stored+2), value(stored+2))
	for _, write := range []struct {
		name string
		err  error
	}{
		{"a second put of a new key", putErr},
		{"a create of a new key", createErr},
		{"a delete of a key the bucket holds no record of", kv.Delete(unwritten)},
		{"a purge of a key the bucket holds no record of", kv.Purge(unwritten)},
	} {
		requireStoreFull(t, write.name, write.err, "bucket "+InterestBucket, maxBytesExceeded)
	}
	after, err := client.JS().StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the bucket's stream again: %v", err)
	}
	if after.State.Msgs != before.State.Msgs || after.State.LastSeq != before.State.LastSeq || after.State.Bytes != before.State.Bytes {
		t.Fatalf("the bucket's stream after the refusals = %+v, want the state before them, %+v", after.State, before.State)
	}
	for i := range stored {
		entry, err := kv.Get(key(i))
		if err != nil {
			t.Fatalf("read key %s back: %v", key(i), err)
		}
		if !bytes.Equal(entry.Value(), value(i)) {
			t.Fatalf("key %s reads %q, want %q", key(i), entry.Value(), value(i))
		}
	}
}

// A notification stream the provisioning step made with a small message limit, discard new and a
// byte limit far above the fill takes publishes up to that count, and then refuses one more with
// ErrStoreFull, as the ErrStreamFull it is, matching the server's "maximum messages exceeded" and
// no ErrRefused, and keeps every message it stored: the same count and last sequence, and each
// message's subject and contents (single server).
func TestAStreamAtItsCountLimitRefusesAPublishAndKeepsEveryMessage(t *testing.T) {
	t.Parallel()
	const count = 4
	client := provisionedClient(t, provisionedOnSharedServer(t, testnats.WithRowMaxMsgs(Stream, count)))
	js := client.JS()
	envelope := func(i int) contracts.Envelope {
		return contracts.Envelope{
			EventID:        fmt.Sprintf("event-%d", i),
			Source:         "test",
			Topic:          fmt.Sprintf("notifications.agent.s%d", i),
			DedupeKey:      fmt.Sprintf("count.%d", i),
			PayloadSummary: "counted",
		}
	}
	for i := range count {
		if err := client.Publish(envelope(i)); err != nil {
			t.Fatalf("publish %d of the %d the stream takes: %v", i+1, count, err)
		}
	}
	before, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if before.Config.MaxMsgs != count || before.Config.Discard != nats.DiscardNew || before.State.Msgs != count {
		t.Fatalf("the provisioned stream holds %d messages under a message limit of %d, discard %v; want %d under %d, discard new",
			before.State.Msgs, before.Config.MaxMsgs, before.Config.Discard, count, count)
	}
	if limit := before.Config.MaxBytes; limit > 0 && before.State.Bytes*16 > uint64(limit) {
		t.Fatalf("the stream holds %d bytes of its byte limit of %d, want the limit far above the fill", before.State.Bytes, limit)
	}

	full := client.Publish(envelope(count))
	requireStoreFull(t, "a publish past the stream's message limit", full, "stream "+Stream, maxMsgsExceeded)
	if !errors.Is(full, ErrStreamFull) {
		t.Fatalf("a publish past the stream's message limit = %v, want ErrStreamFull", full)
	}
	t.Logf("publish past the stream's message limit: %v", full)
	after, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream again: %v", err)
	}
	if after.State.Msgs != before.State.Msgs || after.State.LastSeq != before.State.LastSeq || after.State.Bytes != before.State.Bytes {
		t.Fatalf("stream state after the refusal = %+v, want the state before it, %+v", after.State, before.State)
	}
	for i := range count {
		want, err := json.Marshal(envelope(i))
		if err != nil {
			t.Fatal(err)
		}
		msg, err := js.GetMsg(Stream, uint64(i+1))
		if err != nil {
			t.Fatalf("read stored message %d: %v", i+1, err)
		}
		if msg.Subject != envelope(i).Topic || !bytes.Equal(msg.Data, want) {
			t.Fatalf("stored message %d = %s %s, want %s %s", i+1, msg.Subject, msg.Data, envelope(i).Topic, want)
		}
	}
}
