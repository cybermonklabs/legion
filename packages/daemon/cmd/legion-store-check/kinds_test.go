package main

import (
	"fmt"
	"maps"
	"strings"
	"testing"
)

type queuedRow struct{ kind, issue, payload, held string }

const (
	uuidA = "3b9ac9ff-0000-4000-8000-000000000001"
	head  = "2222222222222222222222222222222222222222"
)

var rowsOfOldBuilds = []queuedRow{
	{"agent_message", "FIX-1", `{"role":"implementer","session":"session-1","text":"a message"}`, ""},
	{"attestation_record", "FIX-1", `{"generation":1,"task":"default","attester":"default","place":3,"step":"","entry":1,"attempt":1,"source_head":"` + head + `","read_head":"` + head + `","verdict":"pass"}`, ""},
	{"cap_prompt", "FIX-1", `{"role":"implementer","claim":"legion-fix-fix-1-implementer","body":"words"}`, ""},
	{"check_bound", "FIX-2", `{"openedAt":"2026-12-20T00:00:00Z"}`, ""},
	{"check_look", "FIX-2", `{"look":1,"openedAt":"2026-12-20T00:00:00Z"}`, "outbox.check_look"},
	{"check_wake", "FIX-2", `{"look":1,"openedAt":"2026-12-20T00:00:00Z","wakeAt":"2026-12-21T00:00:00Z","reason":"named"}`, ""},
	{"claim_release", "FIX-1", `{"session":"session-1"}`, ""},
	{"close_read", "FIX-2", `{"generation":1}`, "outbox.close_read"},
	{"close_wait_publish", "FIX-2", `{"generation":1}`, "outbox.close_wait_publish"},
	{"conflict_confirm", "FIX-1", `{"number":101,"head":"` + head + `","firstReadAt":"2026-12-20T00:00:00Z"}`, "outbox.conflict_confirm"},
	{"controller_notice", "FIX-1", `{"kind":"triage","reason":"new"}`, ""},
	{"controller_notice", "FIX-1", `{"kind":"parked-decision","decision":"design-approved","reason":"a decision"}`, "boot.outbox.notice-for-an-architect"},
	{"controller_notice", "FIX-1", `{"kind":"core-obligation-controller","reason":"a refusal","obligation":{"kind":"step","subject":"s","episode":1}}`, "boot.outbox.notice-for-an-architect"},
	{"controller_notice", "FIX-1", `{"kind":"pod-wait-held","role":"implementer","reason":"The last read of its workspace failed."}`, "boot.outbox.pod-wait-held"},
	{"controller_notice", "FIX-1", `{"kind":"closed-check-failed","reason":"a fail"}`, "outbox.closed-check-failed"},
	{"controller_notice", "FIX-1", `{"kind":"tree-stalled","reason":"a stall"}`, ""},
	{"notice", "FIX-1", `{"kind":"tree-stalled","role":"architect","reason":"a stall"}`, "outbox.tree-stalled"},
	{"controller_notice", "FIX-1", `{"kind":"provider-errors","role":"architect","reason":"errors"}`, "outbox.provider-errors-architect"},
	{"core_outage", "FIX-1", `{"project":"FIX","action":"join","item":1,"effect":1}`, "outbox.core_outage"},
	{"core_point", "FIX-1", `{"core":"workflow","project":"FIX","id":2,"due":2,"obligation":{"kind":"step","subject":"s","episode":1},"point":"alert"}`, "outbox.core_point"},
	{"design_changes", "FIX-1", `{}`, ""},
	{"design_gates_publish", "FIX-1", `{"issue":"FIX-1","gates":[],"open":true}`, ""},
	{"dispatch_message", "FIX-1", `{"body":"a message"}`, ""},
	{"dispatch_status", "FIX-1", `{"kind":"ordinary","status":"in_progress","observedStatus":"todo"}`, ""},
	{"dispatch_status", "FIX-2", `{"kind":"close","status":"done","observedStatus":"verifying"}`, ""},
	{"dispatch_status", "FIX-2", `{"kind":"reassert","status":"in_progress","observedStatus":"done","observedSeq":5}`, "outbox.status-reassert"},
	{"dispatch_status", "FIX-2", `{"kind":"next-change-todo","status":"todo","observedStatus":"done"}`, "outbox.status-next-change-todo"},
	{"forward_merge_read", "FIX-1", `{"id":"` + uuidA + `","generation":1,"task":"default","repo":"acme/widgets","number":101,"baseBranch":"main","from":"a","head":"` + head + `"}`, "outbox.forward_merge_read"},
	{"forward_merge_read", "FIX-1", `{"id":"` + uuidA + `","generation":1,"task":"default","repo":"acme/widgets","number":101,"baseBranch":"main","from":"a","head":"b"}`, "outbox.forward_merge_read"},
	{"gate_seed", "FIX-1", `{"artifactId":"a-FIX-1","step":"spec","version":1,"generation":1}`, ""},
	{"gated_steps_publish", "FIX", `{"project":"FIX","steps":["spec"]}`, ""},
	{"gateway_class", "FIX-1", `{"issue":"FIX-1"}`, ""},
	{"hook_prompt", "FIX-1", `{"hook":"h","role":"implementer","from":"testing","to":"implementing","count":1,"counts":{},"prompt":"words"}`, ""},
	{"issue_branch", "FIX-1", `{"generation":1}`, "outbox.issue_branch"},
	{"issue_bundle", "FIX-1", `{"tree":"FIX-1","generation":1,"treeGeneration":1,"role":"tester"}`, "outbox.workspace-check"},
	{"issue_bundle", "FIX-2", `{"tree":"FIX-2","generation":1,"treeGeneration":1,"launcher":true,"close":true}`, "boot.outbox.issue_bundle"},
	{"issue_release", "FIX-1", `{"tree":"FIX-1","generation":1,"treeGeneration":1}`, "outbox.issue_release"},
	{"issue_suspend", "FIX-2", `{"tree":"FIX-2","generation":1,"treeGeneration":1}`, ""},
	{"linger_close", "FIX-2", `{"generation":1}`, ""},
	{"merge_forward", "FIX-1", `{"role":"implementer","step":"ask","head":"` + head + `","base":"main","phase":"implementing","pullRequest":101}`, "boot.outbox.merge_forward"},
	{"merge_forward", "FIX-1", `{"role":"implementer","step":"ask","head":"` + head + `","base":"main","phase":"implementing","pullRequest":109}`, "boot.outbox.merge_forward"},
	{"merge_queue_read", "FIX-1", `{"number":101,"head":"` + head + `"}`, "outbox.merge_queue_read"},
	{"merge_queue_removal", "FIX-1", `{"number":101,"head":"` + head + `"}`, "outbox.merge_queue_removal"},
	{"merge_read", "FIX-2", `{"issue":"FIX-2","generation":1,"requester":"person","request":"again","progress":{}}`, "outbox.merge_read"},
	{"notice", "FIX-1", `{"kind":"child-closed","role":"architect","reason":"a child"}`, ""},
	{"notice", "FIX-1", `{"kind":"pr-merged","role":"architect","reason":"a merge"}`, ""},
	{"notice", "FIX-1", `{"kind":"checks-red","role":"architect","phase":"testing","reason":"a conflict"}`, ""},
	{"notice", "FIX-1", `{"kind":"held","role":"architect","phase":"planning","reason":"escalated","escalation":"the bucket is missing"}`, ""},
	{"controller_notice", "FIX-1", `{"kind":"held","role":"planner","phase":"planning"}`, ""},
	{"notice", "FIX-1", `{"kind":"resting-root","role":"architect","reason":"a root"}`, ""},
	{"notice", "FIX-1", `{"kind":"retro-held","role":"implementer","reason":"a hold"}`, ""},
	{"notice", "FIX-1", `{"kind":"base-merged","role":"architect","reason":"a base"}`, "outbox.base-merged"},
	{"notice", "FIX-1", `{"kind":"branch-refused","role":"architect","reason":"a refusal"}`, "outbox.branch-refused"},
	{"notice", "FIX-1", `{"kind":"task-join-failed","role":"architect","reason":"a join"}`, "outbox.task-join-failed"},
	{"notice", "FIX-1", `{"kind":"status-reasserted","role":"architect","reason":"a status"}`, ""},
	{"notice", "FIX-1", `{"kind":"design-gate-overdue","role":"architect","reason":"a gate"}`, ""},
	{"notice", "FIX-1", `{"kind":"core-obligation-owner","role":"architect","reason":"an obligation"}`, "outbox.core-obligation-owner"},
	{"notice", "FIX-1", `{"kind":"workspace-kept","role":"architect","reason":"a workspace"}`, ""},
	{"notice", "FIX-1", `{"kind":"refresh-held","role":"implementer","claim":"legion-fix-fix-1-implementer","heldSince":"2026-12-20T00:00:00Z","reason":"a turn"}`, ""},
	{"pending_basis_seed", "FIX-1", `{"step":"spec","artifactId":"a","basisArtifactId":"b","basisVersion":1,"ask":"ask-1","generation":1,"registeredAt":"2026-12-20T00:00:00Z"}`, ""},
	{"phase_ended", "FIX-1", `{"role":"implementer","from":"implementing","to":"awaiting_children","reason":"children"}`, ""},
	{"plan_record", "FIX-1", `{"id":"` + uuidA + `","generation":1,"source":"default","tasks":[]}`, ""},
	{"project_controller_publish", "FIX", `{}`, ""},
	{"pull_request_branch_read", "FIX-1", `{"generation":1,"repo":"acme/widgets","number":101,"branches":["legion/FIX-1"]}`, "outbox.pull_request_branch_read"},
	{"pull_request_link_read", "FIX-1", `{"repo":"acme/widgets","number":109}`, "outbox.pull_request_link_read"},
	{"reparent_seed", "FIX-1", `{"parent":"FIX-4","tree":"FIX-4","ran":"it runs"}`, ""},
	{"retro_bound", "FIX-2", `{"generation":1}`, "outbox.retro_bound"},
	{"role_holders_publish", "FIX-1", `{"issue":"FIX-1"}`, ""},
	{"role_message", "FIX-1", `{"role":"architect","body":"a message"}`, ""},
	{"state_admission", "FIX", `{"project":"FIX","run":"r","admission":{}}`, ""},
	{"state_boot", "FIX", `{"project":"FIX","run":"r","settings":{},"schemaVersion":1}`, ""},
	{"state_change", "FIX", `{"project":"FIX","run":"r","issue":"FIX-1","changes":[{"field":"phase","old":null,"new":"implementing"}]}`, ""},
	{"step_record", "FIX-1", `{"id":"` + uuidA + `","task":"default","step":2,"kind":"step","role":"implementer","type":"implementation","agent":"implementer","generation":1}`, ""},
	{"supervise", "FIX-1", `{"op":"start","tree":"FIX-1","role":"implementer","generation":1}`, ""},
	{"supervise", "FIX-1", `{"op":"start","tree":"FIX-1","role":"implementer","generation":1,"task":"default","minPluginContract":481}`, ""},
	{"supervise", "FIX-1", `{"op":"release","tree":"FIX-1","role":"tester","generation":1}`, "outbox.release-stop"},
	{"supervise", "FIX-1", `{"op":"start","tree":"FIX-1","role":"tester","generation":1,"wakeKind":"backstop"}`, "outbox.backstop-start"},
	{"task_attestation_read", "FIX-1", `{"generation":1,"task":"default","attempt":1}`, "outbox.task_attestation_read"},
	{"task_branch", "FIX-1", `{"generation":1,"task":"default","attempt":1}`, "outbox.task_branch"},
	{"task_branch", "FIX-1", `{"generation":1,"task":"default","attempt":1,"readAttestations":true}`, "outbox.task_branch-attests"},
	{"task_copy_remove", "FIX-1", `{"task":"t2","branch":"legion/FIX-1-t2"}`, ""},
	{"task_pull_requests_close", "FIX-1", `{"generation":1,"numbers":[7],"comment":"Merged in #6."}`, "outbox.task_pull_requests_close"},
	{"update_ask", "FIX-1", `{"role":"implementer","round":"r","text":"words"}`, ""},
	{"wait_due", "FIX-1", `{"id":"wait-1"}`, ""},
	{"worker_event", "FIX", `{"project":"FIX","run":"r","at":"2026-12-20T00:00:00Z","events":[{"kind":"tick"}]}`, ""},
	{"workspace_remove", "FIX-2", `{"linger":1}`, ""},
	{"controller_notice", "FIX-1", `{"kind":"core-obligation-alert","reason":"an obligation"}`, "outbox.core-obligation-alert"},
	{"controller_notice", "FIX-1", `{"kind":"tick","reason":"a tick","silent":["x"],"stalledMerges":["y"]}`, "outbox.tick"},
	{"dispatch_message", "FIX-1", `{"body":"` + alertText + `"}`, "outbox.obligation-message"},
	{"phase_ended", "FIX-1", `{"role":"implementer","from":"implementing","to":"awaiting_children","reason":"r","mergeForward":{"head":"h","base":"main","role":"implementer"}}`, "boot.outbox.phase_ended"},
}

var oldBuildKinds = strings.Fields(`agent_message attestation_record cap_prompt check_bound check_look check_wake claim_release close_read
	close_wait_publish conflict_confirm controller_notice core_outage core_point design_changes design_gates_publish dispatch_message
	dispatch_status forward_merge_read gate_seed gated_steps_publish gateway_class hook_prompt issue_branch issue_bundle issue_release
	issue_suspend linger_close merge_forward merge_queue_read merge_queue_removal merge_read notice pending_basis_seed phase_ended
	plan_record project_controller_publish pull_request_branch_read pull_request_link_read reparent_seed retro_bound role_holders_publish
	role_message state_admission state_boot state_change step_record supervise task_branch task_copy_remove task_pull_requests_close
	update_ask wait_due worker_event workspace_remove`)

const alertText = "Obligation step FIX-1/default/2/implementer/1 episode 1 remains open at its alert point; no agent carries it, and it joins the project's outage item if it is still open at its outage point."

var heldBesideTheQueue = []struct{ held, sql string }{
	{"processed_events.sinks-held", `insert into processed_events (source, event_id) values ('sinks-held-worker-lost', 'event-1')`},
	{"processed_events.kept-forgotten-recorded", `insert into processed_events (source, event_id) values ('kept-forgotten-recorded', 'event-2')`},
	{"branch_refusals", `insert into branch_refusals (issue, generation, row_id, branch_write, kind, reason, refused_at) values ('FIX-1', 1, 1, 'move', 'refused', 'r', now())`},
	{"issue_releases", `insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row, id)
		overriding system value values ('fix', 'FIX-5', 1, 1, 0, 'reviewer', 1, 1, 71)`},
	{"issue_release_worker_sessions", `insert into issue_release_worker_sessions (issue_release_id, claim, role, session) values (71, 'legion-fix-fix-5-reviewer', 'reviewer', 'session-7')`},
	{"pod_release_give_ups", `insert into pod_release_give_ups (id, project, issue, issue_release_id, at) overriding system value values (72, 'fix', 'FIX-5', 71, now())`},
	{"pod_resumes", `insert into pod_resumes (id, release_id, project, issue, role, kind, at, clock_at, claim)
		overriding system value values (73, 71, 'fix', 'FIX-5', 'reviewer', 'wake', now(), now(), 'legion-fix-fix-5-reviewer')`},
	{"project_pause_pod_holds", `insert into project_pause_pod_holds (id, pause_id, project, issue, held_at) overriding system value values (74, 1, 'FIX', 'FIX-5', now())`},
	{"pod_replacements.pause_hold_id", `insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, record, pause_hold_id)
		values ('fix', 'op-1', 'FIX-5', 'u-1', 'pod', 'u-2', '{"kept":"k"}', 74)`},
	{"boot.pod_replacements", `insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, record)
		values ('fix', 'op-2', 'FIX-1', 'u-3', 'pod', 'u-4', '{"at":"2026-12-20T00:00:00Z","role":"tester","head":"h","commits":["c"],"count":1}')`},
	{"pull_requests.forward_read", `update pull_requests set forward_read = '{"id":"read-1","head":"h","answer":{"from":"x"}}' where number = 101`},
	{"boot.pull_requests.merge_forward", `update pull_requests set merge_forward = jsonb_build_object('head', 'earlier', 'base', 'main', 'phase', 'implementing', 'why', 'merge-next',
		'askedAt', '2026-12-20T00:00:00Z') where number = 101`},
	{"blocker_merge_acceptances", `insert into blocker_merge_acceptances (dependent, blocker, generation, kind) values ('FIX-1', 'FIX-2', 1, 'merge')`},
	{"status_write_ids", `insert into status_write_ids (write_id, issue, outbox_row, read_seq) values (gen_random_uuid(), 'FIX-1', 1, 1)`},
	{"core_outage_origins", `insert into core_outage_origins (core, project, item, issue) values ('workflow', 'FIX', 6, 'FIX-1')`},
	{"core_obligation_tables.owed", `insert into core_obligation_tables (core, project, now, state) values
		('workflow', 'OUT', 1, '{"Table":{"Entries":[],"Highest":[],"LastEffect":3,"Outage":9,"LastOutage":9},"Issues":null}')`},
	{"pod_wake_backstops.armed", `insert into pod_wake_backstops (project, issue, role, due_at, claim, fired) values ('fix', 'FIX-1', 'planner', now(), 'legion-fix-fix-1-planner', false)`},
	{"claims.suspended-by-another", `update claims set suspended_by = 'controller' where token = 'legion-fix-fix-5-reviewer'`},
	{"claims.suspended_by", ""},
}

func TestEveryKindThatTheOldBuildsQueueIsReviewedOrDecoded(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, `delete from outbox;
insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at, looks, look_open, role)
	values ('FIX-2', 'FIX', 'FIX-2', 'acme/widgets', 102, repeat('1', 40), '2026-12-20 00:00:00+00', '2026-12-30 00:00:00+00', 1, true, 'tester');
insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, entry)
	values ('FIX-2', 1, 'FIX-2', '2026-12-18 00:00:00+00', '2026-12-19 00:00:00+00', '2026-12-19 00:00:00+00', '2026-12-20 00:00:00+00', 'legion-fix-fix-2-implementer', 0)`)
	kinds, want := map[string]bool{}, map[string]int64{}
	for _, row := range rowsOfOldBuilds {
		kinds[row.kind] = true
		alter(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, $2, $3, 0, now(), '')`, row.kind, row.issue, row.payload)
		if row.held != "" {
			want[row.held]++
		}
	}
	for _, kind := range oldBuildKinds {
		if !kinds[kind] {
			t.Errorf("no row of the kind %s is seeded", kind)
		}
	}
	for _, row := range heldBesideTheQueue {
		alter(t, store, row.sql)
		want[row.held]++
	}
	m, err := loadManifest(reviewedJSON)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range m.Changes {
		if entry.Verdict == verdictHold && want[string(entry.ID)] == 0 && entry.ID != "issues.quiet-tree-told" {
			t.Errorf("no row of this store meets the hold %s", entry.ID)
		}
	}
	o := rehearse(t, store, options{}, "read")
	if strings.Contains(o.stdout, "no reviewed change explains") {
		t.Error("a kind that an old build queues is lost with no reviewed reason")
	}
	if !strings.HasPrefix(o.step("read"), "step read: ok") {
		t.Errorf("step line %q; want the new build to decode each row that stays", o.step("read"))
	}
	requireRefused(t, o, "base reads", "forward_merge_read: 2 stored (FIX-1), hold")
	requireRefused(t, o, "stops", "claim.suspended.controller: 1 in the workflow (FIX-5)")
	holds, findings := map[string]int64{}, 2
	for _, g := range o.groups(t) {
		for _, review := range g.Reviews {
			if review.Verdict == string(verdictHold) {
				holds[review.ID] += g.Rows
				findings++
			}
		}
	}
	if !maps.Equal(holds, want) {
		t.Errorf("rows held:\n%v\nwant:\n%v", holds, want)
	}
	if want := fmt.Sprintf("legion-store-check: REFUSED: %d finding(s)", findings); o.last() != want {
		t.Errorf("last line %q, want %q: one finding for each hold, one for the base reads and one for the stopped agent", o.last(), want)
	}
}

const (
	quietTreeTold   = `update issues set moved_at = now() - interval '1 hour', tree_stalled_told_at = now() - interval '1 hour' where key = 'FIX-1';`
	quietTreeNotice = `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('controller_notice', 'FIX-1', '{"kind":"tree-stalled","reason":"a stall"}', 0, now(), '');`
)

func TestTheMarkOfAQuietTreeIsClearedWithItsNoticeAndHeldWhereTheNoticeWasLost(t *testing.T) {
	t.Parallel()
	t.Run("a store that takes both migrations at once", func(t *testing.T) {
		t.Parallel()
		store := seededStore(t)
		alter(t, store, quietTreeTold+quietTreeNotice)
		o := rehearse(t, store, options{}, "read")
		requireOK(t, o)
		for _, want := range []string{"outbox deleted kind=controller_notice notice=tree-stalled", "issues changed [tree_stalled_told_at]"} {
			if !strings.Contains(o.markdown, want) {
				t.Errorf("report.md does not list %q", want)
			}
		}
	})
	t.Run("a store that lost its notice already", func(t *testing.T) {
		t.Parallel()
		store := migratedStore(t)
		alter(t, store, quietTreeTold+`delete from schema_version where version = 20261229215009`)
		requireRefused(t, rehearse(t, store, options{}, "diff"), "diff", "issues changed [tree_stalled_told_at]", "FIX-1", "hold (issues.quiet-tree-told)")
	})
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
	for _, want := range []string{"outbox deleted kind=check_look class=wait deadlines | wait deadlines | 1 | FIX-2 | no longer needed |", "outbox deleted kind=retro_bound class=wait deadlines | wait deadlines | 1 | FIX-2 | no longer needed |"} {
		if !strings.Contains(o.markdown, want) {
			t.Errorf("report.md does not list %q", want)
		}
	}
}

func TestWorkThatTheBootDropsWithoutAReviewIsRefused(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, `insert into pod_holds (project, issue, reason, first_at, at) values ('fix', 'FIX-1', 'unpushed_work', now(), now())`)
	o := rehearse(t, store, losing(`create function planted_boot_loss() returns trigger language plpgsql as $$
begin
  delete from outbox where kind = 'dispatch_message';
  return null;
end $$;
create trigger planted_boot_loss after update on pod_holds for each statement execute function planted_boot_loss();`), "boot")
	requireRefused(t, o, "boot", "outbox", "deleted", "kind=dispatch_message", "FIX-1", "no reviewed change")
	if !strings.HasPrefix(o.step("diff"), "step diff: ok") {
		t.Errorf("step line %q; want the migration itself to lose nothing", o.step("diff"))
	}
}
