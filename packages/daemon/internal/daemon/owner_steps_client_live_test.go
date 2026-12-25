//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var clientPlan = []string{"implementer", "tester"}

type ownerStepsClientLive struct {
	*ownerStepsRig
	reads       *stepRecordsLive
	root        string
	bun         string
	oldTree     string
	oldContract int
	home        string
	fixture     fixturegit.Runner
	workspaces  map[string]string
}

var clientHosts = []string{"omp", "claude"}

type clientOutcome struct {
	OK      bool              `json:"ok"`
	Answer  json.RawMessage   `json:"answer"`
	Error   string            `json:"error"`
	Status  int               `json:"status"`
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Methods []string          `json:"methods"`
	Told    []json.RawMessage `json:"told"`
}

func (o clientOutcome) String() string {
	if o.OK {
		return "answered " + string(o.Answer)
	}
	return fmt.Sprintf("threw %s %d %s: %s", o.Error, o.Status, o.Code, o.Message)
}

func heldOlder(outcome clientOutcome, contract int) error {
	if !outcome.OK {
		return fmt.Errorf("it %s; the pinned client's own schema must parse what this daemon serves it", outcome)
	}
	var read struct {
		Issue *struct {
			HoldReason string `json:"holdReason"`
			HeldFrom   string `json:"heldFrom"`
		} `json:"issue"`
		Held []struct {
			Reason string `json:"reason"`
		} `json:"held"`
	}
	if err := json.Unmarshal(outcome.Answer, &read); err != nil {
		return fmt.Errorf("decode its answer %s: %w", outcome.Answer, err)
	}
	if read.Issue == nil || read.Issue.HeldFrom != string(phase.Testing) {
		return fmt.Errorf("it answered %s, want the issue held from testing", outcome.Answer)
	}
	if contract >= api.OwnerPlanContract {
		return nil
	}
	if reason := read.Issue.HoldReason; reason == string(record.HoldTaskStopped) || reason == string(record.HoldForChildren) {
		return fmt.Errorf("it answered %s: holdReason %q arrived at contract %d, which contract %d does not know", outcome.Answer, reason, api.OwnerPlanContract, contract)
	}
	for _, row := range read.Held {
		if row.Reason == string(record.HeldTaskStopped) || row.Reason == "children_before_retro" {
			return fmt.Errorf("it answered %s: the held word %q arrived at contract %d, which contract %d does not know", outcome.Answer, row.Reason, api.OwnerPlanContract, contract)
		}
	}
	return nil
}

func stoppedReportRefused(outcome clientOutcome, issue string) error {
	if err := refused(outcome, http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE"); err != nil {
		return err
	}
	if want := fmt.Sprintf("does not run phase %s of %s", phase.Held, issue); !strings.Contains(outcome.Message, want) {
		return fmt.Errorf("the client %s, want the refusal to say it %s", outcome, want)
	}
	return nil
}

func (l *ownerStepsClientLive) implement() {
	t := l.t
	t.Helper()
	c := l.worker(claim.RoleImplementer)
	c.take()
	l.openPullRequest(c.issue)
	head := l.standing(c.issue)
	if status, answer := l.complete(c, api.HandoffCompleteRequest{
		Summary: "implemented", Commit: head, Report: string(headBody(c.issue, "implement", head)),
	}); status != http.StatusOK {
		t.Fatalf("the implementer's completion of %s = %d %s, want 200", c.issue, status, answer)
	}
	c.endTurn()
	l.waitPhase(phase.Testing)
}

func (l *ownerStepsClientLive) openPullRequest(issue string) int {
	t := l.t
	t.Helper()
	body, err := json.Marshal(map[string]string{"title": issue, "head": claim.IssueBranch(issue), "base": "main", "body": "Dispatch: " + issue})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, l.github.url+"/repos/"+liveRepo+"/pulls", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	status, answer := l.send(request)
	if status != http.StatusCreated {
		t.Fatalf("open %s's pull request = %d %s, want 201", issue, status, answer)
	}
	var opened struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(answer, &opened); err != nil || opened.Number == 0 {
		t.Fatalf("GitHub answered the pull request of %s with %s, no number (%v)", issue, answer, err)
	}
	return opened.Number
}

func (l *ownerStepsClientLive) standing(issue string) string {
	l.t.Helper()
	return l.fixture.Run(l.workspaces[issue], "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id")
}

func (l *ownerStepsClientLive) olderClient() {
	t := l.t
	t.Helper()
	if !api.ContractOrderStamped() {
		t.Fatal("the older client requires the daemon's merge-order stamp")
	}
	const (
		pinnedFloorEntry = 20261218082828
		pinnedContract   = 371
	)
	floor, current := api.DaemonAPIFloor(), api.DaemonAPIVersion()
	if pinnedFloor, ok := api.ContractNumber(pinnedFloorEntry); !ok || floor != pinnedFloor {
		t.Fatalf("daemon API floor is contract %d, not the pinned floor entry %d; pin dispatch_owner_source in MODULE.bazel to the first main commit containing the new floor entry and update the fixture check", floor, pinnedFloorEntry)
	}
	tree := os.Getenv("LEGION_E2E_PREVIOUS_CLIENT")
	if !filepath.IsAbs(tree) {
		t.Fatal("LEGION_E2E_PREVIOUS_CLIENT must name the extracted plugin checkout")
	}
	printed := l.run(tree, "bash", "scripts/daemon-contract.sh")
	contract, err := strconv.Atoi(printed)
	if err != nil || contract != pinnedContract || contract < floor || contract >= current {
		t.Fatalf("pinned client reported contract %q, want contract %d (the first main build at or above floor %d and below daemon contract %d); check dispatch_owner_source in MODULE.bazel", printed, pinnedContract, floor, current)
	}
	l.oldTree, l.oldContract = tree, contract
	l.note("pinned plugin at contract %d, daemon at %d (pod floor %d)", contract, current, floor)
}

func (l *ownerStepsClientLive) run(dir, name string, args ...string) string {
	l.t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		l.t.Fatalf("%s %s in %s: %v; stderr %q", name, strings.Join(args, " "), dir, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func (l *ownerStepsClientLive) client(tree string, c *stepClaimant, call string, args, report map[string]any) clientOutcome {
	t := l.t
	t.Helper()
	request := map[string]any{
		"daemon": l.d.base,
		"claim": map[string]any{"sessionID": c.session, "tree": c.issue, "issue": c.issue, "role": string(c.role),
			"secret": c.secret, "claimToken": string(c.token), "generation": 1},
		"call":  call,
		"args":  args,
		"state": filepath.Join(l.home, "hosts", c.session),
	}
	if report != nil {
		request["report"] = report
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, l.bun, filepath.Join(l.root, "scripts/e2e/owner-steps-client.ts"))
	cmd.WaitDelay = time.Second
	cmd.Dir = l.workspaces[c.issue]
	cmd.Env = append(slices.Clone(l.fixture.Env),
		"ENVOY_CONFIG_FILE="+filepath.Join(l.home, "envoy.json"),
		"DISPATCH_STATE_DIR="+filepath.Join(l.home, "dispatch-state"),
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID="+c.session,
		"DISPATCH_URL="+l.dispatch.base, "DISPATCH_TOKEN="+l.dispatch.token,
		"LEGION_ISSUE="+c.issue, "LEGION_WORKSPACE="+l.workspaces[c.issue],
		"OWNER_STEPS_CLIENT_REQUEST="+string(encoded), "OWNER_STEPS_CLIENT_ROOT="+tree)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bun owner-steps-client.ts %s (client of %s): %v (testwait.Context: %v); stdout %q; stderr %q", call, tree, err, ctx.Err(), out, stderr.String())
	}
	var last string
	for scanner := bufio.NewScanner(bytes.NewReader(out)); scanner.Scan(); {
		if line := strings.TrimSpace(scanner.Text()); strings.HasPrefix(line, "{") {
			last = line
		}
	}
	var outcome clientOutcome
	if err := json.Unmarshal([]byte(last), &outcome); err != nil {
		t.Fatalf("decode what owner-steps-client.ts %s printed, %q: %v (stderr %q)", call, out, err, stderr.String())
	}
	return outcome
}

func (l *ownerStepsClientLive) report(c *stepClaimant) string {
	l.t.Helper()
	word := map[claim.Role]string{claim.RoleTester: "test", claim.RoleImplementer: "implement"}[c.role]
	return string(headBody(c.issue, word, l.standing(c.issue)))
}

func (l *ownerStepsClientLive) olderReport(c *stepClaimant) map[string]any {
	l.t.Helper()
	head := l.standing(c.issue)
	if l.oldContract >= api.DaemonAPIOneCallCompletion() {
		return map[string]any{"commit": head, "report": l.report(c)}
	}
	word := map[claim.Role]string{claim.RoleTester: "test", claim.RoleImplementer: "implement"}[c.role]
	id, version := l.writeHandoffBodyOf(c.issue, c.session, word, string(headBody(c.issue, word, head)))
	return map[string]any{"commit": head, "handoffId": id, "handoffVersion": version}
}

func (l *ownerStepsClientLive) waitHeld(key, reason string) {
	l.t.Helper()
	l.waitPhaseOf(key, phase.Held)
	if got := l.d.state().Issues[key].HoldReason; got != reason {
		l.t.Fatalf("%s stands held for %q, want %q", key, got, reason)
	}
}

func planTaken(outcome clientOutcome, steps []string) error {
	if !outcome.OK {
		return fmt.Errorf("register_plan %s, want 200 with the plan", outcome)
	}
	var answer api.PlanRegisterResponse
	if err := json.Unmarshal(outcome.Answer, &answer); err != nil {
		return fmt.Errorf("decode register_plan's answer %s: %v", outcome.Answer, err)
	}
	if answer.Plan.Version != 1 || len(answer.Plan.Tasks) != 1 || answer.Plan.Tasks[0].ID != "a" || !slices.Equal(answer.Plan.Tasks[0].Steps, steps) {
		return fmt.Errorf("register_plan answered %s, want version 1 with one task a naming %v", outcome.Answer, steps)
	}
	return nil
}

func stopTaken(outcome clientOutcome) error {
	if !outcome.OK || strings.TrimSpace(string(outcome.Answer)) != "{}" {
		return fmt.Errorf("stop_task %s, want 200 {}", outcome)
	}
	return nil
}

func refused(outcome clientOutcome, status int, code string) error {
	if outcome.OK || outcome.Error != "LegionDaemonApiError" || outcome.Status != status || outcome.Code != code {
		return fmt.Errorf("the client %s, want LegionDaemonApiError %d %s", outcome, status, code)
	}
	return nil
}

func toolRefused(outcome clientOutcome, status int, code string) error {
	if outcome.OK || outcome.Status != status || outcome.Code != code {
		return fmt.Errorf("the tool %s, want a refusal %d %s", outcome, status, code)
	}
	return nil
}
