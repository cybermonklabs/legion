//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/daemon/testsupport"
)

//nolint:paralleltest // startRig restores the operator's process environment.
func TestGatewayHandoffReportSurvivesDaemonOutageLive(t *testing.T) {
	requireHandoffReportRigInputs(t)
	p := newHandoffReportRig(t, true, testsupport.RigModelGateway)
	if p.rig.choice != testsupport.RigModelGateway || p.rig.standin != nil || p.model != nil {
		t.Fatal("the outage proof requires the real model gateway, not a scripted model")
	}
	entered, release := make(chan time.Time, 1), make(chan struct{})
	var checkpoints atomic.Int64
	const checkpoint = "/check-pushed-implementation"
	want := p.head + "\nThe change " + p.key + " asks for.\n"
	work := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != checkpoint {
			http.NotFound(w, req)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 256))
		if err != nil || string(body) != want {
			http.Error(w, "the work check expected the pushed head and implementation file", http.StatusBadRequest)
			return
		}
		if checkpoints.Add(1) != 1 {
			http.Error(w, "the implementer already sent its work check", http.StatusConflict)
			return
		}
		entered <- time.Now().UTC()
		select {
		case <-release:
			if !p.stopped.Load() {
				http.Error(w, "the daemon did not stop during the work check", http.StatusConflict)
				return
			}
			_, _ = io.WriteString(w, "Pushed head and implementation verified. Complete the task now.\n")
		case <-req.Context().Done():
		}
	}))
	p.cleanupAfterPanes(work.Close)

	args, err := json.Marshal(p.input(handoffReportSummary))
	if err != nil {
		t.Fatal(err)
	}
	p.seedFirstImplementation(fmt.Sprintf(`This is a scratch proof. The change and pull request are already prepared. Do not edit, commit, push, or contact a service outside this task.

If you are the tester, answer TESTER-STARTED and call no tools. The instructions below are for the implementer only.

As the implementer, check the prepared change in the current task turn. Run the command in the next paragraph as one bash tool call (allow up to 180 seconds) and wait for its response.

head=$(jj -R "$LEGION_WORKSPACE" log -r @- --no-graph -T commit_id) && { printf '%%s\n' "$head"; cat "$LEGION_WORKSPACE/implementation.txt"; } | curl -fsS --max-time 150 --data-binary @- %s%s

After that command succeeds, call the real legion tool once using these exact JSON arguments, adding the task_report object from the Task report identity line in this task. The report argument is a JSON string; copy it including its trailing newline. Do not read the daemon, retry the call, or substitute another tool. After the tool answers, stop.

%s`, work.URL, checkpoint, args))
	p.boot()
	readyRun, launch := p.releaseReadyAfterBinding()
	var checkpointAt time.Time
	select {
	case checkpointAt = <-entered:
	case <-time.After(5 * time.Minute):
		t.Fatal("the real model never ran the implementer's work check")
	}
	pane, session, run := p.originalImplementer()
	if readyRun != run.ID {
		t.Fatalf("the daemon acknowledged run %s before delivery, but the held implementer is on %s", readyRun, run.ID)
	}
	held := p.rig.claim(p.implementer)
	if held.SessionFile == "" || p.reportWrites.Load() != 0 || p.legacyWrites.Load() != 0 {
		t.Fatal("the original session has no transcript or tried to complete before the outage")
	}
	p.stopDaemon(pane)
	stoppedAt := time.Now().UTC()
	close(release)

	var answer gatewayHandoffCall
	p.rig.await("the gateway pane to receive its receipt and finish its turn while the daemon is stopped", 5*time.Minute, func() bool {
		answer = readGatewayHandoffCall(t, held.SessionFile)
		return answer.receipt != "" && answer.ended
	})
	provider, model, _ := strings.Cut(p.rig.model, "/")
	if answer.provider != provider || !strings.HasPrefix(answer.model, model) || answer.run != run.ID || answer.launch != launch {
		t.Fatalf("completion call %s used model %s/%s and run %s launch %d; want %s and %s launch %d",
			answer.id, answer.provider, answer.model, answer.run, answer.launch, p.rig.model, run.ID, launch)
	}
	accepted := p.requireReceipt(run.ID, session, launch, handoffReportSummary, "accepted")
	acceptedAt := time.Now().UTC()
	if got := p.offlineWrites.Load(); got != 1 {
		t.Fatalf("Dispatch received %d report PUTs with the daemon stopped; want one", got)
	}
	if answer.receipt != accepted.ID {
		t.Fatalf("the pane received receipt %s; Dispatch preserved %s", answer.receipt, accepted.ID)
	}
	p.assertStillImplementing(pane, run)
	p.assertOneAcceptance(accepted)
	p.restart()
	p.awaitTesting(0)
	p.assertRuns(run.ID, "", 1)
	p.assertApplied(accepted)
	p.assertOneAcceptance(accepted)
	if got := readGatewayHandoffCall(t, held.SessionFile); got != answer || checkpoints.Load() != 1 {
		t.Fatal("the original agent repeated its work check or completion after the restart")
	}

	evidence, err := json.MarshalIndent(map[string]any{
		"checkpointAt": checkpointAt, "daemonStoppedAt": stoppedAt, "acceptedReadAt": acceptedAt,
		"issue": p.key, "head": p.head, "run": run.ID, "launch": launch, "session": session, "panePID": pane.pid,
		"model": p.rig.model, "toolCallID": answer.id, "receipt": accepted.ID, "testerSession": p.rig.claim(p.tester).Session,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(p.rig.evidence, "gateway-handoff.json"), string(evidence)+"\n")
}

type gatewayHandoffCall struct {
	id, provider, model, run, receipt string
	launch                            int
	ended                             bool
}

func readGatewayHandoffCall(t *testing.T, path string) gatewayHandoffCall {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the original session's transcript: %v", err)
	}
	var found gatewayHandoffCall
	for line := range bytes.SplitSeq(body, []byte{'\n'}) {
		var row struct {
			Type    string `json:"type"`
			Message struct {
				Role       string          `json:"role"`
				Provider   string          `json:"provider"`
				Model      string          `json:"model"`
				StopReason string          `json:"stopReason"`
				ToolName   string          `json:"toolName"`
				ToolCallID string          `json:"toolCallId"`
				IsError    bool            `json:"isError"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &row) != nil || row.Type != "message" {
			continue
		}
		message := row.Message
		switch message.Role {
		case "assistant":
			if found.receipt != "" && message.StopReason == "stop" {
				found.ended = true
			}
			var calls []struct {
				Type      string `json:"type"`
				Name      string `json:"name"`
				ID        string `json:"id"`
				Arguments struct {
					Op         string `json:"op"`
					TaskReport struct {
						Run    string `json:"run"`
						Launch int    `json:"launch"`
					} `json:"task_report"`
				} `json:"arguments"`
			}
			if json.Unmarshal(message.Content, &calls) != nil {
				continue
			}
			for _, call := range calls {
				if call.Type != "toolCall" || call.Name != "legion" || call.Arguments.Op != "handoff_complete" {
					continue
				}
				if found.id != "" || call.ID == "" {
					t.Fatal("the original pane did not make exactly one identifiable handoff_complete call")
				}
				found = gatewayHandoffCall{id: call.ID, provider: message.Provider, model: message.Model,
					run: call.Arguments.TaskReport.Run, launch: call.Arguments.TaskReport.Launch}
			}
		case "toolResult":
			if found.id == "" || message.ToolName != "legion" || message.ToolCallID != found.id {
				continue
			}
			var receipt handoffReportReceipt
			if err := json.Unmarshal([]byte(sessionsText(message.Content)), &receipt); message.IsError || err != nil || receipt.ID == "" || receipt.Status != "accepted" {
				t.Fatalf("the actual legion call %s did not return an accepted receipt: tool error=%t, status=%q; see the original pane log", found.id, message.IsError, receipt.Status)
			}
			found.receipt = receipt.ID
		}
	}
	return found
}
