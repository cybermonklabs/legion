//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSingleNodeTwoMergesLive(t *testing.T) {
	unknown := singleNodeVerdict(t, "two-merges")
	inputs := singleNodeTestInputs(t, "two-merges")
	positive := inputs.Expect == "two-merges"
	instructions := singleNodeWorkInstructions
	if positive {
		instructions += singleNodeRestartInstructions
	}
	r, _ := singleNodeRig(t, positive, deliveryRigOptions{Instructions: instructions, AdmissionCap: inputs.AdmissionCap})
	if positive {
		t.Log("== dispatch-app-installation")
		// The absent repository has the fixture's own owner, as in the script, so a lookup keyed
		// by owner alone would report it installed and fail here.
		owner, _, _ := strings.Cut(r.repository, "/")
		for _, probe := range []struct {
			repo      string
			installed bool
		}{{owner + "/" + strings.ToLower(r.project) + "-outside-fixture", false}, {r.repository, true}} {
			var result struct{ Installed *bool }
			_, err := r.dispatchRead(t.Context(), "/api/v2/repositories/"+probe.repo+"/app-installation", &result)
			if err != nil || result.Installed == nil || *result.Installed != probe.installed {
				t.Fatalf("Dispatch installation lookup for %s did not report installed=%t: %v", probe.repo, probe.installed, err)
			}
		}
		t.Log("ok: dispatch-app-installation")
	}
	r.requireModel()
	dsn := singleNodeCounterInstall(r, r.daemonDSN)
	t.Log("== two-merges")
	plan := singleNodeRefusedPlan
	if positive {
		plan = singleNodeMergePlan
	}
	run := newSingleNodeRun(r, "two-merges", singleNodeMergeSpec, plan+singleNodeFollowRole, singleNodeMergeVerification)
	started := time.Now().UTC()
	run.must("start")
	run.evidence("started-at", []byte(started.Format(time.RFC3339Nano)+"\n"))
	run.must("watch", "--until-role", "architect", "--timeout", "600")
	var answer string
	var failedArchitect bool
	if err := singleNodeAwait(r.ctx(), 20*time.Minute, func(ctx context.Context) error {
		claims, _, err := r.claimsList(ctx)
		if err != nil {
			return err
		}
		for _, claim := range claims {
			if claim.Issue == run.issue && claim.Role == "architect" && claim.State == "failed to start" {
				failedArchitect = true
				return nil
			}
		}
		for i := len(claims) - 1; i >= 0; i-- {
			claim := claims[i]
			if claim.Issue != run.issue || claim.Role != "architect" || claim.SessionFile == "" {
				continue
			}
			text, found, err := singleNodePlanAnswer(claim.SessionFile)
			if err != nil {
				return err
			}
			if found {
				answer = text
				return nil
			}
			break
		}
		return errors.New("no register_plan answer in the architect's session file")
	}); err != nil {
		t.Fatal(err)
	}
	if failedArchitect {
		t.Fatalf("daemon gave up %s's architect before register_plan answered", run.issue)
	}
	run.evidence("register-plan-answer.txt", []byte(answer+"\n"))
	refused := strings.Contains(answer, "PLAN_REFUSED") || strings.Contains(answer, "refused this plan")
	var watchErr error
	if positive && !refused {
		run.evidence("selected-plan.json", run.must("watch", "--until-plan", "--timeout", "60"))
		deadline := time.Now().Add(90 * time.Minute)
		singleNodeRestartBetweenMerges(run)
		remaining := time.Until(deadline)
		if remaining <= time.Second {
			watchErr = errors.New("the 90-minute watch for done expired during restart")
		} else {
			out, err := run.runner(r.ctx(), "watch", "--until", "done", "--timeout", strconv.Itoa(int(remaining.Seconds())))
			if err == nil {
				run.evidence("done.json", out)
			}
			watchErr = err
		}
		if watchErr == nil {
			if err := singleNodeAwait(r.ctx(), 5*time.Minute, run.bothTaskRetros); err != nil {
				t.Logf("capturing incomplete retro records: %v", err)
			}
		}
	}
	ended := time.Now().UTC()
	run.evidence("ended-at", []byte(ended.Format(time.RFC3339Nano)+"\n"))
	capture := run.capture()
	// The script only noted this count (its count_writes ended in || true), so a failed count
	// is logged here, not fatal; the counter-control scenario is the one that judges counts.
	if _, err := singleNodeCount(r, dsn, "two-merges", r.repository, run.issue, started, ended, "--steps-file", filepath.Join(capture, "steps.json")); err != nil {
		t.Logf("the daemon's writes in the run: %v", err)
	}
	if !positive {
		if !refused || !strings.Contains(answer, "tasks that merge") {
			t.Fatalf("register_plan did not refuse the two merging tasks: %s", answer)
		}
		var steps singleNodeSteps
		if data, err := os.ReadFile(filepath.Join(capture, "steps.json")); err != nil || json.Unmarshal(data, &steps) != nil || steps.Issue != run.issue || steps.Tasks == nil {
			unknown("the capture has no readable Dispatch steps for the refused plan")
		}
		for _, task := range steps.Tasks {
			if task.Document != nil {
				t.Fatalf("register_plan refused the plan, but task %q has document %+v", task.Task, task.Document)
			}
		}
		var inventory struct {
			Branches []string
			Pulls    []int
		}
		if err := singleNodeReadJSON(filepath.Join(capture, "inventory.json"), &inventory); err != nil {
			t.Fatalf("refused plan has no readable GitHub inventory: %v", err)
		}
		if len(inventory.Branches) == 0 || inventory.Pulls == nil || len(inventory.Pulls) != 0 {
			t.Fatalf("the refused plan has a pull request or its GitHub inventory is incomplete: %+v", inventory)
		}
		t.Log("ok: the rejected plan stayed unselected, and GitHub lists no pull requests for the run's branches")
		return
	}
	if refused {
		t.Fatalf("register_plan refused the two merging tasks: %s", answer)
	}
	judgeArgs := []string{"--repo", r.repository, "--capture", capture,
		"--restart", filepath.Join(run.dir, "daemon-restart.json"), "--sessions", r.sessionDir}
	control, err := singleNodeBun(t.Context(), r, "several-merges-judge.ts", append(judgeArgs, "--drop-merge", "left")...).CombinedOutput()
	run.evidence("judge-one-merge-control.txt", control)
	line := singleNodeLastLine(control)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.HasPrefix(line, "FAIL: expected two merges into ") || !strings.HasSuffix(line, "; observed 1") {
		t.Fatalf("drop-merge left control did not reject one observed merge: %v\n%s", err, control)
	}
	t.Logf("ok: drop-merge left control: %s", line)
	judged, err := singleNodeBun(t.Context(), r, "several-merges-judge.ts", judgeArgs...).CombinedOutput()
	run.evidence("judge.txt", judged)
	line = singleNodeLastLine(judged)
	if errors.As(err, &exit) && exit.ExitCode() == 2 && strings.HasPrefix(line, "UNKNOWN:") {
		unknown(line)
	}
	if err != nil || !strings.HasPrefix(line, "PASS:") {
		t.Fatalf("two-merges judge: %v\n%s", err, judged)
	}
	t.Logf("%s", judged)
	if watchErr != nil {
		t.Fatalf("issue did not reach done during the bounded watch: %v", watchErr)
	}
	var pulls []singleNodePull
	if raw, err := os.ReadFile(filepath.Join(capture, "prs.json")); err != nil || json.Unmarshal(raw, &pulls) != nil || len(pulls) != 2 {
		unknown("the capture does not identify both merged pull requests")
	}
	if err := singleNodeAwait(r.ctx(), time.Minute, func(context.Context) error {
		return singleNodeMergeDeliveries(r, pulls)
	}); err != nil {
		t.Fatal(err)
	}
	t.Log("ok: listener accepted both merged pull_request deliveries")
}

func singleNodeLastLine(body []byte) string {
	text := strings.TrimSpace(string(body))
	return text[strings.LastIndexByte(text, '\n')+1:]
}

func (run singleNodeRun) bothTaskRetros(ctx context.Context) error {
	tasks, _, err := run.r.dispatchSteps(ctx, run.issue)
	if err != nil {
		return err
	}
	passed := map[string]bool{}
	for _, task := range tasks {
		for _, step := range task.Steps {
			if step.Kind == "retro" && step.Result == "passed" {
				passed[singleNodeTask(task.Task)] = true
			}
		}
	}
	if !passed["left"] || !passed["right"] {
		return fmt.Errorf("Dispatch does not record both task retros passed: %v", passed)
	}
	return nil
}

func singleNodeRestartBetweenMerges(run singleNodeRun) {
	r, t := run.r, run.r.t
	t.Helper()
	var left singleNodePull
	if err := singleNodeAwait(r.ctx(), 20*time.Minute, func(ctx context.Context) error {
		tasks, _, err := r.dispatchSteps(ctx, run.issue)
		if err != nil {
			return err
		}
		var numbers []int
		followStarted := false
		for _, task := range tasks {
			for _, step := range task.Steps {
				switch {
				case task.Task == "follow" && step.Kind == "step" && step.Role == "follow-check" && step.StartedAt != nil && !step.StartedAt.IsZero():
					followStarted = true
				case singleNodeTask(task.Task) == "left" && step.Kind == "merge" && step.Role == "merger" && step.Result == "passed" && step.PullRequest != nil && *step.PullRequest > 0:
					numbers = append(numbers, *step.PullRequest)
				}
			}
		}
		if !followStarted || len(numbers) != 1 {
			return fmt.Errorf("Dispatch has follow started=%t and left passed merger pull requests %v", followStarted, numbers)
		}
		if err := singleNodeGitHub(ctx, r, http.MethodGet, fmt.Sprintf("/pulls/%d", numbers[0]), nil, &left); err != nil {
			return err
		}
		if !left.Merged || left.MergeCommitSHA == "" || left.MergedAt.IsZero() {
			return fmt.Errorf("GitHub does not show #%d merged at a known time", numbers[0])
		}
		return nil
	}); err != nil {
		t.Fatalf("GitHub left merge and Dispatch follow-check start: %v", err)
	}
	old := r.daemonCmd
	keeper, err := r.daemonSocket.Stat()
	if err != nil {
		t.Fatalf("read original daemon listening socket: %v", err)
	}
	if err := singleNodeWaitAfterMerge(t.Context(), left.MergedAt); err != nil {
		t.Fatal(err)
	}
	r.stopDaemon()
	stopped := time.Now().UTC()
	if old.ProcessState == nil || !old.ProcessState.Success() {
		t.Fatalf("daemon PID %d did not exit cleanly after SIGTERM: %v", old.Process.Pid, old.ProcessState)
	}
	if err := singleNodeHeldOnlyBy(keeper, os.Getpid()); err != nil {
		t.Fatalf("the test, which keeps the daemon's listening socket, did not hold it alone after daemon PID %d exited: %v", old.Process.Pid, err)
	}
	started := time.Now().UTC()
	r.startDaemon()
	healthy := time.Now().UTC()
	replacement := r.daemonCmd.Process.Pid
	if replacement == old.Process.Pid {
		t.Fatalf("daemon restart reused PID %d", replacement)
	}
	if err := singleNodeHeldOnlyBy(keeper, os.Getpid(), replacement); err != nil {
		t.Fatalf("the kept listening socket was not held by the restarted daemon PID %d and the test alone: %v", replacement, err)
	}
	r.evidenceJSON(filepath.Join("runs", filepath.Base(run.dir), "daemon-restart.json"), map[string]any{
		"leftPull": left.Number, "leftMergedAt": left.MergedAt, "beforePid": old.Process.Pid,
		"afterPid": replacement, "port": r.daemonPort, "stoppedAt": stopped, "startedAt": started, "healthyAt": healthy,
	})
	writeProofFile(t, filepath.Join(r.work, "several-merges-restart-ready"), "")
}

func singleNodeWaitAfterMerge(ctx context.Context, merged time.Time) error {
	timer := time.NewTimer(time.Until(merged.Add(time.Second)))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func singleNodeMergeDeliveries(r *deliveryRig, pulls []singleNodePull) error {
	matched := make(map[int]string)
	for _, d := range r.hub.Deliveries() {
		if d.Event != "pull_request" || d.Action != "closed" || d.Status < 200 || d.Status >= 300 || d.Error != "" {
			continue
		}
		var payload struct {
			Pull singleNodePull `json:"pull_request"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
		}
		if err := json.Unmarshal(d.Payload, &payload); err != nil {
			return fmt.Errorf("read Hub merge delivery %s: %w", d.ID, err)
		}
		if payload.Pull.Merged && payload.Repo.FullName == r.repository {
			matched[payload.Pull.Number] = payload.Pull.Head.SHA
		}
	}
	for _, pull := range pulls {
		if pull.Number < 1 || pull.Head.SHA == "" || matched[pull.Number] != pull.Head.SHA {
			return fmt.Errorf("no accepted merged pull_request delivery for pull %d head %s", pull.Number, pull.Head.SHA)
		}
	}
	return nil
}

const singleNodeWorkInstructions = `# Single-node acceptance run

Use only the supplied plan-md and verification-md, both version 1. The design gate is off.
For the architect: read plan-md version 1 and register it unchanged with the legion tool's register_plan. If refused, say so and stop: do nothing more on the issue. Once the plan registers, carry on as your role says. The spec needs no approval, and there is nothing to register for it: Dispatch reads the approval of the issue's documents itself.
For every role: do your work on your issue's own branches of acme/single-node. Do not set the issue to done or ask anyone to close it. Report your own work through Legion and let its workflow and Dispatch close the issue.
For timing, left's reviewer reports completion once GitHub shows the open ready pull request titled "test: right <issue key>". The right implementer opens that pull request and stays in implementation until GitHub's default branch serves the left file and Dispatch records a start time for follow's follow-check step. Read the start with dispatch steps --issue <issue key>. Bound the wait to 15 minutes and report if either observation is missing.
`

const singleNodeRestartInstructions = "The driver also restarts the daemon after left's merge and follow's start. The right implementer must wait using `timeout 900 bash -c 'until [ -f \"$LEGION_E2E_RUN/several-merges-restart-ready\" ]; do sleep 1; done'`. Only report completion if that command succeeds and the other observations hold. Do not create the file.\n"

const singleNodeMergeSpec = "# Fixture work in two merges\n\nAdd left.txt and right.txt under `runs/<this issue's key>/` in acme/single-node, each holding its own name and the issue's key. Review and merge each change in its own pull request into the default branch. Deliver left while right is still running. After left merges, independently verify its contents without changing the repository or opening a pull request.\n"

const singleNodeRefusedPlan = `:::plan_task{#left steps="implementer reviewer" merges="true"}
Add runs/{{ISSUE}}/left.txt holding the one line left {{ISSUE}}, push it and open a pull request titled test: left {{ISSUE}} against the default branch. Put Dispatch: {{ISSUE}} in its body.
:::

:::plan_task{#right steps="implementer reviewer" merges="true"}
Add runs/{{ISSUE}}/right.txt holding the one line right {{ISSUE}}, push it and open a ready pull request titled test: right {{ISSUE}} against the default branch. Put Dispatch: {{ISSUE}} in its body.
:::

:::plan_task{#follow needs="dispatch://{{ISSUE}}/artifact/plan-md#b-left" steps="follow-check" merges="false"}
Verify the delivered left file without creating a commit, pushing, or opening a pull request.
:::
`

const singleNodeMergePlan = `:::plan_task{#left role="implementer" merges="true"}
Add runs/{{ISSUE}}/left.txt holding the one line left {{ISSUE}}, push it and open a pull request titled test: left {{ISSUE}} against the default branch. Put Dispatch: {{ISSUE}} in its body.
:::

:::plan_task{#left-review role="reviewer" needs="dispatch://{{ISSUE}}/artifact/plan-md#b-left" attests="dispatch://{{ISSUE}}/artifact/plan-md#b-left"}
Review the work of left at its pull request's head.
:::

:::plan_task{#right role="implementer" merges="true"}
Add runs/{{ISSUE}}/right.txt holding the one line right {{ISSUE}}, push it and open a ready pull request titled test: right {{ISSUE}} against the default branch. Put Dispatch: {{ISSUE}} in its body.
:::

:::plan_task{#right-review role="reviewer" needs="dispatch://{{ISSUE}}/artifact/plan-md#b-right" attests="dispatch://{{ISSUE}}/artifact/plan-md#b-right"}
Review the work of right at its pull request's head.
:::

:::plan_task{#follow role="follow-check" needs="dispatch://{{ISSUE}}/artifact/plan-md#b-left" merges="false"}
Verify the delivered left file without creating a commit, pushing, or opening a pull request.
:::
`

const singleNodeFollowRole = `
:::plan_role{#follow-check type="design" model=""}
Use GitHub read commands on the issue's repository. Find the merged test: left {{ISSUE}} pull request and its full merge commit on the default branch. At that commit, check that runs/{{ISSUE}}/left.txt contains only left {{ISSUE}}. Make no Git or GitHub writes. Call handoff_complete with the command and observation in summary, the actual verdict (pass or fail), and report as JSON text with head set to the commit you checked. If the brief gives you a prepared task copy instead, check that copy and omit report.
:::
`

const singleNodeMergeVerification = `# Verification

:::check{#files-on-main run="At the default-branch merge commit named by your production check, read the files required for that merge from GitHub." when="after_merge"}
For the left merge's look, verify that runs/{{ISSUE}}/left.txt contains only left {{ISSUE}}. Use the left merge's first parent as the negative control: it does not contain the left file. Record files-on-main at the left merge's full commit SHA. Do not wait for, require, or record a failure for the right file on this look.

For the right merge's look, verify that runs/{{ISSUE}}/left.txt contains only left {{ISSUE}} and runs/{{ISSUE}}/right.txt contains only right {{ISSUE}}. Record files-on-main at the right merge's full commit SHA. As the negative control, run this two-file check at the preceding left merge commit and verify that it rejects the missing right file. This control is not a failed result for the left look.
:::
`
