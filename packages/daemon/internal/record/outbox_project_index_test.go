package record

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

func TestOutboxProjectReadsUseTheProjectIndex(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	_, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select case when (i / 5) % 10 = 0 then 'notice' else 'dispatch_message' end,
		(array['LEGION','OTHR','THIRD','FOURTH','FIFTH'])[1 + i % 5] || '-' || i,
		'{}'::jsonb, 0, case when (i / 5) % 10 = 0 then now() + interval '1 hour' else now() - interval '1 hour' end,
		'' from generate_series(1, 50000) i;
		analyze outbox`)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore()
	for _, tc := range []struct {
		name string
		call func(pgx.Tx) error
	}{
		{"unfinished", func(tx pgx.Tx) error { _, err := s.UnfinishedLanes(ctx, tx, "LEGION"); return err }},
		{"due-project", func(tx pgx.Tx) error { _, err := s.DueRows(ctx, tx, "LEGION", "", nil, time.Now()); return err }},
		{"due-issue", func(tx pgx.Tx) error { _, err := s.DueRows(ctx, tx, "LEGION", "LEGION-5", nil, time.Now()); return err }},
		{"queued-seeds", func(tx pgx.Tx) error { _, err := s.QueuedSeedSteps(ctx, tx, "LEGION"); return err }},
		{"controller-notice", func(tx pgx.Tx) error {
			_, err := s.ControllerNoticePending(ctx, tx, "LEGION", TickNotice, "", "", "")
			return err
		}},
		{"controller-notices", func(tx pgx.Tx) error {
			_, err := s.ControllerNoticesPending(ctx, tx, "LEGION", TickNotice, []string{"LEGION-5"}, "")
			return err
		}},
		{"owed-starts", func(tx pgx.Tx) error { _, err := s.OwedStarts(ctx, tx, "LEGION"); return err }},
		{"pod-waits", func(tx pgx.Tx) error { _, err := s.StartsWaitingForPodSince(ctx, tx, "LEGION"); return err }},
		{"held", func(tx pgx.Tx) error { _, err := s.HeldRows(ctx, tx, "LEGION", "", time.Now()); return err }},
		{"pause-held", func(tx pgx.Tx) error { _, err := s.PauseHeldRows(ctx, tx, "LEGION", time.Now()); return err }},
		{"waiting-notices", func(tx pgx.Tx) error { _, err := s.WaitingNotices(ctx, tx, "LEGION", time.Now()); return err }},
		{"status-writes", func(tx pgx.Tx) error { _, err := s.PendingStatusWrites(ctx, tx, "LEGION"); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meter := pgplan.New(t, "outbox")
			inTx(t, st, func(tx pgx.Tx) {
				if err := tc.call(meter.Tx(tx)); err != nil {
					t.Fatal(err)
				}
			})
			statements := meter.Statements()
			if len(statements) != 1 {
				t.Fatalf("got %d statements, want one", len(statements))
			}
			if len(statements[0].Measured) != 2 {
				t.Fatalf("got %d plan forms, want generic and custom", len(statements[0].Measured))
			}
			for _, plan := range statements[0].Measured {
				var scoped bool
				for _, scan := range pgplan.IndexScans(t, plan.Plan, "outbox") {
					if scan.Index == "outbox_project_kind" || ((tc.name == "due-issue" || tc.name == "controller-notices") && scan.Index == "outbox_issue") {
						scoped = true
					}
				}
				if !scoped {
					t.Errorf("%s: no project or issue index scan\n%s", plan.Form, pgplan.Outline(t, plan.Plan))
				}
			}
			pgplan.Require(t, tc.name, statements[0], "outbox", pgplan.Bound{Scans: []pgplan.Scan{
				{Index: "outbox_project_kind", Key: []string{"project"}, Rows: 1000000},
				{Index: "outbox_issue", Key: []string{"issue"}, Rows: 1000000},
				{Index: "outbox_state_seq_unique", Key: []string{"issue"}, Rows: 1000000},
				{Index: "outbox_due", Rows: 1000000},
			}})
		})
	}
}

func TestABareProjectRowStaysInItsProjectsScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	s := NewStore()
	now := time.Now().UTC()
	inTx(t, st, func(tx pgx.Tx) {
		must(t, s.EnqueueGatedSteps(ctx, tx, GatedStepsPublish{Project: "LEGION", Steps: []DesignStep{DesignStepSpec}}, now))
		row, err := NewOutboxRow("LEGION", StateChange{Project: "LEGION", Run: stateRun, Issue: "LEGION-1", Changes: []StateFieldChange{
			{Field: StateFieldPhase, Old: []byte(`null`), New: []byte(`"planning"`)},
		}}, now)
		must(t, err)
		must(t, s.Enqueue(ctx, tx, row))
	})
	for _, project := range []string{"LEGION", "OTHR"} {
		inTx(t, st, func(tx pgx.Tx) {
			rows, err := s.DueRows(ctx, tx, project, "", nil, now.Add(time.Second))
			must(t, err)
			if project == "LEGION" {
				if len(rows) != 2 || rows[0].Issue != "LEGION" || rows[1].Issue != "LEGION" {
					t.Fatalf("%s rows = %+v, want both bare-project rows", project, rows)
				}
			} else if len(rows) != 0 {
				t.Fatalf("%s rows = %+v, want no rows from LEGION", project, rows)
			}
		})
	}
}

func TestHolderClaimsReadsTheStartsOfItsOwnProjectByTheIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	_, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'one', 'implementing', 1, 'in_progress', 'a', 0),
		('OTHR-1', 'OTHR-1', 'OTHR', 'one', 'implementing', 1, 'in_progress', 'a', 0);
		insert into slots (issue, index, admitted_at) values
		('LEGION-1', 1, now()), ('OTHR-1', 2, now());
		insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'supervise', (array['LEGION','OTHR','THIRD','FOURTH','FIFTH'])[1 + i % 5] || '-' || i,
			'{"op":"start","role":"architect"}'::jsonb, 0, now(), '' from generate_series(1, 50000) i;
		insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', 'LEGION-1', '{"op":"start","role":"architect"}', 0, now(), ''),
		       ('supervise', 'OTHR-1', '{"op":"start","role":"architect"}', 0, now(), '');
		analyze outbox; analyze slots`)
	must(t, err)
	meter := pgplan.New(t, "outbox")
	inTx(t, st, func(tx pgx.Tx) {
		claims, err := NewStore().HolderClaims(ctx, meter.Tx(tx), "legion", "LEGION")
		must(t, err)
		if len(claims) != 1 || claims[0].Issue != "LEGION-1" {
			t.Fatalf("holder claims = %+v, want LEGION-1 alone", claims)
		}
	})
	statements := meter.Statements()
	if len(statements) != 1 {
		t.Fatalf("got %d outbox statements, want one", len(statements))
	}
	pgplan.Require(t, "holder claims", statements[0], "outbox", pgplan.Bound{Scans: []pgplan.Scan{
		{Index: "outbox_project_kind", Key: []string{"project"}, Rows: 1000000},
		{Index: "outbox_issue", Key: []string{"issue"}, Rows: 1000000},
	}})
}

func TestHolderClaimsIssueIndexReadsStayFlatAsProjectGrows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	_, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'fixture', 'implementing', 1, 'in_progress', 'a', 0);
		insert into slots (issue, index, admitted_at) values ('LEGION-1', 1, now());
		insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', 'LEGION-1', '{"op":"start","role":"architect"}', 0, now(), '')`)
	must(t, err)
	var reads []int64
	for _, count := range []int{5000, 50000} {
		from := 1
		if count == 50000 {
			from = 5000
		}
		_, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select 'supervise', 'LEGION-' || (i + 1), '{"op":"start","role":"architect"}'::jsonb, 0, now(), ''
			from generate_series($1::int, $2::int) i`, from, count-1)
		must(t, err)
		var actual int
		must(t, st.Pool().QueryRow(ctx, `select count(*) from outbox where project = 'LEGION'`).Scan(&actual))
		if actual != count {
			t.Fatalf("project outbox rows = %d, want %d", actual, count)
		}
		_, err = st.Pool().Exec(ctx, `analyze outbox; analyze slots`)
		must(t, err)
		meter := pgplan.New(t, "outbox")
		inTx(t, st, func(tx pgx.Tx) {
			claims, err := NewStore().HolderClaims(ctx, meter.Tx(tx), "legion", "LEGION")
			must(t, err)
			if len(claims) != 1 || claims[0].Issue != "LEGION-1" {
				t.Fatalf("holder claims = %+v, want LEGION-1 alone", claims)
			}
		})
		statements := meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("captured %d statements, want one", len(statements))
		}
		found := false
		for _, measured := range statements[0].Measured {
			if measured.Form != pgplan.Generic {
				continue
			}
			found = true
			var issueIndex bool
			for _, node := range pgplan.Nodes(t, measured.Plan) {
				if node.Relation != "outbox" {
					continue
				}
				if node.Type == "Seq Scan" || node.Type == "Parallel Seq Scan" || node.Type == "Bitmap Heap Scan" {
					t.Errorf("generic plan scans outbox with %s", node.Type)
				}
				if (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == "outbox_issue" && strings.Contains(node.IndexCond, "issue =") {
					issueIndex = true
				}
			}
			if !issueIndex || measured.RowsRead == 0 {
				t.Fatalf("generic plan did not read the issue index: rows=%d\n%s", measured.RowsRead, pgplan.Outline(t, measured.Plan))
			}
			reads = append(reads, measured.RowsRead)
			t.Logf("project_outbox_rows=%d generic_outbox_rows_read=%d", actual, measured.RowsRead)
		}
		if !found {
			t.Fatal("generic plan missing")
		}
	}
	if len(reads) != 2 || reads[0] != reads[1] {
		t.Fatalf("generic outbox rows read at 5,000 and 50,000 rows = %v, want the same positive count", reads)
	}
}

func TestOneIssueOutboxReadsStayFlatAsProjectGrows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	s := NewStore()
	now := time.Now().UTC()
	_, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'fixture', 'implementing', 1, 'in_progress', 'a', 0);
		insert into slots (issue, index, admitted_at) values ('LEGION-1', 1, now());
		insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('dispatch_message', 'LEGION-1', '{"body":"fixture"}', 0, now() - interval '1 hour', ''),
		('supervise', 'LEGION-1', '{"op":"start","role":"architect"}', 0, now() - interval '1 hour', '')`)
	must(t, err)
	reads := make(map[string][]int64)
	for _, count := range []int{5000, 50000} {
		from := 1
		if count == 50000 {
			from = 4999
		}
		_, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select 'dispatch_message', 'LEGION-' || (i + 1), '{"body":"other"}'::jsonb, 0, now() - interval '1 hour', ''
			from generate_series($1::int, $2::int) i`, from, count-2)
		must(t, err)
		var actual int
		must(t, st.Pool().QueryRow(ctx, `select count(*) from outbox where project = 'LEGION'`).Scan(&actual))
		if actual != count {
			t.Fatalf("project outbox rows = %d, want %d", actual, count)
		}
		_, err = st.Pool().Exec(ctx, `analyze outbox; analyze slots`)
		must(t, err)
		for _, tc := range []struct {
			name        string
			genericOnly bool
			call        func(pgx.Tx) error
		}{
			{"DueRows/issue", false, func(tx pgx.Tx) error {
				rows, err := s.DueRows(ctx, tx, "LEGION", "LEGION-1", nil, now)
				if err == nil && len(rows) != 2 {
					return fmt.Errorf("due rows = %d, want two", len(rows))
				}
				return err
			}},
			{"HolderClaimsOfIssue", true, func(tx pgx.Tx) error {
				claims, err := s.HolderClaimsOfIssue(ctx, tx, "legion", "LEGION-1")
				if err == nil && (len(claims) != 1 || claims[0].Issue != "LEGION-1") {
					return fmt.Errorf("holder claims = %+v, want LEGION-1 alone", claims)
				}
				return err
			}},
		} {
			meter := pgplan.New(t, "outbox")
			inTx(t, st, func(tx pgx.Tx) { must(t, tc.call(meter.Tx(tx))) })
			statements := meter.Statements()
			if len(statements) != 1 {
				t.Fatalf("%s: captured %d statements, want one", tc.name, len(statements))
			}
			forms := make(map[pgplan.Form]bool)
			for _, measured := range statements[0].Measured {
				if tc.genericOnly && measured.Form != pgplan.Generic {
					continue
				}
				forms[measured.Form] = true
				var issueIndex bool
				for _, node := range pgplan.Nodes(t, measured.Plan) {
					if node.Relation != "outbox" {
						continue
					}
					if node.Type == "Seq Scan" || node.Type == "Parallel Seq Scan" || node.Type == "Bitmap Heap Scan" {
						t.Errorf("%s %s scans outbox with %s", tc.name, measured.Form, node.Type)
					}
					if (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == "outbox_issue" && strings.Contains(node.IndexCond, "issue =") {
						issueIndex = true
					}
				}
				if !issueIndex || measured.RowsRead == 0 {
					t.Fatalf("%s %s did not read the issue index: rows=%d\n%s", tc.name, measured.Form, measured.RowsRead, pgplan.Outline(t, measured.Plan))
				}
				key := tc.name + "/" + measured.Form.String()
				reads[key] = append(reads[key], measured.RowsRead)
				t.Logf("%s project_outbox_rows=%d outbox_rows_read=%d", key, actual, measured.RowsRead)
			}
			if !forms[pgplan.Generic] || (!tc.genericOnly && !forms[pgplan.Custom]) {
				t.Fatalf("%s: missing required plan forms: %v", tc.name, forms)
			}
		}
	}
	for key, values := range reads {
		if len(values) != 2 || values[0] != values[1] {
			t.Errorf("%s outbox rows read at 5,000 and 50,000 rows = %v, want the same positive count", key, values)
		}
	}
}

func TestHolderStatementUsesStoredProjectForClaimToken(t *testing.T) {
	t.Parallel()
	statement := holderClaimsStatement("o.issue = $4", "c.issue = $4", "$3")
	if !strings.Contains(statement, "o.project = $3") || strings.Contains(strings.ToLower(statement), "split_part") {
		t.Fatal("holder statement must filter on the stored project and contain no split_part")
	}
}
