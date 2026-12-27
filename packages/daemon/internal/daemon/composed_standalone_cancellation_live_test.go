//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type standaloneCloseSnapshot struct {
	State         string          `json:"state"`
	Revision      int64           `json:"revision"`
	CloseSequence int64           `json:"close_sequence"`
	Disposition   string          `json:"disposition"`
	FoldedInto    json.RawMessage `json:"folded_into"`
	Request       struct {
		RequestID string       `json:"request_id"`
		Reason    string       `json:"reason"`
		Actor     scratchActor `json:"actor"`
	} `json:"request"`
}

//nolint:paralleltest // The composed driver owns the daemon services and evidence directory.
func TestComposedStandaloneCancellationStopsLocalWorkAndKeepsOutsideAttempt(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	f := newComposedOutside(t, "standalone-cancel-outside")
	parentIssue := f.issue(f.home, "Parent managing an unfinished child", "backlog", "")
	child := f.issue(f.home, "Unfinished child with local and outside work", "backlog", parentIssue.Key)
	f.sourceApp(f.other)
	f.home.boot()
	f.other.boot()
	recordOutboxWrites(t, f.home.pool)
	f.admitWithApprovedSpec(f.home, parentIssue)
	parent := f.planTeam(f.home, parentIssue.Key)
	executing := f.team(f.other, "Other team holding the child's outside tasks")
	f.home.approve(child.PrimaryArtifactID)
	f.ownerPlan("standalone-child-plan", child.Key, f.document(child.Key, "local", "outside-report", "outside-stop"), 1,
		composedOutsideTask("local"), composedOutsideTask("outside-report"), composedOutsideTask("outside-stop"))
	qualified := f.issue(f.other, "A task needs delivery from the original child", "backlog", "")
	f.selectAs("typed-dependent-plan", composedTeam{rig: f.other}, qualified.Key, uuid.NewString(), composedPlanBody("owner",
		f.document(qualified.Key, "dependent", "independent"), 1,
		composedOutsideTask("dependent", "dispatch://"+child.Key), composedTaskAs("independent", "tester")), http.StatusOK)
	f.admitWithApprovedSpec(f.other, qualified)
	independent := f.worker(f.other, qualified.Key, claim.RoleTester)
	f.assertStart(independent, qualified.Key, f.workflow("independent-consumer-start", qualified.Key).slot(t, "independent"))
	requireStandaloneDependentHeld(f, qualified.Key, child.Key, "before-close")

	take := func(task string, excluding ...claim.Token) composedWorker {
		t.Helper()
		slot := f.workflow("before-outside-take-"+task, child.Key).slot(t, task)
		if !slot.Ready || slot.Attempt != "" {
			t.Fatalf("fixture child's %s task is not available: %+v", task, slot)
		}
		grant := f.requireDaemonTaskTake("real-outside-take-"+task, executing, child.Key, slot)
		worker := f.worker(f.other, child.Key, claim.RoleImplementer, excluding...)
		if worker.start.Attempt != grant.Attempt || worker.start.Task != slot.Key || worker.start.TeamIssue != executing.issue {
			t.Fatalf("outside worker is not from the actual take: %+v / %+v", grant, worker.start)
		}
		return worker
	}
	outside := take("outside-report")
	outsideStop := take("outside-stop", outside.start.Claim)
	f.admitPlannedChild(f.home, child)
	local := f.worker(f.home, child.Key, claim.RoleImplementer)
	if local.start.TeamIssue != child.Key || local.start.Task != f.workflow("local-taken", child.Key).slot(t, "local").Key {
		t.Fatalf("local worker is not from the child's original local task: %+v", local.start)
	}
	f.home.setStatus(child.Key, "testing")
	before := r36FoldSnapshot(f, "before-standalone-close", child.Key)
	_, localAttempt := r36FoldCustody(t, before, local)
	outsideSlot, outsideAttempt := r36FoldCustody(t, before, outside)
	stopSlot, stopAttempt := r36FoldCustody(t, before, outsideStop)
	localLaunch := r36FoldLaunch(f, f.home, local, localAttempt.TeamRun)
	outsideLaunch := r36FoldLaunch(f, f.other, outside, executing.run)
	stopLaunch := r36FoldLaunch(f, f.other, outsideStop, executing.run)
	for _, row := range []struct {
		worker composedWorker
		launch store.SavedTaskLaunch
	}{
		{local, localLaunch}, {outside, outsideLaunch}, {outsideStop, stopLaunch},
	} {
		if !r36FoldWorkerAlive(t, row.worker) || row.launch.EndedAt != nil || row.launch.BindingID == "" || row.launch.Session != row.worker.start.Session {
			t.Fatalf("fixture needs the original bound process running: worker=%+v launch=%+v", row.worker.start, row.launch)
		}
	}
	parentClient, parentSession := f.architectClient(parent)
	parentSlot := readStandaloneSlot(t, f.home, parent.issue)
	childSlot := readStandaloneSlot(t, f.home, child.Key)
	originalSlotWatermark := standaloneSlotWatermark(t, f.home)
	if parentSlot.index == childSlot.index {
		t.Fatalf("distinct parent %s and child %s slot holders share index %d", parent.issue, child.Key, parentSlot.index)
	}
	oldHome := f.home.d
	oldHome.stop()
	if !r36FoldWorkerAlive(t, local) || r36FoldLaunch(f, f.home, local, localAttempt.TeamRun).EndedAt != nil {
		t.Fatal("stopping the daemon alone ended the local process before the standalone request")
	}
	requireStandaloneParentSlot(t, f.home, parent.issue, parentSlot, originalSlotWatermark, "while-source-stopped")
	beforeClose := f.home.issue(child.Key)
	if beforeClose.Status == "done" || beforeClose.LastSeq < before.Revision ||
		beforeClose.Parent == nil || *beforeClose.Parent != parent.issue {
		t.Fatalf("Dispatch did not retain the open child of the authenticated parent: %+v", beforeClose)
	}
	const reason = "The unfinished child will not deliver its local work."
	requestID := uuid.NewString()
	path := "/api/v2/issues/" + child.Key
	request := map[string]any{"request_id": requestID, "expected_revision": beforeClose.LastSeq, "reason": reason}
	traceMark := f.proxy.count()
	launchCount := len(f.workerRuntimes[f.other].launchesFor(child.Key))
	t.Log("CAPACITY_NOTICE_ASSERT standalone-close")
	answer := f.callWith(parentClient, "real-standalone-cancellation", http.MethodPost, path+"/close", request, http.StatusOK,
		http.StatusBadRequest, http.StatusForbidden, http.StatusConflict, http.StatusUnprocessableEntity,
		http.StatusInternalServerError, http.StatusServiceUnavailable)
	var accepted composedCloseRecord
	if err := json.Unmarshal(answer, &accepted); err != nil || accepted.Outcome != "closed" || accepted.RequestID != requestID {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL standalone-close the parent's reason-bearing close of %s was not accepted: %s (%v)", child.Key, answer, err)
	}
	event := f.home.newestEvent(child.Key, "issue.closed", func(event scratchEvent) bool { return event.Seq > beforeClose.LastSeq })
	var mark struct {
		Status string `json:"status"`
		Close  struct {
			Disposition string          `json:"disposition"`
			RequestID   string          `json:"request_id"`
			Reason      string          `json:"reason"`
			Actor       scratchActor    `json:"actor"`
			FoldedInto  json.RawMessage `json:"folded_into"`
		} `json:"close"`
	}
	if err := json.Unmarshal(event.Payload, &mark); err != nil || mark.Status != "done" ||
		mark.Close.Disposition != "cancelled" || mark.Close.RequestID != requestID || mark.Close.Reason != reason ||
		mark.Close.Actor.Kind != "session" || mark.Close.Actor.ID != parentSession || len(mark.Close.FoldedInto) != 0 {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL standalone-close-event stored event for %s at %d does not prove the direct standalone close %s: %s (%v)", child.Key, event.Seq, requestID, event.Payload, err)
	}
	board, err := pgx.Connect(testwait.Context(t), f.board.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch store: %v", err)
	}
	defer board.Close(t.Context())
	var status, outcome, storedReason, actorKind, actor string
	if err := board.QueryRow(t.Context(), `select i.status, c.outcome, c.reason, c.actor->>'kind', c.actor->>'id'
		from issues i join issue_close_requests c on c.issue_key = i.key where i.key = $1 and c.request_id = $2`, child.Key, requestID).
		Scan(&status, &outcome, &storedReason, &actorKind, &actor); err != nil || status != "done" || outcome != "closed" ||
		storedReason != reason || actorKind != "session" || actor != parentSession {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL standalone-stored-close stored issue/receipt after POST: status=%s outcome=%s reason=%q actor=%s/%q err=%v", status, outcome, storedReason, actorKind, actor, err)
	}
	if replay := f.callWith(parentClient, "standalone-exact-replay", http.MethodPost, path+"/close", request, http.StatusOK); !bytes.Equal(replay, answer) {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL standalone-replay the exact POST retry changed the response: first=%s retry=%s", answer, replay)
	}
	var eventCount int
	if err := board.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, child.Key).Scan(&eventCount); err != nil || eventCount != 1 {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL standalone-replay standalone request and replay left %d close events, want one: %v", eventCount, err)
	}

	var localRevision, closedAtSeq int64
	readLocalClose := func() bool {
		t.Helper()
		err := f.home.pool.QueryRow(t.Context(), `select last_dispatch_seq, coalesce((close_wait->>'closedAtSeq')::bigint, 0)
			from issues where key = $1`, child.Key).Scan(&localRevision, &closedAtSeq)
		return err == nil
	}
	if !readLocalClose() || localRevision >= event.Seq || closedAtSeq != 0 ||
		f.home.processed("dispatch", event.factID()) || !r36FoldWorkerAlive(t, local) {
		t.Fatalf("the stopped source daemon did not miss the close while retaining its old process: revision=%d close_at=%d event=%d", localRevision, closedAtSeq, event.Seq)
	}
	t.Logf("STANDALONE_CANCEL_COMMIT child=%s request=%s event=%d sequence=%d old_local_revision=%d",
		child.Key, requestID, event.ID, event.Seq, localRevision)
	const componentsReason = "This cancelled work has no component assignment."
	updated := f.home.patch(child.Key, asPerson, map[string]any{
		"components": map[string]string{"mode": "none", "reason": componentsReason},
	})
	var storedRevision int64
	var componentMode, componentReason string
	if err := board.QueryRow(t.Context(), `select i.status, i.last_seq, c.mode, c.reason
		from issues i join issue_components c on c.issue_key = i.key where i.key = $1`, child.Key).
		Scan(&status, &storedRevision, &componentMode, &componentReason); err != nil || status != "done" ||
		storedRevision != updated.LastSeq || storedRevision <= event.Seq || componentMode != "none" || componentReason != componentsReason {
		t.Fatalf("closed child after component update: status=%s revision=%d close_sequence=%d mode=%s reason=%q err=%v",
			status, storedRevision, event.Seq, componentMode, componentReason, err)
	}
	componentEvent := f.home.newestEvent(child.Key, "issue.updated", func(update scratchEvent) bool { return update.Seq == storedRevision })
	var changed struct {
		Fields []string `json:"changed"`
	}
	if err := json.Unmarshal(componentEvent.Payload, &changed); err != nil || !slices.Equal(changed.Fields, []string{"components"}) {
		t.Fatalf("the later child revision must be a components-only event: %s (%v)", componentEvent.Payload, err)
	}
	t.Logf("STANDALONE_CANCEL_CLOSED_METADATA child=%s event=%d stored_revision=%d close_sequence=%d",
		child.Key, componentEvent.ID, storedRevision, event.Seq)
	var snapshot standaloneCloseSnapshot
	rawClose := f.callWith(parentClient, "standalone-approved-recovery-snapshot", http.MethodGet, path+"/close", nil, http.StatusOK)
	if err := json.Unmarshal(rawClose, &snapshot); err != nil || snapshot.State != "closed" || snapshot.Disposition != "cancelled" ||
		snapshot.CloseSequence != event.Seq || snapshot.Revision != updated.LastSeq || len(snapshot.FoldedInto) != 0 ||
		snapshot.Request.RequestID != requestID || snapshot.Request.Reason != reason || snapshot.Request.Actor.ID != parentSession {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL standalone-close-snapshot close snapshot does not match the committed event and later revision: %s (%v)", rawClose, err)
	}
	rebindHeldPorts(t, &f.home.cfg)
	bootMark := f.proxy.count()
	f.home.boot()
	if f.home.d == oldHome {
		t.Fatal("source daemon did not restart")
	}
	recoveryID := fmt.Sprintf("fold-close:%s:%d", child.Key, updated.LastSeq)
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the restarted source daemon to read and write the committed close sequence", func() bool {
		if !readLocalClose() || closedAtSeq != event.Seq || localRevision < updated.LastSeq || !f.home.processed("dispatch", recoveryID) {
			return false
		}
		calls := f.proxy.landedSince(bootMark)
		return slices.ContainsFunc(calls, func(read proxyRecord) bool {
			return read.Method == http.MethodGet && read.Route == path+"/close" && read.Status == http.StatusOK && read.Token != "" &&
				read.CloseSequence == event.Seq && read.CloseRevision == updated.LastSeq &&
				slices.ContainsFunc(calls, func(list proxyRecord) bool {
					parsed, err := url.Parse(list.Route)
					return err == nil && list.Method == http.MethodGet && list.Token == read.Token && list.Status == http.StatusOK &&
						parsed.Query().Get("project") == f.home.cfg.Project && !list.At.After(read.At)
				})
		})
	})
	t.Logf("STANDALONE_CANCEL_RECOVERED child=%s request=%s event=%d close_sequence=%d recovery_revision=%d local_revision=%d",
		child.Key, requestID, event.ID, closedAtSeq, updated.LastSeq, localRevision)
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the recovered close to end the original local launch and process", func() bool {
		row := r36FoldLaunch(f, f.home, local, localAttempt.TeamRun)
		return row.EndedAt != nil && row.BindingID == localLaunch.BindingID && !r36FoldWorkerAlive(t, local)
	})
	var revoked bool
	if err := board.QueryRow(t.Context(), `select coalesce((task->>'revoked_by_fold')::boolean, false)
		from workflow_task_attempts where issue_key = $1 and id = $2`, child.Key, localAttempt.ID).Scan(&revoked); err != nil || !revoked {
		t.Fatalf("original local Dispatch attempt %s was not fenced: revoked=%t err=%v", localAttempt.ID, revoked, err)
	}
	t.Logf("STANDALONE_CANCEL_LOCAL_RELEASE child=%s sequence=%d attempt=%s binding=%s pid=%d", child.Key, event.Seq, localAttempt.ID, localLaunch.BindingID, local.start.PID)
	if f.home.issue(parent.issue).Status == "done" {
		t.Fatal("CAPACITY_NOTICE_PRODUCT_FAIL parent-slot the child's cancellation closed its managing parent")
	}
	requireStandaloneChildRelease(t, f.home, child.Key, childSlot, originalSlotWatermark)
	requireStandaloneParentSlot(t, f.home, parent.issue, parentSlot, originalSlotWatermark, "after-local-release")
	r36FoldRetained(f, outside, outsideSlot, outsideAttempt, outsideLaunch, launchCount, traceMark)
	r36FoldRetained(f, outsideStop, stopSlot, stopAttempt, stopLaunch, launchCount, traceMark)
	t.Logf("STANDALONE_CANCEL_OUTSIDE_HELD child=%s sequence=%d attempt=%s binding=%s second_attempt=%s second_binding=%s",
		child.Key, event.Seq, outsideAttempt.ID, outsideLaunch.BindingID, stopAttempt.ID, stopLaunch.BindingID)

	late := submitStandaloneLateReport(f, local, localLaunch.BindingID)
	attempts := r36FoldSnapshot(f, "after-late-local-report", child.Key).Attempts
	index := slices.IndexFunc(attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.ID == localAttempt.ID })
	if index < 0 {
		t.Fatalf("the closed workflow lost the original local attempt %s", localAttempt.ID)
	}
	if attempt := attempts[index]; attempt.Delivered || attempt.PassStands || attempt.Current ||
		attempt.Report != nil && attempt.Report.Status != report.Historical {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL standalone-late-report-credit the late local report earned live credit or restored custody: %+v", attempt)
	}
	var passes, passIssues int
	if err := board.QueryRow(t.Context(), `select count(distinct i.key), count(r.id) filter (where r.verdict = 'pass')
		from issues i left join check_results r on r.issue_key = i.key or r.check_issue_key = i.key
		where i.key = $1`, child.Key).Scan(&passIssues, &passes); err != nil {
		t.Fatalf("read the cancelled child's recorded passes after the late report: %v", err)
	}
	t.Logf("CAPACITY_NOTICE_SUBJECT claim=late-report-pass-count size=%d issue=%s", passIssues, child.Key)
	if passIssues == 0 {
		t.Fatalf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=late-report-pass-count issue=%s", child.Key)
	}
	if passes != 0 {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL standalone-passes the cancelled child has %d recorded passes after the late report", passes)
	}
	t.Logf("STANDALONE_CANCEL_LOCAL_REPORT child=%s attempt=%s binding=%s receipt=%s disposition=%s passes=%d", child.Key, localAttempt.ID, localLaunch.BindingID, late.ID, late.Status, passes)

	closedView := r36FoldSnapshot(f, "standalone-before-outside-restart", child.Key)
	oldOutside := f.other.d
	oldOutside.stop()
	rebindHeldPorts(t, &f.other.cfg)
	outsideBootMark := f.proxy.count()
	f.other.boot()
	if f.other.d == oldOutside {
		t.Fatal("executing daemon did not restart")
	}
	roster := "/api/v2/projects/" + f.other.cfg.Project + "/outside-task-grants"
	var token string
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the restarted executing daemon to recover its original grant and read the cancelled source", func() bool {
		calls := f.proxy.landedSince(outsideBootMark)
		for _, call := range calls {
			if call.Method == http.MethodGet && call.Route == roster && call.Status == http.StatusOK && call.Token != "" &&
				slices.ContainsFunc(calls, func(read proxyRecord) bool {
					return read.Method == http.MethodGet && read.Route == path+"/workflow" && read.Status == http.StatusOK &&
						read.Token == call.Token && !read.At.Before(call.At)
				}) {
				token = call.Token
				return true
			}
		}
		return false
	})
	r36FoldAcknowledgeAfterRestart(f, path, closedView, token)
	r36FoldRetained(f, outside, outsideSlot, outsideAttempt, outsideLaunch, launchCount, traceMark)
	r36FoldRetained(f, outsideStop, stopSlot, stopAttempt, stopLaunch, launchCount, traceMark)
	requireStandaloneDependentHeld(f, qualified.Key, child.Key, "after-observed-close")
	head := f.gitHome.Commit(t, "standalone-outside-result", map[string]string{"outside-result.txt": "retained work\n"}, "Complete the retained outside task")
	wrong := f.registerRole(f.other, "standalone-refused-"+outside.start.Session, outside.start.Generation)
	receipt := f.report(outside, report.Facts{Summary: "The original outside worker finished", Commit: head, Body: `{}`}, wrong)
	if receipt.Status != report.Accepted {
		t.Fatalf("the original outside report was %s, want accepted", receipt.Status)
	}
	f.completed("standalone-original-outside-report", child.Key, outside, receipt)
	if after := f.home.issue(child.Key); after.Status != "done" {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL standalone-status outside receipt reopened the cancelled child: %+v", after)
	}
	t.Logf("STANDALONE_CANCEL_OUTSIDE_REPORT child=%s attempt=%s binding=%s session=%s receipt=%s", child.Key, outside.start.Attempt, outsideLaunch.BindingID, outside.start.Session, receipt.ID)
	requireStandaloneParentSlot(t, f.home, parent.issue, parentSlot, originalSlotWatermark, "after-replay-and-both-reports")
	r36FoldRetained(f, outsideStop, stopSlot, stopAttempt, stopLaunch, launchCount, traceMark)
	f.other.setStatus(executing.issue, "backlog")
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "only the executing team's own stop to release its original remaining worker", func() bool {
		row := r36FoldLaunch(f, f.other, outsideStop, executing.run)
		released := r36FoldSlot(t, r36FoldSnapshot(f, "outside-team-stop", child.Key), stopSlot.Key)
		return row.EndedAt != nil && row.BindingID == stopLaunch.BindingID && !r36FoldWorkerAlive(t, outsideStop) &&
			released.Attempt == "" && released.ClosedAt == nil && released.ReleaseID != ""
	})
	f.completed("standalone-outside-report-after-team-stop", child.Key, outside, receipt)
	t.Logf("STANDALONE_CANCEL_OUTSIDE_OWN_STOP attempt=%s binding=%s retained_receipt=%s", outsideStop.start.Attempt, stopLaunch.BindingID, receipt.ID)
}

func submitStandaloneLateReport(f *composedOutside, worker composedWorker, binding string) report.Receipt {
	t := f.t
	t.Helper()
	role := worker.role
	if role == nil || role.session != worker.start.Session || binding == "" {
		t.Fatal("the late report needs the original registered worker and launch binding")
	}
	transport, err := composedRoleTransport(f.broker.URL, role.session, getenvOf(map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: role.subject, cipherclient.KeyDirVar: role.keyDir,
	}))
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	head := f.gitHome.Commit(t, "standalone-late-local", map[string]string{"local-result.txt": "late local work\n"}, "Report the original local work after cancellation")
	input := report.Submission{Launch: worker.start.Launch, BindingID: binding,
		Facts: report.Facts{Summary: "The ended local worker reports its original launch", Commit: head, Body: `{}`}}
	path := "/api/v2/issues/" + worker.start.Issue + "/runs/" + worker.start.Attempt + "/report"
	body := f.callWith(client, "standalone-late-local-report", http.MethodPut, path, input, http.StatusOK)
	var receipt report.Receipt
	if err := json.Unmarshal(body, &receipt); err != nil || receipt.ID == "" || receipt.Status != report.Historical ||
		!receipt.ForLaunch(worker.start.Issue, worker.start.Attempt, worker.start.Launch, worker.start.Session) || receipt.Commit != head {
		t.Fatalf("late local report did not return an exact historical receipt: %s (%v)", body, err)
	}
	return receipt
}

func requireStandaloneDependentHeld(f *composedOutside, issue, source, label string) {
	t := f.t
	t.Helper()
	view := r36FoldSnapshot(f, label+"-typed-delivery-dependency", issue)
	if view.Plan == nil || !slices.ContainsFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
		return (task.ID == "dependent" || task.BlockID == "dependent") && slices.ContainsFunc(task.QualifiedNeeds, func(need dispatch.WorkflowQualifiedNeed) bool {
			return need.Issue == source && need.TaskKey == ""
		})
	}) {
		t.Fatalf("%s: the stored plan for %s lacks its whole-issue delivery need on %s", label, issue, source)
	}
	slot := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "dependent" && slot.Key != "" })
	if slot < 0 {
		t.Fatalf("%s: Dispatch returned no durable slot for %s's dependent task", label, issue)
	}
	held := view.Tasks[slot]
	if held.Ready || held.Attempt != "" || len(held.DependencyInputs) != 0 {
		t.Fatalf("%s %s: typed dependency released %s before exact delivery from %s: %+v", capacityNoticeHeldMarker(label, "typed-dependent-held"), label, issue, source, held)
	}
	launches := f.workerRuntimes[f.other].launchesFor(issue)
	t.Logf("CAPACITY_NOTICE_SUBJECT claim=dependent-launches phase=%s issue=%s size=%d", label, issue, len(launches))
	if len(launches) == 0 {
		t.Fatalf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=dependent-launches phase=%s issue=%s", label, issue)
	}
	for _, launch := range launches {
		if launch.spec.Role == claim.RoleImplementer {
			t.Fatalf("%s %s: delivery-dependent issue %s launched as %s", capacityNoticeHeldMarker(label, "typed-dependent-held"), label, issue, launch.spec.Claim)
		}
	}
	t.Logf("STANDALONE_CANCEL_TYPED_DEPENDENCY phase=%s issue=%s ready=%t attempt=%q", label, issue, held.Ready, held.Attempt)
}
