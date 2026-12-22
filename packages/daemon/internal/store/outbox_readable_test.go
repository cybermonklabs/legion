package store

import (
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

var updateReadable = flag.Bool("update", false, "write outbox_readable.go from record.OutboxReadableSQL")

func TestTheStoresReadablePredicateIsRecords(t *testing.T) {
	t.Parallel()
	want := record.OutboxReadableSQL()
	if want == "" {
		t.Fatal("record's readable predicate is empty")
	}
	if *updateReadable {
		source := fmt.Sprintf("// Code generated from record.OutboxReadableSQL; DO NOT EDIT.\n\npackage store\n\nconst outboxReadable = %q\n", want)
		if err := os.WriteFile("outbox_readable.go", []byte(source), 0o644); err != nil {
			t.Fatalf("write the store's copy: %v", err)
		}
		t.Logf("wrote outbox_readable.go, %d bytes of predicate", len(want))
		return
	}
	if outboxReadable != want {
		at := 0
		for at < min(len(outboxReadable), len(want)) && outboxReadable[at] == want[at] {
			at++
		}
		t.Fatalf("store's readable predicate differs from record's at byte %d of %d (record's has %d): got %q, want %q; regenerate it with go test ./internal/store -run '^TestTheStoresReadablePredicateIsRecords$' -update",
			at, len(outboxReadable), len(want), outboxReadable[at:min(at+40, len(outboxReadable))], want[at:min(at+40, len(want))])
	}
}
