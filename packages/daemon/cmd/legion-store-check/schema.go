package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

var dumpedKinds = []string{"TABLE", "TABLE DATA", "SEQUENCE", "SEQUENCE OWNED BY", "SEQUENCE SET", "DEFAULT", "CONSTRAINT", "CHECK CONSTRAINT", "FK CONSTRAINT",
	"INDEX", "TRIGGER", "FUNCTION", "VIEW", "TYPE", "SCHEMA", "COMMENT", "ACL", "DEFAULT ACL"}

var refusedKinds = []string{"EXTENSION", "PROCEDURAL LANGUAGE", "FOREIGN DATA WRAPPER", "SERVER", "USER MAPPING", "FOREIGN TABLE", "EVENT TRIGGER", "RULE", "POLICY",
	"ROW SECURITY", "PROCEDURE", "AGGREGATE", "OPERATOR", "OPERATOR CLASS", "OPERATOR FAMILY", "ACCESS METHOD", "CAST", "TRANSFORM", "CONVERSION", "COLLATION", "DOMAIN",
	"MATERIALIZED VIEW", "MATERIALIZED VIEW DATA", "PUBLICATION", "PUBLICATION TABLE", "SUBSCRIPTION", "TEXT SEARCH CONFIGURATION", "TEXT SEARCH DICTIONARY",
	"TEXT SEARCH PARSER", "TEXT SEARCH TEMPLATE", "STATISTICS", "LARGE OBJECT", "BLOB", "BLOBS", "SECURITY LABEL", "SHELL TYPE", "TABLE ATTACH", "INDEX ATTACH"}

var dumpedEntry = regexp.MustCompile(`^[0-9]+; [0-9]+ [0-9]+ (.*)$`)

func kindOfEntry(entry string) (kind string) {
	for _, known := range slices.Concat(dumpedKinds, refusedKinds) {
		if strings.HasPrefix(entry, known+" ") && len(known) > len(kind) {
			kind = known
		}
	}
	return kind
}

func (c *check) readDump(ctx context.Context, dump *privateDump, arguments ...string) (string, error) {
	command := exec.CommandContext(ctx, "pg_restore", append(arguments, dump.path)...)
	command.Env = c.copies.environment()
	var says bytes.Buffer
	command.Stdout = &says
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", unknown("SNAPSHOT_DUMP is no archive that pg_restore reads")
	}
	return says.String(), nil
}

func (c *check) passDump(ctx context.Context, dump *privateDump) (*passedDump, word, error) {
	list, err := c.readDump(ctx, dump, "--list")
	if err != nil {
		return nil, "", err
	}
	var entries []string
	var functions, others strings.Builder
	foreign := map[word]int64{}
	var named []word
	for line := range strings.Lines(list) {
		match := dumpedEntry.FindStringSubmatch(strings.TrimRight(line, "\n"))
		if match == nil {
			continue
		}
		entries = append(entries, match[1])
		switch kind := kindOfEntry(match[1]); {
		case !slices.Contains(dumpedKinds, kind):
			foreign[cmp.Or(word(kind), "of a kind that this check does not know")]++
			named = append(named, dumpedDefinition(kind, match[1]))
		case slices.Contains([]string{"SCHEMA", "TYPE", "FUNCTION"}, kind):
			functions.WriteString(line)
		default:
			others.WriteString(line)
		}
	}
	if err := refuseForeign(foreign); err != nil {
		c.report.findDefinitions(named)
		return nil, "", err
	}
	if err := errors.Join(os.WriteFile(dump.functions(), []byte(functions.String()), 0o600), os.WriteFile(dump.others(), []byte(others.String()), 0o600)); err != nil {
		return nil, "", unknown("the check cannot write beside its copy of the dump")
	}
	var dumped []int64
	if slices.ContainsFunc(entries, func(entry string) bool { return strings.HasPrefix(entry, "TABLE ") }) {
		var err error
		if dumped, err = c.readDumpedVersions(ctx, dump); err != nil {
			return nil, "", err
		}
	}
	should, err := c.referenceObjects(ctx, dumped, madeOutsideMigrations(entries, dumped))
	if err != nil {
		return nil, "", err
	}
	for o := range should {
		c.report.names.builds(o.schema, o.relation, o.name)
	}
	return &passedDump{privateDump: dump, versions: dumped, objects: should},
		say("%d entries, each of a kind that the build makes, and %d versions", len(entries), len(dumped)), nil
}

func dumpedDefinition(kind, entry string) word {
	fields, whole := strings.Split(strings.TrimPrefix(entry, kind+" "), " "), 3
	if slices.Contains([]string{"RULE", "POLICY", "PUBLICATION TABLE"}, kind) {
		whole = 4
	}
	if kind == "" || len(fields) != whole {
		return definition(cmp.Or(strings.ToLower(kind), "object"), onlyInStore)
	}
	return definition(strings.ToLower(kind), onlyInStore, append([]string{strings.TrimPrefix(fields[0], "-")}, fields[1:whole-1]...)...)
}

func refuseForeign(foreign map[word]int64) error {
	if len(foreign) == 0 {
		return nil
	}
	var counted []word
	for _, kind := range slices.Sorted(maps.Keys(foreign)) {
		counted = append(counted, say("%d %s", foreign[kind], kind))
	}
	return unknown("the dump holds objects that the build does not make: %s. Nothing of it was restored. To see them, run on the dump: pg_restore --list", joined(counted, ", "))
}

var versionsHeader = regexp.MustCompile(`^COPY public\.schema_version \((.*)\) FROM stdin;$`)

func (c *check) readDumpedVersions(ctx context.Context, dump *privateDump) (versions []int64, err error) {
	text, err := c.readDump(ctx, dump, "--data-only", "--table=schema_version", "--file=-")
	if err != nil {
		return nil, err
	}
	at := -1
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\n")
		if header := versionsHeader.FindStringSubmatch(line); header != nil {
			at = slices.Index(strings.Split(header[1], ", "), "version")
			continue
		}
		if at < 0 {
			continue
		}
		if line == `\.` {
			break
		}
		fields := strings.Split(line, "\t")
		version, err := strconv.ParseInt(fields[min(at, len(fields)-1)], 10, 64)
		if err != nil {
			return nil, unknown("the dump does not say which schema versions it holds")
		}
		versions = append(versions, version)
	}
	if len(versions) == 0 {
		return nil, unknown("the dump is of no Legion store: it holds no schema versions")
	}
	return versions, nil
}

type defined struct{ kind, schema, relation, name string }

const readObjects = `with own as (select oid, nspname::text as schema from pg_namespace where nspname <> 'information_schema' and nspname not like 'pg\_%'),
rel as (select c.oid, own.schema, c.relname::text as name, c.relkind, c.relpersistence, c.relrowsecurity, c.relforcerowsecurity, c.relispartition, c.reloptions
  from pg_class c join own on own.oid = c.relnamespace)
select kind, schema, relation, name, concat_ws(' ', shape, code) from (
  select 'schema' as kind, schema, '' as relation, '' as name, '' as shape, '' as code from own
  union all select case relkind when 'r' then 'table' when 'S' then 'sequence' when 'v' then 'view' when 'c' then 'type' else 'other relation' end, schema, name, '',
      concat_ws(' ', relpersistence::text, relrowsecurity::text, relforcerowsecurity::text, relispartition::text, reloptions::text,
        (select concat_ws(' ', s.seqtypid::regtype::text, s.seqstart, s.seqincrement, s.seqmax, s.seqmin, s.seqcache, s.seqcycle) from pg_sequence s where s.seqrelid = rel.oid)),
      case when relkind in ('r', 'S', 'c') then '' when relkind in ('v', 'm') then pg_get_viewdef(oid) else 'relkind ' || relkind::text end
    from rel where relkind not in ('i', 'I', 't')
  union all select 'column', rel.schema, rel.name, a.attname::text,
      concat_ws(' ', format_type(a.atttypid, a.atttypmod), a.attnotnull::text, 'identity', a.attidentity::text, 'generated', a.attgenerated::text, a.attcollation::regcollation::text),
      coalesce(pg_get_expr(d.adbin, d.adrelid), '')
    from pg_attribute a join rel on rel.oid = a.attrelid left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
    where a.attnum > 0 and not a.attisdropped and rel.relkind not in ('i', 'I', 't', 'S')
  union all select 'constraint', own.schema, coalesce(rel.name, t.typname::text, ''), c.conname::text,
      concat_ws(' ', c.contype::text, c.convalidated::text, c.condeferrable::text, c.condeferred::text, c.connoinherit::text,
        case when c.contype not in ('c', 'x') then pg_get_constraintdef(c.oid) end),
      case when c.contype in ('c', 'x') then pg_get_constraintdef(c.oid) else '' end
    from pg_constraint c join own on own.oid = c.connamespace left join rel on rel.oid = c.conrelid left join pg_type t on t.oid = c.contypid where c.contype not in ('n', 't')
  union all select 'index', rel.schema, rel.name, i.relname::text,
      concat_ws(' ', x.indisvalid::text, x.indisexclusion::text, pg_get_indexdef(x.indexrelid)),
      concat_ws(' ', pg_get_expr(x.indexprs, x.indrelid), pg_get_expr(x.indpred, x.indrelid))
    from pg_index x join rel on rel.oid = x.indrelid join pg_class i on i.oid = x.indexrelid
  union all select 'trigger', rel.schema, rel.name, t.tgname::text, t.tgenabled::text, pg_get_triggerdef(t.oid)
    from pg_trigger t join rel on rel.oid = t.tgrelid where not t.tgisinternal
  union all select 'rule', rel.schema, rel.name, r.rulename::text, r.ev_enabled::text, pg_get_ruledef(r.oid)
    from pg_rewrite r join rel on rel.oid = r.ev_class where r.rulename <> '_RETURN'
  union all select 'policy', rel.schema, rel.name, p.polname::text, p.polcmd::text,
      concat_ws(' ', 'policy', pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid))
    from pg_policy p join rel on rel.oid = p.polrelid
  union all select 'function', own.schema, '', p.proname || '(' || oidvectortypes(p.proargtypes) || ')', pg_get_function_identity_arguments(p.oid),
      case when p.prokind = 'a' then 'aggregate' else pg_get_functiondef(p.oid) end
    from pg_proc p join own on own.oid = p.pronamespace
  union all select 'type', own.schema, '', t.typname::text,
      concat_ws(' ', t.typtype::text, format_type(t.typbasetype, t.typtypmod), (select string_agg(e.enumlabel, ',' order by e.enumsortorder) from pg_enum e where e.enumtypid = t.oid)),
      case when t.typtype = 'e' then '' when t.typtype = 'd' then coalesce(t.typdefault, '') else 'typtype ' || t.typtype::text end
    from pg_type t join own on own.oid = t.typnamespace where t.typtype <> 'c' and not (t.typcategory = 'A' and t.typelem <> 0)
  union all select 'extension', '', '', extname::text, extversion, 'extension' from pg_extension where extname <> 'plpgsql'
  union all select 'event trigger', '', '', evtname::text, evtevent::text, evtfoid::regproc::text from pg_event_trigger
  union all select 'other object', '', '', other.name, other.catalog, other.catalog from (
    select lanname::text as name, 'language' as catalog, oid from pg_language
    union all select srvname::text, 'server', oid from pg_foreign_server
    union all select fdwname::text, 'foreign data wrapper', oid from pg_foreign_data_wrapper
    union all select oprname::text, 'operator', oid from pg_operator
    union all select opcname::text, 'operator class', oid from pg_opclass
    union all select amname::text, 'access method', oid from pg_am
    union all select conname::text, 'conversion', oid from pg_conversion
    union all select collname::text, 'collation', oid from pg_collation
    union all select pubname::text, 'publication', oid from pg_publication
    union all select stxname::text, 'statistics', oid from pg_statistic_ext
    union all select '', 'cast', oid from pg_cast
    union all select '', 'transform', oid from pg_transform
    union all select '', 'large object', oid from pg_largeobject_metadata
    union all select cfgname::text, 'text search configuration', oid from pg_ts_config
    union all select dictname::text, 'text search dictionary', oid from pg_ts_dict) other where other.oid >= 16384
) objects`

func definitionsOf(ctx context.Context, conn *pgx.Conn) (map[defined][]string, error) {
	rows, err := conn.Query(ctx, readObjects)
	if err != nil {
		return nil, err
	}
	found := map[defined][]string{}
	var o defined
	var text string
	_, err = pgx.ForEachRow(rows, []any{&o.kind, &o.schema, &o.relation, &o.name, &text}, func() error {
		found[o] = append(found[o], text)
		return nil
	})
	for _, texts := range found {
		slices.Sort(texts)
	}
	return found, err
}

const baseReadsSchema = `create table base_merge_read_outcomes (
  outbox_id bigint not null references outbox(id) on delete cascade,
  repo text not null,
  number integer not null,
  outcome text not null check (outcome in ('answered', 'no_answer', 'superseded')),
  primary key (outbox_id, repo, number)
)`

const claimsOverVersion = 20261225235304

func madeOutsideMigrations(entries []string, dumped []int64) (made []string) {
	ended := "retired"
	if slices.Contains(dumped, claimsOverVersion) {
		ended = "over"
	}
	for _, object := range []struct{ entry, sql string }{
		{"TABLE public " + outcomesTable + " ", baseReadsSchema},
		{"INDEX public claims_architect ", "create index claims_architect on claims (tree) with (deduplicate_items = off) where role = 'architect' and not " + ended},
		{"INDEX public claims_release_stopped ", "create index claims_release_stopped on claims (project) with (deduplicate_items = off) where release_stopped"},
	} {
		if slices.ContainsFunc(entries, func(entry string) bool { return strings.HasPrefix(entry, object.entry) }) {
			made = append(made, object.sql)
		}
	}
	return made
}

func (c *check) schema(ctx context.Context, passed *passedDump) (none, word, error) {
	if err := c.copies.create(ctx, definitions, ""); err != nil {
		return none{}, "", err
	}
	conn, err := c.copies.connect(ctx, definitions)
	if err != nil {
		return none{}, "", err
	}
	defer hangUp(ctx, conn)
	for _, part := range []struct {
		whole  bool
		chosen []string
	}{
		{false, []string{"--use-list=" + passed.functions()}},
		{false, []string{"--use-list=" + passed.others(), "--section=pre-data"}},
		{true, []string{"--section=post-data"}},
	} {
		if err := c.copies.load(ctx, definitions, passed, part.chosen...); err != nil {
			return none{}, "", err
		}
		is, err := definitionsOf(ctx, conn)
		if err != nil {
			return none{}, "", err
		}
		if differ := differences(passed.objects, is, part.whole); len(differ) > 0 {
			c.report.findDefinitions(differ)
			return none{}, "", unknown("the dump does not define what the build makes for its schema versions, so no row of it was restored and nothing of the build was run on it")
		}
	}
	return none{}, say("%d objects are those that the build makes for these versions", len(passed.objects)), c.copies.drop(ctx, definitions)
}

func (c *check) referenceObjects(ctx context.Context, dumped []int64, made []string) (map[defined][]string, error) {
	if err := c.copies.create(ctx, reference, ""); err != nil {
		return nil, err
	}
	if len(dumped) > 0 {
		booting := pg.Track(ctx, pg.ClassBoot)
		st, err := c.openCopy(booting, reference)
		if err != nil {
			return nil, err
		}
		_, err = st.PG().Migrate(booting, slices.DeleteFunc(slices.Clone(c.build), func(m migrations.Migration) bool { return !slices.Contains(dumped, int64(m.Version)) }))
		st.Close()
		if err != nil {
			return nil, err
		}
	}
	conn, err := c.copies.connect(ctx, reference)
	if err != nil {
		return nil, err
	}
	defer func() {
		hangUp(ctx, conn)
		_ = c.copies.drop(ctx, reference)
	}()
	for _, sql := range made {
		if _, err := conn.Exec(ctx, sql); err != nil {
			return nil, err
		}
	}
	return definitionsOf(ctx, conn)
}

func differences(build, store map[defined][]string, whole bool) []word {
	differ := only(store, build, onlyInStore)
	for o, texts := range store {
		if made, stands := build[o]; stands && !slices.Equal(made, texts) {
			differ = append(differ, o.line("differs"))
		}
	}
	if whole {
		differ = append(differ, only(build, store, onlyInBuild)...)
	}
	return differ
}

func only(in, other map[defined][]string, state word) (lines []word) {
	lone, relations := maps.Clone(in), map[[2]string]bool{}
	maps.DeleteFunc(lone, func(o defined, _ []string) bool { return other[o] != nil })
	for o := range lone {
		if o.relation != "" && o.name == "" {
			relations[[2]string{o.schema, o.relation}] = true
		}
	}
	for o := range lone {
		if o.name == "" || !relations[[2]string{o.schema, o.relation}] {
			lines = append(lines, o.line(state))
		}
	}
	return lines
}

func (o defined) line(state word) word {
	return definition(o.kind, state, o.schema, o.relation, o.name)
}
