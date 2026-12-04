/** A large seeded corpus written once per worker and put back by SQL for each later row that reads
 *  it (dispatch://INFRA-7833, T6).
 *
 *  Every row of the real-stack suite starts from the database the reset empties (`resetDatabase`,
 *  e2e/seed.ts, which e2e/test.ts runs before each row), so a row reads nothing the row before it
 *  wrote. A few helpers then write a corpus that many rows read whole, through the API, for
 *  seconds a row: `seedReviewRoutes` (e2e/review-seed.ts), `seedThreads`
 *  (e2e/issue-page-threads.ts), `seedAskToday` (e2e/dashboard-seed.ts) and `seedWholeIssue`
 *  (e2e/issue-layout-seed.ts) go through here.
 *  Such a helper calls `seededCorpus`. The first row of a worker that asks for the corpus seeds it
 *  as before and then copies it into its stack's database (`snapshotCorpus`); each later row of
 *  that worker that asks for it, right after its own reset, puts the copy back (`restoreCorpus`),
 *  makes every server process forget the list answers it kept (`forgetListAnswers`, e2e/api.ts)
 *  while it replays what the corpus holds outside Postgres - its fakes' state, which nothing
 *  copies - through the helper's own `replay`, and runs any `holds` guard the helper names,
 *  dropping the snapshot, resetting again and seeding through the API where that guard fails.
 *
 *  WHAT A SNAPSHOT HOLDS. Every table of the reset's closure (`closureOf`) that holds rows, the
 *  rows of the node and tuple store the reset takes (`storeDeletes`: not the schema's own
 *  `supertag` and `attribute` nodes, which the reset keeps), and every trigger-written queue or
 *  derived table outside the closure that holds corpus state (`CorpusSchema.sideTables`:
 *  `search_term_queue`, `search_items_queue`, `pull_request_reads_owed`,
 *  `search_coverage_counts`, `search_coverage_deltas`, `search_coverage_issues`,
 *  `document_search`, `embeddings` and `session_projects`), each copied whole into a table of
 *  the schema `e2e_snapshots` named by the corpus's prefix and the table's name, made by `CREATE
 *  TABLE AS`, so it carries no key, no foreign key and no trigger of its own. A generated column is
 *  not copied: the restore's insert computes it again, and Postgres refuses a value for it. Every
 *  other column is copied verbatim, `search_term_queue.xid` included, so a later incremental pass's
 *  `pg_visible_in_snapshot` reads every copied queue row as committed. Beside the copies, in
 *  `e2e_snapshots.corpora`: the value of every sequence a column of the closure owns, which is
 *  every sequence the reset restarts; a fingerprint of the closure's, store's and side tables'
 *  columns; when the seed began; and the seed's answer as JSON. Sequences on `graph_tuples` and
 *  on `sideTables` are not set back, as the reset does not restart them: they only rise in a
 *  stack's database, so the rows the restore puts back still stand below them, and nothing reads
 *  those tables by an exact sequence value.
 *
 *  WHEN IT IS TAKEN. Once the server owes the corpus nothing (`awaitQuiet`): first wait until no
 *  settlement is owed (`doc_settlements_pending` empty), no row of a re-index queue names a source
 *  the corpus holds, no block-index debt sits in the closure's own markers and no delivery attempt
 *  is still pending (`quietReading`), then close every live document (`quiesceDocuments`), then
 *  confirm `quietReading` still holds. Waiting before `quiesceDocuments` is required: `Quiesce`
 *  stops every armed settle timer ("Quiesce cancels this document's settlement",
 *  `packages/envoy/internal/dispatch/docs/service.go`), so calling it first cancels the settlement
 *  of the seed's last document write and leaves its `doc_settlements_pending` row behind forever.
 *  Once `doc_settlements_pending` is empty, every durable document update the seed committed has
 *  already settled and committed (`clearSettlementPending`), so `quiesceDocuments` cancels no
 *  settlement the corpus needs and only closes open rooms and waits for post-commit cleanup. A
 *  debt the snapshot copied would come back with every restore and be worked off again in the
 *  middle of each row; a queue row outside the closure that it did not copy would be lost for
 *  good, the text it names left unindexed. The copy is taken in one REPEATABLE READ transaction
 *  that reads the same conditions again first, so it copies the state those reads found and
 *  nothing written after them, and holds a single consistent snapshot across paired tables
 *  (`search_term_totals` + `search_term_stats` + `search_term_queue`; `search_coverage_counts` +
 *  `search_coverage_deltas` + `search_coverage_issues`).
 *
 *  HOW IT IS PUT BACK. In one transaction (one DO block), after the reset has committed: with
 *  `session_replication_role` set to `replica` for that transaction, so no trigger and no
 *  foreign-key check runs while the rows go back in - a trigger would log each insert again, beside
 *  the log rows the snapshot already holds. Postgres lets a superuser alone set it, and the
 *  harness's own Postgres signs in as its superuser (`postgres`, e2e/harness-postgres.ts); a login
 *  that may not is refused by name, and nothing is restored. The transaction takes the reset's
 *  locks in the reset's way (`lockEveryTable`, the comment above `resetDatabaseOnce` in
 *  e2e/seed.ts says why), on the closure, the store's two tables, the drained re-index queues and
 *  the copied side tables, and under them empties the closure, the store's scenario rows, the
 *  drained queues and the side tables: the server's background writers can insert between the
 *  reset's commit and the restore's, and the reset's own deletes fire triggers into those tables
 *  outside the closure (`search_term_queue`, `search_items_queue`, `refs_forms_owed_delete`,
 *  `search_coverage_*`, `projects_session_projects_swept`). The drained re-index queues
 *  (`CorpusSchema.drainedQueues`) are left empty: the snapshot was taken with no row of them
 *  naming a source of the corpus, so what they hold now is only what the reset's deletes wrote for
 *  the copy of this corpus the row before emptied, under the very ids the restore brings back, and
 *  rows naming sources no table holds. Every other copied table - closure, store scenario rows and
 *  `sideTables` - is filled back from its snapshot copy with `OVERRIDING SYSTEM VALUE`, then the
 *  people and sessions the reset inserted are put back where the snapshot lacks them (the
 *  snapshot's rows win), and every closure sequence is set to the value it held.
 *
 *  WHICH SNAPSHOT IS RESTORED. The one of the corpus's key, a string naming the helper and the
 *  arguments that shape what it writes, so each variant is a corpus of its own; only one this
 *  worker process took itself, since a database a developer names outlives the run and the seed's
 *  code may have changed since; only while its fingerprint is the schema's now, since a migration
 *  between two rows changes what a copy must hold; and only while it is younger than its
 *  corpus's `maxAgeMs` and from today, UTC, since its rows keep the times the seed stamped and a
 *  page reads them against the clock. Any other is dropped, and the corpus seeded and taken again.
 *  The snapshot lives in the stack's database, which one worker alone uses (e2e/harness-pool.ts).
 */
import { createHash } from "node:crypto";

import { forgetListAnswers, quiesceDocuments, resetLogins, runBlockIndexPass } from "./api";
import { awaitFact } from "./local-instance-support";
import { sql } from "./psql";
import {
  closureOf,
  lockEveryTable,
  ownedSequencesOf,
  regclassArray,
  resetDatabase,
  resetTables,
  signedInRows,
  sqlLiteral,
  storeDeletes,
} from "./seed";
import { utcDay } from "./visual-day";

/** The tables a snapshot copies and a restore puts back, named as the reset names what it
 *  empties. `harnessSchema` is the Dispatch server's; e2e/__tests__/corpus-snapshot.test.ts names a
 *  small one of its own. */
export interface CorpusSchema {
  /** The tables the reset names, whose closure (`closureOf`) a snapshot copies. */
  readonly tables: readonly string[];
  /** The tables outside the closure that a scenario writes rows of, each with the predicate of
   *  the rows the reset keeps, which a snapshot does not copy and a restore leaves. */
  readonly store: readonly { readonly table: string; readonly keep: string }[];
  /** The logins whose `people` and `user_sessions` rows the reset inserts again
   *  (`signedInRows`), which a restore puts back where its snapshot holds none. */
  readonly logins: readonly string[];
  /** The re-index queues outside the closure that `quietReading` drains for the corpus before the
   *  snapshot is taken, and that a restore empties: what they hold at a restore is owed for rows
   *  the reset took, not for the corpus the restore puts back. */
  readonly drainedQueues: readonly string[];
  /** The trigger-written queues and derived tables outside the closure that are not drained to
   *  empty before the snapshot (and any table paired with them, such as `search_coverage_counts`):
   *  the snapshot copies their rows whole (every non-generated column, including `xid` and serial
   *  or identity ids), and the restore locks, empties and fills them back from the snapshot's copy
   *  under `session_replication_role = replica`. Their owned sequences are not set back, as the
   *  reset never restarts them. */
  readonly sideTables: readonly string[];
}

/** The Dispatch server's tables: the reset's (e2e/seed.ts), the three re-index queues drained
 *  before snapshot (`drainedQueues`), and the trigger-written queues and derived tables outside
 *  the closure whose rows a snapshot copies and a restore puts back (`sideTables`). Tables outside
 *  the closure that are intentionally left as they are: `comment_watermarks` (monotonic ETag
 *  validator counter that only ever rises), `session_reached_projects` (never emptied by reset,
 *  paired with `session_owners` and `route_roster`), `owner_lock_legacy_mark` (triggered only by
 *  `dashboard_builds` and `server_processes`, never reset), and `route_roster_session_projects`
 *  (triggered only by `route_roster`, never reset). */
export const harnessSchema: CorpusSchema = {
  drainedQueues: ["refs_grammar_owed", "refs_forms_owed", "block_grammar_owed"],
  logins: resetLogins,
  sideTables: [
    "search_term_queue",
    "search_items_queue",
    "pull_request_reads_owed",
    "search_coverage_counts",
    "search_coverage_deltas",
    "search_coverage_issues",
    "document_search",
    "embeddings",
    "session_projects",
  ],
  store: storeDeletes,
  tables: resetTables,
};

/** The schema the snapshots are kept in, in the stack's own database. No foreign key reaches a
 *  table of it, so the reset never empties it. */
const snapshotSchema = "e2e_snapshots";

/** The table that names each snapshot: one row per corpus key. */
const corporaTable = `${snapshotSchema}.corpora`;

/** The words a restore refuses a login that may not set `session_replication_role` with. */
export const replicationRoleRefusal = "may not set session_replication_role";

/** The prefix of every copy of the corpus `key`: a letter and ten hex digits of the key's hash, so
 *  a copy's name, the prefix and a table's name, fits Postgres's 63 bytes whatever the key says. */
function prefixOf(key: string): string {
  return `c${createHash("sha256").update(key).digest("hex").slice(0, 10)}`;
}

/** Every table a snapshot of `schema` covers, as one SQL expression of type regclass[]: the
 *  closure, the store's tables and the copied side tables outside the closure. */
function coveredTables(schema: CorpusSchema): string {
  const extra = [...schema.store.map((entry) => entry.table), ...schema.sideTables];
  return extra.length === 0
    ? closureOf(schema.tables)
    : `(${closureOf(schema.tables)} || ${regclassArray(extra)})`;
}

/** The fingerprint of the tables `tables` (an SQL regclass[]) as they stand: an md5 over each one's
 *  name and each column's name, type, generation and identity. A table that joins the closure, a
 *  column added, dropped or retyped, each changes it, and the catalogue read is one statement. */
function fingerprintOf(tables: string): string {
  return `(SELECT md5(string_agg(format('%s %s %s %s %s', a.attrelid::regclass, a.attname,
              format_type(a.atttypid, a.atttypmod), a.attgenerated, a.attidentity), E'\\n'
              ORDER BY a.attrelid::regclass::text, a.attnum))
          FROM pg_attribute a
          WHERE a.attrelid = ANY (${tables}::oid[]) AND a.attnum > 0 AND NOT a.attisdropped)`;
}

/** The PL/pgSQL that copies the rows of `target` that `where` (SQL text, empty for all) selects
 *  into the snapshot table `<prefix>_<table>`, every column but a generated one, and adds the copy
 *  to the block's `copies`. It reads and writes the block's `target`, `columns`, `copy_name` and
 *  `copies`. */
function copyBlock(prefix: string, where: string): string {
  return `SELECT string_agg(quote_ident(a.attname), ', ' ORDER BY a.attnum) INTO columns
          FROM pg_attribute a
          WHERE a.attrelid = target AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = '';
        copy_name := ${sqlLiteral(`${prefix}_`)} || replace(target::text, '.', '_');
        IF octet_length(copy_name) > 63 THEN
          RAISE EXCEPTION 'snapshot: the copy of % would be named %, past the 63 bytes a name holds',
            target, copy_name;
        END IF;
        EXECUTE format('CREATE TABLE ${snapshotSchema}.%I AS SELECT %s FROM %s ${where.replaceAll("'", "''")}',
          copy_name, columns, target);
        copies := copies || jsonb_build_array(jsonb_build_object(
          'table', target::text, 'copy', copy_name, 'columns', columns));`;
}

/** The PL/pgSQL that drops every copy the snapshot of `key` made and the snapshot's row of
 *  `corporaTable`, where it holds one. It reads and writes the block's `earlier text`. */
function dropCopiesBlock(key: string): string {
  return `FOR earlier IN
          SELECT jsonb_array_elements(c.copies) ->> 'copy' FROM ${corporaTable} c
            WHERE c.key = ${sqlLiteral(key)}
        LOOP
          EXECUTE format('DROP TABLE IF EXISTS ${snapshotSchema}.%I', earlier);
        END LOOP;
        DELETE FROM ${corporaTable} WHERE key = ${sqlLiteral(key)};`;
}

/** Whether this database holds `corporaTable`, which the first snapshot taken in it makes. */
async function corporaExist(): Promise<boolean> {
  return (await sql(`SELECT to_regclass(${sqlLiteral(corporaTable)}) IS NOT NULL`)) === "t";
}

/**
 * Copies the corpus a seed has just written, as `key`, with the seed's answer `value` and the
 * moment the seed began, `seededAt` (milliseconds since the epoch), replacing any snapshot the key
 * had. `quiet`, where given, is an SQL expression that reads what the server still owes the corpus,
 * empty for nothing (`quietReading`): the copy reads it first, in its own transaction, and refuses
 * with what it read rather than copy a corpus with a debt.
 */
export async function snapshotCorpus(
  schema: CorpusSchema,
  key: string,
  value: unknown,
  seededAt: number,
  quiet?: string
): Promise<void> {
  const prefix = prefixOf(key);
  const covered = coveredTables(schema);
  const sideTargets = regclassArray(schema.sideTables);
  const storeCopies = schema.store
    .map(
      (entry) => `target := ${sqlLiteral(entry.table)}::regclass;
        ${copyBlock(prefix, `WHERE NOT (${entry.keep})`)}`
    )
    .join("\n        ");
  await sql(
    "BEGIN ISOLATION LEVEL REPEATABLE READ",
    `DO $$
      DECLARE
        targets regclass[] := ${closureOf(schema.tables)};
        target regclass;
        holds_rows boolean;
        columns text;
        copy_name text;
        copies jsonb := '[]';
        sequences jsonb := '[]';
        sequence_name regclass;
        held_value bigint;
        called boolean;
        earlier text;
        owed text;
      BEGIN
        ${
          quiet === undefined
            ? ""
            : `owed := ${quiet};
        IF owed <> '' THEN
          RAISE EXCEPTION 'snapshot: the server owes the corpus %', owed;
        END IF;`
        }
        IF to_regnamespace(${sqlLiteral(snapshotSchema)}) IS NULL THEN
          CREATE SCHEMA ${snapshotSchema};
        END IF;
        IF to_regclass(${sqlLiteral(corporaTable)}) IS NULL THEN
          CREATE TABLE ${corporaTable} (
            key text PRIMARY KEY,
            seeded_at timestamptz NOT NULL,
            fingerprint text NOT NULL,
            copies jsonb NOT NULL,
            sequences jsonb NOT NULL,
            value jsonb NOT NULL
          );
        END IF;
        ${dropCopiesBlock(key)}
        FOREACH target IN ARRAY targets || ${sideTargets} LOOP
          EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s)', target) INTO holds_rows;
          CONTINUE WHEN NOT holds_rows;
          ${copyBlock(prefix, "")}
        END LOOP;
        ${storeCopies}
        -- The sequences the reset restarts: those a column of the closure owns
        -- (ownedSequencesOf), whatever their table holds.
        FOR sequence_name IN
          SELECT DISTINCT s.oid::regclass
            ${ownedSequencesOf("targets")}
        LOOP
          EXECUTE format('SELECT last_value, is_called FROM %s', sequence_name)
            INTO held_value, called;
          sequences := sequences || jsonb_build_array(jsonb_build_object(
            'sequence', sequence_name::text, 'last_value', held_value, 'is_called', called));
        END LOOP;
        INSERT INTO ${corporaTable} (key, seeded_at, fingerprint, copies, sequences, value)
          VALUES (${sqlLiteral(key)}, ${sqlLiteral(new Date(seededAt).toISOString())}::timestamptz,
            ${fingerprintOf(covered)}, copies, sequences, ${sqlLiteral(JSON.stringify(value))}::jsonb);
      END
    $$`,
    "COMMIT"
  );
}

/** A snapshot as the stack's database holds it. */
export interface HeldCorpus {
  /** When the seed it copied began, in milliseconds since the epoch. */
  readonly seededAt: number;
  /** Whether the tables it covers stand as they stood when it was taken (`fingerprintOf`). */
  readonly current: boolean;
  /** The seed's answer, as JSON gave it back. */
  readonly value: unknown;
}

/** The snapshot of `key` this database holds, or undefined where it holds none. */
export async function heldCorpus(
  schema: CorpusSchema,
  key: string
): Promise<HeldCorpus | undefined> {
  if (!(await corporaExist())) return undefined;
  return corpusRow(schema, key);
}

/** The snapshot of `key` as `corporaTable` holds it, or undefined where it holds none, read
 *  without asking first whether that table exists: a caller in a process that took a snapshot in
 *  this database, which made the table or found it there, reads through here. */
async function corpusRow(schema: CorpusSchema, key: string): Promise<HeldCorpus | undefined> {
  const row = await sql(
    `SELECT json_build_object('seededAt', extract(epoch FROM seeded_at) * 1000,
              'current', fingerprint = ${fingerprintOf(coveredTables(schema))}, 'value', value)
       FROM ${corporaTable} WHERE key = ${sqlLiteral(key)}`
  );
  if (row === "") return undefined;
  const held = JSON.parse(row) as { seededAt: number; current: boolean; value: unknown };
  return { current: held.current, seededAt: Number(held.seededAt), value: held.value };
}

/** The schema-qualified copy table `e2e_snapshots.<copy>` holding `table`'s rows for snapshot
 *  `key`, or undefined where no snapshot of `key` copied `table`. */
export async function snapshotCopyOf(key: string, table: string): Promise<string | undefined> {
  if (!(await corporaExist())) return undefined;
  const copy = await sql(
    `SELECT format('${snapshotSchema}.%I', entry ->> 'copy')
       FROM ${corporaTable} c, jsonb_array_elements(c.copies) entry
      WHERE c.key = ${sqlLiteral(key)}
        AND (entry ->> 'table')::regclass = ${sqlLiteral(table)}::regclass`
  );
  return copy === "" ? undefined : copy;
}

/** Drops the snapshot of `key` and every copy it made, where this database holds one. */
export async function dropCorpus(key: string): Promise<void> {
  await sql(`DO $$
    DECLARE
      earlier text;
    BEGIN
      IF to_regclass(${sqlLiteral(corporaTable)}) IS NULL THEN
        RETURN;
      END IF;
      ${dropCopiesBlock(key)}
    END
  $$`);
  takenHere.delete(key);
}

/**
 * Puts the snapshot of `key` back into the database the row's reset emptied, in one transaction
 * (the head of this file says how, and why each step). It refuses, and changes nothing, where the
 * login may not set `session_replication_role`, where the database holds no snapshot of `key`, or
 * where the tables it covers no longer stand as they stood when it was taken.
 */
export async function restoreCorpus(schema: CorpusSchema, key: string): Promise<void> {
  const covered = coveredTables(schema);
  const lockedBeside = regclassArray([
    ...schema.store.map((entry) => entry.table),
    ...schema.drainedQueues,
    ...schema.sideTables,
  ]);
  const emptiedOutside = regclassArray([...schema.drainedQueues, ...schema.sideTables]);
  await sql(`DO $$
    DECLARE
      corpus record;
      targets regclass[];
      locked regclass[];
      target regclass;
      contended regclass;
      holders text;
      tries int := 0;
      entry jsonb;
    BEGIN
      -- No trigger and no foreign-key check for this transaction alone: set_config's third
      -- argument makes the setting this transaction's.
      BEGIN
        PERFORM set_config('session_replication_role', 'replica', true);
      EXCEPTION WHEN insufficient_privilege THEN
        RAISE EXCEPTION 'restore: the login % ${replicationRoleRefusal}, which a corpus''s restore sets to replica for its transaction so that no trigger and no foreign-key check runs while it inserts the snapshot''s rows; the harness''s own Postgres signs in as its superuser (e2e/harness-postgres.ts)',
          current_user USING ERRCODE = 'insufficient_privilege';
      END;
      -- No wait of this block has a bound of its own, as the reset's has none.
      PERFORM set_config('lock_timeout', '0', true);
      IF to_regclass(${sqlLiteral(corporaTable)}) IS NULL THEN
        RAISE EXCEPTION 'restore: this database holds no snapshot of %', ${sqlLiteral(key)};
      END IF;
      SELECT * INTO corpus FROM ${corporaTable} WHERE key = ${sqlLiteral(key)};
      IF NOT FOUND THEN
        RAISE EXCEPTION 'restore: this database holds no snapshot of %', ${sqlLiteral(key)};
      END IF;
      targets := ${closureOf(schema.tables)};
      locked := targets || ${lockedBeside};
      ${lockEveryTable("restore")}
      IF corpus.fingerprint IS DISTINCT FROM ${fingerprintOf(covered)} THEN
        RAISE EXCEPTION 'restore: the tables the snapshot of % covers have changed since it was taken',
          ${sqlLiteral(key)};
      END IF;
      -- What the server's writers put in the emptied tables since the reset committed, plus every
      -- drained queue and copied side table outside the closure (which the reset's deletes wrote
      -- into or dirty rows mutated). Each table is emptied without a probe first: this block holds
      -- ACCESS EXCLUSIVE on all of them and fires no trigger, so a DELETE of an empty table does
      -- nothing.
      FOREACH target IN ARRAY targets || ${emptiedOutside} LOOP
        EXECUTE format('DELETE FROM %s', target);
      END LOOP;
      ${schema.store.map((entry) => `DELETE FROM ${entry.table} WHERE NOT (${entry.keep});`).join("\n      ")}
      -- OVERRIDING SYSTEM VALUE puts back the value of an identity column GENERATED ALWAYS, which
      -- Postgres refuses otherwise; on any other column it changes nothing.
      FOR entry IN SELECT jsonb_array_elements(corpus.copies) LOOP
        EXECUTE format('INSERT INTO %s (%s) OVERRIDING SYSTEM VALUE SELECT %s FROM ${snapshotSchema}.%I',
          entry ->> 'table', entry ->> 'columns', entry ->> 'columns', entry ->> 'copy');
      END LOOP;
      ${signedInRows(schema.logins, " ON CONFLICT DO NOTHING")}
      FOR entry IN SELECT jsonb_array_elements(corpus.sequences) LOOP
        PERFORM setval((entry ->> 'sequence')::regclass, (entry ->> 'last_value')::bigint,
          (entry ->> 'is_called')::boolean);
      END LOOP;
    END
  $$`);
}

/** Whether a row of the re-index queue aliased `o` names a source the corpus holds: a comment, an
 *  ask or a message by its id, and a document - an `artifact` row, and a `scope` row, whose id is
 *  the document whose sources it re-indexes - by the artifact's. */
const namesACorpusSource = `CASE o.kind
      WHEN 'comment' THEN EXISTS (SELECT 1 FROM comments s WHERE s.id = o.id)
      WHEN 'ask' THEN EXISTS (SELECT 1 FROM asks s WHERE s.id = o.id)
      WHEN 'message' THEN EXISTS (SELECT 1 FROM messages s WHERE s.id = o.id)
      ELSE EXISTS (SELECT 1 FROM artifacts s WHERE s.id = o.id)
    END`;

/** One part of `quietReading`: `what`, counted, where the query `from` finds any. */
const owing = (what: string, from: string) =>
  `(SELECT count(*) || ' ${what}' FROM ${from} HAVING count(*) > 0)`;

/**
 * What the Dispatch server still owes the corpus its database holds, as one SQL expression: empty
 * where it owes nothing, else each debt counted. The queues outside the closure are read only for
 * rows that name a source the corpus holds: the reset's own deletes leave refs_forms_owed rows for
 * every source whose references it took (refs_forms_owed_delete), which name nothing the corpus
 * holds and which that queue's loop drains only every 30 s (`BlockIndexReconcileInterval`). The
 * markers inside the closure are read whole, since the snapshot copies them.
 */
const quietReading = `concat_ws('; ',
    ${owing("document settlement(s) owed", "doc_settlements_pending")},
    ${harnessSchema.drainedQueues
      .map((queue) =>
        owing(
          `row(s) of ${queue} naming a source of the corpus`,
          `${queue} o WHERE ${namesACorpusSource}`
        )
      )
      .join(",\n    ")},
    ${["comment_block_state", "message_block_state", "ask_block_state"]
      .map((table) =>
        owing(`row(s) of ${table} owed their blocks`, `${table} WHERE owed_at IS NOT NULL`)
      )
      .join(",\n    ")},
    ${owing("document version(s) owed their blocks", "document_block_versions WHERE version IS NULL")},
    ${owing("comment delivery attempt(s) pending", "comment_deliveries WHERE state = 'pending'")},
    ${owing("message delivery attempt(s) pending", "message_deliveries WHERE state = 'pending'")})`;

/** A tenth of a second between two reads of what the server owes, as the seeds' own waits read. */
const quietIntervalMs = 100;

/** Waits, within `boundMs`, until the server owes the corpus nothing (`quietReading`): first until
 *  every settlement the seed armed has committed (`doc_settlements_pending` empty) and every
 *  re-index, block-index and delivery debt has cleared (waking a block-index pass on every process
 *  whenever work is owed so it drains now rather than at its loop's next tick, up to 30 s away),
 *  then closes every live document (`quiesceDocuments`), then confirms `quietReading` still holds
 *  within the remaining budget. Waiting before `quiesceDocuments` is required because `Quiesce`
 *  stops every armed settle timer (`packages/envoy/internal/dispatch/docs/service.go`), which
 *  would cancel the settlement of the seed's last document write and leave its
 *  `doc_settlements_pending` row behind forever; once `doc_settlements_pending` is empty, every
 *  durable document update has already settled (`clearSettlementPending`), so `quiesceDocuments`
 *  cancels nothing the corpus needs. It fails at the bound, naming what was still owed, and
 *  nothing is copied. */
async function awaitQuiet(key: string, boundMs: number): Promise<void> {
  const deadline = Date.now() + boundMs;
  const readQuiet = async (): Promise<string> => {
    const first = await sql(`SELECT ${quietReading}`);
    if (first === "") return first;
    await runBlockIndexPass();
    return sql(`SELECT ${quietReading}`);
  };
  const untilQuiet = (within: number, fact: string) =>
    awaitFact({
      boundMs: within,
      fact,
      holds: (owed) => owed === "",
      intervalMs: quietIntervalMs,
      read: readQuiet,
      show: (owed) => owed,
    });
  await untilQuiet(boundMs, `the snapshot of ${key}: the server owes the corpus nothing`);
  await quiesceDocuments();
  const afterQuiesce = await readQuiet();
  if (afterQuiesce !== "") {
    const remaining = deadline - Date.now();
    if (remaining <= 0) {
      throw new Error(
        `the snapshot of ${key}: the server owes the corpus nothing after quiesce: ${afterQuiesce}`
      );
    }
    await untilQuiet(
      remaining,
      `the snapshot of ${key}: the server owes the corpus nothing after quiesce`
    );
  }
}

/** One corpus a helper writes, as `seededCorpus` takes it. */
export interface Corpus<Seed> {
  /** The helper and the arguments that shape what it writes, such as
   *  `seedThreads({"resolved":true})`: each variant is a snapshot of its own. An argument that
   *  shapes no record, such as the bound of a wait, is no part of it. */
  readonly key: string;
  /** The longest after its seed began that a snapshot may still be restored: below the shortest
   *  window of time the corpus's pages read its rows against, less what a row takes to reach the
   *  page that reads it. Each helper says what that window is. */
  readonly maxAgeMs: number;
  /** The bound of the wait for a server that owes the corpus nothing before it is copied: the
   *  caller's, as the bound of its seed's own waits is. */
  readonly boundMs: number;
  /** Writes the corpus into the database the row's reset emptied, and answers what its callers
   *  read of it, which must survive JSON: a snapshot keeps it as JSON. */
  readonly seed: () => Promise<Seed>;
  /** Puts back, after each restore, whatever of the corpus lives outside Postgres - the fakes'
   *  state the seed wrote - and any step the server must take again, given what the seed
   *  answered. It runs beside `forgetListAnswers`, so it reads no comment list and no activity
   *  feed. */
  readonly replay: (seed: Seed) => Promise<void>;
  /** Optional guard run after `replay` on a restored corpus: where it throws, the restored state
   *  is not usable on this process, so `seededCorpus` drops the snapshot, resets the database
   *  again and falls back to `seed`, snapshotting the fresh API seed in its place. */
  readonly holds?: (seed: Seed) => Promise<void>;
}

/** How a `seededCorpus` call came by its corpus: `seeded` where no current snapshot stood and it
 *  wrote one, `restored` where it put a snapshot back, or `reseeded` where a restore's `holds`
 *  guard failed and it dropped the snapshot, reset and seeded through the API instead. */
export type CorpusOutcome = "seeded" | "restored" | "reseeded";

/** When the seed of each snapshot this worker process took itself began (`seededAt`), by key: it
 *  restores only those (the head of this file says why), and reads a snapshot's age and day here,
 *  before any SQL. */
const takenHere = new Map<string, number>();

/** How each key's last `seededCorpus` call came by its corpus, in this process. */
const outcomes = new Map<string, CorpusOutcome>();

/** How the last `seededCorpus` call for `key` in this worker came by its corpus: `seeded` where it
 *  wrote it, `restored` where it put a snapshot back, `reseeded` where a restore failed its
 *  `holds` guard and fell back to the API seed, or undefined where none ran. A row that tests the
 *  restore itself reads it (e2e/corpus-snapshot.e2e.ts). */
export function lastCorpusOutcome(key: string): CorpusOutcome | undefined {
  return outcomes.get(key);
}

/**
 * The corpus `corpus` names, in the database the row's reset has just emptied: put back from this
 * stack's snapshot of it where this worker took one that may still be restored, else seeded and
 * then snapshotted. It is the row's first write after its reset: the restore empties the closure
 * again before it inserts (the head of this file says why), which would take anything the row
 * wrote first. It answers what the seed answered.
 */
export async function seededCorpus<Seed>(corpus: Corpus<Seed>): Promise<Seed> {
  const takenAt = takenHere.get(corpus.key);
  const now = Date.now();
  const held =
    takenAt !== undefined && now - takenAt < corpus.maxAgeMs && utcDay(takenAt) === utcDay(now)
      ? await corpusRow(harnessSchema, corpus.key)
      : undefined;
  let fallback = false;
  if (held?.current) {
    await restoreCorpus(harnessSchema, corpus.key);
    const value = held.value as Seed;
    // Each restored issue stands at the created_at and the last_seq it stood at in every row
    // before, which is what its activity feed's ETag hashes, so every process forgets the answers
    // it kept before anything reads one. No replay reads a comment list or an activity feed, so
    // the replay runs beside the forget, and the guard after both.
    await Promise.all([forgetListAnswers(), corpus.replay(value)]);
    try {
      await corpus.holds?.(value);
      outcomes.set(corpus.key, "restored");
      return value;
    } catch (error) {
      const detail = error instanceof Error ? error.message : String(error);
      console.warn(
        `corpus-snapshot: ${corpus.key} restore failed its check and falls back to the API seed: ${detail}`
      );
      fallback = true;
    }
  }
  takenHere.delete(corpus.key);
  await dropCorpus(corpus.key);
  if (fallback) {
    await resetDatabase();
  }
  const seededAt = Date.now();
  const value = await corpus.seed();
  await awaitQuiet(corpus.key, corpus.boundMs);
  await snapshotCorpus(harnessSchema, corpus.key, value, seededAt, quietReading);
  takenHere.set(corpus.key, seededAt);
  outcomes.set(corpus.key, fallback ? "reseeded" : "seeded");
  return value;
}
