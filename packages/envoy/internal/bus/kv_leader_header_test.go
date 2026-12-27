package bus

import (
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
)

// A leader read of a writer's put answers the headers the stream stored it with: a create's
// Nats-Expected-Last-Subject-Sequence, which the stream keeps, and none on a plain put. A client's
// ReadKeyFromLeader, which opens the bucket itself, answers each key as the handle's read does.
func TestALeaderReadOfAPutAnswersTheHeadersItIsStoredWith(t *testing.T) {
	t.Parallel()
	const bucket = "leader_read_headers"
	uri, kv := leaderReadBucket(t, bucket)
	if _, err := kv.Create("created", []byte("value")); err != nil {
		t.Fatalf("create the key: %v", err)
	}
	if _, err := kv.Put("put", []byte("value")); err != nil {
		t.Fatalf("put the key: %v", err)
	}
	created, err := kv.ReadFromLeader(t.Context(), "created")
	if err != nil {
		t.Fatalf("read the created key from the leader: %v", err)
	}
	if created.Kind != LeaderPut || !slices.Equal(created.Header[nats.ExpectedLastSubjSeqHdr], []string{"0"}) {
		t.Errorf("the leader read of the created key answers %+v, want a put stored with %s 0", created, nats.ExpectedLastSubjSeqHdr)
	}
	put, err := kv.ReadFromLeader(t.Context(), "put")
	if err != nil {
		t.Fatalf("read the put key from the leader: %v", err)
	}
	if put.Kind != LeaderPut || len(put.Header[nats.ExpectedLastSubjSeqHdr]) != 0 {
		t.Errorf("the leader read of the put key answers %+v, want a put stored with no %s", put, nats.ExpectedLastSubjSeqHdr)
	}

	client := serverClient(t, uri)
	for key, want := range map[string]LeaderEntry{"created": created, "put": put, "absent": {Kind: LeaderAbsent}} {
		got, err := client.ReadKeyFromLeader(t.Context(), bucket, key)
		if err != nil {
			t.Fatalf("the client's leader read of %s: %v", key, err)
		}
		if got.Kind != want.Kind || got.Revision != want.Revision || string(got.Value) != string(want.Value) ||
			!slices.Equal(got.Header[nats.ExpectedLastSubjSeqHdr], want.Header[nats.ExpectedLastSubjSeqHdr]) {
			t.Errorf("the client's leader read of %s answers %+v, want %+v as the handle's read answers it", key, got, want)
		}
	}
	if _, err := client.ReadKeyFromLeader(t.Context(), "leader_read_no_bucket", "created"); err == nil {
		t.Error("the client's leader read of a key in a bucket that does not exist answered no error")
	}
}
