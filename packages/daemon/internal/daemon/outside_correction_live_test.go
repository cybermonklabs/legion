//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestIndependentSignedOutsideCorrectionAndReplay(t *testing.T) {
	testIndependentSignedOutsideCorrection(t, false)
}

func TestIndependentSignedOutsideProducerReport(t *testing.T) {
	testIndependentSignedOutsideCorrection(t, true)
}

func testIndependentSignedOutsideCorrection(t *testing.T, producerOnly bool) {
	t.Helper()
	const correctedRepo = "example-org/contributor"
	outside643Stage("composed_services_starting")
	f := newComposedOutsideOn(t, "outside630-stale-review", nil, true)
	f.sourceApp(f.home, f.other)
	replayGate, retirementGate, releaseGate := newOutside643ReplayGate(), newOutside643ReplayGate(), newOutside643ReplayGate()
	configure := f.other.tune
	f.other.tune = func(o *overrides) {
		configure(o)
		o.beforeTaskSnapshot = func(ctx context.Context, issue string) {
			retirementGate.beforeSnapshot(ctx, issue)
			replayGate.beforeSnapshot(ctx, issue)
			releaseGate.beforeSnapshot(ctx, issue)
		}
	}
	defer replayGate.release()
	defer retirementGate.release()
	defer releaseGate.release()
	listener := f.deliveryListener()
	dispatchLog := filepath.Join(composedEvidence(t), f.name+"-dispatch.log")
	testwait.WithinPolling(t, 45*time.Second, testwait.Poll, "Dispatch's CI record watch to attach before any pull request opens", func() bool {
		body, err := os.ReadFile(dispatchLog)
		return err == nil && bytes.Contains(body, []byte("dispatch delivery: the CI record watch attached"))
	})
	f.home.boot()
	f.other.boot()
	outside643Stage("two_daemons_booted")
	phase, fault, mark := "team_admission", "", f.proxy.count()
	watch := ""
	advance := func(next string) {
		outside643Stage(phase)
		phase, mark, watch = next, f.proxy.count(), ""
	}
	defer func() {
		if t.Failed() && phase != "" {
		if fault == "" {
			f.proxy.mu.Lock()
			for _, row := range f.proxy.records[mark:] {
				if watch == "" || !strings.HasPrefix(row.Route, watch) { continue }
				if phase == "producer_report_submit" {
					if row.Method != http.MethodPut || row.Route != watch { continue }
					fault = outside663ReportSubmitFault(row.Scheme, row.Status, true)
				}
				if fault == "" && row.Status >= 400 {
					switch row.Status {
					case http.StatusForbidden: fault = "mounted_forbidden"
					case http.StatusConflict: fault = "mounted_conflict"
					default: fault = "mounted_error"
					}
				}
				if fault != "" { break }
			}
			f.proxy.mu.Unlock()
		}
		if fault == "" {
			switch phase {
			case "producer_report_submit": fault = outside663ReportSubmitFault("", 0, false)
			case "producer_receipt_readback": fault = "receipt_readback_failed"
			case "producer_process_end": fault = "process_end_failed"
			case "producer_receipt_census": fault = "receipt_census_failed"
			default: fault = "no_mounted_refusal"
			}
		}
			fmt.Println("OUTSIDE651_SETUP", phase, fault)
		}
	}()
	executing := f.issue(f.other, "Team reviewing an original delivery", "backlog", "")
	watch = "/api/v2/issues/" + executing.Key + "/"
	f.admitWithApprovedSpec(f.other, executing)
	advance("architect_plan")
	watch = composedTakePath(executing.Key, composedPlanTask)
	team := f.planTeam(f.other, executing.Key)
	advance("source_approval_pull")
	source := f.issue(f.home, "Original issue with an inherited review", "backlog", "")
	if source.Key == team.issue || f.home.cfg.Project == team.rig.cfg.Project || team.attempt == "" {
		t.Fatalf("setup requires an original issue and a distinct executing project with a current plan grant: source=%q team_issue=%q home_project=%q team_project=%q team_attempt=%q", source.Key, team.issue, f.home.cfg.Project, team.rig.cfg.Project, team.attempt)
	}
	watch = "/api/v2/issues/" + source.Key + "/"
	f.home.approve(source.PrimaryArtifactID)
	pull := f.openDeliveryPull(listener, source.Key, claim.IssueBranch(source.Key), "main")
	f.waitForPullOfIssue(pull, source.Key)
	advance("plan_selection")
	produce := composedOutsideTask("produce")
	produce["repository"], produce["pull_request"], produce["merges"] = composedSourceRepo, pull.number, true
	review := composedTaskAs("review", "reviewer")
	review["attests"] = []string{"produce"}
	consume := composedCheckingTask("consume", "produce", "review")
	consume["repository"] = composedSourceRepo
	discard := composedOutsideTask("discard")
	late := composedOutsideTask("late")
	retire := composedOutsideTask("retire")
	sibling := composedCheckingTask("sibling", "produce", "review")
	sibling["repository"] = composedSourceRepo
	artifact := f.document(source.Key, "produce", "review", "consume", "sibling", "discard", "late", "retire", "custody-check")
	plan := uuid.NewString()
	planBody := composedPlanBody("owner", artifact, 1, produce, review, consume, sibling, discard, late, retire, outside651CustodyCheck("discard", "late", "retire"))
	planBody["actor"] = map[string]string{"kind":"session","id":dispatch.DaemonSession(f.home.cfg.Project)}
	planPath := "/api/v2/issues/" + source.Key + "/plans/" + plan
	watch = planPath
	planAnswer := f.callWith(f.clients[f.home], "original-plan", http.MethodPut, planPath, planBody, http.StatusOK, http.StatusBadRequest)
	for _, row := range f.proxy.since(t, mark) {
		if row.Method != http.MethodPut || row.Route != planPath { continue }
		if row.Status == http.StatusOK { advance("producer_take"); break }
		fault = "mounted_error"
		if row.Status == http.StatusBadRequest && row.Code == "PLAN_INPUT" {
			fault = "plan_input"
			var problem struct { Error string }
			if json.Unmarshal(planAnswer,&problem) == nil && strings.Contains(problem.Error,"duplicates the binding of pull request") {
				fault = "plan_input_duplicate_pull"
			}
		}
		t.Fatalf("initial_plan_refused: status=%d want=%d code=%q fault=%q body=%s", row.Status, http.StatusOK, row.Code, fault, planAnswer)
	}
	if phase != "producer_take" { t.Fatalf("initial_plan_answer_not_observed: phase=%q want=%q body=%s", phase, "producer_take", planAnswer) }

	db, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatalf("connect to isolated Dispatch for the exact workflow census: err=%v", err)
	}
	defer db.Close(t.Context())
	issueKeys := func() []string {
		t.Helper()
		var keys []string
		if err := db.QueryRow(t.Context(), `select array_agg(key order by key) from issues`).Scan(&keys); err != nil ||
			!slices.Contains(keys, source.Key) || !slices.Contains(keys, team.issue) {
			t.Fatalf("UNKNOWN: the isolated issue census did not enumerate the original and executing issues: err=%v keys=%q source=%q team_issue=%q", err, keys, source.Key, team.issue)
		}
		return keys
	}
	originalKeys := issueKeys()
	producerSlot := f.workflow("producer-ready", source.Key).slot(t, "produce")
	watch = composedTakePath(source.Key, producerSlot.Key)
	producerGrant := f.takeFor("take-original-producer", team, source.Key, producerSlot.Key, composedSourceRepo, "implementer", producerSlot.ReadinessRevision, http.StatusOK)
	advance("producer_launch")
	watch = "/api/v2/issues/" + source.Key + "/runs/" + producerGrant.Attempt + "/launches/"
	producer := f.workerFor(team.rig, source.Key, claim.RoleImplementer, producerSlot.Key)
	if producer.start.Attempt != producerGrant.Attempt || producer.start.TeamIssue != team.issue {
		t.Fatalf("the original producer did not start under the executing team's exact grant: start_attempt=%q grant_attempt=%q start_team_issue=%q team_issue=%q", producer.start.Attempt, producerGrant.Attempt, producer.start.TeamIssue, team.issue)
	}
	advance("producer_report_submit")
	producerRunPath := "/api/v2/issues/" + source.Key + "/runs/" + producerGrant.Attempt
	watch = producerRunPath + "/reports"
	producerResult := f.submitWorkerReport(producer, composedWorkerReportInput{WaitForStop: true, Facts: report.Facts{
		Summary: "Proposed work on the original pull", Commit: pull.head, PullRequest: pull.result(), Body: `{}`,
	}})
	var producerWrites int
	for _, row := range f.proxy.since(t, mark) {
		if row.Method == http.MethodPut && row.Route == watch {
			if row.Scheme != "DPoP" || row.Status != http.StatusOK { t.Fatalf("producer_report_not_signed_and_accepted: scheme=%q want=%q status=%d want=%d code=%q", row.Scheme, "DPoP", row.Status, http.StatusOK, row.Code) }
			producerWrites++
		}
	}
	if producerWrites != 1 { t.Fatalf("producer_report_did_not_mount_exactly_once: writes=%d want=%d", producerWrites, 1) }
	advance("producer_receipt_readback")
	watch = "/api/v2/issues/" + source.Key + "/workflow"
	f.completed("producer-accepted-before-correction", source.Key, producer, producerResult)
	if observed := outside630Attempt(t, outside643View(t, f, team, source.Key), producer.start.Attempt); !outside663ReadbackMatches(observed.Report, producerResult) {
		gotReport, _ := json.Marshal(observed.Report)
		wantReport, _ := json.Marshal(producerResult)
		t.Fatalf("producer_receipt_readback_did_not_match_exact_report: got=%s want=%s", gotReport, wantReport)
	}
	advance("producer_process_end")
	oldWriter, producerLocator := outside630BoundWriter(t, f, team, producer.start)
	outside630EndWriter(t, f, team, producer.start, producerLocator)
	advance("producer_receipt_census")
	f.assertSingleWorkerReport("producer-history-before-correction", producerResult)
	advance("")
	outside643Stage("original_producer_signed")
	if producerOnly {
		return
	}
	outside651OrdinaryFence(t, f, db, team, source.Key, correctedRepo)
	fence := outside643Fence(t, f, db, team, source.Key, correctedRepo)

	dispatchCallAs(t, f.board.base, http.MethodPatch, "/api/v2/issues/"+source.Key, map[string]string{"repo": correctedRepo}, nil, asPerson)
	client := f.clients[team.rig]
	read := func(label string) dispatch.WorkflowSnapshot {
		t.Helper()
		var view dispatch.WorkflowSnapshot
		body := f.callWith(client, label, http.MethodGet, "/api/v2/issues/"+source.Key+"/workflow", nil, http.StatusOK)
		viewErr := json.Unmarshal(body, &view)
		if viewErr != nil || view.Issue != source.Key || view.Project != f.home.cfg.Project ||
			view.Repository == nil || *view.Repository != correctedRepo || view.Plan == nil || view.Plan.ID != plan ||
			view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != artifact || view.Plan.Version == nil || *view.Plan.Version != 1 ||
			view.Tasks == nil || view.Attempts == nil {
			gotRepository, gotPlan, gotArtifact, gotVersion := "<nil>", "<nil>", "<nil>", "<nil>"
			if view.Repository != nil {
				gotRepository = *view.Repository
			}
			if view.Plan != nil {
				gotPlan = view.Plan.ID
				if view.Plan.ArtifactID != nil {
					gotArtifact = *view.Plan.ArtifactID
				}
				if view.Plan.Version != nil {
					gotVersion = fmt.Sprint(*view.Plan.Version)
				}
			}
			t.Fatalf("UNKNOWN: workflow did not enumerate the corrected original issue, selected plan, and attempt population: err=%v issue=%q want=%q project=%q want=%q repository=%q want=%q plan=%q want=%q artifact=%q want=%q version=%q want=%d tasks_nil=%t attempts_nil=%t body=%s", viewErr, view.Issue, source.Key, view.Project, f.home.cfg.Project, gotRepository, correctedRepo, gotPlan, plan, gotArtifact, artifact, gotVersion, 1, view.Tasks == nil, view.Attempts == nil, body)
		}
		old := outside630Attempt(t, view, producer.start.Attempt)
		if old.Report == nil || !old.Report.ForLaunch(source.Key, producer.start.Attempt, producer.start.Launch, producer.start.Session) ||
			old.Report.ID != producerResult.ID || !old.Report.Facts.SameAs(producerResult.Facts) {
			gotReport, _ := json.Marshal(old.Report)
			wantReport, _ := json.Marshal(producerResult)
			t.Fatalf("the original producer report or its launch identity changed: got=%s want=%s want_issue=%q want_run=%q want_launch=%d want_session=%q", gotReport, wantReport, source.Key, producer.start.Attempt, producer.start.Launch, producer.start.Session)
		}
		return view
	}
	ready := func(label string) dispatch.WorkflowTaskSlot {
		t.Helper()
		view := read(label)
		slot := outside630Slot(t, view, "review")
		if !view.Open || !slot.Ready || slot.Attempt != "" || slot.TeamRun != "" || slot.TakeRepository != composedSourceRepo || slot.Role != "reviewer" ||
			!slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
				return p.Repository == composedSourceRepo && p.Number == pull.number && p.Head == pull.head && p.State == "open"
			}) {
			t.Fatalf("the unheld reviewer does not offer the unchanged original pull and source-repository entitlement: open=%t ready=%t attempt=%q team_run=%q take_repository=%q want=%q role=%q want=%q pulls=%+v want_pull_repository=%q want_pull_number=%d want_pull_head=%q want_pull_state=%q", view.Open, slot.Ready, slot.Attempt, slot.TeamRun, slot.TakeRepository, composedSourceRepo, slot.Role, "reviewer", view.PullRequests, composedSourceRepo, pull.number, pull.head, "open")
		}
		if slot := outside630Slot(t, view, "consume"); slot.Ready || slot.Attempt != "" {
			t.Fatalf("the downstream slot became ready before the reviewer reported: key=%q ready=%t attempt=%q", slot.Key, slot.Ready, slot.Attempt)
		}
		return slot
	}
	before := ready("corrected-review-ready")
	path := "/api/v2/issues/" + source.Key + "/tasks/" + url.PathEscape(before.Key) + "/take"
	wrongRepo := report.TaskTake{
		DependencyInputs: before.DependencyInputs,
		TeamIssue: team.issue, TeamRun: team.run, ArchitectSession: team.architectSession,
		RequestID: uuid.NewString(), ReadinessRevision: before.ReadinessRevision,
		Capability: &report.TaskCapability{Repository: correctedRepo, Role: "reviewer"},
	}
	wrongRepoBody := f.callWith(client, "deny-corrected-repository-for-inherited-review", http.MethodPost, path, wrongRepo, http.StatusConflict)
	outside630Refusal(t, wrongRepoBody, "TASK_TAKE_SUPERSEDED", "")
	census := outside643Census(t, db, team, source.Key, before.Key, wrongRepo, report.TaskTake{}, "")
	if census != [5]int{1,1,0,0,1} {
		t.Fatalf("inherited_wrong_repository_wrote_a_grant_or_no_durable_refusal: census=%v want=%v", census, [5]int{1,1,0,0,1})
	}

	gate := outside630HoldTake(t, f, path)
	type takeAnswer struct {
		status int
		body   []byte
	}
	answers := make(chan takeAnswer, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	architect := team.rig.architects[team.issue]
	args := map[string]string{
		"grantId": sessionGrants(t, team.rig.d, architect.session, architect.secret, team.issue)(),
		"issue":   source.Key, "task": before.Key,
	}
	oldMark := f.proxy.count()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		status, body := team.rig.d.requestUnder(ctx, http.MethodPost, "/legion/v1/tasks/take", args, false)
		answers <- takeAnswer{status, body}
	}()
	defer func() {
		gate.open()
		<-finished
	}()
	wire := gate.receive(t)
	checkWire := func(seen outside630Take, slot dispatch.WorkflowTaskSlot) {
		t.Helper()
		if seen.path != path || !seen.signed || seen.request.TeamIssue != team.issue || seen.request.TeamRun != team.run ||
			seen.request.ArchitectSession != team.architectSession || uuid.Validate(seen.request.RequestID) != nil ||
			seen.request.ReadinessRevision != slot.ReadinessRevision || seen.request.HeldAttempt != "" || seen.request.Retry != nil ||
			seen.request.Capability == nil || *seen.request.Capability != (report.TaskCapability{Repository: composedSourceRepo, Role: "reviewer"}) {
			t.Fatalf("review Take did not carry the exact signed executing authority, task, repository and readiness: path=%q want=%q signed=%t team_issue=%q want=%q team_run=%q want=%q architect_session=%q want=%q request_id=%q request_id_err=%v readiness=%d want=%d held_attempt=%q retry=%+v capability=%+v want_capability=%+v", seen.path, path, seen.signed, seen.request.TeamIssue, team.issue, seen.request.TeamRun, team.run, seen.request.ArchitectSession, team.architectSession, seen.request.RequestID, uuid.Validate(seen.request.RequestID), seen.request.ReadinessRevision, slot.ReadinessRevision, seen.request.HeldAttempt, seen.request.Retry, seen.request.Capability, report.TaskCapability{Repository: composedSourceRepo, Role: "reviewer"})
		}
		inputs, _ := json.Marshal(seen.request.DependencyInputs)
		wanted, _ := json.Marshal(slot.DependencyInputs)
		if !bytes.Equal(inputs, wanted) {
			t.Fatalf("review Take did not carry the current qualified inputs: got=%s want=%s", inputs, wanted)
		}
	}
	paused := ready("exact-pending-reservation-before-event")
	checkWire(wire, paused)
	if paused.Key != before.Key || paused.ReadinessRevision < before.ReadinessRevision {
		t.Fatalf("the gate captured a different or older reviewer task: key=%q want=%q readiness=%d want_at_least=%d", paused.Key, before.Key, paused.ReadinessRevision, before.ReadinessRevision)
	}
	readLocal := func(requestID, wantAttempt string, wantRefused bool) outside630Reservation {
		t.Helper()
		var saved outside630Reservation
		err := team.rig.pool.QueryRow(t.Context(), `select request_id::text, issue, task_key, team_run::text, readiness_revision,
			take_basis->'capability'->>'repository', take_basis->'capability'->>'role', refused, coalesce(attempt::text, '')
			from task_take_requests where request_id = $1::uuid`, requestID).
			Scan(&saved.ID, &saved.Issue, &saved.Task, &saved.Team, &saved.Revision, &saved.Repository, &saved.Role, &saved.Refused, &saved.Attempt)
		if err != nil || saved.ID != requestID || saved.Issue != source.Key || saved.Task != before.Key || saved.Team != team.run ||
			saved.Repository != composedSourceRepo || saved.Role != "reviewer" || saved.Refused != wantRefused || saved.Attempt != wantAttempt {
			t.Fatalf("the exact local reviewer reservation %s did not enumerate the expected custody and terminal state: err=%v saved=%+v want_issue=%q want_task=%q want_team=%q want_repository=%q want_role=%q want_refused=%t want_attempt=%q", requestID, err, saved, source.Key, before.Key, team.run, composedSourceRepo, "reviewer", wantRefused, wantAttempt)
		}
		return saved
	}
	old := readLocal(wire.request.RequestID, "", false)
	if old.Revision != wire.request.ReadinessRevision {
		t.Fatalf("the held outbound Take is not the saved pending reservation: saved_revision=%d wire_revision=%d", old.Revision, wire.request.ReadinessRevision)
	}
	noGrant := func(label string) {
		t.Helper()
		var slots, grants, attempts int
		err := db.QueryRow(t.Context(), `select
			(select count(*) from workflow_task_slots where issue_key = $1 and task_key = $2),
			(select count(*) from workflow_task_take_requests where issue_key = $1 and task_key = $2 and attempt is not null),
			(select count(*) from workflow_task_attempts where issue_key = $1 and task_key = $2)`, source.Key, before.Key).
			Scan(&slots, &grants, &attempts)
		if err != nil || slots != 1 || grants != 0 || attempts != 0 {
			t.Fatalf("%s: wanted one enumerated reviewer slot, no grant and no attempt; got slots=%d grants=%d attempts=%d err=%v", label, slots, grants, attempts, err)
		}
		outside630Starts(t, f, team, source.Key, claim.RoleReviewer, before.Key)
	}
	noGrant("before the gated request reaches Dispatch")

	const checkRun = 630001
	f.reviewPassChecks(listener, pull, []composedReviewCheck{{name: "outside630-readiness", state: "completed", conclusion: "success", id: checkRun}})
	var current dispatch.WorkflowTaskSlot
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the original review to acquire a newer readiness before the held Take reaches Dispatch", func() bool {
		current = ready("after-same-head-check-settlement")
		return current.ReadinessRevision > old.Revision
	})
	if current.Key != paused.Key || !slices.Equal(current.DependencyInputs, paused.DependencyInputs) {
		t.Fatalf("check settlement changed the task or its qualified inputs instead of advancing its readiness: key=%q want=%q inputs=%+v want=%+v", current.Key, paused.Key, current.DependencyInputs, paused.DependencyInputs)
	}
	gate.open()
	var first takeAnswer
	select {
	case first = <-answers:
	case <-finished:
		select {
		case first = <-answers:
		default:
			t.Fatalf("the daemon did not answer the held Take: finished=closed answers=%d ctx_err=%v", len(answers), ctx.Err())
		}
	case <-ctx.Done():
		t.Fatalf("the daemon did not answer the held Take: ctx_err=%v answers=%d", ctx.Err(), len(answers))
	}
	var staleSends []proxyRecord
	for _, sent := range f.proxy.since(t, oldMark) {
		if sent.Method == http.MethodPost && sent.Route == path {
			staleSends = append(staleSends, sent)
		}
	}
	if first.status != http.StatusConflict || len(staleSends) != 1 || staleSends[0].Scheme != "DPoP" ||
		staleSends[0].Status != http.StatusConflict || staleSends[0].Code != "RUN_REPORT_CONFLICT" {
		t.Fatalf("expected one genuine Dispatch conflict returned by the daemon; daemon=%d upstream_count=%d upstream=%+v body=%s", first.status, len(staleSends), staleSends, first.body)
	}
	outside630Refusal(t, first.body, "TASK_TAKE_REFUSED", "")
	refused := readLocal(old.ID, "", true)
	if refused.Revision != old.Revision {
		t.Fatalf("the daemon did not refuse the same saved reservation: refused_revision=%d want=%d", refused.Revision, old.Revision)
	}
	noGrant("after the real Dispatch 409")
	outside643Stage("stale_review_take_refused")
	current = ready("ready-after-refused-reservation")
	if current.Key != old.Task || current.ReadinessRevision <= old.Revision || !slices.Equal(current.DependencyInputs, paused.DependencyInputs) {
		t.Fatalf("the post-conflict workflow did not retain the original task and its inputs at newer readiness: key=%q want=%q readiness=%d want_above=%d inputs=%+v want=%+v", current.Key, old.Task, current.ReadinessRevision, old.Revision, current.DependencyInputs, paused.DependencyInputs)
	}

	status, body, sends := f.requestDaemonTake("take-review-at-current-readiness", team, source.Key, outside630DaemonSlot(current))
	freshWire := gate.receive(t)
	checkWire(freshWire, current)
	var grant api.TaskTakeResponse
	var grantErr error
	grantFailed := status != http.StatusOK || len(sends) != 1 || sends[0].Status != http.StatusOK || sends[0].Scheme != "DPoP" ||
		freshWire.request.RequestID == old.ID
	if !grantFailed {
		grantErr = json.Unmarshal(body, &grant)
		grantFailed = grantErr != nil || grant.Issue != source.Key || grant.Task != old.Task || grant.Attempt == ""
	}
	if grantFailed {
		t.Fatalf("the replacement was not one signed grant on the original task; daemon=%d upstream_count=%d upstream=%+v request_id=%q refused_request_id=%q err=%v grant=%+v want_issue=%q want_task=%q body=%s", status, len(sends), sends, freshWire.request.RequestID, old.ID, grantErr, grant, source.Key, old.Task, body)
	}
	fresh := readLocal(freshWire.request.RequestID, grant.Attempt, false)
	if fresh.Revision != current.ReadinessRevision {
		t.Fatalf("the accepted grant is not the fresh reservation at current readiness: fresh_revision=%d want=%d", fresh.Revision, current.ReadinessRevision)
	}
	worker := f.workerFor(team.rig, source.Key, claim.RoleReviewer, before.Key)
	view := read("confirmed-reviewer-on-original-pull")
	attempt := outside630Attempt(t, view, grant.Attempt)
	reviewSlotAttempt := ""
	reviewFailed := worker.start.Attempt != grant.Attempt || worker.start.Issue != source.Key || worker.start.TeamIssue != team.issue ||
		worker.start.Session == producer.start.Session || !attempt.Current || attempt.TeamIssue != team.issue || attempt.TeamRun != team.run ||
		attempt.TeamProject != team.rig.cfg.Project || attempt.PlanID != plan || attempt.PlanVersion != 1
	if !reviewFailed {
		reviewSlotAttempt = outside630Slot(t, view, "review").Attempt
		reviewFailed = reviewSlotAttempt != grant.Attempt ||
			!slices.Equal(attempt.Inputs, []dispatch.WorkflowInput{{Attempt: producer.start.Attempt, Attests: true}}) || len(attempt.Launches) != 1
	}
	if reviewFailed {
		t.Fatalf("the reviewer did not start once under the new authority, attesting the original producer: start_attempt=%q want=%q start_issue=%q want=%q start_team_issue=%q want=%q start_session=%q producer_session=%q current=%t team_issue=%q want=%q team_run=%q want=%q team_project=%q want=%q plan=%q want=%q plan_version=%d want=%d review_slot_attempt=%q inputs=%+v want=%+v launches=%d want=%d", worker.start.Attempt, grant.Attempt, worker.start.Issue, source.Key, worker.start.TeamIssue, team.issue, worker.start.Session, producer.start.Session, attempt.Current, attempt.TeamIssue, team.issue, attempt.TeamRun, team.run, attempt.TeamProject, team.rig.cfg.Project, attempt.PlanID, plan, attempt.PlanVersion, 1, reviewSlotAttempt, attempt.Inputs, []dispatch.WorkflowInput{{Attempt: producer.start.Attempt, Attests: true}}, len(attempt.Launches), 1)
	}
	launch := attempt.Launches[0]
	if err := db.QueryRow(t.Context(), `select binding_id::text from workflow_run_launches
		where issue_key = $1 and run_id = $2::uuid and launch = $3 and session = $4`,
		source.Key, grant.Attempt, launch.Number, worker.start.Session).Scan(&launch.BindingID); err != nil {
		t.Fatalf("UNKNOWN: Dispatch did not enumerate the current reviewer's exact binding: err=%v issue=%q run=%q launch=%d session=%q", err, source.Key, grant.Attempt, launch.Number, worker.start.Session)
	}
	var repoID, pullID int64
	if err := db.QueryRow(t.Context(), `select pull_repository_id, pull_request_id from pull_request_heads
		where issue_key = $1 and repo = $2 and number = $3 and head_sha = $4`, source.Key, composedSourceRepo, pull.number, pull.head).
		Scan(&repoID, &pullID); err != nil || repoID <= 0 || pullID <= 0 {
		t.Fatalf("UNKNOWN: listener did not enumerate the signed repository and pull identities: err=%v repository_id=%d pull_id=%d issue=%q repo=%q number=%d head=%q", err, repoID, pullID, source.Key, composedSourceRepo, pull.number, pull.head)
	}
	if launch.Session != worker.start.Session || launch.Number != worker.start.Launch || launch.BindingID != worker.start.BindingID ||
		launch.ReportWriteRoute != report.DurableWriteRoute || launch.Placement == nil || launch.Placement.Repository != composedSourceRepo ||
		launch.Placement.PullRequest != pull.number || launch.Placement.RepositoryID != repoID || launch.Placement.PullID != pullID || launch.Placement.Revision != pull.head {
		t.Fatalf("the replacement launch did not use the exact signed repository, pull and revision: session=%q want=%q number=%d want=%d binding=%q want=%q report_write_route=%q want=%q placement=%+v want_repository=%q want_pull=%d want_repository_id=%d want_pull_id=%d want_revision=%q", launch.Session, worker.start.Session, launch.Number, worker.start.Launch, launch.BindingID, worker.start.BindingID, launch.ReportWriteRoute, report.DurableWriteRoute, launch.Placement, composedSourceRepo, pull.number, repoID, pullID, pull.head)
	}
	outside630Starts(t, f, team, source.Key, claim.RoleReviewer, before.Key, grant.Attempt)
	status, body, sends = f.requestDaemonTake("replay-review-grant", team, source.Key, outside630DaemonSlot(current))
	replayWire := gate.receive(t)
	var replay api.TaskTakeResponse
	var replayErr error
	replayFailed := status != http.StatusOK
	if !replayFailed {
		replayErr = json.Unmarshal(body, &replay)
		replayFailed = replayErr != nil || replay != grant || len(sends) != 1 ||
			sends[0].Scheme != "DPoP" || sends[0].Status != http.StatusOK || sends[0].HeldAttempt != grant.Attempt ||
			!replayWire.signed || replayWire.request.HeldAttempt != grant.Attempt || replayWire.request.TeamRun != team.run ||
			replayWire.request.ArchitectSession != team.architectSession
	}
	if replayFailed {
		t.Fatalf("a real replay did not observe that one held grant: daemon=%d err=%v replay=%+v want=%+v upstream_count=%d upstream=%+v signed=%t held_attempt=%q want=%q team_run=%q want=%q architect_session=%q want=%q body=%s", status, replayErr, replay, grant, len(sends), sends, replayWire.signed, replayWire.request.HeldAttempt, grant.Attempt, replayWire.request.TeamRun, team.run, replayWire.request.ArchitectSession, team.architectSession, body)
	}
	outside643Stage("review_grant_replayed")

	facts := report.Facts{Summary: "Reviewed the original producer revision", Verdict: "pass", Commit: pull.head, Body: `{}`}
	reportPath := "/api/v2/issues/" + source.Key + "/runs/" + grant.Attempt + "/reports"
	reportMark := f.proxy.count()
	wrong := f.callKeyedWith(&http.Client{Transport: oldWriter, Timeout: 20 * time.Second}, "deny-ended-producer-as-review-author",
		http.MethodPut, reportPath, uuid.NewString(), report.Submission{Launch: worker.start.Launch, BindingID: worker.start.BindingID, Facts: facts}, http.StatusForbidden)
	outside630Refusal(t, wrong, "RUN_REPORT_FORBIDDEN", "the report requires the launch's exact worker session, proven by its credential")
	if a := outside630Attempt(t, read("wrong-author-created-no-report"), grant.Attempt); a.Report != nil {
		t.Fatalf("the ended producer's signed request created a report for the reviewer: report=%+v", a.Report)
	}
	receipt := f.submitWorkerReport(worker, composedWorkerReportInput{Facts: facts, Replay: true})
	var reportStatuses []int
	for _, record := range f.proxy.since(t, reportMark) {
		if record.Method == http.MethodPut && record.Route == reportPath {
			if record.Scheme != "DPoP" {
				t.Fatalf("the reviewer report route received an unsigned writer: scheme=%q want=%q status=%d", record.Scheme, "DPoP", record.Status)
			}
			reportStatuses = append(reportStatuses, record.Status)
		}
	}
	if !slices.Equal(reportStatuses, []int{http.StatusForbidden, http.StatusOK, http.StatusOK}) {
		t.Fatalf("the reviewer report route should see one rejected author, one acceptance and one replay: %v want=%v", reportStatuses, []int{http.StatusForbidden, http.StatusOK, http.StatusOK})
	}
	f.completed("accepted-reviewer-at-original-revision", source.Key, worker, receipt)
	outside643Stage("signed_review_report_replayed")
	var next dispatch.WorkflowTaskSlot
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the downstream check to become ready after the accepted review", func() bool {
		next = outside630Slot(t, read("downstream-after-reviewed-result"), "consume")
		return next.Ready && next.Attempt == ""
	})
	f.assertStandingVerdict("review-stands", source.Key, receipt)
	nextGrant := f.requireDaemonTaskTake("take-the-declared-review-consumer", team, source.Key, outside630DaemonSlot(next))
	consumer := f.workerFor(team.rig, source.Key, claim.RoleTester, next.Key)
	consumed := outside630Attempt(t, read("consumer-reads-review"), nextGrant.Attempt)
	if consumer.start.Attempt != nextGrant.Attempt || consumer.start.TeamIssue != team.issue ||
		consumed.ID != nextGrant.Attempt {
		t.Fatalf("the downstream worker did not consume the accepted review and its original producer: start_attempt=%q want=%q start_team_issue=%q want=%q consumed=%q want=%q", consumer.start.Attempt, nextGrant.Attempt, consumer.start.TeamIssue, team.issue, consumed.ID, nextGrant.Attempt)
	}
	outside651ExactChecker(t, consumed, producerResult.Run, receipt.Run)
	consumerResult := f.report(consumer, report.Facts{Summary: "Checked the reviewed original revision", Verdict: "pass", Commit: pull.head, Body: `{}`})
	f.completed("consumer-result", source.Key, consumer, consumerResult)
	outside630Starts(t, f, team, source.Key, claim.RoleTester, next.Key, nextGrant.Attempt)
	outside643Stage("exact_dependent_consumed")

	outside643Repository(t, f, source.Key, composedSourceRepo)
	if proposed := f.document(source.Key, "produce", "review", "consume", "sibling", "discard", "late", "custody-check", "retire"); proposed != artifact {
		t.Fatalf("stale_cancellation_document_not_original: proposed=%s artifact=%s", proposed, artifact)
	}
	retiring := outside651LaunchAfterLostTake(t, f, db, team, source.Key, retirementGate)
	cancelled := outside643Cancel(t, f, db, team, source, artifact, plan, pull.head, replayGate, releaseGate, fence, retiring, producerResult.Run, receipt.Run, discard, late, retire, produce, review, consume, sibling)

	closeState := f.readClose("original-before-protected-delivery", source.Key)
	if closeState.State != "open" || len(closeState.Blockers) == 0 { t.Fatalf("protected_delivery_did_not_hold_close: state=%q want=%q blockers=%+v", closeState.State, "open", closeState.Blockers) }
	outside630Refusal(t, f.callWith(client, "deny-executing-team-close", http.MethodPost, "/api/v2/issues/"+source.Key+"/close", map[string]any{
		"request_id": uuid.NewString(), "expected_revision": *closeState.Revision,
	}, http.StatusForbidden), "CLOSE_CALLER_FORBIDDEN", "")
	landed := f.landDeliveryPull(listener, "original-reviewed-protected-merge", pull, true)
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the original delivery to satisfy verified Close", func() bool {
		state := f.readClose("original-close-basis", source.Key)
		return state.State == "closed" || (state.State == "open" && len(state.Blockers) == 0)
	})
	closeEvent := f.verifyClose(composedTeam{rig: f.home, issue: source.Key})
	committed := composedCloseRecord{Issue: source.Key, ExpectedRevision: new(int64), Revision: new(int64)}
	var originalReason string
	if err := db.QueryRow(t.Context(), `select request_id::text, expected_revision, actor->>'kind', actor->>'id', revision, answered_at, reason
		from issue_close_requests where issue_key=$1 and outcome='closed'`, source.Key).
		Scan(&committed.RequestID, committed.ExpectedRevision, &committed.Actor.Kind, &committed.Actor.ID, committed.Revision, &committed.AnsweredAt, &originalReason);
		err != nil || uuid.Validate(committed.RequestID) != nil || committed.AnsweredAt.IsZero() ||
		committed.Actor != (scratchActor{Kind:"session", ID:dispatch.DaemonSession(f.home.cfg.Project)}) {
		t.Fatalf("original_committed_close_receipt_missing: err=%v request_id=%q request_id_err=%v answered_at=%v actor=%+v want_actor=%+v", err, committed.RequestID, uuid.Validate(committed.RequestID), committed.AnsweredAt, committed.Actor, scratchActor{Kind:"session", ID:dispatch.DaemonSession(f.home.cfg.Project)})
	}
	closeCensus := func() {
		t.Helper()
		var closes, launches int
		if err := db.QueryRow(t.Context(), `select
			(select count(*) from issue_close_requests where issue_key=$1 and outcome='closed'),
			(select count(*) from workflow_run_launches where issue_key=$1 and run_id=$2::uuid)`,
			source.Key, nextGrant.Attempt).Scan(&closes, &launches); err != nil || closes != 1 || launches != 1 {
			t.Fatalf("expected_one_committed_close_and_one_dependent_launch: err=%v closes=%d want=%d launches=%d want=%d", err, closes, 1, launches, 1)
		}
		outside630Starts(t, f, team, source.Key, claim.RoleTester, next.Key, nextGrant.Attempt)
	}
	closeCensus()
	closePath := "/api/v2/issues/" + source.Key + "/close"
	closeMark := f.proxy.count()
	answer := f.callWith(f.clients[f.home], "replay-committed-owner-close", http.MethodPost, closePath, map[string]any{
		"request_id":committed.RequestID, "expected_revision":*committed.ExpectedRevision,
	}, http.StatusOK)
	var repeated struct { composedCloseRecord; Reason string `json:"reason"` }
	repeatedErr := json.Unmarshal(answer, &repeated)
	if repeatedErr != nil || repeated.Issue != committed.Issue || repeated.RequestID != committed.RequestID ||
		repeated.Actor != committed.Actor || repeated.Outcome != "closed" || repeated.Code != nil || repeated.Reason != originalReason ||
		repeated.ExpectedRevision == nil || *repeated.ExpectedRevision != *committed.ExpectedRevision ||
		repeated.Revision == nil || *repeated.Revision != *committed.Revision || !repeated.AnsweredAt.Equal(committed.AnsweredAt) {
		t.Fatalf("signed_close_replay_changed_original_response: err=%v repeated=%+v want_issue=%q want_request_id=%q want_actor=%+v want_outcome=%q want_code=<nil> want_reason=%q want_expected_revision=%d want_revision=%d want_answered_at=%v body=%s", repeatedErr, repeated, committed.Issue, committed.RequestID, committed.Actor, "closed", originalReason, *committed.ExpectedRevision, *committed.Revision, committed.AnsweredAt, answer)
	}
	var replayedClose int
	for _, row := range f.proxy.since(t, closeMark) {
		if row.Method != http.MethodPost || row.Route != closePath { continue }
		if row.Scheme != "DPoP" || row.Status != http.StatusOK { t.Fatalf("close_replay_not_signed_and_accepted: scheme=%q want=%q status=%d want=%d code=%q", row.Scheme, "DPoP", row.Status, http.StatusOK, row.Code) }
		replayedClose++
	}
	if replayedClose != 1 { t.Fatalf("close_replay_did_not_mount_exactly_once: replayed=%d want=%d", replayedClose, 1) }
	closeCensus()
	verifyOneClose := func(events []scratchEvent) bool {
		var count int
		for _, event := range events {
			if event.Type != "issue.closed" { continue }
			var payload struct { Close struct { RequestID string `json:"request_id"` } `json:"close"` }
			if fmt.Sprint(event.ID) != closeEvent || json.Unmarshal(event.Payload, &payload) != nil || payload.Close.RequestID != committed.RequestID {
				return false
			}
			count++
		}
		return count == 1
	}
	events := scratchEventsOf(t, f.board.base, source.Key)
	if !verifyOneClose(events) {
		var closeEvents []string
		for _, event := range events {
			if event.Type == "issue.closed" { closeEvents = append(closeEvents, fmt.Sprintf("%d:%s", event.ID, event.Payload)) }
		}
		t.Fatalf("more_or_fewer_than_one_close_event_on_original_issue: close_events=%q want_event=%s want_request_id=%s", closeEvents, closeEvent, committed.RequestID)
	}
	for _, event := range events {
		if event.Type == "issue.closed" {
			duplicate := event
			duplicate.ID++
			duplicate.Payload, _ = json.Marshal(map[string]any{"close": map[string]string{"request_id": uuid.NewString(), "disposition": "verified"}})
			if verifyOneClose(append(events, duplicate)) { t.Fatalf("accepted_duplicate_close_with_another_request_id: duplicate_id=%d payload=%s want_event=%s want_request_id=%s", duplicate.ID, duplicate.Payload, closeEvent, committed.RequestID) }
			break
		}
	}
	outside643Stage("duplicate_close_terminal_rejected")
	closed := f.readClose("original-owner-close-after-replay", source.Key)
	homeStatus := f.home.issue(source.Key).Status
	teamCloseState := ""
	var nowKeys []string
	closeFailed := homeStatus != "done"
	if !closeFailed {
		teamCloseState = f.readClose("executing-team-stays-open", team.issue).State
		closeFailed = teamCloseState != "open" ||
			closed.Request == nil || closed.Request.Actor != (scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)})
		if !closeFailed {
			nowKeys = issueKeys()
			closeFailed = !slices.Equal(originalKeys, nowKeys)
		}
	}
	if closeFailed {
		t.Fatalf("Close changed the wrong issue, lost the owning daemon, or created another issue: home_status=%q want=%q team_close_state=%q want=%q request=%+v want_actor=%+v keys=%q want=%q", homeStatus, "done", teamCloseState, "open", closed.Request, scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}, nowKeys, originalKeys)
	}
	outside643Stage("original_verified_close")
	f.completed("original-producer-report-retained-after-close", source.Key, producer, producerResult)
	f.completed("review-report-retained-after-close", source.Key, worker, receipt)
	f.assertSingleWorkerReport("producer-history-after-close", producerResult)
	f.assertSingleWorkerReport("review-history-after-close", receipt)
	f.assertSingleWorkerReport("consumed-review-after-close", consumerResult)
	outside630Starts(t, f, team, source.Key, claim.RoleTester, next.Key, nextGrant.Attempt)
	outside643Stage("original_dependent_started_exactly_once")
	outside630Starts(t, f, team, source.Key, claim.RoleReviewer, before.Key, grant.Attempt)
	var requestID string
	var grants, attempts, launches int
	if err := db.QueryRow(t.Context(), `select count(*) over (), request_id::text,
		(select count(*) from workflow_task_attempts where issue_key = $1 and task_key = $2),
		(select count(*) from workflow_run_launches where issue_key = $1 and run_id = $3::uuid)
		from workflow_task_take_requests where issue_key = $1 and task_key = $2 and attempt is not null`, source.Key, before.Key, grant.Attempt).
		Scan(&grants, &requestID, &attempts, &launches); err != nil || requestID != fresh.ID || grants != 1 || attempts != 1 || launches != 1 {
		t.Fatalf("UNKNOWN or invalid reviewer census after replay: grants=%d attempts=%d launches=%d want_each=%d err=%v request_id=%q want_request_id=%q", grants, attempts, launches, 1, err, requestID, fresh.ID)
	}
	var localRows int
	if err := team.rig.pool.QueryRow(t.Context(), `select count(*) from task_take_requests where issue = $1 and task_key = $2 and team_run = $3::uuid`,
		source.Key, before.Key, team.run).Scan(&localRows); err != nil || localRows != 2 {
		t.Fatalf("the executing daemon should retain exactly the refused and successful reservations; rows=%d want=%d err=%v", localRows, 2, err)
	}
	composedCapture(t, "outside630-accept-proof.json", map[string]any{
		"issue": source.Key, "original_plan": plan, "plan_artifact": artifact, "plan_version": 1, "corrected_issue_repository": correctedRepo,
		"executing_issue": team.issue, "executing_team_run": team.run, "executing_plan_attempt": team.attempt,
		"producer_attempt": producerResult.Run, "producer_receipt": producerResult.ID, "ended_writer": producer.start.Session,
		"producer_launch": producer.start.Launch, "producer_binding": producer.start.BindingID,
		"wrong_repository_code": "TASK_TAKE_SUPERSEDED", "wrong_writer_code": "RUN_REPORT_FORBIDDEN",
		"report_statuses": reportStatuses,

		"check_run": checkRun, "refused_reservation": refused, "refused_status": first.status, "fresh_reservation": fresh,
		"repository_id": repoID, "pull_id": pullID, "pull": pull.number, "head": pull.head,
		"reviewer_launch": launch.Number, "reviewer_binding": launch.BindingID, "reviewer_session": launch.Session, "reviewer_receipt": receipt.ID,
		"consumer_attempt": consumerResult.Run, "consumer_receipt": consumerResult.ID, "delivery_event": landed.Evidence,
		"merge": landed.Merge, "close_request": closed.Request.RequestID, "close_event": closeEvent,
		"reviewer_grants": grants, "reviewer_attempts": attempts, "reviewer_launches": launches, "reviewer_reports": 1, "issue_keys": originalKeys,
		"repository_fence": fence.RequestID, "cancelled_replay": cancelled,
	})
}

type outside630Reservation struct {
	ID         string `json:"request_id"`
	Issue      string `json:"issue"`
	Task       string `json:"task"`
	Team       string `json:"team_run"`
	Revision   int64  `json:"readiness_revision"`
	Repository string `json:"repository"`
	Role       string `json:"role"`
	Refused    bool   `json:"refused"`
	Attempt    string `json:"attempt,omitempty"`
}

type outside630Take struct {
	request report.TaskTake
	path    string
	signed  bool
}

type outside630Gate struct {
	requests chan outside630Take
	release  chan struct{}
	opened   atomic.Bool
}

func outside630HoldTake(t *testing.T, f *composedOutside, path string) *outside630Gate {
	t.Helper()
	g := &outside630Gate{requests: make(chan outside630Take, 3), release: make(chan struct{})}
	target, err := url.Parse(f.board.base)
	if err != nil {
		t.Fatalf("parse the isolated Dispatch address: err=%v base=%q", err, f.board.base)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	var first atomic.Bool
	barrier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.EscapedPath() == path && r.URL.RawQuery == "" {
			var observed outside630Take
			body, err := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if err == nil {
				observed.path = r.URL.EscapedPath()
				observed.signed = strings.HasPrefix(r.Header.Get("Authorization"), "DPoP ")
				_ = json.Unmarshal(body, &observed.request)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			select {
			case g.requests <- observed:
			case <-r.Context().Done():
				return
			}
			if first.CompareAndSwap(false, true) {
				select {
				case <-g.release:
				case <-r.Context().Done():
					return
				}
			}
		}
		forward.ServeHTTP(w, r)
	}))
	f.proxy.forward(barrier.URL)
	t.Cleanup(func() {
		g.open()
		f.proxy.forward(f.board.base)
		barrier.Close()
	})
	return g
}

func (g *outside630Gate) open() {
	if g.opened.CompareAndSwap(false, true) {
		close(g.release)
	}
}

func (g *outside630Gate) receive(t *testing.T) outside630Take {
	t.Helper()
	return testwait.ReceiveWithin(t, 15*time.Second, "the exact outbound reviewer Take at the Dispatch boundary", "the signed daemon request follows the committed local reservation", g.requests)
}

func outside630DaemonSlot(slot dispatch.WorkflowTaskSlot) composedOutsideSlot {
	return composedOutsideSlot{ID: slot.ID, Key: slot.Key, TeamRun: slot.TeamRun, ReadinessRevision: slot.ReadinessRevision, Attempt: slot.Attempt, Ready: slot.Ready}
}

func outside630Slot(t *testing.T, view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowTaskSlot {
	t.Helper()
	for _, slot := range view.Tasks {
		if slot.ID == id && slot.Key != "" && slot.ReadinessRevision > 0 {
			return slot
		}
	}
	var enumerated []string
	for _, slot := range view.Tasks {
		enumerated = append(enumerated, fmt.Sprintf("%s/%s/%d", slot.ID, slot.Key, slot.ReadinessRevision))
	}
	t.Fatalf("UNKNOWN: %s did not enumerate %s's task slot: tasks=%q", view.Issue, id, enumerated)
	return dispatch.WorkflowTaskSlot{}
}

func outside630Attempt(t *testing.T, view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowAttempt {
	t.Helper()
	for _, attempt := range view.Attempts {
		if attempt.ID == id {
			return attempt
		}
	}
	var enumerated []string
	for _, attempt := range view.Attempts {
		enumerated = append(enumerated, attempt.ID)
	}
	t.Fatalf("UNKNOWN: %s did not enumerate attempt %s: attempts=%q", view.Issue, id, enumerated)
	return dispatch.WorkflowAttempt{}
}

func outside630Refusal(t *testing.T, body []byte, code, reason string) {
	t.Helper()
	var answer struct{ Code, Message, Detail, Error string }
	decodeErr := json.Unmarshal(body, &answer)
	if decodeErr != nil || answer.Code != code ||
		!strings.Contains(answer.Message+answer.Detail+answer.Error, reason) {
		t.Fatalf("expected the exact refusal %s for its intended reason; received code %q: err=%v message=%q detail=%q error=%q want_reason=%q body=%s", code, answer.Code, decodeErr, answer.Message, answer.Detail, answer.Error, reason, body)
	}
}

func outside630Starts(t *testing.T, f *composedOutside, team composedTeam, issue string, role claim.Role, key string, want ...string) {
	t.Helper()
	for _, launch := range f.workerRuntimes[f.home].launchesFor(issue) {
		if launch.spec.Role == role && launch.task == key {
			t.Fatalf("the owner daemon started the outside review: issue=%q role=%v task=%q attempt=%q", issue, launch.spec.Role, launch.task, launch.attempt)
		}
	}
	var seen []string
	for _, launch := range f.workerRuntimes[team.rig].launchesFor(issue) {
		if launch.spec.Role == role && launch.task == key {
			if launch.spec.Repository.String() != composedSourceRepo || launch.spec.Issue != team.issue || launch.teamRun != team.run {
				t.Fatalf("the review runtime did not start in the original repository under the executing team: repository=%q want=%q issue=%q want=%q team_run=%q want=%q attempt=%q", launch.spec.Repository.String(), composedSourceRepo, launch.spec.Issue, team.issue, launch.teamRun, team.run, launch.attempt)
			}
			seen = append(seen, launch.attempt)
		}
	}
	if !slices.Equal(seen, want) {
		t.Fatalf("reviewer starts for %s do not match the exact attempt census: %d observed, %d wanted: seen=%q want=%q", key, len(seen), len(want), seen, want)
	}
}

func outside630BoundWriter(t *testing.T, f *composedOutside, team composedTeam, start composedWorkerStart) (http.RoundTripper, runtime.Locator) {
	t.Helper()
	rt := f.workerRuntimes[team.rig]
	launches := rt.launchesFor(start.Issue)
	for _, launch := range launches {
		if launch.attempt != start.Attempt || launch.spec.Claim != start.Claim || launch.spec.Generation != start.Generation {
			continue
		}
		rt.mu.Lock()
		process := rt.processes[composedProcessOf(launch.locator)]
		var child *composedChild
		if process != nil && process.generation == start.Generation {
			child = process.child
		}
		rt.mu.Unlock()
		if child == nil || child.command.Process.Pid != start.PID {
			pid := 0
			if child != nil {
				pid = child.command.Process.Pid
			}
			t.Fatalf("UNKNOWN: the exact original worker process is missing: process_found=%t child_found=%t pid=%d want_pid=%d generation=%d", process != nil, child != nil, pid, start.PID, start.Generation)
		}
		getenv := func(key string) string {
			for i := len(child.command.Env) - 1; i >= 0; i-- {
				if value, found := strings.CutPrefix(child.command.Env[i], key+"="); found {
					return value
				}
			}
			return ""
		}
		if getenv(cipherclient.MachineTokenFileVar) == "" || getenv(cipherclient.KeyDirVar) == "" {
			t.Fatalf("UNKNOWN: original fixture worker was not bound to its own issued identity: %s=%q %s=%q", cipherclient.MachineTokenFileVar, getenv(cipherclient.MachineTokenFileVar), cipherclient.KeyDirVar, getenv(cipherclient.KeyDirVar))
		}
		transport, err := composedRoleTransport(f.broker.URL, start.Session, getenv)
		if err != nil {
			t.Fatalf("the original fixture identity could not prepare a signed transport: err=%v session=%q", err, start.Session)
		}
		return transport, launch.locator
	}
	var enumerated []string
	for _, launch := range launches {
		enumerated = append(enumerated, fmt.Sprintf("%s/%v/%d", launch.attempt, launch.spec.Claim, launch.spec.Generation))
	}
	t.Fatalf("UNKNOWN: the original process locator did not enumerate the producer launch: launches=%q want=%s/%v/%d", enumerated, start.Attempt, start.Claim, start.Generation)
	return nil, runtime.Locator{}
}

func outside630EndWriter(t *testing.T, f *composedOutside, team composedTeam, start composedWorkerStart, locator runtime.Locator) {
	t.Helper()
	rt := f.workerRuntimes[team.rig]
	rt.mu.Lock()
	process := rt.processes[composedProcessOf(locator)]
	var child *composedChild
	if process != nil && process.generation == start.Generation {
		child = process.child
	}
	rt.mu.Unlock()
	if child == nil || child.command.Process.Pid != start.PID {
		pid := 0
		if child != nil {
			pid = child.command.Process.Pid
		}
		t.Fatalf("UNKNOWN: no bound producer process to stop: process_found=%t child_found=%t pid=%d want_pid=%d generation=%d", process != nil, child != nil, pid, start.PID, start.Generation)
	}
	stop, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := rt.StopTaskScope(stop, locator, start.Generation); err != nil {
		t.Fatalf("the original producer process did not stop: err=%v generation=%d", err, start.Generation)
	}
	select {
	case <-child.done:
		if child.command.ProcessState == nil {
			t.Fatalf("UNKNOWN: the stopped producer process was not reaped: process_state=%v wait_err=%v", child.command.ProcessState, child.waitErr)
		}
	default:
		t.Fatalf("the old producer process was still running after StopTaskScope: pid=%d want_pid=%d killed=%t", child.command.Process.Pid, start.PID, child.killed.Load())
	}
	rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: locator, At: time.Now()})
}

func outside663ReportSubmitFault(scheme string, status int, mounted bool) string {
	if !mounted { return "no_report_request" }
	if scheme != "DPoP" { return "mounted_unsigned_report" }
	switch status {
	case 0: return "mounted_report_unanswered"
	case http.StatusOK: return "mounted_200_receipt_missing"
	case http.StatusForbidden: return "mounted_forbidden"
	case http.StatusConflict: return "mounted_conflict"
	default: return "mounted_error"
	}
}

func outside663ReadbackMatches(got *report.Receipt, want report.Receipt) bool {
	return got != nil && got.ForLaunch(want.Issue, want.Run, want.Launch, want.Session) &&
		got.ID == want.ID && got.Facts.SameAs(want.Facts) &&
		(got.Status == report.Accepted || got.Status == report.Applied)
}
