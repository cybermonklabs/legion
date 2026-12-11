package store

import (
	"io"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestAuditTeeSurvivesDiscardedPoolLogger(t *testing.T) {
	// Not parallel: this diagnostic control replaces stderr for its process.
	// Simulate fixtureenv.MustGuard clearing LEGION_ after package initialization.
	t.Setenv("LEGION_S0_AUDIT_TEE", "")
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = writer
	t.Cleanup(func() { os.Stderr = old; _ = writer.Close(); _ = reader.Close() })
	pool := &Pool{wroteNothing: refusalSites{seen: map[[refusalDepth]uintptr]struct{}{}}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	var stack [refusalDepth]uintptr
	runtime.Callers(0, stack[:])
	pool.logWroteNothing(&stack)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "AUDIT_TEE_WARN") || !strings.Contains(string(out), "TestAuditTeeSurvivesDiscardedPoolLogger") {
		t.Fatalf("audit stderr = %q; want the warning and caller", out)
	}
}
