//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func composedTaskAs(id, role string, needs ...string) map[string]any {
	task := composedOutsideTask(id, needs...)
	task["role"] = role
	return task
}

func composedCheckingTask(id, work string, needs ...string) map[string]any {
	task := composedTaskAs(id, "tester", append([]string{work}, needs...)...)
	task["attests"] = []string{work}
	return task
}

func composedPlanBody(source, artifact string, version int, tasks ...map[string]any) map[string]any {
	body := map[string]any{"source": source, "generation": 1, "plan_group": "owner", "tasks": tasks}
	if artifact != "" {
		body["artifact_id"], body["version"] = artifact, version
	}
	return body
}

func composedNeeds(t *testing.T) {
	f := newComposedOutside(t, "needs")
	homeMain, otherMain := f.gitHome.Head(t, "main"), f.gitOther.Head(t, "main")
	if homeMain == otherMain {
		t.Fatal("the two repository histories were not isolated")
	}
	parent := f.issue(f.home, "Parent with independent work", "backlog", "")
	child := f.issue(f.home, "Existing child with unfinished work", "backlog", parent.Key)
	sibling := f.issue(f.home, "Existing sibling prerequisite", "backlog", parent.Key)
	foreign := f.issue(f.other, "Unrelated project with an original result", "backlog", "")
	pdoc := f.document(parent.Key, "a", "c", "d", "same", "external", "sibling")
	qdoc := f.document(child.Key, "b", "e", "same")
	sdoc := f.document(sibling.Key, "s")
	fdoc := f.document(foreign.Key, "same")
	local, other := composedTeam{rig: f.home}, composedTeam{rig: f.other}
	f.selectAs("parent-original", local, parent.Key, uuid.NewString(), composedPlanBody("owner", pdoc, 1,
		composedOutsideTask("a"), composedTaskAs("c", "tester"), composedOutsideTask("d"), composedOutsideTask("same", "c"),
		composedOutsideTask("external"), composedOutsideTask("sibling")), http.StatusOK)
	f.selectAs("sibling-plan", local, sibling.Key, uuid.NewString(), composedPlanBody("owner", sdoc, 1,
		composedOutsideTask("s")), http.StatusOK)
	f.selectAs("foreign-plan", other, foreign.Key, uuid.NewString(), composedPlanBody("owner", fdoc, 1,
		composedOutsideTask("same")), http.StatusOK)
	childPlan := func(input string, merges bool) []map[string]any {
		b := composedOutsideTask("b", input)
		b["merges"] = merges
		return []map[string]any{b, composedTaskAs("e", "tester"), composedOutsideTask("same", "e")}
	}
	f.selectAs("child-selected", local, child.Key, uuid.NewString(), composedPlanBody("owner", qdoc, 1,
		childPlan(composedOutsideRef(parent.Key, "a"), false)...), http.StatusOK)
	parentPlan := func(input ...string) []map[string]any {
		return []map[string]any{
			composedOutsideTask("a", input...), composedTaskAs("c", "tester"), composedTaskAs("d", "reviewer", composedOutsideRef(child.Key, "b")),
			composedOutsideTask("same", "c"), composedTaskAs("external", "joiner", composedOutsideRef(foreign.Key, "same")),
			composedTaskAs("sibling", "reviewer", composedOutsideRef(sibling.Key, "s")),
		}
	}
	f.selectAs("parent-qualified", local, parent.Key, uuid.NewString(), composedPlanBody("owner", pdoc, 1, parentPlan()...), http.StatusOK)
	f.refuseDependency("direct-cycle", local, child.Key, qdoc, "cycle", childPlan(composedOutsideRef(parent.Key, "d"), false)...)
	for _, block := range []string{"missing", "prose"} {
		missing := composedOutsideRef(child.Key, block)
		f.refuseDependency("invalid-"+block, local, parent.Key, pdoc, missing, parentPlan(missing)...)
	}
	f.setDependencyProjectVisibility(f.other.cfg.Project, "private")
	ref := composedOutsideRef(foreign.Key, "same")
	f.callWith(f.clients[f.other], "private-target-visible-to-origin", http.MethodGet,
		"/api/v2/issues/"+foreign.Key+"/workflow", nil, http.StatusOK)
	f.refuseDependency("inaccessible-target", local, parent.Key, pdoc, ref, parentPlan(ref)...)
	f.setDependencyProjectVisibility(f.other.cfg.Project, "public")
	f.selectAs("child-merge-required", local, child.Key, uuid.NewString(), composedPlanBody("owner", qdoc, 1,
		childPlan(composedOutsideRef(parent.Key, "a"), true)...), http.StatusOK)
	f.refuseDependency("mixed-issue-task-merge-cycle", local, parent.Key, pdoc, "cycle", parentPlan("dispatch://"+child.Key)...)
	f.selectAs("child-milestone-ready", local, child.Key, uuid.NewString(), composedPlanBody("owner", qdoc, 1,
		childPlan(composedOutsideRef(parent.Key, "a"), false)...), http.StatusOK)
	f.dependencyRemoval()
	f.home.boot()
	f.other.boot()
	f.admitWithApprovedSpec(f.home, parent)
	f.admitPlannedChild(f.home, child)
	f.admitPlannedChild(f.home, sibling)
	f.admitWithApprovedSpec(f.other, foreign)
	a := f.worker(f.home, parent.Key, claim.RoleImplementer)
	c := f.worker(f.home, parent.Key, claim.RoleTester)
	e := f.worker(f.home, child.Key, claim.RoleTester)
	p := f.workflow("while-child-open", parent.Key)
	q := f.workflow("child-before-a", child.Key)
	f.assertStart(a, parent.Key, p.slot(t, "a"))
	f.assertStart(c, parent.Key, p.slot(t, "c"))
	f.assertStart(e, child.Key, q.slot(t, "e"))
	for _, waiting := range []composedOutsideSlot{p.slot(t, "d"), p.slot(t, "external"), p.slot(t, "sibling"), q.slot(t, "b")} {
		if waiting.Ready || waiting.Attempt != "" {
			t.Fatalf("consumer started on an unreported or wrong qualified input: %+v", waiting)
		}
	}
	headA := f.gitHome.Commit(t, "parent-a", map[string]string{"a.txt": "A\n"}, "Original parent A")
	reportA := f.report(a, report.Facts{Summary: "Original A", Commit: headA, Body: `{}`})
	b := f.worker(f.home, child.Key, claim.RoleImplementer)
	f.assertStart(b, child.Key, f.workflow("child-after-a", child.Key).slot(t, "b"))
	headB := f.gitHome.Commit(t, "child-b", map[string]string{"b.txt": "B\n"}, "Original child B")
	reportB := f.report(b, report.Facts{Summary: "Original B", Commit: headB, Body: `{}`})
	d := f.worker(f.home, parent.Key, claim.RoleReviewer)
	f.assertStart(d, parent.Key, f.workflow("parent-after-b", parent.Key).slot(t, "d"))
	if f.home.issue(child.Key).Status == "done" || f.workflow("child-e-unfinished", child.Key).slot(t, "e").Attempt != e.start.Attempt {
		t.Fatal("B's work milestone changed child close or unrelated E")
	}
	x := f.worker(f.other, foreign.Key, claim.RoleImplementer)
	f.assertStart(x, foreign.Key, f.workflow("original-foreign-attempt", foreign.Key).slot(t, "same"))
	foreignHead := f.gitOther.Commit(t, "foreign-work", map[string]string{"foreign.txt": "other repo\n"}, "Original foreign work")
	foreignReport := f.report(x, report.Facts{Summary: "Original foreign result", Commit: foreignHead, Body: `{}`})
	consumer := f.worker(f.home, parent.Key, claim.RoleImplementer, a.start.Claim)
	external := f.workflow("cross-project-consumer", parent.Key)
	f.assertStart(consumer, parent.Key, external.slot(t, "external"))
	f.assertDependencyInput(external, consumer.start.Attempt, foreign.Key, x.start.Attempt, "example-org/contributor", foreignHead)
	if f.gitHome.Head(t, "main") != homeMain || f.gitOther.Head(t, "main") != otherMain {
		t.Fatal("consuming a qualified result unexpectedly moved a repository's main ref")
	}
	s := f.worker(f.home, sibling.Key, claim.RoleImplementer)
	siblingHead := f.gitHome.Commit(t, "sibling-work", map[string]string{"sibling.txt": "S\n"}, "Original sibling work")
	siblingReport := f.report(s, report.Facts{Summary: "Original sibling result", Commit: siblingHead, Body: `{}`})
	siblingConsumer := f.worker(f.home, parent.Key, claim.RoleReviewer, d.start.Claim)
	siblingView := f.workflow("sibling-consumer", parent.Key)
	f.assertStart(siblingConsumer, parent.Key, siblingView.slot(t, "sibling"))
	f.assertDependencyInput(siblingView, siblingConsumer.start.Attempt, sibling.Key, s.start.Attempt, composedSourceRepo, siblingHead)
	if f.home.issue(parent.Key).Status == "done" {
		t.Fatal("the parent closed while original included work was still open")
	}
	if !t.Run("whole-issue-delivery", composedWholeIssueDelivery) {
		return
	}
	f.finish([]composedWorkerStart{a.start, c.start, e.start, b.start, d.start, x.start, consumer.start, s.start, siblingConsumer.start},
		[]report.Receipt{reportA, reportB, foreignReport, siblingReport})
}

func (f *composedOutside) setDependencyProjectVisibility(project, visibility string) {
	f.t.Helper()
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.t.Context())
	result, err := conn.Exec(f.t.Context(), `update projects set visibility=$2 where key=$1`, project, visibility)
	if err != nil || result.RowsAffected() != 1 {
		f.t.Fatalf("set the isolated dependency target's visibility to %s: %s (%v)", visibility, result, err)
	}
}

func (f *composedOutside) assertDependencyInput(view composedOutsideWorkflow, consumer, issue, source, repository, head string) {
	f.t.Helper()
	type dependency struct {
		Issue      string `json:"issue"`
		Attempt    string `json:"attempt"`
		Repository string `json:"repository"`
		Revision   string `json:"revision"`
	}
	want := dependency{Issue: issue, Attempt: source, Repository: repository, Revision: head}
	for _, raw := range view.Attempts {
		var attempt struct {
			ID         string `json:"id"`
			Definition struct {
				Inputs []dependency `json:"dependency_inputs"`
			} `json:"definition"`
		}
		if err := json.Unmarshal(raw, &attempt); err != nil {
			f.t.Fatal(err)
		}
		if attempt.ID == consumer {
			if len(attempt.Definition.Inputs) != 1 || attempt.Definition.Inputs[0] != want {
				f.t.Fatalf("consumer's input does not name the same attempt and repository-qualified revision: %+v, want %+v", attempt.Definition.Inputs, want)
			}
			return
		}
	}
	f.t.Fatalf("UNKNOWN: no observed consuming attempt %s on %s", consumer, view.Issue)
}

//nolint:paralleltest // The composed driver gives the test its evidence directory and live services.
func TestComposedWorkflowOpenChildLive(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	composedChildWaitDefaults(t, false)
}

func composedChildWaitDefaults(t *testing.T, verified bool) {
	f := newComposedOutside(t, "child-wait-defaults")
	parent := f.issue(f.home, "Parent with an explicit child input", "backlog", "")
	child := f.issue(f.home, "Existing delegated child", "backlog", parent.Key)
	var listener *statesListener
	var pull composedPull
	if verified {
		f.readClose("verified-close-route", child.Key)
		listener = f.deliveryListener()
		pull = f.openDeliveryPull(listener, child.Key, "original-child", "main")
	}
	local := composedTeam{rig: f.home}
	delegated := map[string]any{"id": "delegated", "role": "implementer", "child_issue": child.Key, "merges": false}
	preceding := composedOutsideTask("preceding")
	waiting := composedTaskAs("waiting", "tester", "delegated")
	planID := uuid.NewString()
	f.selectAs("default-with-child", local, parent.Key, planID, composedPlanBody("default", "", 0, preceding, delegated, waiting), http.StatusOK)
	if verified {
		doc := f.document(child.Key, "original", "child-check")
		f.ownerPlan("original-child-plan", child.Key, doc, 1, composedDeliveryTasks(pull, "original", "child-check")...)
	} else {
		doc := f.document(child.Key, "original")
		f.ownerPlan("original-child-plan", child.Key, doc, 1, composedOutsideTask("original"))
	}
	defaultNoInput := f.prepareChildNoInput("default", false, nil)
	ownerNoInput := f.prepareChildNoInput("owner", true, listener)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, parent)
	f.admitPlannedChild(f.home, child)
	first := f.worker(f.home, parent.Key, claim.RoleImplementer)
	original := f.worker(f.home, child.Key, claim.RoleImplementer)
	view := f.workflow("before-later-plan", parent.Key)
	f.assertStart(first, parent.Key, view.slot(t, "preceding"))
	f.assertStart(original, child.Key, f.workflow("original-child-start", child.Key).slot(t, "original"))
	if held := view.slot(t, "waiting"); held.Ready || held.Attempt != "" {
		t.Fatal("open child did not hold its declared default consumer")
	}
	f.childWaitEdge(parent.Key, child.Key, planID)
	markdown := strings.Join([]string{
		":::plan_task{#preceding}", "Preceding work.", ":::",
		composedCheckMarkdown(parent.Key, "preceding-check", "preceding"),
		`:::plan_task{#delegated issue="dispatch://` + child.Key + `"}`, "Use the original child.", ":::",
		`:::plan_task{#waiting needs="` + composedOutsideRef(parent.Key, "delegated") + `"}`, "Wait for the child result.", ":::",
		":::plan_task{#independent}", "New independent work.", ":::", "",
	}, "\n")
	manager := f.planTeam(f.home, parent.Key)
	launched := len(f.workerRuntimes[f.home].launchesFor(parent.Key))
	running := f.childWaitRunning("preceding-before-later-plan", f.home, first)
	if starts := f.childWaitStartsAs(f.home, parent.Key, claim.RoleReviewer); starts != 0 ||
		len(f.childWaitAttempts(f.childWaitSnapshot("independent-before-publication", parent.Key), "independent")) != 0 {
		t.Fatalf("the independent task of %s started %d times before the later plan existed", parent.Key, starts)
	}
	doc := f.publishPlan("later-plan-published", manager, parent.Key, markdown)
	if published := f.workflow("publication-alone", parent.Key); published.Plan == nil || published.Plan.ID != planID || len(published.Plan.Tasks) != 3 {
		t.Fatal("publishing a later plan changed the selected plan")
	}
	if testwait.Holds(time.Second, 25*time.Millisecond, func() bool { return len(f.workerRuntimes[f.home].launchesFor(parent.Key)) != launched }) {
		t.Fatal("publishing a later plan started a worker before its selection")
	}
	if starts := f.childWaitStartsAs(f.home, parent.Key, claim.RoleReviewer); starts != 0 ||
		len(f.childWaitAttempts(f.childWaitSnapshot("independent-after-publication", parent.Key), "independent")) != 0 {
		t.Fatalf("publishing the later plan of %s started its independent task %d times", parent.Key, starts)
	}
	f.selectAs("select-later-plan", manager, parent.Key, planID, composedPlanBody("owner", doc, 1,
		preceding, composedCheckingTask("preceding-check", "preceding"), delegated, waiting, composedTaskAs("independent", "reviewer")), http.StatusOK)
	f.childWaitSelectedStart(parent.Key, "independent")
	independent := f.worker(f.home, parent.Key, claim.RoleReviewer)
	after := f.workflow("later-independent-started", parent.Key)
	f.assertStart(independent, parent.Key, after.slot(t, "independent"))
	if after.slot(t, "preceding").Attempt != first.start.Attempt || after.slot(t, "waiting").Attempt != "" {
		t.Fatal("later selection restarted the preceding worker or released its waiting consumer")
	}
	if starts := f.childWaitStartsAs(f.home, parent.Key, claim.RoleReviewer); starts != 1 ||
		len(f.childWaitAttempts(f.childWaitSnapshot("independent-after-selection", parent.Key), "independent")) != 1 {
		t.Fatalf("the selection of the later plan of %s started its independent task %d times, want once", parent.Key, starts)
	}
	f.childWaitSameRunning("the selection of the later plan", first, running, f.childWaitRunning("preceding-after-later-plan", f.home, first))
	facts := report.Facts{Summary: "Child work is ready", Body: `{}`}
	if verified {
		facts.Commit, facts.PullRequest = pull.head, pull.result()
	} else {
		facts.Commit = f.gitHome.Commit(t, "original-child", map[string]string{"child.txt": "child\n"}, "Original child work")
	}
	receipt := f.report(original, facts)
	f.completed("original-child-report", child.Key, original, receipt)
	if f.home.issue(child.Key).Status == "done" {
		t.Fatal("the child's work report alone counted as verified close")
	}
	f.childNoInput(defaultNoInput, nil)
	f.childNoInput(ownerNoInput, listener)
	if current := f.workflow("child-awaits-verified-close", parent.Key).slot(t, "waiting"); current.Ready || current.Attempt != "" {
		t.Fatal("default consumer started before observed verified child close")
	}
	if verified {
		checkStart, childCheck := f.passDeliveryCheck(pull, "child-check")
		f.landDeliveryPull(listener, "child-protected", pull, true)
		if slot := f.workflow("after-protected-merge-before-close", parent.Key).slot(t, "waiting"); slot.Ready || slot.Attempt != "" {
			t.Fatal("the protected merge alone released the verified child dependency")
		}
		if starts := f.childWaitStartsAs(f.home, parent.Key, claim.RoleTester); starts != 0 {
			t.Fatalf("the protected merge of %s started %d tester workers of %s before its verified close", child.Key, starts, parent.Key)
		}
		evidence := f.verifyClose(composedTeam{rig: f.home, issue: child.Key})
		f.childWaitOneClose(child.Key, evidence)
		waitingWorker := f.worker(f.home, parent.Key, claim.RoleTester)
		resumed := f.workflow("default-consumer-after-verified-close", parent.Key)
		f.assertStart(waitingWorker, parent.Key, resumed.slot(t, "waiting"))
		assertComposedChildInput(t, resumed, waitingWorker, child.Key, evidence)
		f.childWaitConsumerStart(f.childWaitSnapshot("default-consumer-input", parent.Key), waitingWorker, child.Key, evidence)
		f.childWaitSameRunning("the child's verified close", first, running, f.childWaitRunning("preceding-after-child-close", f.home, first))
		f.finish([]composedWorkerStart{first.start, independent.start, original.start, checkStart, waitingWorker.start},
			[]report.Receipt{receipt, childCheck})
		return
	}
	composedCapture(t, "child-wait-defaults-open-child.json", map[string]any{
		"case": "child-wait-defaults", "complete": false, "verified_close": "UNKNOWN",
		"parent": parent.Key, "child": child.Key, "preceding": first.start,
		"independent": independent.start, "child_report": receipt,
	})
	t.Log("UNKNOWN: verified child close and aggregate close require the Dispatch verified-close writer")
}

type composedChildNoInput struct {
	source string
	parent scratchIssue
	child  scratchIssue
	pull   composedPull
}

func (f *composedOutside) prepareChildNoInput(source string, explicit bool, listener *statesListener) composedChildNoInput {
	f.t.Helper()
	p := f.issue(f.home, source+" parent without a child input", "backlog", "")
	q := f.issue(f.home, source+" unbound child still open", "backlog", p.Key)
	var artifact string
	tasks := []map[string]any{composedOutsideTask("independent")}
	var pull composedPull
	if explicit {
		artifact = f.document(p.Key, "independent", "checker")
		tasks = append(tasks, composedTaskAs("checker", "tester", "independent"))
		if listener != nil {
			pull = f.openDeliveryPull(listener, p.Key, "unbound-parent", "main")
			tasks = composedDeliveryTasks(pull, "independent", "checker")
		}
	}
	f.selectAs(source+"-no-input", composedTeam{rig: f.home}, p.Key, uuid.NewString(), composedPlanBody(source, artifact, 1, tasks...), http.StatusOK)
	if listener != nil {
		f.childWaitRequiredWork(source, q.Key)
	}
	return composedChildNoInput{source: source, parent: p, child: q, pull: pull}
}

func (f *composedOutside) childNoInput(fixture composedChildNoInput, listener *statesListener) {
	f.t.Helper()
	source, p, q, pull := fixture.source, fixture.parent, fixture.child, fixture.pull
	f.admitWithApprovedSpec(f.home, p)
	w := f.worker(f.home, p.Key, claim.RoleImplementer)
	f.assertStart(w, p.Key, f.workflow(source+"-no-input-start", p.Key).slot(f.t, "independent"))
	if f.home.issue(q.Key).Status == "done" || f.home.issue(p.Key).Status == "done" {
		f.t.Fatal("observing unrelated parent work requires the containing issue and child to be open")
	}
	f.childWaitNoConsumer(source, p.Key, q.Key)
	if listener != nil {
		f.report(w, report.Facts{Summary: "Independent work of the explicit parent", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
		_, checked := f.passDeliveryCheck(pull, "checker")
		f.assertStandingVerdict("explicit-parent-check-stands", p.Key, checked)
		f.landDeliveryPull(listener, "explicit-parent-protected", pull, true)
		team := f.planTeam(f.home, p.Key)
		f.childWaitWorkMissing(q.Key)
		f.childWaitCloseHeld(team, q.Key)
		f.refuseOpenChild(team, q.Key)
	}
}
