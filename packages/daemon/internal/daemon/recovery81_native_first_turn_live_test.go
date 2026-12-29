//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // startRig restores the operator's environment for this run.
func TestTwoNativeWorkersStartInTheirSelectedWorkspacesLive(t *testing.T) {
	const script = "scripts/e2e/recovery81-native-first-turn-job.sh"
	const title = "Native task startup before any recorded worker"
	r := startRig(t, rigOptions{script: script, model: rigModelStandin, dispatch: true, withoutDesignGate: true})
	if r.listener == nil || r.standin == nil {
		t.Fatal("the first-turn proof requires the local Envoy Listener and a held model response")
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": title}, nil)
	client := firstMessageTaskClient(t, r, r.scratch.base)
	if r.cfg.DispatchTokenFile == "" {
		t.Fatal("the daemon must have its startup token before boot")
	}
	if info, err := os.Stat(r.cfg.DispatchTokenFile); err != nil || info.Size() == 0 {
		t.Fatalf("the startup credential file is missing or empty: %v", err)
	}
	type start struct {
		issue, task, heading string
		worker               claim.Token
		before               dispatch.WorkflowSnapshot
	}
	var seeded []start
	for i, title := range []string{"Render the invoice totals", "Index the release notes"} {
		issue := firstMessageIssue(t, r, title, true)
		seedFirstMessageTasks(t, r, client, issue, firstMessageLiveRepository, false)
		worker := r.token(issue, claim.RoleImplementer)
		assertNoFirstMessageClaim(t, r, worker)

		before, err := client.WorkflowSnapshot(testwait.Context(t), issue)
		if err != nil {
			t.Fatalf("read real Dispatch native tasks before boot: %v", err)
		}
		writeRecoveryNativeFirstTurnEvidence(t, r, fmt.Sprintf("worker-%d-dispatch-before-boot.json", i+1), before)
		var task string
		for _, slot := range before.Tasks {
			if slot.ID != "implementer" || slot.Role != string(claim.RoleImplementer) {
				continue
			}
			if task != "" || slot.Key == "" || !slot.Ready || slot.Attempt != "" {
				t.Fatalf("Dispatch's native implementer before boot = %+v, want one eligible task with no attempt", slot)
			}
			task = slot.Key
		}
		if before.Issue != issue || !before.Open || !before.Labeled || before.Plan == nil || before.PositionalPlan() || task == "" {
			t.Fatalf("Dispatch did not supply the eligible native implementer for %s: %+v", issue, before)
		}
		for _, attempt := range before.Attempts {
			if attempt.TaskKey == task {
				t.Fatalf("the native startup fixture already had a worker attempt before boot: %+v", attempt)
			}
		}
		heading := fmt.Sprintf("Work on task %s of %s as implementer.", task, issue)
		if turns := r.standin.turnsHolding(heading); turns != 0 {
			t.Fatalf("the first-turn observer already saw %d matching requests before boot", turns)
		}
		seeded = append(seeded, start{issue: issue, task: task, heading: heading, worker: worker, before: before})
	}
	if seeded[0].issue == seeded[1].issue || seeded[0].worker == seeded[1].worker {
		t.Fatalf("the two Dispatch tasks did not get separate worker claims: %s and %s", seeded[0].worker, seeded[1].worker)
	}
	serveFirstMessageGitHub(t, r, seeded[0].issue, firstMessageLiveRepository)
	r.standin.holdTurn()
	r.boot()
	if r.rt.conns == nil {
		t.Fatal("the daemon boot did not furnish the worker connection directory")
	}
	var observed []map[string]any
	for i, s := range seeded {
		observed = append(observed, verifyRecoveryNativeStart(t, r, client, s.before, s.issue, s.task, s.heading, s.worker, i+1))
	}
	for _, field := range []string{"issue", "claim", "attempt", "binding", "session", "pid", "workspace"} {
		if observed[0][field] == observed[1][field] {
			t.Fatalf("two starts shared %s: %v", field, observed[0][field])
		}
	}
	for _, s := range seeded {
		if pane := r.rt.current(s.worker); pane == nil || !pane.running() {
			t.Fatalf("worker %s did not stay live until both workers were bound", s.worker)
		}
	}
	writeRecoveryNativeFirstTurnEvidence(t, r, "two-bound-starts.json", observed)
}

func verifyRecoveryNativeStart(t *testing.T, r *rig, client *dispatch.HTTPClient, before dispatch.WorkflowSnapshot,
	issue, task, heading string, worker claim.Token, ordinal int,
) map[string]any {
	t.Helper()
	file := func(name string) string { return fmt.Sprintf("worker-%d-%s", ordinal, name) }

	var current dispatch.WorkflowSnapshot
	var attempt dispatch.WorkflowAttempt
	var launch dispatch.WorkflowLaunch
	t.Cleanup(func() {
		if t.Failed() {
			writeRecoveryNativeFirstTurnEvidence(t, r, file("dispatch-last-snapshot.json"), current)
		}
	})
	r.await("Dispatch to bind the first native implementer launch to a real session", 90*time.Second, func() bool {
		var err error
		current, err = client.WorkflowSnapshot(testwait.Context(t), issue)
		if err != nil {
			t.Fatalf("read real Dispatch native launch after boot: %v", err)
		}
		for _, candidate := range current.Attempts {
			if candidate.TaskKey != task || !candidate.Current || len(candidate.Launches) == 0 || candidate.Launches[0].Session == "" {
				continue
			}
			attempt, launch = candidate, candidate.Launches[0]
			return true
		}
		return false
	})
	if attempt.ID == "" || attempt.TeamRun == "" || attempt.Definition.Role != "implementer" || attempt.PlanID != before.Plan.ID ||
		len(attempt.Launches) != 1 || launch.Number != 1 || launch.Retired || launch.EndedAt != nil {
		t.Fatalf("Dispatch did not confirm the exact initial launch of the selected task: %+v", attempt)
	}
	writeRecoveryNativeFirstTurnEvidence(t, r, file("dispatch-first-launch.json"), current)
	want := claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt.ID, Launch: launch.Number}
	var local store.SavedTaskLaunch
	r.await("the daemon to save the process and session for the exact Dispatch launch", 30*time.Second, func() bool {
		var found bool
		var err error
		local, found, err = r.st.LatestTaskLaunch(testwait.Context(t), issue, task, attempt.ID)
		if err != nil {
			t.Fatalf("read daemon's native launch record: %v", err)
		}
		if !found || local.BindingID == "" || local.ProcessGeneration == 0 || local.Session == "" {
			return false
		}
		if local.TaskLaunch != want || local.Claim != worker || local.TeamRun != attempt.TeamRun || local.Session != launch.Session ||
			(launch.BindingID != "" && local.BindingID != launch.BindingID) {
			t.Fatalf("daemon launch and Dispatch commitment disagree: saved %+v, Dispatch %+v", local, launch)
		}
		return true
	})
	writeRecoveryNativeFirstTurnEvidence(t, r, file("daemon-first-launch.json"), local)
	binding := local.BindingID
	eligible, err := client.TaskLaunchEligible(testwait.Context(t), want, launch.Session, local.TaskLaunchProof)
	if err != nil || !eligible {
		t.Fatalf("Dispatch would not confirm eligibility of its exact task, session and binding: eligible=%t, %v", eligible, err)
	}

	var held api.OperatorClaim
	var pane *localPane
	r.await("the first exact task delivery in an actual implementer model request and live claim", 90*time.Second, func() bool {
		var found bool
		held, found = r.heldClaim(worker)
		pane = r.rt.current(worker)
		if !found || held.Pending == nil || held.Pending.ConfirmedAt == nil || held.Locator == nil || pane == nil || !held.InTurn ||
			r.standin.turnsHolding(heading) == 0 {
			return false
		}
		if held.Session != launch.Session || held.Generation != local.ProcessGeneration || pane.spec.Generation != local.ProcessGeneration ||
			held.Locator.Incarnation != pane.locator.Incarnation || held.Pending.ID != binding || !pane.running() ||
			(local.ProcessLocator != nil && local.ProcessLocator.Incarnation != pane.locator.Incarnation) {
			t.Fatalf("the first native task did not belong to the confirmed process and session: %+v, saved %+v", held, local)
		}
		return true
	})

	r.standin.mu.Lock()
	var matching []string
	for _, body := range r.standin.turnBodies {
		if strings.Contains(body, heading) {
			matching = append(matching, body)
		}
	}
	r.standin.mu.Unlock()
	if len(matching) != 1 {
		t.Fatalf("the actual implementer made %d model requests for its initial task, want one", len(matching))
	}
	writeProofFile(t, filepath.Join(r.evidence, file("first-model-request.json")), matching[0])
	var request messagesRequest
	if err := json.Unmarshal([]byte(matching[0]), &request); err != nil {
		t.Fatalf("decode the worker's actual model request: %v", err)
	}
	turn := blocksText(turnOf(request))
	identity := handoffTaskReport(t, &paneCall{task: turn, input: map[string]any{}})
	if !strings.Contains(turn, heading) || identity == nil || identity.Run != attempt.ID || uint64(identity.Launch) != launch.Number ||
		identity.BindingID != binding || identity.Phase != string(phase.Implementing) || identity.AfterReceipt != "" {
		t.Fatalf("the model's actual first task has wrong identity %+v, want %s launch %d binding %s", identity, attempt.ID, launch.Number, binding)
	}
	turns := r.daemon.matching(func(event loggedRecord) bool {
		return event.Message == "supervise: a turn started" && event.Attrs["claim"] == string(worker)
	})
	if len(turns) != 1 || turns[0].Attrs["delivery"] != binding || fmt.Sprint(turns[0].Attrs["generation"]) != fmt.Sprint(held.Generation) {
		t.Fatalf("the daemon observed the wrong first turn for the confirmed process: %+v", turns)
	}
	assertOneFirstMessageProcess(t, r, worker)
	selected := r.rt.workDir(firstMessageLiveRepository.name, issue)
	actual, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pane.pid))
	if err != nil || actual != selected || pane.cmd.Dir != selected || pane.spec.Repository.String() != firstMessageLiveRepository.name {
		t.Fatalf("worker %s repository %s cwd %q (launcher %q), want selected workspace %q: %v",
			worker, pane.spec.Repository, actual, pane.cmd.Dir, selected, err)
	}
	if pane.spec.BootToken == "" {
		t.Fatalf("worker %s started without its boot token", worker)
	}
	if _, ok := r.rt.conns.Conn(worker); !ok {
		t.Fatalf("worker %s did not register in the real connection directory", worker)
	}
	evidence := map[string]any{
		"workspace": actual, "claim": string(worker), "startup_token_supplied": true, "registered": true,
		"issue": issue, "task_key": task, "attempt": attempt.ID, "launch": launch.Number, "binding": binding,
		"session": launch.Session, "pid": pane.pid, "process_generation": held.Generation, "turn_delivery": turns[0].Attrs["delivery"],
		"worker_turns": len(turns), "model_requests": len(matching), "spawn_count": len(r.rt.LaunchesOf(worker)),
		"model_turn": turn, "daemon_turn": turns[0],
	}
	writeRecoveryNativeFirstTurnEvidence(t, r, file("native-first-turn.json"), evidence)
	t.Logf("native first turn verified: task=%s issue=%s attempt=%s launch=%d session=%s process=%d delivery=%s",
		task, issue, attempt.ID, launch.Number, launch.Session, pane.pid, binding)
	return evidence
}

func writeRecoveryNativeFirstTurnEvidence(t *testing.T, r *rig, name string, v any) {
	t.Helper()
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(r.evidence, name), string(body))
}
