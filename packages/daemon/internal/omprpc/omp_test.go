package omprpc

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const inputHold = `export default function (pi) {
  let started = () => {};
  pi.on("agent_start", () => started());
  pi.on("input", async (event, ctx) => {
    if (!event.text.includes("Wait in the hook")) return;
    const another = new Promise((resolve) => { started = resolve; });
    ctx.ui.notify("input held");
    await another;
  });
}
`

func TestAPromptTheRealOMPDropsRanNoTurn(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	requested := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if text := string(body); strings.Contains(text, "Take a long turn.") && !strings.Contains(text, "Another message.") {
			select {
			case requested <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m1","choices":[{"index":0,"delta":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	dir := testbin.OMPDirForChild(t)
	home, hook := filepath.Join(dir, "home"), filepath.Join(dir, "hold.js")
	testbin.OMPHome(t, omp, home)
	testbin.WriteOMPProfile(t, home, "providers:\n  fake:\n    baseUrl: "+server.URL+"/v1\n    api: openai-completions\n    apiKey: a-key\n"+
		"    models:\n      - id: m1\n        contextWindow: 200000\n        maxTokens: 4096\n", "")
	if err := os.WriteFile(hook, []byte(inputHold), 0o600); err != nil {
		t.Fatal(err)
	}
	elsewhere := "http://" + testport.Refused(t)
	c, err := Start(Spec{Path: omp,
		Args: []string{"--mode", "rpc", "--model", "fake/m1", "--session-dir", filepath.Join(dir, "sessions"), "--extension", hook,
			"--no-skills", "--no-rules", "--no-context-files", "--no-lsp"},
		Env: append(testbin.OMPEnviron(home), "TMPDIR="+dir, "PI_NO_TITLE=1", "HTTP_PROXY="+elsewhere, "HTTPS_PROXY="+elsewhere, "NO_PROXY=127.0.0.1"),
		Dir: dir, Start: procgroup.NoReaper})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	ctx := testwait.Context(t)
	if _, err := c.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	event := func(what string, into any, is func() bool) {
		t.Helper()
		for {
			frame := testwait.Receive(t, what, c.Events())
			if frame.Type == "" {
				t.Fatalf("Oh My Pi exited before %s: %s", what, c.Stderr())
			}
			if frame.Decode(into) == nil && is() {
				return
			}
		}
	}

	if _, err := c.Prompt(ctx, "Take a long turn."); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the long turn's model request", requested)
	if _, err := c.Call(ctx, "steer", struct {
		Message string `json:"message"`
	}{"Another message."}); err != nil {
		t.Fatal(err)
	}
	type acceptance struct {
		id  string
		err error
	}
	accepted := make(chan acceptance, 1)
	go func() {
		id, err := c.Prompt(ctx, "Wait in the hook.")
		accepted <- acceptance{id, err}
	}()
	var notice struct {
		Message string `json:"message"`
	}
	event("the prompt's wait in the hook", &notice, func() bool { return notice.Message == "input held" })
	if err := c.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	dropped := testwait.Receive(t, "the held prompt's acceptance", accepted)
	if dropped.err != nil {
		t.Fatal(dropped.err)
	}
	var result PromptResult
	event("the held prompt's result", &result, func() bool { return result.ID == dropped.id })
	if result.AgentInvoked || result.Status != PromptAborted {
		t.Errorf("the dropped prompt's result = %+v, want status %q and no turn run", result, PromptAborted)
	}
}
