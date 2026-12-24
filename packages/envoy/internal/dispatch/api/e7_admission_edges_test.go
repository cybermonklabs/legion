package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

func TestE7BlockerPolicyReconcilesOnRestart(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	const project, unlisted = brokerTestProject, otherControllerProject
	blocker := rig.issue(t, unlisted, "Repository delivery", nil)
	waiter := func(project, blocker string) string {
		return rig.issue(t, project, "Waiting for delivery", map[string]any{
			"labels": []string{"legion"}, "blocked_by": []string{blocker},
		}).Key
	}
	key, other := waiter(project, blocker.Key), waiter(unlisted, blocker.Key)
	ctx := t.Context()
	pool := rig.database.Pool
	write := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	write(`insert into work_records(issue_key,record_revision) values ($1,1)`, blocker.Key)
	write(`insert into work_delivery_sets(issue_key,record_revision,verification_version,delivers,pull_requests)
		values($1,1,1,'repository','[{"repo":"acme/widgets","number":17,"task_id":"a"},{"repo":"acme/widgets","number":18,"task_id":"b"}]')`, blocker.Key)
	receipt := func(pr int, task, outcome string, protected bool) {
		t.Helper()
		write(`insert into work_pr_finalized(issue_key,repo,number,task_id,outcome,merged_commit,base_ref,protected_base)
			values($1,'acme/widgets',$2,$3,$4,case when $4='merged' then repeat('a',40) end,'branch',$5)
			on conflict(repo,number) do update set outcome=excluded.outcome,
				merged_commit=excluded.merged_commit, protected_base=excluded.protected_base`,
			blocker.Key, pr, task, outcome, protected)
	}
	snapshot := func(project string) engineevent.EngineSnapshot {
		t.Helper()
		response := rig.send(t, "daemon-"+project, http.MethodGet, "/api/v2/engine/snapshot?project="+project, nil)
		requireWorkEngineStatus(t, response, http.StatusOK)
		return decodeBody[engineevent.EngineSnapshot](t, response)
	}
	assert := func(project, key string, want bool) engineevent.EngineSnapshotIssue {
		t.Helper()
		issue := e7Issue(t, snapshot(project), key)
		if issue.Eligible != want {
			t.Fatalf("%s eligibility %t, want %t: %+v", key, issue.Eligible, want, issue)
		}
		return issue
	}
	receipt(17, "a", "merged", true)
	receipt(18, "b", "merged", true)
	before := assert(project, key, false)
	otherBefore := assert(unlisted, other, false)
	watermark := snapshot(project).Watermark
	restart := func() func() {
		handler, _, _, stop := newStoppableTestServer(t, testServerOptions{
			store: rig.database, brokerTokens: stubBrokerTokens(t, rig.broker),
		})
		rig.handler = handler
		t.Cleanup(stop)
		return stop
	}

	start := make(chan struct{})
	result := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			result <- ReconcileBlockerPolicyAtBoot(ctx, pool, []string{project})
		}()
	}
	close(start)
	for range 2 {
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	}
	stop := restart()
	after := assert(project, key, true)
	if after.EligibilityRevision != before.EligibilityRevision+1 || after.Revision != before.Revision {
		t.Fatalf("same-list boots must advance eligibility once without writing the issue: %+v -> %+v", before, after)
	}
	if got := assert(unlisted, other, false); got.EligibilityRevision != otherBefore.EligibilityRevision {
		t.Fatalf("listed project's boot changed the unlisted waiter: %+v -> %+v", otherBefore, got)
	}
	response := rig.send(t, "daemon-"+project, http.MethodGet,
		"/api/v2/engine/events?project="+project+"&after="+strconv.FormatInt(watermark, 10), nil)
	requireWorkEngineStatus(t, response, http.StatusOK)
	page := decodeBody[struct {
		Events []engineevent.IssueEligibilityChangedEngine `json:"events"`
	}](t, response)
	if len(page.Events) != 1 {
		t.Fatalf("same-list boots must publish one event: %s", response.Body)
	}
	event := page.Events[0]
	if event.Type != "issue.eligibility_changed" || event.EventID == "" || event.EventSeq != snapshot(project).Watermark ||
		event.IssueKey != key || event.Project != project || event.Revision != after.Revision ||
		event.RunEpoch != after.RunEpoch || event.Mode != after.Mode || event.ModeEpoch != after.ModeEpoch ||
		!event.Payload.Eligible || event.Payload.EligibilityRevision != after.EligibilityRevision {
		t.Fatalf("cutover event does not describe the new snapshot: %+v", event)
	}

	for _, outcome := range []struct {
		name, value string
		protected   bool
	}{
		{"unknown", "unread", true},
		{"intermediate", "merged", false},
	} {
		receipt(18, "b", outcome.value, outcome.protected)
		if got := e7Issue(t, snapshot(project), key); got.Eligible {
			t.Errorf("%s receipt satisfied the blocker: %+v", outcome.name, got)
		}
		receipt(18, "b", "merged", true)
		assert(project, key, true)
	}
	write(`update work_delivery_sets set invalidated_at_revision=2 where issue_key=$1`, blocker.Key)
	if got := e7Issue(t, snapshot(project), key); got.Eligible {
		t.Errorf("invalidated delivery still satisfied the blocker: %+v", got)
	}
	write(`update work_delivery_sets set invalidated_at_revision=null where issue_key=$1`, blocker.Key)
	active := assert(project, key, true)

	if err := ReconcileBlockerPolicyAtBoot(ctx, pool, []string{"ABSENT"}); err == nil {
		t.Fatal("boot accepted an unknown project")
	}
	if got := assert(project, key, true); got.EligibilityRevision != active.EligibilityRevision {
		t.Fatalf("refused list changed eligibility: %+v -> %+v", active, got)
	}
	stop()
	if err := ReconcileBlockerPolicyAtBoot(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
	restart()
	inactive := assert(project, key, false)
	if inactive.EligibilityRevision != active.EligibilityRevision+1 {
		t.Fatalf("removing the project must advance eligibility once: %+v -> %+v", active, inactive)
	}
	assert(unlisted, other, false)
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+blocker.Key, map[string]any{"status": "done"}), http.StatusOK)
	assert(unlisted, other, true)
}

func TestE7CancelledChildDoesNotSatisfyBlockerPolicy(t *testing.T) {
	t.Parallel()
	rig, caller, parent, revision := newWorkLedgerRig(t)
	const project = "WORK"
	daemon := liveDaemonToken(caller.jkt)
	daemon.Session, daemon.Projects = "legion-daemon:"+project, []string{project}
	rig.broker.Says("daemon", daemon)
	child := createdIssue(t, "create an unfinished child",
		createIssueUnder(t, rig.handler, project, "Unfinished child", parent, nil)).Key
	dependent := createdIssue(t, "create a dependent", createIssueUnder(t, rig.handler, project,
		"Waiting for child delivery", "", map[string]any{"labels": []string{"legion"}, "blocked_by": []string{child}})).Key
	if err := ReconcileBlockerPolicyAtBoot(t.Context(), rig.database.Pool, []string{project}); err != nil {
		t.Fatal(err)
	}
	snapshot := func() engineevent.EngineSnapshot {
		t.Helper()
		response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/engine/snapshot?project="+project, "daemon", nil))
		requireWorkEngineStatus(t, response, http.StatusOK)
		return decodeBody[engineevent.EngineSnapshot](t, response)
	}
	before := e7Issue(t, snapshot(), dependent)
	if before.Eligible {
		t.Fatalf("unfinished child already satisfies the blocker: %+v", before)
	}
	body := workLedgerBody(revision)
	body["actions"] = []engineevent.EngineCloseAction{{
		ActionID: uuid.NewString(), Kind: "close", Result: "cancelled", TargetIssue: child,
		Reason: new("The parent will do this work instead."),
	}}
	response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+parent+"/work-record/decisions", "architect", body))
	requireWorkEngineStatus(t, response, http.StatusOK)
	if answer := decodeBody[engineevent.EngineHTTPAnswer](t, response); answer.Answer != "committed" {
		t.Fatalf("cancellation did not commit: %s", response.Body)
	}
	after := snapshot()
	if got := e7Issue(t, after, child); got.Status != "done" {
		t.Fatalf("cancellation left %s open: %+v", child, got)
	}
	if got := e7Issue(t, after, dependent); got.Eligible || got.EligibilityRevision != before.EligibilityRevision {
		t.Fatalf("cancelled child without delivery satisfied the blocker: %+v -> %+v", before, got)
	}
	path := "/api/v1/issues/" + child
	for _, status := range []string{"todo", "done"} {
		requireWorkEngineStatus(t, dispatchRequest(t, rig.handler, http.MethodPatch, path, map[string]any{"status": status}, brokerTestPerson), http.StatusOK)
	}
	if got := e7Issue(t, snapshot(), dependent); !got.Eligible || got.EligibilityRevision <= before.EligibilityRevision {
		t.Fatalf("the later administrative close did not replace the cancellation: %+v -> %+v", before, got)
	}
}

func TestE7GrantFencesEligibilityEvenWhenLatestIssueSequenceIsCurrent(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	key := rig.issue(t, project, "Candidate", map[string]any{"labels": []string{"legion"}}).Key
	blocker := rig.issue(t, project, "Candidate blocker", nil).Key
	path := "/api/v2/issues/" + key
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"status": "todo"}), http.StatusOK)
	old := e7Issue(t, e7Snapshot(t, rig), key)
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"blocked_by": []string{blocker}}), http.StatusOK)
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"blocked_by": []string{}}), http.StatusOK)
	view := e7Issue(t, e7Snapshot(t, rig), key)
	body := map[string]any{"request_id": uuid.NewString(), "run_epoch": view.RunEpoch, "mode_epoch": view.ModeEpoch,
		"expected_revision": view.Revision, "eligibility_revision": old.EligibilityRevision, "authority_epoch": nil,
		"slot_reservation_id": uuid.NewString(), "experiment": nil}
	refused := rig.send(t, "daemon-"+project, http.MethodPost, path+"/admission-grants", body)
	requireWorkEngineStatus(t, refused, http.StatusConflict)
	answer := decodeBody[engineevent.EngineHTTPAnswer](t, refused)
	if answer.Reason == nil || *answer.Reason != "revision_moved" || view.EligibilityRevision <= old.EligibilityRevision {
		t.Fatalf("stale eligibility was not independently fenced: %s, before %+v, after %+v", refused.Body, old, view)
	}
	stayed := e7Issue(t, e7Snapshot(t, rig), key)
	if stayed.Status != "todo" || stayed.Revision != answer.CurrentRevision || stayed.Revision != view.Revision+1 {
		t.Fatalf("refusal did more than append its saved answer: %+v, answer %s", stayed, refused.Body)
	}
	body["eligibility_revision"], body["request_id"] = view.EligibilityRevision, uuid.NewString()
	body["expected_revision"] = stayed.Revision
	requireWorkEngineStatus(t, rig.send(t, "daemon-"+project, http.MethodPost, path+"/admission-grants", body), http.StatusOK)
}

func TestE7OverdueDecisionRechecksParentBeforeAtomicSelfStop(t *testing.T) {
	t.Parallel()
	for _, moved := range []bool{true, false} {
		t.Run(fmt.Sprintf("reparented=%t", moved), func(t *testing.T) {
			rig := newControllerAPIRig(t, testServerOptions{})
			project := brokerTestProject
			parent := rig.issue(t, project, "Original parent", map[string]any{"labels": []string{"legion"}}).Key
			other := rig.issue(t, project, "Receiving parent", map[string]any{"labels": []string{"legion"}}).Key
			child := rig.issue(t, project, "Waiting child", map[string]any{"labels": []string{"legion"}, "parent": parent}).Key
			for _, key := range []string{parent, other} {
				requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": "in_progress"}), http.StatusOK)
			}
			path := "/api/v2/issues/" + child
			requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"status": "todo"}), http.StatusOK)
			rig.saySession("parent", project, "architect-e7-parent")
			seedExec(t, rig.database, "claim the parent", `update issues set claimed_by='{"kind":"session","id":"architect-e7-parent"}',claimed_at=now() where key=$1`, parent)
			start := e7Snapshot(t, rig)
			view := e7Issue(t, start, child)
			now := time.Now().UTC()
			post := map[string]any{"request_id": uuid.NewString(), "run_epoch": view.RunEpoch, "mode_epoch": view.ModeEpoch,
				"expected_revision": view.Revision, "authority_epoch": nil, "kind": "overdue_child", "subject_issue": nil,
				"source_id":  fmt.Sprintf("%s:%d:%d", child, view.RunEpoch, view.EligibilityRevision),
				"owed_since": now.Add(-time.Hour).Format(time.RFC3339Nano), "deadline": now.Format(time.RFC3339Nano)}
			opened := rig.send(t, "daemon-"+project, http.MethodPost, path+"/obligations", post)
			requireWorkEngineStatus(t, opened, http.StatusOK)
			var obligation engineevent.EngineRequestObligationResult
			if err := json.Unmarshal(decodeBody[engineevent.EngineHTTPAnswer](t, opened).Result, &obligation); err != nil || obligation.AddressedIssue != parent {
				t.Fatalf("post addressed %+v: %v", obligation, err)
			}
			if moved {
				requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"parent": other}), http.StatusOK)
			}
			decision := workLedgerBody(e7Issue(t, start, parent).Revision)
			decision["obligation_ids"] = []string{obligation.ObligationID}
			decision["actions"] = []map[string]string{{"action_id": uuid.NewString(), "kind": "stop"}}
			decide := func() *httptest.ResponseRecorder {
				return rig.send(t, "parent", http.MethodPost, "/api/v2/issues/"+parent+"/work-record/decisions", decision)
			}
			first := decide()
			requireWorkEngineStatus(t, first, http.StatusOK)
			requireSameWorkAnswer(t, first, decide())
			answer := decodeBody[engineevent.EngineHTTPAnswer](t, first)
			end := e7Snapshot(t, rig)
			var state string
			var addresses []string
			if err := rig.database.Pool.QueryRow(t.Context(), `select state from work_obligations where obligation_id=$1`, obligation.ObligationID).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(addressed_issue order by addressed_issue),'{}') from work_obligations where subject_issue=$1 and state='open'`, child).Scan(&addresses); err != nil {
				t.Fatal(err)
			}
			p, c := e7Issue(t, end, parent), e7Issue(t, end, child)
			if moved {
				if answer.Answer != "cancelled" || answer.Reason == nil || *answer.Reason != "premise_stale" ||
					strings.TrimSpace(string(answer.Result)) != "null" ||
					state != "cancelled" || p.Status != "in_progress" || c.Status != "todo" || !slices.Equal(addresses, []string{other}) {
					t.Fatalf("stale decision: answer=%+v obligation=%s parent=%+v child=%+v open=%v", answer, state, p, c, addresses)
				}
			} else if answer.Answer != "committed" || state != "decided" || p.Status != "backlog" || c.Status != "backlog" || c.RunEpoch != view.RunEpoch+1 {
				t.Fatalf("valid self-stop: answer=%+v obligation=%s parent=%+v child=%+v", answer, state, p, c)
			}
		})
	}
}

func TestE7StatusOnlyExperimentAssignmentKeepsItsFirstDraw(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	key := rig.issue(t, project, "Status-only admission", map[string]any{"labels": []string{"legion"}}).Key
	path := "/api/v2/issues/" + key
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"status": "in_progress"}), http.StatusOK)
	before := e7Issue(t, e7Snapshot(t, rig), key)
	for _, group := range []int{2, 3} {
		body := map[string]any{"request_id": uuid.NewString(), "run_epoch": before.RunEpoch, "mode_epoch": before.ModeEpoch,
			"expected_revision": before.Revision, "authority_epoch": nil, "role": "architect", "state": "starting", "cause": "starting",
			"session_attempt": uuid.NewString(), "session_id": "architect-status-only", "request_id_of_session": nil,
			"agent_key": nil, "obligation": nil, "experiment": map[string]any{"experiment_id": "practice", "group": group}}
		requireWorkEngineStatus(t, rig.send(t, "daemon-"+project, http.MethodPost, path+"/session-facts", body), http.StatusOK)
	}
	read := rig.asPerson(t, http.MethodGet, path+"/work-record", nil)
	requireWorkEngineStatus(t, read, http.StatusOK)
	var experiment engineevent.EngineAdmissionExperiment
	if err := json.Unmarshal(decodeBody[engineevent.EngineWorkRecord](t, read).Experiment, &experiment); err != nil || experiment.ExperimentID != "practice" || experiment.Group != 2 {
		t.Fatalf("work record did not retain the first draw: %s (%v)", read.Body, err)
	}
	var statuses, grants int
	if err := rig.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from events where engine_issue_key=$1 and type='issue.status_changed'),
		(select count(*) from engine_requests where issue_key=$1 and kind='admission_grant')`, key).Scan(&statuses, &grants); err != nil || statuses != 1 || grants != 0 {
		t.Fatalf("status-only write and starting facts made %d status events and %d grants: %v", statuses, grants, err)
	}
}
