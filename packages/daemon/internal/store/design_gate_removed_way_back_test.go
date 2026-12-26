package store

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const gateRemovedVersion = 20261225061823

const gateRemovedRelease = "the release that removes the daemon's design gate and its news"

var releaseBeforeGateReads = []struct{ what, sql string }{
	{"the issue columns of a wait on the gate and of a gate's view", `select awaiting_gate_version, coalesce(awaiting_artifact, ''),
		coalesce(awaiting_answered_document_at = awaiting_answered_at, false), coalesce(awaiting_answered_version, 0),
		coalesce(awaiting_answered_artifact, ''), coalesce(awaiting_answered_step, ''), coalesce(view_of, '') from issues`},
	{"the parked decisions with their reviews", `select kept.issue, kept.ref, kept.decision, kept.actor, kept.at, coalesce(kept.seq, 0),
		kept.artifact, coalesce(kept.version, 0), coalesce(kept.claimed_by, 0), coalesce(kept.held_by_claim, ''),
		coalesce(kept.held_by_delivery, '') from parked_decisions kept`},
	{"the deliveries' news", `select d.design_news, d.carried_news, coalesce(d.carried_ran, false), coalesce(d.news_only, false),
		d.news_mark, d.carried_mark, d.shim_record from pending_task_deliveries d`},
	{"the design gates", `select issue, step, artifact_id, latest_version, approved_version, approved_seq, approved_at, told_changes_version,
		told_changes_reason, told_changes_seq, told_changes_at, ever_opened, coalesce(basis_issue, ''), coalesce(basis_artifact_id, ''),
		coalesce(basis_version, 0), basis_approved_seq, basis_approved_at, coalesce(basis_approver, ''), nullif(basis_serves, '{}'),
		coalesce(basis_reason, ''), coalesce(basis_session, ''), basis_registered_at, coalesce(basis_pending_ask, ''),
		kept_person_version, kept_person_seq, kept_person_at, nullif(rests_on, '{}'), basis_moves,
		latest_digest_version, approval_current, coalesce(latest_digest, ''), latest_digest_seq, latest_digest_at,
		coalesce(approved_digest, ''), told_open, coalesce(basis_root_version, 0), carried, digest_owed from design_gates`},
	{"the boots that read the gates' verdicts", `select boot from design_gate_verdict_boots`},
	{"the design changes", `select artifact_id, from_version, to_version, state, decision_only, unchanged, sections, blocks, reason, read_at
		from design_changes`},
	{"the unread design histories", `select artifact_id, to_version, reason, read_at from design_history_unread`},
	{"a tree's records of the design news", `select issue, audience, agent, session, versions, opening_owed, opening_seq, opening_mark, told_at
		from design_news_told_in('LEGION-1')`},
	{"the standing credits", `select claim_token, confirmed_at, carried, mark from design_news_standing()`},
	{"the credits a delivery carries", `select issue, audience, agent, link from design_news_credits('{"items": []}'::jsonb)`},
	{"the openings a delivery carries", `select issue, audience, agent, seq from design_news_openings('{"openings": []}'::jsonb)`},
	{"the next opening mark", `select nextval('design_news_opening_marks')`},
	{"the inherited credits", `select issue, audience, agent, claim_token, confirmed_at, carried from design_news_inherited`},
	{"the kept approvals", `select step, artifact, approved_version, latest_version, claimed_by, held_by_claim, held_by_delivery
		from readmitted_approvals`},
	{"the marks of the architects' stalls", `select issue, tree, generation, arm, told_at from architect_stalled_notices`},
	{"the gates the handed-over roots carried", `select generation, gate_carried from handed_over_roots`},
	{"the gated steps' publish", `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('gated_steps_publish', 'LEGION', '{"project": "LEGION", "steps": ["spec"]}', 0, now(), '')
		on conflict (issue) where kind = 'gated_steps_publish'
		do update set payload = excluded.payload where outbox.payload is distinct from excluded.payload`},
	{"the design gates' publish", `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('design_gates_publish', 'LEGION-1', '{"issue": "LEGION-1", "gates": []}', 0, now(), '')
		on conflict (issue) where kind = 'design_gates_publish'
		do update set payload = excluded.payload where outbox.payload is distinct from excluded.payload`},
}

func releaseBeforeReadsRefused(t *testing.T, st *Store) []string {
	t.Helper()
	ctx := context.Background()
	var refused []string
	for _, read := range releaseBeforeGateReads {
		tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatalf("begin the read of %s: %v", read.what, err)
		}
		_, err = tx.Exec(ctx, read.sql)
		if rollback := tx.Rollback(ctx); rollback != nil {
			t.Fatalf("roll back the read of %s: %v", read.what, rollback)
		}
		if err != nil {
			refused = append(refused, read.what+": "+err.Error())
		}
	}
	return refused
}

func TestTheGateRemovalWayBackRestoresWhatTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, gateRemovedVersion-1)
	if refused := releaseBeforeReadsRefused(t, st); len(refused) != 0 {
		t.Fatalf("before the migration the release before's reads were refused: %q; the fixture is not that release's schema", refused)
	}
	before := databaseState(t, st)
	if applied := migrateThrough(t, st, gateRemovedVersion); applied != 1 {
		t.Fatalf("the migration up applied %d migrations, want %d alone", applied, gateRemovedVersion)
	}
	after := databaseState(t, st)
	if refused := releaseBeforeReadsRefused(t, st); len(refused) != len(releaseBeforeGateReads) {
		t.Fatalf("after the migration %d of the release before's %d reads were refused (%q), want every one: "+
			"the reads would then show nothing of what the way back restores", len(refused), len(releaseBeforeGateReads), refused)
	}

	block, err := migrations.WayBack(gateRemovedVersion)
	if err != nil {
		t.Errorf("read the way back of %s: %v", gateRemovedRelease, err)
	}
	if block != "" {
		if err := runWayBack(t, st, block); err != nil {
			t.Fatalf("run the way back of %s: %v", gateRemovedRelease, err)
		}
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) != 0 {
		t.Errorf("after the way back of %s the database holds %q it did not before the migration, and lacks %q",
			gateRemovedRelease, extra, missing)
	}
	if refused := releaseBeforeReadsRefused(t, st); len(refused) != 0 {
		t.Errorf("after the way back of %s the release before's reads were refused: %q", gateRemovedRelease, refused)
	}
	if t.Failed() {
		return
	}

	if applied := migrateThrough(t, st, gateRemovedVersion); applied != 1 {
		t.Fatalf("the migration up again applied %d migrations, want %d alone", applied, gateRemovedVersion)
	}
	if extra, missing := shapeDiff(databaseState(t, st), after); len(extra)+len(missing) != 0 {
		t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q", gateRemovedVersion, extra, missing)
	}
}

func TestTheGateRemovalLeavesOnlyRowsThisReleaseReads(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, gateRemovedVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
			awaiting_gate_version, awaiting_artifact, awaiting_since)
			values ('LEGION-1', 'LEGION-1', 'LEGION', 'waits on the gate', 'awaiting_person', 1, 'todo', 'A', 1, 3, 'doc-1', now())`,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, awaiting_ask, awaiting_since)
			values ('LEGION-2', 'LEGION-2', 'LEGION', 'waits on an ask', 'awaiting_person', 1, 'todo', 'B', 1, 'ask-1', now())`,
		`insert into parked_decisions (issue, ref, decision, actor, at, seq, artifact, version) values
			('LEGION-2', 'r-1', 'design-approved', 'user:alice', now(), 8, 'doc-2', 2),
			('LEGION-2', 'r-2', 'ask-answered', 'user:alice', now(), null, '', null)`,
		doneByChecksRow("gate_seed", "LEGION-11", `{"artifactId": "doc-1", "step": "spec", "version": 3, "generation": 1}`),
		doneByChecksRow("notice", "LEGION-12", `{"kind": "design-approved", "role": "architect"}`),
		doneByChecksRow("controller_notice", "LEGION-13", `{"kind": "parked-decision", "decision": "design-changes-requested", "root": "LEGION-2"}`),
		doneByChecksRow("supervise", "LEGION-14", `{"op": "start", "tree": "LEGION-2", "role": "architect", "generation": 1, "news": true}`),
		doneByChecksRow("supervise", "LEGION-15", `{"op": "start", "tree": "LEGION-2", "role": "architect", "generation": 1,
			"awaiting": {"Ask": "ask-1", "GateVersion": 0, "Artifact": "", "AnsweredBy": "ask", "AnsweredDetail": "", "Since": {}}}`),
		doneByChecksRow("notice", "LEGION-16", `{"kind": "catch-up", "role": "architect", "catch_up": {"generation": 1, "launch": 1,
			"carried": true, "gates": [{"step": "spec", "gated": true, "open": true}], "issues": [],
			"kept": {"step": "spec", "approved": 3, "latest": 4}}}`),
		doneByChecksRow("supervise", "LEGION-17", `{"op": "start", "tree": "LEGION-2", "role": "architect", "generation": 1, "task": "Resume.",
			"kept": {"decisions": [{"ref": "r-2", "at": "2026-12-05T00:00:00Z", "issue": "LEGION-2", "decision": "ask-answered",
				"actor": "user:alice", "seq": 8, "artifact": "doc-2", "version": 2}], "step": "spec", "approved": 3, "latest": 4}}`),
		doneByChecksRow("state_change", "LEGION-18", `{"project": "LEGION", "run": "r", "issue": "LEGION-18",
			"changes": [{"field": "designGate", "step": "spec", "old": "closed", "new": "open"}]}`),
		doneByChecksRow("state_change", "LEGION-19", `{"project": "LEGION", "run": "r", "issue": "LEGION-19",
			"changes": [{"field": "designGate", "step": "spec", "old": "closed", "new": "open"},
				{"field": "phase", "old": "planning", "new": "implementing"}]}`),
	)

	migrateThrough(t, st, gateRemovedVersion)

	for _, check := range []struct {
		what, query string
		want        []string
	}{
		{"the issues", `select key || '/' || phase || '/' || issue_state || '/' || coalesce(awaiting_ask, '') ||
			'/' || (awaiting_since is not null)::text from issues order by key`,
			[]string{"LEGION-1/admitted/admitted//false", "LEGION-2/awaiting_person//ask-1/true"}},
		{"the parked decisions", `select ref from parked_decisions order by ref`, []string{"r-2"}},
		{"the outbox rows", `select issue from outbox order by issue`, []string{"LEGION-15", "LEGION-16", "LEGION-17", "LEGION-19"}},
		{"the answered wait", `select (payload->'awaiting' = '{"Ask": "ask-1", "AnsweredBy": "ask", "AnsweredDetail": "", "Since": {}}'::jsonb)::text
			from outbox where issue = 'LEGION-15'`, []string{"true"}},
		{"the catch-up", `select (payload->'catch_up' = '{"generation": 1, "launch": 1, "issues": []}'::jsonb)::text
			from outbox where issue = 'LEGION-16'`, []string{"true"}},
		{"the kept decisions", `select (payload->'kept' = '{"decisions": [{"ref": "r-2", "at": "2026-12-05T00:00:00Z", "issue": "LEGION-2",
			"decision": "ask-answered", "actor": "user:alice"}]}'::jsonb)::text from outbox where issue = 'LEGION-17'`, []string{"true"}},
		{"the state change", `select (payload->'changes' = '[{"field": "phase", "old": "planning", "new": "implementing"}]'::jsonb)::text
			from outbox where issue = 'LEGION-19'`, []string{"true"}},
	} {
		if got := rowsAsText(t, st, check.query); !reflect.DeepEqual(got, check.want) {
			t.Errorf("%s after the migration = %q, want %q", check.what, got, check.want)
		}
	}
	if decoded, refused := decodedOutboxRows(t, st); len(refused) != 0 || decoded != 4 {
		t.Errorf("this release decoded %d outbox rows after the migration and refused %q, want the 4 it keeps decoded and none refused",
			decoded, refused)
	}
}

func TestTheGateRemovalDeletesEachDeliveryQueuedForNewsAlone(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, gateRemovedVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-1', 'LEGION-1', 'LEGION', 'news alone', 'planning', 1, 'in_progress', 'A', 1),
			('LEGION-2', 'LEGION-2', 'LEGION', 'a task', 'planning', 1, 'in_progress', 'B', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
			('legion-legion-legion-1-architect', 'LEGION', 'LEGION-1', 'LEGION-1', 'architect', 1, 'ses-1', '', 'working', 0, 0, 0, 0),
			('legion-legion-legion-2-architect', 'LEGION', 'LEGION-2', 'LEGION-2', 'architect', 1, 'ses-2', '', 'working', 0, 0, 0, 0)`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, news_only) values
			('legion-legion-legion-1-architect', 'delivery-news', 'The spec moved to version 3.', now(), true),
			('legion-legion-legion-2-architect', 'delivery-task', 'Plan the work.', now(), false)`,
	)
	migrateThrough(t, st, gateRemovedVersion)
	got := rowsAsText(t, st, `select claim_token || '/' || delivery_id from pending_task_deliveries order by 1`)
	if want := []string{"legion-legion-legion-2-architect/delivery-task"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the pending deliveries after the migration = %q, want %q: a delivery queued for news alone would be sent as the claim's task",
			got, want)
	}
}

func decodedOutboxRows(t *testing.T, st *Store) (int, []string) {
	t.Helper()
	rows, err := st.Pool().Query(t.Context(), `select id, kind, issue, payload from outbox order by id`)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	decoded := 0
	var refused []string
	for rows.Next() {
		var row record.OutboxRow
		var kind string
		var payload []byte
		if err := rows.Scan(&row.ID, &kind, &row.Issue, &payload); err != nil {
			t.Fatalf("scan an outbox row: %v", err)
		}
		row.Kind, row.Payload = record.OutboxKind(kind), json.RawMessage(payload)
		if _, err := record.DecodeOutboxPayload(row); err != nil {
			refused = append(refused, fmt.Sprintf("%s %s: %v", row.Issue, kind, err))
			continue
		}
		decoded++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return decoded, refused
}
