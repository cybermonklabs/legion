package executor

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

func TestMaskedOutputReachesChunksAndModelPreview(t *testing.T) {
	r := newRig(t)
	const call, value, marker = "masked", "internal-canary-+/", "[redacted:CRED]"
	run := r.command(call, shellArgs{Command: `
		printf '%065533d' 0
		printf '%s' "${CRED%??}"
		printf '+/' >&2
		printf '|safe-end'
	`})
	run.Env["CRED"] = value
	run.SecretEnv = []string{"CRED"}
	ctx := testwait.Context(t)
	if err := r.e.Run(ctx, run); err != nil {
		t.Fatal(err)
	}
	res := r.result(call)
	if !strings.Contains(text(res), marker+"|safe-end") || strings.Contains(text(res), value) {
		t.Fatalf("model preview did not mask the credential")
	}
	if res.OutputRef == nil || res.OutputRef.To < 2 {
		t.Fatalf("the witness did not cross a persisted chunk boundary: %+v", res.OutputRef)
	}
	chunks, err := r.log.Chunks(ctx, r.sid, call, res.OutputRef.From, res.OutputRef.To)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat("0", 65533) + marker + "|safe-end"
	if string(chunks) != want {
		t.Fatalf("persisted output = %d bytes, want %d bytes with one marker in place of the credential", len(chunks), len(want))
	}
}
