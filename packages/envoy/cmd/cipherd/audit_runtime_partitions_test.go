//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/auditpartitiontest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/gcstest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

//ci:reads packages/envoy/internal/cipher/store/testdata/audit_partition_by_month.sql TestAuditRuntimePartitions applies the actual head/control fixture through psql ON_ERROR_STOP

func TestAuditRuntimePartitions(t *testing.T) {
	// Not parallel: this real-process proof measures exporter completion on its normal schedule.
	if !auditChild() {
		runAuditScenario(t, "partitions")
		return
	}
	in := childInputs(t)
	selected := runtimeProperties(t, "partition-keeps-rows", "partition-parent-key", "partition-secondary-index", "partition-privileges", "sequence-progress", "every-partition-refuses", "partition-runtime-paths", "partition-backfill-immutable", "seed-fault-observed")
	e := openAuditEvidence(t, in)
	fixture := filepath.Join(in.source, "packages/envoy/internal/cipher/store/testdata/audit_partition_by_month.sql")
	// A seed is an assertion-fail control on the head binary (plan S6): the seeded fixture leaves
	// out what its named catalog assertion checks, and seed-fault-observed reads from the
	// converted catalogs that the altered fixture is the one that ran.
	seed := os.Getenv("AUDIT_SEED")
	switch seed {
	case "":
		if selected["seed-fault-observed"] {
			t.Fatal("seed-fault-observed is a seeded control's property, and no AUDIT_SEED names one")
		}
	case auditpartitiontest.SeedMissingParentKey, auditpartitiontest.SeedMissingSecondaryIndex:
		named := map[string]string{auditpartitiontest.SeedMissingParentKey: "partition-parent-key", auditpartitiontest.SeedMissingSecondaryIndex: "partition-secondary-index"}[seed]
		if !selected[named] || !selected["seed-fault-observed"] {
			t.Fatalf("the %s seed requires %s and seed-fault-observed", seed, named)
		}
		fixture = auditpartitiontest.SeedFixture(t, fixture, seed)
	default:
		t.Fatal("unknown partition seed")
	}
	for _, cross := range []bool{false, true} {
		caseName := "default-bound"
		if cross {
			caseName = "closed-months"
		}
		// An independent database prevents the default-bound case's retained current rows
		// from making the explicitly past boundary invalid.
		runPartitionRuntimeCase(t, in, e, selected, caseName, cross, fixture, seed)
	}
	e.record("", "scenario-complete", auditPass, "both partition cases and all selected observations completed", selected)
}

func runPartitionRuntimeCase(t *testing.T, in auditInputs, e *auditEvidence, selected map[string]bool, caseName string, cross bool, fixture, seed string) {
	ctx := testwait.Context(t)
	database := storetest.Empty(t)
	dsn := database.ServingURL
	if run := partitionCLIRun(t, migrationCommand(t, in.broker, database.MigrationURL, migrateCommand)); run.exit != 0 {
		t.Fatalf("the supplied target could not apply the expansion: exit %d", run.exit)
	}
	db := connectToBroker(t, database.AdminURL)
	serving := connectToBroker(t, dsn)
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	auditpartitiontest.AddShape(t, ctx, db)
	thisMonth := partitionMonth(time.Now())
	bound := thisMonth.AddDate(0, -4, 0)
	historyBefore := ""
	seedTimes := []time.Time{thisMonth.AddDate(0, -2, 5), thisMonth.Add(-time.Microsecond), thisMonth, time.Now().UTC().Add(-time.Minute), time.Now().UTC().Add(45 * 24 * time.Hour)}
	if cross {
		historyBefore = bound.Format(time.DateOnly)
		seedTimes = []time.Time{bound.AddDate(0, 0, -40), bound.AddDate(0, 0, -20), bound.Add(-time.Microsecond)}
	}
	for i, at := range seedTimes {
		auditFixtureExec(t, serving, `insert into audit(at,kind,actor,detail) values($1,'launcher_credential.token_login',$2,'{"host":"devbox"}')`, at, partitionFixtureActor(caseName, i))
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the fixture DSN does not parse")
	}
	// testdb.DatabaseURL keeps the fixture's other query pairs byte for byte: re-encoding them
	// (url.Values.Encode) would turn an options pair's %20 into a plus, which pgx reads as one.
	fixtureDSN := testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"), "pool_max_conns=1", "application_name="+url.QueryEscape("audit-partition-"+caseName))
	f := newPartitionProcessFixture(t, in, fixtureDSN)
	var session requesterSession
	prime := func() {
		session = f.enroll(t, "partition-"+caseName)
		f.request(t, session, partitionAuditSecret)
		if run := partitionCLIRun(t, f.releaseCommand(t, session, partitionAuditSecret)); run.exit != 0 || run.stdout != "audit-command-ran" {
			t.Fatalf("prime the actual CLI writer: exit %d", run.exit)
		}
	}
	if cross {
		partitionAt(t, db, bound.Add(-time.Hour), prime)
	} else {
		prime()
	}
	// pool_max_conns=1 gives the broker one request connection: the one that served the primed
	// release. The sweeper and the serving clock share it every sweep, so its last statement need
	// not be that release's COMMIT. The fixture's application_name names it: no exporter runs
	// without a bucket, so no work connection carries the name yet. Any other count is unknown.
	named, err := db.Query(ctx, `select pid from pg_stat_activity where datname=current_database() and application_name=$1 and backend_type='client backend'`, "audit-partition-"+caseName)
	if err != nil {
		t.Fatal("read the primed broker's connections: ", err)
	}
	pids, err := pgx.CollectRows(named, pgx.RowTo[int32])
	if err != nil || len(pids) != 1 {
		t.Fatalf("the primed broker request connection was not observable: %d backends carry its application_name, want 1 (read error: %v)", len(pids), err != nil)
	}
	livePID := pids[0]
	beforeFacts := partitionBackfill(t, in, dsn, db)
	before := auditpartitiontest.Capture(t, ctx, db)
	var maxAt time.Time
	if err := db.QueryRow(ctx, `select max(at) from audit`).Scan(&maxAt); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	auditpartitiontest.Apply(t, database.MigrationURL, fixture, historyBefore)
	finished := time.Now()
	maintenance := auditpartitiontest.MigrationSession(t, database.MigrationURL)
	converted, problems := before.Inspect(t, ctx, db)
	auditRuntimeProblems(e, selected, caseName, problems)
	if seed != "" {
		ran, observed := auditpartitiontest.SeedFaultObserved(t, ctx, db, seed)
		e.judge("seed-fault-observed", caseName, ran, "the seeded fixture completed a conversion whose catalogs lack exactly what the seed removed", observed)
	}
	e.record("", "partition-source-identities-"+caseName, auditPass, before.Identities(t),
		auditpartitiontest.ReadTuples(t, ctx, db).Identities(t))
	parts := auditpartitiontest.Partitions(t, ctx, db)
	var bounds, ends []time.Time
	for _, at := range []time.Time{started, finished} {
		b := partitionMonth(maxAt).AddDate(0, 1, 0)
		if partitionMonth(at).AddDate(0, 1, 0).After(b) {
			b = partitionMonth(at).AddDate(0, 1, 0)
		}
		if cross {
			b = bound
		}
		bounds = append(bounds, b)
		end := partitionMonth(at).AddDate(0, 1, 0)
		if b.After(end) {
			end = b
		}
		ends = append(ends, end.AddDate(0, 3, 0))
	}
	// The shared store oracle checks every UTC month and the exact history/default coverage.
	before.Coverage(t, ctx, db, bounds, ends)
	if len(parts) < 5 {
		t.Fatal("the completed fixture lacks history, three months and the default")
	}
	end := *parts[len(parts)-2].To
	// The next write is the actual retained broker's CLI release, not a Store helper.
	first := partitionCLIRun(t, f.releaseCommand(t, session, partitionAuditSecret))
	if first.exit != 0 {
		t.Fatalf("the live broker could not write after conversion: exit %d", first.exit)
	}
	firstID := partitionLatestRelease(t, db, session.enrollmentID).id
	if selected["sequence-progress"] {
		p := converted.SequenceProblems(firstID)
		e.judge("sequence-progress", caseName, len(p) == 0, "same sequence, state, nextval and parent ownership; next real writer id above retained ids", p)
	}
	retained := auditCount(t, db, `select count(*) from pg_stat_activity where pid=$1 and datname=current_database()`, livePID) == 1
	if !selected["every-partition-refuses"] && !selected["partition-runtime-paths"] && !selected["partition-backfill-immutable"] {
		return
	}
	var written []partitionRuntimeRow
	// Date rows before insertion through the fixture database clock. The broker binary, its
	// writer, generation/xid defaults and the grant-log settle rule are unchanged. Never UPDATE
	// an immutable audit row. Restore the complete original helper definition after each call.
	times := []time.Time{*parts[1].From, parts[1].From.AddDate(0, 0, 3), end.AddDate(0, 1, 3)}
	if cross {
		next := bound.AddDate(0, 1, 0)
		times = []time.Time{bound.AddDate(0, 0, 3).Add(10 * time.Hour), next.Add(-30 * time.Minute), next.Add(15 * time.Minute), next.AddDate(0, 0, 5), end.AddDate(0, 1, 3)}
	}
	for _, at := range times {
		partitionAt(t, db, at, func() {
			run := partitionCLIRun(t, f.releaseCommand(t, session, partitionAuditSecret))
			if run.exit != 0 || run.stdout != "audit-command-ran" {
				t.Fatalf("the real writer failed in a dated partition: exit %d", run.exit)
			}
		})
		written = append(written, partitionLatestRelease(t, db, session.enrollmentID))
	}
	laterMonth := end.AddDate(0, 3, 0)
	var created string
	if err := maintenance.QueryRow(ctx, `select create_audit_month_partition($1)::text`, laterMonth).Scan(&created); err != nil {
		t.Fatal(err)
	}
	partitionAt(t, db, laterMonth.AddDate(0, 0, 3), func() {
		if run := partitionCLIRun(t, f.releaseCommand(t, session, partitionAuditSecret)); run.exit != 0 {
			t.Fatalf("the writer failed on a later-created partition: exit %d", run.exit)
		}
	})
	written = append(written, partitionLatestRelease(t, db, session.enrollmentID))
	parts = auditpartitiontest.Partitions(t, ctx, db)
	auditRuntimeProblems(e, selected, caseName+"-later-partition", before.CatalogProblems(t, ctx, db))
	// The unchanged current reader reads history and two actual closed month partitions,
	// including its numeric one-row pagination across a UTC month boundary.
	reader := partitionReviewer(t, f)
	readOK := true
	for _, at := range seedTimes {
		readOK = partitionReadContains(t, reader, at, 0) && readOK
	}
	for _, row := range written {
		var want uint32
		for _, p := range parts {
			if p.Default {
				if want == 0 {
					want = p.OID
				}
				continue
			}
			if (p.From == nil || !row.at.Before(*p.From)) && row.at.Before(*p.To) {
				want = p.OID
				break
			}
		}
		if row.relation != want {
			readOK = false
		}
		// Future dates cannot pass the existing one-hour close rule. The same reader's
		// explicit PERIOD_NOT_CLOSED refusal is observed instead of weakening that rule.
		readOK = partitionReadContains(t, reader, row.at, row.id) && readOK
		if row.at.Add(time.Hour).After(time.Now().Add(-time.Hour)) {
			// The current reader's SQL still reads these physical partitions. Only the
			// HTTP period rule prevents an external positive read before they close.
			ids := auditpartitiontest.GrantLogIDs(t, ctx, st, row.at, row.at.Add(time.Hour), 0, 100)
			readOK = slices.Contains(ids, row.id) && readOK
		}
	}
	if cross {
		ids := partitionReadIDs(t, reader, times[1], times[1].Add(time.Hour), 1)
		readOK = slices.Equal(ids, []int64{written[1].id, written[2].id}) && written[1].relation != written[2].relation && readOK
	}
	// A default partition containing this month's row makes later maintenance refuse atomically.
	heldMonth := end.AddDate(0, 6, 0)
	auditFixtureExec(t, serving, `insert into audit(at,kind,actor,detail) values($1,'launcher_credential.token_login','fixture:held-default','{}')`, heldMonth.AddDate(0, 0, 10))
	beforeCreate := auditpartitiontest.ReadTuples(t, ctx, db)
	beforeParts := auditpartitiontest.Describe(t, ctx, db)
	_, createErr := maintenance.Exec(ctx, `select create_audit_month_partition($1)`, heldMonth)
	var refused *pgconn.PgError
	atomicRefusal := errors.As(createErr, &refused) && refused.Code == "23514" && beforeCreate.Equal(auditpartitiontest.ReadTuples(t, ctx, db)) && slices.Equal(beforeParts, auditpartitiontest.Describe(t, ctx, db))
	if selected["every-partition-refuses"] {
		p := auditpartitiontest.RefusalProblems(t, ctx, db)
		e.judge("every-partition-refuses", caseName, len(p) == 0 && atomicRefusal, "all six mutations refused on every catalog relation; default-content maintenance changes nothing", map[string]any{"problems": p, "atomic_default_refusal": atomicRefusal, "relations": auditpartitiontest.Describe(t, ctx, db)})
	}
	if !selected["partition-runtime-paths"] && !selected["partition-backfill-immutable"] {
		return
	}
	// Seed fresh legacy-shaped NULL-facts rows in history, months, default and later bounds.
	// Their xid/generation defaults remain the real production defaults.
	for i, at := range append([]time.Time{seedTimes[0]}, append(times, laterMonth.AddDate(0, 0, 4))...) {
		auditFixtureExec(t, serving, `insert into audit(at,kind,actor,detail) values($1,'launcher_credential.token_login',$2,'{"host":"devbox"}')`, at, fmt.Sprintf("fixture:backfill-%s-%d", caseName, i))
	}
	frozen := partitionBackfill(t, in, dsn, db)
	winnersKept := partitionFrozenSubset(beforeFacts, frozen)
	mutations := partitionBackfillRefusals(t, db)
	repeated := partitionBackfill(t, in, dsn, db)
	if selected["partition-backfill-immutable"] {
		e.judge("partition-backfill-immutable", caseName, winnersKept && frozen == repeated && len(mutations) == 0, "same real backfill before/after conversion; immutable facts/freeze times; all mutations refused", map[string]any{"existing_winners_unchanged": winnersKept, "repeat_unchanged": frozen == repeated, "mutation_problems": mutations})
	}
	// Start the actual supplied binary after conversion at the same signed public URL.
	// Its ordinary startup exporter drains history, months, default and the later partition.
	bucket := gcstest.ServeGCS(t, archiveTestBucket)
	opened := startBroker(t, brokerOptions{Binary: in.broker, Env: append(append([]string{}, f.env...), "BROKER_AUDIT_EXPORT_BUCKET="+archiveTestBucket, "BROKER_AUDIT_TEST_GCS_URL="+bucket.URL())})
	f.process = opened
	f.front.route(t, opened)
	newSession := f.enroll(t, "partition-after-"+caseName)
	f.request(t, newSession, partitionAuditSecret)
	run := partitionCLIRun(t, f.releaseCommand(t, newSession, partitionAuditSecret))
	if run.exit != 0 {
		t.Fatalf("a broker started after conversion could not release: exit %d", run.exit)
	}
	count := auditCount(t, db, `select count(*) from audit`)
	drained := auditWait(180*time.Second, func() bool {
		return auditCount(t, db, `select count(*) from audit a join audit_export_cursor c using(source_generation) where
		(a.xact_id is null and (c.phase='xid' or a.id<=c.last_id)) or
		(a.xact_id is not null and c.phase='xid' and (a.xact_id,a.id)<=(c.xact_id,c.last_id))`) == count
	})
	identities := partitionArchiveIdentities(t, in, db, bucket)
	var want []string
	rows, err := db.Query(ctx, `select source_generation::text || '/' || id::text from audit order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	want, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(identities)
	if selected["partition-runtime-paths"] {
		e.judge("partition-runtime-paths", caseName, retained && first.stdout == "audit-command-ran" && readOK && drained && slices.Equal(want, identities), "live prepared request connection survives; unchanged writer/reader/backfill/exporter cover all bounds; every source identity once", map[string]any{"live_backend_retained": retained, "read_and_route_checks": readOK, "export_drained": drained, "source_rows": count, "archive_rows": len(identities), "identities_equal": slices.Equal(want, identities), "later_partition": created})
	}
}

type partitionRuntimeRow struct {
	id       int64
	at       time.Time
	relation uint32
}

func partitionLatestRelease(t *testing.T, db *pgx.Conn, enrollment string) partitionRuntimeRow {
	t.Helper()
	var row partitionRuntimeRow
	if err := db.QueryRow(testwait.Context(t), `select id,at,tableoid from audit where kind='grant.used' and enrollment_id=$1 order by xact_id desc,id desc limit 1`, enrollment).Scan(&row.id, &row.at, &row.relation); err != nil {
		t.Fatal(err)
	}
	return row
}

// partitionAt is fixture time assignment before INSERT, not a rewrite of retained history.
// It preserves the timestamp helper's identifier-first step and restores its full SQL definition.
func partitionAt(t *testing.T, db *pgx.Conn, at time.Time, run func()) {
	t.Helper()
	var original string
	if err := db.QueryRow(testwait.Context(t), `select pg_get_functiondef('audit_at()'::regprocedure)`).Scan(&original); err != nil {
		t.Fatal(err)
	}
	defer auditFixtureExec(t, db, original)
	auditFixtureExec(t, db, `create or replace function audit_at() returns timestamptz language plpgsql volatile as $$ begin perform pg_current_xact_id(); return '`+at.UTC().Format(time.RFC3339Nano)+`'::timestamptz; end $$`)
	run()
}

func partitionReadContains(t *testing.T, reader *ciphertest.Client, at time.Time, id int64) bool {
	t.Helper()
	if at.Add(time.Hour).After(time.Now().Add(-time.Hour)) {
		params := url.Values{"since": {at.UTC().Format(time.RFC3339Nano)}, "until": {at.Add(time.Hour).UTC().Format(time.RFC3339Nano)}}
		status, body := reader.UI(t, http.MethodGet, "/v1/grant-log?"+params.Encode(), nil)
		var refusal struct {
			Code string `json:"code"`
		}
		// ciphertest.Client.UI answers the raw body. A body that is no JSON object is no
		// PERIOD_NOT_CLOSED refusal, and is not printed.
		return status == http.StatusBadRequest && json.Unmarshal(body, &refusal) == nil && refusal.Code == "PERIOD_NOT_CLOSED"
	}
	ids := partitionReadIDs(t, reader, at, at.Add(time.Hour), 1)
	if id == 0 {
		return len(ids) > 0
	}
	return slices.Contains(ids, id)
}

func partitionReadIDs(t *testing.T, reader *ciphertest.Client, since, until time.Time, limit int) []int64 {
	t.Helper()
	var result []int64
	for after := int64(0); ; {
		params := url.Values{"since": {since.UTC().Format(time.RFC3339Nano)}, "until": {until.UTC().Format(time.RFC3339Nano)}, "after": {strconv.FormatInt(after, 10)}, "limit": {strconv.Itoa(limit)}}
		status, body := reader.UI(t, http.MethodGet, "/v1/grant-log?"+params.Encode(), nil)
		if status != http.StatusOK {
			t.Fatalf("the actual closed-period reader failed: HTTP %d", status)
		}
		// UI answers the raw page bytes; decode them as the route wrote them.
		var page struct {
			Events []struct {
				ID int64 `json:"id"`
			} `json:"events"`
			Next int64 `json:"next_after"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal("decode the actual grant-log page")
		}
		if len(page.Events) == 0 {
			break
		}
		if page.Next <= after {
			t.Fatal("the current reader did not advance its numeric cursor")
		}
		for _, event := range page.Events {
			result = append(result, event.ID)
		}
		after = page.Next
	}
	return result
}

func partitionBackfill(t *testing.T, in auditInputs, dsn string, db *pgx.Conn) string {
	t.Helper()
	before := auditpartitiontest.ReadTuples(t, testwait.Context(t), db)
	run := partitionCLIRun(t, backfillCommand(t, in.broker, storetest.MigrationURL(t, dsn), nil))
	if run.exit != 0 {
		t.Fatalf("the supplied real backfill command failed: exit %d", run.exit)
	}
	if !before.Equal(auditpartitiontest.ReadTuples(t, testwait.Context(t), db)) {
		t.Fatal("the backfill command changed original audit tuples")
	}
	if missing := auditCount(t, db, `select count(*) from audit a left join audit_facts_backfill b on (b.source_generation,b.audit_id,b.at)=(a.source_generation,a.id,a.at) where a.facts is null and b.audit_id is null`); missing != 0 {
		t.Fatalf("the backfill command left %d eligible rows missing", missing)
	}
	var frozen string
	if err := db.QueryRow(testwait.Context(t), `select coalesce(jsonb_object_agg(source_generation::text || '/' || audit_id::text,to_jsonb(b)),'{}')::text from audit_facts_backfill b`).Scan(&frozen); err != nil {
		t.Fatal(err)
	}
	return frozen
}

func partitionFrozenSubset(before, after string) bool {
	var a, b map[string]json.RawMessage
	if json.Unmarshal([]byte(before), &a) != nil || json.Unmarshal([]byte(after), &b) != nil {
		return false
	}
	for key, value := range a {
		if string(b[key]) != string(value) {
			return false
		}
	}
	return len(a) > 0
}

func partitionBackfillRefusals(t *testing.T, db *pgx.Conn) []string {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var problems []string
	var owner string
	if err := tx.QueryRow(ctx, `select pg_get_userbyid(relowner) from pg_class where oid = 'audit_facts_backfill'::regclass`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "set local role "+pgx.Identifier{owner}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`update audit_facts_backfill set facts='{}'`, `update audit_facts_backfill set frozen_at=now() where false`, `delete from audit_facts_backfill`, `delete from audit_facts_backfill where false`, `truncate audit_facts_backfill`} {
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, mutationErr := sp.Exec(ctx, sql)
		if err := sp.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		var pgErr *pgconn.PgError
		if !errors.As(mutationErr, &pgErr) || pgErr.Code != "23514" {
			problems = append(problems, sql+" was not refused with 23514")
		}
	}
	return problems
}

func partitionArchiveIdentities(t *testing.T, in auditInputs, db *pgx.Conn, bucket *gcstest.GCS) []string {
	t.Helper()
	ctx := testwait.Context(t)
	var generations []string
	rows, err := db.Query(ctx, `select id::text from audit_generations order by id`)
	if err != nil {
		t.Fatal(err)
	}
	generations, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var result []string
	for _, text := range generations {
		generation, err := audit.ParseSourceGeneration(text)
		if err != nil {
			t.Fatal(err)
		}
		cursor := audit.GenerationStart(generation)
		for steps := 0; ; steps++ {
			if steps > 100 {
				t.Fatal("the bounded partition archive chain did not terminate")
			}
			key, err := auditexport.IndexKey(cursor)
			if err != nil {
				t.Fatal(err)
			}
			object, exists := bucket.Inspect(key)
			if !exists {
				break
			}
			run := verify(t, in.broker, standEnv(bucket), "--bucket", archiveTestBucket, "--index", key, "--all-rows")
			if run.exit != 0 {
				t.Fatalf("the real archive verifier failed after partition export: exit %d", run.exit)
			}
			for _, line := range strings.Split(strings.TrimSpace(run.stdout), "\n") {
				if strings.HasPrefix(line, "PASS:") {
					continue
				}
				var witness struct {
					Generation string `json:"source_generation"`
					ID         int64  `json:"audit_id"`
				}
				if json.Unmarshal([]byte(line), &witness) != nil || witness.Generation == "" {
					t.Fatal("the real verifier produced no source identity")
				}
				result = append(result, fmt.Sprintf("%s/%d", witness.Generation, witness.ID))
			}
			next, err := audit.ParseCursor(generation, object.Metadata["end_cursor"])
			if err != nil || next.Compare(cursor) <= 0 {
				t.Fatal("the actual archive chain failed to advance")
			}
			cursor = next
		}
	}
	return result
}
