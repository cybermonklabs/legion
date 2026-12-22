package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestClientDrivesForkAndRewind(t *testing.T) {
	r := newForkRig(t, together)
	legion := binary(t, "legion")
	cfg := r.clientStdioConfig()
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	agent := quote(legion) + " harness run --stdio --config " + quote(cfg)
	ctx, cancel := context.WithTimeout(r.ctx, forkTestBound)
	defer cancel()
	cmd := exec.CommandContext(ctx, legion, "harness", "client", "--agent", agent, "--legion",
		fmt.Sprintf(`session/new {"cwd":%q,"mcpServers":[]}`, r.workDir),
		`session/prompt {"sessionId":"$1.sessionId","prompt":[{"type":"text","text":"g10-first"}]}`,
		fmt.Sprintf(`session/fork {"sessionId":"$1.sessionId","cwd":%q,"mcpServers":[],"_meta":{"dev.theorem.legion/workspace":"shared"}}`, r.workDir),
		`session/prompt {"sessionId":"$3.sessionId","prompt":[{"type":"text","text":"g10-second"}]}`,
		`_dev.theorem.legion/state {"sessionId":"$3.sessionId"}`,
		`_session/rewind {"sessionId":"$3.sessionId","cursorId":"before:$4._meta.dev.theorem.legion/turnEnded.inputSeq","_meta":{"dev.theorem.legion/headSeq":$5.headSeq}}`,
		`session/prompt {"sessionId":"$3.sessionId","prompt":[{"type":"text","text":"g10-parent-next"}]}`,
	)
	cmd.Dir = r.workDir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(r.dir, "home"), "TMPDIR=" + os.TempDir()}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatalf("legion harness client: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, &stderr)
	}
	results := clientResults(t, stdout)
	var created, forked struct {
		SessionID uuid.UUID `json:"sessionId"`
	}
	decodeClientResult(t, results[1], &created)
	decodeClientResult(t, results[3], &forked)
	parent, fork := created.SessionID, forked.SessionID
	if parent == uuid.Nil || fork == uuid.Nil || parent == fork {
		t.Fatalf("session/new returned %s and session/fork returned %s, want distinct session ids", parent, fork)
	}
	r.trackSession(parent)
	r.trackSession(fork)

	first := requireClientPromptDone(t, results[2], parent)
	abandoned := requireClientPromptDone(t, results[4], fork)
	continued := requireClientPromptDone(t, results[7], fork)
	var state legionacp.StateResult
	decodeClientResult(t, results[5], &state)
	if state.SessionID != fork.String() || state.HeadSeq < abandoned.Seq || state.Workspace == nil || state.Workspace.Dir != r.workDir {
		t.Fatalf("state answer %+v does not name the shared-workspace fork %s at or after turn end %d", state, fork, abandoned.Seq)
	}
	var rewind legionacp.RewindResult
	decodeClientResult(t, results[6], &rewind)
	if !rewind.Rewound || rewind.Reason != "" {
		t.Fatalf("rewind answered %+v, want {rewound:true}", rewind)
	}

	forkEvents := r.events(fork)
	if len(forkEvents) == 0 || forkEvents[0].Kind != event.KindCheckpoint {
		t.Fatalf("session/fork %s has no opening checkpoint", fork)
	}
	opening := decode[event.Checkpoint](t, forkEvents[0])
	if opening.Fork == nil || opening.Fork.Seq < first.Seq {
		t.Fatalf("fork did not copy the parent's completed turn at %d: %+v", first.Seq, opening.Fork)
	}
	r.requireForkCheckpoint(fork, parent, opening.Fork.Seq)
	requested := ofKind(forkEvents, event.KindRewindRequested)
	if len(requested) != 1 {
		t.Fatalf("fork contains %d rewind requests, want one", len(requested))
	}
	req := decode[event.RewindRequested](t, requested[0])
	if req.HeadSeq != state.HeadSeq || req.ToSeq != opening.Fork.Seq || abandoned.InputSeq != forkEvents[0].Seq+1 {
		t.Fatalf("rewind %+v should use observed head %d and cut at source point %d, before the fork's first input %d", req, state.HeadSeq, opening.Fork.Seq, abandoned.InputSeq)
	}
	checkpoints := ofKind(forkEvents, event.KindCheckpoint)
	if len(checkpoints) != 2 || checkpoints[1].Seq >= continued.InputSeq {
		t.Fatalf("want a fork checkpoint and one rewind checkpoint before the new prompt at %d, got %v", continued.InputSeq, checkpoints)
	}
	cp := decode[event.Checkpoint](t, checkpoints[1])
	if cp.Method != event.MethodRewind || cp.Rewind == nil || cp.Rewind.ToSeq != req.ToSeq || cp.Rewind.RequestSeq != requested[0].Seq {
		t.Fatalf("rewind checkpoint: method %s, rewind %+v; want the cut at %d for request %d", cp.Method, cp.Rewind, req.ToSeq, requested[0].Seq)
	}

	before := decodeProviderRequest(t, r.completedModelRequest("g10-second", 0))
	after := decodeProviderRequest(t, r.completedModelRequest("g10-parent-next", 0))
	beforeMsgs := providerMessagesWithoutCache(t, before["messages"])
	afterMsgs := providerMessagesWithoutCache(t, after["messages"])
	requireLastPrompt(t, beforeMsgs, "g10-second")
	requireLastPrompt(t, afterMsgs, "g10-parent-next")
	if len(afterMsgs) != len(beforeMsgs) {
		t.Fatalf("continued request did not replace the abandoned prompt and reply: before %v, after %v", beforeMsgs, afterMsgs)
	}
	requireMessagePrefix(t, afterMsgs, beforeMsgs[:len(beforeMsgs)-1])
}

func (r *rig) clientStdioConfig() string {
	r.t.Helper()
	models, err := os.ReadFile(r.modelsFile)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.file("client-harness.yaml", fmt.Sprintf(`harness:
  postgres_dsn_file: %q
  stdio_actor: %q
  agents_dir: %q
  record_dir: %q
  output_dir: %q
  toolwrap: %q
  gateway:
    agent: worker
  executor:
    id: %q
    workdir: %q
    tool_user: %q
  models:
    %s
`, r.dsnFile, rigOwnerActor, r.agentsDir, r.recordDir, r.outputDir, binary(r.t, "legion-toolwrap"), executorID, r.workDir, r.toolUser,
		strings.ReplaceAll(strings.TrimSpace(string(models)), "\n", "\n    ")))
}

func clientResults(t *testing.T, stdout []byte) []json.RawMessage {
	t.Helper()
	var results []json.RawMessage
	lines := bufio.NewScanner(bytes.NewReader(stdout))
	for lines.Scan() {
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(lines.Bytes(), &message); err != nil {
			t.Fatalf("client output is not JSON: %v (%s)", err, lines.Bytes())
		}
		if len(message.ID) == 0 || message.Method != "" {
			continue
		}
		if len(message.Error) != 0 || len(message.Result) == 0 {
			t.Fatalf("client printed an unsuccessful response: %s", lines.Bytes())
		}
		results = append(results, message.Result)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	// The client waits for each answer before sending the next request; initialize is first.
	if len(results) != 8 {
		t.Fatalf("client printed %d responses, want initialize and seven requests:\n%s", len(results), stdout)
	}
	return results
}

func decodeClientResult(t *testing.T, result json.RawMessage, dst any) {
	t.Helper()
	if err := json.Unmarshal(result, dst); err != nil {
		t.Fatalf("decode client result %s: %v", result, err)
	}
}

func requireClientPromptDone(t *testing.T, result json.RawMessage, sid uuid.UUID) legionacp.TurnEnded {
	t.Helper()
	var prompt acp.PromptResponse
	decodeClientResult(t, result, &prompt)
	var end legionacp.TurnEnded
	if err := prompt.Meta.Get(legionacp.KeyTurnEnded, &end); err != nil || prompt.StopReason != acp.StopReasonEndTurn ||
		end.Code != string(event.CodeDone) || end.SessionID != sid.String() || end.InputSeq <= 0 || end.Seq <= end.InputSeq {
		t.Fatalf("client prompt did not answer done for %s with a committed input and turn end: %s", sid, result)
	}
	return end
}
