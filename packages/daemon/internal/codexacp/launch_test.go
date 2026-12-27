package codexacp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/legion/daemon/internal/acpbridge"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestAdapterEnvRunsLegionsCodexWithLegionsSettingsAlone(t *testing.T) {
	t.Parallel()
	inherited := []string{
		"PATH=/usr/bin", "CODEX_HOME=/state/7", "CODEX_PATH=/usr/bin/codex",
		"CODEX_CONFIG={\"approval_policy\":\"on-request\"}", "INITIAL_AGENT_MODE=agent-full-access", "MODEL_PROVIDER=openai",
		"DEFAULT_AUTH_REQUEST={}", "OPENAI_API_KEY=ambient", "CODEX_API_KEY=ambient", "APP_SERVER_LOGS=/tmp",
		"CODEX_ACP_PROMPT_SUGGESTIONS=true", "CODEX_ACP_EXTERNAL_SANDBOX=true",
	}
	before := slices.Clone(inherited)
	env := AdapterEnv(inherited, "/opt/legion/codex/bin/codex")
	for name, want := range map[string]string{
		"PATH": "/usr/bin", "CODEX_HOME": "/state/7", "CODEX_PATH": "/opt/legion/codex/bin/codex",
		"CODEX_ACP_PROMPT_SUGGESTIONS": "false",
		"CODEX_CONFIG":                 "", "INITIAL_AGENT_MODE": "", "MODEL_PROVIDER": "", "DEFAULT_AUTH_REQUEST": "",
		"OPENAI_API_KEY": "", "CODEX_API_KEY": "", "APP_SERVER_LOGS": "", "CODEX_ACP_EXTERNAL_SANDBOX": "",
	} {
		if got := shimwire.EnvValue(env, name); got != want {
			t.Errorf("%s = %q for the adapter, want %q", name, got, want)
		}
	}
	if !reflect.DeepEqual(inherited, before) {
		t.Error("AdapterEnv changed its caller's environment")
	}
}

func TestCapabilitiesAskForBackgroundCommandsAndNotForChildSessions(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(Capabilities())
	if err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Session   map[string]any  `json:"session"`
		Subagents json.RawMessage `json:"subagents"`
		Meta      struct {
			JetBrains struct {
				Air struct {
					Version      int      `json:"version"`
					Capabilities []string `json:"capabilities"`
				} `json:"air"`
			} `json:"jetbrains"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(data, &sent); err != nil {
		t.Fatal(err)
	}
	air := sent.Meta.JetBrains.Air
	if air.Version < 1 || !slices.Contains(air.Capabilities, "asyncTasks") {
		t.Errorf("the adapter reports no background command to a client that declares %s", data)
	}
	if len(sent.Subagents) != 0 || slices.Contains(air.Capabilities, "nativeSubagentSessions") {
		t.Errorf("with %s, a prompt's answer waits for each child, and no message reaches the agent until then", data)
	}
	if slices.Contains(air.Capabilities, "sessionFailure") {
		t.Errorf("with %s, a model error is no error of the prompt, and TurnError does not see it", data)
	}
	if _, declared := sent.Session["compaction"]; !declared {
		t.Errorf("%s does not ask for typed compaction updates", data)
	}
}

type prompter struct {
	answer acp.PromptResponse
	err    error
	sent   []acp.ContentBlock
}

func (p *prompter) Prompt(_ context.Context, r acp.PromptRequest) (acp.PromptResponse, error) {
	p.sent = append(p.sent, r.Prompt...)
	return p.answer, p.err
}

func TestCompactReportsHowTheCompactionEnded(t *testing.T) {
	t.Parallel()
	refused := errors.New("Codex turn failed.")
	done := &prompter{answer: acp.PromptResponse{StopReason: acp.StopReasonEndTurn}}
	if err := Compact(t.Context(), done); err != nil {
		t.Fatalf("a compaction that ended well answered %v", err)
	}
	if len(done.sent) != 1 || done.sent[0].Text == nil || done.sent[0].Text.Text != "/compact" {
		t.Fatalf("Codex was sent %+v, and its command takes no text of ours", done.sent)
	}
	if err := Compact(t.Context(), &prompter{err: refused}); !errors.Is(err, refused) {
		t.Errorf("a failed compaction answered %v", err)
	}
	if err := Compact(t.Context(), &prompter{answer: acp.PromptResponse{StopReason: acp.StopReasonCancelled}}); err == nil {
		t.Error("a cancelled compaction answered as if the conversation were compacted")
	}
}

func TestTurnUsageReadsWhatThePinnedAdapterSent(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "prompt-"+Pinned+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var answer acp.PromptResponse
	if err := json.Unmarshal(data, &answer); err != nil {
		t.Fatal(err)
	}
	want := []acpbridge.Usage{{Model: "gpt-5.5", InputTokens: 120, CachedInputTokens: 80, OutputTokens: 14, ReasoningTokens: 4}}
	if used := ReadUsage(answer); !reflect.DeepEqual(used, want) {
		t.Fatalf("the turn's usage = %+v, want %+v", used, want)
	}
	var two acp.PromptResponse
	if err := json.Unmarshal([]byte(`{"stopReason":"end_turn","_meta":{"quota":{"model_usage":[
		{"model":"a","token_count":{"inputTokens":1}},{"model":"b","token_count":{"outputTokens":2}}]}}}`), &two); err != nil {
		t.Fatal(err)
	}
	if used := ReadUsage(two); !reflect.DeepEqual(used, []acpbridge.Usage{{Model: "a", InputTokens: 1}, {Model: "b", OutputTokens: 2}}) {
		t.Errorf("a turn on two models used %+v", used)
	}
	for name, unmeasured := range map[string]string{
		"a turn with no model call": `{"stopReason":"end_turn","usage":null,"_meta":{"quota":{"token_count":null,"model_usage":[]}}}`,
		"an answer with no quota":   `{"stopReason":"end_turn"}`,
	} {
		var answer acp.PromptResponse
		if err := json.Unmarshal([]byte(unmeasured), &answer); err != nil {
			t.Fatal(err)
		}
		if used := ReadUsage(answer); len(used) != 0 {
			t.Errorf("%s reads as %+v", name, used)
		}
	}
}
