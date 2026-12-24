package bus

import (
	"testing"

	"github.com/nats-io/nats.go"
)

// A leader read of a writer's put answers the headers the stream stored it with: a create's
// Nats-Expected-Last-Subject-Sequence, which the stream keeps, and none on a plain put.
func TestALeaderReadOfAPutAnswersTheHeadersItIsStoredWith(t *testing.T) {
	t.Parallel()
	_, kv := leaderReadBucket(t, "leader_read_headers")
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
	if created.Kind != LeaderPut || created.Header.Get(nats.ExpectedLastSubjSeqHdr) != "0" {
		t.Errorf("the leader read of the created key answers %+v, want a put stored with %s 0", created, nats.ExpectedLastSubjSeqHdr)
	}
	put, err := kv.ReadFromLeader(t.Context(), "put")
	if err != nil {
		t.Fatalf("read the put key from the leader: %v", err)
	}
	if put.Kind != LeaderPut || put.Header.Get(nats.ExpectedLastSubjSeqHdr) != "" {
		t.Errorf("the leader read of the put key answers %+v, want a put stored with no %s", put, nats.ExpectedLastSubjSeqHdr)
	}
}
