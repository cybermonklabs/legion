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
// its definition, which holds what catalogSchema takes of the object.
type schemaObject struct{ kind, name, definition string }

// readSchema is readCatalogSchema; a test replaces it to make the read fail.
var readSchema = readCatalogSchema

// errProofRolledBack ends the proof's transaction, so that it rolls back what the migration did.
var errProofRolledBack = errors.New("the record proof rolls back its transaction")

var (
	commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	replayProof   = regexp.MustCompile(`^record ([1-9][0-9]*): its migration changed nothing in the schema of previous release ([0-9a-f]{40}) \([0-9]+ objects read, [0-9]+ kinds counted\)$`)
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
// schema before and after it, and rolls the transaction back. It fails where the read before the
// migration holds no object or no count, which it checks before it applies the migration; where it
// cannot read either, apply the migration or roll it back; and where the schemas differ, naming each
// object and each count that differs. Else it prints that the migration changed nothing in the schema
// of the previous release, with the number of objects it read and of kinds it counted.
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
	objects, counts := 0, 0
	err = session.MigrateUngated(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
		var err error
		if before, err = readSchema(ctx, tx); err != nil {
			return fmt.Errorf("read the schema before the migration: %w", err)
		}
		objects, counts = 0, 0
		for _, object := range before {
			if object.kind == countKind {
				counts++
			} else {
				objects++
			}
		}
		switch {
		case objects == 0:
			return errors.New("the schema read before the migration holds no object")
		case counts == 0:
			return errors.New("the schema read before the migration holds no count")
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
	}
	if changes := schemaChanges(before, after); len(changes) > 0 {
		return fmt.Errorf("record %d does not accept migration %s: it changed the schema of previous release %s:\n%s",
			proof.Version, proof.Migration, proof.Previous, strings.Join(changes, "\n"))
	}
	fmt.Fprintf(out, "record %d: its migration changed nothing in the schema of previous release %s (%d objects read, %d kinds counted)\n",
		proof.Version, proof.Previous, objects, counts)
	return nil
}

// schemaChanges names each object that after adds, removes or defines otherwise than before, one
// line each, sorted by kind and name; then each count that differs, sorted by name, with its number
// before and after, a count that a read lacks being 0.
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
	counted := func(k key) bool { return k.kind == countKind }
	slices.SortFunc(keys, func(a, b key) int {
		return cmp.Or(compareBool(counted(a), counted(b)), cmp.Compare(a.kind, b.kind), cmp.Compare(a.name, b.name))
	})
	var changes []string
	for _, k := range keys {
		if counted(k) {
			if was, is := cmp.Or(old[k], "0"), cmp.Or(next[k], "0"); was != is {
				changes = append(changes, "  changed count "+k.name+" from "+was+" to "+is)
			}
			continue
		}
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

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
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

// schemaCatalogs are the catalogs of objects that the named kinds of catalogSchema do not read.
// catalogSchema reads every row of each, the rows PostgreSQL made as well as the database's, by
// pg_describe_object's name and the row's text.
var schemaCatalogs = []string{
	"pg_am", "pg_amop", "pg_amproc", "pg_cast", "pg_collation", "pg_conversion", "pg_default_acl",
	"pg_foreign_data_wrapper", "pg_foreign_server", "pg_language", "pg_opclass", "pg_operator", "pg_opfamily",
	"pg_publication", "pg_publication_namespace", "pg_publication_rel", "pg_statistic_ext", "pg_transform",
	"pg_ts_config", "pg_ts_dict", "pg_ts_parser", "pg_ts_template", "pg_user_mapping",
}

// countedCatalogs are the catalogs of which catalogSchema counts all rows, one count each.
var countedCatalogs = []string{
	"pg_aggregate", "pg_am", "pg_amop", "pg_amproc", "pg_attrdef", "pg_auth_members", "pg_cast", "pg_collation",
	"pg_conversion", "pg_default_acl", "pg_description", "pg_enum", "pg_event_trigger", "pg_extension",
	"pg_foreign_data_wrapper", "pg_foreign_server", "pg_foreign_table", "pg_index", "pg_inherits",
	"pg_init_privs", "pg_language", "pg_largeobject_metadata", "pg_opclass", "pg_operator", "pg_opfamily",
	"pg_parameter_acl", "pg_partitioned_table", "pg_policy", "pg_publication", "pg_publication_namespace",
	"pg_publication_rel", "pg_range", "pg_rewrite", "pg_seclabel", "pg_sequence", "pg_statistic_ext",
	"pg_tablespace", "pg_transform", "pg_trigger", "pg_ts_config", "pg_ts_config_map", "pg_ts_dict",
	"pg_ts_parser", "pg_ts_template", "pg_user_mapping",
}

// countKind is the kind of catalogSchema's counts. A count's name is the catalog it counts and, where
// it counts by kind, the column and the kind; its definition is the number of rows.
const countKind = "count"

// catalogSchema reads, as rows of kind, name and definition, the schema of the database in every
// namespace, pg_catalog, information_schema and pg_toast among them. Each row kind but those of the
// settings, comments, security labels, initial privileges and dependencies takes the whole catalog row
// of its object, beside the parts it reads by name: as the MD5 of the row's jsonb less the columns
// named below; as the MD5 of the row's text, for a function and a rule; or as the row's text, for a
// type and for each row of schemaCatalogs. It reads:
//   - each schema, and each temporary schema (pg_temp_N, pg_toast_temp_N) whose owner is not the
//     bootstrap superuser (OID 10) or that has privileges;
//   - each relation other than an index or TOAST table, with its sequence parameters, partition key,
//     parents, foreign table options, the column that owns a sequence, its system and dropped columns,
//     its row type and that type's array type, and its TOAST table with the TOAST table's columns;
//   - each column with its default;
//   - each index with its pg_class row, its columns and its parents;
//   - each table and domain constraint, each trigger, internal or not, each policy, and each rule;
//   - each function, with pg_get_functiondef where the database made it and it is no aggregate, and
//     with its pg_aggregate row where it is an aggregate;
//   - each type other than a relation's row type or an array type, with its enum labels, range and
//     array type;
//   - each event trigger and extension; each text search mapping; and the owner and privileges of
//     each large object;
//   - this database; each of its settings, and each role's setting in every database, by the role and
//     the settings;
//   - each subscription of this database;
//   - each role through pg_roles, which holds no password, and each role membership, tablespace and
//     privilege on a parameter;
//   - every row of schemaCatalogs, by pg_describe_object's name;
//   - each comment, security label and initial privilege in pg_description, pg_seclabel and
//     pg_init_privs, and each comment and security label on a shared object but those on a database
//     other than this one and on a subscription other than this database's: of the row it takes only
//     the name of its object, and the comment, the label with its provider, or the privilege type and
//     privileges;
//   - each dependency, by the names of both objects, and each shared dependency, of every database and
//     of shared objects (dbid 0), by the names of both objects, with the name of its database where
//     that is another: of the row it takes only those names and the dependency type.
//
// A row of pg_description, pg_seclabel, pg_init_privs or pg_depend names each object with
// pg_describe_object and the row's sub-ID. A row of pg_shdescription, pg_shseclabel or pg_shdepend
// names an object with pg_describe_object where its class is one of sharedClasses, or, for the object
// of a shared dependency of this database, a catalog of this database; the object of a shared
// dependency takes the row's objsubid, and each other object, whose row holds no sub-ID, takes 0. Each
// row names any other object by its IDs, such as an object in another database's catalogs, which this
// read cannot see, and names an object by its IDs where pg_describe_object gives no name. So the read
// cannot see two in-place edits, which only a direct write of a catalog makes and which change no
// count: an edit of objsubid or refobjsubid, for a class with no sub-objects, on a row that it names
// with pg_describe_object, in pg_depend, pg_shdepend, pg_description, pg_seclabel and pg_init_privs,
// since pg_describe_object gives such an object the same name whatever the sub-ID; and a pg_shdepend
// dbid changed from 0 to this database, or back, where the object is a shared object, since the name
// holds a database only where that is another.
//
// The columns it leaves out change without a schema change: a relation's relfilenode, relpages,
// reltuples, relallvisible, relallfrozen, relfrozenxid and relminmxid, which VACUUM, ANALYZE and a
// rewrite of the rows change; relhasindex, relhasrules and relhastriggers, which VACUUM clears after
// the last such object goes, and relhassubclass, which ANALYZE clears after the last child goes;
// relnatts and relchecks, which its columns and constraints give; a database's datfrozenxid and
// datminmxid, and dathasloginevt, which a connection clears after the last login event trigger goes;
// and a subscription's subskiplsn, which its apply worker clears.
// The rows it leaves out are these. A temporary schema as PostgreSQL makes it, owned by the bootstrap
// superuser with no privileges: PostgreSQL makes one the first time a session makes a temporary
// object, and keeps it, so a migration that makes and drops a temporary table adds one; the objects in
// it are read. Other databases and their settings, subscriptions, comments and security labels.
// Statistics; data, of a table or a large object; and replication state. Of the session's settings it
// reads only the search path, in readCatalogSchema: the static check refuses a SET and a DO block,
// which only a record finding with its reviewed reason can accept. A row of pg_depend, pg_description,
// pg_seclabel or pg_init_privs, or a shared dependency of this database whose class is a catalog of a
// database, fails the read, and with it the proof, where its class is no catalog of objects that
// pg_describe_object can name. catalogReads and catalogExclusions in rollback_test.go
// say, for each table of pg_catalog, which rows this read takes and how, and which rows it leaves out
// and why, or why it reads none; TestTheRecordProofReadsEachCatalogTableOrSaysWhyNot fails on a table in
// neither, and on a read table that the counts below do not count.
//
// Then it counts, as rows of countKind, the rows of each table it reads: the rows of each of
// countedCatalogs and of this database; the namespaces that it reads; the rows of pg_class by relkind,
// pg_attribute's columns by system, dropped or neither, and the rows of pg_proc by prokind, pg_type by
// typtype, pg_constraint by contype, and pg_depend and pg_shdepend by deptype; this database's
// subscriptions; the roles; the settings that it reads; and the comments and security labels on shared
// objects that it reads. A row that belongs to no object, which only a direct write of a catalog makes,
// such as a column default of no column, is in no read that takes rows with their objects. In each
// catalog that it reads and that is not shared, it changes a count, since those counts take every row
// but the temporary schemas that the read leaves out. The reads and counts of the shared catalogs but
// pg_shdepend leave out other databases, and a shared row can name an object that does not exist. So,
// for each cell of the references that the rows of the shared catalogs hold (sharedReferences, in each
// scope of the catalog's column of a database and each kind of class), it counts the rows whose
// reference names no object; where the object of a shared dependency of a database is in that
// database's catalogs, the read of every row of pg_shdepend takes it. sharedCells in rollback_test.go
// lists each cell, which TestTheRecordProofReadsEachCatalogTableOrSaysWhyNot makes from the test
// server's catalogs, and the test fails on a cell that is neither counted, nor read, nor listed with a
// reason.
//
// The proof runs READ COMMITTED while the replay's other tests make, alter and drop other databases on
// the same server, so a read of them could differ between its two reads; a migration cannot make or
// drop a database, because CREATE DATABASE and DROP DATABASE do not run in a transaction block. It
// reads the shared dependencies of other databases all the same: the replay runs as the bootstrap
// superuser, on which PostgreSQL records no shared dependency, and its tests make no role, so they make
// none; a session that made one between the two reads would make the proof refuse. The query is one
// statement, so it reads every catalog in one snapshot.
var catalogSchema = `
with ns as (
  select oid, nspname from pg_namespace
), db as (
  select oid, datname from pg_database where datname = current_database()
), subs as (
  select s.oid from pg_subscription s join db on db.oid = s.subdbid
)
select 'schema'::text, format('%I', ns.nspname), row(pg_get_userbyid(n.nspowner), n.nspacl, md5(to_jsonb(n)::text))::text
  from ns join pg_namespace n on n.oid = ns.oid
 where ns.nspname !~ '^pg_(toast_)?temp_' or n.nspowner <> 10 or n.nspacl is not null
union all
select 'relation', format('%I.%I', ns.nspname, c.relname),
  row(c.relkind, c.relpersistence, pg_get_userbyid(c.relowner), c.relacl, c.reloptions,
      (select t.reloptions from pg_class t where t.oid = c.reltoastrelid),
      c.relrowsecurity, c.relforcerowsecurity, c.relreplident, c.relispartition, pg_get_expr(c.relpartbound, c.oid),
      case when c.relkind = 'p' then pg_get_partkeydef(c.oid) end,
      case when c.relkind not in ('v', 'm') then null
           when c.oid >= 16384 then pg_get_viewdef(c.oid)
           else md5((select r.ev_action::text from pg_rewrite r where r.ev_class = c.oid and r.rulename = '_RETURN')) end,
      (select am.amname from pg_am am where am.oid = c.relam),
      (select ts.spcname from pg_tablespace ts where ts.oid = c.reltablespace),
      (select string_agg(format('%I.%I', pn.nspname, p.relname), ',' order by i.inhseqno)
         from pg_inherits i join pg_class p on p.oid = i.inhparent join pg_namespace pn on pn.oid = p.relnamespace
        where i.inhrelid = c.oid),
      (select s::text from pg_sequence s where s.seqrelid = c.oid),
      (select string_agg(format('%s %I.%I.%I', d.deptype, rn.nspname, r.relname, a.attname), ',' order by d.deptype, r.oid, a.attnum)
         from pg_depend d join pg_class r on r.oid = d.refobjid join pg_namespace rn on rn.oid = r.relnamespace
         join pg_attribute a on a.attrelid = d.refobjid and a.attnum = d.refobjsubid
        where c.relkind = 'S' and d.classid = 'pg_class'::regclass and d.objid = c.oid
          and d.refclassid = 'pg_class'::regclass and d.deptype in ('a', 'i')),
      (select row((select s.srvname from pg_foreign_server s where s.oid = f.ftserver), f.ftoptions)::text
         from pg_foreign_table f where f.ftrelid = c.oid),
      md5((to_jsonb(c) - '{relfilenode,relpages,reltuples,relallvisible,relallfrozen,relfrozenxid,relminmxid,relhasindex,relhasrules,relhastriggers,relhassubclass,relnatts,relchecks}'::text[])::text),
      (select pt::text from pg_partitioned_table pt where pt.partrelid = c.oid),
      (select string_agg(i::text, ',' order by i.inhseqno) from pg_inherits i where i.inhrelid = c.oid),
      (select f::text from pg_foreign_table f where f.ftrelid = c.oid),
      md5((select string_agg(to_jsonb(a)::text, ',' order by a.attnum) from pg_attribute a
        where a.attrelid = c.oid and (a.attnum < 0 or a.attisdropped))),
      (select row(md5((to_jsonb(t) - '{relfilenode,relpages,reltuples,relallvisible,relallfrozen,relfrozenxid,relminmxid,relhasindex,relhasrules,relhastriggers,relhassubclass,relnatts,relchecks}'::text[])::text),
                  md5((select string_agg(to_jsonb(a)::text, ',' order by a.attnum) from pg_attribute a where a.attrelid = t.oid)))::text
         from pg_class t where t.oid = c.reltoastrelid),
      (select row(rt::text, (select at::text from pg_type at where at.oid = rt.typarray))::text
         from pg_type rt where rt.oid = c.reltype))::text
  from pg_class c join ns on ns.oid = c.relnamespace
 where c.relkind not in ('i', 'I', 't')
union all
select 'column', format('%I.%I.%I', ns.nspname, c.relname, a.attname),
  row(format_type(a.atttypid, a.atttypmod), a.attnotnull, pg_get_expr(d.adbin, d.adrelid), a.attidentity,
      a.attgenerated, (select format('%I.%I', cn.nspname, co.collname)
                         from pg_collation co join pg_namespace cn on cn.oid = co.collnamespace where co.oid = a.attcollation),
      a.attacl, a.attoptions, a.attfdwoptions, a.attstattarget, a.attnum, a.attislocal, a.attinhcount, a.attstorage,
      a.attcompression, md5(to_jsonb(a)::text), md5(to_jsonb(d)::text))::text
  from pg_attribute a join pg_class c on c.oid = a.attrelid join ns on ns.oid = c.relnamespace
  left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
 where a.attnum > 0 and not a.attisdropped and c.relkind not in ('i', 'I', 't')
union all
select 'index', format('%I.%I', ns.nspname, c.relname),
  row(pg_get_indexdef(x.indexrelid), x.indisvalid, x.indisready, x.indislive, x.indisclustered, x.indisreplident,
      (select ts.spcname from pg_tablespace ts where ts.oid = c.reltablespace),
      (select array_agg(a.attstattarget order by a.attnum) from pg_attribute a where a.attrelid = c.oid and a.attnum > 0),
      md5(to_jsonb(x)::text),
      md5((to_jsonb(c) - '{relfilenode,relpages,reltuples,relallvisible,relallfrozen,relfrozenxid,relminmxid,relhasindex,relhasrules,relhastriggers,relhassubclass,relnatts,relchecks}'::text[])::text),
      md5((select string_agg(to_jsonb(a)::text, ',' order by a.attnum) from pg_attribute a where a.attrelid = c.oid)),
      (select string_agg(i::text, ',' order by i.inhseqno) from pg_inherits i where i.inhrelid = c.oid))::text
  from pg_index x join pg_class c on c.oid = x.indexrelid join ns on ns.oid = c.relnamespace
union all
select case when co.contypid <> 0 then 'domain constraint' else 'constraint' end,
  format('%I.%I.%I', ns.nspname, coalesce(r.relname, t.typname), co.conname),
  row(co.contype, case when co.contype = 'n' then co.conkey::text else pg_get_constraintdef(co.oid) end,
      co.convalidated, co.conislocal, co.coninhcount, co.connoinherit, md5(to_jsonb(co)::text))::text
  from pg_constraint co join ns on ns.oid = co.connamespace
  left join pg_class r on r.oid = co.conrelid left join pg_type t on t.oid = co.contypid
union all
select case when tg.tgisinternal then 'internal trigger' else 'trigger' end,
  format('%I.%I.%I', ns.nspname, c.relname, tg.tgname), row(pg_get_triggerdef(tg.oid), tg.tgenabled, md5(to_jsonb(tg)::text))::text
  from pg_trigger tg join pg_class c on c.oid = tg.tgrelid join ns on ns.oid = c.relnamespace
union all
select 'function', format('%I.%I(%s)', ns.nspname, p.proname, pg_get_function_identity_arguments(p.oid)),
  row(md5(p::text), case when p.oid >= 16384 and p.prokind <> 'a' then pg_get_functiondef(p.oid) end,
      pg_get_userbyid(p.proowner), p.proacl, (select g::text from pg_aggregate g where g.aggfnoid = p.oid))::text
  from pg_proc p join ns on ns.oid = p.pronamespace
union all
select 'type', format('%I.%I', ns.nspname, t.typname),
  row(t::text, pg_get_userbyid(t.typowner),
      (select string_agg(e.enumlabel, ',' order by e.enumsortorder) from pg_enum e where e.enumtypid = t.oid),
      (select rg::text from pg_range rg where rg.rngtypid = t.oid),
      (select string_agg(e::text, ',' order by e.enumsortorder) from pg_enum e where e.enumtypid = t.oid),
      (select at::text from pg_type at where at.oid = t.typarray))::text
  from pg_type t join ns on ns.oid = t.typnamespace
 where t.typtype <> 'c' and not exists (select from pg_type e where e.typarray = t.oid)
union all
select 'policy', format('%I.%I.%I', ns.nspname, c.relname, pol.polname),
  row(pol.polcmd, pol.polpermissive, pol.polroles, pg_get_expr(pol.polqual, pol.polrelid),
      pg_get_expr(pol.polwithcheck, pol.polrelid), md5(to_jsonb(pol)::text))::text
  from pg_policy pol join pg_class c on c.oid = pol.polrelid join ns on ns.oid = c.relnamespace
union all
select 'rule', format('%I.%I.%I', ns.nspname, c.relname, ru.rulename),
  row(case when ru.oid >= 16384 then pg_get_ruledef(ru.oid) end, ru.ev_enabled, md5(ru::text))::text
  from pg_rewrite ru join pg_class c on c.oid = ru.ev_class join ns on ns.oid = c.relnamespace
union all
select 'event trigger', format('%I', et.evtname),
  row(et.evtevent, et.evtfoid::regprocedure::text, et.evtenabled, et.evttags, pg_get_userbyid(et.evtowner), md5(to_jsonb(et)::text))::text
  from pg_event_trigger et
union all
select 'extension', format('%I', x.extname),
  row(x.extversion, x.extnamespace::regnamespace::text, pg_get_userbyid(x.extowner), x.extrelocatable, x.extconfig, x.extcondition,
      md5(to_jsonb(x)::text))::text
  from pg_extension x
union all
select 'comment on', coalesce(pg_describe_object(d.classoid, d.objoid, d.objsubid), d.classoid || '/' || d.objoid || '/' || d.objsubid),
  d.description
  from pg_description d
union all
select 'comment on',
  case when d.classoid in ` + sharedClasses + ` then coalesce(pg_describe_object(d.classoid, d.objoid, 0), d.classoid || '/' || d.objoid)
       else d.classoid || '/' || d.objoid end,
  d.description
  from pg_shdescription d
 where not (d.classoid = 'pg_database'::regclass and d.objoid <> (select oid from db))
   and not (d.classoid = 'pg_subscription'::regclass and d.objoid not in (select oid from subs))
union all
select 'security label on',
  format('%s for provider %s', coalesce(pg_describe_object(l.classoid, l.objoid, l.objsubid), l.classoid || '/' || l.objoid || '/' || l.objsubid), l.provider),
  l.label
  from pg_seclabel l
union all
select 'security label on',
  format('%s for provider %s', case when l.classoid in ` + sharedClasses + ` then coalesce(pg_describe_object(l.classoid, l.objoid, 0), l.classoid || '/' || l.objoid)
                                    else l.classoid || '/' || l.objoid end, l.provider),
  l.label
  from pg_shseclabel l
 where not (l.classoid = 'pg_database'::regclass and l.objoid <> (select oid from db))
   and not (l.classoid = 'pg_subscription'::regclass and l.objoid not in (select oid from subs))
union all
select 'initial privileges on',
  coalesce(pg_describe_object(ip.classoid, ip.objoid, ip.objsubid), ip.classoid || '/' || ip.objoid || '/' || ip.objsubid),
  row(ip.privtype, ip.initprivs)::text
  from pg_init_privs ip
union all
select 'text search mapping', format('%s token type %s entry %s', m.mapcfg::regconfig, m.maptokentype, m.mapseqno),
  row(m.mapdict::regdictionary, md5(to_jsonb(m)::text))::text
  from pg_ts_config_map m
union all
select '', coalesce(pg_describe_object('pg_largeobject'::regclass, l.oid, 0), 'large object ' || l.oid),
  row(pg_get_userbyid(l.lomowner), l.lomacl, md5(to_jsonb(l)::text))::text
  from pg_largeobject_metadata l
union all
select 'database', format('%I', d.datname),
  row(pg_get_userbyid(d.datdba), pg_encoding_to_char(d.encoding), d.datlocprovider, d.datistemplate, d.datallowconn,
      d.datconnlimit, d.datcollate, d.datctype, d.datlocale, d.daticurules, d.datcollversion,
      (select ts.spcname from pg_tablespace ts where ts.oid = d.dattablespace), d.datacl,
      md5((to_jsonb(d) - '{datfrozenxid,datminmxid,dathasloginevt}'::text[])::text))::text
  from pg_database d join db on db.oid = d.oid
union all
select 'database setting', case when s.setrole = 0 then 'for every role' else format('for role %I', pg_get_userbyid(s.setrole)) end,
  s.setconfig::text
  from pg_db_role_setting s join db on db.oid = s.setdatabase
union all
select 'role setting', format('for role %I in every database', pg_get_userbyid(s.setrole)), s.setconfig::text
  from pg_db_role_setting s where s.setdatabase = 0
union all
select 'subscription', format('%I', s.subname), md5((to_jsonb(s) - '{subskiplsn}'::text[])::text)
  from pg_subscription s join db on db.oid = s.subdbid
union all
select 'role', format('%I', r.rolname),
  row(r.rolsuper, r.rolinherit, r.rolcreaterole, r.rolcreatedb, r.rolcanlogin, r.rolreplication, r.rolbypassrls,
      r.rolconnlimit, r.rolvaliduntil, md5(to_jsonb(r)::text))::text
  from pg_roles r
union all
select 'role membership', format('%I in %I granted by %I', pg_get_userbyid(m.member), pg_get_userbyid(m.roleid), pg_get_userbyid(m.grantor)),
  row(m.admin_option, m.inherit_option, m.set_option, md5(to_jsonb(m)::text))::text
  from pg_auth_members m
union all
select 'tablespace', format('%I', ts.spcname), row(pg_get_userbyid(ts.spcowner), ts.spcacl, ts.spcoptions, md5(to_jsonb(ts)::text))::text
  from pg_tablespace ts
union all
select 'parameter privilege', pa.parname, row(pa.paracl, md5(to_jsonb(pa)::text))::text
  from pg_parameter_acl pa
union all
select 'dependency',
  format('%s depends on %s', coalesce(pg_describe_object(d.classid, d.objid, d.objsubid), d.classid || '/' || d.objid || '/' || d.objsubid),
         coalesce(pg_describe_object(d.refclassid, d.refobjid, d.refobjsubid), d.refclassid || '/' || d.refobjid || '/' || d.refobjsubid)),
  d.deptype::text
  from pg_depend d
union all
select 'shared dependency',
  format('%s%s depends on %s',
         case when d.dbid not in (0, (select oid from db))
              then format('in database %s: ', coalesce((select format('%I', o.datname) from pg_database o where o.oid = d.dbid), d.dbid::text)) end,
         case when d.classid in ` + sharedClasses + ` or d.dbid = (select oid from db) and d.classid in ` + localCatalogs + `
              then coalesce(pg_describe_object(d.classid, d.objid, d.objsubid), d.classid || '/' || d.objid || '/' || d.objsubid)
              else d.classid || '/' || d.objid || '/' || d.objsubid end,
         case when d.refclassid in ` + sharedClasses + ` then coalesce(pg_describe_object(d.refclassid, d.refobjid, 0), d.refclassid || '/' || d.refobjid)
              else d.refclassid || '/' || d.refobjid end),
  d.deptype::text
  from pg_shdepend d
` + catalogRows() + catalogCounts() + `union all
select 'count', 'pg_namespace', count(*)::text from pg_namespace where nspname !~ '^pg_(toast_)?temp_' or nspowner <> 10 or nspacl is not null
union all
select 'count', 'pg_class relkind ' || relkind::text, count(*)::text from pg_class group by relkind
union all
select 'count', 'pg_attribute' || case when attnum < 0 then ' system' when attisdropped then ' dropped' else '' end, count(*)::text
  from pg_attribute group by 2
union all
select 'count', 'pg_proc prokind ' || prokind::text, count(*)::text from pg_proc group by prokind
union all
select 'count', 'pg_type typtype ' || typtype::text, count(*)::text from pg_type group by typtype
union all
select 'count', 'pg_constraint contype ' || contype::text, count(*)::text from pg_constraint group by contype
union all
select 'count', 'pg_depend deptype ' || deptype::text, count(*)::text from pg_depend group by deptype
union all
select 'count', 'pg_shdepend deptype ' || deptype::text, count(*)::text from pg_shdepend group by deptype
union all
select 'count', 'pg_database', count(*)::text from pg_database d join db on db.oid = d.oid
union all
select 'count', 'pg_subscription', count(*)::text from pg_subscription where subdbid = (select oid from db)
union all
select 'count', 'pg_authid', count(*)::text from pg_roles
union all
select 'count', 'pg_db_role_setting', count(*)::text from pg_db_role_setting where setdatabase in (0, (select oid from db))
union all
select 'count', 'pg_shdescription', count(*)::text from pg_shdescription d
 where not (d.classoid = 'pg_database'::regclass and d.objoid <> (select oid from db))
   and not (d.classoid = 'pg_subscription'::regclass and d.objoid not in (select oid from subs))
union all
select 'count', 'pg_shseclabel', count(*)::text from pg_shseclabel l
 where not (l.classoid = 'pg_database'::regclass and l.objoid <> (select oid from db))
   and not (l.classoid = 'pg_subscription'::regclass and l.objoid not in (select oid from subs))
` + sharedReferenceCounts()

// sharedObjects is, for catalogSchema's counts of the shared rows that refer to an object that does not
// exist, each shared object that exists, as the OID of its catalog and its own OID: each role, role
// membership, database, parameter privilege and tablespace, and each subscription of a database that
// exists.
const sharedObjects = `(select 'pg_authid'::regclass::oid, oid from pg_roles
    union all select 'pg_auth_members'::regclass::oid, oid from pg_auth_members
    union all select 'pg_database'::regclass::oid, oid from pg_database
    union all select 'pg_parameter_acl'::regclass::oid, oid from pg_parameter_acl
    union all select 'pg_subscription'::regclass::oid, oid from pg_subscription where subdbid in (select oid from pg_database)
    union all select 'pg_tablespace'::regclass::oid, oid from pg_tablespace)`

// sharedClasses are the shared catalogs whose rows are objects. catalogSchema names such an object with
// pg_describe_object, which gives none where it does not exist; it names any other object of a shared
// row by its IDs, since pg_describe_object fails on a class that is no catalog of objects.
const sharedClasses = "('pg_authid'::regclass, 'pg_auth_members'::regclass, 'pg_database'::regclass, 'pg_parameter_acl'::regclass, 'pg_subscription'::regclass, 'pg_tablespace'::regclass)"

// sharedReference is a reference that the rows of a shared catalog hold to another object: the
// catalog; the column, or the class column and the object column, of the reference; what it names; and
// orphan, the condition on the row x under which it names no such object. inDatabase says that the
// object of a row of a database is in that database where its class is a catalog of a database, so
// that no count can check it: the read of every row of the catalog takes those rows.
type sharedReference struct {
	catalog, reference, target, orphan string
	inDatabase                         bool
}

// sharedDatabase is a shared catalog's column of a database, and whether it may be 0, which names no
// database but the whole server.
type sharedDatabase struct {
	column string
	zero   bool
}

const (
	noRole         = " not in (select oid from pg_roles)"
	sharedCatalogs = "(select oid from pg_class where relisshared and relkind = 'r')"
	localCatalogs  = "(select oid from pg_class where relnamespace = 'pg_catalog'::regnamespace and relkind = 'r' and not relisshared)"
	allCatalogs    = "(select oid from pg_class where relnamespace = 'pg_catalog'::regnamespace and relkind = 'r')"
)

// aclOfNoRole is the condition that the privileges acl have a grantor, or a grantee other than
// PUBLIC (0), that is no role.
func aclOfNoRole(acl string) string {
	return "exists (select from aclexplode(" + acl + ") a where a.grantor" + noRole + " or a.grantee <> 0 and a.grantee" + noRole + ")"
}

// sharedReferences are the references that the rows of the shared catalogs hold to other objects,
// but each row's own OID; sharedDatabases are those catalogs' columns of a database. catalogSchema
// counts, for each reference, in each scope of its catalog's column of a database (0 where it may be
// 0, this database and another database that exists) and each kind of class of a class and object
// pair (a shared catalog, a catalog of a database, no catalog), the rows whose reference names no
// object. A row whose database does not exist is in the count of its column of a database.
var (
	sharedReferences = []sharedReference{
		{"pg_auth_members", "roleid", "role", "x.roleid" + noRole, false},
		{"pg_auth_members", "member", "role", "x.member" + noRole, false},
		{"pg_auth_members", "grantor", "role", "x.grantor" + noRole, false},
		{"pg_database", "datdba", "role", "x.datdba" + noRole, false},
		{"pg_database", "dattablespace", "tablespace", "x.dattablespace not in (select oid from pg_tablespace)", false},
		{"pg_database", "datacl", "role", aclOfNoRole("x.datacl"), false},
		{"pg_db_role_setting", "setdatabase", "database", "x.setdatabase <> 0 and x.setdatabase not in (select oid from pg_database)", false},
		{"pg_db_role_setting", "setrole", "role", "x.setrole <> 0 and x.setrole" + noRole, false},
		{"pg_parameter_acl", "paracl", "role", aclOfNoRole("x.paracl"), false},
		{"pg_shdepend", "dbid", "database", "x.dbid <> 0 and x.dbid not in (select oid from pg_database)", false},
		{"pg_shdepend", "(classid, objid)", "shared object", "(x.classid, x.objid) not in " + sharedObjects, true},
		{"pg_shdepend", "(refclassid, refobjid)", "shared object", "(x.refclassid, x.refobjid) not in " + sharedObjects, false},
		{"pg_shdescription", "(classoid, objoid)", "shared object", "(x.classoid, x.objoid) not in " + sharedObjects, false},
		{"pg_shseclabel", "(classoid, objoid)", "shared object", "(x.classoid, x.objoid) not in " + sharedObjects, false},
		{"pg_subscription", "subdbid", "database", "x.subdbid not in (select oid from pg_database)", false},
		{"pg_subscription", "subowner", "role", "x.subowner" + noRole, false},
		{"pg_tablespace", "spcowner", "role", "x.spcowner" + noRole, false},
		{"pg_tablespace", "spcacl", "role", aclOfNoRole("x.spcacl"), false},
	}
	sharedDatabases = map[string]sharedDatabase{
		"pg_db_role_setting": {"setdatabase", true},
		"pg_shdepend":        {"dbid", true},
		"pg_subscription":    {"subdbid", false},
	}
)

// sharedReferenceCounts makes catalogSchema's count, for each cell of sharedReferences, of the rows
// whose reference names no object, under the name of the reference, what it names and the cell.
func sharedReferenceCounts() string {
	var counts strings.Builder
	for _, reference := range sharedReferences {
		database, scoped := sharedDatabases[reference.catalog]
		scopes := []string{""}
		if scoped && database.column != reference.reference {
			scopes = []string{"this database", "another database"}
			if database.zero {
				scopes = append([]string{"0"}, scopes...)
			}
		}
		class, _, pair := strings.Cut(strings.Trim(reference.reference, "()"), ", ")
		classes := []string{""}
		if pair {
			classes = []string{"a shared catalog", "a catalog of a database", "no catalog"}
		}
		for _, scope := range scopes {
			for _, kind := range classes {
				if reference.inDatabase && scope != "" && scope != "0" && kind == "a catalog of a database" {
					continue
				}
				var cell, where []string
				switch column := "x." + database.column; scope {
				case "0":
					where = append(where, column+" = 0")
				case "this database":
					where = append(where, column+" = (select oid from db)")
				case "another database":
					where = append(where, column+" <> (select oid from db) and "+column+" in (select oid from pg_database)")
				}
				if scope != "" {
					cell = append(cell, database.column+" is "+scope)
				}
				switch kind {
				case "a shared catalog":
					where = append(where, "x."+class+" in "+sharedCatalogs)
				case "a catalog of a database":
					where = append(where, "x."+class+" in "+localCatalogs)
				case "no catalog":
					where = append(where, "x."+class+" not in "+allCatalogs)
				}
				if kind != "" {
					cell = append(cell, class+" is "+kind)
				}
				qualifier := ""
				if len(cell) > 0 {
					qualifier = " where " + strings.Join(cell, " and ")
				}
				fmt.Fprintf(&counts, "union all\nselect '%s', '%s of no %s%s', count(*)::text from %s x\n where %s\n",
					countKind, reference.catalog+" "+reference.reference, reference.target, qualifier, reference.catalog,
					strings.Join(append(where, "("+reference.orphan+")"), "\n   and "))
			}
		}
	}
	return counts.String()
}

func catalogRows() string {
	var rows strings.Builder
	for _, catalog := range schemaCatalogs {
		fmt.Fprintf(&rows, "union all\nselect '', coalesce(pg_describe_object('%[1]s'::regclass, o.oid, 0), '%[1]s ' || o.oid), o::text\n  from %[1]s o\n", catalog)
	}
	return rows.String()
}

func catalogCounts() string {
	var counts strings.Builder
	for _, catalog := range countedCatalogs {
		fmt.Fprintf(&counts, "union all\nselect '%[2]s', '%[1]s', count(*)::text from %[1]s\n", catalog, countKind)
	}
	return counts.String()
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

// proved requires, for each record proof, that each package that migrated candidate-migrated
// templates printed the applier's line that the record's migration changed nothing in the schema of
// the check's previous release once for each of its templates, and that no package that migrated no
// template printed it. A template and its proof line come from one process, the package's test
// binary, which gives the line to whichever of its tests is running, so the count holds per package.
// A run with no template proves nothing.
func (suite replaySuite) proved(out io.Writer, proofs []recordProof) error {
	tests := slices.Concat(slices.Collect(maps.Values(suite.cases)), slices.Collect(maps.Values(suite.packages)))
	templates, total := map[string]int{}, 0
	for _, test := range tests {
		templates[test.pkg] += len(test.templates)
		total += len(test.templates)
	}
	var problems []error
	for _, proof := range proofs {
		lines := map[string]int{}
		for _, test := range tests {
			for _, line := range test.proofs {
				if line.version == proof.Version && line.previous == proof.Previous {
					lines[test.pkg]++
				}
			}
		}
		proved := 0
		for pkg, count := range templates {
			if count > 0 && lines[pkg] == count {
				proved += count
			}
		}
		var refusals []error
		if total == 0 || proved != total {
			refusals = append(refusals, fmt.Errorf("record %d: the replay proved on %d of %d candidate-migrated templates that migration %s changes nothing in the schema of previous release %s",
				proof.Version, proved, total, proof.Migration, proof.Previous))
		}
		for _, pkg := range slices.Sorted(maps.Keys(lines)) {
			if templates[pkg] == 0 {
				refusals = append(refusals, fmt.Errorf("record %d: package %s printed its proof line but migrated no template", proof.Version, pkg))
			}
		}
		if len(refusals) > 0 {
			problems = append(problems, refusals...)
			continue
		}
		fmt.Fprintf(out, "record %d: each of %d candidate-migrated templates proved that migration %s changes nothing in the schema of previous release %s\n",
			proof.Version, total, proof.Migration, proof.Previous)
	}
	return errors.Join(problems...)
}
