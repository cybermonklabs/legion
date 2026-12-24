//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
)

func init() { registerEngineContractCase("partial-work-claim", testEnginePartialWorkClaim) }

// testEnginePartialWorkClaim is the API case of v-partial-work-claim, in one parent-child
// composition. The parent's architect, the contributor, needs the original task of a child whose
// own manager keeps running another task with its worker. The contributor's plan claims that task,
// and the contributor executes and reviews it from the parent's record, while the source manager
// keeps scheduling its unrelated tasks and its plan stays its own. A second task of the source is
// raced between the contributor's claim and the source manager's own start, and runs once. A report
// without the current claim is refused. The source keeps the original task's reports by their
// authors, its manager accepts the task, and the contributor's dependent consumes those results.
// Last, a source whose spec approval is pending and a source in another project join the
// composition: the parent's approval starts neither, and once both sources are approved only the
// source the contributor may execute in starts.
func testEnginePartialWorkClaim(t *testing.T) {
	c := startWorkCustody(t)
	c.call(http.MethodPost, "/api/v1/projects", map[string]string{"key": "OTHER", "name": "Scratch other project"}, signedInAsThePerson, http.StatusCreated)
	contributorID, contributor := c.session("LEGION")
	parent := c.issue(map[string]any{"project": "LEGION", "title": "Composition parent", "spec": "The parent composes the release."})
	c.claim(parent.Key, contributorID, contributor)
	managerID, manager := c.session("LEGION")
	source := c.issue(map[string]any{"project": "LEGION", "title": "Source workflow", "spec": "The source workflow owns the parser's tasks.",
		"parent": parent.Key})
	c.claim(source.Key, managerID, manager)
	c.committed(source.Key, manager, custodyPlan(1, nil, custodyTask("continuing"), custodyTask("original"), custodyTask("race"), custodyTask("followup")))
	sourcePlan, err := json.Marshal(c.record(source.Key).Plan)
	if err != nil {
		t.Fatal(err)
	}
	continuingID, _ := c.start(source.Key, manager, custodyStart("continuing", nil, "implementer", "legion/"+source.Key+"-continuing"))
	sourceWorkerID, sourceWorker := c.session("LEGION")
	continuingAttempt := c.running(source.Key, continuingID, sourceWorkerID, "implementer")

	dependent := custodyTask("dependent", custodyNeed(source.Key, "original"))
	c.committed(parent.Key, contributor, custodyPlan(1, nil, dependent))
	if !c.holds(source.Key, "original", parent.Key) {
		t.Fatalf("the contributor's plan did not claim %s:original", source.Key)
	}
	status, answer := c.decide(source.Key, manager, custodyStart("followup", nil, "implementer", "legion/"+source.Key+"-followup"))
	if status != http.StatusOK || answer.Answer != "committed" {
		t.Fatalf("source manager lost control of its unrelated task: its followup start answered HTTP %d %+v", status, answer)
	}
	unrewritten := c.recordWire(source.Key)
	status, answer = c.decide(source.Key, contributor, custodyPlan(2, nil, custodyTask("original"), custodyTask("rewritten")))
	if status != http.StatusForbidden || custodyRefusal(answer) != "not_custodian" || !bytes.Equal(c.recordWire(source.Key), unrewritten) {
		t.Fatalf("the contributor rewrote the source plan: HTTP %d %+v", status, answer)
	}

	// The contributor's claim of race and the source manager's own start of it run together.
	ctx, cancel := replyContext(t)
	defer cancel()
	raced := custodyTask("uses-race", custodyNeed(source.Key, "race"))
	beforeRace := c.recordWire(source.Key)
	claim := c.prepared(ctx, parent.Key, contributor, custodyPlan(2, nil, dependent, raced))
	direct := c.prepared(ctx, source.Key, manager, custodyStart("race", nil, "implementer", "legion/"+source.Key+"-race"))
	begin := make(chan struct{})
	claimed, started := make(chan custodySent, 1), make(chan custodySent, 1)
	go func() { <-begin; claimed <- sendPrepared(claim) }()
	go func() { <-begin; started <- sendPrepared(direct) }()
	close(begin)
	planned, sourceStart := <-claimed, <-started
	if planned.err != nil || sourceStart.err != nil {
		t.Fatalf("the race's requests did not reach Dispatch: %v / %v", planned.err, sourceStart.err)
	}
	if planned.status != http.StatusOK || planned.answer.Answer != "committed" {
		t.Fatalf("the contributor's plan beside the race answered HTTP %d %+v", planned.status, planned.answer)
	}
	sourceAfterRace, claimantBefore := c.recordWire(source.Key), c.recordWire(parent.Key)
	status, answer = c.decide(parent.Key, contributor, custodyStart("race", &source.Key, "implementer", "legion/"+parent.Key+"-race"))
	if n := c.executions(source.Key, "race", ""); n != 1 {
		t.Fatalf("single execution: %d execution requests own %s:race after the race, want exactly one", n, source.Key)
	}
	switch {
	case sourceStart.status == http.StatusOK && sourceStart.answer.Answer == "committed":
		if holder, _ := c.claimRefusal(answer); status != http.StatusForbidden || custodyRefusal(answer) != "writer_not_permitted" || holder != source.Key ||
			!bytes.Equal(c.recordWire(parent.Key), claimantBefore) {
			t.Fatalf("the contributor lost the race, and its start named no holder %s or changed its record: HTTP %d %+v", source.Key, status, answer)
		}
	case sourceStart.status == http.StatusForbidden:
		if holder, _ := c.claimRefusal(sourceStart.answer); custodyRefusal(sourceStart.answer) != "writer_not_permitted" || holder != parent.Key ||
			!bytes.Equal(sourceAfterRace, beforeRace) || status != http.StatusOK {
			t.Fatalf("the source manager lost the race: its start %+v named no holder %s or changed the source record, or the contributor's start answered HTTP %d %+v",
				sourceStart.answer, parent.Key, status, answer)
		}
	default:
		t.Fatalf("the source manager's race start answered HTTP %d %+v", sourceStart.status, sourceStart.answer)
	}

	// The contributor executes the original task as the source's plan states it.
	ref := "legion/" + parent.Key + "-original"
	implementationID, _ := c.start(parent.Key, contributor, custodyStart("original", &source.Key, "implementer", ref))
	if n := c.executions(source.Key, "original", "implementer"); n != 1 {
		t.Fatalf("%s:original has %d implementations, want one", source.Key, n)
	}
	implementerID, implementer := c.session("LEGION")
	implementationAttempt := c.running(parent.Key, implementationID, implementerID, "implementer")
	tested := custodyCommit('e')
	evidence := engineevent.EngineReportEvidence{StartCommit: new(custodyCommit('d')), EndCommit: &tested}
	// The claim lapses, as when the contributor's run ends, and its worker's completion is refused.
	if _, err := c.db.Exec(t.Context(), `delete from work_task_claims where source_issue = $1 and task_id = 'original'`, source.Key); err != nil {
		t.Fatal(err)
	}
	sourceWire, parentWire := c.recordWire(source.Key), c.recordWire(parent.Key)
	status, answer = c.report(parent.Key, implementer, implementationID, implementationAttempt, evidence)
	if status != http.StatusForbidden || custodyRefusal(answer) != "writer_not_permitted" ||
		!bytes.Equal(c.recordWire(source.Key), sourceWire) || !bytes.Equal(c.recordWire(parent.Key), parentWire) {
		t.Fatalf("completion without the current claim was accepted: HTTP %d %+v", status, answer)
	}
	if _, err := c.db.Exec(t.Context(), `insert into work_task_claims (source_issue, task_id, claimant_issue, claimant_run_epoch)
		select $1, 'original', key, run_epoch from issues where key = $2`, source.Key, parent.Key); err != nil {
		t.Fatal(err)
	}
	implementation := c.credited(c.report(parent.Key, implementer, implementationID, implementationAttempt, evidence))
	reviewID, _ := c.start(parent.Key, contributor, custodyStart("original", &source.Key, "reviewer", ref, implementation))
	reviewerID, reviewer := c.session("LEGION")
	reviewAttempt := c.running(parent.Key, reviewID, reviewerID, "reviewer")
	review := c.credited(c.report(parent.Key, reviewer, reviewID, reviewAttempt, engineevent.EngineReportEvidence{EndCommit: &tested}, "original"))

	kept := c.record(source.Key)
	reports := map[string]engineevent.EngineWorkReport{}
	for _, report := range kept.Reports {
		reports[report.ReportID] = report
	}
	implemented, reviewed := reports[implementation], reports[review]
	if implemented.RequestID != implementationID || implemented.TaskID != "original" || implemented.Author.Session != implementerID ||
		implemented.Evidence.EndCommit == nil || *implemented.Evidence.EndCommit != tested ||
		reviewed.RequestID != reviewID || reviewed.TaskID != "original" || reviewed.Author.Session != reviewerID ||
		!slices.Equal(reviewed.Attests, []string{"original"}) || reviewed.Evidence.EndCommit == nil || *reviewed.Evidence.EndCommit != tested {
		t.Fatalf("the source does not keep the original task's reports, authors, tested revision and attestation:\n%s", custodyPosition(kept))
	}
	var steps []string
	for _, step := range custodyTaskOf(kept, "original").Steps {
		steps = append(steps, step.RequestID)
	}
	slices.Sort(steps)
	want := []string{implementationID, reviewID}
	slices.Sort(want)
	if !slices.Equal(steps, want) {
		t.Fatalf("the source's original task shows steps %v, want the contributor's %v", steps, want)
	}
	if plan, err := json.Marshal(kept.Plan); err != nil || !bytes.Equal(plan, sourcePlan) {
		t.Fatalf("the source plan changed under the subset claim: %s, want %s (%v)", plan, sourcePlan, err)
	}
	var own []string
	for _, task := range c.record(parent.Key).Tasks {
		own = append(own, task.TaskID)
	}
	slices.Sort(own)
	if !slices.Equal(own, []string{"dependent", "uses-race"}) {
		t.Fatalf("the contributor's record holds tasks %v, want only its own dependent and uses-race", own)
	}

	// The source manager accepts the task, and the dependent consumes its original results.
	c.committed(source.Key, manager, custodyTerminal("original", "done"))
	_, handle := c.start(parent.Key, contributor, custodyStart("dependent", nil, "implementer", "legion/"+parent.Key+"-dependent", implementation, review))
	var runtime engineevent.EngineRuntimeHandle
	c.decode(c.call(http.MethodGet, "/api/v2/runtime-handles/"+handle, nil, c.runtime, http.StatusOK), &runtime)
	var consumed []string
	for _, input := range runtime.Inputs {
		var report engineevent.EngineRuntimeReportInput
		c.decode(input, &report)
		consumed = append(consumed, report.ReportID)
	}
	slices.Sort(consumed)
	want = []string{implementation, review}
	slices.Sort(want)
	if !slices.Equal(consumed, want) {
		t.Fatalf("the dependent does not consume the original task's results: inputs %v, want %v", consumed, want)
	}
	needs := custodyTaskOf(c.record(parent.Key), "dependent").Needs
	if len(needs) != 1 || needs[0].IssueKey == nil || *needs[0].IssueKey != source.Key || needs[0].TaskID != "original" ||
		custodyTaskOf(c.record(source.Key), "original").State != "done" {
		t.Fatalf("the dependent's need %+v is not the source's done original task", needs)
	}

	// The source's own worker finishes its task, and the source stays open for its remaining work.
	continued := c.credited(c.report(source.Key, sourceWorker, continuingID, continuingAttempt, engineevent.EngineReportEvidence{EndCommit: new(custodyCommit('f'))}))
	final := c.record(source.Key)
	var continuedBy string
	for _, report := range final.Reports {
		if report.ReportID == continued && report.RequestID == continuingID && report.SessionAttempt != nil && *report.SessionAttempt == continuingAttempt {
			continuedBy = report.Author.Session
		}
	}
	if continuedBy != sourceWorkerID {
		t.Fatalf("the source's own worker's report is not its own: author %q, want %s", continuedBy, sourceWorkerID)
	}
	for _, task := range []string{"continuing", "race", "followup"} {
		if state := custodyTaskOf(final, task).State; state != "open" {
			t.Fatalf("the source's remaining task %s is %s, want open", task, state)
		}
	}
	if still := c.read(source.Key); still.ClosedAt != nil || still.Status != "in_progress" || final.Custodian == nil || *final.Custodian != managerID {
		t.Fatalf("the source did not stay open under its own manager: status %s, closed %v, custodian %v", still.Status, still.ClosedAt, final.Custodian)
	}

	// A source whose spec approval is pending, and one in a project the contributor cannot execute in.
	gatedManagerID, gatedManager := c.session("LEGION")
	gated := c.issue(map[string]any{"project": "LEGION", "title": "Gated source", "spec": "The gated source waits for its spec approval.",
		"parent": parent.Key})
	c.claim(gated.Key, gatedManagerID, gatedManager)
	c.committed(gated.Key, gatedManager, custodyPlan(1, nil, custodyTask("gated-task")))
	foreignManagerID, foreignManager := c.session("OTHER")
	foreign := c.issue(map[string]any{"project": "OTHER", "title": "Foreign source", "spec": "The foreign source belongs to another project.",
		"parent": parent.Key})
	c.claim(foreign.Key, foreignManagerID, foreignManager)
	c.committed(foreign.Key, foreignManager, custodyPlan(1, nil, custodyTask("foreign-task")))
	if _, err := c.db.Exec(t.Context(), `update projects set gated_steps = array['spec'] where key = 'LEGION'`); err != nil {
		t.Fatal(err)
	}
	usesGated := custodyTask("uses-gated", custodyNeed(gated.Key, "gated-task"))
	c.committed(parent.Key, contributor, custodyPlan(3, nil, dependent, raced, usesGated))
	if !c.holds(gated.Key, "gated-task", parent.Key) {
		t.Fatalf("the contributor's plan did not claim %s:gated-task", gated.Key)
	}
	unadopted := c.recordWire(parent.Key)
	status, answer = c.decide(parent.Key, contributor, custodyPlan(4, nil, dependent, raced, usesGated,
		custodyTask("uses-foreign", custodyNeed(foreign.Key, "foreign-task"))))
	var cannot engineevent.EngineRequestPlanCannotRunResult
	if len(answer.Result) != 0 && string(answer.Result) != "null" {
		c.decode(answer.Result, &cannot)
	}
	if status != http.StatusConflict || custodyRefusal(answer) != "plan_cannot_run" || cannot.Detail != "unresolved_need" ||
		!bytes.Equal(c.recordWire(parent.Key), unadopted) || c.executions(foreign.Key, "foreign-task", "") != 0 {
		t.Fatalf("denied-access row: the contributor's plan adopted %s:foreign-task: HTTP %d %+v", foreign.Key, status, answer)
	}
	c.approve(parent.PrimaryArtifactID)
	status, answer = c.decide(parent.Key, contributor, custodyStart("gated-task", &gated.Key, "implementer", "legion/"+parent.Key+"-gated"))
	if _, condition := c.claimRefusal(answer); status != http.StatusForbidden || condition != "source_approval_pending" ||
		c.executions(gated.Key, "gated-task", "") != 0 {
		t.Fatalf("pending-approval row: the source task started on the parent's approval alone: HTTP %d %+v", status, answer)
	}
	deniedAccess := func(when string) {
		t.Helper()
		status, answer := c.decide(parent.Key, contributor, custodyStart("foreign-task", &foreign.Key, "implementer", "legion/"+parent.Key+"-foreign"))
		if status != http.StatusForbidden || custodyRefusal(answer) != "writer_not_permitted" || c.executions(foreign.Key, "foreign-task", "") != 0 {
			t.Fatalf("denied-access row: the contributor started %s:foreign-task %s: HTTP %d %+v", foreign.Key, when, status, answer)
		}
	}
	deniedAccess("on the parent's approval")
	c.approve(gated.PrimaryArtifactID)
	c.approve(foreign.PrimaryArtifactID)
	c.start(parent.Key, contributor, custodyStart("gated-task", &gated.Key, "implementer", "legion/"+parent.Key+"-gated"))
	if n := c.executions(gated.Key, "gated-task", ""); n != 1 {
		t.Fatalf("%s:gated-task has %d executions after its approval, want one", gated.Key, n)
	}
	deniedAccess("after its own approval")
	t.Logf("partial-work-claim: %s claimed and ran %s:original once beside %s's own work; the race left one execution; the source kept its reports and plan; %s started only after its approval and %s never",
		parent.Key, source.Key, source.Key, gated.Key, foreign.Key)
}

// holds reports whether claimant holds the live claim of task of source.
func (c *workCustodyRig) holds(source, task, claimant string) bool {
	c.t.Helper()
	var held bool
	if err := c.db.QueryRow(c.t.Context(), `select exists(select 1 from live_work_task_claims
		where source_issue = $1 and task_id = $2 and claimant_issue = $3)`, source, task, claimant).Scan(&held); err != nil {
		c.t.Fatal(err)
	}
	return held
}
