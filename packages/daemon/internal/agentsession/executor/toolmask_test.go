package executor

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestToolwrapMasksRegisteredCredentialsBeforeSpooling(t *testing.T) {
	work := t.TempDir()
	out := filepath.Join(work, "output")
	cmd := exec.CommandContext(testwait.Context(t), toolwrapBin)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	answers, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer in.Close()
	spec := map[string]any{
		"session": uuid.New(), "call": "secret-output", "epoch": 1,
		"record": filepath.Join(work, "record"), "output": out, "dir": work,
		"argv":       []string{"/bin/sh", "-c", `printf 'ok:%s' "$CRED"; printf '|%s|%s|%s|%s' "$B64" "$URL64" "$PERCENT" "$SHORT" >&2`},
		"env":        []string{"CRED=/>ab+cde?", "B64=Lz5hYitjZGU/", "URL64=Lz5hYitjZGU_", "PERCENT=%2f%3Eab%2bcde%3F", "SHORT=normal"},
		"secret_env": []string{"CRED", "SHORT"},
	}
	if err := json.NewEncoder(in).Encode(spec); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(answers)
	if line, err := lines.ReadString('\n'); err != nil || len(line) == 0 {
		t.Fatalf("ready: %q, %v", line, err)
	}
	if _, err := in.Write([]byte("go\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := lines.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	const want = "ok:[redacted:CRED]|[redacted:CRED]|[redacted:CRED]|[redacted:CRED]|normal"
	if err != nil || string(got) != want {
		t.Fatalf("private spool = %q, %v; want %q", got, err, want)
	}
}
