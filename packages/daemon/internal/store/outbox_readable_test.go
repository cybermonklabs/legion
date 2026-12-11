package store

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheStoresReadablePredicateIsRecords(t *testing.T) {
	t.Parallel()
	got := string(outboxReadable)
	want := record.OutboxReadableSQL()
	if got == "" || want == "" {
		t.Fatal("both readable predicates must be nonempty")
	}
	if got != want {
		t.Fatalf("store's readable predicate differs from record's: got %d bytes, want %d", len(got), len(want))
	}
}
