//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func init() { registerEngineContractCase("workflow-handover", testEngineWorkflowHandover) }

// custodyReceivingRepo is the receiving team's own repository. It differs from the project
// default the adopted workflows resolve to, so a takeover that let them inherit it shows.
const custodyReceivingRepo = "example/workflow-receiving"

// testEngineWorkflowHandover is the API case of v-workflow-handover. A receiving team's architect
// takes over two workflows by moving each under its own issue. The first ran on its own and its
// manager has released it: a done task with its credited report, branch, commits and pull request,
// a task whose step failed to start, an unclaimed task, a failed check verdict and an open
// question; the receiving architect claims it after the move. The second is a child with a live
// manager whose worker runs its current step; the receiving architect's move is refused until
// that manager acknowledges the handover, and the move itself transfers custody. Dispatch
// restarts after the acknowledgement and again after both custody changes commit. Then each old
// manager's late plan or acceptance is refused and the current worker's completion is credited to
// its own attempt. The separate single-node case (architect-a2-e4) runs a real worker and pushes
// the branch.
func testEngineWorkflowHandover(t *testing.T) {
	c := startWorkCustody(t)
	if _, err := c.db.Exec(t.Context(), `update projects set default_repo = $1 where key = 'LEGION'`, custodyRepo); err != nil {
		t.Fatal(err)
	}
	receiverID, receiver := c.session("LEGION")
	team := c.issue(map[string]any{"project": "LEGION", "title": "Receiving team", "spec": "The receiving team manages the work it adopts.",
		"repo": custodyReceivingRepo, "priority": 3})
	c.claim(team.Key, receiverID, receiver)

	// The first workflow ran on its own until its manager stopped.
	formerID, former := c.session("LEGION")
	independent := c.issue(map[string]any{"project": "LEGION", "title": "Independent workflow", "spec": "The independent workflow builds the parser.",
		"labels": []string{"handover-proof"}, "priority": 2})
	c.claim(independent.Key, formerID, former)
	document := &engineevent.EnginePlanDocumentRef{ArtifactID: independent.PrimaryArtifactID, Version: 1}
	c.committed(independent.Key, former, custodyPlan(1, document, custodyTask("built"), custodyTask("stalled"), custodyTask("waiting")))
	builtID, _ := c.start(independent.Key, former, custodyStart("built", nil, "implementer", "legion/"+independent.Key+"-built"))
	builderID, builder := c.session("LEGION")
	builtAttempt := c.running(independent.Key, builtID, builderID, "implementer")
	builtReport := c.credited(c.report(independent.Key, builder, builtID, builtAttempt, engineevent.EngineReportEvidence{
		StartCommit: new(custodyCommit('a')), EndCommit: new(custodyCommit('b')),
		PullRequests: []engineevent.EnginePullRequestHead{{Repo: custodyRepo, Number: 51, Head: custodyCommit('b')}},
	}))
	c.committed(independent.Key, former, custodyTerminal("built", "done"))
	stalledID, _ := c.start(independent.Key, former, custodyStart("stalled", nil, "implementer", "legion/"+independent.Key+"-stalled"))
	c.fact(independent.Key, stalledID, uuid.NewString(), nil, "implementer", "failed", "start_timeout")
	var verification struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	c.decode(c.call(http.MethodPost, "/api/v1/issues/"+independent.Key+"/artifacts", map[string]string{"name": "verification.md",
		"content": ":::check{#built when=\"before_merge\"}\nThe built task's files are present.\n:::\n"}, signedInAsThePerson, http.StatusCreated), &verification)
	c.approve(verification.Artifact.ID)
	c.call(http.MethodPost, "/api/v1/issues/"+independent.Key+"/results", map[string]string{"check": "built", "verdict": "fail",
		"commit": custodyCommit('b'), "observed": "One of the built files is missing."}, signedInAsThePerson, http.StatusCreated)
	var question struct {
		ID string `json:"id"`
	}
	c.decode(c.call(http.MethodPost, "/api/v2/issues/"+independent.Key+"/asks", map[string]any{
		"question": "Keep the parser's old flags?", "options": []any{map[string]any{"label": "Yes"}},
		"actor": map[string]string{"kind": "session", "id": formerID},
	}, former, http.StatusCreated), &question)
	c.call(http.MethodDelete, "/api/v2/issues/"+independent.Key+"/claim", map[string]any{
		"actor": map[string]string{"kind": "session", "id": formerID},
	}, former, http.StatusOK)
	planted := c.record(independent.Key)
	built, stalled, waiting := custodyTaskOf(planted, "built"), custodyTaskOf(planted, "stalled"), custodyTaskOf(planted, "waiting")
	if planted.Custodian != nil || planted.Plan == nil || planted.Plan.DocumentRef == nil || planted.Plan.DocumentRef.ArtifactID != independent.PrimaryArtifactID ||
		len(planted.Tasks) != 3 || len(planted.SessionRequests) != 2 || len(planted.Reports) != 1 || planted.Reports[0].ReportID != builtReport ||
		built.State != "done" || len(built.Steps) != 1 || built.Steps[0].RequestID != builtID ||
		stalled.State != "open" || len(stalled.Steps) != 1 || stalled.Steps[0].RequestID != stalledID ||
		stalled.Steps[0].LastSessionState == nil || *stalled.Steps[0].LastSessionState != "failed" || len(waiting.Steps) != 0 {
		t.Fatalf("the released workflow does not hold the work this case planted:\n%s", custodyPosition(planted))
	}
	if verdicts := c.verdicts(independent.Key); !slices.Equal(verdicts, []string{"fail"}) {
		t.Fatalf("the released workflow holds verdicts %v, want the one planted fail", verdicts)
	}

	// The second workflow is a child that inherits its priority and repository, has a live
	// manager, and its worker runs the current step.
	origin := c.issue(map[string]any{"project": "LEGION", "title": "Origin team", "spec": "The origin team started the formatter work.",
		"priority": 1})
	managerID, manager := c.session("LEGION")
	live := c.issue(map[string]any{"project": "LEGION", "title": "Live workflow", "spec": "The live workflow ships the formatter.",
		"parent": origin.Key})
	c.claim(live.Key, managerID, manager)
	c.committed(live.Key, manager, custodyPlan(1, nil, custodyTask("current")))
	currentID, _ := c.start(live.Key, manager, custodyStart("current", nil, "implementer", "legion/"+live.Key+"-current"))
	workerID, worker := c.session("LEGION")
	currentAttempt := c.running(live.Key, currentID, workerID, "implementer")
	if current := custodyTaskOf(c.record(live.Key), "current"); len(current.Steps) != 1 || current.Steps[0].RequestID != currentID ||
		current.Steps[0].RequestState != "open" || current.Steps[0].CurrentAttempt == nil || *current.Steps[0].CurrentAttempt != currentAttempt {
		t.Fatalf("the live workflow's worker is not on its current step: %+v", current)
	}
	delivering := c.fence(live.Key)
	c.call(http.MethodPut, "/api/v2/issues/"+live.Key+"/work-record/delivery-set", engineevent.EngineDeliverySetRequest{
		RequestID: uuid.NewString(), RunEpoch: delivering.run, ModeEpoch: delivering.mode, ExpectedRevision: delivering.revision,
		AuthorityEpoch: 1, ExpectedRecordRevision: delivering.record, VerificationVersion: 1, Delivers: "repository",
		PullRequests: []engineevent.EngineDeliveryPullRequest{{Repo: custodyRepo, Number: 44, TaskID: "current", CarrierIssue: live.Key}},
	}, manager, http.StatusOK)
	unmoved := c.recordWire(live.Key)
	status, answer := dispatchAnswerWith(t, c.dispatch.base, http.MethodPatch, "/api/v2/issues/"+live.Key, map[string]any{"parent": team.Key}, receiver)
	if after := c.read(live.Key); status != http.StatusForbidden || after.Parent == nil || *after.Parent != origin.Key ||
		!bytes.Equal(c.recordWire(live.Key), unmoved) {
		t.Fatalf("a live claim moved without an acknowledged handover: HTTP %d %s, parent %v", status, answer, after.Parent)
	}
	c.committed(live.Key, manager, custodyAcknowledge(team.Key))

	independentBefore, liveBefore := c.record(independent.Key), c.record(live.Key)
	metadataBefore, inheritedBefore := c.read(independent.Key), c.read(live.Key)
	c.restartDispatch()
	for _, key := range []string{independent.Key, live.Key} {
		c.call(http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"parent": team.Key}, receiver, http.StatusOK)
	}
	if after := c.record(independent.Key); after.Custodian != nil {
		t.Fatalf("take-in installed a custodian on the unclaimed issue %s: %s", independent.Key, *after.Custodian)
	}
	adoptedID, adopted := c.session("LEGION")
	c.claim(independent.Key, adoptedID, adopted)
	c.restartDispatch()

	for _, row := range []struct {
		key, custodian  string
		former, current func(*http.Request)
		before          engineevent.EngineWorkRecord
	}{{independent.Key, adoptedID, former, adopted, independentBefore}, {live.Key, receiverID, manager, receiver, liveBefore}} {
		after := c.record(row.key)
		if after.RunEpoch != row.before.RunEpoch || after.ModeEpoch != row.before.ModeEpoch {
			t.Fatalf("takeover restarted %s: epochs %d/%d became %d/%d", row.key, row.before.RunEpoch, row.before.ModeEpoch, after.RunEpoch, after.ModeEpoch)
		}
		if before, now := custodyPosition(row.before), custodyPosition(after); before != now {
			t.Fatalf("handover discarded the original work record of %s:\nbefore\n%s\nafter\n%s", row.key, before, now)
		}
		if after.Custodian == nil || *after.Custodian != row.custodian || after.ArchitectKind == nil || *after.ArchitectKind != "child" {
			t.Fatalf("custody of %s did not move to %s: custodian %v, architect kind %v", row.key, row.custodian, after.Custodian, after.ArchitectKind)
		}
		if before, now := custodyWork(t, row.before), custodyWork(t, after); !bytes.Equal(before, now) {
			t.Fatalf("takeover changed the work record of %s beyond its manager:\nbefore %s\nafter  %s", row.key, before, now)
		}
		if parent := c.read(row.key).Parent; parent == nil || *parent != team.Key {
			t.Fatalf("%s is not under the receiving team's issue %s: parent %v", row.key, team.Key, parent)
		}
		c.call(http.MethodGet, "/api/v2/issues/"+row.key+"/work-record", nil, row.former, http.StatusForbidden)
		c.call(http.MethodGet, "/api/v2/issues/"+row.key+"/work-record", nil, row.current, http.StatusOK)
	}
	if adopted := c.record(team.Key); len(adopted.Tasks) != 0 || len(adopted.SessionRequests) != 0 {
		t.Fatalf("the receiving team's issue copied adopted work:\n%s", custodyPosition(adopted))
	}
	metadataAfter, inheritedAfter := c.read(independent.Key), c.read(live.Key)
	if metadataAfter.Title != metadataBefore.Title || !slices.Equal(metadataAfter.Labels, metadataBefore.Labels) ||
		!custodySameInt(metadataAfter.Priority, metadataBefore.Priority) || metadataBefore.Priority == nil ||
		metadataAfter.PrimaryArtifactID != metadataBefore.PrimaryArtifactID || inheritedAfter.PrimaryArtifactID != inheritedBefore.PrimaryArtifactID {
		t.Fatalf("takeover changed the adopted workflows' requirements or human metadata: %+v became %+v", metadataBefore, metadataAfter)
	}
	// R30: adoption keeps the effective repository and the human metadata a workflow inherited,
	// unless a separately authorized change alters them. The receiving issue names another
	// repository and priority, so inheriting either from it would change them.
	for _, row := range []struct {
		key           string
		before, after custodyIssue
		priority      int
	}{{independent.Key, metadataBefore, metadataAfter, 2}, {live.Key, inheritedBefore, inheritedAfter, 1}} {
		if row.before.ResolvedRepo == nil || *row.before.ResolvedRepo != custodyRepo || !custodySameInt(row.before.ResolvedPriority, &row.priority) {
			t.Fatalf("%s resolved to repository %v and priority %v before the handover, want %s and %d",
				row.key, row.before.ResolvedRepo, row.before.ResolvedPriority, custodyRepo, row.priority)
		}
		if row.after.ResolvedRepo == nil || *row.after.ResolvedRepo != custodyRepo || !custodySameInt(row.after.ResolvedPriority, &row.priority) {
			t.Fatalf("takeover changed the effective repository or priority of %s to %v and %v, want %s and %d",
				row.key, row.after.ResolvedRepo, row.after.ResolvedPriority, custodyRepo, row.priority)
		}
	}
	var ask struct {
		State    string  `json:"state"`
		IssueKey *string `json:"issue_key"`
	}
	c.decode(c.call(http.MethodGet, "/api/v2/asks/"+question.ID, nil, c.person, http.StatusOK), &ask)
	if ask.State != "open" || ask.IssueKey == nil || *ask.IssueKey != independent.Key {
		t.Fatalf("the pending question did not stay open on the original work: %+v", ask)
	}
	if verdicts := c.verdicts(independent.Key); !slices.Equal(verdicts, []string{"fail"}) {
		t.Fatalf("transfer changed the adopted workflow's verdicts to %v, want the one fail it had", verdicts)
	}
	if verdicts := c.verdicts(live.Key); len(verdicts) != 0 {
		t.Fatalf("transfer recorded verdicts %v on the live workflow", verdicts)
	}

	for _, late := range []struct {
		key, command string
		who          func(*http.Request)
		action       any
	}{
		{live.Key, "plan", manager, custodyPlan(2, nil, custodyTask("current"), custodyTask("replacement"))},
		{live.Key, "acceptance", manager, custodyTerminal("current", "done")},
		{independent.Key, "plan", former, custodyPlan(2, document, custodyTask("replacement"))},
	} {
		unchanged := c.recordWire(late.key)
		status, answer := c.decide(late.key, late.who, late.action)
		if status != http.StatusForbidden || custodyRefusal(answer) != "not_custodian" || !bytes.Equal(c.recordWire(late.key), unchanged) {
			t.Fatalf("old manager's late command acted after handover: its %s on %s answered HTTP %d %+v", late.command, late.key, status, answer)
		}
	}

	finished := c.credited(c.report(live.Key, worker, currentID, currentAttempt, engineevent.EngineReportEvidence{
		StartCommit: new(custodyCommit('c')), EndCommit: new(custodyCommit('d')),
	}))
	completed := c.record(live.Key)
	var report *engineevent.EngineWorkReport
	for i := range completed.Reports {
		if completed.Reports[i].ReportID == finished {
			report = &completed.Reports[i]
		}
	}
	if report == nil || report.RequestID != currentID || report.SessionAttempt == nil || *report.SessionAttempt != currentAttempt ||
		report.Author.Session != workerID || report.Late || completed.Custodian == nil || *completed.Custodian != receiverID {
		t.Fatalf("the current worker's completion after the handover is not its own on-time report under the new manager:\n%s", custodyPosition(completed))
	}
	t.Logf("workflow-handover: %s and %s moved under %s with their plans, steps, attempts, reports, verdict and question; the old managers' late commands were refused and the current worker's report was credited",
		independent.Key, live.Key, team.Key)
}

// custodyTaskOf is the task id of record, or a task in state "missing" when record has none.
func custodyTaskOf(record engineevent.EngineWorkRecord, id string) engineevent.EngineWorkTask {
	for _, task := range record.Tasks {
		if task.TaskID == id {
			return task
		}
	}
	return engineevent.EngineWorkTask{TaskID: id, State: "missing"}
}

// custodyWork is record without what a change of manager changes: its custodian, its architect
// kind and its authority epoch.
func custodyWork(t *testing.T, record engineevent.EngineWorkRecord) []byte {
	t.Helper()
	record.Custodian, record.ArchitectKind, record.AuthorityEpoch = nil, nil, 0
	wire, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// verdicts are the verdicts of the results recorded for key's checks, oldest first.
func (c *workCustodyRig) verdicts(key string) []string {
	c.t.Helper()
	rows, err := c.db.Query(c.t.Context(), `select verdict from check_results where check_issue_key = $1 order by created_at, id`, key)
	if err != nil {
		c.t.Fatal(err)
	}
	verdicts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		c.t.Fatal(err)
	}
	return verdicts
}
