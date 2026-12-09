---
title: Pre-deploy census
---

Run `envoy-dispatch census` from the image you intend to deploy, with the service's `DATABASE_URL` and database credentials.
Do not update the service if the census refuses or cannot complete.
The `envoy-infra:gcp:Dispatch` component does not create the census Job itself.
The consumer can create a Job and make the deployment depend on it, or run the census in the [one-off pod described under The pods](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md#the-pods).
The same pod can run `envoy-dispatch versions` to check the migration identities already recorded.

```bash
DATABASE_URL=postgres://... envoy-dispatch census
```

The census is one `repeatable read, read only` transaction over the migrations this binary carries that the database has not applied:
every migration whose version `schema_migrations` does not record, the rule the runner applies them by (a database without that table records none, so everything is pending).
For each it prints the tables the migration locks above ACCESS SHARE (`pgmigrate.CensusTables`), with each table's total size, its row count and the sessions holding locks on it;
the transactions open longer than a minute anywhere in the database, and those whose age it cannot see (another role's without `pg_read_all_stats`, any with `track_activities` off, or a WAL sender's), which it tells from a session in no transaction by the virtual transaction id every transaction locks;
and the count the migration's own census answers.
Postgres reads `pg_stat_activity` once per transaction and serves that copy until the transaction ends, while `pg_locks` is read anew each time, so before each read of lock holders and of long transactions the census discards that copy (`pg_stat_clear_snapshot()`), and it measures a transaction's age at that read (`clock_timestamp()`), not at its own start.
The census resets `session_authorization`, `role` and `search_path` as the migration runner does, so names resolve the same way with the same login and connection options (see “Text settings, name resolution and session cleanup” in [`pgmigrate/doc.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/pgmigrate/doc.go)).
Those tables are:

- the ones its statements name (`pgmigrate.TouchedTables`:
  the targets of `alter table`, `create index … on`, `drop table`, `truncate`, `create trigger … on`, `drop trigger … on`, `update` with or without an alias, `delete from`, `insert into`, `lock table`, and a foreign key's `references`), read as Postgres's lexer reads the migration:
  not in its comments, its string literals or the body of a function it defines, and in a `DO` block's body, which it runs;

- the table behind each index it drops or alters;

- every table a foreign key reaches from a table whose rows it writes, or from a table it drops, read from `pg_constraint` when the census is taken, and from the `references` an earlier pending migration adds, which applies first at boot (in a `create table` or `alter table`, inside a `DO` block too, behind an `if not exists` over `pg_constraint` or not):
  a row inserted or updated (an upsert's `do update` included) is checked against the table its key references, a dropped table's own foreign keys go with it and take ACCESS EXCLUSIVE on each table they reference, and a row deleted, or one whose key an update changes, is checked against every table that references it or cascades into it, and on from there.
  The report prints such a table as `touches <table> through a foreign key with <table>`, and checks its holders and that it can be read, but neither counts its rows nor holds it to the size limit:
  the migration locks it to check or act on the rows that key connects, or, for a drop, only for the catalog change, reading no row.

A table a statement only reads (`insert … select from`, `create view … as`) is not listed: its ACCESS SHARE waits only behind an ACCESS EXCLUSIVE holder.
Each store's tests apply every migration in its declared execution mode and require that reading to be the tables a transactional migration locks above ACCESS SHARE (`pgmigratetest.CheckTouchedTablesAgainstLocks`); a concurrent build releases its table locks before the command-end event, so its actual index target is checked in the catalog there instead.
A concurrent drop still holds `SHARE UPDATE EXCLUSIVE` on its table in the last of its transactions, so the audit reads the drop's own granted locks at its `sql_drop` event.
A migration written in a form the patterns do not know (`reindex`, `cluster`, `create policy … on`, `merge into`) fails the audit and needs a pattern.
They apply the real set to an empty database, where a foreign key locks nothing, since it locks only the rows it checks or cascades into;
the audit's own tests seed rows to hold the foreign-key reading to the locks it predicts.
A table only a `DO` block's body names is not held to the other half, a table read that the migration never locks:
the block can branch on rows the empty database does not hold (`if exists (select 1 from things) then update others …`).
The census checks such a table all the same.

For top-level `ALTER TABLE … SET (…)` and `ALTER TABLE … RESET (…)` of storage options, the census also checks the attached TOAST table, if present.
Postgres takes SHARE UPDATE EXCLUSIVE on both tables even for a heap-only change such as setting `fillfactor`.
The TOAST check reads only locks that conflict with that mode, not locks from ordinary reads and writes.
It uses the TOAST table's own freeze age and the migration statements' lock timeout, not the runner's first-lock timeout.
A refusal names both tables.
The census does not list TOAST separately or add its size again, because the parent table's total size already includes it.

A fresh database, one that records no version and holds no table, has no row a migration could refuse and no session to wait on:
the census prints `census: fresh database, nothing to check` and passes, so a new stack's first deploy takes the census like every later one.
It refuses:

- a migration whose census answers non-zero, naming the migration, the count and the census file;

- a touched table above `pgmigrate.CensusTableLimit`, including its indexes and TOAST.
  The census skips its row count.
  The [catalog-only exemption](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/pgmigrate/exempt.go) requires every statement to parse as an admitted form and no event trigger or earlier pending migration to block it.

  - `create function` (or procedure) in `plpgsql` or `sql`, or with an SQL-standard body (`begin atomic`, `return`), which is `sql`:
    Postgres writes `pg_proc`, and the language's validator checks the body without reading a row.
    The census does not admit a function in another language, since creating a C function loads its library, which can run any code.

  - `create trigger`, of any form:
    Postgres writes `pg_trigger`, and the trigger runs only on later writes, never on the rows already there.

  - `drop trigger`, `drop function`, `drop index` and `drop table`, with `restrict`, which is the default:
    Postgres deletes the catalog rows of the object, and the files of a dropped index or table, and it reads no row.
    The census does not admit a drop with `cascade`, since what it drops besides the object it names is not in the statement the census reads.
    It does not admit a drop of anything else (a view, a schema, a procedure) either.
    A `drop index concurrently`, which only a marked migration can hold (`-- pgmigrate:non-transactional`), is admitted the same way: it does the same catalog work, and it takes `SHARE UPDATE EXCLUSIVE` on the table where a plain `drop index` takes `ACCESS EXCLUSIVE`.

  - `set` and `reset` of a run-time parameter, local or session, `set role` included:
    a setting takes no lock, reads no row and names no table, so a migration that bounds its own lock wait with `set local lock_timeout` keeps the exemption its other statements earn.
    Only a `set` or `reset` of `lock_timeout` or `statement_timeout` keeps the catalog reads on.
    Every other `set` or `reset`, and `reset all`, stops [catalog reads](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/pgmigrate/exempt.go): `set local` for the current migration alone, and any other for the current migration and all later ones.

  - `alter table`, of a table, when the census admits each of its subcommands (`catalogOnlyAlterTable`):
    `drop constraint` and `drop column` without `cascade`, `add constraint … check … not valid`, `add constraint … foreign key … not valid`, `add column` under the rules of the next item, `alter column … set default` of any expression, `alter column … drop default`, `alter column … drop not null` and `alter column … drop expression`.
    None of them reads an existing row.
    Postgres deletes the catalog rows of a dropped constraint, and its index with them.
    It marks a dropped column as dropped in `pg_attribute`, and each row keeps the column's bytes until the next write of that row.
    It tests a `not valid` constraint on no existing row, of the table or of the table a foreign key references.
    `set default` and `drop default` change only what later inserts write, `drop not null` checks no row, and `drop expression` keeps the values a stored generated column holds.
    The census admits no other subcommand: `set not null` scans the table for nulls, `alter column … type` rewrites it, and `validate constraint` and a validated `add constraint` scan it.
    It does not admit `alter view`, `alter materialized view`, `alter index`, `alter sequence`, `alter foreign table` or `alter type … add attribute`, which Postgres parses as an `alter table` too.
    The exemption removes the size refusal, not the migration's lock waits or the runner's lock bounds.

  - `add column`, in such an `alter table`, of a column whose types and default the census admits (`catalogOnlyColumn`):
    Postgres then writes only the catalog, whatever the type, and stores a non-null default as the value every existing row reads.
    The column may carry `collate`, `storage` and `compression`, since each changes only what the catalog says of the column.
    The census judges every type the statement names, the column's type and the type its default casts to, by the rules below (`admittedType`).
    It admits a base type, an enum, a range, a composite type made with `create type … as`, and an array of one of these.

    - The type name must have one or two parts, and the type must resolve in the database the census reads.
      The census reads the catalog before any pending migration applies, so a type or a function that an `add column` uses must ship in an earlier release than the column.
      The census does not find one that an earlier pending migration creates, and then it does not admit the column.

    - A type name of one part must not be one of the six serial names (`smallserial`, `serial2`, `serial`, `serial4`, `bigserial`, `serial8`), in the column or in a cast, whatever type of that name exists.
      Postgres gives a column of such a name a sequence and a `nextval` default, which rewrites the table.
      Postgres resolves the name in a cast as it resolves any other type name, so the rule refuses more casts than it must, and no default a migration ships casts to one.
      The census also refuses an array of one of these names, in the column or in a cast.

    - The type must not be a domain, with constraints or without.
      Postgres rewrites the table for a domain with constraints, and the census reads only the type's kind (`typtype`) to refuse every domain.

    - The type must not be the row type of a table, a view or another relation.
      A pending `drop table` or `drop view` does not stop the catalog reads, and after it the same name can resolve to a type in a later schema of the `search_path`, which the census did not read.
      That type can be a domain with a constraint, or a type whose cast from the default calls a volatile function.

    - When the type is an array, its element type must not be a domain or the row type of a relation either.
      The drop can change what the element type resolves to in the same way, and the census refuses an array of a domain as it refuses the domain.

    A default, when the column has one, must be one of these four kinds:

    - a constant (a number, a string, a bit string, a boolean or `null`), or an `array[…]` of constants that holds no other array.

    - a cast of one of those to a type that the census admits by the rules above, such as `'x'::text` or `'x'::varchar(5)`.

    - a SQL value function, such as `current_timestamp`, `current_date` or `current_user`.

    - a call with no argument, written `f()` or `pg_catalog.f()`, of a `pg_catalog` function that is no aggregate, no window function and no set-returning function, and that the catalog marks stable or immutable, such as `now()` (`admittedCall`).
      The census judges `pg_catalog.f()` by the function in `pg_catalog` alone, since Postgres searches only that schema for a qualified name.
      It admits `f()` only when `pg_catalog` is the first schema of the census's `search_path` other than the temporary schema, and no function outside `pg_catalog` has the name, in any schema.
      Postgres's call resolution also takes a function whose arguments all have defaults, and of two candidates in different schemas the one in the earlier schema of the `search_path` wins.
      So `s1.now(a int default 0)` takes the call `now()` when `s1` comes before `pg_catalog`, and a pending `create function` can create such a function, which the census does not see.
      With `pg_catalog` first, the function of `pg_catalog` wins over the function of every other schema, a function that a pending migration creates included.
      Postgres never searches the temporary schema for a function.
      The rule about the name also covers a runner whose `search_path` is not the census's, for every function that exists when the census runs.

    The census admits no other default.
    A volatile function (`gen_random_uuid()`, `clock_timestamp()`) makes Postgres rewrite the table to give each row a value of its own, and a function of another schema can read any table while Postgres holds ACCESS EXCLUSIVE.
    The census does not admit an operator (`1 + 1`), a column reference, a subquery, or a cast of a cast or of a function either.
    Postgres can put a cast of its own between the default and the column (`int8(int4)` puts `0` into a `bigint`), and a volatile cast function makes it rewrite the table.
    So the census does not admit a column with a default when a cast to the column's type, to the default's cast type or to the element type of either calls a volatile function, which no cast of a stock PostgreSQL 18 does.
    The census admits `not null` only beside an admitted default that is not a null constant, cast or not, since Postgres scans the table for nulls when the default gives the column no value.
    A `pg_catalog` function that returns null at run time (`inet_client_addr()`) passes the census, and Postgres then fails on the first row and the migration rolls back: a failed deploy, not a long lock.
    The census admits `references`, with its `deferrable` and `initially` clauses, only on a column with no `default` clause at all, not even `default null`, since Postgres checks the key against every row when the column has one.
    The census admits no other column constraint and no explicit `null`: `check` scans the table, `unique` and `primary key` build an index over its rows, and an identity or a stored generated column rewrites it.

  - `rename column` (`alter table … rename column`), of a table:
    Postgres rewrites the column's `pg_attribute` row, and no row of the table holds a column's name.
    The census admits no other rename, a table, an index or a constraint rename among them.
    It reads every pending migration against the database as it stands before any of them applies, and it finds a table or an index by its name.
    So when a later pending migration names a renamed table or index, the census finds nothing under the new name and reads neither its size nor its lock holders: the later migration escapes the census.
    A constraint rename counts, because Postgres renames the index of a primary key, a unique constraint or an exclusion constraint with it.

  - `create table`, without `inherits`, `partition of` or `as`:
    the new table holds no row, so Postgres reads no existing row to create it with its columns, its constraints, its `like` clauses and its references to existing tables.
    Postgres checks no foreign key of the new table, and it locks the table a key references without reading it.
    `inherits` and `partition of` join the new table to an existing one, so the census does not admit them.
    `create table … as`, `select … into` and `create materialized view` fill a table with the rows their query reads, and the census does not admit them either.

  - `create index`, on a table that an earlier `create table` of the same migration creates without `if not exists`, named exactly as that `create table` names it, when that name resolves to no relation in the database the census reads:
    the build reads the rows of that table, and the new table has none.
    The name must resolve to no relation before the migration, so that it can resolve to nothing but the new table.
    The census does not admit an index on any other table, nor one on the table of a `create table if not exists`, since the build reads the rows of a table that already exists.
    The census checks `create index concurrently` separately using `pgmigrate`'s [non-transactional migration rule](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/pgmigrate/nontransactional.go).

  - `create view` and `create or replace view`:
    Postgres writes the view's catalog rows and analyzes its query, which reads no row of the tables it names.
    The query runs only when a session reads the view.

  - `lock table`, in any mode:
    it takes a lock and reads no row.
    The lock lasts to the end of the migration, and the census must admit every other statement of the migration too, so the time the migration holds the lock does not grow with the table either.
    The runner's `lock_timeout` bounds its wait, as it bounds the wait of every statement.

  The census reads the catalog of the database it judges, in its read-only transaction, for an added column's type, for the cast and the function of its default, and for whether the table of a created index is new.
  No other kind needs a catalog read to be admitted.
  The census reads no catalog to admit a statement of the migrations below, so it admits none of their added columns, `text` included, and none of their created indexes:

  - a migration that sets or resets any setting other than `lock_timeout` and `statement_timeout`, `set local` included, or runs `reset all`.
    A setting can make the migration's names resolve to other objects than the census's names do, as `search_path`, `role` and `session_authorization` can, since the default `search_path` starts with `"$user"`.
    A setting can also change how Postgres reads a migration's text, as `standard_conforming_strings` can.
    The runner pins its SQL text settings and resets the settings that resolve names (see “Text settings, name resolution and session cleanup” in [`pgmigrate/doc.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/pgmigrate/doc.go)), but the census does not try to recognize every setting that can affect either.
    So the census lists the two settings that it knows to do neither: `lock_timeout` and `statement_timeout`, which bound how long a statement waits or runs.
    The census compares the setting's name without regard to case, as Postgres does, so `set "Search_Path" = public` stops the reads and `set "Lock_Timeout" = '1s'` does not.

  - every migration after a pending migration that sets or resets such a setting for the session, without `local`, or runs `reset all`.
    A session setting survives the migration's transaction, but the runner resets the session before returning its connection to the pool (see “Text settings, name resolution and session cleanup” in [`pgmigrate/doc.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/pgmigrate/doc.go)).
    So no later migration meets the setting.
    The census still turns off the catalog reads of the later migrations, which only refuses more.
    At the start of each migration the runner sets `lock_timeout`, the three text settings and the three settings that resolve names, and no other setting.
    The census tells `lock_timeout` and `statement_timeout` from the other settings, because those two keep the reads on.
    It tells none of the other six settings that the runner sets from the rest, which only refuses more.
    A `set local` ends with its migration's transaction, so the later migrations still read the catalog.

  - a migration that uses a statement outside the following rules, and every migration after it.
    The census reads the catalog before any pending migration runs, so it cannot use catalog reads after a change it does not know how to classify.

    - `insert`, `update`, `delete` and `select`, with a `with` or without, but not `select … into`, which creates a table and fills it as `create table … as` does.

    - `lock table`, `create trigger` and `create index`.

    - `create table` and `create view`, with or without `or replace`, when `pg_catalog` holds no type of the same name.
      The new row type can hide a type of the same name in a later schema of the `search_path`.
      But no cast targets the new row type, and it is not a domain, so Postgres adds a column of that type in the catalog alone.
      A `create table int4` stops the reads all the same: the census reads a later column of type `int4` as the `pg_catalog` type, and under a `search_path` that lists `pg_catalog` after the new table's schema, Postgres reads it as the new row type.

    - `alter table` of a table, and `alter index` other than a rename, when no subcommand has `cascade`.
      A `drop column … cascade` or a `drop constraint … cascade` can drop objects that the statement does not name.

    - `rename column` of a table, which renames no type.

    - `drop index`, `drop trigger`, `drop function`, `drop table` and `drop view`, with `restrict`, which is the default.
      Without `cascade`, Postgres does not drop a function that a cast calls, or a table or a view whose row type a cast or a function names.

    - `create function` and `create procedure` in `plpgsql` or `sql`, with or without `or replace`, when `pg_catalog` holds no function of the same name and no cast calls a function of that name.
      The census matches the name in any schema.
      The census admits a default that calls a `pg_catalog` function such as `now()`, and it reads that function in the catalog as the catalog is before the pending migrations.
      A function of the same name that a pending migration creates in another schema can take the call.
      A `create or replace function pg_catalog.now()` can make `now()` volatile, and on PostgreSQL 18.6 Postgres then rewrote the table for a later added column whose default calls `now()`.
      A volatile cast function makes Postgres rewrite the table for an added column with a default.

    - `set` and `reset` of `lock_timeout` and `statement_timeout`.
      A `set` or `reset` of any other setting stops the reads as the two items above say, so a `set local` stops them for its own migration alone.

    A statement on the list stops the reads all the same when it names a relation of `pg_catalog`, or a relation whose rules read one, or when it calls `set_config`.
    The census reads the whole statement for these: a `from`, a `join` or a `with`, the table that an `insert`, `update`, `delete` or `merge` writes, the table of a `lock`, a `create index` or a `create trigger`, a `references`, a `like` or an `inherits`, an expression such as a column's default, and an SQL-standard function body.
    The census counts a view over a `pg_catalog` relation, such as a view over `pg_proc` or a view of `information_schema`, and a table with a rule that reads one, as a relation of `pg_catalog`, through views over views to any depth.
    A write to `pg_proc` or `pg_cast`, by a superuser or through such a view, can make a cast's function volatile or add a cast, and an update of `pg_settings` changes a setting.
    The census reads the catalog as it was before the write, and it does not tell a read of such a relation from a write.
    A statement that names such a relation also removes the size exemption from later pending migrations under the [event trigger rules](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/pgmigrate/exempt.go).
    A call of `set_config` changes a setting as a `set` does, `search_path` included.
    A view's query or a rule that calls `set_config`, of a relation that the statement names, stops the reads too, through views over views to any depth.
    A `select` of a view runs the view's query, and an `insert`, `update` or `delete` runs the rules of its table.
    The census counts every rule of such a relation, whatever the statement does, which only refuses more.

    Other statements stop catalog reads and remove the size exemption from later pending migrations under the [event trigger rules](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/pgmigrate/exempt.go).
    A `do` block, a `call`, an `alter function`, an `alter role … set` and an `alter database … set` stop them.
    So do `create table … as`, `select … into`, `create materialized view`, a drop with `cascade` and a function in another language.
    So do `create event trigger` and `alter event trigger`.
    So does every statement that creates, alters, renames or drops a type, a domain, a cast, a schema, an extension or a role.
    A rename of a table, a view, a materialized view or a foreign table stops the reads for every later migration, because the relation's row type keeps the casts that target it under its new name.
    After such a rename, a later migration's type name can resolve to that row type in an earlier schema of the `search_path`, through a cast that the census did not read.
    The classifier lists what can safely keep catalog reads on: an unrecognized statement forces a refusal rather than an unsafe exemption.

  - every migration after a pending migration that does not parse in the census's Postgres 17 grammar, since the census cannot see what such a migration changes.
    A migration can parse on the PostgreSQL 18 server and not in the census (a `virtual` generated column).
    This removes the size exemption from that migration and the later pending migrations.

  The census reads every statement that a pending migration's text shows, whoever may run it, a superuser included.
  It also reads the query of every view and every rule of a relation that a statement names, for a relation of `pg_catalog` and for a call of `set_config`.
  It does not read the body of a function, whether a statement, a view's query or a rule calls it, and it does not read a trigger's body.
  Nor does it read stored code in a column default, check or domain.
  The census checks the cast and function an added column's default uses, but it cannot see what the stored code itself does, such as create a type or enable an event trigger.
  See “Text settings, name resolution and session cleanup” in [`pgmigrate/doc.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/pgmigrate/doc.go) for how a cast can run stored code.

  A marked single non-unique `CREATE INDEX CONCURRENTLY IF NOT EXISTS` has a separate size exception: its scans do not hold off ordinary writes, not because the build is catalog-only.
  The census still reports its table size, skips counting rows above the limit, and checks its holders and census as usual.
  Neither exception applies while an enabled event trigger on `ddl_command_start`, `ddl_command_end` or `sql_drop`, which every drop fires, carries no command tags or tags naming `CREATE FUNCTION`, `CREATE PROCEDURE`, `CREATE TRIGGER`, `DROP FUNCTION`, `DROP TRIGGER`, `DROP INDEX`, `ALTER TABLE`, `CREATE INDEX`, `CREATE TABLE`, `CREATE VIEW` or `DROP TABLE`, since it runs code of its own, and the size refusal then names it.
  A `rename column` fires its event triggers under the tag `ALTER TABLE`, and `lock table`, `set` and `reset` fire no event trigger.
  A trigger whose tags name none of those commands counts for nothing.
  The census reads those event triggers once for the whole database, so an enabled one that counts takes the exemption from every migration, a migration holding no drop included, which is the side that refuses rather than the side that applies.
  A pending migration takes both exceptions from every later pending migration, and the size refusal names that migration and says why, when it holds a statement that can create or enable an event trigger that the census does not see, or when it does not parse:

  - `create event trigger` and `alter event trigger`, whatever the trigger's tags.

  - a statement that names a relation in `pg_catalog` or a relation whose rules read one, even if the statement otherwise permits [catalog reads](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/pgmigrate/exempt.go).
    An `update pg_catalog.pg_event_trigger set evtenabled = 'O'` enables a disabled event trigger, as `alter event trigger … enable` does, and an `update` of a view over `pg_event_trigger` does the same.
    For each relation name that a statement gives, the census reads every relation of that name in every schema, whatever schema the name gives and whatever the `search_path` is.
    It makes this read in its own transaction, whether or not it reads the catalog for the migration.
    A pending `set` of `search_path`, a `drop table`, a `drop view`, a rename or a `set schema` can change which relation the name finds, and the census reads the catalog before any of them applies.
    So a statement that names a table counts when a view over a `pg_catalog` relation in another schema has the table's name, as the view `information_schema.columns` has the name `columns`.
    A name that no relation has does not count, because the statement that creates the relation is judged itself.
    A statement on the list that stops the reads only because it creates a function, a table or a view whose name `pg_catalog` holds, or because it calls `set_config` itself or through a view or a rule, takes no exception away.
    A function that such a statement creates or replaces runs only when a statement calls it.

  - every statement of a kind that is not on the list of statements that keep the catalog reads on, such as a `do` block, a `call`, a `create extension`, an `alter extension` or a `create table … as`.
    A `do` block and a `call` run code that the census does not read.
    The script of an extension can create an event trigger, as the scripts of pg_graphql and Citus do.
    A `set` or a `reset` of any setting takes no exception away: a setting creates and enables no event trigger, and the census counts every event trigger that is not disabled.

  - a migration that does not parse, since the census cannot see whether it creates an event trigger.

  The report still prints the table's size beside the limit and says why the migration is exempt, and its lock holders refuse it as they refuse any other.
  A trigger named only in a comment, a string literal or a function body exempts nothing, and one statement of any other kind beside it ends the exemption.

  - A table above the limit is also admitted, table by table, for bounded writes (`boundedWrites` in `internal/pgmigrate/bounded_writes.go`), when every statement of the migration that touches it, as the census reads touches, is one of these, as Postgres's own parser reads it:

    - an `insert` into the table of a `values` list of at most 1,000 rows (`pgmigrate.BoundedWriteRows`), each value a literal, with no `with`, `returning` or `overriding`, and with no `on conflict` or with `on conflict … do nothing`, under any conflict target or none.
      A conflict target only names the index Postgres checks, and Postgres evaluates none of it on a row, so a target of index expressions with a predicate (`on conflict (from_kind, from_id, kind, md5(to_id), source_event, asserted) where to_kind = 'value' and source_event <> 0 do nothing`) counts as no target does.

    - an `update` of the table, under its name or an alias, with no `with`, `from` or `returning`, that sets columns to literals and names at most 1,000 rows by its primary key, in a `where` clause of `pk = v`, `pk in (v, …)`, `(pk1, pk2) in ((v, v), …)` or `pk1 = v and pk2 = v`, which names each column of the key once and nothing else.
      It sets no column of the primary key and no column a foreign key references, since a change of such a key checks the table that references it.
      Each key value is a string constant or `null`, which takes the column's type, an integer constant for a `smallint`, `integer` or `bigint` column, or a cast to the column's own type: a comparison Postgres searches the key's index by, where `seq = 1.5` casts a `bigint` column to `numeric` and scans the table.

  - A literal is what Postgres stores as an added column's default without a rewrite, and none of them reads a table: a constant (a negative number and `null` among them), an `array[…]` of constants, a cast of one of those to a type the census admits for a column (`'{"a":1}'::jsonb`), a SQL value function (`current_timestamp`), or a call of no argument of a stable or immutable `pg_catalog` function under the rules for a default (`now()`).
    A cast and a call need the catalog reads, so a migration without them has only the others.
    An operator, a subquery, a call with arguments (`jsonb_build_object(…)`), a function outside `pg_catalog` and a column reference are not literals, and neither is `default`, since the census does not read the default it stands for.
    Such a write takes ROW EXCLUSIVE, which holds off no read and no write of another row, and reads and writes only the rows it names, so its time grows with its rows and not with the table:
    on this pod's PostgreSQL 18.6, over `graph_tuples` at 3,000,000 rows and 1.2 GiB, an insert of 1,000 literal rows took 63 to 194 ms and an update of 1,000 rows by `seq` 170 to 344 ms, where 10,000 took 1.0 s and 2.9 s (`pgmigrate.BoundedWriteRows` holds the measurement).

  - The table is held to more, since each of these makes a write of one row able to read the whole table:
    no rule (`pg_rewrite`), no row-level security (`relrowsecurity`), and, for an `update` without `only`, no child table.
    The census reads the table's keys, rules and triggers as they stand before any pending migration applies, so no earlier pending migration may touch the table with more than bounded writes, and neither the migration nor an earlier pending one may hold a statement whose effect the census cannot read, the ones that take the exceptions above from every later migration.
    Nor may the migration hold a statement after which its names can resolve to another table, a `set` of any setting but `lock_timeout` and `statement_timeout` among them.
    Three kinds of earlier pending migration do not count as touching the table with more than bounded writes, since none changes what the census judges those writes by:
    a single non-unique `create index concurrently` of the table;
    a migration exempt above as catalog-only that only adds columns to the table, each nullable with no default and no constraint (`alter table t add column c text`);
    and a migration exempt above as catalog-only that names the table only as the table its foreign keys reference, each by columns of the table's primary key (`alter table other add constraint other_t foreign key (t_id) references t (id) not valid`).
    An index adds no key, rule, row-level security, child table or trigger, a column with nothing on it is in no key and no foreign key references it, an update may not set a primary-key column anyway, and the triggers Postgres makes for a foreign key are internal ones, which the census leaves out of the table's triggers.
    A column with a default still counts, since an insert that leaves the column out runs its default for each row, and so does a key to a column outside the primary key, since an update may set such a column.
    The census reads the primary key in the catalog, so a migration that has no catalog reads still counts for every table its keys reference.
    An enabled trigger of the table, and the default of a column an insert leaves out, run for each row written, and the census reads neither, as it reads no function's body.
    A column default does not refuse, but an enabled trigger can read any table, so the admission is refused while the table has one that is not on the census's reviewed list (`reviewedTriggers`), whose entry says why its body is bounded; an admitted table's report prints the number of statements, the bound and the table's reviewed enabled triggers (`reviewed enabled triggers: …`), whether or not the writes run them.
    The list holds `graph_nodes`' five triggers: `graph_nodes_block_schema_written` and `graph_nodes_block_schema_removed` (migration `20261109051232`), each running `block_schema_changed`, which reads no table and sends one `dispatch_block_schema` notification, one per transaction however many rows it writes, and `graph_nodes_question_revisions_inserted`, `graph_nodes_question_revisions_changed` and `graph_nodes_question_revisions_deleted` (migration `20261203165024`, running the function `20261203165018` creates), each running `graph_nodes_question_revisions` only for an `artifact`, `ask`, `comment` or `message` node inserted or deleted reserved for its author, changing its `visibility`, or changing its `made_by` while either side is reserved, which reads at most one row of the node's own thing for each side and bumps at most eight kept revisions, each bump reading and writing at most 17 rows and waiting on no lock.
    An enabled event trigger does not take the admission away either, since an `insert` and an `update` fire none.
    A migration that writes rows of such a table any other way is refused with what is not bounded (`…, and lock table is not one`, `…, and an insert of 1,001 rows, above the 1,000 a bounded write may hold, is not one`), and one that writes none of its rows and is not exempt above is refused on the size alone, but for a delete of `graph_tuples` (below);

    - `graph_tuples` alone is admitted beside its three question-map triggers where the census proves that none runs for the migration's writes.
      The triggers are `graph_tuples_question_revisions_inserted`, `graph_tuples_question_revisions_changed` and `graph_tuples_question_revisions_deleted` (migration `20261203165025`), which are not on the list.
      Each trigger must be defined exactly as that migration creates it, as `pg_get_triggerdef` prints it in the census's transaction.
      The columns `kind` and `to_kind` must compare by deterministic collations.
      The report then names none of the three triggers.
      Otherwise the refusal keeps the list's words, followed by why the census cannot prove it.
      For example: `…, and the census cannot prove that none of them runs for the migration's writes of graph_tuples: statement 1 of the migration inserts into graph_tuples, and its row 1 is a copied_from tuple to an ask, which graph_tuples_question_revisions_inserted runs for`.

    - The census reads no function's or trigger's body, so the proof reads every statement of the migration, and each must be one of these:
      a bounded `insert` into `graph_tuples` that names `kind` and `to_kind` in its column list and gives each as a bare string constant in every row, none of them a `copied_from` tuple to an `ask`;
      a bounded write, as above, of an ordinary table (`relkind` `r`) the database holds before the pending migrations apply: an `insert` of literal rows, or an `update` by its primary key;
      or a `set` or `reset` of `lock_timeout` or `statement_timeout`.
      Such an `update` sets no column of the table's primary key and no column a foreign key references, so it starts no `on update` action of a foreign key, which would write another table the census does not judge.
      A bounded write names no relation but the table it writes, and it calls a function only in a literal, so an operator other than the key's `=` or `in`, a cast of a key column, a cast to a domain and a call of a function outside `pg_catalog` are refused, in its values and in its `where` clause.
      A write of a view, of a partitioned or a foreign table, or of a table only a pending migration creates is refused, naming the relation.
      Every other statement on the list of statements that keep the catalog reads on is refused, naming the statement by its place: an `update` of `graph_tuples`, a `create function`, `create table`, `create trigger` or `create view`, a `select`, a `drop` and an `alter table` among them.
      The census refuses the others before the proof, since each takes every bounded-write admission of the migration away (above): a `call`, a `do` block, a `create rule` or `create policy`, an `alter domain`, an event trigger, a `prepare`, and a `set` or `reset` of any other setting.
      That refusal names what the migration does, but no statement's place (`…, and the migration calls a procedure, and the census cannot read what such a statement changes of the table before the writes run`).
      A delete of `graph_tuples` is refused as `…, and delete is not one`, not on the size alone: `graph_tuples_question_revisions_deleted` runs for a delete by the rows it meets, so no delete takes this route, however few rows it names.

    - The proof reads each statement's parse tree for `graph_tuples`, in any schema and spelling, the names a `drop` gives included.
      A statement that names it in a spelling the census's reader of touched tables does not read as the table, such as `public . graph_tuples` or `public."graph_tuples"`, is refused, naming the statement and its spelling.
      That reader matches names by their text for every admission.

    - No earlier pending migration may name `graph_tuples`, in any spelling, but in such an `insert`.
      Nor may it name a relation that a statement of the migration names but in a bounded write of it, as the migration may write it.
      Nor may it create or replace a view, function, procedure or trigger, or enable or disable a trigger or a rule.
      The proof refuses each of these naming the earlier migration and its statement.
      So a view over `graph_tuples` that the migration writes through, a rename of `kind` or `to_kind`, and a foreign key from the table `on update cascade` each refuse the migration.
      So do a default, a check or a trigger that an earlier migration gives a relation that a statement of the migration names, and another table's foreign key `on update cascade` to it.
      An earlier migration that holds a statement off the list of statements that keep the catalog reads on, a `create rule`, a `create policy`, an `alter domain`, an event trigger, an `alter` or a rename of a function or a view, a `call` and a `do` block among them, takes every bounded-write admission of the later migrations away, and that refusal names the earlier migration and what it does, but no statement's place.
      Code the catalog already holds before the pending migrations apply is not read, as for every bounded-write admission: a trigger, rule, default or policy of an ordinary table the migration writes, and an operator that an unqualified `=` resolves to, a cast function or a type input function outside `pg_catalog`, which a bounded write's values and key can run.

- a session holding a lock on a touched table whose transaction has been open at least a minute (`pgmigrate.CensusLongTransaction`):
  the migration would give up on that lock during the rollout;

- a session holding a lock on a touched table whose transaction's age the census cannot see.
  `pg_stat_activity` shows another role's `xact_start` and `state` only to a superuser, a member of that role or a member of `pg_read_all_stats`, so without that grant every holder of another role (an operator's session, a dump) refuses, since the census cannot tell it is young, and the refusal names the grant;
  granting the census's role `pg_read_all_stats` lets it read the age of a holder of another role, and then it judges such a holder as it judges one of its own role, and the refusal never names the grant for a holder of the census's own role.
  A session with `track_activities` off shows its state as `disabled` and no `xact_start` to every role, so it refuses too, and the refusal says so.
  Postgres never shows a WAL sender's `xact_start`, to any role, and a `replication=database` connection runs SQL, so it can hold a lock in a transaction of any age:
  a holder that shows no `xact_start` and a state other than `idle` refuses, of the census's own role too, and the refusal names its state.
  Only an `idle` holder with no `xact_start` passes:
  `pg_stat_activity` read it between transactions, in the query that read its lock, so the transaction holding that lock began or ended within that query.
  A session caught at a statement's start or end reads `active` with no `xact_start` and refuses too, spuriously and only at that instant, so the census taken again passes it;

- an autovacuum worker holding a lock on a touched table, only when Postgres will not cancel it for the migration.
  Postgres cancels an autovacuum that holds a lock another session waits for once that session has waited `deadlock_timeout`, so an autovacuum passes at any age, with the grant or without (to a role without it, autovacuum is the holder that runs as no role), except an anti-wraparound vacuum, which Postgres does not cancel, or one on a server whose `deadlock_timeout` is not shorter than the lock timeout that waits on that table:
  For tables that a transactional migration locks first, the census uses the bound on the first `SHARE UPDATE EXCLUSIVE` lock (`pgmigrate.FirstLockTimeout`).
  For a non-transactional migration, it uses the bound on concurrent index builds and drops (`pgmigrate.IndexBuildLockTimeout`).
  For other tables, it checks the [default migration lock timeout](/legion/dispatch/reference/limits/) and the migration's own `SET lock_timeout` values in effect for its statements.
  The census tests each value in a savepoint and refuses a value that PostgreSQL rejects.
  Postgres marks a vacuum anti-wraparound when it launches it, in its activity, which only a role with `pg_read_all_stats` can read, and which Postgres records only with `track_activities` on;
  where the census cannot read it, it refuses every vacuum of a table past its freeze age (`age(relfrozenxid)` or the multixact age at its `autovacuum_freeze_max_age`), one launched before the table passed it included;

- a touched table the census cannot read within the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) (`pgmigrate.LockTimeout`), because another session holds a lock every read waits behind, or within the statement timeout (a minute, `pgmigrate.CensusStatementTimeout`), naming the holders;

- a census that fails or answers anything but one integer in one row;

- a database that records no version yet holds tables, on its first migration: the runner would apply every migration from `0001` over them.

Every refusal a lock holder causes (an old transaction, one whose age the census cannot see, an autovacuum Postgres will not cancel, a table it could not read) carries each such holder's diagnosis, read when the census refused, since the holder has usually gone by the time anyone looks:
its state, transaction start, `backend_xid`, wait event and query from `pg_stat_activity`, and every lock it holds or waits for from `pg_locks`.
Its query is printed with every literal, number and comment replaced (read with `standard_conforming_strings` on), so the values a query carries in those do not reach the report;
what Postgres hides from the census's role prints as `not visible`.
A diagnosis that cannot be read says so with its SQLSTATE, and the refusal stands as it is.
To read the same by hand for a session `<pid>`:

```sql
select a.state, a.xact_start, a.backend_xid::text, a.wait_event_type, a.wait_event, a.query,
	l.locktype, l.mode, l.granted, l.relation::regclass::text
from pg_stat_activity a left join pg_locks l on l.pid = a.pid
where a.pid = <pid>
order by l.granted desc, l.locktype, l.relation::regclass::text, l.mode;
```

So a migration that changes values readers already had, whose census counts the rows it rewrites, cannot pass the census wherever such a row exists, and a release that must repair existing rows does so in code instead:
an idempotent pass at boot, and on the path that reads the rows, so a task of the earlier release still running during the roll cannot undo it.
The [restoration of decided asks' wording](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/decided_wording.go) is one example (`docs.Service.RestoreDecidedWordings`).
The [repair of closed and reopened issues' asks](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/issue_ask_repair.go) is the exception (`api.RepairIssueAsks`):
it repairs at boot and then every 10 minutes (`api.IssueAskRepairInterval`), never on a read, because those rows are read by every issue, ask, Inbox and count route, and a read that repaired them would put a close's document writes on all of them.
During a roll a close or reopen by a process of the earlier release stays unconverged for at most one interval and one pass, and the Inbox, `GET /api/v1/asks/open` and the counts keep leaving out the open asks of a closed issue to cover that window.

A migration declares its census in `<version>_<name>.census.sql` beside it:
one `select` (or `with … select`) answering one integer, how many existing rows the migration would refuse (a validating constraint's violators) or rewrite.
The [store's migration tests](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/store_test.go) require a census for each new migration.
A migration that cannot refuse or rewrite a row states why in a comment and uses `select 0`, as `0054_message_delivery_acceptance.census.sql` does.
For a check constraint, write a census that counts the rows that fail the check, as `0053_asks_approval_kind_check.census.sql` does.
A census is written against the schema just before its migration, and the store's tests run every shipped census at exactly that schema and require it to answer (`TestEveryShippedCensusAnswersAtTheSchemaBeforeItsMigration`).
A deployment takes every census before any migration of its release applies, so a census names only what exists before its release.
One that names a table or column the database does not have refuses, even behind an earlier pending migration that may be what creates it:
the census cannot tell that from a typo without applying that migration, which takes the very locks it measures.
A release whose census reads what an earlier migration of the same release creates, renames or gives a new type therefore refuses every deploy, until a release carrying the earlier migration without the later one deploys first.
The store's tests find such a pair before it ships (`TestEveryShippedCensusNamesTheNewMigrationsItReads`, `pgmigratetest.CheckCensusNamesTheMigrationsItReads`):
a census that reads a table, column, function or type a migration from `censusRequiredFrom` on creates, renames or, for a column, gives a new type names that migration in a comment saying it ships in an earlier release.
A rename or a new type keeps the catalog row, so the check compares every object's name, and every column's type, before and after each migration.
Where releases split is not in the repository, so the comment is the author's word;
when both would ship together, split the release, or write the census without what the earlier one makes, which for a new table or column holds no row at deploy (`select 0` with a comment).
The runner never runs a census.
Exit 0 passes, 1 refuses (every reason is in the report), 2 the census could not be taken (no `DATABASE_URL`, no connection, a `search_path` naming no schema that exists, where `current_schema()` is null and the runner can create nothing, a migration set `pgmigrate.Load` refuses).

**A census is production-executed code, reviewed like the migration beside it.**
It runs as the service's own database role.
The read-only transaction stops every write, and the census's statement is sent through the extended protocol whatever the connection string asks for, so it cannot carry a second statement (a `commit` of its own, then a write).
Read-only does not stop `pg_terminate_backend` (which, as that role, ends the service's own sessions), `pg_cancel_backend`, advisory locks (`pg_try_advisory_*` included) or `pg_sleep`, nor a function that runs a query given as text (`query_to_xml` and its kin, `ts_stat`, `ts_rewrite`):
`pgmigrate.Load` refuses a census naming any of them, bare or quoted and in any case, anywhere outside its comments and string literals, and refuses a Unicode escape (`U&"…"`, `U&'…'`) outright, since one can spell any name and no census needs it.
`Load` finds the comments and literals as Postgres 18's lexer does (nested comments, `E'…'` escapes, continued and dollar-quoted literals), and the census runs with `standard_conforming_strings` on, `backslash_quote` at `safe_encoding` and `client_encoding` at `UTF8`, the settings the runner applies each migration with, so Postgres reads its literals the same way.
Review is the control past that, since any non-zero integer a census answers is printed.

**What the report prints:** counts, sizes (in KiB, MiB and GiB, or in bytes where a size above the limit would round to the limit's figure), versions, file names, the names of the enabled triggers of a table admitted for bounded writes, and session metadata (pid, role, application name, state, transaction age as Postgres measured it, to the microsecond, the figure the minute's bound is compared with;
query text only with every literal, number and comment replaced, "not visible" for a field Postgres hides, and "autovacuum worker" for one).
For a census that fails, its file name and the SQLSTATE;
Postgres's own message only when the error points into the census's own text (a position, which a parse or analysis error carries), since then it quotes that text and its identifiers.
An error raised while the census runs carries none, and its message is never printed:
a data exception's quotes the row value that failed to cast, and a `reg*` cast's (`regclass`, `regtype`, `regproc`) quotes the row's text under a class-42 SQLSTATE;
the advice about an earlier migration creating a missing name is given only for a name the census's own text spells.
The census writes nothing.
An argument `envoy-dispatch` does not know is refused with exit 2, never served, so an image that predates a subcommand cannot boot and migrate when a deployment asks it for one.

