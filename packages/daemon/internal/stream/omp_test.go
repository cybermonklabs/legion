package stream_test

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/modelfake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const overtakingHook = `export default function (pi) {
  let ended = () => {};
  pi.on("agent_end", () => ended());
  pi.on("input", async (event) => {
    if (event.source !== "rpc" || !event.text.includes("case:overtaken")) return;
    const other = new Promise((resolve) => { ended = resolve; });
    pi.sendUserMessage("case:other");
    await other;
  });
}
`

func newestCase(name string) func(modelfake.Request) bool {
	return func(request modelfake.Request) bool {
		at := strings.LastIndex(request.Text, "case:")
		return at >= 0 && strings.HasPrefix(request.Text[at:], "case:"+name)
	}
}

func startStandInProvider(t *testing.T) *modelfake.Fake {
	t.Helper()
	provider := modelfake.Start(t, modelfake.Options{})
	provider.Script(
		modelfake.Rule{Match: newestCase("flagged"), Turn: modelfake.Turn{
			Status:    http.StatusServiceUnavailable,
			ErrorBody: `{"error":{"type":"server_error","message":"cyber_policy: This content was flagged for possible cybersecurity risk."}}`,
		}},
		modelfake.Rule{Match: newestCase("overtaken"), Turn: modelfake.Turn{Status: http.StatusBadRequest}},
		modelfake.Rule{Match: newestCase("other"), Turn: modelfake.Turn{Text: "done"}},
		modelfake.Rule{Match: newestCase("held"), Turn: modelfake.Turn{Text: "done", Hold: "held"}},
	)
	return provider
}

func startOMPShim(t *testing.T, addr, modelURL string) {
	t.Helper()
	omp, legion := testbin.OMP(t), buildLegion(t)
	dir := testbin.OMPDirForChild(t)
	home, work := filepath.Join(dir, "home"), filepath.Join(dir, "work")
	testbin.OMPHome(t, omp, home)
	testbin.WriteOMPProfile(t, home, "providers:\n  fake:\n    baseUrl: "+modelURL+"\n    api: openai-completions\n    apiKey: a-key\n"+
		"    models:\n      - id: m1\n        reasoning: false\n        contextWindow: 200000\n        maxTokens: 4096\n", "retry:\n  maxRetries: 1\n  baseDelayMs: 10\n")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	token, hook := filepath.Join(dir, "boot-token"), filepath.Join(dir, "hooks.js")
	for path, content := range map[string]string{token: integrationToken + "\n", hook: overtakingHook} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	elsewhere := "http://" + testport.Refused(t)
	output := &lockedBuffer{}
	shim := exec.Command(legion, "worker-shim", "--connect", addr, "--boot-token-file", token, "--",
		omp, "--mode", "rpc", "--model", "fake/m1", "--session-dir", filepath.Join(dir, "sessions"), "--extension", hook,
		"--no-skills", "--no-rules", "--no-context-files", "--no-lsp")
	shim.Dir = work
	shim.Env = append(testbin.OMPEnviron(home), "TMPDIR="+dir, "PI_NO_TITLE=1", "HTTP_PROXY="+elsewhere, "HTTPS_PROXY="+elsewhere, "NO_PROXY=127.0.0.1")
	shim.Stdout, shim.Stderr = output, output
	if err := shim.Start(); err != nil {
		t.Fatalf("start the shim: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = shim.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = shim.Process.Signal(syscall.SIGTERM)
		testwait.Receive(t, "the shim to end Oh My Pi and exit", exited)
		if t.Failed() {
			t.Logf("the shim's output:\n%s", output.String())
		}
	})
}

func (d *daemonEnd) promptResult(t *testing.T, send runtime.Send) stream.PromptResult {
	t.Helper()
	for {
		if result, ok := d.next(t).(stream.PromptResult); ok && result.SendID == send.ID {
			return result
		}
	}
}

//nolint:paralleltest // buildLegion reads the environment that TestBuildLegionUsesDeclaredBinary sets.
func TestTheStreamReadsWhatTheRealOMPAnswersAPrompt(t *testing.T) {
	provider := startStandInProvider(t)
	d := listen(t, "tcp://127.0.0.1:0", (&gate{open: true}).resolve)
	startOMPShim(t, d.listener.Addr(), provider.BaseURL(modelfake.Chat, ""))
	ctx := testwait.Context(t)
	conn, err := d.listener.Await(ctx, integrationClaim)
	if err != nil {
		t.Fatalf("Await: %v", err)
	}
	prompt := func(t *testing.T, name string) (runtime.Send, error) {
		t.Helper()
		send := runtime.NewSend("delivery-" + name)
		return send, conn.Prompt(ctx, send, "case:"+name)
	}
	accepted := func(t *testing.T, name string) stream.PromptResult {
		t.Helper()
		send, err := prompt(t, name)
		if err != nil {
			t.Fatalf("Prompt(%s): %v", name, err)
		}
		return d.promptResult(t, send)
	}

	t.Run("a prompt sent into a running turn finds the agent busy", func(t *testing.T) {
		first, err := prompt(t, "held")
		if err != nil {
			t.Fatalf("Prompt(held): %v", err)
		}
		testwait.Eventually(t, "the held turn's model request", func() bool { return provider.Held("held") == 1 })
		send, err := prompt(t, "busy")
		if !errors.Is(err, runtime.ErrPromptRefused) || runtime.RefusalOutcome(err) != runtime.OutcomeAgentBusy {
			t.Errorf("Prompt(busy) = %v, minted %q; want a refusal minted %q", err, runtime.RefusalOutcome(err), runtime.OutcomeAgentBusy)
		}
		if got := d.promptResult(t, send); got.AgentInvoked || got.Code != shimwire.CodeSessionBusy || got.Outcome != runtime.OutcomeAgentBusy {
			t.Errorf("the busy prompt's result = %+v, want no turn run, code %q and outcome %q", got, shimwire.CodeSessionBusy, runtime.OutcomeAgentBusy)
		}
		provider.Release("held")
		if got := d.promptResult(t, first); !got.AgentInvoked || got.Status != shimwire.PromptStatusCompleted {
			t.Errorf("the held prompt's result = %+v, want its own turn completed", got)
		}
	})

	t.Run("a cyber policy refusal that a gateway relays as a 503 cannot be retried", func(t *testing.T) {
		got := accepted(t, "flagged")
		if !got.AgentInvoked || got.Code != "cyber_policy" || got.Retryable || got.HTTPStatus != http.StatusServiceUnavailable {
			t.Errorf("the flagged prompt's result = %+v, want code cyber_policy, status 503 and no retry", got)
		}
	})

	t.Run("a prompt that another run overtakes reports its own run", func(t *testing.T) {
		got := accepted(t, "overtaken")
		if !got.AgentInvoked || got.Status == shimwire.PromptStatusCompleted || got.HTTPStatus != http.StatusBadRequest {
			t.Errorf("the overtaken prompt's result = %+v, want its own run's 400, not the other run's completion", got)
		}
		if !slices.ContainsFunc(provider.Requests(), newestCase("other")) {
			t.Error("the provider took no request of the other run, so nothing overtook the prompt")
		}
	})
}
