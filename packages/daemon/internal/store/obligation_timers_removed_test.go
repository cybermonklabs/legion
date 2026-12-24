package store

import (
	"reflect"
	"testing"
)

const obligationTimersRemovedVersion = 20261224144359

func TestTheTimersRemovedMigrationKeepsEachObligationAndEndsTheOpenOutage(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, obligationTimersRemovedVersion-1)
	execAll(t, st, `insert into core_obligation_tables (core, project, now, state) values
		('workflow', 'LEGION', 7, '{"Table": {"Entries": [
			{"ID": {"Kind": "step", "Subject": "LEGION-208/default/2/implementer/1", "Episode": 4}, "Owner": "legion-legion-legion-208-architect",
				"Created": 5, "WorkPoint": 10, "AlertPoint": 20, "OutagePoint": 30, "Deadline": 40, "WorkDue": true, "OwnerTold": true,
				"Alerted": true, "Outage": 2}],
			"Highest": [{"Kind": "step", "Subject": "LEGION-208/default/2/implementer/1", "Episode": 4}],
			"Outage": 2, "LastOutage": 2, "LastEffect": 9}, "Issues": null}'),
		('workflow', 'OTHER', 3, '{"Table": {"Entries": null, "Highest": null, "Outage": 0, "LastOutage": 1, "LastEffect": 3}, "Issues": null}'),
		('workflow', 'THIRD', 2, '{"Table": {"Entries": [], "LastEffect": 2}, "Issues": null}')`,
		`insert into core_outage_origins (core, project, item, issue) values ('workflow', 'LEGION', 2, 'LEGION-208'), ('workflow', 'LEGION', 1, 'LEGION-207')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('core_point', 'LEGION-208', '{"core": "workflow", "project": "LEGION", "id": 1, "due": 10, "obligation": {"kind": "step", "subject": "s", "episode": 4}, "point": "work"}', 0, now(), ''),
		('core_point', 'LEGION-208', '{"core": "workflow", "project": "LEGION", "id": 2, "due": 20, "obligation": {"kind": "step", "subject": "s", "episode": 4}, "point": "alert"}', 0, now(), ''),
		('core_point', 'LEGION-208', '{"core": "workflow", "project": "LEGION", "id": 3, "due": 30, "obligation": {"kind": "step", "subject": "s", "episode": 4}, "point": "outage"}', 0, now(), ''),
		('notice', 'LEGION-208', '{"kind": "core-obligation-owner", "claim": "legion-legion-legion-208-architect", "obligation": {"kind": "step", "subject": "s", "episode": 4}}', 0, now(), ''),
		('controller_notice', 'LEGION-208', '{"kind": "core-obligation-alert", "reason": "open", "obligation": {"kind": "step", "subject": "s", "episode": 4}}', 0, now(), ''),
		('controller_notice', 'LEGION-208', '{"kind": "core-obligation-controller", "obligation": {"kind": "step", "subject": "s", "episode": 4}}', 0, now(), ''),
		('core_outage', 'LEGION-208', '{"project": "LEGION", "action": "join", "item": 2, "effect": 8, "obligation": {"kind": "step", "subject": "s", "episode": 4}}', 0, now(), ''),
		('notice', 'LEGION-208', '{"kind": "phase-finished"}', 0, now(), ''),
		('dispatch_message', 'LEGION-208', '{"body": "Obligation step s episode 4 remains open at its alert point; no agent carries it, and it joins the project''s outage item if it is still open at its outage point. Its start failed: refused."}', 0, now(), ''),
		('dispatch_message', 'LEGION-208', '{"body": "A message of the architect."}', 0, now(), '')`)
	applyVersion(t, st, obligationTimersRemovedVersion)

	if got, want := rowsAsText(t, st, `select project || ' ' || now || ' ' || state::text from core_obligation_tables where core = 'workflow' order by project`), []string{
		`LEGION 7 {"Table": {"Entries": [{"ID": {"Kind": "step", "Episode": 4, "Subject": "LEGION-208/default/2/implementer/1"}, "Owner": "legion-legion-legion-208-architect", "Created": 5}], "Highest": [{"Kind": "step", "Episode": 4, "Subject": "LEGION-208/default/2/implementer/1"}], "LastEffect": 10}, "Issues": null}`,
		`OTHER 3 {"Table": {"Entries": null, "Highest": null, "LastEffect": 3}, "Issues": null}`,
		`THIRD 2 {"Table": {"Entries": [], "LastEffect": 2}, "Issues": null}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the obligation tables after the migration = %q, want %q: each entry's identity, owner and creation time kept, the timers' keys gone, and the outage's end counted as the table's next effect", got, want)
	}
	if got, want := rowsAsText(t, st, `select kind || ' ' || issue || ' ' || payload::text from outbox order by id`), []string{
		`controller_notice LEGION-208 {"kind": "core-obligation-controller", "obligation": {"kind": "step", "episode": 4, "subject": "s"}}`,
		`notice LEGION-208 {"kind": "phase-finished"}`,
		`dispatch_message LEGION-208 {"body": "A message of the architect."}`,
		`core_outage LEGION-208 {"item": 2, "action": "end", "effect": 10, "project": "LEGION"}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the migration = %q, want %q: the points, owner notices, alerts and outage joins gone, every other row kept, and the open outage's end queued on the issue that opened it", got, want)
	}
	if got := rowsAsText(t, st, `select coalesce(to_regclass('core_outage_origins')::text, 'dropped')`); !reflect.DeepEqual(got, []string{"dropped"}) {
		t.Fatalf("core_outage_origins after the migration = %q, want it dropped", got)
	}

	execAll(t, st, `update core_obligation_tables set state = jsonb_set(state, '{Table,Entries,0,Until}', '0') where project = 'LEGION'`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('core_point', 'LEGION-208', '{"core": "workflow", "project": "LEGION", "id": 11, "due": 50, "obligation": {"kind": "wait", "subject": "w", "episode": 4}, "point": "until"}', 0, now(), '')`)
	if err := runWayBack(t, st, wayBackOf(t, obligationTimersRemovedVersion, "the obligation timers' removal")); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	if got := rowsAsText(t, st, `select count(*) from outbox where kind = 'core_point'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the declared wait's points after the way back = %q, want none", got)
	}
	if got := rowsAsText(t, st, `select count(*) from core_obligation_tables t, jsonb_array_elements(case when jsonb_typeof(t.state->'Table'->'Entries') = 'array'
		then t.state->'Table'->'Entries' else '[]'::jsonb end) e where e ? 'Until'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the entries that keep their Until key after the way back = %q, want none", got)
	}
	if got := rowsAsText(t, st, `select count(*) from core_outage_origins`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("core_outage_origins after the way back = %q rows, want the table back and empty", got)
	}
	applyVersion(t, st, obligationTimersRemovedVersion)
}

func TestTheTimersRemovedMigrationLeavesNoOutageJoinAndEndsOnlyAnItemAJoinLeft(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, obligationTimersRemovedVersion-1)
	execAll(t, st, `insert into core_obligation_tables (core, project, now, state) values
		('workflow', 'OPENED', 9, '{"Table": {"Entries": [
			{"ID": {"Kind": "step", "Subject": "OPENED-1/default/1/tester/1", "Episode": 1}, "Owner": "o", "Created": 1, "Outage": 3},
			{"ID": {"Kind": "step", "Subject": "OPENED-2/default/1/tester/1", "Episode": 2}, "Owner": "o", "Created": 2, "Outage": 3}],
			"Highest": null, "Outage": 3, "LastOutage": 3, "LastEffect": 20}, "Issues": null}'),
		('workflow', 'UNOPENED', 9, '{"Table": {"Entries": [
			{"ID": {"Kind": "step", "Subject": "UNOPENED-1/default/1/tester/1", "Episode": 1}, "Owner": "o", "Created": 1, "Outage": 1}],
			"Highest": null, "Outage": 1, "LastOutage": 1, "LastEffect": 5}, "Issues": null}'),
		('workflow', 'ENDED', 9, '{"Table": {"Entries": [], "Highest": null, "LastOutage": 5, "LastEffect": 30}, "Issues": null}')`,
		`insert into core_outage_origins (core, project, item, issue) values ('workflow', 'OPENED', 3, 'OPENED-1'), ('workflow', 'UNOPENED', 1, 'UNOPENED-1')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('core_outage', 'OPENED-2', '{"project": "OPENED", "action": "join", "item": 3, "effect": 19, "obligation": {"kind": "step", "subject": "OPENED-2/default/1/tester/1", "episode": 2}}', 0, now(), ''),
		('core_outage', 'UNOPENED-1', '{"project": "UNOPENED", "action": "join", "item": 1, "effect": 5, "obligation": {"kind": "step", "subject": "UNOPENED-1/default/1/tester/1", "episode": 1}}', 0, now(), ''),
		('core_outage', 'ENDED-4', '{"project": "ENDED", "action": "join", "item": 4, "effect": 25, "obligation": {"kind": "step", "subject": "ENDED-4/default/1/tester/1", "episode": 1}}', 0, now(), ''),
		('core_outage', 'ENDED-4', '{"project": "ENDED", "action": "end", "item": 4, "effect": 26}', 0, now(), ''),
		('core_outage', 'ENDED-5', '{"project": "ENDED", "action": "end", "item": 5, "effect": 30}', 0, now(), '')`)
	applyVersion(t, st, obligationTimersRemovedVersion)

	if got := rowsAsText(t, st, `select count(*) from outbox where kind = 'core_outage' and payload->>'action' = 'join'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Errorf("the queued outage joins after the migration = %q, want none", got)
	}
	if got, want := rowsAsText(t, st, `select issue || ' ' || payload::text from outbox where kind = 'core_outage' and payload->>'action' = 'end' order by id`), []string{
		`ENDED-5 {"item": 5, "action": "end", "effect": 30, "project": "ENDED"}`,
		`OPENED-1 {"item": 3, "action": "end", "effect": 21, "project": "OPENED"}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the queued outage ends after the migration = %q, want %q: an end kept or queued for an item one of whose joins left the outbox, and none for an item whose every join was still queued", got, want)
	}
}
