package record

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestExportOutboxReadableSQL emits the generated store copy as a farm artifact. The store test
// compares it with OutboxReadableSQL; regenerate the copy after the vocabulary changes.
func TestExportOutboxReadableSQL(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	if dir == "" {
		dir = t.TempDir()
	}
	sql := OutboxReadableSQL()
	if sql == "" {
		t.Fatal("no readable-row predicate")
	}
	file := filepath.Join(dir, "outbox_readable.go")
	content := fmt.Sprintf("// Code generated from record.OutboxReadableSQL; DO NOT EDIT.\n\npackage store\n\nconst outboxReadable = %q\n", sql)
	if err := os.WriteFile(file, []byte(content), 0644); err != nil {
		t.Fatalf("write the store predicate: %v", err)
	}
	t.Logf("wrote %d bytes to %s", len(content), file)
}
