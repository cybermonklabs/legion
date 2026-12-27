//go:build natslive

package aws_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

type archiveCatalogObject struct {
	Kind, Schema, Name, Definition string
}

type archiveTOCEntry struct {
	Kind, Schema, Name string
	line               string
}

const archiveCatalogSQL = `with objects as (
select 'SCHEMA'::text as kind, '-'::text as schema, n.nspname::text as name,
  coalesce(obj_description(n.oid, 'pg_namespace'), '') as definition
from pg_namespace n where n.nspname !~ '^pg_' and n.nspname <> 'information_schema'
union all
select case c.relkind when 'r' then 'TABLE' when 'p' then 'TABLE' when 'v' then 'VIEW' when 'm' then 'MATERIALIZED VIEW' when 'S' then 'SEQUENCE' when 'i' then 'INDEX' when 'I' then 'INDEX' end,
  n.nspname, c.relname,
  jsonb_build_object('kind', c.relkind, 'persistence', c.relpersistence, 'options', c.reloptions, 'rowsecurity', c.relrowsecurity, 'forcerowsecurity', c.relforcerowsecurity,
    'comment', obj_description(c.oid, 'pg_class'),
    'columns', (select jsonb_agg(jsonb_build_object('name', a.attname, 'type', format_type(a.atttypid,a.atttypmod), 'notnull', a.attnotnull, 'identity', a.attidentity, 'generated', a.attgenerated, 'default', pg_get_expr(ad.adbin, ad.adrelid), 'comment', col_description(c.oid,a.attnum), 'collation', case when a.attcollation = 0 then null else a.attcollation::regcollation::text end) order by a.attnum) from pg_attribute a left join pg_attrdef ad on ad.adrelid = a.attrelid and ad.adnum = a.attnum where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped),
    'constraints', (select jsonb_agg(jsonb_build_object('name', k.conname, 'definition', pg_get_constraintdef(k.oid), 'validated', k.convalidated, 'deferred', k.condeferred, 'deferrable', k.condeferrable) order by k.conname) from pg_constraint k where k.conrelid = c.oid),
    'parents', (select jsonb_agg(i.inhparent::regclass::text order by i.inhseqno) from pg_inherits i where i.inhrelid = c.oid),
    'partition_key', case when c.relkind = 'p' then pg_get_partkeydef(c.oid) else null end,
    'partition_bound', pg_get_expr(c.relpartbound, c.oid),
    'view', case when c.relkind in ('v','m') then pg_get_viewdef(c.oid) else null end,
    'index', case when c.relkind in ('i','I') then pg_get_indexdef(c.oid) else null end,
    'index_state', (select jsonb_build_array(i.indisvalid, i.indisready, i.indislive) from pg_index i where i.indexrelid = c.oid),
    'sequence', (select jsonb_build_array(format_type(s.seqtypid,null),s.seqstart,s.seqincrement,s.seqmax,s.seqmin,s.seqcache,s.seqcycle) from pg_sequence s where s.seqrelid = c.oid))::text
from pg_class c join pg_namespace n on n.oid = c.relnamespace
where c.relkind in ('r','p','v','m','S','i','I') and n.nspname !~ '^pg_' and n.nspname <> 'information_schema'
  and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
  and not exists (select from pg_index i join pg_constraint k on k.conindid = i.indexrelid where i.indexrelid = c.oid and k.contype in ('p','u','x'))
union all
select case p.prokind when 'p' then 'PROCEDURE' when 'a' then 'AGGREGATE' else 'FUNCTION' end,
  n.nspname, p.proname || '(' || oidvectortypes(p.proargtypes) || ')',
  case when p.prokind = 'a' then p.oid::regprocedure::text else pg_get_functiondef(p.oid) end || coalesce(obj_description(p.oid, 'pg_proc'), '')
from pg_proc p join pg_namespace n on n.oid = p.pronamespace
where n.nspname !~ '^pg_' and n.nspname <> 'information_schema'
  and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
union all
select case when t.typtype = 'd' then 'DOMAIN' else 'TYPE' end, n.nspname, t.typname,
  jsonb_build_object('kind', t.typtype, 'base', format_type(t.typbasetype,t.typtypmod), 'notnull', t.typnotnull, 'default', t.typdefault,
    'enum', (select jsonb_agg(e.enumlabel order by e.enumsortorder) from pg_enum e where e.enumtypid = t.oid),
    'attributes', (select jsonb_agg(jsonb_build_array(a.attname,format_type(a.atttypid,a.atttypmod)) order by a.attnum) from pg_attribute a where a.attrelid = t.typrelid and a.attnum > 0 and not a.attisdropped),
    'constraints', (select jsonb_agg(pg_get_constraintdef(k.oid) order by k.conname) from pg_constraint k where k.contypid = t.oid),
    'comment', obj_description(t.oid, 'pg_type'))::text
from pg_type t join pg_namespace n on n.oid = t.typnamespace
where n.nspname !~ '^pg_' and n.nspname <> 'information_schema' and t.typelem = 0
  and (t.typrelid = 0 or exists (select from pg_class c where c.oid = t.typrelid and c.relkind = 'c'))
  and not exists (select from pg_depend d where d.classid = 'pg_type'::regclass and d.objid = t.oid and d.deptype = 'e')
union all
select 'TRIGGER', n.nspname, c.relname || ' ' || t.tgname, pg_get_triggerdef(t.oid) || ' enabled=' || t.tgenabled::text || coalesce(obj_description(t.oid,'pg_trigger'),'')
from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace
where not t.tgisinternal and t.tgparentid = 0 and n.nspname !~ '^pg_' and n.nspname <> 'information_schema'
  and not exists (select from pg_depend d where d.classid = 'pg_trigger'::regclass and d.objid = t.oid and d.deptype = 'e')
union all
select case k.contype when 'f' then 'FK CONSTRAINT' else 'CONSTRAINT' end, n.nspname, c.relname || ' ' || k.conname, pg_get_constraintdef(k.oid)
from pg_constraint k join pg_class c on c.oid = k.conrelid join pg_namespace n on n.oid = c.relnamespace
where (k.contype in ('p','u','x') or k.contype = 'f' and k.conparentid = 0) and n.nspname !~ '^pg_' and n.nspname <> 'information_schema'
  and not exists (select from pg_depend d where d.classid = 'pg_constraint'::regclass and d.objid = k.oid and d.deptype = 'e')
union all
select 'RULE', n.nspname, c.relname || ' ' || r.rulename, pg_get_ruledef(r.oid)
from pg_rewrite r join pg_class c on c.oid = r.ev_class join pg_namespace n on n.oid = c.relnamespace
where r.rulename <> '_RETURN' and n.nspname !~ '^pg_' and n.nspname <> 'information_schema'
  and not exists (select from pg_depend d where d.classid = 'pg_rewrite'::regclass and d.objid = r.oid and d.deptype = 'e')
union all
select 'POLICY', n.nspname, c.relname || ' ' || p.polname,
  jsonb_build_object('command',p.polcmd,'permissive',p.polpermissive,'using',pg_get_expr(p.polqual,p.polrelid),'check',pg_get_expr(p.polwithcheck,p.polrelid),'roles',(select jsonb_agg(case when r = 0 then 'public' else r::regrole::text end order by r::regrole::text) from unnest(p.polroles) r))::text
from pg_policy p join pg_class c on c.oid = p.polrelid join pg_namespace n on n.oid = c.relnamespace
where n.nspname !~ '^pg_' and n.nspname <> 'information_schema'
  and not exists (select from pg_depend d where d.classid = 'pg_policy'::regclass and d.objid = p.oid and d.deptype = 'e')
union all
select 'EXTENSION', '-', e.extname, e.extversion || ':' || n.nspname || ':' || e.extowner::regrole::text || ':' || coalesce(obj_description(e.oid, 'pg_extension'), '')
from pg_extension e join pg_namespace n on n.oid = e.extnamespace where e.extname <> 'plpgsql'
union all
select 'TEXT SEARCH CONFIGURATION', n.nspname, c.cfgname,
  jsonb_build_object('parser',c.cfgparser::regproc::text,'map',(select jsonb_agg(jsonb_build_array(m.maptokentype,m.mapseqno,nd.nspname,d.dictname) order by m.maptokentype,m.mapseqno) from pg_ts_config_map m join pg_ts_dict d on d.oid = m.mapdict join pg_namespace nd on nd.oid = d.dictnamespace where m.mapcfg = c.oid))::text
from pg_ts_config c join pg_namespace n on n.oid = c.cfgnamespace
where n.nspname !~ '^pg_' and n.nspname <> 'information_schema'
  and not exists (select from pg_depend d where d.classid = 'pg_ts_config'::regclass and d.objid = c.oid and d.deptype = 'e')
union all
select 'TABLE DATA', n.nspname, c.relname, ''
from pg_class c join pg_namespace n on n.oid = c.relnamespace
where c.relkind = 'r' and n.nspname !~ '^pg_' and n.nspname <> 'information_schema'
  and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
)
select kind, schema, name, definition from objects order by kind, schema, name`

func archiveCatalog(t *testing.T, d *dataRig, database string) []archiveCatalogObject {
	t.Helper()
	conn := archiveConnect(t, d, database)
	defer conn.Close(context.WithoutCancel(t.Context()))
	_, err := conn.Exec(t.Context(), "set search_path = ''")
	require.NoError(t, err)
	rows, err := conn.Query(t.Context(), archiveCatalogSQL)
	require.NoError(t, err)
	objects, err := pgx.CollectRows(rows, pgx.RowToStructByPos[archiveCatalogObject])
	require.NoError(t, err)
	return objects
}

var archiveTOCLine = regexp.MustCompile(`^\d+; \d+ \d+ (.+)$`)

var archiveTOCKinds = []string{
	"MATERIALIZED VIEW DATA", "MATERIALIZED VIEW", "TEXT SEARCH CONFIGURATION", "TEXT SEARCH DICTIONARY", "TEXT SEARCH TEMPLATE", "TEXT SEARCH PARSER",
	"SEQUENCE OWNED BY", "SEQUENCE SET", "TABLE ATTACH", "INDEX ATTACH", "FK CONSTRAINT", "CHECK CONSTRAINT", "DEFAULT ACL", "TABLE DATA", "ROW SECURITY",
	"SHELL TYPE", "PROCEDURAL LANGUAGE", "FOREIGN DATA WRAPPER", "FOREIGN TABLE", "ACCESS METHOD", "OPERATOR CLASS", "OPERATOR FAMILY", "EVENT TRIGGER",
	"PUBLICATION TABLE", "PUBLICATION", "SUBSCRIPTION", "BLOB METADATA", "BLOBS", "BLOB", "DATABASE PROPERTIES", "DATABASE", "ENCODING", "STDSTRINGS", "SEARCHPATH", "SCHEMA", "EXTENSION", "COMMENT", "SECURITY LABEL", "TYPE", "DOMAIN", "FUNCTION", "PROCEDURE", "AGGREGATE", "OPERATOR", "COLLATION", "CONVERSION", "TABLE", "SEQUENCE", "VIEW", "INDEX", "CONSTRAINT", "TRIGGER", "RULE", "POLICY", "DEFAULT", "ACL", "TRANSFORM", "SERVER", "USER MAPPING", "STATISTICS DATA", "STATISTICS", "CAST",
}

func archiveParseInventory(text string) ([]archiveTOCEntry, error) {
	var entries []archiveTOCEntry
	for _, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		match := archiveTOCLine.FindStringSubmatch(line)
		if match == nil {
			return nil, fmt.Errorf("unreadable archive inventory line %q", line)
		}
		var kind, rest string
		for _, candidate := range archiveTOCKinds {
			if strings.HasPrefix(match[1], candidate+" ") {
				kind, rest = candidate, strings.TrimPrefix(match[1], candidate+" ")
				break
			}
		}
		if kind == "" {
			return nil, fmt.Errorf("unknown archive inventory entry %q", line)
		}
		schema, tail, ok := strings.Cut(rest, " ")
		if !ok {
			return nil, fmt.Errorf("archive inventory entry has no schema/name %q", line)
		}
		at := strings.LastIndexByte(tail, ' ')
		if at < 0 {
			return nil, fmt.Errorf("archive inventory entry has no owner %q", line)
		}
		entries = append(entries, archiveTOCEntry{Kind: kind, Schema: schema, Name: tail[:at], line: line})
	}
	if len(entries) == 0 {
		return nil, errors.New("archive inventory holds no entries")
	}
	return entries, nil
}

func archiveInventory(t *testing.T, d *dataRig, name string) []archiveTOCEntry {
	t.Helper()
	code, out := d.run(t, []string{filepath.Join(d.bin, "pg_restore"), "--list", "/work/s3/" + name}, nil)
	require.Zero(t, code, out)
	entries, err := archiveParseInventory(out)
	require.NoError(t, err)
	return entries
}

func archiveTOCHas(entries []archiveTOCEntry, kind, schema, name string) bool {
	return slices.ContainsFunc(entries, func(entry archiveTOCEntry) bool {
		return entry.Kind == kind && entry.Schema == schema && entry.Name == name
	})
}

func archiveTableCount(entries []archiveTOCEntry) int {
	count := 0
	for _, entry := range entries {
		if entry.Kind == "TABLE DATA" {
			count++
		}
	}
	return count
}

func archiveOmittedEntry(entry archiveTOCEntry) bool {
	return entry.Schema == "-" && (entry.Kind == "EXTENSION" && (entry.Name == "vector" || entry.Name == "pg_textsearch") || entry.Kind == "COMMENT" && (entry.Name == "EXTENSION vector" || entry.Name == "EXTENSION pg_textsearch"))
}

func archiveInventoryComplete(required []archiveCatalogObject, entries []archiveTOCEntry) error {
	var missing []error
	for _, object := range required {
		if object.Kind == "SCHEMA" && object.Name == "public" {
			continue
		}
		if !archiveTOCHas(entries, object.Kind, object.Schema, object.Name) {
			missing = append(missing, fmt.Errorf("archive lacks required source definition %s %s %s", object.Kind, object.Schema, object.Name))
		}
	}
	return errors.Join(missing...)
}

func archiveCompleteness(t *testing.T, d *dataRig, expected archivePrepared) error {
	t.Helper()
	catalog := archiveCatalog(t, d, "dispatch")
	var missing []error
	_, lifecycleErr := archiveDriver(t, d, expected.source, "dispatch", "verify", expected.lifecycle)
	if lifecycleErr != nil {
		missing = append(missing, lifecycleErr)
	}
	for _, object := range expected.required {
		at := slices.IndexFunc(catalog, func(actual archiveCatalogObject) bool {
			return actual.Kind == object.Kind && actual.Schema == object.Schema && actual.Name == object.Name
		})
		if at < 0 {
			missing = append(missing, fmt.Errorf("restored catalog lacks required source definition %s %s %s", object.Kind, object.Schema, object.Name))
		} else {
			reference := slices.IndexFunc(expected.restored.Catalog, func(actual archiveCatalogObject) bool {
				return actual.Kind == object.Kind && actual.Schema == object.Schema && actual.Name == object.Name
			})
			if reference < 0 || catalog[at].Definition != expected.restored.Catalog[reference].Definition {
				missing = append(missing, fmt.Errorf("restored definition differs from the independent source reference for %s %s %s", object.Kind, object.Schema, object.Name))
			}
		}
	}
	if len(catalog) != len(expected.required) {
		missing = append(missing, fmt.Errorf("restored catalog has %d definitions; source requires %d", len(catalog), len(expected.required)))
	}
	return errors.Join(missing...)
}

func archiveRequireComplete(t *testing.T, d *dataRig, expected archivePrepared) {
	t.Helper()
	require.NoError(t, archiveInventoryComplete(expected.required, expected.inventory))
	require.NoError(t, archiveCompleteness(t, d, expected))
	require.NoError(t, archiveSchemaDifference(expected.schema, archiveSchemaDump(t, d, "dispatch")))
}

func archiveRequireFilter(t *testing.T, d *dataRig, source archivePrepared) {
	t.Helper()
	toc := archiveRead(t, filepath.Join(d.root, "tmp/dispatch.toc"))
	list := archiveRead(t, filepath.Join(d.root, "tmp/dispatch.list"))
	entries, err := archiveParseInventory(string(toc))
	require.NoError(t, err)
	filtered, err := archiveParseInventory(string(list))
	require.NoError(t, err)
	var keep []archiveTOCEntry
	var omitted []string
	for _, entry := range entries {
		if archiveOmittedEntry(entry) {
			omitted = append(omitted, entry.Kind+" "+entry.Schema+" "+entry.Name)
		} else {
			keep = append(keep, entry)
		}
	}
	require.Equal(t, keep, filtered, "only administrator-owned extension and comment entries may be omitted")
	require.Len(t, omitted, 4)
	require.True(t, archiveTOCHas(filtered, "EXTENSION", "-", "btree_gin"))
	require.True(t, archiveTOCHas(filtered, "TABLE DATA", "public", "issues"))
	require.Equal(t, source.tables, archiveTableCount(filtered))
	t.Logf("archive_inventory_entries=%d restore_list_entries=%d omitted=%v TABLE_DATA=%d issues_sentinel=true archive_inventory_sha256=%s restore_list_sha256=%s", len(entries), len(filtered), omitted, archiveTableCount(filtered), archiveDigest(toc), archiveDigest(list))
}

type archiveDatabaseState struct {
	Catalog []archiveCatalogObject
	Rows    map[string]string
	Ledger  string
}

func archiveReadState(t *testing.T, d *dataRig, database string) archiveDatabaseState {
	t.Helper()
	state := archiveDatabaseState{Catalog: archiveCatalog(t, d, database), Rows: map[string]string{}}
	conn := archiveConnect(t, d, database)
	defer conn.Close(context.WithoutCancel(t.Context()))
	_, err := conn.Exec(t.Context(), "set search_path = ''; set timezone = 'UTC'; set datestyle = 'ISO, YMD'; set extra_float_digits = 3")
	require.NoError(t, err)
	var reads []string
	for _, object := range state.Catalog {
		name := pgx.Identifier{object.Schema, object.Name}.Sanitize()
		literal := "'" + strings.ReplaceAll(name, "'", "''") + "'"
		switch object.Kind {
		case "TABLE", "MATERIALIZED VIEW":
			reads = append(reads, "select "+literal+", (select coalesce(jsonb_agg(value order by value::text)::text, '[]') from (select to_jsonb(t) as value from only "+name+" t) s)")
		case "SEQUENCE":
			reads = append(reads, "select "+literal+", (select jsonb_build_array(last_value, is_called)::text from "+name+")")
		}
	}
	rows, err := conn.Query(t.Context(), strings.Join(reads, " union all "))
	require.NoError(t, err)
	var name, value string
	_, err = pgx.ForEachRow(rows, []any{&name, &value}, func() error {
		state.Rows[name] = value
		return nil
	})
	require.NoError(t, err)
	require.Len(t, state.Rows, len(reads))
	state.Ledger = state.Rows[pgx.Identifier{"public", "schema_migrations"}.Sanitize()]
	var largeObjects string
	require.NoError(t, conn.QueryRow(t.Context(), "select coalesce(jsonb_agg(jsonb_build_array(oid, encode(lo_get(oid), 'hex')) order by oid)::text, '[]') from pg_largeobject_metadata").Scan(&largeObjects))
	state.Rows["large_objects"] = largeObjects
	require.NotEmpty(t, state.Ledger)
	return state
}

func archiveLogState(t *testing.T, state archiveDatabaseState) {
	t.Helper()
	encoded, err := json.Marshal(state)
	require.NoError(t, err)
	t.Logf("schema_ledger_rows_sha256=%s catalog_objects=%d row_sets=%d ledger_sha256=%s", archiveDigest(encoded), len(state.Catalog), len(state.Rows), archiveDigest([]byte(state.Ledger)))
}
