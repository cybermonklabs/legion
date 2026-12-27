package claudeacp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// standInOnce writes the stand-in program once for the whole package. A test that wrote its own
// would race the others' forks and be refused with ETXTBSY, which this repository's testexec
// names: a program another goroutine holds open for writing cannot be run.
var (
	standInOnce sync.Once
	standInPath string
	standInErr  error
)

// standIn is a Claude Code that writes what Claude Code writes: a transcript under the ID it was
// given, in the directory Claude Code names after the working directory, and a refusal where that
// ID already has one. It reaches no model, as the real /rename does not. The real program is
// exercised by the live runs and by scripts/e2e/acp-control.sh.
func standIn(t *testing.T) string {
	t.Helper()
	standInOnce.Do(func() {
		dir, err := os.MkdirTemp("", "claudeacp-standin")
		if err != nil {
			standInErr = err
			return
		}
		path := filepath.Join(dir, "claude")
		const script = `#!/bin/sh
id=""
while [ $# -gt 0 ]; do
  case "$1" in
    --session-id) id=$2; shift 2 ;;
    *) shift ;;
  esac
done
dir="$CLAUDE_CONFIG_DIR/projects/$(printf %s "$PWD" | tr -c 'a-zA-Z0-9_' '-')"
mkdir -p "$dir"
file="$dir/$id.jsonl"
if [ -s "$file" ]; then
  echo "Error: Session ID $id is already in use." >&2
  exit 1
fi
printf '{"type":"custom-title","sessionId":"%s"}\n' "$id" > "$file"
echo "Session renamed to: seeded"
`
		standInErr = os.WriteFile(path, []byte(script), 0o755)
		standInPath = path
	})
	if standInErr != nil {
		t.Fatal(standInErr)
	}
	return standInPath
}

func config(t *testing.T) Config {
	t.Helper()
	configDir := t.TempDir()
	cwd := t.TempDir()
	return Config{
		CLI:       standIn(t),
		ConfigDir: configDir,
		Cwd:       cwd,
		SessionID: "11111111-2222-4333-8444-555555555555",
		Title:     "legion",
		Env:       append(os.Environ(), "CLAUDE_CONFIG_DIR="+configDir),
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
	if !got.Seeded {
		t.Error("Prepare answered that it seeded nothing, and there was no session")
	}
	if _, err := os.Stat(got.Transcript); err != nil {
		t.Fatalf("the transcript the shim must resume: %v", err)
	}
}

// With a session already there, Prepare seeds nothing, whatever shape its last record is in. A
// torn transcript is a conversation the adapter may still hold: a real one of 160,189 bytes cut
// mid-number resumed (measured 2026-12-27), so nothing here may remove it.
func TestPrepareKeepsASessionThatIsThere(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cut  func(whole []byte) []byte
	}{
		{"whole", func(whole []byte) []byte { return whole }},
		{"its last record cut off", func(whole []byte) []byte { return whole[:len(whole)-5] }},
		{"cut to its first bytes", func(whole []byte) []byte { return whole[:3] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			want := tc.cut(whole)
			if err := os.WriteFile(first.Transcript, want, 0o600); err != nil {
				t.Fatal(err)
			}

			got, err := Prepare(t.Context(), cfg)
			if err != nil {
				t.Fatalf("the second Prepare = %v", err)
			}
			if got.Seeded {
				t.Error("Prepare seeded over a session that was there")
			}
			after, err := os.ReadFile(got.Transcript)
			if err != nil {
				t.Fatalf("Prepare removed a session the adapter had not refused: %v", err)
			}
			if string(after) != string(want) {
				t.Errorf("the transcript changed under Prepare: %q, want %q", after, want)
			}
		})
	}
}

// The control for that: seeding over a transcript that is there is what the real program refuses,
// so a Prepare that seeded again would fail.
func TestControlSeedingOverASessionIsRefused(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	if _, err := Prepare(t.Context(), cfg); err != nil {
		t.Fatalf("the first Prepare = %v", err)
	}
	err := seed(t.Context(), cfg)
	if err == nil {
		t.Fatal("the seed wrote over a session that was there; the real program refuses it")
	}
	if !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("the seed failed with %v, and this control needs the refusal the real program gives", err)
	}
}

// Clear removes the transcript, and only then does Prepare seed again. This is the way out of the
// one case that is a dead end: a transcript the adapter answers -32002 for, which the seed also
// refuses as in use.
func TestClearLetsPrepareSeedAgain(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	first, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatalf("the first Prepare = %v", err)
	}
	if err := os.WriteFile(first.Transcript, []byte("{\"type\":\"cut\""), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Clear(cfg); err != nil {
		t.Fatalf("Clear = %v", err)
	}
	if _, err := os.Stat(first.Transcript); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the transcript is still there after Clear: %v", err)
	}
	got, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatalf("Prepare after Clear = %v", err)
	}
	if !got.Seeded {
		t.Error("Prepare after Clear seeded nothing")
	}
	if _, err := os.Stat(got.Transcript); err != nil {
		t.Fatalf("the seeded transcript: %v", err)
	}
}

// Clear on a session that is not there is no error, so a repeated recovery is safe.
func TestClearOfNothing(t *testing.T) {
	t.Parallel()
	if err := Clear(config(t)); err != nil {
		t.Fatalf("Clear of a session that is not there = %v", err)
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

// A seed that writes no transcript is an error, not a session the shim then fails to resume.
func TestPrepareSaysWhenTheSeedLeftNothing(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	cfg.CLI = "/bin/true"
	_, err := Prepare(t.Context(), cfg)
	if !errors.Is(err, ErrSeedLostTheSession) {
		t.Fatalf("Prepare with a seed that writes nothing = %v, want ErrSeedLostTheSession", err)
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
