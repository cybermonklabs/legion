//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (l *stepRecordsLive) actualLaunchProfiles() {
	planner, first := l.plannerTakes()
	l.cfg.LaunchFailureLimit = 4
	l.restart()
	l.wantProfileAnswers("after restart", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "rebuilt"})
	release := l.holdResumes(1)
	planner.exit(true)
	refused := l.awaitResumePast(planner.token, first)
	actual := l.awaitResumePast(planner.token, refused)
	l.wantProfileAnswers("a refused try and its held retry", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "rebuilt"})
	l.wantLaunchRows(planner.token, launchAt(first, "rebuilt"))
	release()
	l.relaunchTakes(planner)
	l.wantProfileAnswers("the actual rebuilt launch", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "rebuilt"})
	l.wantLaunchRows(planner.token, launchAt(first, "rebuilt"), launchAt(actual, "rebuilt"))
	planner.exit(true)
	unchanged := l.wantResumedOn(planner)
	l.relaunchTakes(planner)
	l.wantLaunchRows(planner.token, launchAt(first, "rebuilt"), launchAt(actual, "rebuilt"), launchAt(unchanged, "rebuilt"))
	l.finish(planner, "plan", plannedRound, phase.Implementing)
	l.waitPlanningRuns(planningRun{attempt: 1, result: "passed", profile: "rebuilt", calls: 3})
	var output string
	var printed stepsPrinted
	waitRead(l.stepRecordsRig, "the CLI profile of the rebuilt run", "dispatch steps", time.Second, func() (stepsPrinted, error) {
		var code int
		output, code = l.steps()
		if code != 0 {
			return stepsPrinted{}, fmt.Errorf("dispatch steps exits %d: %s", code, output)
		}
		var err error
		printed, err = parseSteps(l.key, output)
		return printed, err
	}, func(read stepsPrinted) error { return holdsRebuiltProfileRun(read.lines) })
	for _, wrong := range []struct {
		attempt int
		profile string
	}{{1, "legacy"}, {1, ""}} {
		control := append([]stepLine(nil), printed.lines...)
		for i := range control {
			if control[i].kind == "step" && control[i].step == 1 && control[i].attempt == wrong.attempt {
				control[i].profile = wrong.profile
			}
		}
		if err := holdsRebuiltProfileRun(control); err == nil {
			l.t.Fatalf("negative control: attempt %d relabeled %s passed", wrong.attempt, wrong.profile)
		}
	}
	l.note("actual immutable launch rows: %v", l.launchRows(planner.token))
	l.note("dispatch steps --issue %s (task head %s):\n%s", l.key, stepRecordsHead, output)
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		path := filepath.Join(filepath.Dir(log), "actual-launch-profile-steps.txt")
		if err := os.WriteFile(path, []byte(output), 0o600); err != nil {
			l.t.Fatal(err)
		}
		l.note("captured actual CLI answer: %s", path)
	}
}

const stepRecordsReaderSession = "ses_step_records_reader"

type stepRecordsLive struct {
	*stepRecordsRig
	root    string
	cliHome string
	reader  string
}

func (l *stepRecordsLive) mintReader(name string) {
	l.t.Helper()
	var minted struct {
		Token string `json:"token"`
	}
	l.person(http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": name}, http.StatusCreated, &minted)
	if minted.Token == "" {
		l.t.Fatal("Dispatch minted the person a personal token with no plaintext")
	}
	l.reader = minted.Token
}

func (l *stepRecordsLive) waitEndedSteps(since time.Time, event string, want []stepWant) {
	l.t.Helper()
	within := fault.BackoffMost + outboxLease
	deadline := since.Add(within)
	var last error
	var lines []stepLine
	if !testwait.Holds(time.Until(deadline), 2*time.Second, func() bool {
		output, code := l.steps()
		if code != 0 {
			last = fmt.Errorf("exit %d: %s", code, output)
			return false
		}
		var parsed stepsPrinted
		if parsed, last = parseSteps(l.key, output); last != nil {
			return false
		}
		lines = parsed.lines
		last = holdsLines(parsed.lines, want, false)
		return last == nil
	}) {
		l.t.Fatalf("`dispatch steps` did not print the expected ended records within %s after %s: %v", within, event, last)
	}
	elapsed := time.Since(since)
	if elapsed > within {
		l.t.Fatalf("`dispatch steps` printed the expected ended records %s after %s, want within %s", elapsed, event, within)
	}
	l.note("`dispatch steps` printed %d ended records %s after %s:", len(want), elapsed.Round(time.Second), event)
	for _, w := range want {
		l.note("  %s", findLine(lines, w).text)
	}
}

func (l *stepRecordsLive) readByIssue() {
	t := l.t
	out, err := l.stepsHoldTen("as the person")
	if err != nil {
		t.Fatalf("`dispatch steps --issue %s` printed\n%s\nand the read does not hold the walk: %v", l.key, out, err)
	}
	l.note("`dispatch steps --issue %s` as the person, exit 0:", l.key)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		l.note("  %s", line)
	}

	read, err := l.readSteps()
	if err != nil {
		t.Fatalf("read the steps of %s: %v", l.key, err)
	}
	failed := read.find("step", 4, 1).ID
	if failed == "" {
		t.Fatalf("GET /api/v1/issues/%s/steps holds no record of step 4 attempt 1", l.key)
	}
	l.deleteNode(failed)
	l.note("control: deleted the failed review's record %s from Dispatch's database (its workflow_nodes row and its workflow_tuples rows)", failed)
	out, err = l.stepsHoldTen("in the control, after the delete,")
	if err == nil {
		t.Fatalf("control: the parse of `dispatch steps --issue %s` passed with the failed review's record deleted:\n%s", l.key, out)
	}
	if missing := lineName(stepRecordsTen[5]); !strings.Contains(err.Error(), missing) {
		t.Fatalf("control: the parse with the failed review's record deleted reports %q, want it to name %q", err, missing)
	}
	l.note("control: the same parse now fails: %v", err)
}

func (l *stepRecordsLive) writerRefused() {
	t := l.t
	id := uuid.NewString()
	startedAt := time.Now().UTC().Format(time.RFC3339)
	write := func(actor string) map[string]any {
		return map[string]any{
			"actor": map[string]string{"kind": "session", "id": actor}, "task": "default", "step": 1, "kind": "step",
			"role": "planner", "type": "planning", "agent": string(l.token(claim.RolePlanner)), "generation": 1,
			"started_at": startedAt,
		}
	}
	shared := &http.Client{Timeout: 10 * time.Second}
	daemon := "legion-daemon:" + l.cfg.Project
	daemonBody := write(daemon)
	for _, attempt := range []struct {
		actor string
		body  map[string]any
	}{
		{"ses_step_agent", write("ses_step_agent")},
		{daemon, daemonBody},
	} {
		status, answer := l.putStep(shared, l.dispatch.token, id, attempt.body)
		if status != http.StatusForbidden || !strings.Contains(string(answer), steprecord.CodeWriter) ||
			(attempt.actor == daemon && !strings.Contains(string(answer), "must prove the daemon session "+daemon)) {
			t.Fatalf("PUT step as %s with shared bearer = %d %s, want 403 %s with session guidance", attempt.actor, status, answer, steprecord.CodeWriter)
		}
		if read, err := l.readSteps(); err != nil || l.holdsID(read, id) {
			t.Fatalf("after the refused write the steps of %s read %v (%v), want no record %s", l.key, read, err, id)
		}
		l.note("shared bearer as %s: %d %s; Dispatch holds no record %s", attempt.actor, status, strings.TrimSpace(string(answer)), id)
	}

	proved := &http.Client{Transport: scratchDaemonProof(t, l.cfg.Project, l.dispatch.base), Timeout: 10 * time.Second}
	status, answer := l.putStep(proved, "", id, daemonBody)
	if status != http.StatusOK {
		t.Fatalf("control: the same PUT with the daemon's own credential as %s = %d %s, want 200", daemon, status, answer)
	}
	if read, err := l.readSteps(); err != nil || !l.holdsID(read, id) {
		t.Fatalf("control: after the daemon's write the steps of %s read %v (%v), want record %s", l.key, read, err, id)
	}
	l.note("control: the same body with the daemon's own credential as %s: %d; the read holds record %s", daemon, status, id)
}

func (l *stepRecordsLive) steps() (string, int) {
	l.t.Helper()
	return l.cli("steps", "--issue", l.key)
}

func (l *stepRecordsLive) cli(args ...string) (string, int) {
	l.t.Helper()
	out, code := l.personsShell().bun(nil, dispatchCLI(l.root), args...)
	return string(out.stdout) + string(out.stderr), code
}

func (l *stepRecordsLive) personsShell() cliShell {
	return cliShell{t: l.t, dir: l.cliHome, session: stepRecordsReaderSession, base: l.dispatch.base, token: l.reader}
}

func (l *stepRecordsLive) stepsHoldTen(when string) (string, error) {
	l.t.Helper()
	out, code := l.steps()
	if code != 0 {
		l.t.Fatalf("`dispatch steps --issue %s` %s exited %d: %s", l.key, when, code, out)
	}
	printed, err := parseSteps(l.key, out)
	if err != nil {
		return out, err
	}
	return out, holdsTen(printed)
}

func (l *stepRecordsLive) putStep(client *http.Client, bearer, id string, body any) (int, []byte) {
	l.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		l.t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPut, l.dispatch.base+"/api/v1/issues/"+l.key+"/steps/"+id, bytes.NewReader(encoded))
	if err != nil {
		l.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := client.Do(request)
	if err != nil {
		l.t.Fatal(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		l.t.Fatal(err)
	}
	return response.StatusCode, answer
}

func (l *stepRecordsLive) holdsID(read stepRecordsRead, id string) bool {
	for _, record := range read.records() {
		if record.ID == id {
			return true
		}
	}
	return false
}
