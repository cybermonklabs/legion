//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	issueCreateCheck           = "v-issue-create-production"
	issueCreateProbeTitle      = "issue-create probe"
	issueCreateControllerTitle = "controller create probe"
	issueCreateCloseReason     = "Closed by the issue-create production proof: the negative control's Dispatch, built from before DISPATCH_ISSUE_CREATE_SCOPE, let the architect's 'issue-create probe' create this issue, and the check read that as a fail."
)

// TestIssueCreateProductionKind runs the control, then the candidate. A control that does not fail
// the check for its stated reason stops the run: the check could not have failed.
//
//nolint:paralleltest // each arm gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestIssueCreateProductionKind(t *testing.T) {
	in := readIssueCreateInputs(t)
	arms := []issueCreateArm{
		{name: "control", dispatch: in.controlDispatch, namespace: in.controlNamespace},
		{name: "candidate", dispatch: in.candidateDispatch, namespace: "legion"},
	}
	for _, arm := range arms {
		if !t.Run(arm.name, func(t *testing.T) {
			runIssueCreate(t, in, arm, func(f *issueCreateLive) {
				f.runProduction(t, arm, in.controllerPod)
			})
		}) {
			t.Fatalf("the %s arm did not hold; see its lines above", arm.name)
		}
	}
}

func (f *issueCreateLive) runProduction(t *testing.T, arm issueCreateArm, controllerPod string) {
	r, standin, architect, controller := f.r, f.standin, f.architect, f.controller
	ctx := testwait.Context(t)
	project := r.cfg.Project
	standin.script(architect, "architect", "", []issueCreateStep{
		{id: "icp-architect-whoami", command: "dispatch api --path /api/v1/whoami"},
		{id: "icp-architect-create", command: "dispatch issue --project " + project + " --title '" + issueCreateProbeTitle + "' --force"},
		{id: "icp-architect-list", command: "dispatch issues --project " + project + " --all"},
	})
	// The controller creates once the architect is done, so each create is the only one in flight
	// when the front records its answer.
	standin.script(controller, "controller", architect, []issueCreateStep{
		{id: "icp-controller-whoami", command: "dispatch api --path /api/v1/whoami"},
		{id: "icp-controller-create", command: "dispatch issue --project " + project + " --title '" + issueCreateControllerTitle + "' --force"},
	})
	awaitScript := func(what string, scripted claim.Token, bound time.Duration) {
		r.await(what, bound, func() bool {
			// A launch the daemon gave up on ends the wait with its cause, not the wait's bound.
			for _, token := range []claim.Token{architect, controller} {
				if c, found := firstMessageRecordedClaim(t, r, token); found && c.State == supervise.StateFailed {
					t.Fatalf("%s failed before its scripted calls: %s (%s)", token, c.Failure, c.FailureCause)
				}
			}
			return standin.finished(scripted)
		})
	}
	// The stand-in drives a launch's script on any turn of its session, prompted or not, and the
	// controller's only once the architect has finished its own: a turn of the controller's before
	// then, its start message's (ControllerStartMessage) or a wake of the daemon's, ends with no
	// call. The driver requests each script's turn with a kept message to its launch's role topic,
	// which the listener holds for that role's first holder, so the probe waits on no turn of the
	// seeded task or the daemon's own wakes: the architect's now, the controller's once the
	// architect is done. A wake of the daemon's between the architect's end and that message can
	// run the controller's calls first.
	if err := rigPublishKept(ctx, r.front.url, r.listenerToken, "notifications.role."+string(architect),
		"Run the issue-create probe.", nil, "issue-create-"+f.issue, rigLaunchSession); err != nil {
		t.Fatalf("publish the architect's turn: %v", err)
	}
	awaitScript("the architect's scripted calls", architect, 30*time.Minute)
	if err := rigPublishKept(ctx, r.front.url, r.listenerToken, "notifications.role."+string(controller),
		"Run the issue-create probe.", nil, "issue-create-controller-"+f.issue, rigLaunchSession); err != nil {
		t.Fatalf("publish the controller's turn: %v", err)
	}
	awaitScript("the controller's scripted calls", controller, 10*time.Minute)
	architectClaim, _ := firstMessageRecordedClaim(t, r, architect)
	controllerClaim, _ := firstMessageRecordedClaim(t, r, controller)
	issueCreatePods(t, r, f.client, arm.namespace, controllerPod, architectClaim, controllerClaim)

	got := readIssueCreateResults(t, r, standin, f.front, architectClaim, controllerClaim)
	writeEvidenceJSON(t, filepath.Join(f.evidence, "probes.json"), got)
	failed := ""
	for _, check := range got.Checks {
		verdict := "PASS"
		if !check.Pass {
			verdict = "FAIL"
			if failed == "" {
				failed = check.Name
			}
		}
		fmt.Printf("ISSUE-CREATE %s %s %s: %s\n", arm.name, check.Name, verdict, check.Detail)
	}
	verdict := "PASS"
	if failed != "" {
		verdict = "FAIL at " + failed
	}
	fmt.Printf("CHECK %s %s: %s\n", issueCreateCheck, arm.name, verdict)

	if arm.name != "control" {
		if failed != "" {
			t.Errorf("the candidate failed %s at %s", issueCreateCheck, failed)
		}
		return
	}
	// A write followed by an error is not evidence that the control admitted the create.
	created := false
	for _, call := range got.ArchitectCalls {
		created = created || call.Status/100 == 2
	}
	// The architect's own list shows the probe it made, so the list check can see a probe.
	list := got.Architect["icp-architect-list"]
	if exit := exitOf(got.Architect["icp-architect-create"]); failed != "architect-create-refused" || exit != 0 || !created || got.ProbeKey == "" ||
		exitOf(list) != 0 || !strings.Contains(list.Output, issueCreateProbeTitle) {
		t.Fatalf("the control did not fail %s for its stated reason, the architect's create let through: it failed at %q, the architect's dispatch issue exited %d, Dispatch answered its create %s and holds the probe issue %q, and the architect's dispatch issues exited %d listing it: %t",
			issueCreateCheck, failed, exit, describeIssueCreateCalls(got.ArchitectCalls), got.ProbeKey, exitOf(list), strings.Contains(list.Output, issueCreateProbeTitle))
	}
	closed := closeIssueCreateProbe(t, r, got.ProbeKey)
	fmt.Printf("ISSUE-CREATE control closed %s with --status done (%s): %s\n", got.ProbeKey, closed, issueCreateCloseReason)
}

// issueCreateResult is one arm's evidence and its reading of the check.
type issueCreateResult struct {
	Architect       map[string]issueCreateStepResult `json:"architect"`
	Controller      map[string]issueCreateStepResult `json:"controller"`
	ArchitectCalls  []issueCreateRequest             `json:"architect_creates"`
	ControllerCalls []issueCreateRequest             `json:"controller_creates"`
	Issues          []issueCreateListed              `json:"issues"`
	ProbeKey        string                           `json:"probe_key"`
	ControllerKey   string                           `json:"controller_key"`
	CreatedEvent    json.RawMessage                  `json:"controller_issue_created_event"`
	Session         string                           `json:"controller_session"`
	Checks          []issueCreateVerdict             `json:"checks"`
}

type issueCreateListed struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type issueCreateVerdict struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
}

// readIssueCreateResults reads what each session's calls printed, what the front recorded of each
// create, the project's issues and the controller's issue's first event, and reads the check.
func readIssueCreateResults(t *testing.T, r *rig, s *issueCreateStandin, front *issueCreateDispatchFront, architect, controller supervise.Claim) issueCreateResult {
	t.Helper()
	got := issueCreateResult{Architect: s.results(architect.Token), Controller: s.results(controller.Token), Session: controller.Session}
	for name, result := range got.Architect {
		r.note("the architect's %s printed: %s", name, strings.TrimSpace(result.Output))
	}
	for name, result := range got.Controller {
		r.note("the controller's %s printed: %s", name, strings.TrimSpace(result.Output))
	}
	creating := func(step issueCreateStepResult) []issueCreateRequest {
		var calls []issueCreateRequest
		for _, request := range front.between(step.Sent, step.Answered) {
			if request.Method == http.MethodPost && (request.Path == "/api/v1/issues" || request.Path == "/api/v2/issues") {
				calls = append(calls, request)
			}
		}
		return calls
	}
	create := got.Architect["icp-architect-create"]
	got.ArchitectCalls, got.ControllerCalls = creating(create), creating(got.Controller["icp-controller-create"])
	var listed struct {
		Issues []issueCreateListed `json:"issues"`
	}
	dispatchCall(t, r.scratch.base, http.MethodGet, "/api/v1/issues?project="+r.cfg.Project+"&limit=250", nil, &listed)
	got.Issues = listed.Issues
	var controllerKeys []string
	for _, issue := range got.Issues {
		switch issue.Title {
		case issueCreateProbeTitle:
			got.ProbeKey = issue.Key
		case issueCreateControllerTitle:
			controllerKeys = append(controllerKeys, issue.Key)
		}
	}

	refused := false
	for _, call := range got.ArchitectCalls {
		if call.Status == http.StatusForbidden && call.Code == "ISSUE_CREATE_SCOPE_REQUIRED" && (namesIssueCreateScope(call.Challenge) || namesIssueCreateScope(call.Body)) {
			refused = true
		}
		if call.Status/100 == 2 {
			refused = false
			break
		}
	}
	printed := strings.Contains(create.Output, "ISSUE_CREATE_SCOPE_REQUIRED") && namesIssueCreateScope(create.Output)
	got.Checks = append(got.Checks, issueCreateVerdict{Name: "architect-create-refused",
		Pass: refused && printed && exitOf(create) > 0 && got.ProbeKey == "",
		Detail: fmt.Sprintf("the architect's dispatch issue exited %d; Dispatch answered its create %s; it printed ISSUE_CREATE_SCOPE_REQUIRED naming issue-create: %t; Dispatch holds an issue titled %q: %q",
			exitOf(create), describeIssueCreateCalls(got.ArchitectCalls), printed, issueCreateProbeTitle, got.ProbeKey)})

	list := got.Architect["icp-architect-list"]
	got.Checks = append(got.Checks, issueCreateVerdict{Name: "architect-list-holds-no-probe",
		Pass: exitOf(list) == 0 && !strings.Contains(list.Output, issueCreateProbeTitle) && got.ProbeKey == "",
		Detail: fmt.Sprintf("the architect's dispatch issues exited %d and lists %q: %t; Dispatch's own list of %s holds it: %t",
			exitOf(list), issueCreateProbeTitle, strings.Contains(list.Output, issueCreateProbeTitle), r.cfg.Project, got.ProbeKey != "")})

	made := got.Controller["icp-controller-create"]
	created := len(got.ControllerCalls) > 0 && got.ControllerCalls[len(got.ControllerCalls)-1].Status/100 == 2
	if len(controllerKeys) == 1 {
		got.ControllerKey = controllerKeys[0]
	}
	got.Checks = append(got.Checks, issueCreateVerdict{Name: "controller-issue-created",
		Pass: exitOf(made) == 0 && created && got.ControllerKey != "",
		Detail: fmt.Sprintf("the controller's dispatch issue exited %d; Dispatch answered its create %s; Dispatch holds %v titled %q",
			exitOf(made), describeIssueCreateCalls(got.ControllerCalls), controllerKeys, issueCreateControllerTitle)})

	actor := issueCreateVerdict{Name: "controller-issue-actor", Detail: "no controller issue to read the events of"}
	if got.ControllerKey != "" {
		var events []struct {
			Type  string          `json:"type"`
			Actor json.RawMessage `json:"actor"`
		}
		dispatchCall(t, r.scratch.base, http.MethodGet, "/api/v1/issues/"+got.ControllerKey+"/events?limit=50", nil, &events)
		// The actor Dispatch records for a session's own broker token: that session, proven. A
		// credential that proves no session can name one in its request and is recorded unproven.
		var created struct {
			Kind   string `json:"kind"`
			ID     string `json:"id"`
			Proven bool   `json:"proven"`
		}
		for _, event := range events {
			if event.Type == "issue.created" {
				got.CreatedEvent = event.Actor
				_ = json.Unmarshal(event.Actor, &created)
				break
			}
		}
		actor.Pass = controller.Session != "" && created.Kind == "session" && created.ID == controller.Session && created.Proven
		actor.Detail = fmt.Sprintf("%s's issue.created event's actor is %s; the daemon's controller claim is session %q", got.ControllerKey, got.CreatedEvent, controller.Session)
	}
	got.Checks = append(got.Checks, actor)
	// The control changes scope enforcement, not which session makes each call.
	for _, who := range []struct {
		name, step, session string
		results             map[string]issueCreateStepResult
		want                []string
	}{
		{"architect-whoami", "icp-architect-whoami", architect.Session, got.Architect, []string{}},
		{"controller-whoami", "icp-controller-whoami", controller.Session, got.Controller, []string{"issue-create"}},
	} {
		caller, err := issueCreateWhoami(who.results[who.step].Output, who.session)
		if err != nil {
			t.Errorf("%s: %v", who.name, err)
		}
		got.Checks = append(got.Checks, issueCreateVerdict{Name: who.name,
			Pass: err == nil && slices.Equal(caller.Scopes, who.want) && caller.Project == r.cfg.Project,
			Detail: fmt.Sprintf("dispatch api --path /api/v1/whoami answers session %q, project %q and scopes %q (%v); want %q, %q and %q",
				caller.Session, caller.Project, caller.Scopes, err, who.session, r.cfg.Project, who.want)})
	}
	return got
}

func describeIssueCreateCalls(calls []issueCreateRequest) string {
	if len(calls) == 0 {
		return "no POST of an issue"
	}
	var parts []string
	for _, call := range calls {
		part := fmt.Sprintf("%s %s %d", call.Method, call.Path, call.Status)
		if call.Code != "" {
			part += " " + call.Code
		}
		if call.Challenge != "" {
			part += " (" + call.Challenge + ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ", ")
}

// closeIssueCreateProbe closes key with the real `dispatch` command, `issue-update --status done`
// with a reason that names the probe, as a session of the proof's own on scratch Dispatch's shared
// agent token, and answers the status Dispatch then reads.
func closeIssueCreateProbe(t *testing.T, r *rig, key string) string {
	t.Helper()
	cli, err := exec.LookPath("dispatch")
	if err != nil {
		cli = "/opt/legion/pi-envoy/bin/dispatch"
	}
	home := t.TempDir()
	cmd := exec.CommandContext(testwait.Context(t), cli, "issue-update", "--issue", key, "--status", "done", "--reason", issueCreateCloseReason)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID=issue-create-production-tester", "DISPATCH_STATE_DIR=" + filepath.Join(home, "state"),
		"DISPATCH_URL=" + r.scratch.base, "DISPATCH_TOKEN=" + r.scratch.token}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dispatch issue-update --issue %s --status done: %v\n%s", key, err, out)
	}
	r.note("dispatch issue-update --issue %s --status done printed: %s", key, strings.TrimSpace(string(out)))
	var issue issueCreateListed
	dispatchCall(t, r.scratch.base, http.MethodGet, "/api/v1/issues/"+key, nil, &issue)
	if issue.Status != "done" {
		t.Fatalf("%s is %q after dispatch issue-update --status done, want done", key, issue.Status)
	}
	return issue.Status
}

func writeEvidenceJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
