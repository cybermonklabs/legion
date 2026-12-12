package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

func TestPauseWriteGrowthRule(t *testing.T) {
	t.Parallel()
	if pauseWriteOverLimit(20, 10, 0, 0) {
		t.Error("a decrease within the limit was refused")
	}
	if !pauseWriteOverLimit(20, 100, 0, 0) {
		t.Error("grown excess was not refused")
	}
	if pauseWriteOverLimit(128, 1028, 100, 1000) {
		t.Error("the exact excess limit was refused")
	}
	if !pauseWriteOverLimit(129, 1002, 100, 1000) {
		t.Error("base excess above the limit was not refused")
	}
}

func pauseWriteOverLimit(baseRead, grownRead, baseReturned, grownReturned int64) bool {
	return baseRead-baseReturned > pgplan.OutboxExcessRowsLimit || grownRead-grownReturned > pgplan.OutboxExcessRowsLimit
}

// TestMeasureProjectOutboxPauseWrites measures the actual resume and expedite writes on copies
// of one seeded database. A production profile is measured again with ten times the outbox rows.
func TestMeasureProjectOutboxPauseWrites(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_OUTBOX_PRODUCTION_PROFILE") != "" && os.Getenv("LEGION_OUTBOX_REQUIRE_PRODUCTION") != "1" {
		t.Fatal("LEGION_OUTBOX_PRODUCTION_PROFILE requires LEGION_OUTBOX_REQUIRE_PRODUCTION=1")
	}
	base := measureProjectOutboxPauseWrites(t, 1)
	if os.Getenv("LEGION_OUTBOX_REQUIRE_PRODUCTION") != "1" {
		return
	}
	grown := measureProjectOutboxPauseWrites(t, 10)
	for _, name := range []string{"Resume", "ExpeditePauseStopRowsTx"} {
		for _, form := range []pgplan.Form{pgplan.Generic, pgplan.Custom} {
			b, okB := base[name][form]
			g, okG := grown[name][form]
			if !okB || !okG {
				t.Errorf("%s %s: missing growth measurement: base=%t grown=%t", name, form, okB, okG)
				continue
			}
			bn, gn := pgplan.Nodes(t, b.Plan), pgplan.Nodes(t, g.Plan)
			if len(bn) == 0 || len(gn) == 0 || bn[0].Type == "" || gn[0].Type == "" {
				t.Fatalf("%s %s: measured plan has no root", name, form)
			}
			br, gr := int64(bn[0].Rows*bn[0].Loops), int64(gn[0].Rows*gn[0].Loops)
			if br > b.RowsRead || gr > g.RowsRead || br < 0 || gr < 0 {
				t.Errorf("%s %s: returned rows %d->%d exceed reads %d->%d", name, form, br, gr, b.RowsRead, g.RowsRead)
				continue
			}
			bb, gb := pgplan.SharedBlocks(t, b.Plan), pgplan.SharedBlocks(t, g.Plan)
			t.Logf("growth call=%s form=%s rows_read=%d->%d outbox_returned=%d->%d blocks_hit+read=%d->%d",
				name, form, b.RowsRead, g.RowsRead, br, gr, bb.Hit+bb.Read, gb.Hit+gb.Read)
			limit, err := pgplan.OutboxBlockGrowthLimit(bb.Hit+bb.Read, br, gr)
			if err != nil {
				t.Errorf("%s %s: invalid block evidence: %v", name, form, err)
				continue
			}
			grownBlocks := gb.Hit + gb.Read
			if grownBlocks < 0 {
				t.Errorf("%s %s: negative grown block count %d", name, form, grownBlocks)
			} else if float64(grownBlocks) > limit {
				t.Errorf("%s %s: whole-plan shared blocks grew to %d, above limit %.2f", name, form, grownBlocks, limit)
			}
			if pauseWriteOverLimit(b.RowsRead, g.RowsRead, br, gr) {
				t.Errorf("%s %s: outbox reads beyond returned were %d->%d, above limit %d", name, form, b.RowsRead-br, g.RowsRead-gr, pgplan.OutboxExcessRowsLimit)
			}
		}
	}
}

func measureProjectOutboxPauseWrites(t *testing.T, growth int) map[string]map[pgplan.Form]pgplan.Measurement {
	t.Helper()
	ctx := context.Background()
	n := 50000
	projectKey, seedProject := "LEGION", ""
	if os.Getenv("LEGION_OUTBOX_REQUIRE_PRODUCTION") == "1" {
		var evidence struct {
			Shape       string `json:"shape"`
			Query       string `json:"query"`
			CountSource string `json:"count_source"`
			Infra       struct {
				At     string `json:"at"`
				Outbox int    `json:"outbox"`
			} `json:"infra"`
			Linux struct {
				At     string `json:"at"`
				Outbox int    `json:"outbox"`
			} `json:"linux"`
		}
		raw := os.Getenv("LEGION_OUTBOX_PRODUCTION_PROFILE")
		if err := json.Unmarshal([]byte(raw), &evidence); err != nil {
			t.Fatalf("decode production count evidence: %v", err)
		}
		if evidence.Query != "SELECT * FROM public.legion_read_counts() ORDER BY relation_name;" || evidence.CountSource == "" {
			t.Fatal("production evidence needs the exact count query and its source")
		}
		for _, at := range []string{evidence.Infra.At, evidence.Linux.At} {
			if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
				t.Fatalf("production count transaction time %q: %v", at, err)
			}
		}
		if evidence.Infra.Outbox <= 0 || evidence.Linux.Outbox <= 0 {
			t.Fatal("store fixture needs both exact production outbox counts")
		}
		switch evidence.Shape {
		case "infra":
			projectKey, n = "INFRA", evidence.Infra.Outbox*growth-1
		case "linux":
			projectKey, n = "LINUX", evidence.Linux.Outbox*growth-1
		default:
			t.Fatal("production profile shape must be infra or linux")
		}
		seedProject = projectKey
		t.Logf("production profile: %s", raw)
	} else if value := os.Getenv("LEGION_OUTBOX_PLAN_ROWS"); value != "" {
		var err error
		n, err = strconv.Atoi(value)
		if err != nil || n < 50000 {
			t.Fatalf("LEGION_OUTBOX_PLAN_ROWS must be an integer >= 50000: %q", value)
		}
	}
	template := migratedStoreTemplate.Clone(t, "outbox_pause_measure")
	seed, err := pgxpool.New(ctx, template)
	if err != nil {
		t.Fatal(err)
	}
	_, err = seed.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'dispatch_message', case when $2::text <> '' then $2 when i % 100 = 0 then 'LEGION' else 'OTHER' || (i % 100)::text end || '-' || i,
		'{}'::jsonb, 0, now() - interval '1 hour', '' from generate_series(1, $1::int) i`, n, seedProject)
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	var pauseID int64
	if err := seed.QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
		values ($1, now() - interval '1 hour', 'operator', 'fixture') returning id`, projectKey).Scan(&pauseID); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	_, err = seed.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $2, jsonb_build_object('op','pause_stop','pause',$1::bigint,'role','implementer'), 0, now() + interval '1 hour', '')`, pauseID, projectKey+"-100")
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	if seedProject != "" {
		var total, outside int
		err := seed.QueryRow(ctx, `select count(*), count(*) filter (where split_part(issue, '-', 1) <> $1) from outbox`, projectKey).Scan(&total, &outside)
		if err != nil || total != n+1 || outside != 0 {
			seed.Close()
			t.Fatalf("store fixture project=%s rows=%d outside=%d: %v", projectKey, total, outside, err)
		}
		t.Logf("store fixture project=%s outbox=%d outside_project=%d", projectKey, total, outside)
	}
	if _, err := seed.Exec(ctx, `analyze outbox; analyze project_pauses; analyze project_pause_stops; analyze pod_resumes`); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	var version string
	if err := seed.QueryRow(ctx, `select version()`).Scan(&version); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	t.Logf("PostgreSQL: %s; fixture source: generate_series plus one open pause and one stop; generated outbox rows=%d", version, n)
	for _, relation := range []string{"outbox", "project_pauses", "project_pause_stops", "pod_resumes"} {
		var count int64
		if err := seed.QueryRow(ctx, "select count(*) from "+pgx.Identifier{relation}.Sanitize()).Scan(&count); err != nil {
			seed.Close()
			t.Fatal(err)
		}
		t.Logf("relation=%s count=%d source=fixture", relation, count)
	}
	seed.Close()
	now := time.Now().UTC()
	cases := []struct {
		name           string
		call           func(*Store) error
		allowDueCustom bool
	}{
		{"Resume", func(st *Store) error {
			resumed, err := st.Resume(ctx, ResumeRequest{Project: projectKey, By: PauseActor{Kind: PauseByOperator}, At: now})
			if err == nil && resumed.DeletedStopRows != 1 {
				return fmt.Errorf("Resume deleted %d fixture stops, want one", resumed.DeletedStopRows)
			}
			return err
		}, false},
		{"ExpeditePauseStopRowsTx", func(st *Store) error {
			return Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
				keys, err := ExpeditePauseStopRowsTx(ctx, tx, projectKey, projectKey+"-100", claim.RoleImplementer, now)
				if err == nil && (len(keys) != 1 || keys[0] != projectKey+"-100") {
					return fmt.Errorf("ExpeditePauseStopRowsTx moved %v, want %s-100", keys, projectKey)
				}
				return err
			})
		}, true},
	}
	measurements := make(map[string]map[pgplan.Form]pgplan.Measurement, len(cases))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			meter := pgplan.New(t, "outbox", writesOnCopiesOf(template))
			dsn := pgplan.Copy(t, template)
			witness := &pgplan.SourceWitness{Meter: meter}
			st := meteredStore(t, dsn, witness)
			if err := tc.call(st); err != nil {
				t.Fatal(err)
			}
			st.Close()
			oracle, err := pgxpool.New(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			caller := "store." + tc.name
			if tc.name == "Resume" {
				caller = "store.(*Store).Resume"
			}
			witness.Require(t, caller, oracle)
			oracle.Close()
			statements := meter.Statements()
			if len(statements) != 1 {
				t.Fatalf("captured %d outbox statements, want one", len(statements))
			}
			for i, statement := range statements {
				t.Logf("call=%s statement=%d writes=%t SQL:\n%s\nparameters=%#v", tc.name, i+1, statement.Writes, statement.SQL, statement.Args)
				if !strings.Contains(statement.SQL, "project = $") || strings.Contains(strings.ToLower(statement.SQL), "split_part") {
					t.Errorf("%s: statement must filter on project and contain no split_part", tc.name)
				}
				if !statement.Writes {
					t.Errorf("%s did not capture a write", tc.name)
				}
				measurements[tc.name] = make(map[pgplan.Form]pgplan.Measurement)
				forms := map[pgplan.Form]bool{}
				for _, measured := range statement.Measured {
					forms[measured.Form] = true
					measurements[tc.name][measured.Form] = measured
					t.Logf("call=%s statement=%d form=%s plan=%s", tc.name, i+1, measured.Form, measured.Plan)
					if seedProject != "" {
						for _, node := range pgplan.Nodes(t, measured.Plan) {
							if node.Relation != "" && node.Relation != "outbox" {
								t.Errorf("store plan relation %s has no production-sized fixture", node.Relation)
							}
						}
						continue
					}
					single := *statement
					single.Measured = []pgplan.Measurement{measured}
					pgplan.Require(t, tc.name, &single, "outbox", pgplan.Bound{Scans: []pgplan.Scan{
						{Index: "outbox_project_kind", Key: []string{"project"}, Rows: int64(n) + 1},
						{Index: "outbox_project_kind_due", Key: []string{"project"}, Rows: int64(n) + 1},
						{Index: "outbox_due", Range: "next_at", Rows: int64(n) + 1},
					}})
					var scoped bool
					for _, node := range pgplan.Nodes(t, measured.Plan) {
						if node.Relation != "" && node.Relation != "outbox" && os.Getenv("LEGION_OUTBOX_REQUIRE_PRODUCTION") == "1" {
							t.Errorf("store plan relation %s has no production-sized fixture", node.Relation)
						}
						if node.Relation != "outbox" {
							continue
						}
						if (node.Index == "outbox_project_kind" || node.Index == "outbox_project_kind_due") && strings.Contains(node.IndexCond, "project") {
							scoped = true
						}
						if tc.allowDueCustom && measured.Form == pgplan.Custom {
							if node.Type == "Bitmap Heap Scan" {
								t.Errorf("%s: custom plan uses a bitmap heap scan of outbox", tc.name)
							}
							if (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == "outbox_due" && strings.Contains(node.IndexCond, "next_at >") {
								scoped = true
							}
						}
					}
					if !scoped {
						t.Errorf("%s: no permitted scoped index for %s", measured.Form, tc.name)
					}
				}
				if len(statement.Measured) != 2 || !forms[pgplan.Generic] || !forms[pgplan.Custom] {
					t.Errorf("%s: missing generic or custom plan: %v", tc.name, forms)
				}
			}
		})
	}
	return measurements
}

func TestExpediteDueIndexReadsStayFlatAsProjectGrows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	var reads []int64
	for _, count := range []int{5000, 50000} {
		template := migratedStoreTemplate.Clone(t, "outbox_due_flat")
		seed, err := pgxpool.New(ctx, template)
		if err != nil {
			t.Fatal(err)
		}
		_, err = seed.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select 'supervise', 'LEGION-' || (i + 1), '{"op":"pause_stop","role":"implementer"}'::jsonb, 0,
			$1::timestamptz - interval '1 hour', '' from generate_series(1, $2::int) i`, now, count-1)
		if err == nil {
			_, err = seed.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('supervise', 'LEGION-1', '{"op":"pause_stop","role":"implementer"}', 0, $1::timestamptz + interval '1 hour', '')`, now)
		}
		var actual int
		if err == nil {
			err = seed.QueryRow(ctx, `select count(*) from outbox where project = 'LEGION'`).Scan(&actual)
		}
		if err == nil && actual != count {
			err = fmt.Errorf("project outbox rows = %d, want %d", actual, count)
		}
		if err == nil {
			_, err = seed.Exec(ctx, `analyze outbox`)
		}
		seed.Close()
		if err != nil {
			t.Fatal(err)
		}
		meter := pgplan.New(t, "outbox", writesOnCopiesOf(template))
		st := meteredStore(t, pgplan.Copy(t, template), meter)
		if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
			keys, err := ExpeditePauseStopRowsTx(ctx, tx, "LEGION", "LEGION-1", claim.RoleImplementer, now)
			if err == nil && (len(keys) != 1 || keys[0] != "LEGION-1") {
				return fmt.Errorf("expedited keys = %v, want LEGION-1", keys)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		statements := meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("captured %d statements, want one", len(statements))
		}
		found := false
		for _, measured := range statements[0].Measured {
			if measured.Form != pgplan.Custom {
				continue
			}
			found = true
			var dueIndex bool
			for _, node := range pgplan.Nodes(t, measured.Plan) {
				if node.Relation != "outbox" {
					continue
				}
				if node.Type == "Seq Scan" || node.Type == "Parallel Seq Scan" || node.Type == "Bitmap Heap Scan" {
					t.Errorf("custom plan scans outbox with %s", node.Type)
				}
				if (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == "outbox_due" && strings.Contains(node.IndexCond, "next_at >") {
					dueIndex = true
				}
			}
			if !dueIndex || measured.RowsRead == 0 {
				t.Fatalf("custom plan did not read the due-time index: rows=%d\n%s", measured.RowsRead, pgplan.Outline(t, measured.Plan))
			}
			reads = append(reads, measured.RowsRead)
			t.Logf("project_outbox_rows=%d custom_outbox_rows_read=%d", actual, measured.RowsRead)
		}
		if !found {
			t.Fatal("custom plan missing")
		}
	}
	if len(reads) != 2 || reads[0] != reads[1] {
		t.Fatalf("custom outbox rows read at 5,000 and 50,000 rows = %v, want the same positive count", reads)
	}
}
