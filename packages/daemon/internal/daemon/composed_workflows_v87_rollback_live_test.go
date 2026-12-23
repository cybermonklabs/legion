//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const pausedV87Predecessor = "7a5969af083f634b7d189a758c6760cabd0dbead"

// v87NoWayBackShapes are the migrations after legion-v28.13.1 whose headers say they carry no way
// back, in version order: the answer loop's seven, the two claims-index migrations, the project
// release's 20261221094715, and main's 20261222161500_dismissed_reviews and
// 20261222212959_terminal_capability_hash. It pins main's one-way migrations as a fixed list, as
// main's own way-back tests do (store's migration_20261217084903_test.go and
// migration_20261221020000_test.go apply those last three by name after their ways back), so a
// migration that comes to carry no way back fails the comparison with this list by name. The
// documented ways back leave each one's schema. The reference is a fresh v28.13.1 schema with
// the fixed definitions those migrations change (v87ExpectedWayBackSchema), and the schema diff
// allows nothing else.
var v87NoWayBackShapes = []int{
	20261202073000, 20261202073001, 20261202073002, 20261202073003, 20261202073004, 20261202073005,
	20261202073007, 20261211045931, 20261212194018, 20261221094715, 20261222161500, 20261222212959,
}

func proveV87EarlyWayBack(t *testing.T, db earlyV87Databases, pausedBefore v87Snapshot) {
	t.Helper()
	old := testdb.Database(t, "legion_v87_schema_reference")
	oldDispatch := testdb.PlainDatabase(t, "dispatch_v87_schema_reference")
	v87Archive(t, "UNATTESTED", "TestComposedWorkflowsSealV87", old, oldDispatch, "", "schema", "v87-rollback-reference.log")
	var fresh earlyV87Seal
	readV87Receipt(t, filepath.Join(composedEvidence(t), "v87-early-schema.json"), &fresh)
	if fresh.Writer != pausedV87Predecessor || !fresh.Complete {
		t.Fatal("fresh v87 schema was not migrated by the exact rollback release")
	}
	base := v87RecordedVersions(t, old)
	if !slices.Equal(base, pausedBefore.Versions) {
		// Independent runs can differ in application order. Membership, not order or the maximum
		// recorded version, selects which migrations the rollback leaves behind.
		a, b := slices.Clone(base), slices.Clone(pausedBefore.Versions)
		slices.Sort(a)
		slices.Sort(b)
		if !slices.Equal(a, b) {
			t.Fatal("writer and fresh v28.13.1 schema disagree about the target release's migration set")
		}
	}
	applied := v87RecordedVersions(t, db.pausedDaemon)
	var selected []int
	for _, version := range applied {
		if !slices.Contains(base, version) {
			selected = append(selected, version)
		}
	}
	if len(selected) == 0 || !slices.Contains(selected, 20261207052831) {
		t.Fatal("v87 did not cross the default-step-runs migration on its early cohort")
	}
	for _, grouped := range []int{20261123050533, 20261125023041, 20261125023100, 20261129151407} {
		if slices.Contains(selected, grouped) {
			t.Fatalf("v87 pinned target unexpectedly crosses a saved-workspace rollback group (%d)", grouped)
		}
	}
	if slices.Contains(selected, 20261204000400) || slices.Contains(selected, 20261201223437) {
		t.Fatal("v87 pinned target unexpectedly requires the supplemental done-by-checks rollback")
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	byVersion := map[int]migrations.Migration{}
	for _, migration := range all {
		byVersion[migration.Version] = migration
	}
	questions := v87RetainedQuestionRecords(t, db.pausedDaemon)
	var executed, retained []int
	for _, version := range selected {
		migration, ok := byVersion[version]
		if !ok {
			t.Fatalf("v87 store holds unembedded migration %d", version)
		}
		block, err := migrations.WayBack(version)
		if errors.Is(err, migrations.ErrNoWayBack) {
			retained = append(retained, version)
			continue
		}
		if err != nil || strings.TrimSpace(block) == "" {
			t.Fatalf("v87 cannot read the documented way back of %s: %v", migration.Name, err)
		}
		v87PSQL(t, db.pausedDaemon, migration.Name+".way-back.sql", strings.ReplaceAll(block, "<PROJECT>", db.project))
		executed = append(executed, version)
	}
	afterWayBack := snapshotV87(t, db.pausedDaemon, db.project)
	assertV87ClaimContinuity(t, pausedBefore.Claims, afterWayBack.Claims, "the ways back")
	composedCapture(t, "v87-after-way-back.json", afterWayBack)
	afterQuestions := v87RetainedQuestionRecords(t, db.pausedDaemon)
	for i := range questions {
		if !bytes.Equal(questions[i], afterQuestions[i]) {
			t.Fatal("v87 way back changed the retained v28-incompatible question or spend records")
		}
	}

	retainedSet := slices.Sorted(slices.Values(retained))
	if !slices.Equal(retainedSet, v87NoWayBackShapes) {
		t.Fatalf("v87 way back left migrations %v with no way back, want exactly %v", retainedSet, v87NoWayBackShapes)
	}
	// The older database under test keeps whatever the documented ways back left, including
	// records; the empty reference is compared with it only after the fixed change of the twelve
	// migrations and sign_off_placeholder, never their SQL as the candidate embeds it.
	want, got := v87ExpectedWayBackSchema(t, v87Schema(t, old)), v87Schema(t, db.pausedDaemon)
	v87SchemaArtifact(t, "v87-expected-way-back-schema.json", want)
	v87SchemaArtifact(t, "v87-observed-way-back-schema.json", got)
	if !slices.Equal(want, got) {
		added, missing := v87SchemaDifference(want, got)
		composedCapture(t, "v87-way-back-schema-diff.json", map[string]any{"unexpected": added, "missing": missing})
		t.Fatalf("v87 way back left %d unexpected and %d missing schema definitions", len(added), len(missing))
	}
	schemaVersions := v87RecordedVersions(t, db.pausedDaemon)
	for _, version := range v87NoWayBackShapes {
		if !slices.Contains(schemaVersions, version) {
			t.Fatalf("v87 way back dropped the recorded version of retained migration %d", version)
		}
	}
	restored := bootV87ReleaseBinary(t, db)
	afterBoot := snapshotV87(t, db.pausedDaemon, db.project)
	composedCapture(t, "v87-after-earlier-boot.json", afterBoot)
	if !slices.Equal(schemaVersions, afterBoot.Versions) {
		t.Fatal("v28.13.1 rewrote the migration membership after way back")
	}
	for _, old := range pausedBefore.Claims {
		if !slices.ContainsFunc(afterBoot.Claims, func(claim v87Claim) bool { return claim.Token == old.Token && claim.Session == old.Session }) {
			t.Fatalf("v87 way back lost the token or session of %s", old.Token)
		}
	}
	var questionCounts [2]int
	for i, records := range questions {
		var rows []json.RawMessage
		if err := json.Unmarshal(records, &rows); err != nil {
			t.Fatal(err)
		}
		questionCounts[i] = len(rows)
	}
	composedCapture(t, "v87-way-back.json", map[string]any{
		"target": restored.Version, "target_sha256": restored.BinarySHA256, "applied_before": applied, "executed": executed,
		"without_way_back": retained, "versions_after": schemaVersions, "pause": db.pause,
		"retained_question_and_spend_counts": questionCounts, "complete": true,
	})
}

func v87RetainedQuestionRecords(t *testing.T, dsn string) [2]json.RawMessage {
	t.Helper()
	conn, err := connectV87Database(t, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var rows [2]json.RawMessage
	if err := conn.QueryRow(t.Context(), `select
		(select coalesce(jsonb_agg(to_jsonb(q) order by id),'[]') from answer_questions q),
		(select coalesce(jsonb_agg(to_jsonb(s) order by project, day),'[]') from answer_spend s)`).Scan(&rows[0], &rows[1]); err != nil {
		t.Fatalf("read retained question and spend rows: %v", err)
	}
	return rows
}

func v87PSQL(t *testing.T, dsn, file, sql string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), file)
	if err := os.WriteFile(path, []byte(sql), 0o600); err != nil {
		t.Fatal(err)
	}
	composedPostgresTool(t, "psql", dsn, "-X", "-v", "ON_ERROR_STOP=1", "-f", path)
}

func v87RecordedVersions(t *testing.T, dsn string) []int {
	t.Helper()
	conn, err := connectV87Database(t, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var versions []int
	if err := conn.QueryRow(t.Context(), `select array_agg(version order by applied_at desc, version desc) from schema_version`).Scan(&versions); err != nil || len(versions) == 0 {
		t.Fatalf("read the actual v87 migration set: %v", err)
	}
	return versions
}

func v87Schema(t *testing.T, dsn string) []string {
	t.Helper()
	conn, err := connectV87Database(t, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	// A timestamptz default prints in the session's time zone, and the fixed definitions
	// (v87NoWayBackAdded) print pull_requests.review_applied_at's in UTC.
	if _, err := conn.Exec(t.Context(), "set timezone to 'UTC'"); err != nil {
		t.Fatalf("read v87 logical schema inventory in UTC: %v", err)
	}
	var defs []string
	if err := conn.QueryRow(t.Context(), `with ns as (select oid, nspname as name from pg_namespace
		where nspname not in ('pg_catalog','information_schema') and nspname not like 'pg_temp_%' and nspname not like 'pg_toast%'),
		relations as (select c.*, ns.name || '.' || c.relname as qname from pg_class c join ns on ns.oid = c.relnamespace),
		defs as (
		select jsonb_build_array('schema', ns.name, n.nspacl) as d from ns join pg_namespace n on n.oid = ns.oid
		union all select jsonb_build_array('relation', qname, relkind, relpersistence, relrowsecurity, relforcerowsecurity, reloptions, relacl,
			pg_get_expr(relpartbound, oid)) from relations
		union all select jsonb_build_array('column', r.qname, a.attname, format_type(a.atttypid,a.atttypmod), a.attnotnull,
			a.attidentity, a.attgenerated, coll.collname, pg_get_expr(d.adbin,d.adrelid)) from relations r join pg_attribute a on a.attrelid = r.oid
			left join pg_attrdef d on d.adrelid = r.oid and d.adnum = a.attnum left join pg_collation coll on coll.oid=a.attcollation
			where a.attnum > 0 and not a.attisdropped and r.relkind not in ('i','I')
		union all select jsonb_build_array('index', r.qname, pg_get_indexdef(r.oid), i.indisvalid, i.indisready, r.reloptions)
			from relations r join pg_index i on i.indexrelid=r.oid
		union all select jsonb_build_array('constraint', r.qname, c.conname, pg_get_constraintdef(c.oid), c.convalidated) from pg_constraint c
			join relations r on c.conrelid = r.oid
		union all select jsonb_build_array('trigger', r.qname, tg.tgname, pg_get_triggerdef(tg.oid), tg.tgenabled)
			from pg_trigger tg join relations r on tg.tgrelid=r.oid where not tg.tgisinternal
		union all select jsonb_build_array('view', qname, pg_get_viewdef(oid)) from relations where relkind in ('v','m')
		union all select jsonb_build_array('function', n.name, p.oid::regprocedure::text, pg_get_functiondef(p.oid)) from pg_proc p join ns n on n.oid=p.pronamespace
			where p.prokind in ('f','p','w')
		union all select jsonb_build_array('type', n.name, t.typname, t.typtype, format_type(t.typbasetype,t.typtypmod),
			t.typnotnull, t.typdefault, (select array_agg(enumlabel order by enumsortorder) from pg_enum where enumtypid=t.oid))
			from pg_type t join ns n on n.oid=t.typnamespace
		union all select jsonb_build_array('domain check', n.name, t.typname, c.conname, pg_get_constraintdef(c.oid), c.convalidated)
			from pg_constraint c join pg_type t on t.oid=c.contypid join ns n on n.oid=t.typnamespace
		union all select jsonb_build_array('rule', r.qname, w.rulename, w.ev_enabled, pg_get_ruledef(w.oid)) from pg_rewrite w
			join relations r on r.oid=w.ev_class
		union all select jsonb_build_array('sequence', r.qname, format_type(s.seqtypid,null), s.seqstart, s.seqincrement, s.seqmax, s.seqmin, s.seqcache, s.seqcycle)
			from pg_sequence s join relations r on r.oid = s.seqrelid
		union all select jsonb_build_array('extension', e.extname, e.extversion, n.name) from pg_extension e join ns n on n.oid=e.extnamespace
		union all select jsonb_build_array('policy', r.qname, p.polname, p.polcmd, p.polpermissive,
			pg_get_expr(p.polqual,p.polrelid), pg_get_expr(p.polwithcheck,p.polrelid), p.polroles) from pg_policy p join relations r on r.oid=p.polrelid
		) select array_agg(d::text order by d::text collate "C") from defs`).Scan(&defs); err != nil || len(defs) == 0 {
		t.Fatalf("read v87 logical schema inventory: %v", err)
	}
	return defs
}

func v87SchemaDifference(want, got []string) (added, missing []string) {
	wanted, observed := map[string]bool{}, map[string]bool{}
	for _, item := range want {
		wanted[item] = true
	}
	for _, item := range got {
		observed[item] = true
		if !wanted[item] {
			added = append(added, item)
		}
	}
	for _, item := range want {
		if !observed[item] {
			missing = append(missing, item)
		}
	}
	return added, missing
}
