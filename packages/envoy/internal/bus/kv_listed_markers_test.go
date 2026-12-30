package bus

import (
	"testing"

	"github.com/nats-io/nats.go"
)

func TestListedEntriesKeepsTheDeleteRevisionReadByTheList(t *testing.T) {
	_, kv := leaderReadBucket(t, "listed_markers")
	written, err := kv.PutWithin(t.Context(), "ONE", []byte("private"))
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.DeleteWithin(t.Context(), "ONE"); err != nil {
		t.Fatal(err)
	}
	_, entries, err := kv.ListedEntries(t.Context(), ">")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Key() != "ONE" || entries[0].Operation() != nats.KeyValueDelete || entries[0].Revision() != written+1 {
		t.Fatalf("listed entries = %v, want ONE's delete marker at revision %d", entries, written+1)
	}
}
