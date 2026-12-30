package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

type queuedRow struct{ kind, issue, payload string }

const (
	uuidA = "3b9ac9ff-0000-4000-8000-000000000001"
	head  = "2222222222222222222222222222222222222222"
)

var rowsOfOldBuilds = []queuedRow{
	{"agent_message", "FIX-1", `{"role":"implementer","session":"session-1","text":"a message"}`},
	{"attestation_record", "FIX-1", `{"generation":1,"task":"default","attester":"default","place":3,"step":"","entry":1,"attempt":1,"source_head":"` + head + `","read_head":"` + head + `","verdict":"pass"}`},
	{"cap_prompt", "FIX-1", `{"role":"implementer","claim":"legion-fix-fix-1-implementer","body":"words"}`},
	{"check_bound", "FIX-2", `{"openedAt":"2026-12-20T00:00:00Z"}`},
	{"check_look", "FIX-2", `{"look":1,"openedAt":"2026-12-20T00:00:00Z"}`},
	{"check_wake", "FIX-2", `{"look":1,"openedAt":"2026-12-20T00:00:00Z","wakeAt":"2026-12-21T00:00:00Z","reason":"named"}`},
	{"claim_release", "FIX-1", `{"session":"session-1"}`},
	{"close_read", "FIX-2", `{"generation":1}`},
	{"close_wait_publish", "FIX-2", `{"generation":1}`},
	{"conflict_confirm", "FIX-1", `{"number":101,"head":"` + head + `","firstReadAt":"2026-12-20T00:00:00Z"}`},
	{"controller_notice", "FIX-1", `{"kind":"triage","reason":"new"}`},
	{"controller_notice", "FIX-1", `{"kind":"pod-wait-held","role":"implementer","reason":"The last read of its workspace failed."}`},
	{"controller_notice", "FIX-1", `{"kind":"closed-check-failed","reason":"a fail"}`},
	{"controller_notice", "FIX-1", `{"kind":"tree-stalled","reason":"a stall"}`},
	{"controller_notice", "FIX-1", `{"kind":"provider-errors","role":"architect","reason":"errors"}`},
	{"core_outage", "FIX-1", `{"project":"FIX","action":"join","item":1,"effect":1}`},
	{"core_point", "FIX-1", `{"core":"workflow","project":"FIX","id":2,"due":2,"obligation":{"kind":"step","subject":"s","episode":1},"point":"alert"}`},
	{"design_changes", "FIX-1", `{}`},
	{"design_gates_publish", "FIX-1", `{"issue":"FIX-1","gates":[],"open":true}`},
	{"dispatch_message", "FIX-1", `{"body":"a message"}`},
	{"dispatch_status", "FIX-1", `{"kind":"ordinary","status":"in_progress","observedStatus":"todo"}`},
	{"dispatch_status", "FIX-2", `{"kind":"close","status":"done","observedStatus":"verifying"}`},
	{"dispatch_status", "FIX-2", `{"kind":"reassert","status":"in_progress","observedStatus":"done","observedSeq":5}`},
	{"dispatch_status", "FIX-2", `{"kind":"next-change-todo","status":"todo","observedStatus":"done"}`},
	{"forward_merge_read", "FIX-1", `{"id":"` + uuidA + `","generation":1,"task":"default","repo":"acme/widgets","number":101,"baseBranch":"main","from":"a","head":"` + head + `"}`},
	{"forward_merge_read", "FIX-1", `{"id":"` + uuidA + `","generation":1,"task":"default","repo":"acme/widgets","number":101,"baseBranch":"main","from":"a","head":"b"}`},
	{"gate_seed", "FIX-1", `{"artifactId":"a-FIX-1","step":"spec","version":1,"generation":1}`},
	{"gated_steps_publish", "FIX", `{"project":"FIX","steps":["spec"]}`},
	{"gateway_class", "FIX-1", `{"issue":"FIX-1"}`},
	{"hook_prompt", "FIX-1", `{"hook":"h","role":"implementer","from":"testing","to":"implementing","count":1,"counts":{},"prompt":"words"}`},
	{"issue_branch", "FIX-1", `{"generation":1}`},
	{"issue_bundle", "FIX-1", `{"tree":"FIX-1","generation":1,"treeGeneration":1,"role":"tester"}`},
	{"issue_bundle", "FIX-2", `{"tree":"FIX-2","generation":1,"treeGeneration":1,"role":"implementer","close":true}`},
	{"issue_release", "FIX-1", `{"tree":"FIX-1","generation":1,"treeGeneration":1}`},
	{"issue_suspend", "FIX-2", `{"tree":"FIX-2","generation":1,"treeGeneration":1}`},
	{"linger_close", "FIX-2", `{"generation":1}`},
	{"merge_forward", "FIX-1", `{"role":"implementer","step":"ask","head":"` + head + `","base":"main","phase":"implementing","pullRequest":101}`},
	{"merge_forward", "FIX-1", `{"role":"implementer","step":"ask","head":"` + head + `","base":"main","phase":"implementing","pullRequest":109}`},
	{"merge_queue_read", "FIX-1", `{"number":101,"head":"` + head + `"}`},
	{"merge_queue_removal", "FIX-1", `{"number":101,"head":"` + head + `"}`},
	{"merge_read", "FIX-2", `{"issue":"FIX-2","generation":1,"requester":"person","request":"again","progress":{}}`},
	{"notice", "FIX-1", `{"kind":"child-closed","role":"architect","reason":"a child"}`},
	{"notice", "FIX-1", `{"kind":"resting-root","role":"architect","reason":"a root"}`},
	{"notice", "FIX-1", `{"kind":"retro-held","role":"implementer","reason":"a hold"}`},
	{"notice", "FIX-1", `{"kind":"base-merged","role":"architect","reason":"a base"}`},
	{"notice", "FIX-1", `{"kind":"branch-refused","role":"architect","reason":"a refusal"}`},
	{"notice", "FIX-1", `{"kind":"task-join-failed","role":"architect","reason":"a join"}`},
	{"notice", "FIX-1", `{"kind":"status-reasserted","role":"architect","reason":"a status"}`},
	{"notice", "FIX-1", `{"kind":"design-gate-overdue","role":"architect","reason":"a gate"}`},
	{"notice", "FIX-1", `{"kind":"core-obligation-owner","role":"architect","reason":"an obligation"}`},
	{"notice", "FIX-1", `{"kind":"workspace-kept","role":"architect","reason":"a workspace"}`},
	{"pending_basis_seed", "FIX-1", `{"step":"spec","artifactId":"a","basisArtifactId":"b","basisVersion":1,"ask":"ask-1","generation":1,"registeredAt":"2026-12-20T00:00:00Z"}`},
	{"phase_ended", "FIX-1", `{"role":"implementer","from":"implementing","to":"awaiting_children","reason":"children"}`},
	{"plan_record", "FIX-1", `{"id":"` + uuidA + `","generation":1,"source":"default","tasks":[]}`},
	{"project_controller_publish", "FIX", `{}`},
	{"pull_request_branch_read", "FIX-1", `{"generation":1,"repo":"acme/widgets","number":101,"branches":["legion/FIX-1"]}`},
	{"pull_request_link_read", "FIX-1", `{"repo":"acme/widgets","number":109}`},
	{"reparent_seed", "FIX-1", `{"parent":"FIX-4","tree":"FIX-4","ran":"it runs"}`},
	{"retro_bound", "FIX-2", `{"generation":1}`},
	{"role_holders_publish", "FIX-1", `{"issue":"FIX-1"}`},
	{"role_message", "FIX-1", `{"role":"architect","body":"a message"}`},
	{"state_admission", "FIX", `{"project":"FIX","run":"r","admission":{}}`},
	{"state_boot", "FIX", `{"project":"FIX","run":"r","settings":{},"schemaVersion":1}`},
	{"state_change", "FIX-1", `{"project":"FIX","run":"r","issue":"FIX-1","changes":[{"field":"phase","old":null,"new":"implementing"}]}`},
	{"step_record", "FIX-1", `{"id":"` + uuidA + `","task":"default","step":2,"kind":"step","role":"implementer","type":"implementation","agent":"implementer","generation":1}`},
	{"supervise", "FIX-1", `{"op":"start","tree":"FIX-1","role":"implementer","generation":1}`},
	{"supervise", "FIX-1", `{"op":"release","tree":"FIX-1","role":"tester","generation":1}`},
	{"supervise", "FIX-1", `{"op":"start","tree":"FIX-1","role":"tester","generation":1,"wakeKind":"backstop"}`},
	{"task_branch", "FIX-1", `{"generation":1,"task":"default","attempt":1}`},
	{"task_branch", "FIX-1", `{"generation":1,"task":"default","attempt":1,"readAttestations":true}`},
	{"task_copy_remove", "FIX-1", `{"task":"t2","branch":"legion/FIX-1-t2"}`},
	{"task_pull_requests_close", "FIX-1", `{"generation":1,"numbers":[7],"comment":"Merged in #6."}`},
	{"update_ask", "FIX-1", `{"role":"implementer","round":"r","text":"words"}`},
	{"wait_due", "FIX-1", `{"id":"wait-1"}`},
	{"worker_event", "FIX", `{"project":"FIX","run":"r","at":"2026-12-20T00:00:00Z","events":[{"kind":"tick"}]}`},
	{"workspace_remove", "FIX-2", `{"linger":1}`},
}

var oldBuildKinds = strings.Fields(`agent_message attestation_record cap_prompt check_bound check_look check_wake claim_release close_read
	close_wait_publish conflict_confirm controller_notice core_outage core_point design_changes design_gates_publish dispatch_message
	dispatch_status forward_merge_read gate_seed gated_steps_publish gateway_class hook_prompt issue_branch issue_bundle issue_release
	issue_suspend linger_close merge_forward merge_queue_read merge_queue_removal merge_read notice pending_basis_seed phase_ended
	plan_record project_controller_publish pull_request_branch_read pull_request_link_read reparent_seed retro_bound role_holders_publish
	role_message state_admission state_boot state_change step_record supervise task_branch task_copy_remove task_pull_requests_close
	update_ask wait_due worker_event workspace_remove`)

var holdsOfOldBuilds = strings.Fields(`boot.outbox.issue_bundle boot.outbox.merge_forward boot.outbox.merge_forward-astray boot.outbox.pod-wait-held
	boot.pull_requests.merge_forward-current outbox.backstop-start outbox.base-merged outbox.branch-refused outbox.check_look-open outbox.close_read
	outbox.close_wait_publish outbox.closed-check-failed outbox.conflict_confirm outbox.forward_merge_read-outstanding outbox.issue_branch
	outbox.issue_release-idle outbox.merge_queue_read outbox.merge_queue_removal outbox.merge_read outbox.provider-errors-architect
	outbox.pull_request_branch_read outbox.pull_request_link_read outbox.release-stop outbox.retro_bound-open outbox.status-next-change-todo
	outbox.status-reassert outbox.task-join-failed outbox.task_branch-attests outbox.task_pull_requests_close outbox.tree-stalled
	outbox.workspace-check-idle`)

func TestEveryKindThatTheOldBuildsQueueIsReviewedOrDecoded(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, `delete from outbox;
insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at, looks, look_open, role)
	values ('FIX-2', 'FIX', 'FIX-2', 'acme/widgets', 102, repeat('1', 40), '2026-12-20 00:00:00+00', '2026-12-30 00:00:00+00', 1, true, 'tester');
insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, entry)
	values ('FIX-2', 1, 'FIX-2', '2026-12-18 00:00:00+00', '2026-12-19 00:00:00+00', '2026-12-19 00:00:00+00', '2026-12-20 00:00:00+00', 'legion-fix-fix-2-implementer', 0);
update pull_requests set merge_forward = jsonb_build_object('head', head_sha, 'base', 'main', 'phase', 'implementing', 'why', 'merge-next', 'askedAt', '2026-12-20T00:00:00Z') where number = 101`)
	seeded := map[string]bool{}
	for _, row := range rowsOfOldBuilds {
		seeded[row.kind] = true
		alter(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, $2, $3, 0, now(), '')`, row.kind, row.issue, row.payload)
	}
	for _, kind := range oldBuildKinds {
		if !seeded[kind] {
			t.Errorf("no row of the kind %s is seeded", kind)
		}
	}
	o := checkStore(t, store, options{})
	if strings.Contains(o.stdout, "no reviewed change explains") {
		t.Error("a kind that an old build queues is lost with no reviewed reason")
	}
	if !strings.HasPrefix(o.step("read"), "step read: ok") {
		t.Errorf("step line %q; want the new build to decode each row that stays", o.step("read"))
	}
	requireRefused(t, o, "base reads", "forward_merge_read: 1 stored (FIX-1), hold")
	if want := fmt.Sprintf("legion-store-check: REFUSED: %d finding(s)", len(holdsOfOldBuilds)+1); o.last() != want {
		t.Errorf("last line %q, want %q: one finding for each hold, and one for the base reads", o.last(), want)
	}
	var report struct {
		Groups []struct {
			Reviews []struct{ ID, Verdict string }
		}
	}
	if err := json.Unmarshal([]byte(o.json), &report); err != nil {
		t.Fatal(err)
	}
	var holds []string
	for _, g := range report.Groups {
		for _, review := range g.Reviews {
			if review.Verdict == string(verdictHold) {
				holds = append(holds, review.ID)
			}
		}
	}
	slices.Sort(holds)
	if !slices.Equal(holds, holdsOfOldBuilds) {
		t.Errorf("holds met:\n%s\nwant:\n%s", strings.Join(holds, "\n"), strings.Join(holdsOfOldBuilds, "\n"))
	}
}

func TestTheTimerOfAnEndedLookOrRetroIsNoFinding(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, `insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at, looks, look_open, role, closed_at)
	values ('FIX-2', 'FIX', 'FIX-2', 'acme/widgets', 102, repeat('1', 40), '2026-12-20 00:00:00+00', '2026-12-30 00:00:00+00', 1, false, 'tester', now());
insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, entry, ended_at, outcome, ended_by)
	values ('FIX-2', 1, 'FIX-2', now(), now(), now(), now(), 'legion-fix-fix-2-implementer', 0, now(), 'passed', 'report');
insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('check_look', 'FIX-2', '{"look":1,"openedAt":"2026-12-20T00:00:00Z"}', 0, now(), ''), ('retro_bound', 'FIX-2', '{"generation":1}', 0, now(), '')`)
	o := rehearse(t, store, options{}, "diff")
	requireOK(t, o)
	for _, want := range []string{"outbox deleted kind=check_look | 1 | FIX-2 | no longer needed |", "outbox deleted kind=retro_bound | 1 | FIX-2 | no longer needed |"} {
		if !strings.Contains(o.markdown, want) {
			t.Errorf("report.md does not list %q", want)
		}
	}
}

func TestWorkThatTheBootDropsWithoutAReviewIsRefused(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, `insert into pod_holds (project, issue, reason, first_at, at) values ('fix', 'FIX-1', 'unpushed_work', now(), now())`)
	o := checkStore(t, store, losing(`create function planted_boot_loss() returns trigger language plpgsql as $$
begin
  delete from outbox where kind = 'dispatch_message';
  return null;
end $$;
create trigger planted_boot_loss after update on pod_holds for each statement execute function planted_boot_loss();`))
	requireRefused(t, o, "boot", "outbox", "deleted", "kind=dispatch_message", "FIX-1", "no reviewed change")
	if !strings.HasPrefix(o.step("diff"), "step diff: ok") {
		t.Errorf("step line %q; want the migration itself to lose nothing", o.step("diff"))
	}
}
