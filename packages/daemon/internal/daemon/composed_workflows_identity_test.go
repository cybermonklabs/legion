//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func composedIdentity(t *testing.T) {
	composedIdentityOn(t, nil, "")
}

func composedIdentityOn(t *testing.T, board *scratchDispatch, dsn string) {
	t.Helper()
	w := newBoundWorkflow(t, os.Getenv(liveNATSURLEnv), board, dsn, nil)
	w.selectParent(true, true)
	w.startChild()
	w.runChild(nonMergingChildPlan(), true, nil)
	w.assertNoIdentityProxy()
	runs := w.assertRetryRead()
	w.r.waitPhaseOf(w.child, phase.AwaitingInclusion)
	w.assertReplay()
	if got := w.r.d.state().Issues[w.child].Phase; got != phase.AwaitingInclusion {
		t.Fatalf("the child stands in %q after boot and replay, want %q before any containing merge", got, phase.AwaitingInclusion)
	}
	w.assertIdentityStartCount()
	merge := w.beforeContainingMerge(nil)
	w.captureIdentityProgress("pending", true, runs)
	w.passVerification()
	w.captureIdentityProgress("verified", false, runs)
	w.assertReferenceHasNoRun()
	w.assertIdentityStartCount()
	composedCapture(t, "identity-complete.json", map[string]any{
		"case": "identity", "complete": true, "parent": w.parent, "child": w.child,
		"parent_merge": merge, "child_start_event": w.startEvent.factID(),
	})
}

func (w *boundWorkflow) assertRetryRead() []string {
	r := w.r
	r.t.Helper()
	want := []stepWant{
		{kind: "step", step: 1, attempt: 1, role: "implementer", typ: "implementation", result: "passed"},
		{kind: "step", step: 1, attempt: 2, role: "implementer", typ: "implementation", result: "passed"},
		{kind: "step", step: 2, attempt: 1, role: "tester", typ: "testing", result: "failed", returnedTo: new(1)},
		{kind: "step", step: 2, attempt: 2, role: "tester", typ: "testing", result: "passed"},
	}
	var original stepRecordsRead
	r.waitStepsOf(w.child, "one execution per actual attempt of the original child", func(read stepRecordsRead) error {
		if err := taskStepsHold(read, "work", want); err != nil {
			return err
		}
		original = read
		return nil
	})
	var attempts []int
	for _, run := range original.records() {
		if run.Task != "work" || run.Role != "tester" {
			continue
		}
		attempts = append(attempts, run.Attempt)
		if run.ID == "" || (run.Attempt == 1 && (run.Result != "failed" || run.ReturnedTo == nil || *run.ReturnedTo != 1)) ||
			(run.Attempt == 2 && run.Result != "passed") {
			r.t.Fatalf("the original task lost its failed or replacement tester record: %+v", run)
		}
	}
	if len(attempts) != 2 || attempts[0] != 1 || attempts[1] != 2 {
		r.t.Fatalf("the original task has tester attempts %v, want failure 1 followed by pass 2", attempts)
	}
	ids := make(map[string]bool, len(want))
	for _, run := range original.records() {
		if run.Issue != w.child || run.Generation != w.generation || ids[run.ID] {
			r.t.Fatalf("the original child lost a distinct identity for an actual attempt: %+v", run)
		}
		ids[run.ID] = true
	}
	w.assertIdentityStartCount()
	parent, err := r.readStepsOf(w.parent)
	if err != nil {
		r.t.Fatal(err)
	}
	composedCapture(r.t, "identity-original-workflow.json", original)
	composedCapture(r.t, "identity-parent-composition.json", parent)
	for _, issue := range []string{w.child, w.parent} {
		text := compositionStepsCLI(r.t, r.dispatch.base, issue)
		if !cliWorkflowAttempt(text, "work", "tester", "1", "failed") || !cliWorkflowAttempt(text, "work", "tester", "2", "passed") {
			r.t.Fatalf("dispatch steps %s lost the original task's failed or replacement attempt:\n%s", issue, text)
		}
		composedCapture(r.t, fmt.Sprintf("identity-%s-steps-cli.json", issue), text)
	}
	return workflowRunIDs(original)
}

func (w *boundWorkflow) assertIdentityStartCount() {
	r := w.r
	r.t.Helper()
	if count := r.workflowCount(`select count(*) from step_starts where issue=$1 and kind='step'`, w.child); count != 4 {
		r.t.Fatalf("the child executed %d steps, want one implementation and one test on each of two attempts", count)
	}
}

func (w *boundWorkflow) assertNoIdentityProxy() {
	r := w.r
	r.t.Helper()
	starts := r.workflowCount(`select count(*) from step_starts where issue=$1 and task='f' and kind='step'`, w.parent)
	if starts == 0 {
		return
	}
	var launches []string
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the recorded parent-proxy step to reach the runtime", func() bool {
		launches = r.issueLaunches(w.parent)
		return slices.Contains(launches, "Spawn implementer") || slices.Contains(launches, "Resume implementer")
	})
	r.t.Fatalf("the reference started parent executions of the child: duplicate runtime launch for %s/f (%d starts, %v) alongside %s/work", w.parent, starts, launches, w.child)
}

func (w *boundWorkflow) captureIdentityProgress(stage string, pending bool, runs []string) {
	r := w.r
	r.t.Helper()
	var child struct {
		stepRecordsRead
		WorkflowParent      string `json:"workflow_parent"`
		WorkReady           *bool  `json:"work_ready"`
		VerificationPending *bool  `json:"verification_pending"`
	}
	captureIdentitySteps(r, w.child, "identity-"+stage+"-child-steps.json", &child, func() error {
		if child.Issue != w.child || child.WorkflowParent != w.parent || !slices.Equal(workflowRunIDs(child.stepRecordsRead), runs) {
			return fmt.Errorf("child workflow lost its canonical link or run records: %+v", child.stepRecordsRead)
		}
		if child.WorkReady == nil || !*child.WorkReady || child.VerificationPending == nil || *child.VerificationPending != pending {
			return fmt.Errorf("child workflow does not report ready work with verification_pending=%t", pending)
		}
		return nil
	})

	var parent struct {
		Issue string `json:"issue"`
		Tasks []struct {
			stepTaskRead
			WorkReady           *bool `json:"work_ready"`
			VerificationPending *bool `json:"verification_pending"`
		} `json:"tasks"`
	}
	captureIdentitySteps(r, w.parent, "identity-"+stage+"-parent-steps.json", &parent, func() error {
		for _, f := range parent.Tasks {
			if parent.Issue != w.parent || f.Task != "f" || f.Issue != w.child {
				continue
			}
			if got := workflowRunIDs(stepRecordsRead{Tasks: f.Children}); len(f.Steps) != 0 || !slices.Equal(got, runs) {
				return fmt.Errorf("parent composition changed the child's canonical runs: %v, want %v; reference steps: %d", got, runs, len(f.Steps))
			}
			if f.WorkReady == nil || !*f.WorkReady || f.VerificationPending == nil {
				return fmt.Errorf("parent composition does not report ready work with an explicit verification state")
			}
			if !pending && *f.VerificationPending {
				return fmt.Errorf("parent composition still reports verification pending after the child's pass")
			}
			if pending && !*f.VerificationPending {
				return fmt.Errorf("parent composition reports verification complete before the child's pass")
			}
			return nil
		}
		return fmt.Errorf("parent steps omit f's child link to %s", w.child)
	})
}

func captureIdentitySteps[T any](r *tasksRig, issue, file string, decoded *T, hold func() error) {
	r.t.Helper()
	var observed json.RawMessage
	waitRead(r.stepRecordsRig, file, "Dispatch", time.Second, func() (json.RawMessage, error) {
		var body json.RawMessage
		err := r.personRead("/api/v1/issues/"+issue+"/steps", &body)
		return body, err
	}, func(body json.RawMessage) error {
		// Optional fields must come from this response, not from a previously decoded response.
		var empty T
		*decoded = empty
		if err := json.Unmarshal(body, decoded); err != nil {
			return err
		}
		if err := hold(); err != nil {
			return err
		}
		observed = body
		return nil
	})
	composedCapture(r.t, file, observed)
}

func cliWorkflowAttempt(text, task, role, attempt, result string) bool {
	for line := range strings.Lines(text) {
		fields, _, ok := runFields(strings.TrimSpace(line))
		if ok && fields[0] == task && fields[3] == role && fields[6] == attempt && fields[11] == result {
			return true
		}
	}
	return false
}

func compositionStepsCLI(t *testing.T, base, issue string) string {
	t.Helper()
	person := &personHandoverRig{t: t, baseURL: base}
	shell := cliShell{t: t, dir: t.TempDir(), session: "composition-person", base: base,
		token: person.mintPersonalToken("composition-steps-"+issue, "person")}
	out, code := shell.bun(nil, dispatchCLI(liveCLICheckout(t)), "steps", "--issue", issue)
	if code != 0 {
		t.Fatalf("dispatch steps %s exited %d: %s %s", issue, code, out.stdout, out.stderr)
	}
	return string(out.stdout)
}

func composedNested(t *testing.T) {
	control := os.Getenv("COMPOSED_WORKFLOWS_CONTROL")
	if control != "nested-no-acceptance" && !t.Run("nested join and refusals", func(t *testing.T) {
		// This run publishes GitHub events. Do not leave them in the broker used by the acceptance run.
		t.Setenv(liveNATSURLEnv, workflowNATS(t))
		runVNested(t)
	}) {
		return
	}
	if !t.Run("explicit acceptance", func(t *testing.T) {
		runRegisteredSubOwner(t, func(r *tasksRig, head string, pull int, passed bool) {
			t.Helper()
			gate := os.Getenv("LEGION_E2E_COMPOSED_GATE")
			if gate == "" {
				t.Fatal("the nested driver requires Dispatch's acceptance gate reader")
			}
			command := exec.CommandContext(t.Context(), gate, r.key, head, liveRepo, strconv.Itoa(pull))
			command.Env = []string{"COMPOSED_GATE_DSN=" + r.dispatch.database}
			body, err := command.Output()
			var gateResult struct {
				Read               bool
				AcceptanceRequired bool
				AcceptancePassed   bool
			}
			if err != nil || json.Unmarshal(body, &gateResult) != nil || !gateResult.Read || !gateResult.AcceptanceRequired ||
				gateResult.AcceptancePassed != passed {
				t.Fatalf("Dispatch's actual acceptance gate at %s#%d = %s (%v), want required and passed=%t", liveRepo, pull, body, err, passed)
			}
			composedCapture(t, fmt.Sprintf("nested-acceptance-gate-%t.json", passed), gateResult)
			if !passed {
				return
			}
			text := compositionStepsCLI(t, r.dispatch.base, r.key)
			target := liveRepo + "#" + strconv.Itoa(pull)
			for line := range strings.Lines(text) {
				fields, _, ok := runFields(strings.TrimSpace(line))
				if ok && fields[0] == "f" && fields[3] == "acceptance" && fields[11] == "passed" &&
					strings.Contains(line+" ", " pr "+target+" ") {
					composedCapture(t, "nested-acceptance-cli.json", line)
					return
				}
			}
			t.Fatalf("dispatch steps does not identify the acceptance of %s:\n%s", target, text)
		})
	}) {
		return
	}
	composedCapture(t, "nested-complete.json", map[string]any{"case": "nested", "complete": true})
}

// Each control changes one declared task's execution identity or prerequisite.
func composedMixed(t *testing.T) {
	control := os.Getenv("COMPOSED_WORKFLOWS_CONTROL")
	w := newBoundWorkflow(t, os.Getenv(liveNATSURLEnv), nil, "", nil)
	r := w.r
	p := tasksPlan{
		order:   []string{"f", "independent", "dependent"},
		owners:  map[string]string{"f": "architect"},
		issues:  map[string]string{"f": w.child},
		parents: map[string]string{"independent": "f", "dependent": "f"},
		needs:   map[string][]string{"dependent": {"f"}},
		steps:   map[string]string{"f": "implementer tester", "independent": "implementer tester", "dependent": "implementer tester"},
	}
	switch control {
	case "mixed-wrong-identity":
		p.order = []string{"f", "dependent"}
	case "mixed-unneeded-wait":
		p.needs["independent"] = []string{"f"}
	case "mixed-missing-wait":
		delete(p.needs, "dependent")
	}
	w.selectParentPlan(p)
	w.startChild()
	if control == "mixed-wrong-identity" {
		r.key = w.child
		doc := r.document("plan.md", r.planText(tasksPlan{order: []string{"independent"}, steps: map[string]string{"independent": "implementer tester"}}))
		w.owner.ownTurn()
		r.giveComposition(w.owner, w.child, doc, 1)
		reportOwnerDesign(t, r.d, w.owner.grant())
		w.owner.endTurn()
	}
	r.key = w.parent
	agent, step := r.stepWhere("the listed implementation step of f", func(s taskStep) bool { return s.task == "f" && s.place == 1 })
	r.workStep(agent, step)
	r.finishCompositionTask("f")
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		return r.workflowCount(`select count(*) from step_starts where issue in ($1,$2) and task='independent' and place=1`, w.parent, w.child) != 0
	}) {
		t.Fatal("the independent inline task waited on a child without a declared prerequisite")
	}
	if control == "mixed-wrong-identity" {
		// Open the working copy the altered fixture actually assigned. The identity check below
		// judges the worker's issue, rather than failing while opening an unrelated working copy.
		r.key = w.child
	}
	worker, free := r.stepWhere("the independent inline task's first step", func(s taskStep) bool { return s.task == "independent" && s.place == 1 })
	if worker.issue != w.parent || free.task != "independent" {
		t.Fatalf("the independent inline task ran under the wrong issue identity: %s/%s, want %s/independent", worker.issue, free.task, w.parent)
	}
	r.workStep(worker, free)
	var independent stepRecordRead
	r.waitStepsOf(w.parent, "the independent inline attempt on its original parent", func(read stepRecordsRead) error {
		for _, row := range read.records() {
			if row.Issue == w.parent && row.Task == "independent" && row.ID != "" && row.Attempt == 1 && row.Step == 1 && row.Session == worker.session {
				independent = row
				return nil
			}
		}
		return fmt.Errorf("parent has no first independent attempt under %s", worker.session)
	})
	// The start and its recorded execution both precede the child's report.
	r.finishCompositionTask("independent")
	if got := r.workflowCount(`select count(*) from step_starts where issue=$1 and task='dependent'`, w.parent); got != 0 {
		t.Fatalf("the dependent inline task ran before the child reported readiness: %d starts", got)
	}
	w.runChild(nonMergingChildPlan(), false, nil)
	w.takeReport(r.lasts["work"])
	r.key = w.parent
	dependent, ran := r.stepWhere("the declared dependent after the child report", func(s taskStep) bool { return s.task == "dependent" && s.place == 1 })
	if dependent.issue != w.parent {
		t.Fatalf("the dependent inline task ran under %s, want %s", dependent.issue, w.parent)
	}
	r.workStep(dependent, ran)
	if !r.ancestor(r.lasts["work"], r.lasts["dependent"]) {
		t.Fatal("the dependent's work omits the bound child's reported head")
	}
	composedCapture(t, "mixed-complete.json", map[string]any{"case": "mixed", "complete": true,
		"parent": w.parent, "child": w.child, "independent_attempt": independent})
}

// The same architect cannot create an ordinary issue while the scope check is on. The control
// applies that scope check to the daemon's keyed view creation as if it were an ordinary create.
func composedScopedView(t *testing.T) {
	bus := os.Getenv(liveNATSURLEnv)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: bus, env: []string{"DISPATCH_ISSUE_CREATE_SCOPE=on"}})
	proof := newLiveProofWith(t, bus, false, true)
	r := newTasksPodRig(t, &proof, false)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, config.Project{}, nil)
	r.boot()
	r.registerArchitects()
	owner := r.worker(claim.RoleArchitect)
	_, sign := (&rankCredentials{t: t}).mint(ciphertest.Introspection{
		Session: owner.session, Person: "smoke@example.test", ProjectScope: "named", Projects: []string{r.cfg.Project},
	})
	status, body := dispatchAnswerWith(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": r.cfg.Project, "parent": r.key, "title": "An ordinary issue that requires scope",
		"actor": map[string]string{"kind": "session", "id": owner.session},
	}, sign)
	if status != http.StatusForbidden || !strings.Contains(string(body), "ISSUE_CREATE_SCOPE_REQUIRED") {
		t.Fatalf("the unscoped architect's ordinary create = %d %s, want ISSUE_CREATE_SCOPE_REQUIRED", status, body)
	}
	doc := r.document("plan.md", r.planText(inlinePlan(false)))
	r.giveComposition(owner, r.key, doc, 1)
	r.giveComposition(owner, r.key, doc, 1)
	var view string
	r.waitSteps("selecting an inline workflow made one child view", func(read stepRecordsRead) error {
		for _, task := range read.Tasks {
			if task.Task == "f" && task.View != "" {
				view = task.View
				return nil
			}
		}
		return fmt.Errorf("selecting an inline workflow made no child view")
	})
	var issue struct {
		Parent            string `json:"parent"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := r.personRead("/api/v1/issues/"+view, &issue); err != nil || issue.Parent != r.key || issue.PrimaryArtifactID == "" {
		t.Fatalf("read the rendered view's parent and work reference: %+v %v", issue, err)
	}
	var spec struct {
		Markdown string `json:"markdown"`
	}
	if err := r.personRead("/api/v1/artifacts/"+issue.PrimaryArtifactID+"/versions/1", &spec); err != nil ||
		!strings.Contains(spec.Markdown, "dispatch://"+r.key+"/artifact/plan-md#b-f") {
		t.Fatalf("view does not refer to f's original plan block: %+v %v", spec, err)
	}
	var children struct {
		Children []struct {
			Key string `json:"key"`
		} `json:"children"`
	}
	if err := r.personRead("/api/v2/issues/"+r.key+"?exclude=artifacts&include=children", &children); err != nil ||
		len(children.Children) != 1 || children.Children[0].Key != view {
		t.Fatalf("replaying the selection did not leave exactly one view in Dispatch: %+v %v", children, err)
	}
	r.startInlineOwner()
	if n := r.workflowCount(`select count(*) from sub_workflows where issue=$1 and child=$2 and task='f'`, r.key, view); n != 1 {
		t.Fatalf("the view has %d execution-owner bindings, want one", n)
	}
	if launches := r.issueLaunches(view); len(launches) != 0 {
		t.Fatalf("the child view ran independently: %v", launches)
	}
	composedCapture(t, "scoped-view-complete.json", map[string]any{"case": "scoped-view", "complete": true, "parent": r.key, "view": view})
}
