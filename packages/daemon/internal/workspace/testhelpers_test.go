package workspace

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
)

// Each wait passes at once. Overshoot models a timer whose caller wakes late.
type testClock struct {
	now       time.Time
	overshoot time.Duration
	waits     []time.Duration
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 10, 13, 17, 49, 23, 0, time.UTC)}
}

func (c *testClock) Now() time.Time { return c.now }

func (c *testClock) Sleep(ctx context.Context, d time.Duration) error {
	c.advance(d + c.overshoot)
	c.waits = append(c.waits, d)
	return ctx.Err()
}

func (c *testClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
}

// writeFiles writes each file of files, by its path under dir, making its directory.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const testInstallationToken = "test-installation-token"

func isSharedCloneStep(argv []string) bool {
	return commandWith(argv, "jj", "git", "clone") || commandWith(argv, "jj", "git", "init", "--colocate")
}
