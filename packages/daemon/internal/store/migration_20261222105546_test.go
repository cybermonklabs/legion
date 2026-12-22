package store

import (
	"strings"
	"testing"
)

func TestTheParkedResumeWayBackKeepsDecisionsWithoutRestartingThem(t *testing.T) {
	t.Parallel()
	const version = 20261222105546
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	if tableExists(t, st, "parked_resumes") {
		t.Fatal("parked_resumes exists before its migration")
	}
	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("applied %d migrations, want the parked-resume migration alone", applied)
	}
	ctx := t.Context()
	_, err := st.Pool().Exec(ctx, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token) values
		(101, 'dispatch_status', 'LEGION-1', '{"kind":"parked-resume","status":"todo","observedStatus":"backlog","observedSeq":4,"resumeGate":"spec-1"}', 0, now(), '', ''),
		(102, 'person_ask', 'LEGION-2', '{"question":"Resume?","options":["Resume","Keep it parked"],"episode":"parked-resume:LEGION-2:1:4:decision"}', 0, now(), '', ''),
		(103, 'dispatch_status', 'OTHER-1', '{"kind":"parked-resume","status":"todo","observedStatus":"backlog","observedSeq":4}', 0, now(), '', ''),
		(104, 'person_ask', 'LEGION-1', '{"question":"Acknowledge the fault?","episode":"late-check:root"}', 0, now(), '', ''),
		(105, 'notice', 'LEGION-1', '{"kind":"carried-gate-opened","actor":"user:alice","artifact":"spec-1","review":{"seq":5}}', 0, now(), '', '')`)
	if err != nil {
		t.Fatal(err)
	}
	countSafe := func() int {
		t.Helper()
		var count int
		if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where id in (101, 102)
			and kind = 'dispatch_message' and payload = jsonb_build_object('body', payload->>'body')
			and payload->>'body' like '%' || issue || '%todo%'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if before := countSafe(); before != 0 {
		t.Fatalf("without the way back %d rows already carry manual instructions, want none", before)
	}
	block := strings.ReplaceAll(wayBackOf(t, version, "parked resumes"), "<PROJECT>", "LEGION")
	for range 2 {
		if _, err := st.Pool().Exec(ctx, block); err != nil {
			t.Fatal(err)
		}
		if after := countSafe(); after != 2 {
			t.Fatalf("the way back left %d of two rows as readable manual instructions", after)
		}
	}
	var unchanged int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where
		(id = 103 and kind = 'dispatch_status' and payload->>'kind' = 'parked-resume') or
		(id = 104 and kind = 'person_ask' and payload->>'episode' = 'late-check:root')`).Scan(&unchanged); err != nil {
		t.Fatal(err)
	}
	if unchanged != 2 || !tableExists(t, st, "parked_resumes") {
		t.Fatalf("unchanged rows = %d; want two, with the parked resume table preserved", unchanged)
	}
	var legacyNotice bool
	if err := st.Pool().QueryRow(ctx, `select kind = 'notice' and payload->>'kind' = 'carried-gate-opened'
		and not (payload ?| array['review', 'artifact']) from outbox where id = 105`).Scan(&legacyNotice); err != nil || !legacyNotice {
		t.Fatalf("legacy carried notice decodes without the new evidence: %v, %v", legacyNotice, err)
	}
	if applied := migrateThrough(t, st, version); applied != 0 {
		t.Fatalf("roll forward applied %d migrations, want to reuse the existing table", applied)
	}
}
