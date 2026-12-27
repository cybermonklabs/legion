package claudeacp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testSession = "11111111-2222-4333-8444-555555555555"

// standIn is a Claude Code that writes a transcript under the ID it was given, in a directory
// whose name says nothing of the working directory, and refuses an ID that has one.
const standIn = `#!/bin/sh
while [ $# -gt 0 ]; do
  case "$1" in
    --session-id) id=$2; shift 2 ;;
    *) shift ;;
  esac
done
dir="$CLAUDE_CONFIG_DIR/projects/some-encoding"
mkdir -p "$dir"
if [ -s "$dir/$id.jsonl" ]; then
  echo "Error: Session ID $id is already in use." >&2
  exit 1
fi
printf '{"type":"custom-title","sessionId":"%s"}\n' "$id" > "$dir/$id.jsonl"
`

var standInPath string

// TestMain writes the stand-in before any test forks: a program that a fork holds open for
// writing is refused as busy.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "claudeacp")
	if err == nil {
		standInPath = filepath.Join(dir, "claude")
		err = os.WriteFile(standInPath, []byte(standIn), 0o755)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func config(t *testing.T) Config {
	t.Helper()
	configDir := t.TempDir()
	return Config{
		CLI: standInPath, ConfigDir: configDir, Cwd: t.TempDir(), SessionID: testSession,
		Env: append(os.Environ(), "CLAUDE_CONFIG_DIR="+configDir),
	}
}

func prepare(t *testing.T, cfg Config, seeded bool) *Prepared {
	t.Helper()
	got, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatalf("Prepare = %v", err)
	}
	if got.SessionID != cfg.SessionID || got.Seeded != seeded {
		t.Fatalf("Prepare = %+v, want session %s, seeded %t", got, cfg.SessionID, seeded)
	}
	return got
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// Prepare seeds a session that is not there, and leaves one that is there as it is, torn or not.
func TestPrepareSeedsOnceAndChangesNothingAfter(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"whole": `{"type":"assistant"}` + "\n",
		"torn":  `{"type":"assistant"}` + "\n" + `{"type":"us`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := config(t)
			first := prepare(t, cfg, true)
			write(t, first.Transcript, body)
			second := prepare(t, cfg, false)
			if got := read(t, second.Transcript); got != body {
				t.Errorf("Prepare changed the transcript to %q", got)
			}
		})
	}
}

// A seed that was cut off is set aside, not deleted, and the session can be seeded again.
func TestSetAsideSeedLetsPrepareSeedAgain(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	first := prepare(t, cfg, true)
	const torn = `{"type":"custom-ti`
	write(t, first.Transcript, torn)
	if err := SetAsideSeed(cfg.ConfigDir, cfg.SessionID); err != nil {
		t.Fatalf("SetAsideSeed = %v", err)
	}
	if got := read(t, first.Transcript+".refused"); got != torn {
		t.Errorf("the file set aside holds %q, want %q", got, torn)
	}
	prepare(t, cfg, true)
}

// A transcript with a reply of the model stays, whatever the adapter answered for it.
func TestSetAsideSeedKeepsAConversation(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	first := prepare(t, cfg, true)
	const conversation = `{"type":"assistant","message":{}}` + "\n" + `{"type":"us`
	write(t, first.Transcript, conversation)
	if err := SetAsideSeed(cfg.ConfigDir, cfg.SessionID); !errors.Is(err, ErrHoldsConversation) {
		t.Fatalf("SetAsideSeed of a conversation = %v, want ErrHoldsConversation", err)
	}
	if got := read(t, first.Transcript); got != conversation {
		t.Errorf("the conversation is now %q", got)
	}
}

func TestSetAsideSeedOfNoSession(t *testing.T) {
	t.Parallel()
	if err := SetAsideSeed(t.TempDir(), testSession); err != nil {
		t.Fatalf("SetAsideSeed with no session = %v", err)
	}
}

func TestPrepareNeedsTheSessionID(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	cfg.SessionID = ""
	if _, err := Prepare(t.Context(), cfg); !errors.Is(err, ErrNoSessionID) {
		t.Fatalf("Prepare with no session ID = %v, want ErrNoSessionID", err)
	}
}

func TestPrepareSaysWhenTheSeedLeftNothing(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	cfg.CLI = "/bin/true"
	if _, err := Prepare(t.Context(), cfg); !errors.Is(err, ErrSeedLostTheSession) {
		t.Fatalf("Prepare with a seed that writes nothing = %v, want ErrSeedLostTheSession", err)
	}
}

// The same step with the real Claude Code, in a directory whose name has each character that its
// project directories encode. No model is reachable. CLAUDEACP_LIVE_CLI names the program.
func TestLivePrepare(t *testing.T) {
	cli := os.Getenv("CLAUDEACP_LIVE_CLI")
	if cli == "" {
		t.Skip("set CLAUDEACP_LIVE_CLI to a Claude Code program")
	}
	root := t.TempDir()
	cfg := Config{CLI: cli, ConfigDir: filepath.Join(root, "cfg"), Cwd: filepath.Join(root, "a_b.c-d E"), SessionID: testSession}
	for _, dir := range []string{cfg.ConfigDir, cfg.Cwd} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Env = append(os.Environ(), "HOME="+root, "TMPDIR="+root, "CLAUDE_CONFIG_DIR="+cfg.ConfigDir, "ANTHROPIC_BASE_URL=http://127.0.0.1:1")

	first := prepare(t, cfg, true)
	t.Logf("seeded %s", strings.TrimPrefix(first.Transcript, root))
	prepare(t, cfg, false)
	if err := seed(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("a second seed = %v, want the refusal that Prepare avoids", err)
	}
	write(t, first.Transcript, read(t, first.Transcript)[:900])
	if err := SetAsideSeed(cfg.ConfigDir, cfg.SessionID); err != nil {
		t.Fatalf("SetAsideSeed of a real seed = %v", err)
	}
	prepare(t, cfg, true)
}
