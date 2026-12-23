package store

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/claimseed"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// These are the statements at 0aa49c56, whose schema and planner settings the base copy keeps.
const productionShapeBaseIdlePods = `select distinct issue from claims
			where project = $1 and not retired and state not in ('failed', 'suspended') and issue <> '' order by issue`

const productionShapeBaseStepAgentClaims = `select token from claims where issue = $1 and state <> 'retired'
		union
		select token from claims where role = 'architect' and tree = (select tree from issues where key = $1) and state <> 'retired'
		order by token`

const productionShapeDeadBulk = claimseed.DeadBulk

type productionShapeStats struct {
	pages, allVisible int32
	tuples            float32
	heapPages         int64
}

func readProductionShapeStats(t *testing.T, st *Store) productionShapeStats {
	t.Helper()
	stats, err := ReadOnly(context.Background(), st.pool, "read claims' relation statistics", func(ctx context.Context, tx pgx.Tx) (productionShapeStats, error) {
		var stats productionShapeStats
		err := tx.QueryRow(ctx, `select relpages, reltuples, relallvisible,
			pg_relation_size(oid) / current_setting('block_size')::bigint
			from pg_class where oid = 'claims'::regclass`).Scan(&stats.pages, &stats.tuples, &stats.allVisible, &stats.heapPages)
		return stats, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return stats
}

func productionShapeMigrations(t *testing.T) (base, later []migrations.Migration) {
	t.Helper()
	text, err := os.ReadFile("testdata/migrations-at-0aa49c56.txt")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, name := range strings.Fields(string(text)) {
		names[name] = true
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		if names[migration.Name] {
			base = append(base, migration)
			delete(names, migration.Name)
		} else {
			later = append(later, migration)
		}
	}
	if len(names) != 0 || len(base) == 0 {
		t.Fatalf("the embedded migrations do not hold the 0aa49c56 set: %d found, missing %v", len(base), names)
	}
	return base, later
}

func applyProductionShapeMigrations(t *testing.T, st *Store, all []migrations.Migration) {
	t.Helper()
	for _, migration := range all {
		if _, err := st.apply(context.Background(), migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
}

func holdProductionShapeSnapshot(t *testing.T, dsn string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("parse the snapshot connection's configuration")
	}
	// The store's idle transaction bound would end the snapshot before the dead rows are written.
	conn, err := pgx.ConnectConfig(ctx, config.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	snapshot, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = snapshot.Rollback(context.Background()) })
	// A repeatable-read transaction takes its snapshot, and so its xmin, at its first statement.
	// This one reads no table, so it holds no lock that a later migration's alter table waits for.
	var one int
	if err := snapshot.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// Each read uses its own indexes, with fewer shared blocks than at 0aa49c56, while a snapshot
// keeps the claim writes' dead versions and the statistics still describe the visible seed.
// Building claims_architect updates those statistics, so the head restores all three before a
// first call; the base retains its schema, including deduplication, throughout. Once both
// snapshots end and both copies are vacuumed and analyzed, the head still reads through indexes
// with at most 110% of the base's blocks. The base's stale plans are the negative controls: a
// sequential scan for IdlePods and claims_tree for StepAgentClaims' architect arm.
//
// The seed writes about 110,000 heap pages on each copy, so this skips without
// LEGION_CLAIMS_MEASURE. testdata/migrations-at-0aa49c56.txt pins migration names rather than a
// version cutoff: a lower-versioned migration can merge after a higher-versioned one.
func TestIdlePodsAndStepAgentClaimsOnATableOfProductionsShape(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_CLAIMS_MEASURE") == "" {
		t.Skip("LEGION_CLAIMS_MEASURE is unset: two copies of a roughly 110,000-page heap are too large for each CI run")
	}
	ctx := context.Background()
	baseMigrations, laterMigrations := productionShapeMigrations(t)
	source := emptyDatabase(t)
	seed := meteredStore(t, source, nil)
	applyProductionShapeMigrations(t, seed, baseMigrations)
	seedDatabase(t, source, claimseed.Visible)
	seedStats := readProductionShapeStats(t, seed)
	var visible, live int64
	_, err := ReadOnly(ctx, seed.pool, "count the visible seed", func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
		err := tx.QueryRow(ctx, "select count(*), count(*) filter (where not retired) from claims").Scan(&visible, &live)
		return struct{}{}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if visible != 18642 || live != 3415 || seedStats.pages != 3107 {
		t.Fatalf("the visible seed holds %d claims, %d live, relpages %d; want 18642, 3415, 3107", visible, live, seedStats.pages)
	}
	seed.Close()
	baseDSN, headDSN := pgplan.Copy(t, source), pgplan.Copy(t, source)
	baseSnapshot := holdProductionShapeSnapshot(t, baseDSN)
	headSnapshot := holdProductionShapeSnapshot(t, headDSN)
	for _, dsn := range []string{baseDSN, headDSN} {
		for round := range claimseed.Rounds {
			seedDatabase(t, dsn, claimseed.Round(round, productionShapeDeadBulk))
		}
		seedDatabase(t, dsn, claimseed.DeleteDead)
	}

	headSetup := meteredStore(t, headDSN, nil)
	applyProductionShapeMigrations(t, headSetup, laterMigrations)
	for _, index := range claimIndexes {
		// A concurrent build waits for the held snapshot; the daemon's build path is tested separately.
		build := strings.Replace(index.build, "create index concurrently", "create index", 1)
		if build == index.build {
			t.Fatalf("%s has no concurrent create index to make plain", index.name)
		}
		seedDatabase(t, headDSN, build)
	}
	var restored bool
	if err := headSetup.pool.QueryRow(ctx, `select pg_restore_relation_stats(
		'schemaname', 'public', 'relname', 'claims', 'relpages', $1::integer,
		'reltuples', $2::real, 'relallvisible', $3::integer)`, seedStats.pages, seedStats.tuples, seedStats.allVisible).Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if !restored {
		t.Fatal("pg_restore_relation_stats did not restore every requested statistic")
	}
	headSetup.Close()
	t.Logf("visible seed: %d claims, %d live; relpages %d, reltuples %.0f, relallvisible %d; head applied %d later migrations and built %d indexes",
		visible, live, seedStats.pages, seedStats.tuples, seedStats.allVisible, len(laterMigrations), len(claimIndexes))

	baseMeter, headMeter := pgplan.New(t, "claims"), pgplan.New(t, "claims")
	base, head := meteredStore(t, baseDSN, baseMeter), meteredStore(t, headDSN, headMeter)
	type measuredRow struct {
		state, revision, read string
		stats                 productionShapeStats
		measured              pgplan.Measurement
	}
	var measuredRows []measuredRow
	defer func() {
		var table strings.Builder
		table.WriteString("| State | Revision | Read | Form | Plan nodes (index) | Shared hits | Shared reads | Shared blocks | relpages | reltuples | Heap pages | Rows read | ms |\n| --- | --- | --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
		for _, row := range measuredRows {
			var nodes []string
			for _, node := range pgplan.Nodes(t, row.measured.Plan) {
				name := node.Type
				if node.Index != "" {
					name += " (" + node.Index + ")"
				}
				nodes = append(nodes, name)
			}
			blocks := pgplan.SharedBlocks(t, row.measured.Plan)
			fmt.Fprintf(&table, "| %s | %s | %s | %s | %s | %d | %d | %d | %d | %.0f | %d | %d | %.1f |\n",
				row.state, row.revision, row.read, row.measured.Form, strings.Join(nodes, ", "), blocks.Hit, blocks.Read, blocks.Hit+blocks.Read,
				row.stats.pages, row.stats.tuples, row.stats.heapPages, row.measured.RowsRead, row.measured.ExecutionTime)
		}
		t.Logf("production-shaped claims:\n%s", table.String())
	}()
	measure := func(state, revision, read string, st *Store, meter *pgplan.Meter, call func() error) map[pgplan.Form]pgplan.Measurement {
		t.Helper()
		stats := readProductionShapeStats(t, st)
		if state == "stale" && (stats.pages != seedStats.pages || stats.tuples != seedStats.tuples || stats.allVisible != seedStats.allVisible) {
			t.Fatalf("%s, %s: statistics before the first call are %+v, want the seed's %+v", revision, read, stats, seedStats)
		}
		meter.Reset()
		if err := call(); err != nil {
			t.Fatalf("%s, %s, %s: %v", state, revision, read, err)
		}
		sent := meter.Statements()
		if len(sent) != 1 || len(sent[0].Measured) != 2 {
			t.Fatalf("%s, %s, %s: want one statement measured in both plan forms, got %v", state, revision, read, sent)
		}
		forms := map[pgplan.Form]pgplan.Measurement{}
		for _, measured := range sent[0].Measured {
			forms[measured.Form] = measured
			measuredRows = append(measuredRows, measuredRow{state, revision, read, stats, measured})
			t.Logf("%s, %s, %s, %s; relpages %d, reltuples %.0f, relallvisible %d, heap pages %d:\n%s",
				state, revision, read, measured.Form, stats.pages, stats.tuples, stats.allVisible, stats.heapPages, pgplan.Outline(t, measured.Plan))
		}
		if len(forms) != 2 {
			t.Fatal("the measurements did not hold distinct custom and generic plans")
		}
		return forms
	}
	sendBase := func(statement, arg string) func() error {
		return func() error {
			return TransactWith(ctx, base.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				rows, err := tx.Query(ctx, statement, arg)
				if err != nil {
					return err
				}
				rows.Close()
				return rows.Err()
			})
		}
	}
	reads := []struct {
		name       string
		base, head func() error
		indexes    []string
	}{
		{"IdlePods", sendBase(productionShapeBaseIdlePods, "infra"), func() error {
			_, err := head.IdlePods(ctx, "infra")
			return err
		}, []string{"claims_live"}},
		{"StepAgentClaims", sendBase(productionShapeBaseStepAgentClaims, "INFRA-7"), func() error {
			return Transact(ctx, head.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.NewStore().StepAgentClaims(ctx, tx, "INFRA-7")
				return err
			})
		}, []string{"claims_issue", "claims_architect"}},
	}
	for _, state := range []string{"stale", "vacuumed"} {
		if state == "vacuumed" {
			for _, snapshot := range []pgx.Tx{baseSnapshot, headSnapshot} {
				if err := snapshot.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			for _, dsn := range []string{baseDSN, headDSN} {
				seedDatabase(t, dsn, "vacuum (analyze) claims")
			}
		}
		for _, read := range reads {
			before := measure(state, "0aa49c56", read.name, base, baseMeter, read.base)
			after := measure(state, "head", read.name, head, headMeter, read.head)
			for _, form := range []pgplan.Form{pgplan.Generic, pgplan.Custom} {
				old, current := before[form], after[form]
				if len(pgplan.SeqScans(t, current.Plan, "claims")) != 0 || len(pgplan.IndexScans(t, current.Plan, "claims")) == 0 {
					t.Errorf("%s, %s, %s: head does not read claims through indexes alone", state, read.name, form)
				}
				if state == "stale" {
					for _, scan := range pgplan.IndexScans(t, current.Plan, "claims") {
						if !slices.Contains(read.indexes, scan.Index) {
							t.Errorf("%s, %s: head reads %s, want only %v (the architect arm must read no claims_tree)", read.name, form, scan, read.indexes)
						}
					}
					if read.name == "IdlePods" && len(pgplan.SeqScans(t, old.Plan, "claims")) == 0 {
						t.Errorf("negative control, IdlePods, %s: 0aa49c56 plans no sequential scan of claims; the seed does not stand for production", form)
					}
					if read.name == "StepAgentClaims" && !slices.ContainsFunc(pgplan.IndexScans(t, old.Plan, "claims"), func(scan pgplan.Node) bool { return scan.Index == "claims_tree" }) {
						t.Errorf("negative control, StepAgentClaims, %s: 0aa49c56 reads no claims_tree; the seed does not stand for production", form)
					}
				}
				oldBlocks, currentBlocks := pgplan.SharedBlocks(t, old.Plan), pgplan.SharedBlocks(t, current.Plan)
				oldTotal, currentTotal := oldBlocks.Hit+oldBlocks.Read, currentBlocks.Hit+currentBlocks.Read
				if state == "stale" && currentTotal >= oldTotal {
					t.Errorf("stale, %s, %s: head reads %d shared blocks, want fewer than 0aa49c56's %d", read.name, form, currentTotal, oldTotal)
				}
				if state == "vacuumed" && currentTotal*10 > oldTotal*11 {
					t.Errorf("vacuumed, %s, %s: head reads %d shared blocks, more than 110%% of 0aa49c56's %d", read.name, form, currentTotal, oldTotal)
				}
			}
		}
	}
}
