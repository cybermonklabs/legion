package main

import (
	"bytes"
	"cmp"
	"context"
	"maps"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

var dumpedKinds = []string{"TABLE", "TABLE DATA", "SEQUENCE", "SEQUENCE OWNED BY", "SEQUENCE SET", "DEFAULT", "CONSTRAINT", "CHECK CONSTRAINT", "FK CONSTRAINT",
	"INDEX", "TRIGGER", "FUNCTION", "VIEW", "TYPE", "SCHEMA", "COMMENT", "ACL", "DEFAULT ACL"}

var refusedKinds = []string{"EXTENSION", "PROCEDURAL LANGUAGE", "FOREIGN DATA WRAPPER", "SERVER", "USER MAPPING", "FOREIGN TABLE", "EVENT TRIGGER", "RULE", "POLICY",
	"ROW SECURITY", "PROCEDURE", "AGGREGATE", "OPERATOR", "OPERATOR CLASS", "OPERATOR FAMILY", "ACCESS METHOD", "CAST", "TRANSFORM", "CONVERSION", "COLLATION", "DOMAIN",
	"MATERIALIZED VIEW", "MATERIALIZED VIEW DATA", "PUBLICATION", "PUBLICATION TABLE", "SUBSCRIPTION", "TEXT SEARCH CONFIGURATION", "TEXT SEARCH DICTIONARY",
	"TEXT SEARCH PARSER", "TEXT SEARCH TEMPLATE", "STATISTICS", "LARGE OBJECT", "BLOB", "BLOBS", "SECURITY LABEL", "SHELL TYPE", "TABLE ATTACH", "INDEX ATTACH"}

var dumpedEntry = regexp.MustCompile(`^[0-9]+; [0-9]+ [0-9]+ (.*)$`)

var dumpedCode = map[string]struct {
	made    string
	pattern *regexp.Regexp
}{
	"FUNCTION": {"function", regexp.MustCompile(`^public ()([A-Za-z0-9_]+)\(.*\) \S+$`)},
	"TRIGGER":  {"trigger", regexp.MustCompile(`^public ([A-Za-z0-9_]+) ([A-Za-z0-9_]+) \S+$`)},
	"VIEW":     {"view", regexp.MustCompile(`^public ([A-Za-z0-9_]+)() \S+$`)},
	"TYPE":     {"type", regexp.MustCompile(`^public ()([A-Za-z0-9_]+) \S+$`)},
}

func kindOfEntry(entry string) (kind, rest string) {
	for _, known := range slices.Concat(dumpedKinds, refusedKinds) {
		if after, is := strings.CutPrefix(entry, known+" "); is && len(known) > len(kind) {
			kind, rest = known, after
		}
	}
	return kind, rest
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
	for line := range strings.Lines(list) {
		if match := dumpedEntry.FindStringSubmatch(strings.TrimRight(line, "\n")); match != nil {
			entries = append(entries, match[1])
		}
	}
	foreign := map[word]int64{}
	for _, entry := range entries {
		if kind, _ := kindOfEntry(entry); !slices.Contains(dumpedKinds, kind) {
			foreign[cmp.Or(word(kind), "of a kind that this check does not know")]++
		}
	}
	dumped, err := c.readDumpedVersions(ctx, dump)
	if err != nil {
		return nil, "", cmp.Or(refuseForeign(foreign), err)
	}
	baseReads := slices.ContainsFunc(entries, func(entry string) bool { return strings.HasPrefix(entry, "TABLE public "+outcomesTable+" ") })
	should, err := c.referenceObjects(ctx, dumped, baseReads)
	if err != nil {
		return nil, "", cmp.Or(refuseForeign(foreign), err)
	}
	made := map[[3]string]bool{}
	for _, o := range should {
		c.report.names.builds(o.schema, o.relation, o.name)
		made[[3]string{o.kind, o.relation, o.name}] = true
	}
	for _, entry := range entries {
		kind, rest := kindOfEntry(entry)
		if code, is := dumpedCode[kind]; is {
			if name := code.pattern.FindStringSubmatch(rest); name == nil || !made[[3]string{code.made, name[1], name[2]}] && !made[[3]string{code.made, name[2], ""}] {
				foreign[word(kind)]++
			}
		}
	}
	if err := refuseForeign(foreign); err != nil {
		return nil, "", err
	}
	return &passedDump{path: dump.path, versions: dumped, objects: should},
		say("%d entries, each of a kind and with code that the build makes for its %d versions", len(entries), len(dumped)), nil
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

type object struct {
	kind, schema, relation, name, shape, code string
}

func (o object) identity() [4]string { return [4]string{o.kind, o.schema, o.relation, o.name} }

func (o object) runs() bool {
	if o.kind != "column" {
		return o.code != ""
	}
	quoted := false
	for _, char := range o.code {
		switch {
		case char == '\'':
			quoted = !quoted
		case char == '(' && !quoted:
			return true
		}
	}
	return false
}

const readObjects = `with own as (select oid, nspname::text as schema from pg_namespace where nspname <> 'information_schema' and nspname not like 'pg\_%'),
rel as (select c.oid, own.schema, c.relname::text as name, c.relkind, c.relpersistence, c.relrowsecurity, c.relforcerowsecurity, c.relispartition, c.reloptions
  from pg_class c join own on own.oid = c.relnamespace)
select kind, schema, relation, name, shape, code from (
  select 'schema' as kind, schema, '' as relation, '' as name, '' as shape, '' as code from own
  union all select case relkind when 'r' then 'table' when 'S' then 'sequence' when 'v' then 'view' when 'c' then 'type' else 'other relation' end, schema, name, '',
      concat_ws(' ', relpersistence::text, relrowsecurity::text, relforcerowsecurity::text, relispartition::text, reloptions::text),
      case when relkind in ('r', 'S', 'c') then '' when relkind in ('v', 'm') then pg_get_viewdef(oid) else 'relkind ' || relkind::text end
    from rel where relkind not in ('i', 'I', 't')
  union all select 'sequence', rel.schema, rel.name, 'its numbers',
      concat_ws(' ', s.seqtypid::regtype::text, s.seqstart, s.seqincrement, s.seqmax, s.seqmin, s.seqcache, s.seqcycle), ''
    from pg_sequence s join rel on rel.oid = s.seqrelid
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
  union all select 'function', own.schema, '', p.proname::text, pg_get_function_identity_arguments(p.oid),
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

func objectsOf(ctx context.Context, conn *pgx.Conn) ([]object, error) {
	rows, err := conn.Query(ctx, readObjects)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (o object, err error) {
		return o, row.Scan(&o.kind, &o.schema, &o.relation, &o.name, &o.shape, &o.code)
	})
}

const baseReadsSchema = `create table base_merge_read_outcomes (
  outbox_id bigint not null references outbox(id) on delete cascade,
  repo text not null,
  number integer not null,
  outcome text not null check (outcome in ('answered', 'no_answer', 'superseded')),
  primary key (outbox_id, repo, number)
)`

func (c *check) schema(ctx context.Context, passed *passedDump) (none, word, error) {
	stored, err := c.copies.connect(ctx, untouched)
	if err != nil {
		return none{}, "", err
	}
	defer hangUp(ctx, stored)
	is, err := objectsOf(ctx, stored)
	if err != nil {
		return none{}, "", err
	}
	if code := c.compareObjects(passed.objects, is); code > 0 {
		return none{}, "", unknown("the restored store holds objects that the build does not make, and %d of them hold code. Nothing of the build was run on it", code)
	}
	return none{}, say("%d objects compared with those that %d of the build's migrations make", len(is), len(c.build)-len(c.pending)), nil
}

func (c *check) referenceObjects(ctx context.Context, dumped []int64, baseReads bool) ([]object, error) {
	if err := c.copies.create(ctx, reference, ""); err != nil {
		return nil, err
	}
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
	conn, err := c.copies.connect(ctx, reference)
	if err != nil {
		return nil, err
	}
	defer func() {
		hangUp(ctx, conn)
		_ = c.copies.drop(ctx, reference)
	}()
	if baseReads {
		if _, err := conn.Exec(ctx, baseReadsSchema); err != nil {
			return nil, err
		}
	}
	return objectsOf(ctx, conn)
}

func (c *check) compareObjects(should, is []object) (code int) {
	wanted, held := map[[4]string][]object{}, map[[4]string][]object{}
	for _, o := range should {
		wanted[o.identity()] = append(wanted[o.identity()], o)
	}
	for _, o := range is {
		held[o.identity()] = append(held[o.identity()], o)
	}
	differ := map[[2]string][]word{}
	add := func(state string, o object) {
		differ[[2]string{o.kind, state}] = append(differ[[2]string{o.kind, state}], c.objectName(o))
	}
	for _, o := range is {
		if slices.Contains(wanted[o.identity()], o) {
			continue
		}
		if o.runs() {
			code++
		}
		if len(wanted[o.identity()]) == 0 {
			add("beside", o)
		} else {
			add("otherwise", o)
		}
	}
	for _, o := range should {
		if len(held[o.identity()]) == 0 {
			add("missing", o)
		}
	}
	for _, at := range slices.SortedFunc(maps.Keys(differ), func(a, b [2]string) int { return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1])) }) {
		kind, named := word(at[0]), shown(slices.Sorted(slices.Values(differ[at])))
		switch at[1] {
		case "beside":
			c.report.find(nil, "the store holds %d %s(s) that its schema versions do not make: %s", len(differ[at]), kind, named)
		case "otherwise":
			c.report.find(nil, "the store defines %d %s(s) otherwise than its schema versions: %s", len(differ[at]), kind, named)
		default:
			c.report.find(nil, "the store lacks %d %s(s) that its schema versions make: %s", len(differ[at]), kind, named)
		}
	}
	return code
}

var namedAs = map[string]string{"column": "column", "constraint": "constraint", "index": "relation", "trigger": "trigger", "rule": "trigger", "policy": "trigger",
	"function": "function", "type": "type"}

func (c *check) objectName(o object) word {
	n := &c.report.names
	at := word("")
	switch {
	case o.kind == "schema":
		return n.identifier("schema", o.schema)
	case o.relation != "":
		at = n.relation(o.schema, o.relation)
	}
	switch {
	case o.name == "":
		return cmp.Or(at, "(no name)")
	case o.kind == "sequence":
		return at
	}
	name := n.identifier(cmp.Or(namedAs[o.kind], "other"), o.name)
	if at == "" {
		return name
	}
	return at + "." + name
}
