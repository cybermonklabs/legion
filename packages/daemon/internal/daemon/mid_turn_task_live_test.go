//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	midTurnScript        = "scripts/e2e/mid-turn-task.sh"
	midTurnProvider      = "midturn"
	midTurnTool          = "hold_for_task"
	midTurnResult        = "MID-TURN-TOOL-RETURNED"
	midTurnPublishWindow = 10 * time.Second
	midTurnHeldFailure   = "FAIL published-during-tool: the newer task was queued but not published while the tool was running"
)

// TestANewerTaskIsTakenAndSettledInTheRunningPaneLive joins the listener's receipt, the real
// pane's Remote Procedure Call (RPC) transcript and the daemon's log and store by event and
// delivery ID. Neither a later run taking the card nor a write without a card can pass.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestANewerTaskIsTakenAndSettledInTheRunningPaneLive(t *testing.T) {
	runMidTurnTask(t, false)
}

//nolint:paralleltest // The proof controls the live process environment (fixtureenv.Live).
func TestAOwedPhaseTaskReachesItsWorkingPaneWhileItsSiblingKeepsReceivingEnvoyLive(t *testing.T) {
	runMidTurnTask(t, true)
}

func runMidTurnTask(t *testing.T, withSibling bool) {
	fixtureenv.Live(t)
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skipf("%s is unset; %s starts the proof's broker", liveNATSURLEnv, midTurnScript)
	}
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" {
		t.Skipf("%s is unset; %s requires a real Oh My Pi pane", liveOmpPathEnv, midTurnScript)
	}
	root, work := proofCheckoutRoot(t), t.TempDir()
	evidence := work
	if path := os.Getenv(liveDaemonLogEnv); path != "" {
		// The pane's current directory is the issue workspace, not the proof's directory.
		var err error
		evidence, err = filepath.Abs(filepath.Dir(path))
		if err != nil {
			t.Fatalf("resolve the evidence directory: %v", err)
		}
	}
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		root: root, natsURL: natsURL, log: evidenceFile(t, filepath.Join(evidence, "dispatch.log")),
	})
	p := newLiveProofWith(t, natsURL, false, true)
	p.cfg.DispatchURL = board.base
	writeProofFile(t, p.cfg.DispatchTokenFile, board.token+"\n")
	r := liveAgentProof{liveProof: p, omp: omp}
	token, sibling, issue := seedMidTurnClaim(t, &r.liveProof, board.base, withSibling)

	const profile = "mid-turn-task"
	home := filepath.Join(work, "home")
	r.legion = buildProofLegion(t, root, work)
	installProofPlugins(t, root, work, home, profile, omp)
	stand := newScriptedStandin(t, midTurnProvider, "")
	profileDir := filepath.Join(home, ".omp", "profiles", profile, "agent")
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		t.Fatal(err)
	}
	model := standinModel(midTurnProvider)
	models := "providers:\n" + standinProviderEntry(midTurnProvider, stand.url, true)
	enabled := "enabledModels:\n  - " + model + "\n"
	var siblingStand *scriptedStandin
	var siblingOverlay string
	if withSibling {
		const provider = "midturnsibling"
		siblingStand = newScriptedStandin(t, provider, "")
		models += standinProviderEntry(provider, siblingStand.url, true)
		siblingModel := standinModel(provider)
		enabled += "  - " + siblingModel + "\n"
		siblingOverlay = filepath.Join(work, "sibling-model.yml")
		writeRoleOverlay(t, siblingOverlay, siblingModel)
	}
	writeProofFile(t, filepath.Join(profileDir, "models.yml"), models)
	writeProofFile(t, filepath.Join(profileDir, "config.yml"), enabled+"startup:\n  setupWizard: false\nretry:\n  enabled: false\n")
	overlay := filepath.Join(work, "model.yml")
	writeRoleOverlay(t, overlay, model)
	rpcLog := filepath.Join(evidence, "pane-rpc.jsonl")
	writeProofFile(t, rpcLog, "")
	toolStarted, releaseTool := filepath.Join(work, "tool-started"), filepath.Join(work, "tool-release")
	launcher := midTurnPaneLauncher(t, omp, work, rpcLog, toolStarted, releaseTool)
	if withSibling {
		// Only the implementer's frames may decide whether its run ended.
		target := launcher
		launcher = filepath.Join(work, "select-pane-launcher")
		script := fmt.Sprintf("#!/usr/bin/env bash\nif [[ ${LEGION_ROLE:-} == implementer ]]; then exec %s \"$@\"; fi\nexec %s \"$@\"\n",
			shellprefix.Word(target), shellprefix.Word(omp))
		if err := os.WriteFile(launcher, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r.rt = newLocalRuntime(t, r.cfg.StateDir, r.legion, launcher, home, profile)
	r.rt.daemonURL = r.cfg.DaemonURL
	r.rt.overlays = func(pane claim.Token) []string {
		if withSibling && pane == sibling {
			return []string{siblingOverlay}
		}
		return []string{overlay}
	}
	envoy := startPaneEnvoy(t, filepath.Dir(r.rt.paneLogs), r.notices)
	r.cfg.EnvoyURL = envoy.url
	r.rt.envoyURL, r.rt.natsURLs = envoy.listener, []string{envoy.natsURL}
	r.daemon = newRecordingLog(r.log())
	o := r.rt.daemonOverrides(r.rt)
	o.workflowTokens = &workflowTokenRecorder{}
	if withSibling {
		// The phase row is written by the fixture, so it has no in-process commit wake.
		o.outboxSweep = time.Second
	}
	r.d = startDaemonLogging(t, r.cfg, o, slog.New(r.daemon))
	r.awaitReady(token)
	if withSibling {
		r.awaitReady(sibling)
		r.await("the implementer to settle its startup task", time.Minute, func() bool {
			c := midTurnClaim(t, &r, token)
			return c.State == supervise.StateIdle && c.Pending == nil
		})
	}
	pane := r.claim(token)
	if pane.Session == "" || pane.SessionFile == "" || pane.Pending != nil {
		t.Fatalf("the pane must register a session and hold no task before the proof: session=%q file=%q pending=%+v", pane.Session, pane.SessionFile, pane.Pending)
	}
	defer func() {
		body, err := os.ReadFile(pane.SessionFile)
		if err != nil {
			t.Errorf("read session transcript: %v", err)
			return
		}
		writeProofFile(t, filepath.Join(evidence, "session.jsonl"), string(body))
	}()

	suffix := randomSuffix(t)
	first, newer := "FIRST-"+suffix, "NEWER-"+suffix
	// A folded card may be followed by a wake line in the same model request.
	stand.callTool(func(req seenRequest) bool { return strings.Contains(req.conversation, first) }, midTurnTool, nil)
	readNewer := false
	nextAnswer := stand.hold(func(req seenRequest) bool {
		if !strings.Contains(req.conversation, midTurnResult) {
			return false
		}
		readNewer = strings.Contains(req.conversation, newer)
		return true
	})
	defer nextAnswer.let()
	deliver := func(task string) (int, []byte) {
		// Either carrier can start the first task from idle; only the newer task must use Envoy.
		return r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: task}, true)
	}
	var traffic *midTurnSiblingTraffic
	if withSibling {
		traffic = startMidTurnSiblingTraffic(t, &r, envoy, siblingStand, sibling, suffix)
	}
	var toolID, original string
	r.step("tool-running", func() {
		mark := len(readMidTurnFrames(t, rpcLog))
		if status, body := deliver(first); status != http.StatusOK {
			t.Fatalf("start task: operator deliver returned %d %s", status, body)
		}
		// The pane's plugin claims the Envoy role as soon as its ready is answered, and the daemon
		// publishes again within seconds after a publish that met no holder, so the first task's
		// take is bounded by seconds, not by the sweep.
		r.await("the real pane's tool to start and the daemon to confirm its first task", 15*time.Second, func() bool {
			id, err := os.ReadFile(toolStarted)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			toolID = string(id)
			held := midTurnClaim(t, &r, token)
			if d := held.Pending; toolID != "" && held.State == supervise.StateWorking && d != nil && d.Task == first && !d.ConfirmedAt.IsZero() {
				frames := readMidTurnFrames(t, rpcLog)
				if len(frames) <= mark || midTurnFrameIndex(frames[mark:], func(f midTurnFrame) bool {
					return f.Type == "tool_execution_start" && f.ToolCallID == toolID
				}) < 0 {
					return false
				}
				original = d.ID
				return true
			}
			return false
		})
		frames := readMidTurnFrames(t, rpcLog)
		if mark > len(frames) {
			t.Fatal("the pane's RPC transcript was truncated")
		}
		firstFrames := frames[mark:]
		i := midTurnFrameIndex(firstFrames, func(f midTurnFrame) bool { return f.Type == "tool_execution_start" && f.ToolCallID == toolID })
		if i < 0 || midTurnFrameIndex(firstFrames[:i], func(f midTurnFrame) bool { return f.Type == "agent_start" }) < 0 {
			t.Fatalf("the pane did not start a run and write its start of tool %q", toolID)
		}
		r.note("session %s is working on delivery %s, blocked in tool %s", pane.Session, original, toolID)
	})

	var published paneTask
	logMark := r.daemon.count()
	r.step("published-during-tool", func() {
		asked := time.Now()
		var owed string
		var earlierTraffic uint64
		if traffic != nil {
			earlierTraffic = traffic.receipts.Load()
			owed = queueMidTurnPhaseTask(t, &r, issue, newer)
			r.note("queued phase task %s for the working implementer", owed)
		} else if status, body := deliver(newer); status != http.StatusOK {
			t.Fatalf("newer task: operator deliver returned %d %s", status, body)
		}
		var seen []paneTask
		if !testwait.Holds(midTurnPublishWindow, 50*time.Millisecond, func() bool {
			seen = envoy.tasksTo(token)
			for _, task := range seen {
				if strings.Contains(task.Message, newer) && task.Status == http.StatusOK && !task.Duplicate && task.EventID != "" {
					published = task
					return true
				}
			}
			return false
		}) {
			held := midTurnClaim(t, &r, token)
			frames := readMidTurnFrames(t, rpcLog)
			if traffic != nil {
				traffic.requireWorking(t, &r, earlierTraffic)
				if d := held.Pending; held.State == supervise.StateWorking && held.Session == pane.Session && d != nil &&
					d.ID == owed && d.PhaseAssignment && strings.Contains(d.Task, newer) && d.ConfirmedAt.IsZero() &&
					midTurnBoundary(t, frames, toolID) == len(frames) && !midTurnSawPublish(seen, newer) {
					if d.DeliveredAt.IsZero() && d.SendFailures == 0 {
						fmt.Printf("FAIL owed-phase-task-during-sibling-traffic: %s stayed queued while both turns ran and the sibling received Envoy messages\n", owed)
					} else if d.SendFailures > 0 && strings.Contains(d.LastSendError, "already processing") {
						fmt.Printf("FAIL owed-phase-task-during-sibling-traffic: %s was refused by the busy pane instead of queued in it\n", owed)
					}
				}
			}
			if d := held.Pending; held.State == supervise.StateWorking && held.Session == pane.Session && d != nil &&
				d.Task == newer && d.ID != original && d.DeliveredAt.IsZero() && d.ConfirmedAt.IsZero() &&
				midTurnBoundary(t, frames, toolID) == len(frames) && !midTurnSawPublish(seen, newer) {
				fmt.Println(midTurnHeldFailure)
			}
			t.Fatalf("no stored Envoy publish within %s; claim state=%s pending=%+v publishes=%+v", midTurnPublishWindow, held.State, held.Pending, seen)
		}
		frames := readMidTurnFrames(t, rpcLog)
		if published.At.Before(asked) || published.Holder != pane.Session || published.DeliveryID == "" || published.Replaces != original ||
			midTurnBoundary(t, frames, toolID) != len(frames) {
			t.Fatalf("publish %+v did not replace %s for session %s before the tool returned", published, original, pane.Session)
		}
		if traffic != nil {
			if published.DeliveryID != owed {
				t.Fatalf("the listener stored %s, want the outbox's task %s", published.DeliveryID, owed)
			}
			held := midTurnClaim(t, &r, token)
			if d := held.Pending; d == nil || d.ID != owed || !d.PhaseAssignment || d.SendFailures != 0 {
				t.Fatalf("the implementer's owed phase delivery did not publish without a refusal: %+v", d)
			}
			r.await("the working sibling to receive another message", midTurnPublishWindow, func() bool {
				return traffic.receipts.Load() > earlierTraffic
			})
			traffic.requireWorking(t, &r, earlierTraffic)
		}
		r.note("the listener stored delivery %s to notifications.role.%s for session %s as %s, %s after the request, before the tool returned",
			published.DeliveryID, token, published.Holder, published.EventID, published.At.Sub(asked).Round(time.Millisecond))
	})

	var completedPhase supervise.PhaseCompletion
	r.step("card-at-next-step", func() {
		writeProofFile(t, releaseTool, "release\n")
		select {
		case <-nextAnswer.arrived:
		case <-time.After(time.Minute):
			t.Fatal("the model saw no request carrying the slow tool's result")
		}
		if traffic != nil {
			traffic.requireWorking(t, &r, 0)
			if trace, err := os.ReadFile(rpcLog); err != nil {
				t.Fatal(err)
			} else if bytes.Contains(trace, []byte("Agent is already processing")) {
				t.Fatal("the pane refused a prompt as busy instead of queuing the owed task")
			}
		}
		if !readNewer {
			t.Fatal("the first model request with the tool result did not carry the newer task")
		}
		r.await("the matching card frame and confirmed delivery row", 10*time.Second, func() bool {
			frames := readMidTurnFrames(t, rpcLog)
			from := midTurnBoundary(t, frames, toolID)
			if from == len(frames) {
				return false
			}
			if frames[from].Type != "message_end" || frames[from].Message.Role != "toolResult" || frames[from].Message.ToolCallID != toolID {
				t.Fatalf("the next boundary of tool %q is %s, want its result", toolID, frames[from].Type)
			}
			if midTurnFrameIndex(frames[:from], func(f midTurnFrame) bool { return f.isCard(published.EventID) }) >= 0 {
				t.Fatal("the newer task's card was written before the slow tool's result")
			}
			card := midTurnFrameIndex(frames[from+1:], func(f midTurnFrame) bool { return f.isCard(published.EventID) })
			if midTurnFrameIndex(frames[from+1:], midTurnRunBoundary) >= 0 {
				t.Fatal("the run ended or another run began before the held answer")
			}
			if card < 0 {
				return false
			}
			held := midTurnClaim(t, &r, token)
			if d := held.Pending; held.Session == pane.Session && held.State == supervise.StateWorking && d != nil &&
				d.ID == published.DeliveryID && !d.ConfirmedAt.IsZero() && !d.Ran {
				// Only a successful Envoy send reaches this step. The prompt-only schema
				// does not have event_id, but it must reach and fail the publish step above.
				var eventID string
				err := r.st.Pool().QueryRow(t.Context(), `select event_id from pending_task_deliveries
					where claim_token = $1 and delivery_id = $2`, string(token), d.ID).Scan(&eventID)
				if err != nil || eventID != published.EventID {
					t.Fatalf("read confirmed delivery %s: event ID = %q, want %q (error: %v)", d.ID, eventID, published.EventID, err)
				}
				if withSibling {
					completedPhase = supervise.PhaseCompletion{Session: held.Session, Generation: d.Generation,
						Phase: d.Phase, PlanTask: d.PlanTask, Entry: d.PhaseAssignmentEntry, Revision: d.PhaseAssignmentRevision}
				}
				r.note("RPC line %d: tool result; line %d: message_end of envoy-message %s in that run; row %s is confirmed and has not run",
					frames[from].line, frames[from+1+card].line, eventID, d.ID)
				return true
			}
			return false
		})
	})

	r.step("settled-at-run-end", func() {
		if withSibling {
			logMark = r.daemon.count()
		}
		nextAnswer.let()
		var ended *loggedRecord
		r.await("the daemon's terminal run log and retirement of the delivery row", 30*time.Second, func() bool {
			ended = r.daemon.firstAfter(logMark, func(line loggedRecord) bool {
				return streamTurnEnded(token)(line) && line.Attrs["endRead"] != false && line.Attrs["turnContinues"] != true
			})
			if ended == nil {
				return false
			}
			delivery := ended.Attrs["delivery"]
			if delivery != published.DeliveryID && (!withSibling || delivery != nil) {
				t.Fatalf("the first terminal end after the newer task names delivery %v, want %s", ended.Attrs["delivery"], published.DeliveryID)
			}
			held := midTurnClaim(t, &r, token)
			return held.Pending == nil && held.State == supervise.StateIdle && held.Session == pane.Session &&
				(!withSibling || held.CompletedPhase == completedPhase)
		})
		frames := readMidTurnFrames(t, rpcLog)
		result := midTurnBoundary(t, frames, toolID)
		if result >= len(frames) || frames[result].Type != "message_end" || frames[result].Message.ToolCallID != toolID {
			t.Fatalf("the pane transcript lost tool %s's result", toolID)
		}
		following := frames[result+1:]
		card := midTurnFrameIndex(following, func(f midTurnFrame) bool { return f.isCard(published.EventID) })
		end := midTurnFrameIndex(following, midTurnRunBoundary)
		// The workflow can ask the agent to continue the turn if the phase is still open.
		// That run has no new task and its terminal log need not repeat the delivery ID.
		if withSibling && end > card && card >= 0 && following[end].Type == "agent_start" {
			next := midTurnFrameIndex(following[end+1:], midTurnRunBoundary)
			if next >= 0 && midTurnFrameIndex(following[end+1:end+1+next], func(f midTurnFrame) bool {
				return f.Type == "message_end" && f.Message.Role == "custom" && f.Message.CustomType == "session-stop-continuation"
			}) >= 0 {
				end += next + 1
			}
		}
		if card < 0 || end <= card || following[end].Type != "agent_end" ||
			(following[end].IsTerminal != nil && !*following[end].IsTerminal) {
			t.Fatalf("no terminal agent_end in the card's turn after %s (card index %d; boundary index %d)", published.EventID, card, end)
		}
		if withSibling {
			r.note("RPC line %d: terminal agent_end; the same idle session no longer holds %s and records completion of phase entry %d",
				following[end].line, published.DeliveryID, completedPhase.Entry)
		} else {
			r.note("RPC line %d: terminal agent_end; daemon log %q names delivery %s; the idle claim's store row no longer joins a pending delivery",
				following[end].line, ended.Message, published.DeliveryID)
		}
		if n := len(r.rt.LaunchesOf(token)); n != 1 {
			t.Fatalf("the proof used %d launches of %s, want one", n, token)
		}
	})
}

func seedMidTurnClaim(t *testing.T, r *liveProof, board string, withSibling bool) (claim.Token, claim.Token, string) {
	t.Helper()
	client := &http.Client{Timeout: 30 * time.Second}
	person := func(method, path string, body, into any) {
		t.Helper()
		status, answer, err := dispatchExchange(client, board, method, path, body, dispatchUser("smoke"))
		if err != nil {
			t.Fatal(err)
		}
		if refused := dispatchRefused(method, path, 0, status, answer); refused != "" {
			t.Fatal(refused)
		}
		if into != nil {
			if err := json.Unmarshal(answer, into); err != nil {
				t.Fatalf("decode %s %s: %v", method, path, err)
			}
		}
	}
	const title = "A newer task arrives while the target's tool runs"
	var issue createdIssue
	person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Mid-turn task"}, nil)
	person(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": title, "repo": liveRepo, "force": true}, &issue)
	if issue.Key == "" {
		t.Fatal("scratch Dispatch created no issue key")
	}
	person(http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, &issue)
	role, at := claim.RoleArchitect, phase.Accepting
	if withSibling {
		role, at = claim.RoleImplementer, phase.Implementing
	}
	ctx := t.Context()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: issue.Key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: issue.Key,
			Project: r.cfg.Project, Title: title, Phase: at, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: issue.Rank, LastDispatchSeq: issue.LastSeq, HandedOver: true,
		}, at); err != nil {
			return err
		}
		return r.admit(ctx, tx, issue.Key)
	}); err != nil {
		t.Fatalf("seed issue %s: %v", issue.Key, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, issue.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	target := admitMidTurnPane(t, r, issue.Key, role)
	var sibling claim.Token
	if withSibling {
		sibling = admitMidTurnPane(t, r, issue.Key, claim.RoleArchitect)
		if err := r.st.PutDelivery(ctx, target, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: "Initial implementation task.",
			Generation: 1, Phase: at, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("seed the implementer's startup task: %v", err)
		}
	}
	return target, sibling, issue.Key
}

func admitMidTurnPane(t *testing.T, r *liveProof, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.AdmitClaim(t.Context(), supervise.Claim{
		Token: token, Project: r.project, Tree: issue, Issue: issue, Role: role,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("seeded-" + randomSuffix(t)), ServingGeneration: 1,
	}); err != nil {
		t.Fatal(err)
	}
	writePrompt(t, r.cfg, token)
	return token
}

// A tool that the pane itself runs lets the proof hold a step without Bash's automatic
// backgrounding on queued messages. It returns only after release and an aside reaches the
// host's aside queue, which hasPendingMessages does not count. The RPC trace identifies the card.
func midTurnPaneLauncher(t *testing.T, omp, work, rpcLog, started, release string) string {
	t.Helper()
	extension := filepath.Join(work, "hold-for-task.ts")
	writeProofFile(t, extension, fmt.Sprintf(`import { existsSync, writeFileSync } from "node:fs";
import { AgentRegistry } from "@oh-my-pi/pi-coding-agent";
export default function (pi) {
  pi.registerTool({
    name: %q,
    label: "Hold a proof step",
    description: "Wait for the proof to give this pane a newer task",
    parameters: pi.zod.object({ i: pi.zod.string().optional() }),
    execute: async (id, _input, signal, _update, ctx) => {
      const sessionID = ctx.sessionManager.getSessionId();
      const agent = AgentRegistry.global().list()
        .find((ref) => ref.session?.sessionManager.getSessionId() === sessionID)?.session?.agent;
      if (!agent?.hasQueuedAsides) throw new Error("the pane exposes no aside queue");
      writeFileSync(%q, id);
      const deadline = Date.now() + 60_000;
      while (!existsSync(%q) || !agent.hasQueuedAsides()) {
        if (signal?.aborted || Date.now() >= deadline) throw new Error("the held tool was not released with an aside queued");
        await Bun.sleep(20);
      }
      return { content: [{ type: "text", text: %q }], details: {} };
    },
  });
}
`, midTurnTool, started, release, midTurnResult))
	// The shim receives the same bytes as without the tap; no test-written frame enters its stream.
	launcher := filepath.Join(work, "record-pane-rpc")
	script := fmt.Sprintf("#!/usr/bin/env bash\nset -o pipefail\n%s --extension %s \"$@\" | tee -a %s\n",
		shellprefix.Word(omp), shellprefix.Word(extension), shellprefix.Word(rpcLog))
	if err := os.WriteFile(launcher, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return launcher
}

func midTurnClaim(t *testing.T, r *liveAgentProof, token claim.Token) supervise.Claim {
	t.Helper()
	held, ok, err := r.st.ReadClaim(t.Context(), token)
	if err != nil || !ok {
		t.Fatalf("read claim %s from the store: found=%t err=%v", token, ok, err)
	}
	return held
}

func midTurnSawPublish(tasks []paneTask, text string) bool {
	for _, task := range tasks {
		if strings.Contains(task.Message, text) {
			return true
		}
	}
	return false
}

type midTurnFrame struct {
	line       int
	Type       string `json:"type"`
	ToolCallID string `json:"toolCallId"`
	IsTerminal *bool  `json:"isTerminal"`
	Message    struct {
		Role       string `json:"role"`
		CustomType string `json:"customType"`
		ToolCallID string `json:"toolCallId"`
		Details    struct {
			EventID string `json:"event_id"`
		} `json:"details"`
	} `json:"message"`
}

func (f midTurnFrame) isCard(eventID string) bool {
	return f.Type == "message_end" && f.Message.Role == "custom" && f.Message.CustomType == "envoy-message" && f.Message.Details.EventID == eventID
}

func readMidTurnFrames(t *testing.T, path string) []midTurnFrame {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var frames []midTurnFrame
	// tee may be writing the last line while the proof reads; never interpret a partial frame.
	for line := 1; ; line++ {
		raw, rest, complete := bytes.Cut(body, []byte{'\n'})
		if !complete {
			return frames
		}
		body = rest
		var f midTurnFrame
		// Extract the message shape only for message_end: some other frame types use a string
		// under the same key.
		var kind struct{ Type string }
		if err := json.Unmarshal(raw, &kind); err != nil {
			t.Fatalf("decode pane RPC line %d: %v", line, err)
		}
		switch kind.Type {
		case "agent_start", "agent_end", "tool_execution_start", "message_end":
			if err := json.Unmarshal(raw, &f); err != nil {
				t.Fatalf("decode pane RPC %s at line %d: %v", kind.Type, line, err)
			}
			f.line = line
			frames = append(frames, f)
		}
	}
}

func midTurnFrameIndex(frames []midTurnFrame, matches func(midTurnFrame) bool) int {
	for i, f := range frames {
		if matches(f) {
			return i
		}
	}
	return -1
}

func midTurnRunBoundary(f midTurnFrame) bool { return f.Type == "agent_start" || f.Type == "agent_end" }

// Return the tool's result or the first run boundary after the call started, whichever comes first.
func midTurnBoundary(t *testing.T, frames []midTurnFrame, id string) int {
	t.Helper()
	start := midTurnFrameIndex(frames, func(f midTurnFrame) bool { return f.Type == "tool_execution_start" && f.ToolCallID == id })
	if start < 0 {
		t.Fatalf("the RPC transcript has no start of tool %s", id)
	}
	for i := start + 1; i < len(frames); i++ {
		f := frames[i]
		if midTurnRunBoundary(f) || (f.Type == "message_end" && f.Message.Role == "toolResult" && f.Message.ToolCallID == id) {
			return i
		}
	}
	return len(frames)
}
