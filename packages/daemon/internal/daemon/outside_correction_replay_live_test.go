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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func outside643Stage(label string) {
	fmt.Println("OUTSIDE643_STAGE", label)
}

func outside643Repository(t *testing.T, f *composedOutside, issue, repo string) {
	t.Helper()
	dispatchCallAs(t, f.board.base, http.MethodPatch, "/api/v2/issues/"+issue, map[string]string{"repo": repo}, nil, asPerson)
}

func outside643View(t *testing.T, f *composedOutside, team composedTeam, issue string) dispatch.WorkflowSnapshot {
	t.Helper()
	var view dispatch.WorkflowSnapshot
	body := f.callWith(f.clients[team.rig], "signed-workflow-census", http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	if json.Unmarshal(body, &view) != nil || view.Issue != issue || view.Project != f.home.cfg.Project || !view.Open {
		t.Fatal("signed_workflow_census")
	}
	return view
}

type outside643LocalAnswer struct {
	position int64
	attempt  string
	refused  bool
}

func outside643Local(t *testing.T, team composedTeam, issue, task string, take report.TaskTake) outside643LocalAnswer {
	t.Helper()
	var row outside643LocalAnswer
	var basis report.TaskTake
	var data []byte
	var revision int64
	err := team.rig.pool.QueryRow(t.Context(), `select reserved_outbox_row, coalesce(attempt::text, ''), refused, take_basis, readiness_revision
		from task_take_requests where request_id = $1::uuid and issue = $2 and task_key = $3 and team_run = $4::uuid`,
		take.RequestID, issue, task, team.run).Scan(&row.position, &row.attempt, &row.refused, &data, &revision)
	basisOK := json.Unmarshal(data, &basis) == nil
	basis.TeamRun, basis.RequestID, basis.ReadinessRevision = team.run, take.RequestID, revision
	if err != nil || row.position < 1 || !basisOK || !outside643SameTake(basis, take) {
		t.Fatal("saved_take_identity_mismatch")
	}
	return row
}

func outside643SameTake(a, b report.TaskTake) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(left, right)
}

func outside643CheckOrdinary(t *testing.T, team composedTeam, slot dispatch.WorkflowTaskSlot, take report.TaskTake) {
	t.Helper()
	if take.TeamIssue != team.issue || take.TeamRun != team.run || take.ArchitectSession != team.architectSession ||
		uuid.Validate(take.RequestID) != nil || take.ReadinessRevision != slot.ReadinessRevision ||
		take.HeldAttempt != "" || take.Retry != nil || take.Capability == nil ||
		*take.Capability != (report.TaskCapability{Repository: composedSourceRepo, Role: "implementer"}) ||
		!slices.Equal(take.DependencyInputs, slot.DependencyInputs) {
		t.Fatal("unexpected_signed_ordinary_take")
	}
}

func outside643Census(t *testing.T, db *pgx.Conn, team composedTeam, issue, task string, fence, committed report.TaskTake, attempt string) [5]int {
	t.Helper()
	var counts [5]int
	err := db.QueryRow(t.Context(), `select
		(select count(*) from workflow_task_slots where issue_key = $1 and task_key = $2),
		(select count(*) from workflow_task_take_requests where issue_key = $1 and task_key = $2 and refusal is not null),
		(select count(*) from workflow_task_take_requests where issue_key = $1 and task_key = $2 and attempt is not null),
		(select count(*) from workflow_task_attempts where issue_key = $1 and task_key = $2),
		(select count(*) from workflow_task_take_requests where issue_key = $1 and task_key = $2)`, issue, task).
		Scan(&counts[0], &counts[1], &counts[2], &counts[3], &counts[4])
	if err != nil || counts[0] != 1 {
		t.Fatal("take_census_not_enumerated")
	}
	for _, item := range []struct {
		take report.TaskTake
		want string
	}{{fence, ""}, {committed, attempt}} {
		if item.take.RequestID == "" {
			continue
		}
		var storedAttempt string
		var bodyMatches bool
		if err := db.QueryRow(t.Context(), `select coalesce(attempt::text, ''), take_body = $6::jsonb
			from workflow_task_take_requests where issue_key = $1 and task_key = $2 and request_id = $3::uuid
			and team_run = $4::uuid and team_project = $5`, issue, task, item.take.RequestID, team.run,
			team.rig.cfg.Project, item.take).Scan(&storedAttempt, &bodyMatches); err != nil || !bodyMatches || storedAttempt != item.want {
			t.Fatal("durable_take_answer_identity_mismatch")
		}
	}
	return counts
}

func outside643Fence(t *testing.T, f *composedOutside, db *pgx.Conn, team composedTeam, issue, corrected string) report.TaskTake {
	t.Helper()
	initial := outside643View(t, f, team, issue)
	slot := outside630Slot(t, initial, "discard")
	if initial.Repository == nil || *initial.Repository != composedSourceRepo || !slot.Ready || slot.Attempt != "" {
		t.Fatal("repository_a_not_ready")
	}
	path := "/api/v2/issues/" + issue + "/tasks/" + url.PathEscape(slot.Key) + "/take"
	settlementPath := path + "-settlement"
	target, err := url.Parse(f.board.base)
	if err != nil { t.Fatal("invalid_mounted_address") }
	forward := httputil.NewSingleHostReverseProxy(target)
	type observed struct {
		input report.TaskTakeSettlementRequest
		answer report.TaskTakeSettlement
		status int
		signed bool
		dropped bool
	}
	original := make(chan observed, 1)
	settlements := make(chan observed, 8)
	var badProof atomic.Bool
	var ordinary, settle atomic.Int32
	release := make(chan struct{})
	var unblock sync.Once
	open := func() { unblock.Do(func() { close(release) }) }
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.URL.EscapedPath()
		if r.Method != http.MethodPost || r.URL.RawQuery != "" || (route != path && route != settlementPath) {
			forward.ServeHTTP(w, r)
			return
		}
		if route == settlementPath && badProof.Load() {
			r.Header.Set("DPoP", "invalid-proof-for-synthetic-request")
			forward.ServeHTTP(w, r)
			return
		}
		data, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		var seen observed
		if err != nil || json.Unmarshal(data, &seen.input) != nil || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		seen.signed = strings.HasPrefix(r.Header.Get("Authorization"), "DPoP ") && r.Header.Get("DPoP") != ""
		r.Body = io.NopCloser(bytes.NewReader(data))
		if route == path {
			if ordinary.Add(1) == 1 {
				original <- seen
				select { case <-release: case <-r.Context().Done(): return }
			}
			forward.ServeHTTP(w, r)
			return
		}
		attempt := settle.Add(1)
		recorded := httptest.NewRecorder()
		forward.ServeHTTP(recorded, r)
		seen.status = recorded.Code
		if seen.status == http.StatusOK {
			_ = json.Unmarshal(recorded.Body.Bytes(), &seen.answer)
			if attempt == 2 {
				if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
					_ = conn.Close()
					seen.dropped = true
				}
			}
		}
		settlements <- seen
		if !seen.dropped {
			for key, values := range recorded.Header() { w.Header()[key] = values }
			w.WriteHeader(recorded.Code)
			_, _ = w.Write(recorded.Body.Bytes())
		}
	}))
	f.proxy.forward(proxy.URL)
	defer func() { open(); f.proxy.forward(f.board.base); proxy.Close() }()
	architect := team.rig.architects[team.issue]
	grantID := sessionGrants(t, team.rig.d, architect.session, architect.secret, team.issue)()
	if grantID == "" || architect.session != team.architectSession { t.Fatal("missing_executing_architect_grant") }
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	args := map[string]string{"grantId": grantID, "issue": issue, "task": slot.Key}
	firstA := make(chan int, 1)
	finished := make(chan struct{})
	mark := f.proxy.count()
	go func() {
		defer close(finished)
		status, _ := team.rig.d.requestUnder(ctx, http.MethodPost, "/legion/v1/tasks/take", args, false)
		firstA <- status
	}()
	defer func() { cancel(); open(); <-finished }()
	got := testwait.ReceiveWithin(t, 15*time.Second, "original A Take", "the executing architect requested the original task", original)
	if !got.signed { t.Fatal("repository_a_take_not_signed") }
	take := got.input.TaskTake
	outside643CheckOrdinary(t, team, slot, take)
	saved := outside643Local(t, team, issue, slot.Key, take)
	empty := [5]int{1, 0, 0, 0, 0}
	refused := [5]int{1, 1, 0, 0, 1}
	if saved.attempt != "" || saved.refused || outside643Census(t, db, team, issue, slot.Key, report.TaskTake{}, report.TaskTake{}, "") != empty {
		t.Fatal("repository_a_take_not_pending")
	}
	outside643Stage("repository_a_take_pending")
	outside643Repository(t, f, issue, corrected)
	changed := outside643View(t, f, team, issue)
	changedSlot := outside630Slot(t, changed, "discard")
	if changed.Repository == nil || *changed.Repository != corrected || changedSlot.Key != slot.Key ||
		!changedSlot.Ready || changedSlot.Attempt != "" || changedSlot.ReadinessRevision != slot.ReadinessRevision {
		t.Fatal("repository_b_changed_more_than_authority")
	}
	if _, err := db.Exec(t.Context(), `create sequence outside651_commit_attempts;
		grant usage on sequence outside651_commit_attempts to public;
		create function outside651_fail_first() returns trigger language plpgsql as $$
		begin
			if nextval('outside651_commit_attempts') = 1 then
				raise exception 'outside651 exact first refusal commit';
			end if;
			return null;
		end $$;`); err != nil { t.Fatal("could_not_install_commit_fault") }
	if _, err := db.Exec(t.Context(), `create constraint trigger outside651_exact_commit
			after insert on workflow_task_take_requests deferrable initially deferred for each row
			when (new.request_id = '` + take.RequestID + `'::uuid and new.refusal is not null and new.attempt is null)
			execute function outside651_fail_first()`); err != nil { t.Fatal("could_not_bind_commit_fault") }
	sequence := func(want int64) {
		t.Helper()
		var n int64
		var used bool
		if err := db.QueryRow(t.Context(), `select last_value, is_called from outside651_commit_attempts`).Scan(&n, &used); err != nil || !used || n != want {
			t.Fatal("wrong_number_of_exact_refusal_commit_attempts")
		}
	}
	callB := func(label string) observed {
		t.Helper()
		status, _, ordinaryB := f.requestDaemonTake(label, team, issue, outside630DaemonSlot(changedSlot))
		if status < 400 || len(ordinaryB) != 0 || ordinary.Load() != 1 { t.Fatal("b_admitted_an_extra_ordinary_take") }
		seen := testwait.ReceiveWithin(t, 15*time.Second, label, "the architect's authenticated daemon attempted to settle A", settlements)
		if !seen.signed || seen.input.CurrentArchitectSession != team.architectSession || !outside643SameTake(seen.input.TaskTake, take) {
			t.Fatal("wrong_actor_or_basis_on_b_daemon_settlement")
		}
		return seen
	}
	fault := callB("exact-first-b-refusal-commit-failure")
	sequence(1)
	if fault.status < 500 || fault.dropped || outside643Local(t, team, issue, slot.Key, take) != saved ||
		outside643Census(t, db, team, issue, slot.Key, report.TaskTake{}, report.TaskTake{}, "") != empty {
		t.Fatal("first_exact_commit_did_not_roll_back_without_false_terminal")
	}
	outside643Stage("exact_first_refusal_commit_rolled_back")
	answer := callB("b-era-refusal-committed-reply-lost")
	sequence(2)
	if answer.status != http.StatusOK || !answer.dropped || answer.answer.RequestID != take.RequestID || answer.answer.Grant != nil ||
		answer.answer.Refusal != "the task requires a different repository" || outside643Local(t, team, issue, slot.Key, take) != saved ||
		outside643Census(t, db, team, issue, slot.Key, take, report.TaskTake{}, "") != refused {
		t.Fatal("repository_b_did_not_commit_exact_refusal_without_grant")
	}
	outside643Stage("repository_b_fenced_without_grant")
	isRestored := func(view dispatch.WorkflowSnapshot) bool {
		a := outside630Slot(t, view, "discard")
		return view.Repository != nil && *view.Repository == composedSourceRepo &&
			a.Key == slot.Key && a.Ready && a.Attempt == "" && a.ReadinessRevision == slot.ReadinessRevision
	}
	if isRestored(outside643View(t, f, team, issue)) {
		t.Fatal("skipping_a_restoration_passed_the_witness")
	}
	outside643Repository(t, f, issue, composedSourceRepo)
	if !isRestored(outside643View(t, f, team, issue)) {
		t.Fatal("repository_a_not_restored_at_same_readiness")
	}
	open()
	if status := testwait.ReceiveWithin(t, 15*time.Second, "delayed signed A Take", "the real daemon reads the durable refusal", firstA); status != http.StatusConflict {
		t.Fatal("delayed_a_take_not_refused")
	}
	var signedLate int
	for _, sent := range f.proxy.since(t, mark) {
		if sent.Method == http.MethodPost && sent.Scheme == "DPoP" && sent.Route == path && sent.Status == http.StatusConflict && sent.Code == "TASK_TAKE_SUPERSEDED" { signedLate++ }
	}
	row := outside643Local(t, team, issue, slot.Key, take)
	if settle.Load() != 2 || ordinary.Load() != 1 || signedLate != 1 || !row.refused || row.attempt != "" || row.position != saved.position ||
		outside643Census(t, db, team, issue, slot.Key, take, report.TaskTake{}, "") != refused {
		t.Fatal("restored_a_admitted_delayed_request")
	}
	outside643Stage("restored_a_rejected_delayed_take")
	f.proxy.forward(f.board.base)
	settlement := answer.input
	wrong := settlement
	wrong.CurrentArchitectSession = "composed-" + uuid.NewString()
	outside630Refusal(t, f.callWith(f.clients[team.rig], "refuse-wrong-current-architect", http.MethodPost, settlementPath, wrong, http.StatusForbidden), "RUN_REPORT_FORBIDDEN", "")
	f.callWith(f.clients[f.home], "refuse-wrong-executing-project", http.MethodPost, settlementPath, settlement, http.StatusForbidden, http.StatusNotFound)
	wrong = settlement
	wrong.ReadinessRevision++
	outside630Refusal(t, f.callWith(f.clients[team.rig], "refuse-changed-saved-basis", http.MethodPost, settlementPath, wrong, http.StatusConflict), "RUN_REPORT_CONFLICT", "")
	badProof.Store(true)
	f.proxy.forward(proxy.URL)
	f.callWith(f.clients[team.rig], "refuse-wrong-credential-proof", http.MethodPost, settlementPath, settlement, http.StatusUnauthorized)
	f.proxy.forward(f.board.base)
	badProof.Store(false)
	body := f.callWith(f.clients[team.rig], "read-kept-refusal-after-controls", http.MethodPost, settlementPath, settlement, http.StatusOK)
	var stable report.TaskTakeSettlement
	if json.Unmarshal(body, &stable) != nil || stable.RequestID != answer.answer.RequestID || stable.Grant != nil || stable.Refusal != answer.answer.Refusal ||
		outside643Census(t, db, team, issue, slot.Key, take, report.TaskTake{}, "") != refused {
		t.Fatal("settlement_controls_changed_the_kept_refusal")
	}
	sequence(2)
	outside643Stage("wrong_actor_project_basis_and_proof_refused")
	return take
}

func outside651OrdinaryFence(t *testing.T, f *composedOutside, db *pgx.Conn, team composedTeam, issue, corrected string) {
	t.Helper()
	initial := outside643View(t, f, team, issue)
	slot := outside630Slot(t, initial, "late")
	if initial.Repository == nil || *initial.Repository != composedSourceRepo || !slot.Ready || slot.Attempt != "" { t.Fatal("late_take_initial_state") }
	path := "/api/v2/issues/" + issue + "/tasks/" + url.PathEscape(slot.Key) + "/take"
	target, err := url.Parse(f.board.base)
	if err != nil { t.Fatal("late_take_mounted_address") }
	forward := httputil.NewSingleHostReverseProxy(target)
	type observed struct {
		take report.TaskTake
		signed bool
		status int
		code string
		dropped bool
	}
	started, seen := make(chan observed, 1), make(chan observed, 4)
	release := make(chan struct{})
	var unblock sync.Once
	open := func() { unblock.Do(func() { close(release) }) }
	var takes, settles atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.URL.EscapedPath()
		if r.Method == http.MethodPost && route == path+"-settlement" { settles.Add(1) }
		if r.Method != http.MethodPost || route != path {
			forward.ServeHTTP(w, r)
			return
		}
		data, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		var observation observed
		if err != nil || json.Unmarshal(data, &observation.take) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		observation.signed = strings.HasPrefix(r.Header.Get("Authorization"), "DPoP ") && r.Header.Get("DPoP") != ""
		first := takes.Add(1) == 1
		if first {
			started <- observation
			select { case <-release: case <-r.Context().Done(): return }
		}
		answer := httptest.NewRecorder()
		forward.ServeHTTP(answer, r)
		observation.status = answer.Code
		var problem struct { Code string `json:"code"` }
		_ = json.Unmarshal(answer.Body.Bytes(), &problem)
		observation.code = problem.Code
		if first {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
				observation.dropped = true
			}
		}
		seen <- observation
		if !observation.dropped {
			for key, values := range answer.Header() { w.Header()[key] = values }
			w.WriteHeader(answer.Code)
			_, _ = w.Write(answer.Body.Bytes())
		}
	}))
	f.proxy.forward(proxy.URL)
	defer func() { open(); f.proxy.forward(f.board.base); proxy.Close() }()
	architect := team.rig.architects[team.issue]
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	args := map[string]string{"grantId": sessionGrants(t, team.rig.d, architect.session, architect.secret, team.issue)(), "issue": issue, "task": slot.Key}
	answered := make(chan int, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		status, _ := team.rig.d.requestUnder(ctx, http.MethodPost, "/legion/v1/tasks/take", args, false)
		answered <- status
	}()
	defer func() { cancel(); open(); <-finished }()
	first := testwait.ReceiveWithin(t, 15*time.Second, "delayed ordinary A caller", "the architect's real caller reached the proxy", started)
	outside643CheckOrdinary(t, team, slot, first.take)
	if !first.signed { t.Fatal("late_take_not_signed_in_a") }
	saved := outside643Local(t, team, issue, slot.Key, first.take)
	if saved.refused || saved.attempt != "" { t.Fatal("late_take_not_pending_in_a") }
	assertReadiness := func(repo string) {
		t.Helper()
		view := outside643View(t, f, team, issue)
		visible := outside630Slot(t, view, "late")
		if view.Repository == nil || *view.Repository != repo || visible.Key != slot.Key || !visible.Ready || visible.Attempt != "" || visible.ReadinessRevision != slot.ReadinessRevision {
			t.Fatal("late_take_readiness_changed_across_repository_correction")
		}
	}
	outside643Repository(t, f, issue, corrected)
	assertReadiness(corrected)
	open()
	wrongEra := testwait.ReceiveWithin(t, 15*time.Second, "ordinary A Take sent in B", "Dispatch answered while B was current", seen)
	if !outside643SameTake(first.take, wrongEra.take) || !wrongEra.signed || !wrongEra.dropped || wrongEra.status < 400 ||
		testwait.ReceiveWithin(t, 15*time.Second, "lost ordinary B-era answer", "the authentic daemon got no successful response", answered) < 400 || settles.Load() != 0 {
		t.Fatal("late_ordinary_control_did_not_lose_exact_refusal")
	}
	outside643Stage("ordinary_a_answer_lost_while_b_current")
	outside643Repository(t, f, issue, composedSourceRepo)
	assertReadiness(composedSourceRepo)
	status, _, records := f.requestDaemonTake("replay-ordinary-a-after-b-without-settlement", team, issue, outside630DaemonSlot(slot))
	repeated := testwait.ReceiveWithin(t, 15*time.Second, "original ordinary A replay", "the restored repository cannot grant the refused identity", seen)
	if !repeated.signed || !outside643SameTake(first.take, repeated.take) || takes.Load() != 2 || settles.Load() != 0 || len(records) != 1 {
		t.Fatal("late_take_changed_the_exact_request_or_used_settlement")
	}
	if status != http.StatusConflict || repeated.status != http.StatusConflict || wrongEra.status != http.StatusConflict ||
		wrongEra.code != "TASK_TAKE_SUPERSEDED" || repeated.code != wrongEra.code {
		t.Fatal("late_a_replay_did_not_get_the_same_durable_terminal_refusal")
	}
	got := outside643Local(t, team, issue, slot.Key, first.take)
	if !got.refused || got.attempt != "" || got.position != saved.position ||
		outside643Census(t, db, team, issue, slot.Key, first.take, report.TaskTake{}, "") != [5]int{1, 1, 0, 0, 1} {
		t.Fatal("late_a_replay_changed_custody_or_forgot_its_refusal")
	}
	outside643Stage("ordinary_a_replayed_same_durable_refusal_without_settlement")
}

func outside651LaunchAfterLostTake(t *testing.T, f *composedOutside, db *pgx.Conn, team composedTeam, issue string, gate *outside643ReplayGate) composedWorker {
 t.Helper()
 slot := outside630Slot(t, outside643View(t, f, team, issue), "retire")
 if !slot.Ready || slot.Attempt != "" { t.Fatal("retirement_task_not_ready") }
 path := "/api/v2/issues/" + issue + "/tasks/" + url.PathEscape(slot.Key) + "/take"
 gate.target.Store(&issue)
 defer gate.release()
 takes, settles := outside643FaultProxy(t, f, path, false)
 mark := f.proxy.count()
 status, _, _ := f.requestDaemonTake("retire-lost-take", team, issue, outside630DaemonSlot(slot))
 lost := testwait.ReceiveWithin(t, 15*time.Second, "lost Take for G", "the exact real grant committed", takes)
 outside643CheckOrdinary(t, team, slot, lost.take)
 if status < 400 || lost.status != http.StatusOK || !lost.signed || !lost.dropped ||
    lost.grant.Task != slot.Key || lost.grant.TeamRun != team.run || uuid.Validate(lost.grant.Attempt) != nil ||
    outside643Local(t, team, issue, slot.Key, lost.take).attempt != "" { t.Fatal("retirement_take_was_not_committed_with_lost_reply") }
 testwait.ReceiveWithin(t, 20*time.Second, "G source read held before replay", "no reconciliation can recover first", gate.waiting)
 held := outside630Slot(t, outside643View(t, f, team, issue), "retire")
 if held.Attempt != lost.grant.Attempt || held.Ready { t.Fatal("retirement_grant_not_held_after_committed_take") }
 answer := f.requireDaemonTaskTake("retire-replay-through-architect", team, issue, outside630DaemonSlot(held))
 replay := testwait.ReceiveWithin(t, 15*time.Second, "signed settlement for G", "architect replay recovered the grant before opening the gate", settles)
 retake := testwait.ReceiveWithin(t, 15*time.Second, "signed held Take for G", "the replay used the known original attempt", takes)
 if replay.dropped || !replay.signed || replay.status != http.StatusOK || !outside643SameTake(replay.take, lost.take) ||
    replay.settlement.Grant == nil || *replay.settlement.Grant != lost.grant || answer.Attempt != lost.grant.Attempt ||
    !retake.signed || retake.take.HeldAttempt != lost.grant.Attempt || outside643Census(t, db, team, issue, slot.Key, report.TaskTake{}, lost.take, lost.grant.Attempt) != [5]int{1,0,1,1,1} {
  t.Fatal("lost_grant_replay_did_not_keep_exact_grant_g")
 }
 if ordinary := f.proxy.since(t, mark); !slices.ContainsFunc(ordinary, func(w proxyRecord) bool { return w.Route == path+"-settlement" && w.Status == http.StatusOK }) { t.Fatal("missing_signed_grant_settlement") }
 gate.release()
 worker := f.workerFor(team.rig, issue, claim.RoleImplementer, slot.Key)
 if worker.start.Attempt != lost.grant.Attempt || worker.start.TeamIssue != team.issue { t.Fatal("grant_g_did_not_launch_on_original_issue") }
 outside630Starts(t, f, team, issue, claim.RoleImplementer, slot.Key, worker.start.Attempt)
 outside643Stage("lost_response_same_grant_g_launched")
 f.proxy.forward(f.board.base)
 return worker
}

func outside651CustodyCheck(inputs ...string) map[string]any {
 task := composedTaskAs("custody-check", "tester", inputs...)
 task["attests"] = inputs
 return task
}

func outside651OldPlan(t *testing.T, f *composedOutside, db *pgx.Conn, team, owner composedTeam, start composedWorkerStart, issue, artifact, plan string, remaining []map[string]any, retirement map[string]any) {
 t.Helper()
 all := append(append([]map[string]any{}, remaining...), retirement, outside651CustodyCheck("discard", "late", "retire"))
 older := append(append([]map[string]any{}, remaining...), outside651CustodyCheck("discard", "late"))
 newer := outside651HolderDocument(t, f, owner, "holder-restores-retirement-plan-document", issue, "produce", "review", "consume", "sibling", "discard", "late", "retire", "custody-check")
 if newer != artifact { t.Fatal("retirement_amendment_changed_document_identity") }
 f.selectAs("keep-g-on-current-plan", owner, issue, plan,
  map[string]any{"source":"owner", "generation":1, "plan_group":"owner", "artifact_id":artifact, "version":3, "tasks":all}, http.StatusOK)
 body := f.selectAs("deny-stale-cancellation-of-g", owner, issue, plan,
  map[string]any{"source":"owner", "generation":1, "plan_group":"owner", "artifact_id":artifact, "version":2, "tasks":older,
   "cancellations": []report.PlanTaskCancellation{{Task:"retire", Reason:"This is the earlier discarded plan."}}}, http.StatusBadRequest)
 outside630Refusal(t, body, "PLAN_INPUT", "task dispositions require a newly selected plan version")
 current := outside643View(t, f, team, issue)
 held := outside630Slot(t, current, "retire")
 version, ended := outside651Version(current), outside651ScopeEnded(t, db, start)
 if version != 3 || held.Cancelled || held.Attempt != start.Attempt || ended {
  t.Fatalf("stale_cancellation_changed_current_grant_g: plan_version=%d slot=%s cancelled=%t attempt=%s want_attempt=%s scope_ended=%t",
   version, held.Key, held.Cancelled, held.Attempt, start.Attempt, ended)
 }
 outside630Starts(t, f, team, issue, claim.RoleImplementer, held.Key, start.Attempt)
 outside643Stage("stale_cancellation_left_grant_g_running")
}

func outside651Version(view dispatch.WorkflowSnapshot) int {
 if view.Plan == nil || view.Plan.Version == nil { return 0 }
 return *view.Plan.Version
}

func outside651HolderDocument(t *testing.T, f *composedOutside, owner composedTeam, label, issue string, tasks ...string) string {
 t.Helper()
 client, session := f.architectClient(owner)
 answer := f.callWith(client, label, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
  "name": "plan.md", "content": composedOutsideDocument(tasks...),
  "actor": map[string]string{"kind": "session", "id": session},
  "precondition": map[string]string{"document": f.home.documentToken(issue, "plan.md")},
 }, http.StatusOK, http.StatusCreated)
 var uploaded struct { Artifact struct { ID string `json:"id"`; Primary bool `json:"primary"` } `json:"artifact"` }
 if json.Unmarshal(answer, &uploaded) != nil || uploaded.Artifact.ID == "" || uploaded.Artifact.Primary { t.Fatal("holder_plan_document_not_written_as_the_issue_document") }
 return uploaded.Artifact.ID
}

func outside651ScopeEnded(t *testing.T, db *pgx.Conn, start composedWorkerStart) bool {
 t.Helper()
 var ended bool
 if err := db.QueryRow(t.Context(), `select scope_end is not null from workflow_run_launches where issue_key=$1 and run_id=$2::uuid and launch=$3 and binding_id=$4::uuid and session=$5`, start.Issue, start.Attempt, start.Launch, start.BindingID, start.Session).Scan(&ended); err != nil { t.Fatal("exact_launch_scope_row_missing") }
 return ended
}

func outside651LateReport(t *testing.T, f *composedOutside, writer http.RoundTripper, start composedWorkerStart, head, label string, want ...int) []byte {
 t.Helper()
 submission := report.Submission{Launch:start.Launch, BindingID:start.BindingID,
  Facts:report.Facts{Summary:"Late result for the exact held launch", Commit:head, Verdict:"pass", Body:`{}`}}
 path := "/api/v2/issues/"+start.Issue+"/runs/"+start.Attempt+"/reports"
 mark := f.proxy.count()
 body := f.callKeyedWith(&http.Client{Transport:writer, Timeout:20*time.Second}, label, http.MethodPut, path, uuid.NewString(), submission, want...)
 sent := f.proxy.since(t, mark)
 if !slices.ContainsFunc(sent, func(w proxyRecord) bool { return w.Method == http.MethodPut && w.Route == path && w.Scheme == "DPoP" && slices.Contains(want, w.Status) }) { t.Fatal("late_exact_launch_report_never_reached_dispatch_as_signed") }
 return body
}

func outside651ReleaseSibling(t *testing.T, f *composedOutside, db *pgx.Conn, team composedTeam, worker composedWorker, result report.Receipt, gate *outside643ReplayGate) {
 t.Helper()
 start := worker.start
 writer, locator := outside630BoundWriter(t, f, team, start)
 if outside651ScopeEnded(t, db, start) { t.Fatal("release_control_did_not_start_with_a_live_scope") }
 path := "/api/v2/issues/"+start.Issue+"/tasks/"+url.PathEscape(start.Task)+"/release/"
 client := f.clients[team.rig]
 close := dispatch.TaskReleaseClose{TeamRun:team.run, Attempt:start.Attempt, ReleaseID:uuid.NewSHA1(uuid.NameSpaceOID, []byte("outside651/sibling/"+start.Attempt)).String()}
 closeGrant := func() dispatch.TaskRelease {
  t.Helper()
  var result dispatch.TaskRelease
  reply := f.callWith(client, "close-sibling-custody", http.MethodPost, path+"close", close, http.StatusOK)
  if json.Unmarshal(reply, &result) != nil || result.ReleaseID != close.ReleaseID || result.ClosedAt == nil || !result.ScopeEndCensus { t.Fatal("sibling_release_did_not_close_exact_grant") }
  return result
 }
 closed := closeGrant()
 exact := dispatch.TaskLaunchEnd{Attempt:start.Attempt, Number:start.Launch, BindingID:start.BindingID}
 names := func(candidate dispatch.TaskLaunchEnd) bool { return candidate.Attempt == exact.Attempt && candidate.Number == exact.Number }
 if !slices.ContainsFunc(append(closed.Launches, closed.RetiredWithoutEnd...), names) || outside651ScopeEnded(t, db, start) { t.Fatal("release_did_not_expose_live_scope_to_the_control") }
 open := dispatch.TaskReleaseOpen{TeamRun:team.run, ReleaseID:close.ReleaseID, Ended:[]dispatch.TaskLaunchEnd{exact}}
 outside630Refusal(t, f.callWith(client, "refuse-sibling-release-before-execution-end", http.MethodPost, path+"open", open, http.StatusConflict), "RUN_REPORT_CONFLICT", "")
 outside630EndWriter(t, f, team, start, locator)
 gate.release()
 testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the sibling's recorded execution end", func() bool { return outside651ScopeEnded(t, db, start) })
 after := closeGrant()
 if len(after.RetiredWithoutEnd) != 0 || len(after.Launches) > 1 || len(after.Launches) == 1 && !names(after.Launches[0]) { t.Fatal("sibling_release_changed_its_exact_end_census") }
 if len(after.Launches) == 0 { open.Ended = []dispatch.TaskLaunchEnd{} }
 var opened dispatch.TaskRelease
 body := f.callWith(client, "open-sibling-only-after-exact-execution-end", http.MethodPost, path+"open", open, http.StatusOK)
 current := outside630Slot(t, outside643View(t, f, team, start.Issue), "sibling")
 if json.Unmarshal(body, &opened) != nil || opened.ReleaseID != close.ReleaseID || opened.ClosedAt != nil || current.Attempt != "" || current.Ready { t.Fatal("release_did_not_keep_sibling_result_without_custody") }
 outside651LateReport(t, f, writer, start, result.Commit, "refuse-late-exact-launch-report", http.StatusConflict, http.StatusForbidden)
 f.assertSingleWorkerReport("sibling-receipt-survives-exact-release", result)
 outside643Stage("sibling_release_after_exact_end_preserved_report")
}

type outside643ReplayGate struct {
	target  atomic.Pointer[string]
	waiting chan struct{}
	first   chan struct{}
	all     chan struct{}
	started atomic.Int32
}

func newOutside643ReplayGate() *outside643ReplayGate {
	return &outside643ReplayGate{waiting: make(chan struct{}, 1), first: make(chan struct{}, 1), all: make(chan struct{})}
}

func (g *outside643ReplayGate) beforeSnapshot(ctx context.Context, issue string) {
	if target := g.target.Load(); target == nil || *target != issue {
		return
	}
	select {
	case g.waiting <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
	case <-g.first:
		g.started.Add(1)
	case <-g.all:
	}
}

func (g *outside643ReplayGate) release() {
	if g.target.Swap(nil) != nil {
		close(g.all)
	}
}

type outside643WireAnswer struct {
	take       report.TaskTake
	settlement report.TaskTakeSettlement
	grant      report.TaskGrant
	architect  string
	status     int
	signed     bool
	dropped    bool
}

func outside643FaultProxy(t *testing.T, f *composedOutside, path string, loseSettlement bool) (<-chan outside643WireAnswer, <-chan outside643WireAnswer) {
	t.Helper()
	target, err := url.Parse(f.board.base)
	if err != nil {
		t.Fatal("mounted_dispatch_address_invalid")
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	takes, settles := make(chan outside643WireAnswer, 8), make(chan outside643WireAnswer, 8)
	var takeCount, settleCount atomic.Int32
	barrier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.URL.EscapedPath()
		if r.Method != http.MethodPost || r.URL.RawQuery != "" || (route != path && route != path+"-settlement") {
			forward.ServeHTTP(w, r)
			return
		}
		raw, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var request report.TaskTakeSettlementRequest
		_ = json.Unmarshal(raw, &request)
		rec := httptest.NewRecorder()
		forward.ServeHTTP(rec, r)
		answer := outside643WireAnswer{take: request.TaskTake, architect: request.CurrentArchitectSession, status: rec.Code,
			signed: strings.HasPrefix(r.Header.Get("Authorization"), "DPoP ")}
		events := takes
		drop := false
		if route == path {
			drop = takeCount.Add(1) == 1
			_ = json.Unmarshal(rec.Body.Bytes(), &answer.grant)
		} else {
			events = settles
			drop = settleCount.Add(1) == 1 && loseSettlement
			_ = json.Unmarshal(rec.Body.Bytes(), &answer.settlement)
		}
		if drop && answer.status == http.StatusOK {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
				answer.dropped = true
			}
		}
		select {
		case events <- answer:
		default:
		}
		if !answer.dropped {
			for key, values := range rec.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
		}
	}))
	f.proxy.forward(barrier.URL)
	t.Cleanup(func() {
		f.proxy.forward(f.board.base)
		barrier.Close()
	})
	return takes, settles
}

func outside643Cancel(t *testing.T, f *composedOutside, db *pgx.Conn, team composedTeam, source scratchIssue, artifact, plan, head string,
	replay, releaseGate *outside643ReplayGate, fence report.TaskTake, retiring composedWorker, producerRun, reviewerRun string, discardTask, lateTask, retireTask map[string]any, kept ...map[string]any,
) map[string]any {
	t.Helper()
	issue := source.Key
	initial := outside643View(t, f, team, issue)
	slot, sibling := outside630Slot(t, initial, "discard"), outside630Slot(t, initial, "sibling")
	if !slot.Ready || slot.Attempt != "" || !sibling.Ready || sibling.Attempt != "" {
		t.Fatal("cancellation_and_sibling_not_independently_ready")
	}
	replay.target.Store(&issue)
	path := "/api/v2/issues/" + issue + "/tasks/" + url.PathEscape(slot.Key) + "/take"
	takes, settles := outside643FaultProxy(t, f, path, true)
	mark := f.proxy.count()
	status, _, _ := f.requestDaemonTake("lose-cancelled-take-answer", team, issue, outside630DaemonSlot(slot))
	lost := testwait.ReceiveWithin(t, 15*time.Second, "lost original Take", "mounted Dispatch committed before its response was dropped", takes)
	outside643CheckOrdinary(t, team, slot, lost.take)
	if status < 400 || lost.status != http.StatusOK || !lost.dropped || !lost.signed ||
		lost.take.RequestID == fence.RequestID || lost.grant.Task != slot.Key || lost.grant.TeamRun != team.run || uuid.Validate(lost.grant.Attempt) != nil {
		t.Fatal("initial_take_reply_not_lost_after_exact_signed_commit")
	}
	pending := outside643Local(t, team, issue, slot.Key, lost.take)
	if pending.refused || pending.attempt != "" {
		t.Fatal("lost_take_already_materialized")
	}
	outside643Stage("signed_take_committed_reply_lost")
	testwait.ReceiveWithin(t, 20*time.Second, "parked executing-daemon source read", "no source replay can see the sibling before the amendment", replay.waiting)
	siblingStatus, siblingBody, siblingTakes := f.requestDaemonTake("take-sibling-through-current-architect", team, issue, outside630DaemonSlot(sibling))
	var siblingGrant api.TaskTakeResponse
	if siblingStatus != http.StatusOK || json.Unmarshal(siblingBody, &siblingGrant) != nil ||
		uuid.Validate(siblingGrant.Attempt) != nil || siblingGrant.Task != sibling.Key || siblingGrant.Issue != issue ||
		len(siblingTakes) != 1 || siblingTakes[0].Scheme != "DPoP" || siblingTakes[0].Status != http.StatusOK {
		t.Fatal("sibling_grant_not_signed_exactly_once_through_the_architect")
	}
	outside643Stage("signed_sibling_take_through_architect")

	f.home.addLabel(issue, asPerson, "legion")
	f.home.admit(issue)
	f.home.ready(issue)
	owner := f.planTeam(f.home, issue)
	remaining := append(append([]map[string]any{}, kept...), discardTask, lateTask)
	outside651OldPlan(t, f, db, team, owner, retiring.start, issue, artifact, plan, remaining, retireTask)
	writer, _ := outside630BoundWriter(t, f, team, retiring.start)
	revised := outside651HolderDocument(t, f, owner, "holder-writes-amended-plan-document", issue, "produce", "review", "consume", "sibling")
	if revised != artifact {
		t.Fatal("amendment_created_another_plan_document")
	}
	f.selectPlan("signed-owner-cancels-only-discard", issue, plan, map[string]any{
		"source": "owner", "generation": 1, "plan_group": "owner", "artifact_id": artifact, "version": 4,
		"tasks": kept, "plan_attempt": owner.attempt, "architect_session": owner.architectSession,
		"cancellations": []report.PlanTaskCancellation{{Task: "discard", Reason: "This work is no longer needed."}, {Task: "late", Reason: "The held request is no longer needed."}, {Task: "retire", Reason: "End the original active outside launch."}, {Task: "custody-check", Reason: "Its inputs were cancelled."}},
	})
	amended := outside643View(t, f, team, issue)
	removed := outside630Slot(t, amended, "discard")
	active := outside630Slot(t, amended, "sibling")
	count := outside643Census(t, db, team, issue, slot.Key, fence, lost.take, lost.grant.Attempt)
	if amended.Plan == nil || amended.Plan.ID != plan || amended.Plan.Version == nil || *amended.Plan.Version != 4 ||
		slices.ContainsFunc(amended.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == "discard" }) ||
		!removed.Cancelled || removed.Attempt != lost.grant.Attempt || removed.LaunchReady ||
		!active.LaunchReady || active.Cancelled || active.Attempt != siblingGrant.Attempt || active.TeamRun != team.run ||
		count != [5]int{1, 1, 1, 1, 2} {
		t.Fatal("amendment_did_not_keep_exact_cancelled_attempt_and_eligible_sibling")
	}
	if len(outside630Attempt(t, amended, siblingGrant.Attempt).Launches) != 0 ||
		slices.ContainsFunc(f.workerRuntimes[team.rig].launchesFor(issue), func(launch composedLaunch) bool {
			return launch.task == sibling.Key
		}) {
		t.Fatal("sibling_started_before_the_first_replay")
	}
	outside643Stage("signed_amendment_retained_cancelled_attempt")
	check := outside630Slot(t, amended, "custody-check")
	if !check.Cancelled || check.Attempt != "" { t.Fatal("custody_attester_not_cancelled_unstarted") }
	retired := outside630Slot(t, amended, "retire")
	if !retired.Cancelled || retired.Attempt != retiring.start.Attempt || retired.LaunchReady {
		t.Fatal("current_amendment_did_not_cancel_exact_grant_g")
	}
	late := outside651LateReport(t, f, writer, retiring.start, head, "keep-late-exact-launch-report-as-history", http.StatusOK)
	var history report.Receipt
	var lateRows, historyRows int
	if err := db.QueryRow(t.Context(), `select count(*), count(*) filter (where state = 'historical') from workflow_run_reports where issue_key=$1 and run_id=$2::uuid`,
		issue, retiring.start.Attempt).Scan(&lateRows, &historyRows); err != nil || json.Unmarshal(late, &history) != nil || history.Status != report.Historical ||
		!history.ForLaunch(retiring.start.Issue, retiring.start.Attempt, retiring.start.Launch, retiring.start.Session) || history.Commit != head ||
		lateRows != 1 || historyRows != 1 { t.Fatal("late_report_changed_cancelled_grant_g") }
	if after := outside630Slot(t, outside643View(t, f, team, issue), "retire"); !after.Cancelled || after.Attempt != retiring.start.Attempt || after.LaunchReady {
		t.Fatal("late_report_changed_cancelled_grant_g")
	}
	outside643Stage("late_report_refused_on_cancelled_grant_g")

	replay.first <- struct{}{}
	first := testwait.ReceiveWithin(t, 20*time.Second, "the first cancelled settlement", "the executing daemon sends the original signed Take", settles)
	validSettlement := func(seen outside643WireAnswer, dropped bool) bool {
		return seen.signed && seen.status == http.StatusOK && seen.dropped == dropped && seen.architect == team.architectSession &&
			outside643SameTake(seen.take, lost.take) && seen.settlement.RequestID == lost.take.RequestID &&
			seen.settlement.Refusal == "" && seen.settlement.Grant != nil && *seen.settlement.Grant == lost.grant
	}
	checkSettlement := func(seen outside643WireAnswer, dropped bool) {
		t.Helper()
		if !validSettlement(seen, dropped) { t.Fatal("settlement_did_not_return_the_exact_cancelled_grant") }
	}
	checkSettlement(first, true)
	outside643Stage("first_cancelled_settlement_reply_lost")
	worker := f.workerFor(team.rig, issue, claim.RoleTester, sibling.Key)
	outside651ExactChecker(t, outside630Attempt(t, outside643View(t, f, team, issue), worker.start.Attempt), producerRun, reviewerRun)
	afterFirst := outside643Local(t, team, issue, slot.Key, lost.take)
	local := openOutboxStore(t, team.rig.pool)
	beforeRecovery, err := local.TaskTakePosition(t.Context(), issue, slot.Key, team.run, lost.grant.Attempt)
	if err != nil || beforeRecovery != 0 {
		t.Fatal("lost_take_was_already_visible_at_an_outbox_position")
	}
	if worker.start.Attempt != siblingGrant.Attempt || worker.start.TeamIssue != team.issue ||
		replay.started.Load() != 1 || afterFirst != pending {
		t.Fatal("sibling_did_not_start_in_the_first_replay_with_recovery_still_pending")
	}
	outside643Stage("sibling_started_in_only_released_replay")
	replay.release()
	second := testwait.ReceiveWithin(t, 20*time.Second, "the retried cancelled settlement", "another pass delivers the same signed receipt", settles)
	checkSettlement(second, false)
	altered := second
	changedGrant := *second.settlement.Grant
	changedGrant.Attempt = uuid.NewString()
	altered.settlement.Grant = &changedGrant
	if validSettlement(altered, false) { t.Fatal("checker_accepted_an_altered_grant_receipt") }
	outside643Stage("altered_recovered_receipt_rejected")
	var position int64
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the exact original outbox position to become recoverable", func() bool {
		row := outside643Local(t, team, issue, slot.Key, lost.take)
		if row.refused || row.position != pending.position {
			t.Fatal("cancelled_request_changed_outbox_position")
		}
		if row.attempt != lost.grant.Attempt {
			return false
		}
		position, err = local.TaskTakePosition(t.Context(), issue, slot.Key, team.run, lost.grant.Attempt)
		if err != nil || position != pending.position {
			t.Fatal("recovered_take_did_not_reuse_its_original_outbox_position")
		}
		return true
	})
	outside643Stage("cancelled_receipt_recovered_at_original_position")
	releaseGate.target.Store(&issue)
	defer releaseGate.release()
	result := f.submitWorkerReport(worker, composedWorkerReportInput{WaitForStop: true,
		Facts: report.Facts{Summary: "Checked the independent original work", Verdict: "pass", Commit: head, Body: `{}`}})
	f.completed("sibling-result", issue, worker, result)
	f.assertSingleWorkerReport("sibling-report-on-original-issue", result)
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the sibling's pass to stand before its release", func() bool {
		checked := outside630Attempt(t, outside643View(t, f, team, issue), worker.start.Attempt)
		return checked.PassStands && checked.Report != nil && checked.Report.ID == result.ID
	})
	for _, r := range []*personHandoverRig{f.home, f.other} {
		for _, start := range f.workerRuntimes[r].launchesFor(issue) {
			if start.task == outside630Slot(t, amended, "custody-check").Key { t.Fatal("custody_attester_launched") }
			if start.task == slot.Key {
				t.Fatal("the_cancelled_attempt_launched")
			}
		}
	}
	finalCounts := outside643Census(t, db, team, issue, slot.Key, fence, lost.take, lost.grant.Attempt)
	var ordinary, settlement int
	for _, sent := range f.proxy.since(t, mark) {
		if sent.Method != http.MethodPost {
			continue
		}
		if sent.Route == path {
			ordinary++
		} else if sent.Route == path+"-settlement" {
			settlement++
		}
	}
	if ordinary != 1 || settlement != 2 || finalCounts != [5]int{1, 1, 1, 1, 2} ||
		!outside630Slot(t, outside643View(t, f, team, issue), "discard").Cancelled {
		t.Fatal("cancelled_replay_created_another_take_or_grant")
	}
	outside643Stage("cancelled_census_one_grant_and_sibling_report")
	outside651ReleaseSibling(t, f, db, team, worker, result, releaseGate)
	return map[string]any{
		"request": lost.take.RequestID, "attempt": lost.grant.Attempt, "sibling_attempt": result.Run, "sibling_report": result.ID,
		"original_position": pending.position, "recovered_position": position, "first_passes": replay.started.Load(),
		"ordinary_takes": ordinary, "settlements": settlement, "census": finalCounts,
	}
}

func outside651ExactChecker(t *testing.T, attempt dispatch.WorkflowAttempt, producer, review string) {
 t.Helper()
 if len(attempt.Inputs) != 2 || !slices.Contains(attempt.Inputs, dispatch.WorkflowInput{Attempt:producer, Attests:true}) ||
     !slices.Contains(attempt.Inputs, dispatch.WorkflowInput{Attempt:review}) {
  t.Fatal("checker_did_not_take_exact_original_inputs")
 }
}
