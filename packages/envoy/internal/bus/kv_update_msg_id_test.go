package bus

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// An update under a Nats-Msg-Id is the compare-and-swap Update is, and its id is stored with its
// message: a read of the key from the stream's leader answers the id beside the revision and the
// value of that one message (LeaderEntry.MsgID). The id marks that write alone. An update the
// bucket refuses at a revision that is no longer the key's stores nothing, with an id or without
// one, so the read still answers the id of the write standing there; and a later Update stores the
// very same value under no id, so the read then answers none, though the value is byte for byte
// the one the marked write stored. At revision 0 the update lands only on a key with no entry at
// all, and a key Update refuses before anything is sent, and an update given no id, are refused so
// too.
func TestAnUpdateUnderAMsgIDIsReadFromTheLeaderUntilAnotherWriteReplacesIt(t *testing.T) {
	t.Parallel()
	const (
		bucket = "kv_update_msg_id"
		key    = "ses_marked"
	)
	_, kv := leaderReadBucket(t, bucket)
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	value := []byte(`{"session_id":"ses_marked","topics":["notifications.team.kept"]}`)
	newest := func(after string) LeaderEntry {
		t.Helper()
		leader, err := kv.ReadFromLeader(ctx, key)
		if err != nil {
			t.Fatalf("read %s from the leader after %s: %v", key, after, err)
		}
		return leader
	}

	created, err := kv.UpdateWithMsgID(key, []byte("seed"), 0, "write-seed")
	if err != nil {
		t.Fatalf("update %s at revision 0, where it holds no entry, under write-seed: %v", key, err)
	}
	if got := newest("the update at revision 0"); got.Kind != LeaderPut || got.Revision != created || got.MsgID != "write-seed" {
		t.Fatalf("after the update at revision 0 the leader holds %+v, want a put at revision %d under write-seed", got, created)
	}
	if _, err := kv.UpdateWithMsgID(key, []byte("seed"), 0, "write-again"); !IsCASConflict(err) || !errors.Is(err, nats.ErrKeyExists) {
		t.Fatalf("a second update of %s at revision 0 answered %v, want the wrong-last-sequence refusal Update answers there", key, err)
	}

	marked, err := kv.UpdateWithMsgID(key, value, created, "write-a")
	if err != nil {
		t.Fatalf("update %s at revision %d under write-a: %v", key, created, err)
	}
	if got := newest("write-a"); got.Kind != LeaderPut || got.Revision != marked || got.MsgID != "write-a" || string(got.Value) != string(value) {
		t.Fatalf("after write-a the leader holds %+v, want a put of %s at revision %d under write-a", got, value, marked)
	}

	_, markedErr := kv.UpdateWithMsgID(key, value, created, "write-b")
	_, plainErr := kv.Update(key, value, created)
	for what, err := range map[string]error{"under write-b": markedErr, "with no id": plainErr} {
		if !IsCASConflict(err) || !errors.Is(err, nats.ErrKeyExists) || !errors.Is(err, nats.ErrKeyRevisionMismatch) {
			t.Errorf("an update %s at the stale revision %d answered %v, want a conflict matching nats.ErrKeyExists and nats.ErrKeyRevisionMismatch", what, created, err)
		}
	}
	if got := newest("the refused updates"); got.Revision != marked || got.MsgID != "write-a" {
		t.Fatalf("after two refused updates the leader holds %+v, want write-a's put at revision %d, still under write-a", got, marked)
	}

	plain, err := kv.Update(key, value, marked)
	if err != nil {
		t.Fatalf("update %s at revision %d with no id: %v", key, marked, err)
	}
	if got := newest("the update with no id"); got.Kind != LeaderPut || got.Revision != plain || got.MsgID != "" || string(got.Value) != string(value) {
		t.Fatalf("after an update with no id the leader holds %+v, want a put of the same %s at revision %d under no id", got, value, plain)
	}

	_, markedErr = kv.UpdateWithMsgID("ses:bad", value, 0, "write-bad")
	_, plainErr = kv.Update("ses:bad", value, 0)
	if !errors.Is(markedErr, ErrInvalidKey) || plainErr == nil || markedErr.Error() != plainErr.Error() {
		t.Errorf("an update under an id of a key outside nats.go's alphabet answered %v, want an ErrInvalidKey worded as Update's %v", markedErr, plainErr)
	}
	if _, err := kv.UpdateWithMsgID(key, []byte("unnamed"), plain, ""); !errors.Is(err, ErrRefused) {
		t.Errorf("an update given no id answered %v, want an ErrRefused before anything is sent", err)
	}
	if got := newest("the refusals"); got.Revision != plain || string(got.Value) != string(value) {
		t.Errorf("after the refusals the leader holds %+v, want the put at revision %d they found", got, plain)
	}
}
