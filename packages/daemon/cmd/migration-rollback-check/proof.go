//go:build cgo

package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const replayRecordManifest = ".rollback-record-proofs.json"

// recordProof names a record whose migration the replay must show changes nothing in the schema of
// the previous release: check makes one for each record with replayProvesNoSchemaChange that accepts
// a candidate migration, replayMigrations writes them beside the candidate migrations, and the
// applier proves each on every previous-release template it migrates, before it applies any
// candidate migration.
type recordProof struct {
	Version    int
	Migration  string
	FileSHA256 string
	Previous   string
	path       string
}

// schemaObject is one object of a database's schema as readSchema reads it: its kind, its name, and
// a definition that differs whenever the object does.
type schemaObject struct{ kind, name, definition string }

// readSchema is readCatalogSchema; a test replaces it to make the read fail.
var readSchema = readCatalogSchema

// errProofRolledBack ends the proof's transaction, so that it rolls back what the migration did.
var errProofRolledBack = errors.New("the record proof rolls back its transaction")

var (
	commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	replayProof   = regexp.MustCompile(`^record ([1-9][0-9]*): its migration changed nothing in the schema of previous release ([0-9a-f]{40}) \([0-9]+ objects read\)$`)
)

func writeRecordProofs(dir string, proofs []recordProof) error {
	manifest, err := json.Marshal(append([]recordProof{}, proofs...))
	if err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, replayRecordManifest), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create record proofs for rollback replay: %w", err)
	}
	_, err = file.Write(manifest)
	if err := errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("write record proofs for rollback replay: %w", err)
	}
	return nil
}

// readRecordProofs reads the proofs that replayMigrations wrote. The applier runs only under the
// replay, which always writes them, so a missing or malformed file fails the replay.
func readRecordProofs(dir string) ([]recordProof, error) {
	data, err := os.ReadFile(filepath.Join(dir, replayRecordManifest))
	if err != nil {
		return nil, fmt.Errorf("read record proofs for rollback replay: %w", err)
	}
	var proofs []recordProof
	if err := json.Unmarshal(data, &proofs); err != nil {
		return nil, fmt.Errorf("read record proofs for rollback replay: %w", err)
	}
	for _, proof := range proofs {
		if proof.Version < 1 || proof.Migration == "" || proof.Migration != filepath.Base(proof.Migration) ||
			!sha256Pattern.MatchString(proof.FileSHA256) || !commitPattern.MatchString(proof.Previous) {
			return nil, fmt.Errorf("read record proofs for rollback replay: malformed proof %+v", proof)
		}
	}
	return proofs, nil
}

// proveRecords proves each record on the template, as proveRecord does, with the candidate's file of
// the record's migration.
func proveRecords(ctx context.Context, out io.Writer, pool *pg.Pool, proofs []recordProof, all []migrations.Migration) error {
	for _, proof := range proofs {
		i := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Name == proof.Migration })
		if i < 0 {
			return proof.unproved(errors.New("the candidate has no such migration"))
		}
		if err := proveRecord(ctx, out, pool, proof, all[i].SQL); err != nil {
			return err
		}
	}
	return nil
}

func (proof recordProof) unproved(err error) error {
	return fmt.Errorf("record %d does not accept migration %s: the replay could not prove that it changes nothing in the schema of previous release %s: %w",
		proof.Version, proof.Migration, proof.Previous, err)
}

// proveRecord applies the record's migration alone to the database in one transaction, reads the
// schema before and after it, and rolls the transaction back. It fails where the schemas differ,
// naming each object that differs, and where it cannot read either, apply the migration or roll it
// back; else it prints that the migration changed nothing in the schema of the previous release.
func proveRecord(ctx context.Context, out io.Writer, pool *pg.Pool, proof recordProof, sql string) error {
	sum := sha256.Sum256([]byte(sql))
	if got := hex.EncodeToString(sum[:]); got != proof.FileSHA256 {
		return proof.unproved(fmt.Errorf("its SHA-256 at the candidate is %s, the record's is %s", got, proof.FileSHA256))
	}
	ctx = pg.InClass(ctx, pg.ClassBoot)
	session, err := pool.Session(ctx)
	if err != nil {
		return proof.unproved(err)
	}
	defer session.Release(ctx)
	var before, after []schemaObject
	err = session.MigrateUngated(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
		var err error
		if before, err = readSchema(ctx, tx); err != nil {
			return fmt.Errorf("read the schema before the migration: %w", err)
		}
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("apply the migration: %w", err)
		}
		if after, err = readSchema(ctx, tx); err != nil {
			return fmt.Errorf("read the schema after the migration: %w", err)
		}
		return errProofRolledBack
	})
	switch {
	case err == nil:
		return proof.unproved(errors.New("its transaction committed"))
	case !errors.Is(err, errProofRolledBack):
		return proof.unproved(err)
	case len(before) == 0:
		return proof.unproved(errors.New("the schema read before the migration holds no object"))
	}
	if changes := schemaChanges(before, after); len(changes) > 0 {
		return fmt.Errorf("record %d does not accept migration %s: it changed the schema of previous release %s:\n%s",
			proof.Version, proof.Migration, proof.Previous, strings.Join(changes, "\n"))
	}
	fmt.Fprintf(out, "record %d: its migration changed nothing in the schema of previous release %s (%d objects read)\n", proof.Version, proof.Previous, len(before))
	return nil
}

// schemaChanges names each object that after adds, removes or defines otherwise than before, one
// line each, sorted by kind and name.
func schemaChanges(before, after []schemaObject) []string {
	type key struct{ kind, name string }
	index := func(objects []schemaObject) map[key]string {
		grouped := map[key][]string{}
		for _, object := range objects {
			k := key{object.kind, object.name}
			grouped[k] = append(grouped[k], object.definition)
		}
		definitions := make(map[key]string, len(grouped))
		for k, all := range grouped {
			slices.Sort(all)
			definitions[k] = strings.Join(all, "\x00")
		}
		return definitions
	}
	old, next := index(before), index(after)
	keys := slices.Collect(maps.Keys(old))
	for k := range next {
		if _, found := old[k]; !found {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b key) int { return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.name, b.name)) })
	var changes []string
	for _, k := range keys {
		was, had := old[k]
		is, has := next[k]
		verb := ""
		switch {
		case !had:
			verb = "added"
		case !has:
			verb = "removed"
		case was != is:
			verb = "changed"
		default:
			continue
		}
		object := k.name
		if k.kind != "" {
			object = k.kind + " " + k.name
		}
		changes = append(changes, "  "+verb+" "+object)
	}
	return changes
}

// readCatalogSchema reads the schema of the database from its catalogs, as catalogSchema says, and
// the search path. It reads with the search path set to pg_catalog alone, so that no object of the
// database takes the place of a catalog, function or operator the read names and each definition
// names objects the same way before and after the migration; then it sets the path back.
func readCatalogSchema(ctx context.Context, tx *pg.MigrationTx) ([]schemaObject, error) {
	var path string
	if err := tx.QueryRow(ctx, "select pg_catalog.current_setting('search_path')").Scan(&path); err != nil {
		return nil, fmt.Errorf("read the search path: %w", err)
	}
	if _, err := tx.Exec(ctx, "select pg_catalog.set_config('search_path', 'pg_catalog, pg_temp', true)"); err != nil {
		return nil, fmt.Errorf("set the search path for the schema read: %w", err)
	}
	objects, err := readCatalogObjects(ctx, tx)
	if _, restore := tx.Exec(ctx, "select pg_catalog.set_config('search_path', $1, true)", path); restore != nil {
		err = errors.Join(err, fmt.Errorf("set the search path back to %q: %w", path, restore))
	}
	if err != nil {
		return nil, err
	}
	return append(objects, schemaObject{"setting", "search_path", path}), nil
}

func readCatalogObjects(ctx context.Context, tx *pg.MigrationTx) ([]schemaObject, error) {
	rows, err := tx.Query(ctx, catalogSchema)
	if err != nil {
		return nil, fmt.Errorf("read the catalogs: %w", err)
	}
	defer rows.Close()
	var objects []schemaObject
	for rows.Next() {
		var object schemaObject
		if err := rows.Scan(&object.kind, &object.name, &object.definition); err != nil {
			return nil, fmt.Errorf("read the catalogs: %w", err)
		}
		objects = append(objects, object)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the catalogs: %w", err)
	}
	return objects, nil
}

// schemaCatalogs are the catalogs of objects that the named kinds of catalogSchema do not read. It
// reads each of their rows that the database made, with an OID of at least 16384, PostgreSQL's
// FirstNormalObjectId, by pg_describe_object's name and the row's text.
var schemaCatalogs = []string{
	"pg_am", "pg_amop", "pg_amproc", "pg_cast", "pg_collation", "pg_conversion", "pg_default_acl",
	"pg_foreign_data_wrapper", "pg_foreign_server", "pg_language", "pg_opclass", "pg_operator", "pg_opfamily",
	"pg_publication", "pg_publication_rel", "pg_statistic_ext", "pg_transform", "pg_ts_config", "pg_ts_dict",
	"pg_ts_parser", "pg_ts_template", "pg_user_mapping",
}

// catalogSchema reads, as rows of kind, name and definition, each schema other than pg_catalog,
// information_schema and PostgreSQL's other pg_ schemas, and in those schemas each relation with its
// owner, privileges, options, partition bound and key, parents, view query and sequence parameters;
// each column with its type, NOT NULL, default, identity, generated expression, collation, privileges
// and place; each index by pg_get_indexdef and state; each table and domain constraint by
// pg_get_constraintdef; each trigger, internal or not, by pg_get_triggerdef and tgenabled; each
// function by pg_get_functiondef, or an aggregate by its pg_aggregate row, with owner and privileges;
// each type other than a relation's row type or an array type; each policy and rule; then each event
// trigger, extension, comment on an object the database made, setting of this database, and each row
// the database made in schemaCatalogs.
var catalogSchema = `
with ns as (
  select oid, nspname from pg_namespace where nspname <> 'information_schema' and nspname !~ '^pg_'
)
select 'schema'::text, format('%I', ns.nspname), row(pg_get_userbyid(n.nspowner), n.nspacl)::text
  from ns join pg_namespace n on n.oid = ns.oid
union all
select 'relation', format('%I.%I', ns.nspname, c.relname),
  row(c.relkind, c.relpersistence, pg_get_userbyid(c.relowner), c.relacl, c.reloptions, c.relrowsecurity,
      c.relforcerowsecurity, c.relreplident, c.relispartition, pg_get_expr(c.relpartbound, c.oid),
      case when c.relkind = 'p' then pg_get_partkeydef(c.oid) end,
      case when c.relkind in ('v', 'm') then pg_get_viewdef(c.oid) end,
      (select am.amname from pg_am am where am.oid = c.relam),
      (select string_agg(format('%I.%I', pn.nspname, p.relname), ',' order by i.inhseqno)
         from pg_inherits i join pg_class p on p.oid = i.inhparent join pg_namespace pn on pn.oid = p.relnamespace
        where i.inhrelid = c.oid),
      (select s::text from pg_sequence s where s.seqrelid = c.oid))::text
  from pg_class c join ns on ns.oid = c.relnamespace
 where c.relkind not in ('i', 'I', 't')
union all
select 'column', format('%I.%I.%I', ns.nspname, c.relname, a.attname),
  row(format_type(a.atttypid, a.atttypmod), a.attnotnull, pg_get_expr(d.adbin, d.adrelid), a.attidentity,
      a.attgenerated, (select format('%I.%I', cn.nspname, co.collname)
                         from pg_collation co join pg_namespace cn on cn.oid = co.collnamespace where co.oid = a.attcollation),
      a.attacl, a.attoptions, a.attfdwoptions, a.attnum, a.attislocal, a.attinhcount, a.attstorage, a.attcompression)::text
  from pg_attribute a join pg_class c on c.oid = a.attrelid join ns on ns.oid = c.relnamespace
  left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
 where a.attnum > 0 and not a.attisdropped and c.relkind not in ('i', 'I', 't')
union all
select 'index', format('%I.%I', ns.nspname, c.relname),
  row(pg_get_indexdef(x.indexrelid), x.indisvalid, x.indisready, x.indislive, x.indisclustered, x.indisreplident, c.reltablespace)::text
  from pg_index x join pg_class c on c.oid = x.indexrelid join ns on ns.oid = c.relnamespace
union all
select case when co.contypid <> 0 then 'domain constraint' else 'constraint' end,
  format('%I.%I.%I', ns.nspname, coalesce(r.relname, t.typname), co.conname),
  row(co.contype, case when co.contype = 'n' then co.conkey::text else pg_get_constraintdef(co.oid) end,
      co.convalidated, co.conislocal, co.coninhcount, co.connoinherit)::text
  from pg_constraint co join ns on ns.oid = co.connamespace
  left join pg_class r on r.oid = co.conrelid left join pg_type t on t.oid = co.contypid
union all
select case when tg.tgisinternal then 'internal trigger' else 'trigger' end,
  format('%I.%I.%I', ns.nspname, c.relname, tg.tgname), row(pg_get_triggerdef(tg.oid), tg.tgenabled)::text
  from pg_trigger tg join pg_class c on c.oid = tg.tgrelid join ns on ns.oid = c.relnamespace
union all
select 'function', format('%I.%I(%s)', ns.nspname, p.proname, pg_get_function_identity_arguments(p.oid)),
  row(p.prokind, case when p.prokind = 'a' then (select g::text from pg_aggregate g where g.aggfnoid = p.oid)
                      else pg_get_functiondef(p.oid) end,
      pg_get_userbyid(p.proowner), p.proacl)::text
  from pg_proc p join ns on ns.oid = p.pronamespace
union all
select 'type', format('%I.%I', ns.nspname, t.typname),
  row(t.typtype, pg_get_userbyid(t.typowner), t.typacl, format_type(t.typbasetype, t.typtypmod), t.typnotnull,
      t.typdefault, t.typcollation, t.typinput::text, t.typoutput::text, t.typlen, t.typalign, t.typstorage,
      (select string_agg(e.enumlabel, ',' order by e.enumsortorder) from pg_enum e where e.enumtypid = t.oid),
      (select rg::text from pg_range rg where rg.rngtypid = t.oid))::text
  from pg_type t join ns on ns.oid = t.typnamespace
 where t.typtype <> 'c' and not exists (select from pg_type e where e.typarray = t.oid)
union all
select 'policy', format('%I.%I.%I', ns.nspname, c.relname, pol.polname),
  row(pol.polcmd, pol.polpermissive, pol.polroles, pg_get_expr(pol.polqual, pol.polrelid),
      pg_get_expr(pol.polwithcheck, pol.polrelid))::text
  from pg_policy pol join pg_class c on c.oid = pol.polrelid join ns on ns.oid = c.relnamespace
union all
select 'rule', format('%I.%I.%I', ns.nspname, c.relname, ru.rulename), row(pg_get_ruledef(ru.oid), ru.ev_enabled)::text
  from pg_rewrite ru join pg_class c on c.oid = ru.ev_class join ns on ns.oid = c.relnamespace
union all
select 'event trigger', format('%I', et.evtname),
  row(et.evtevent, et.evtfoid::regprocedure::text, et.evtenabled, et.evttags, pg_get_userbyid(et.evtowner))::text
  from pg_event_trigger et
union all
select 'extension', format('%I', x.extname),
  row(x.extversion, x.extnamespace::regnamespace::text, x.extrelocatable, x.extconfig, x.extcondition)::text
  from pg_extension x
union all
select 'comment on', coalesce(pg_describe_object(d.classoid, d.objoid, d.objsubid), d.classoid || '/' || d.objoid || '/' || d.objsubid),
  d.description
  from pg_description d where d.objoid >= 16384
union all
select 'database setting', case when s.setrole = 0 then 'for every role' else 'for role ' || pg_get_userbyid(s.setrole) end,
  s.setconfig::text
  from pg_db_role_setting s where s.setdatabase = (select oid from pg_database where datname = current_database())
` + catalogRows()

func catalogRows() string {
	var rows strings.Builder
	for _, catalog := range schemaCatalogs {
		fmt.Fprintf(&rows, "union all\nselect '', coalesce(pg_describe_object('%[1]s'::regclass, o.oid, 0), '%[1]s ' || o.oid), o::text\n  from %[1]s o where o.oid >= 16384\n", catalog)
	}
	return rows.String()
}

type provedRecord struct {
	version  int
	previous string
}

func readProofLine(line string) (provedRecord, bool) {
	match := replayProof.FindStringSubmatch(line)
	if match == nil {
		return provedRecord{}, false
	}
	version, err := strconv.Atoi(match[1])
	if err != nil {
		return provedRecord{}, false
	}
	return provedRecord{version: version, previous: match[2]}, true
}

// proved requires, for each record proof, that each candidate-migrated template of the run printed
// the applier's line that the record's migration changed nothing in the schema of the check's
// previous release, and that no other template did. A run with no template proves nothing.
func (suite replaySuite) proved(out io.Writer, proofs []recordProof) error {
	templates := 0
	for _, count := range suite.templates() {
		templates += count
	}
	var problems []error
	for _, proof := range proofs {
		proved := 0
		for _, test := range slices.Concat(slices.Collect(maps.Values(suite.cases)), slices.Collect(maps.Values(suite.packages))) {
			for _, line := range test.proofs {
				if line.version == proof.Version && line.previous == proof.Previous {
					proved++
				}
			}
		}
		if templates == 0 || proved != templates {
			problems = append(problems, fmt.Errorf("record %d: the replay proved on %d of %d candidate-migrated templates that migration %s changes nothing in the schema of previous release %s",
				proof.Version, proved, templates, proof.Migration, proof.Previous))
			continue
		}
		fmt.Fprintf(out, "record %d: each of %d candidate-migrated templates proved that migration %s changes nothing in the schema of previous release %s\n",
			proof.Version, templates, proof.Migration, proof.Previous)
	}
	return errors.Join(problems...)
}
