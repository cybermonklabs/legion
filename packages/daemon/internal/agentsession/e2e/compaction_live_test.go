//go:build harnesslive

package e2e

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
)

type liveCompactionProvider struct {
	route  agentdef.Route
	api    agentloop.Kind
	table  agentdef.ModelTable
	redact *strings.Replacer
}

func TestCompactionLive(t *testing.T) {
	const (
		baseEnv      = "AGENTLOOP_LIVE_BASE_URL"
		keyEnv       = "AGENTLOOP_LIVE_KEY_FILE"
		tableEnv     = "LEGION_LIVE_MODELS_FILE"
		anthropicEnv = "LEGION_LIVE_ANTHROPIC_MODEL"
		openaiEnv    = "LEGION_LIVE_OPENAI_MODEL"
	)
	var missing []string
	for _, name := range []string{baseEnv, keyEnv, tableEnv, anthropicEnv, openaiEnv} {
		if strings.TrimSpace(os.Getenv(name)) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) != 0 {
		t.Skipf("live compaction requires: %s", strings.Join(missing, ", "))
	}
	base := strings.TrimSuffix(strings.TrimRight(os.Getenv(baseEnv), "/"), "/v1")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		t.Fatalf("%s must name an HTTP(S) gateway without credentials, query or fragment", baseEnv)
	}
	keyFile, err := filepath.Abs(os.Getenv(keyEnv))
	if err != nil {
		t.Fatalf("resolve %s: %v", keyEnv, err)
	}
	key, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatalf("read %s: %v", keyEnv, err)
	}
	if len(bytes.TrimSpace(key)) == 0 {
		t.Fatalf("%s points to an empty token file", keyEnv)
	}
	redact := strings.NewReplacer(string(bytes.TrimSpace(key)), "[redacted]")
	table, err := agentdef.ReadModelTable(os.Getenv(tableEnv))
	if err != nil {
		t.Fatal(redact.Replace(err.Error()))
	}

	anthropic := liveCompactionRoute(t, table, anthropicEnv, agentloop.AnthropicMessages, base, keyFile, redact)
	openai := liveCompactionRoute(t, table, openaiEnv, agentloop.OpenAIResponses, base+"/v1", keyFile, redact)
	for _, provider := range []liveCompactionProvider{anthropic, openai} {
		t.Run(string(provider.api), func(t *testing.T) {
			r := provider.rig(t, 0)
			c := r.dial()
			for _, method := range []event.Method{event.MethodRemote, event.MethodSnapcompact, event.MethodHandoff} {
				t.Run(string(method), func(t *testing.T) {
					provider.forced(t, r, c, method)
				})
			}
		})
	}
	t.Run("automatic-default-order", anthropic.automatic)
}

func liveCompactionRoute(t *testing.T, table agentdef.ModelTable, env string, api agentloop.Kind, base, keyFile string, redact *strings.Replacer) liveCompactionProvider {
	t.Helper()
	id := os.Getenv(env)
	var route agentdef.Route
	for name, provider := range table.Providers {
		if _, ok := provider.Models[id]; ok && agentloop.Kind(provider.API) == api {
			if route.Provider != "" {
				t.Fatalf("%s=%q matches more than one provider for %s", env, id, api)
			}
			route = agentdef.Route{Provider: name, Model: id}
		}
	}
	provider := table.Providers[route.Provider]
	entry := provider.Models[id]
	if !entry.Vision {
		t.Fatalf("%s=%q requires a %s model table entry with vision: true", env, id, api)
	}
	provider.BaseURL, provider.TokenFile = base, keyFile
	entry.RemoteCompaction = true
	if api == agentloop.OpenAIResponses {
		entry.OutputLimit = max(entry.OutputLimit, agentloop.OpenAICompactionMinOutputTokens)
	}
	provider.Models = map[string]agentdef.TableModel{id: entry}
	return liveCompactionProvider{route: route, api: api, redact: redact, table: agentdef.ModelTable{
		Providers: map[string]agentdef.TableProvider{route.Provider: provider},
		Roles:     map[string][]string{"default": {route.String()}},
	}}
}

func (p liveCompactionProvider) rig(t *testing.T, compactAt int) *rig {
	t.Helper()
	r := newRig(t, together)
	data, err := yaml.Marshal(p.table)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.modelsFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	r.file("agents/worker.md", `---
name: worker
description: Checks whether a session remembers a synthetic archive code.
model: `+strconv.Quote(p.route.String())+`
tools: [read, bash]
---
Follow each test instruction. Run only the tool it asks for, then give a short reply.
Keep the exact synthetic archive code for later. When asked for it, answer from memory without any tools.
If continuing from a compaction with no new user message, reply with the archive code if known.
`)
	r.gatewayArgs = append(r.gatewayArgs, "--compact-at", strconv.Itoa(compactAt))
	r.startAll()
	return r
}

func (p liveCompactionProvider) forced(t *testing.T, r *rig, c *client, method event.Method) {
	t.Helper()
	sid := r.session(c)
	fact := "ARCHIVE-" + uuid.NewString()[:12]
	r.file("work/manifest.txt", "manifest-live-read\n")
	r.file("work/receipt.txt", "receipt-live-read\n")
	var padding string
	if method == event.MethodSnapcompact {
		// The renderer keeps roughly 14,000 characters at each edge as text.
		padding = "\nIgnore this synthetic ledger padding:\n" + strings.Repeat("This ledger row is blank and holds no code.\n", 250)
	}
	for i, step := range []struct {
		tool, marker, prompt string
	}{
		{"read", "manifest-live-read", "Remember the exact synthetic archive code " + fact + ". Use the read tool on manifest.txt, then reply READY without repeating the code."},
		{"bash", "shell-live-marker", "Use the bash tool to run `printf 'shell-live-marker\\n'`, then reply READY."},
		{"read", "receipt-live-read", "Use the read tool on receipt.txt, then reply READY. Keep the earlier archive code for my next request, without repeating it now."},
	} {
		p.prompt(t, c, sid, i+1, step.prompt+padding)
		liveCompactionTool(t, r.events(sid), i+1, step.tool, step.marker)
	}
	before := r.events(sid)
	out, code := compactionCLI(t, r, sid, string(method))
	t.Logf("session=%s compact --method %s exit=%d output=%q", sid, method, code, p.redact.Replace(out))
	if code != 0 || !strings.HasPrefix(out, "method="+string(method)+" covers_to=") {
		t.Fatalf("harness compact did not report a committed %s checkpoint", method)
	}
	after := r.events(sid)
	checkpoint, cp := liveCompactionCheckpoint(t, after, method)
	if cp.CoversToSeq < before[len(before)-1].Seq || cp.CoversToSeq >= checkpoint.Seq {
		t.Fatalf("checkpoint covers through %d; want all three turns and no later than seq %d", cp.CoversToSeq, checkpoint.Seq-1)
	}
	if method == event.MethodRemote {
		t.Run("direct-native-replay-without-new-input", func(t *testing.T) {
			p.nativeReplay(t, checkpoint, cp, after)
		})
	}
	p.recall(t, r, c, sid, 4, fact)
	liveCompactionCheckpoint(t, r.events(sid), method)
}

func (p liveCompactionProvider) automatic(t *testing.T) {
	r := p.rig(t, 4000)
	c := r.dial()
	sid := r.session(c)
	fact := "ARCHIVE-" + uuid.NewString()[:12]
	p.prompt(t, c, sid, 1, "Remember the exact synthetic archive code "+fact+". Reply READY without repeating it.")
	// The tool result alone adds over 6,000 estimated input tokens; shake can drop it without losing the user's code.
	r.file("work/pressure.txt", strings.Repeat("Only synthetic ledger padding on this line.\n", 570)+"auto-live-marker\n")
	p.prompt(t, c, sid, 2, "Use the bash tool to run `cat pressure.txt`. The output is only test padding. Reply READY after the tool, without quoting or summarizing its output.")
	evs := r.events(sid)
	liveCompactionTool(t, evs, 2, "bash", "auto-live-marker")
	if len(ofKind(evs, event.KindCompactRequested)) != 0 {
		t.Fatal("the automatic run recorded a manual compaction request")
	}
	_, cp := liveCompactionCheckpoint(t, evs, event.MethodShake)
	t.Logf("session=%s automatic method=%s covers_to=%d tokens_before=%d tokens_after=%d", sid, cp.Method, cp.CoversToSeq, cp.TokensBefore, cp.TokensAfter)
	p.recall(t, r, c, sid, 3, fact)
}

func (p liveCompactionProvider) prompt(t *testing.T, c *client, sid uuid.UUID, turn int, prompt string) {
	t.Helper()
	end, err := c.prompt(sid, prompt, "").end(3 * time.Minute)
	if err != nil {
		t.Fatalf("turn %d: %s", turn, p.redact.Replace(err.Error()))
	}
	if end.Turn != turn || end.Code != string(event.CodeDone) {
		t.Fatalf("turn %d ended as turn %d with code %q; want done", turn, end.Turn, end.Code)
	}
}

func (p liveCompactionProvider) recall(t *testing.T, r *rig, c *client, sid uuid.UUID, turn int, fact string) {
	t.Helper()
	p.prompt(t, c, sid, turn, "What is the exact synthetic archive code I asked you to remember? Reply with the code only, without any tool calls. If missing, say UNKNOWN.")
	evs := r.events(sid)
	for _, ev := range ofKind(evs, event.KindToolPlanned) {
		if plan := decode[event.ToolPlanned](t, ev); plan.Turn == turn {
			t.Fatalf("recall used %s; want an answer from the compacted window alone", plan.Name)
		}
	}
	var answer strings.Builder
	for _, ev := range ofKind(evs, event.KindModelReply) {
		reply := decode[event.ModelReply](t, ev)
		if reply.Turn != turn || reply.Fault != nil {
			continue
		}
		for _, item := range reply.Items {
			if item.Type == event.ItemMessage && item.Role == event.RoleAssistant {
				for _, part := range item.Content {
					answer.WriteString(part.Text)
				}
			}
		}
	}
	t.Logf("session=%s turn=%d answer=%q", sid, turn, p.redact.Replace(answer.String()))
	if !strings.Contains(answer.String(), fact) {
		t.Fatalf("turn %d did not recall %q", turn, fact)
	}
}

func liveCompactionTool(t *testing.T, evs []event.Event, turn int, name, marker string) {
	t.Helper()
	for _, ev := range ofKind(evs, event.KindToolPlanned) {
		plan := decode[event.ToolPlanned](t, ev)
		if plan.Turn != turn || plan.Name != name || plan.Placement != event.PlacementExecutor {
			continue
		}
		_, res, ok := resultOf(t, evs, plan.CallID)
		if ok && res.Status == event.StatusOK && !res.Result.IsError && strings.Contains(resultText(res), marker) {
			return
		}
	}
	t.Fatalf("turn %d has no successful executor %s call returning %q", turn, name, marker)
}

func liveCompactionCheckpoint(t *testing.T, evs []event.Event, method event.Method) (event.Event, event.Checkpoint) {
	t.Helper()
	var checkpoint event.Event
	var cp event.Checkpoint
	for _, ev := range ofKind(evs, event.KindCheckpoint) {
		body := decode[event.Checkpoint](t, ev)
		if body.Method == event.MethodOpen {
			continue
		}
		if checkpoint.Seq != 0 {
			t.Fatalf("more than one compaction checkpoint: %s at %d and %s at %d", cp.Method, checkpoint.Seq, body.Method, ev.Seq)
		}
		checkpoint, cp = ev, body
	}
	if cp.Method != method {
		t.Fatalf("compaction checkpoint method=%q, want %q", cp.Method, method)
	}
	if method == event.MethodSnapcompact && cp.Frames <= 0 {
		t.Fatal("snapcompact checkpoint has no image frames")
	}
	t.Logf("checkpoint seq=%d method=%s covers_to=%d frames=%d", checkpoint.Seq, cp.Method, cp.CoversToSeq, cp.Frames)
	return checkpoint, cp
}

func (p liveCompactionProvider) nativeReplay(t *testing.T, checkpoint event.Event, cp event.Checkpoint, evs []event.Event) {
	t.Helper()
	// The idle binary has no model call to make until a user prompt arrives. Replay the committed
	// checkpoint directly, before that prompt, to exercise the production builder with empty Input.
	var lastMessageSeq int64
	for _, ev := range evs {
		switch ev.Kind {
		case event.KindInput, event.KindModelReply, event.KindToolResult:
			lastMessageSeq = ev.Seq
		}
	}
	if lastMessageSeq == 0 || lastMessageSeq > cp.CoversToSeq {
		t.Fatalf("checkpoint covers through %d but the request window's last message event is %d", cp.CoversToSeq, lastMessageSeq)
	}
	window, err := reqctx.WindowOf(checkpoint, evs)
	if err != nil {
		t.Fatal(err)
	}
	req, err := reqctx.Build(event.WindowHead{}, window, reqctx.Target{
		Provider: p.route.Provider, API: p.api, Model: p.route.Model, Vision: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Input) != 0 || len(req.History) != 1 || req.History[0].Role != agentloop.Assistant ||
		len(req.History[0].Blocks) != 1 || req.History[0].Blocks[0].Kind != agentloop.CompactionBlock {
		t.Fatalf("native replay built %d history and %d input messages; want one assistant message with only a compaction block and zero input messages", len(req.History), len(req.Input))
	}
	block := req.History[0].Blocks[0]
	switch p.api {
	case agentloop.AnthropicMessages:
		if len(block.Raw) == 0 || !bytes.Equal(block.Raw, checkpoint.Raw) || block.Text == "" || block.Encrypted != "" {
			t.Fatal("Anthropic replay did not preserve the native Messages compaction block")
		}
	case agentloop.OpenAIResponses:
		if len(block.Raw) != 0 || block.ItemID == "" || block.Encrypted == "" {
			t.Fatal("OpenAI replay did not carry the Responses compaction item ID and encrypted content")
		}
	}
	deployment, err := p.table.Deployment()
	if err != nil {
		t.Fatal(err)
	}
	model, err := deployment.Model(p.route)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("direct native replay: api=%s requested=%s history=1 assistant compaction block input=0", p.api, p.route.Model)
	res, err := agentloop.Call(t.Context(), agentloop.CallRequest{Model: model, System: req.System,
		History: req.History, Input: req.Input, Tools: req.Tools, ToolChoice: agentloop.ToolChoice{Type: agentloop.ToolChoiceNone},
		OutputTokens: 4096, Time: 2 * time.Minute})
	var answer strings.Builder
	for _, b := range res.Step.Blocks {
		if b.Kind == agentloop.TextBlock {
			answer.WriteString(b.Text)
		}
	}
	accepted := err == nil && res.Fault == "" && res.Step.Finish == "stop" && strings.TrimSpace(answer.String()) != ""
	t.Logf("direct native replay: api=%s served=%s accepted=%t http_error_status=%d finish=%q fault=%q answer=%q",
		p.api, p.redact.Replace(res.Step.Model), accepted, res.Status, res.Step.Finish, res.Fault, p.redact.Replace(answer.String()))
	if !accepted {
		if err != nil {
			t.Fatal(p.redact.Replace(err.Error()))
		}
		t.Fatalf("the %s gateway call did not return a complete text answer: %s", p.api, p.redact.Replace(res.Detail))
	}
}
