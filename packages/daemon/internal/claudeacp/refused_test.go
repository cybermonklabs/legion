package claudeacp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
)

type silent struct{}

func (silent) Update(acpclient.Update) {}

func (silent) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, errors.New("no person is present")
}

func (silent) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}

type stdio struct {
	io.Reader
	io.WriteCloser
}

// A stored conversation is still there after the real adapter answered -32002 for it. The adapter
// gives that answer for a session that is whole when Claude Code ends without an error before it
// is ready, which /bin/true does. For one that fails it answers -32603.
// CLAUDEACP_LIVE_ADAPTER is the adapter's script, which node runs.
func TestLiveConversationSurvivesARefusedResume(t *testing.T) {
	adapter := os.Getenv("CLAUDEACP_LIVE_ADAPTER")
	if adapter == "" {
		t.Skip("set CLAUDEACP_LIVE_ADAPTER to claude-agent-acp's dist/index.js")
	}
	root := t.TempDir()
	configDir, cwd := filepath.Join(root, "cfg"), filepath.Join(root, "work")
	transcript := filepath.Join(configDir, "projects", "any-name", testSession+".jsonl")
	for _, dir := range []string{cwd, filepath.Dir(transcript)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const conversation = `{"type":"user","message":{"role":"user","content":"hi"},"uuid":"a","sessionId":"` + testSession + `"}` + "\n" +
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]},"uuid":"b","parentUuid":"a","sessionId":"` + testSession + `"}` + "\n"
	write(t, transcript, conversation)

	cmd := exec.Command("node", adapter)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "HOME="+root, "TMPDIR="+root, "CLAUDE_CONFIG_DIR="+configDir,
		"CLAUDE_CODE_EXECUTABLE=/bin/true", "ANTHROPIC_BASE_URL=http://127.0.0.1:1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	conn, err := acpclient.Connect(ctx, stdio{out, in}, acpclient.Options{Client: acp.Implementation{Name: "claudeacp-test", Version: "1"}, Handler: silent{}})
	if err != nil {
		t.Fatalf("Connect = %v", err)
	}
	defer conn.Close()

	_, err = conn.Resume(ctx, testSession, acpclient.ReopenRequest{Cwd: cwd})
	t.Logf("the adapter answered: %v", err)
	if !errors.Is(err, acpclient.ErrNoSession) {
		t.Fatalf("Resume with a Claude Code that cannot start = %v, and this test needs the -32002 of ErrNoSession", err)
	}
	if err := SetAsideSeed(configDir, testSession); !errors.Is(err, ErrHoldsConversation) {
		t.Fatalf("SetAsideSeed after the -32002 = %v, want ErrHoldsConversation", err)
	}
	if got := read(t, transcript); got != conversation {
		t.Errorf("the conversation changed to %q", got)
	}
}
