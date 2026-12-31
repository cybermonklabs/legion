package bus

import (
	"testing"

	"github.com/nats-io/nats.go"
)

func TestHeldEntriesGivesTheDeletionOfAListedKey(t *testing.T) {
	_, kv := leaderReadBucket(t, "listed_markers")
	written, err := kv.PutWithin(t.Context(), "ONE", []byte("private"))
	if err != nil {
		t.Fatal(err)
	}
	put, err := kv.NewestFromLeader(t.Context(), "ONE")
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.DeleteWithin(t.Context(), "ONE"); err != nil {
		t.Fatal(err)
	}
	held, err := kv.HeldEntries(t.Context(), ">")
	if err != nil {
		t.Fatal(err)
	}
	if len(held.Entries) != 0 || len(held.Deleted) != 1 {
		t.Fatalf("HeldEntries = %+v, want one deletion alone", held)
	}
	marker := held.Deleted[0]
	if marker.Key() != "ONE" || marker.Operation() != nats.KeyValueDelete || marker.Revision() != written+1 {
		t.Fatalf("HeldEntries holds the deletion %+v, want ONE's at revision %d", marker, written+1)
	}
	if !marker.Created().After(put.Created()) {
		t.Errorf("the deletion was made at %v, want a time after its key's at %v", marker.Created(), put.Created())
	}
}
