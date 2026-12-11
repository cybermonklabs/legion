package record

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

type outboxPlanChoice uint8

const (
	outboxProjectIndex outboxPlanChoice = iota
	outboxProjectOrIssueIndex
	outboxPrimaryIndex
)

type outboxStatementPlan struct {
	filter          string
	generic, custom outboxPlanChoice
	noBitmapGeneric bool
	noBitmapCustom  bool
}

type outboxPlanCase struct {
	name       string
	call       func(pgx.Tx) error
	statements []outboxStatementPlan
}

var holderClaimsPlan = outboxStatementPlan{
	filter: "o.project = $", generic: outboxProjectOrIssueIndex, custom: outboxProjectIndex,
	noBitmapGeneric: true,
}

func requireOutboxStatement(t *testing.T, name string, statement *pgplan.Statement, policy outboxStatementPlan, rowLimit int64) {
	t.Helper()
	if policy.filter != "" && (!strings.Contains(statement.SQL, policy.filter) || strings.Contains(strings.ToLower(statement.SQL), "split_part")) {
		t.Errorf("%s: statement must filter on %s and contain no split_part", name, policy.filter)
	}
	forms := map[pgplan.Form]bool{}
	for _, measured := range statement.Measured {
		forms[measured.Form] = true
		t.Logf("call=%s form=%s plan=%s", name, measured.Form, measured.Plan)
		single := *statement
		single.Measured = []pgplan.Measurement{measured}
		pgplan.Require(t, name, &single, "outbox", pgplan.Bound{Scans: []pgplan.Scan{
			{Index: "outbox_project_kind", Key: []string{"project"}, Rows: rowLimit},
			{Index: "outbox_issue", Key: []string{"issue"}, Rows: rowLimit},
			{Index: "outbox_state_seq_unique", Key: []string{"issue"}, Rows: rowLimit},
			{Index: "outbox_due", Range: "next_at", Rows: rowLimit},
			{Index: "outbox_pkey", Key: []string{"id"}, Rows: rowLimit},
		}})
		choice, noBitmap := policy.generic, policy.noBitmapGeneric
		if measured.Form == pgplan.Custom {
			choice, noBitmap = policy.custom, policy.noBitmapCustom
		}
		var scoped bool
		for _, scan := range pgplan.IndexScans(t, measured.Plan, "outbox") {
			switch {
			case choice != outboxPrimaryIndex && scan.Index == "outbox_project_kind" && strings.Contains(scan.IndexCond, "project"):
				scoped = true
			case choice == outboxProjectOrIssueIndex && scan.Index == "outbox_issue" && strings.Contains(scan.IndexCond, "issue"):
				scoped = true
			case choice == outboxPrimaryIndex && scan.Index == "outbox_pkey" && strings.Contains(scan.IndexCond, "id"):
				scoped = true
			}
		}
		if !scoped {
			t.Errorf("%s %s: no index permitted by its plan policy", name, measured.Form)
		}
		if noBitmap {
			for _, node := range pgplan.Nodes(t, measured.Plan) {
				if node.Relation == "outbox" && node.Type == "Bitmap Heap Scan" {
					t.Errorf("%s %s: outbox uses a bitmap heap scan", name, measured.Form)
				}
			}
		}
	}
	if len(statement.Measured) != 2 || !forms[pgplan.Generic] || !forms[pgplan.Custom] {
		t.Errorf("%s: missing generic or custom plan: %v", name, forms)
	}
}

// TestMeasureProjectOutboxStatements records the SQL actually sent by each record call. The
// fixture's cardinality can be raised to the production outbox count for the build-Job run.
func TestMeasureProjectOutboxStatements(t *testing.T) {
	t.Parallel()
	measureProjectOutboxStatements(t, false)
}

func measureProjectOutboxStatements(t *testing.T, holderOnly bool) {
	t.Helper()
	ctx := context.Background()
	n := 50000
	if value := os.Getenv("LEGION_OUTBOX_PLAN_ROWS"); value != "" {
		var err error
		n, err = strconv.Atoi(value)
		if err != nil || n < 50000 {
			t.Fatalf("LEGION_OUTBOX_PLAN_ROWS must be an integer >= 50000: %q", value)
		}
	}
	template := testpg.Clone(t, "outbox_measure_template")
	seed, err := pgxpool.New(ctx, template)
	if err != nil {
		t.Fatal(err)
	}
	_, err = seed.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select case when (i / 100) % 10 = 0 then 'notice' else 'dispatch_message' end,
		case when i % 100 = 0 then 'LEGION' else 'OTHER' || (i % 100)::text end || '-' || i,
		'{}'::jsonb, 0, case when (i / 100) % 10 = 0 then now() + interval '1 hour' else now() - interval '1 hour' end,
		'' from generate_series(1, $1::int) i`, n)
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	row, err := NewOutboxRow("LEGION", ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: []NoticeGiveUp{{ID: 1, Consumer: "fixture", Subject: "fixture"}}}, time.Now().UTC())
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	_, err = seed.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1,$2,$3,0,$4,'')`, string(row.Kind), row.Issue, string(row.Payload), row.NextAt)
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	var pauseID int64
	if err := seed.QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', now() - interval '1 hour', 'operator', 'fixture') returning id`).Scan(&pauseID); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	_, err = seed.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', 'LEGION-100', '{"op":"start","role":"implementer"}'::jsonb, 0, now() - interval '1 hour', ''),
		       ('supervise', 'OTHR-100', '{"op":"start","role":"architect"}'::jsonb, 0, now() - interval '1 hour', '')`)
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	_, err = seed.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-100', 'LEGION-100', 'LEGION', 'fixture', 'implementing', 1, 'in_progress', '000100', 0),
		       ('OTHR-100', 'OTHR-100', 'OTHR', 'fixture', 'implementing', 1, 'in_progress', '000100', 0);
		insert into slots (issue, index, admitted_at) values ('LEGION-100', 1, now()), ('OTHR-100', 2, now());
		analyze outbox; analyze slots; analyze issues; analyze claims; analyze project_pauses`)
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	var version string
	if err := seed.QueryRow(ctx, `select version()`).Scan(&version); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	t.Logf("PostgreSQL: %s; fixture source: generate_series plus one notice, two held starts, one pause, two issues and two slots; LEGION_OUTBOX_PLAN_ROWS=%d", version, n)
	for _, relation := range []string{"outbox", "issues", "slots", "claims", "project_pauses", "pod_resumes", "pending_task_deliveries", "issue_releases"} {
		var count int64
		if err := seed.QueryRow(ctx, "select count(*) from "+pgx.Identifier{relation}.Sanitize()).Scan(&count); err != nil {
			seed.Close()
			t.Fatal(err)
		}
		t.Logf("relation=%s count=%d source=fixture", relation, count)
	}
	seed.Close()
	st, err := store.Open(ctx, pgplan.Copy(t, template))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	openWrite := pgplan.WritesOn(func(tb testing.TB) *pgxpool.Pool {
		config, err := store.PoolConfig(pgplan.Copy(tb, template))
		if err != nil {
			tb.Fatal(err)
		}
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			tb.Fatal(err)
		}
		tb.Cleanup(pool.Close)
		return pool
	})
	s := NewStore()
	now := time.Now().UTC()
	project := outboxStatementPlan{filter: "project = $", generic: outboxProjectIndex, custom: outboxProjectIndex}
	dueProject := outboxStatementPlan{filter: "outbox.project = $", generic: outboxProjectIndex, custom: outboxProjectIndex}
	dueIssue := outboxStatementPlan{filter: "outbox.project = $", generic: outboxProjectOrIssueIndex, custom: outboxProjectOrIssueIndex, noBitmapGeneric: true, noBitmapCustom: true}
	holderIssue := outboxStatementPlan{filter: "o.project = $", generic: outboxProjectOrIssueIndex, custom: outboxProjectIndex, noBitmapGeneric: true}
	primary := outboxStatementPlan{generic: outboxPrimaryIndex, custom: outboxPrimaryIndex}
	holder := outboxPlanCase{"HolderClaims", func(tx pgx.Tx) error {
		claims, err := s.HolderClaims(ctx, tx, "legion", "LEGION")
		if err == nil && (len(claims) != 1 || claims[0].Issue != "LEGION-100") {
			return fmt.Errorf("holder claims = %+v, want LEGION-100 alone", claims)
		}
		return err
	}, []outboxStatementPlan{holderClaimsPlan}}
	cases := []outboxPlanCase{
		holder,
		{"HolderClaimsOfIssue", func(tx pgx.Tx) error {
			_, e := s.HolderClaimsOfIssue(ctx, tx, "legion", "LEGION", "LEGION-100")
			return e
		}, []outboxStatementPlan{holderIssue}},
		{"DueRows/project", func(tx pgx.Tx) error { _, e := s.DueRows(ctx, tx, "LEGION", "", nil, now); return e }, []outboxStatementPlan{dueProject}},
		{"DueRows/issue", func(tx pgx.Tx) error { _, e := s.DueRows(ctx, tx, "LEGION", "LEGION-100", nil, now); return e }, []outboxStatementPlan{dueIssue}},
		{"QueuedSeedSteps", func(tx pgx.Tx) error { _, e := s.QueuedSeedSteps(ctx, tx, "LEGION"); return e }, []outboxStatementPlan{project}},
		{"ControllerNoticePending", func(tx pgx.Tx) error {
			_, e := s.ControllerNoticePending(ctx, tx, "LEGION", TickNotice, "", "", "")
			return e
		}, []outboxStatementPlan{project}},
		{"ControllerNoticesPending", func(tx pgx.Tx) error {
			_, e := s.ControllerNoticesPending(ctx, tx, "LEGION", TickNotice, []string{"LEGION-100"}, "")
			return e
		}, []outboxStatementPlan{project}},
		{"OwedStarts", func(tx pgx.Tx) error { _, e := s.OwedStarts(ctx, tx, "LEGION"); return e }, []outboxStatementPlan{project}},
		{"UnfinishedLanes", func(tx pgx.Tx) error { _, e := s.UnfinishedLanes(ctx, tx, "LEGION"); return e }, []outboxStatementPlan{project}},
		{"StartsWaitingForPodSince", func(tx pgx.Tx) error { _, e := s.StartsWaitingForPodSince(ctx, tx, "LEGION"); return e }, []outboxStatementPlan{project}},
		{"HeldRows", func(tx pgx.Tx) error { _, e := s.HeldRows(ctx, tx, "LEGION", "", now); return e }, []outboxStatementPlan{dueProject}},
		{"PauseHeldRows", func(tx pgx.Tx) error { _, e := s.PauseHeldRows(ctx, tx, "LEGION", now); return e }, []outboxStatementPlan{dueProject}},
		{"MarkPauseHeldRows", func(tx pgx.Tx) error {
			rows, e := s.MarkPauseHeldRows(ctx, tx, "LEGION", pauseID, now)
			if e == nil && len(rows) == 0 {
				return fmt.Errorf("MarkPauseHeldRows marked no fixture rows")
			}
			return e
		}, []outboxStatementPlan{dueProject}},
		{"WaitingNotices", func(tx pgx.Tx) error { _, e := s.WaitingNotices(ctx, tx, "LEGION", now); return e }, []outboxStatementPlan{project}},
		{"PendingStatusWrites", func(tx pgx.Tx) error { _, e := s.PendingStatusWrites(ctx, tx, "LEGION"); return e }, []outboxStatementPlan{project}},
		{"countIntakeGiveUp", func(tx pgx.Tx) error {
			_, e := s.countIntakeGiveUp(ctx, tx, "LEGION", NoticeGiveUp{ID: 1, Consumer: "fixture", Subject: "fixture"}, now)
			return e
		}, []outboxStatementPlan{project, primary}},
	}
	if holderOnly {
		cases = []outboxPlanCase{holder}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			meter := pgplan.New(t, "outbox", openWrite)
			inTx(t, st, func(tx pgx.Tx) {
				if err := tc.call(meter.Tx(tx)); err != nil {
					t.Fatal(err)
				}
			})
			statements := meter.Statements()
			if len(statements) != len(tc.statements) {
				t.Fatalf("captured %d outbox statements, want %d", len(statements), len(tc.statements))
			}
			for i, statement := range statements {
				t.Logf("call=%s statement=%d writes=%t SQL:\n%s\nparameters=%#v", tc.name, i+1, statement.Writes, statement.SQL, statement.Args)
				requireOutboxStatement(t, tc.name, statement, tc.statements[i], int64(n)+3)
			}
		})
	}
	t.Logf("fixture total outbox rows: %d", n+3)
}
