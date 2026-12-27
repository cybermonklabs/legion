package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const lifecycleFixtureEvent = `{"event":"turn-started"}` + "\n"

func codexLifecycleFixture(t *testing.T, script string) (io.WriteCloser, string, error) {
	t.Helper()
	dir := t.TempDir()
	entry := filepath.Join(dir, "lifecycle.sh")
	if err := os.WriteFile(entry, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	bun := filepath.Join(dir, "bun")
	if err := os.WriteFile(bun, []byte(`#!/bin/sh
[ "$1" = "--no-env-file" ] && [ "$2" = "--config=/dev/null" ] || exit 2
shift 2
exec /bin/sh "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(dir, "consumed")
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	input, err := startCodexLifecycle(ctx, nil, dir, bun, entry, seen)
	if input != nil {
		t.Cleanup(func() { _ = input.Close() })
	}
	return input, seen, err
}

func TestCodexLifecycleRefusesStartupWithoutReadiness(t *testing.T) {
	input, _, err := codexLifecycleFixture(t, "exit 0\n")
	if input != nil || !errors.Is(err, io.EOF) {
		t.Fatalf("lifecycle startup = %v, %v, want EOF after a clean exit before readiness", input, err)
	}
}

func TestCodexLifecycleRequiresAckForOneConsumedEvent(t *testing.T) {
	input, seen, err := codexLifecycleFixture(t, `printf 'ready\n'
IFS= read -r event || exit 1
printf '%s\n' "$event" > "$2"
while IFS= read -r event; do :; done
`)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := io.WriteString(input, lifecycleFixtureEvent); n != len(lifecycleFixtureEvent) || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("unacknowledged lifecycle event wrote %d bytes and returned %v, want a receipt deadline", n, err)
	}
	if got, err := os.ReadFile(seen); string(got) != lifecycleFixtureEvent || err != nil {
		t.Fatalf("the child consumed %q, %v, want the event before it missed the receipt deadline", got, err)
	}
}

func TestCodexLifecycleAcceptsAckAndObservesExit(t *testing.T) {
	input, seen, err := codexLifecycleFixture(t, `printf 'ready\n'
IFS= read -r event || exit 1
printf '%s\n' "$event" > "$2"
printf 'handled\n'
`)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := io.WriteString(input, lifecycleFixtureEvent); n != len(lifecycleFixtureEvent) || err != nil {
		t.Fatalf("acknowledged lifecycle event wrote %d bytes and returned %v", n, err)
	}
	if got, err := os.ReadFile(seen); string(got) != lifecycleFixtureEvent || err != nil {
		t.Fatalf("the child consumed %q, %v, want the event before it sent its receipt", got, err)
	}
	process, ok := input.(interface{ Done() <-chan struct{} })
	if !ok {
		t.Fatal("the lifecycle input cannot report process exit")
	}
	select {
	case <-process.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the recording lifecycle fixture failed to exit")
	}
}
