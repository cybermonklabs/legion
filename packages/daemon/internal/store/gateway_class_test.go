package store

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// gatewayClassRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const gatewayClassRelease = "the release that marks pods with their gateway class"

// The runtime's read of one issue's gateway class, and of every issue of a project, agrees with
// record.Issue.StartsNow on every stored record, carries the cause a mark write's line names (own
// priority, resolved priority and its source issue) and a counter of at least 1, and reads a
// missing issue or another project's record as not recorded (Recorded false, High false, Seq 0).
func TestTheGatewayClassReadIsTheRecordsStartsNow(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()

	makeIssue := func(key, project string, own record.Priority, resolved record.Resolved) record.Issue {
		return record.Issue{
			Key: key, Tree: key, Project: project, Title: key, Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Priority: own, Resolved: resolved,
		}
	}
	seeded := []record.Issue{
		makeIssue("LEGION-1", "LEGION", record.P0, record.Resolved{Priority: record.P0, Known: true}),
		makeIssue("LEGION-2", "LEGION", record.NoPriority, record.Resolved{Priority: record.P0, From: "LEGION-1", Known: true}),
		makeIssue("LEGION-3", "LEGION", record.P0, record.Resolved{}),
		makeIssue("LEGION-4", "LEGION", record.P0, record.Resolved{Known: true}),
		makeIssue("LEGION-5", "LEGION", record.P1, record.Resolved{Priority: record.P1, Known: true}),
		makeIssue("OTHER-1", "OTHER", record.P0, record.Resolved{Priority: record.P0, Known: true}),
		makeIssue("LEGION-888", "OTHER", record.P0, record.Resolved{Priority: record.P0, Known: true}),
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range seeded {
			if err := records.PutIssue(ctx, tx, issue); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed issues: %v", err)
	}

	wantByKey := map[string]struct {
		class runtime.GatewayClass
		cause string
	}{
		"LEGION-1": {
			class: runtime.GatewayClass{Recorded: true, High: true, Seq: 1, OwnPriority: "P0", ResolvedKnown: true, ResolvedPriority: "P0"},
			cause: "own P0",
		},
		"LEGION-2": {
			class: runtime.GatewayClass{Recorded: true, High: true, Seq: 1, ResolvedKnown: true, ResolvedPriority: "P0", PriorityFrom: "LEGION-1"},
			cause: "P0 from LEGION-1",
		},
		"LEGION-3": {
			class: runtime.GatewayClass{Recorded: true, High: true, Seq: 1, OwnPriority: "P0"},
			cause: "own P0",
		},
		"LEGION-4": {
			class: runtime.GatewayClass{Recorded: true, High: false, Seq: 1, OwnPriority: "P0", ResolvedKnown: true},
			cause: "no priority",
		},
		"LEGION-5": {
			class: runtime.GatewayClass{Recorded: true, High: false, Seq: 1, OwnPriority: "P1", ResolvedKnown: true, ResolvedPriority: "P1"},
			cause: "own P1",
		},
	}

	for _, issue := range seeded {
		if issue.Project != "LEGION" {
			continue
		}
		var stored *record.Issue
		if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			stored, err = records.Issue(ctx, tx, issue.Key)
			return err
		}); err != nil || stored == nil {
			t.Fatalf("read stored issue %s: %v", issue.Key, err)
		}
		got, err := st.GatewayClass(ctx, "legion", issue.Key)
		if err != nil {
			t.Fatalf("GatewayClass(%s): %v", issue.Key, err)
		}
		want := wantByKey[issue.Key]
		if got != want.class {
			t.Errorf("GatewayClass(%s) = %+v, want %+v", issue.Key, got, want.class)
		}
		if got.Cause() != want.cause {
			t.Errorf("GatewayClass(%s).Cause() = %q, want %q", issue.Key, got.Cause(), want.cause)
		}
		if got.High != stored.StartsNow() {
			t.Errorf("GatewayClass(%s).High = %t, want StartsNow() = %t", issue.Key, got.High, stored.StartsNow())
		}
		if got.Seq < 1 {
			t.Errorf("GatewayClass(%s).Seq = %d, want >= 1", issue.Key, got.Seq)
		}
	}

	for _, missing := range []string{"LEGION-999", "OTHER-1", "LEGION-888"} {
		got, err := st.GatewayClass(ctx, "legion", missing)
		if err != nil {
			t.Fatalf("GatewayClass(%s): %v", missing, err)
		}
		if got != (runtime.GatewayClass{}) || got.Cause() != "no record" {
			t.Errorf("GatewayClass(%s) = %+v (cause %q), want unrecorded with Seq 0", missing, got, got.Cause())
		}
	}

	all, err := st.GatewayClasses(ctx, "legion")
	if err != nil {
		t.Fatalf("GatewayClasses(legion): %v", err)
	}
	wantAll := make(map[string]runtime.GatewayClass, len(wantByKey))
	for k, v := range wantByKey {
		wantAll[k] = v.class
	}
	if !maps.Equal(all, wantAll) {
		t.Fatalf("GatewayClasses(legion) = %+v, want %+v", all, wantAll)
	}
}

// The gateway-class migration adds issues.gateway_class_seq with default 1 and keeps one outbox
// row per issue and payload with a unique partial index. The store it upgrades is the one main's
// daemon left: every embedded migration but this one, which stands below main's newest, so the
// table of outbox kinds is gone (20261207062440_drop_outbox_kinds) and Migrate applies this
// migration alone, out of version order. Pre-existing P0 and P1 records and records inserted after
// it each start at counter 1. Its way back deletes queued gateway_class rows, drops the column and
// index and deletes its version row, and runs again with no error; the roll forward applies the
// migration again cleanly, including where the column and index already stand.
func TestTheGatewayClassKindRollsForwardAndItsWayBackRunsAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	index := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == migrations.GatewayClass })
	if index < 0 {
		t.Fatal("the embedded migrations hold no gateway-class migration")
	}
	if _, err := st.migrate(ctx, slices.Delete(slices.Clone(all), index, index+1)); err != nil {
		t.Fatalf("migrate the store main's daemon left, every migration but %s: %v", all[index].Name, err)
	}
	if tableExists(t, st, "outbox_kinds") {
		t.Fatal("the store main's daemon left holds outbox_kinds, want the table 20261207062440 drops gone")
	}
	released := schemaShape(t, st)

	if _, err := st.Pool().Exec(ctx, `select gateway_class_seq from issues`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("select gateway_class_seq before the migration = %v, want missing column", err)
	}
	// Seed a P0 record and a P1 record written before the migration.
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, priority, resolved_known, resolved_priority)
			values ('LEGION-1', 'LEGION-1', 'LEGION', 'p0 before', 'implementing', 1, 'in_progress', 'A', 1, 0, true, 0)`,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, priority, resolved_known, resolved_priority)
			values ('LEGION-2', 'LEGION-2', 'LEGION', 'p1 before', 'implementing', 1, 'in_progress', 'B', 1, 1, true, 1)`,
	)

	applied, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("upgrade the store main's daemon left: %v", err)
	}
	if applied != 1 || timesRecorded(t, st, migrations.GatewayClass) != 1 {
		t.Fatalf("the upgrade applied %d migrations and recorded %s %d times, want the gateway-class migration alone, once",
			applied, all[index].Name, timesRecorded(t, st, migrations.GatewayClass))
	}
	fresh := schemaShape(t, st)
	const indexExists = `select count(*)::text from pg_indexes where schemaname = current_schema() and indexname = 'outbox_gateway_class_payload_unique'`
	if got := rowsAsText(t, st, indexExists); !slices.Equal(got, []string{"1"}) {
		t.Fatalf("gateway-class payload index after the migration = %v, want [1]", got)
	}
	// Apply the SQL itself over its existing column and index, not the version-skipping runner.
	execAll(t, st, all[index].SQL)

	if got, want := rowsAsText(t, st, `select key || ' ' || gateway_class_seq::text from issues order by key`),
		[]string{"LEGION-1 1", "LEGION-2 1"}; !slices.Equal(got, want) {
		t.Fatalf("pre-existing records after the migration = %v, want %v", got, want)
	}
	// A P1 record inserted after the migration starts at counter 1.
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, priority, resolved_known, resolved_priority)
			values ('LEGION-3', 'LEGION-3', 'LEGION', 'p1 after', 'implementing', 1, 'in_progress', 'C', 1, 1, true, 1)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('issue_branch', 'LEGION-1', '{"generation": 1}', 0, now(), '')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('gateway_class', 'LEGION-1', '{"issue": "LEGION-1"}', 0, now(), '')`,
	)
	if got, want := rowsAsText(t, st, `select gateway_class_seq::text from issues where key = 'LEGION-3'`), []string{"1"}; !slices.Equal(got, want) {
		t.Fatalf("LEGION-3 gateway_class_seq = %v, want [1]", got)
	}

	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('gateway_class', 'LEGION-1', '{"issue": "LEGION-1"}', 0, now(), '')`); err == nil || !strings.Contains(err.Error(), "outbox_gateway_class_payload_unique") {
		t.Fatalf("a duplicate gateway-class payload = %v, want the unique index to refuse it", err)
	}
	wayBack := wayBackOf(t, migrations.GatewayClass, gatewayClassRelease)
	// Run the way back twice to verify every statement runs again with no error.
	execAll(t, st, wayBack, wayBack)

	const colExists = `select count(*)::text from information_schema.columns where table_schema = current_schema() and table_name = 'issues' and column_name = 'gateway_class_seq'`
	for _, check := range []struct {
		what string
		got  []string
	}{
		{"gateway_class_seq column", rowsAsText(t, st, colExists)},
		{"gateway-class payload index", rowsAsText(t, st, indexExists)},
		{"schema_version row", []string{strconv.Itoa(timesRecorded(t, st, migrations.GatewayClass))}},
	} {
		if !slices.Equal(check.got, []string{"0"}) {
			t.Fatalf("%s after the way back = %v, want gone", check.what, check.got)
		}
	}
	if got, want := rowsAsText(t, st, `select kind || ' ' || issue from outbox order by id`), []string{"issue_branch LEGION-1"}; !slices.Equal(got, want) {
		t.Fatalf("queued outbox rows after the way back = %v, want %v (gateway_class deleted, issue_branch kept)", got, want)
	}
	if got := schemaShape(t, st); !slices.Equal(got, released) {
		extra, missing := shapeDiff(got, released)
		t.Fatalf("schema after the way back differs from before the migration:\nextra: %q\nmissing: %q", extra, missing)
	}

	// Roll forward again over the three issues and the kept outbox row.
	if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward applied %d migrations (%v), want the gateway-class migration alone", applied, err)
	}
	if got := timesRecorded(t, st, migrations.GatewayClass); got != 1 {
		t.Fatalf("schema_version count after roll forward = %d, want 1", got)
	}
	if got := schemaShape(t, st); !slices.Equal(got, fresh) {
		extra, missing := shapeDiff(got, fresh)
		t.Fatalf("schema after the roll forward differs from the migration's shape:\nextra: %q\nmissing: %q", extra, missing)
	}
	if got := rowsAsText(t, st, indexExists); !slices.Equal(got, []string{"1"}) {
		t.Fatalf("gateway-class payload index after roll forward = %v, want [1]", got)
	}
	if got, want := rowsAsText(t, st, `select key || ' ' || gateway_class_seq::text from issues order by key`),
		[]string{"LEGION-1 1", "LEGION-2 1", "LEGION-3 1"}; !slices.Equal(got, want) {
		t.Fatalf("records after the roll forward = %v, want %v", got, want)
	}
	if err := queueRowOfKind(st, string(record.OutboxKindGatewayClass)); err != nil {
		t.Fatalf("queueing gateway_class after the roll forward: %v", err)
	}
}
