package claudeacp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// standIn is a Claude Code that writes what Claude Code writes: a transcript under the ID it was
// given, and a refusal where that ID already has one. It writes no model call, as the real
// /rename does not. The real program is exercised by scripts/e2e/acp-control.sh.
func standIn(t *testing.T, configDir string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	script := `#!/bin/sh
# -p --session-id <id> '/rename <title>'
id=""
while [ $# -gt 0 ]; do
  case "$1" in
    --session-id) id=$2; shift 2 ;;
    *) shift ;;
  esac
done
dir="` + configDir + `/projects/$(printf %s "$PWD" | tr -c 'a-zA-Z0-9_' '-')"
mkdir -p "$dir"
file="$dir/$id.jsonl"
if [ -s "$file" ]; then
  echo "Error: Session ID $id is already in use." >&2
  exit 1
fi
printf '{"type":"summary","sessionId":"%s"}\n' "$id" > "$file"
echo "Session renamed to: seeded"
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func config(t *testing.T) Config {
	t.Helper()
	configDir := t.TempDir()
	cwd := t.TempDir()
	return Config{
		CLI:       standIn(t, configDir),
		ConfigDir: configDir,
		Cwd:       cwd,
		SessionID: "11111111-2222-4333-8444-555555555555",
		Title:     "legion",
		Env:       os.Environ(),
	}
}

// With no session, Prepare makes one under the ID the daemon chose.
func TestPrepareSeedsAMissingSession(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	got, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatalf("Prepare = %v", err)
	}
	if got.SessionID != cfg.SessionID {
		t.Errorf("the session is %q, want the ID the daemon chose, %q", got.SessionID, cfg.SessionID)
	}
	if !got.Seeded || got.Cleared {
		t.Errorf("Prepare answered seeded=%t cleared=%t, want seeded and nothing cleared", got.Seeded, got.Cleared)
	}
	if _, err := os.Stat(got.Transcript); err != nil {
		t.Fatalf("the transcript the shim must resume: %v", err)
	}
}

// With a session already there, Prepare seeds nothing. Seeding again is what the real program
// refuses, so a second Prepare that tried would fail.
func TestPrepareKeepsASessionThatIsThere(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	if _, err := Prepare(t.Context(), cfg); err != nil {
		t.Fatalf("the first Prepare = %v", err)
	}
	got, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatalf("the second Prepare = %v", err)
	}
	if got.Seeded || got.Cleared {
		t.Errorf("the second Prepare answered seeded=%t cleared=%t, want neither", got.Seeded, got.Cleared)
	}
}

// A transcript cut off while it was written is of no use to the seed or to the adapter. Prepare
// clears it and makes the session again.
func TestPrepareClearsATranscriptThatWasCutOff(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	first, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatalf("the first Prepare = %v", err)
	}
	whole, err := os.ReadFile(first.Transcript)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(first.Transcript, whole[:len(whole)/2], 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatalf("Prepare over a transcript that was cut off = %v", err)
	}
	if !got.Cleared || !got.Seeded {
		t.Fatalf("Prepare answered cleared=%t seeded=%t, want both", got.Cleared, got.Seeded)
	}
	after, err := os.ReadFile(got.Transcript)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(whole) {
		t.Errorf("the transcript after the repair is %q, want a whole one again", after)
	}
}

// The control for the repair: without the clearing, the seed refuses the cut-off transcript, as
// the real program does. This is what Prepare's repair is for.
func TestControlSeedingOverACutOffTranscriptIsRefused(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	first, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatalf("the first Prepare = %v", err)
	}
	whole, err := os.ReadFile(first.Transcript)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(first.Transcript, whole[:len(whole)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := seed(t.Context(), cfg); err == nil {
		t.Fatal("the seed took a transcript that was cut off; the real program refuses it as already in use")
	} else if !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("the seed failed with %v, and the control needs the refusal the real program gives", err)
	}
}

// Prepare refuses a call with no session ID, because carrying the daemon's ID is the whole of it.
func TestPrepareNeedsTheSessionID(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	cfg.SessionID = ""
	if _, err := Prepare(context.Background(), cfg); !errors.Is(err, ErrNoSessionID) {
		t.Fatalf("Prepare with no session ID = %v, want ErrNoSessionID", err)
	}
}

// The transcript's path is the one Claude Code writes. The example is the path a run of
// 2026-12-27 produced.
func TestTranscriptPath(t *testing.T) {
	t.Parallel()
	got := TranscriptPath("/cfg", "/work/acp-run.atsLFy", "abc")
	want := "/cfg/projects/-work-acp-run-atsLFy/abc.jsonl"
	if got != want {
		t.Errorf("TranscriptPath = %q, want %q", got, want)
	}
}

// A line too long to read is not the same as a transcript that was cut off: Prepare says so
// rather than clear a session that may be whole.
func TestATranscriptLineTooLongIsNotCutOff(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	path := TranscriptPath(cfg.ConfigDir, cfg.Cwd, cfg.SessionID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"a":"` + strings.Repeat("x", maxTranscriptLine) + `"}`
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(t.Context(), cfg); err == nil {
		t.Fatal("Prepare read a line it cannot read and went on")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Prepare removed a transcript it could not read: %v", err)
	}
}
