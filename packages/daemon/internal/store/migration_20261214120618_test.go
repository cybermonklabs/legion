package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const approvalTransitionVersion = 20261214120618

const approvalTransitionRelease = "the release that makes approval one transition before implementation"

// 20261214120618 turns the design gate into the record of each design document's approval. On a
// database of the release before, LEGION-900 waits at awaiting_person on version 3 of its spec, which
// a person approved at version 2, and also holds a `decisions` row; LEGION-901 waits on a person's
// ask, holds a spec row a hand-over carried and a criteria row nobody approved, and keeps an older
// approval (readmitted_approvals). LEGION-902's and LEGION-903's specs stand open on LEGION-900's
// basis at the version each registered, 5, which no person approved: a person approved version 2
// of LEGION-902's own spec (kept_person_*), and nobody approved LEGION-903's. LEGION-904's spec
// waits on LEGION-900's open request, closed at its person's approval of version 1. LEGION-905's
// spec carries the basis columns an earlier release left beside a person's own approval of version
// 4, with its mark, which ended that basis. The queue holds a seed of each gate kind, a
// design-gates publish, a resting-root notice, and a catch-up whose tree states its `gates`.
//
// After the migration design_approvals holds LEGION-900's spec at approved version 2,
// LEGION-901's criteria with no approval, LEGION-902's spec at the person's version 2,
// LEGION-903's with no approval, LEGION-904's at version 1 and LEGION-905's at version 4, and
// nothing else; the gate's other tables are gone. LEGION-900 stands at admitted with no wait, and
// LEGION-901 still waits on its ask. The seeds, the publish and the notice are deleted, and the
// catch-up keeps its tree without `gates` and decodes in this release.
//
// The way back, the last paragraph of the migration's header, leaves the schema as the release
// before had it, takes the approval seed, the approval-unread notice and a catch-up's `approvals`
// off the queue, and leaves design_gates empty; the roll forward applies the file again to the
// same schema.
func TestTheApprovalTransitionConvertsTheGateAndRollsBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, approvalTransitionVersion-1)
	before := schemaShape(t, st)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
			awaiting_gate_version, awaiting_artifact, awaiting_since_seq, awaiting_since)
			values ('LEGION-900', 'LEGION-900', 'LEGION', 'gated root', 'awaiting_person', 1, 'in_progress', 'A', 1,
			3, 'doc-900', 12, '2026-12-13T10:00:00Z')`,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
			awaiting_ask, awaiting_since_seq, awaiting_since)
			values ('LEGION-901', 'LEGION-901', 'LEGION', 'asking root', 'awaiting_person', 2, 'in_progress', 'B', 1,
			'ask-901', 13, '2026-12-13T11:00:00Z')`,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-902', 'LEGION-902', 'LEGION', 'root open on a basis', 'admitted', 1, 'in_progress', 'C', 1),
			('LEGION-903', 'LEGION-903', 'LEGION', 'root open on a basis, unapproved', 'admitted', 1, 'in_progress', 'D', 1),
			('LEGION-904', 'LEGION-904', 'LEGION', 'root pending on a basis', 'admitted', 1, 'in_progress', 'E', 1),
			('LEGION-905', 'LEGION-905', 'LEGION', 'root past a basis', 'admitted', 1, 'in_progress', 'F', 1)`,
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, approved_seq, approved_at,
			basis_issue, basis_artifact_id, basis_version, basis_approved_seq, basis_approved_at, basis_approver, basis_pending_ask,
			kept_person_version, kept_person_seq, kept_person_at) values
			('LEGION-902', 'spec', 'doc-902', 5, 5, null, null, 'LEGION-900', 'doc-900', 2, 7, '2026-12-12T09:00:00Z', 'user:alice', null,
				2, 21, '2026-12-11T09:00:00Z'),
			('LEGION-903', 'spec', 'doc-903', 5, 5, null, null, 'LEGION-900', 'doc-900', 2, 7, '2026-12-12T09:00:00Z', 'user:alice', null,
				null, null, null),
			('LEGION-904', 'spec', 'doc-904', 2, 1, 31, '2026-12-10T09:00:00Z', 'LEGION-900', 'doc-900', 3, null, null, null, 'ask-900',
				null, null, null),
			('LEGION-905', 'spec', 'doc-905', 4, 4, 41, '2026-12-13T09:00:00Z', 'LEGION-900', 'doc-900', 2, 7, '2026-12-12T09:00:00Z', 'user:alice', null,
				2, 22, '2026-12-11T09:00:00Z')`,
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, approved_seq, approved_at) values
			('LEGION-900', 'spec', 'doc-900', 3, 2, 7, '2026-12-12T09:00:00Z'),
			('LEGION-900', 'decisions', 'doc-900-decisions', 1, 1, 8, '2026-12-12T09:30:00Z')`,
		`insert into design_gates (issue, step, artifact_id, latest_version, carried) values
			('LEGION-901', 'spec', 'doc-parent-spec', 4, true),
			('LEGION-901', 'criteria', 'doc-901-criteria', 1, false)`,
		`insert into readmitted_approvals (issue, approved_version, latest_version) values ('LEGION-901', 2, 3)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('gate_seed', 'LEGION-900', '{"step": "spec"}', 0, now(), ''),
			('pending_basis_seed', 'LEGION-900', '{}', 0, now(), ''),
			('reparent_seed', 'LEGION-901', '{}', 0, now(), ''),
			('design_gates_publish', 'LEGION-900', '{}', 0, now(), ''),
			('notice', 'LEGION-901', '{"kind": "resting-root", "role": "architect", "reason": "LEGION-901 rests on LEGION-900"}', 0, now(), '')`,
	)
	var catchUp int64
	if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('notice', 'LEGION-900', $1, 0, now(), '') returning id`,
		`{"kind": "catch-up", "role": "architect", "reason": "the tree of LEGION-900", "catch_up": {"generation": 1, "launch": 1,
			"gates": [{"step": "spec", "gated": true, "artifact": "doc-900", "version": 3, "approved": 2}],
			"issues": [{"key": "LEGION-900", "title": "gated root", "phase": "awaiting_person", "status": "in_progress"}]}}`).Scan(&catchUp); err != nil {
		t.Fatalf("queue the catch-up the release before wrote: %v", err)
	}
	const gateRows = `select count(*)::text from design_gates`
	if got := rowsAsText(t, st, gateRows); !slices.Equal(got, []string{"8"}) {
		t.Fatalf("the gate rows before the upgrade = %q, want the eight seeded", got)
	}

	if applied := migrateThrough(t, st, approvalTransitionVersion); applied != 1 {
		t.Fatalf("the upgrade applied %d migrations, want this one", applied)
	}
	upgraded := schemaShape(t, st)
	if slices.Equal(upgraded, before) {
		t.Fatal("the schema after the upgrade reads as the schema before it: the shape cannot tell the two releases apart")
	}
	for _, check := range []struct {
		what, query string
		want        []string
	}{
		{"the approvals", `select issue || ' ' || step || ' ' || artifact_id || ' ' || coalesce(approved_version::text, '-') || ' '
			|| coalesce(approved_seq::text, '-') from design_approvals order by 1`,
			[]string{"LEGION-900 spec doc-900 2 7", "LEGION-901 criteria doc-901-criteria - -", "LEGION-902 spec doc-902 2 21",
				"LEGION-903 spec doc-903 - -", "LEGION-904 spec doc-904 1 31", "LEGION-905 spec doc-905 4 41"}},
		{"the gate's tables", `select relname::text from pg_class where relnamespace = current_schema()::regnamespace
			and relname in ('design_gates', 'readmitted_approvals', 'design_gate_verdict_boots') order by 1`, nil},
		{"the waits", `select key || ' ' || phase || ' ' || coalesce(awaiting_ask, '-') || ' ' || coalesce(awaiting_since_seq::text, '-')
			from issues order by key`, []string{"LEGION-900 admitted - -", "LEGION-901 awaiting_person ask-901 13",
			"LEGION-902 admitted - -", "LEGION-903 admitted - -", "LEGION-904 admitted - -", "LEGION-905 admitted - -"}},
		{"the queue", `select kind || ' ' || coalesce(payload->>'kind', '') || ' ' || coalesce((payload -> 'catch_up') ? 'gates', false)::text
			|| ' ' || coalesce(payload #>> '{catch_up,issues,0,key}', '-') from outbox order by id`,
			[]string{"notice catch-up false LEGION-900"}},
	} {
		if got := rowsAsText(t, st, check.query); !slices.Equal(got, check.want) {
			t.Fatalf("%s after the upgrade = %q, want %q", check.what, got, check.want)
		}
	}
	var payload []byte
	if err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, catchUp).Scan(&payload); err != nil {
		t.Fatalf("read the catch-up: %v", err)
	}
	if _, err := record.DecodeOutboxPayload(record.OutboxRow{ID: catchUp, Kind: record.OutboxKindNotice, Payload: payload}); err != nil {
		t.Fatalf("decode the converted catch-up: %v", err)
	}

	execAll(t, st,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('approval_seed', 'LEGION-900', '{"generation": 1, "deadline": "2026-12-14T08:00:00Z"}', 0, now(), ''),
			('notice', 'LEGION-900', '{"kind": "approval-unread", "role": "architect", "reason": "Dispatch did not answer"}', 0, now(), '')`)
	if _, err := st.Pool().Exec(ctx, `update outbox set payload = jsonb_set(payload, '{catch_up,approvals}',
		'[{"step": "spec", "artifact": "doc-900", "approved": 2}]') where id = $1`, catchUp); err != nil {
		t.Fatalf("give the catch-up its approvals: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, wayBackOf(t, approvalTransitionVersion, approvalTransitionRelease), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if got := schemaShape(t, st); !slices.Equal(got, before) {
		extra, missing := shapeDiff(got, before)
		t.Fatalf("the way back left a schema the release before does not read: extra %q; missing %q", extra, missing)
	}
	for _, check := range []struct {
		what, query string
		want        []string
	}{
		{"the gates", `select issue from design_gates`, nil},
		{"the queue", `select kind || ' ' || coalesce(payload->>'kind', '') || ' ' || coalesce((payload -> 'catch_up') ? 'approvals', false)::text
			from outbox order by id`, []string{"notice catch-up false"}},
		{"the waits", `select key || ' ' || phase || ' ' || coalesce(awaiting_ask, '-') from issues order by key`,
			[]string{"LEGION-900 admitted -", "LEGION-901 awaiting_person ask-901", "LEGION-902 admitted -", "LEGION-903 admitted -",
				"LEGION-904 admitted -", "LEGION-905 admitted -"}},
	} {
		if got := rowsAsText(t, st, check.query); !slices.Equal(got, check.want) {
			t.Fatalf("%s after the way back = %q, want %q", check.what, got, check.want)
		}
	}

	if applied := migrateThrough(t, st, approvalTransitionVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want this one again", applied)
	}
	if got := schemaShape(t, st); !slices.Equal(got, upgraded) {
		extra, missing := shapeDiff(got, upgraded)
		t.Fatalf("the roll forward left a schema other than the upgrade's: extra %q; missing %q", extra, missing)
	}
}
