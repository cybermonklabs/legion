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

// TestMeasureProjectOutboxStatements records the SQL actually sent by each record call. The
// fixture's cardinality can be raised to the production outbox count for the build-Job run.
func TestMeasureProjectOutboxStatements(t *testing.T) {
	t.Parallel()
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
		values ('supervise', 'LEGION-100', '{"op":"start","role":"implementer"}'::jsonb, 0, now() - interval '1 hour', '')`)
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	_, err = seed.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-100', 'LEGION-100', 'LEGION', 'fixture', 'implementing', 1, 'in_progress', '000100', 0);
		insert into slots (issue, index, admitted_at) values ('LEGION-100', 1, now());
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
	t.Logf("PostgreSQL: %s; fixture source: generate_series plus one notice, one held start, one pause, one issue and one slot; LEGION_OUTBOX_PLAN_ROWS=%d", version, n)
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
	cases := []struct {
		name string
		call func(pgx.Tx) error
		want int
	}{
		{"HolderClaims", func(tx pgx.Tx) error {
			switch records := any(s).(type) {
			case interface {
				HolderClaims(context.Context, pgx.Tx, string, string) ([]HolderClaim, error)
			}:
				_, err := records.HolderClaims(ctx, tx, "legion", "LEGION")
				return err
			case interface {
				HolderClaims(context.Context, pgx.Tx, string) ([]HolderClaim, error)
			}:
				_, err := records.HolderClaims(ctx, tx, "legion")
				return err
			default:
				return fmt.Errorf("HolderClaims has an unrecognized signature")
			}
		}, 1},
		{"HolderClaimsOfIssue", func(tx pgx.Tx) error { _, e := s.HolderClaimsOfIssue(ctx, tx, "legion", "LEGION-100"); return e }, 1},
		{"DueRows/project", func(tx pgx.Tx) error { _, e := s.DueRows(ctx, tx, "LEGION", "", nil, now); return e }, 1},
		{"DueRows/issue", func(tx pgx.Tx) error { _, e := s.DueRows(ctx, tx, "LEGION", "LEGION-100", nil, now); return e }, 1},
		{"QueuedSeedSteps", func(tx pgx.Tx) error { _, e := s.QueuedSeedSteps(ctx, tx, "LEGION"); return e }, 1},
		{"ControllerNoticePending", func(tx pgx.Tx) error {
			_, e := s.ControllerNoticePending(ctx, tx, "LEGION", TickNotice, "", "", "")
			return e
		}, 1},
		{"ControllerNoticesPending", func(tx pgx.Tx) error {
			_, e := s.ControllerNoticesPending(ctx, tx, "LEGION", TickNotice, []string{"LEGION-100"}, "")
			return e
		}, 1},
		{"OwedStarts", func(tx pgx.Tx) error { _, e := s.OwedStarts(ctx, tx, "LEGION"); return e }, 1},
		{"UnfinishedLanes", func(tx pgx.Tx) error { _, e := s.UnfinishedLanes(ctx, tx, "LEGION"); return e }, 1},
		{"StartsWaitingForPodSince", func(tx pgx.Tx) error { _, e := s.StartsWaitingForPodSince(ctx, tx, "LEGION"); return e }, 1},
		{"HeldRows", func(tx pgx.Tx) error { _, e := s.HeldRows(ctx, tx, "LEGION", "", now); return e }, 1},
		{"PauseHeldRows", func(tx pgx.Tx) error { _, e := s.PauseHeldRows(ctx, tx, "LEGION", now); return e }, 1},
		{"MarkPauseHeldRows", func(tx pgx.Tx) error {
			rows, e := s.MarkPauseHeldRows(ctx, tx, "LEGION", pauseID, now)
			if e == nil && len(rows) == 0 {
				return fmt.Errorf("MarkPauseHeldRows marked no fixture rows")
			}
			return e
		}, 1},
		{"WaitingNotices", func(tx pgx.Tx) error { _, e := s.WaitingNotices(ctx, tx, "LEGION", now); return e }, 1},
		{"PendingStatusWrites", func(tx pgx.Tx) error { _, e := s.PendingStatusWrites(ctx, tx, "LEGION"); return e }, 1},
		{"countIntakeGiveUp", func(tx pgx.Tx) error {
			_, e := s.countIntakeGiveUp(ctx, tx, "LEGION", NoticeGiveUp{ID: 1, Consumer: "fixture", Subject: "fixture"}, now)
			return e
		}, 2},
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
			if len(statements) != tc.want {
				t.Fatalf("captured %d outbox statements, want %d", len(statements), tc.want)
			}
			for i, statement := range statements {
				t.Logf("call=%s statement=%d writes=%t SQL:\n%s\nparameters=%#v", tc.name, i+1, statement.Writes, statement.SQL, statement.Args)
				if !(tc.name == "countIntakeGiveUp" && i == 1) && (!strings.Contains(statement.SQL, "project = $") || strings.Contains(strings.ToLower(statement.SQL), "split_part")) {
					t.Errorf("%s: statement must filter on project and contain no split_part", tc.name)
				}
				if tc.name == "HolderClaims" || tc.name == "HolderClaimsOfIssue" || tc.name == "DueRows/issue" {
					projectFilter := "o.project = $"
					if tc.name == "DueRows/issue" {
						projectFilter = "outbox.project = $"
					}
					if !strings.Contains(statement.SQL, projectFilter) || strings.Contains(strings.ToLower(statement.SQL), "split_part") {
						t.Errorf("%s: statement must filter on %s and contain no split_part", tc.name, projectFilter)
					}
				}
				forms := map[pgplan.Form]bool{}
				for _, measured := range statement.Measured {
					forms[measured.Form] = true
					t.Logf("call=%s statement=%d form=%s plan=%s", tc.name, i+1, measured.Form, measured.Plan)
					if scans := pgplan.SeqScans(t, measured.Plan, "outbox"); len(scans) != 0 {
						t.Errorf("%s: outbox sequential scans: %v", measured.Form, scans)
					}
					if len(pgplan.IndexScans(t, measured.Plan, "outbox")) == 0 {
						t.Errorf("%s: no outbox index scan", measured.Form)
					}
					if !(tc.name == "countIntakeGiveUp" && i == 1) {
						scopedIndex := false
						for _, scan := range pgplan.IndexScans(t, measured.Plan, "outbox") {
							if scan.Index == "outbox_project_kind" && strings.Contains(scan.IndexCond, "project") {
								scopedIndex = true
							}
							if (tc.name == "DueRows/issue" || tc.name == "HolderClaimsOfIssue" || tc.name == "ControllerNoticesPending" || (tc.name == "HolderClaims" && measured.Form == pgplan.Generic)) && scan.Index == "outbox_issue" && strings.Contains(scan.IndexCond, "issue") {
								scopedIndex = true
							}
						}
						if !scopedIndex {
							t.Errorf("%s: %s did not use the project or issue index", measured.Form, tc.name)
						}
						if (tc.name == "HolderClaims" && measured.Form == pgplan.Generic) || (tc.name == "HolderClaimsOfIssue" && measured.Form == pgplan.Generic) || tc.name == "DueRows/issue" {
							for _, node := range pgplan.Nodes(t, measured.Plan) {
								if node.Relation == "outbox" && node.Type == "Bitmap Heap Scan" {
									t.Errorf("%s %s uses a bitmap heap scan of outbox", measured.Form, tc.name)
								}
							}
						}
					}
				}
				if len(statement.Measured) != 2 || !forms[pgplan.Generic] || !forms[pgplan.Custom] {
					t.Errorf("%s statement %d: missing generic or custom plan: %v", tc.name, i+1, forms)
				}
			}
		})
	}
	t.Logf("fixture total outbox rows: %d", n+2)
}
