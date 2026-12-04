/** SQL tests for `e2e/corpus-snapshot.ts` without a browser or a Dispatch server.
 *
 *  The snapshot and invalidation cases run on a database of their own on `LEGION_TEST_PG_DSN`,
 *  following `e2e/__tests__/psql-session.test.ts`: no privilege beyond creating a database is
 *  needed. The restore sets `session_replication_role = replica` for its transaction, which
 *  requires a superuser login — as the harness's own Postgres signs in as (`postgres`,
 *  `e2e/harness-postgres.ts`), while `LEGION_TEST_PG_DSN`'s `legion_test` login is not one. So
 *  the restore cases start one stack Postgres through `stackPostgres` when `DISPATCH_E2E_PG_BIN`
 *  or `DISPATCH_E2E_PG_IMAGE` names a provider, and skip with a line naming both when neither is
 *  set (as `e2e/__tests__/second-global-setup.test.ts` does). */
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { execFile } from "node:child_process";
import { randomUUID } from "node:crypto";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import {
  type CorpusSchema,
  dropCorpus,
  harnessSchema,
  heldCorpus,
  replicationRoleRefusal,
  restoreCorpus,
  snapshotCopyOf,
  snapshotCorpus,
} from "../corpus-snapshot";
import {
  pgBinVariable,
  pgConnectionsVariable,
  pgImageVariable,
  type StackDatabase,
  stackPostgres,
} from "../harness-postgres";
import { dropDatabase, resetSession, sql, sqlAt } from "../psql";
import { closureOf, signedInRows, sqlLiteral, storeDeletes } from "../seed";

const execFileAsync = promisify(execFile);
const envoyDirectory = fileURLToPath(new URL("../../../envoy", import.meta.url));
const withoutPsql = hostTool("psql") === null;
const goTool = hostTool("go");

/** The server `LEGION_TEST_PG_DSN` names, for the privilege-free snapshot cases. */
const server = process.env.LEGION_TEST_PG_DSN ?? "";
const missingServer = [
  ...(withoutPsql ? ["psql on this host's PATH"] : []),
  ...(server === ""
    ? ["LEGION_TEST_PG_DSN, naming a server this run may create a database on"]
    : []),
];
const liveServer = missingServer.length === 0;
if (!liveServer) {
  console.warn(
    `Skipped the snapshot SQL tests in ${import.meta.path}. This run does not have: ` +
      `${missingServer.join("; ")}. Supply what is missing and run the tests again.`
  );
}

/** The Postgres provider for the restore cases, whose login is a superuser. */
const hasProvider = [pgBinVariable, pgImageVariable].some(
  (variable) => (process.env[variable] ?? "").trim() !== ""
);
const missingProvider = [
  ...(withoutPsql ? ["psql on this host's PATH"] : []),
  ...(hasProvider
    ? []
    : [`${pgBinVariable} or ${pgImageVariable}, naming a Postgres whose login is a superuser`]),
];
const liveRestore = missingProvider.length === 0;
if (!liveRestore) {
  console.warn(
    `Skipped the restore SQL tests in ${import.meta.path}. This run does not have: ` +
      `${missingProvider.join("; ")}. Supply what is missing and run the tests again.`
  );
}

/** Real-schema restore cases migrate a fresh stack Postgres with the server's own migration
 *  runner, so they need both a superuser Postgres provider and `go`. */
const missingRealSchema = [
  ...missingProvider,
  ...(goTool === null ? ["go on this host's PATH (to apply the Dispatch migrations)"] : []),
];
const liveRealSchema = missingRealSchema.length === 0;
if (!liveRealSchema) {
  console.warn(
    `Skipped the real-schema restore SQL tests in ${import.meta.path}. This run does not have: ` +
      `${missingRealSchema.join("; ")}. Supply what is missing and run the tests again.`
  );
}

/** A small schema exercising every shape the Dispatch schema holds: named tables, foreign-key
 *  children reached only by the closure (`issue_notes`, `empty_notes`), a stored generated column
 *  (`issues.title_upper`), a serial sequence (`events.id`), a GENERATED ALWAYS identity column
 *  (`audit_log.id`), a drained queue outside the closure (`issues_queue_trigger` -> `owed_queue`),
 *  a copied trigger-written queue outside the closure (`issues_term_queue_trigger` -> `term_queue`
 *  with an `xid8` column), the scenario/schema split of `graph_nodes` and `graph_tuples`, and
 *  `people` / `user_sessions` reconciled on restore. */
const miniSchema: CorpusSchema = {
  drainedQueues: ["owed_queue"],
  logins: ["alice", "bob"],
  sideTables: ["term_queue"],
  store: [
    { keep: "from_kind IN ('supertag', 'attribute')", table: "graph_tuples" },
    { keep: "kind IN ('supertag', 'attribute')", table: "graph_nodes" },
  ],
  tables: ["people", "user_sessions", "projects", "issues", "events", "audit_log"],
};

/** Installs `miniSchema` into the current database, with the schema's own graph rows seeded once
 *  as migration 20261109051232 seeds them. */
async function installMiniSchema(): Promise<void> {
  await sql(`
    CREATE TABLE people (
      email text PRIMARY KEY
    );
    CREATE TABLE user_sessions (
      login text PRIMARY KEY,
      generation integer NOT NULL DEFAULT 0
    );
    CREATE TABLE graph_nodes (
      kind text NOT NULL,
      id text NOT NULL,
      label text NOT NULL,
      PRIMARY KEY (kind, id)
    );
    CREATE TABLE graph_tuples (
      seq bigserial PRIMARY KEY,
      from_kind text NOT NULL,
      from_id text NOT NULL,
      predicate text NOT NULL,
      to_id text NOT NULL
    );
    CREATE TABLE projects (
      key text PRIMARY KEY,
      name text NOT NULL
    );
    CREATE TABLE issues (
      key text PRIMARY KEY,
      project_key text NOT NULL REFERENCES projects(key) ON DELETE CASCADE,
      title text NOT NULL,
      title_upper text GENERATED ALWAYS AS (upper(title)) STORED,
      node_kind text,
      node_id text,
      FOREIGN KEY (node_kind, node_id) REFERENCES graph_nodes(kind, id)
    );
    CREATE TABLE issue_notes (
      id text PRIMARY KEY,
      issue_key text NOT NULL REFERENCES issues(key) ON DELETE CASCADE,
      body text NOT NULL
    );
    CREATE TABLE empty_notes (
      id text PRIMARY KEY,
      issue_key text NOT NULL REFERENCES issues(key) ON DELETE CASCADE,
      body text NOT NULL
    );
    CREATE TABLE events (
      id bigserial PRIMARY KEY,
      issue_key text NOT NULL REFERENCES issues(key) ON DELETE CASCADE,
      body text NOT NULL
    );
    CREATE TABLE audit_log (
      id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
      note text NOT NULL
    );
    CREATE TABLE owed_queue (
      kind text NOT NULL,
      id text NOT NULL,
      PRIMARY KEY (kind, id)
    );
    CREATE FUNCTION queue_issue_write() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN
      INSERT INTO owed_queue (kind, id) VALUES ('issue', NEW.key) ON CONFLICT DO NOTHING;
      RETURN NEW;
    END;
    $$;
    CREATE TRIGGER issues_queue_trigger
      AFTER INSERT ON issues FOR EACH ROW EXECUTE FUNCTION queue_issue_write();
    CREATE TABLE term_queue (
      id bigserial PRIMARY KEY,
      xid xid8 NOT NULL DEFAULT pg_current_xact_id(),
      op text NOT NULL,
      issue_key text NOT NULL,
      old_title text
    );
    CREATE FUNCTION queue_term_change() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN
      IF TG_OP = 'DELETE' THEN
        INSERT INTO term_queue (op, issue_key, old_title) VALUES ('DELETE', OLD.key, OLD.title);
      ELSIF TG_OP = 'UPDATE' THEN
        INSERT INTO term_queue (op, issue_key, old_title) VALUES ('UPDATE', NEW.key, OLD.title);
      ELSE
        INSERT INTO term_queue (op, issue_key, old_title) VALUES ('INSERT', NEW.key, NULL);
      END IF;
      RETURN NULL;
    END;
    $$;
    CREATE TRIGGER issues_term_queue_trigger
      AFTER INSERT OR UPDATE OR DELETE ON issues FOR EACH ROW EXECUTE FUNCTION queue_term_change();
    INSERT INTO graph_nodes (kind, id, label) VALUES
      ('supertag', 'requirement', 'Requirement'),
      ('attribute', 'serves', 'Serves');
    INSERT INTO graph_tuples (from_kind, from_id, predicate, to_id) VALUES
      ('supertag', 'requirement', 'has_attr', 'serves');
  `);
}

/** Seeds one non-trivial corpus into `miniSchema` and clears `owed_queue` as a drained server
 *  leaves it. */
async function seedMiniCorpus(): Promise<void> {
  await sql(`
    INSERT INTO people (email) VALUES ('alice'), ('bob'), ('charlie');
    -- alice stands at generation 2 so the test proves the snapshot's row wins over the reset's
    -- generation 0; bob is omitted so the test proves reconciliation puts his generation-0 row
    -- back without colliding with alice's.
    INSERT INTO user_sessions (login, generation) VALUES ('alice', 2), ('charlie', 0);
    INSERT INTO graph_nodes (kind, id, label) VALUES
      ('issue', 'n-1', 'First node'),
      ('comment', 'n-2', 'Second node');
    INSERT INTO graph_tuples (from_kind, from_id, predicate, to_id) VALUES
      ('issue', 'n-1', 'mentions', 'n-2'),
      ('comment', 'n-2', 'in', 'n-1');
    INSERT INTO projects (key, name) VALUES ('CORE', 'Core');
    INSERT INTO issues (key, project_key, title, node_kind, node_id) VALUES
      ('CORE-1', 'CORE', 'First issue', 'issue', 'n-1'),
      ('CORE-2', 'CORE', 'Second issue', NULL, NULL);
    INSERT INTO issue_notes (id, issue_key, body) VALUES
      ('note-1', 'CORE-1', 'Reached through the closure alone');
    INSERT INTO events (issue_key, body) VALUES
      ('CORE-1', 'opened'),
      ('CORE-1', 'commented'),
      ('CORE-2', 'opened');
    INSERT INTO audit_log (note) VALUES ('entry one'), ('entry two');
    DELETE FROM owed_queue;
  `);
}

/** Reads every row of every table in `closureOf(miniSchema.tables)` plus `graph_nodes` and
 *  `graph_tuples`, keyed by table name, as sorted JSON lines, so any table left out of a restore
 *  differs under its own name. */
async function readEveryCoveredTable(): Promise<Record<string, string[]>> {
  const names = (
    await sql(`
      SELECT rel::text FROM unnest(${closureOf(miniSchema.tables)} || ARRAY['graph_nodes', 'graph_tuples']::regclass[]) AS rel
      ORDER BY rel::text
    `)
  )
    .split("\n")
    .filter((line) => line !== "");
  const out: Record<string, string[]> = {};
  for (const name of names) {
    const raw = await sql(
      `SELECT coalesce(json_agg(row_to_json(t)::text ORDER BY row_to_json(t)::text), '[]'::json) FROM ${name} t`
    );
    out[name] = JSON.parse(raw) as string[];
  }
  return out;
}

/** Reads every owned sequence of `miniSchema`'s closure, as `sequence -> { last_value, is_called }`. */
async function readOwnedSequences(): Promise<
  Record<string, { readonly last_value: number; readonly is_called: boolean }>
> {
  const names = (
    await sql(`
      SELECT DISTINCT s.oid::regclass::text
        FROM pg_class s
        JOIN pg_depend d ON d.classid = 'pg_class'::regclass AND d.objid = s.oid
          AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')
        WHERE s.relkind = 'S' AND d.refobjid = ANY ((${closureOf(miniSchema.tables)})::oid[])
        ORDER BY 1
    `)
  )
    .split("\n")
    .filter((line) => line !== "");
  const out: Record<string, { readonly last_value: number; readonly is_called: boolean }> = {};
  for (const name of names) {
    const raw = await sql(
      `SELECT json_build_object('last_value', last_value, 'is_called', is_called) FROM ${name}`
    );
    out[name] = JSON.parse(raw) as { readonly last_value: number; readonly is_called: boolean };
  }
  return out;
}

describe.skipIf(!liveServer)("snapshot SQL on LEGION_TEST_PG_DSN", () => {
  const database = `dispatch_corpus_snap_${randomUUID().replaceAll("-", "_")}`;
  let restoreNames: (() => void) | undefined;

  beforeAll(
    async () => {
      await sqlAt(server, [`create database ${database}`]);
      const url = new URL(server);
      url.pathname = `/${database}`;
      restoreNames = captureEnvironment([
        "DATABASE_URL",
        "PLAYWRIGHT_BASE_URL",
        "PLAYWRIGHT_DATABASE_URL",
      ]);
      resetSession();
      process.env.DATABASE_URL = url.href;
      delete process.env.PLAYWRIGHT_BASE_URL;
      delete process.env.PLAYWRIGHT_DATABASE_URL;
      await installMiniSchema();
      await seedMiniCorpus();
    },
    // Creating the scratch database and installing the schema runs psql via sqlAt, whose child is
    // bounded nowhere; sixty seconds matches psql-session.test.ts so a hung create stops cleanly.
    60_000
  );

  afterAll(
    async () => {
      restoreNames?.();
      resetSession();
      await dropDatabase(server, database);
    },
    // Dropping the scratch database runs dropDatabase via sqlAt, whose child is bounded nowhere;
    // sixty seconds matches psql-session.test.ts so a stuck drop does not hang the runner.
    60_000
  );

  test("a snapshot refuses when the quiet check reports owed work, copying nothing", async () => {
    await expect(
      snapshotCorpus(
        miniSchema,
        "owed",
        { ok: true },
        Date.now(),
        "'2 document settlement(s) owed'"
      )
    ).rejects.toThrow("snapshot: the server owes the corpus 2 document settlement(s) owed");
    expect(await heldCorpus(miniSchema, "owed")).toBeUndefined();
  });

  test("a table added to the closure invalidates a held snapshot and dropCorpus cleans it up", async () => {
    const seededAt = Date.now();
    await snapshotCorpus(miniSchema, "mini-schema-change", { issue: "CORE-1" }, seededAt);
    const before = await heldCorpus(miniSchema, "mini-schema-change");
    expect(before).toBeDefined();
    expect(before?.current).toBe(true);
    expect(before?.value).toEqual({ issue: "CORE-1" });

    // Adding a table whose foreign key reaches `issues` adds it to `closureOf(miniSchema.tables)`,
    // changing the fingerprint so the held snapshot is no longer current.
    await sql(`
      CREATE TABLE issue_extra (
        id text PRIMARY KEY,
        issue_key text NOT NULL REFERENCES issues(key) ON DELETE CASCADE
      )
    `);
    try {
      const after = await heldCorpus(miniSchema, "mini-schema-change");
      expect(after).toBeDefined();
      expect(after?.current).toBe(false);
    } finally {
      await sql("DROP TABLE IF EXISTS issue_extra");
    }

    await dropCorpus("mini-schema-change");
    expect(await heldCorpus(miniSchema, "mini-schema-change")).toBeUndefined();
    const leftover = await sql(
      "SELECT count(*) FROM pg_tables WHERE schemaname = 'e2e_snapshots' AND tablename <> 'corpora'"
    );
    expect(leftover).toBe("0");
  });

  test("a login that may not set session_replication_role is refused loudly by restoreCorpus", async () => {
    const canSet =
      (await sql("SELECT has_parameter_privilege('session_replication_role', 'SET')")) === "t";
    if (canSet) return;
    await snapshotCorpus(miniSchema, "mini-nosuper", { ok: true }, Date.now());
    await expect(restoreCorpus(miniSchema, "mini-nosuper")).rejects.toThrow(replicationRoleRefusal);
    await dropCorpus("mini-nosuper");
  });
});

describe.skipIf(!liveRestore)("restore SQL on a superuser stack Postgres", () => {
  let stack: StackDatabase | undefined;
  let restoreNames: (() => void) | undefined;

  // Registered before `temporaryDirectory` so Bun runs this stop hook before the fixture deletes
  // the cluster's data directory under a live postmaster.
  afterAll(
    async () => {
      restoreNames?.();
      resetSession();
      await stack?.stop(false);
    },
    // Stopping the temporary Postgres cluster waits on pg_ctl stop -w, bounded by PGCTLTIMEOUT
    // rather than by this file; sixty seconds leaves room for an immediate shutdown under load.
    60_000
  );

  const dir = temporaryDirectory("dispatch-corpus-snapshot-");

  beforeAll(
    async () => {
      const provider = stackPostgres({
        dir,
        env: {
          ...process.env,
          // Avoid invoking `go run` for the connection limit: one test psql needs twenty slots.
          [pgConnectionsVariable]: "20",
        },
        run: `corpus-snapshot-${randomUUID().slice(0, 8)}`,
      });
      if (provider === undefined) {
        throw new Error("expected a stackPostgres provider when liveRestore is true");
      }
      stack = await provider.start(0);
      restoreNames = captureEnvironment([
        "DATABASE_URL",
        "PLAYWRIGHT_BASE_URL",
        "PLAYWRIGHT_DATABASE_URL",
      ]);
      resetSession();
      process.env.DATABASE_URL = stack.url;
      delete process.env.PLAYWRIGHT_BASE_URL;
      delete process.env.PLAYWRIGHT_DATABASE_URL;
      await installMiniSchema();
      await seedMiniCorpus();
    },
    // Starting one stack Postgres runs initdb, copies the template and waits for pg_ctl start;
    // two minutes matches harness-postgres.ts's own readyMs bound on a busy host.
    120_000
  );

  test("restoreCorpus puts back every closure table, sequence and graph row, reconciles logins and suppresses triggers", async () => {
    const seededAt = Date.now();
    const expectedTables = await readEveryCoveredTable();
    // Reconciliation puts bob's generation-0 session row back where the snapshot lacks it: the
    // seed omitted it, though a row of this file that ran first may have restored it already.
    const bobSession = JSON.stringify({ login: "bob", generation: 0 });
    if (!expectedTables.user_sessions.includes(bobSession)) {
      expectedTables.user_sessions = [...expectedTables.user_sessions, bobSession].sort();
    }
    const expectedSequences = await readOwnedSequences();

    await snapshotCorpus(miniSchema, "mini-full", { issue: "CORE-1" }, seededAt);

    // Emulate a row's reset followed by a dirty row's writes and background-writer leftovers:
    // empty every closure table and scenario graph row, restart sequences, re-insert reset logins
    // at generation 0, then add rows that must disappear on restore.
    await sql(`
      DELETE FROM issue_notes;
      DELETE FROM empty_notes;
      DELETE FROM events;
      DELETE FROM audit_log;
      DELETE FROM issues;
      DELETE FROM projects;
      DELETE FROM user_sessions;
      DELETE FROM people;
      DELETE FROM graph_tuples WHERE NOT (from_kind IN ('supertag', 'attribute'));
      DELETE FROM graph_nodes WHERE NOT (kind IN ('supertag', 'attribute'));
      ALTER SEQUENCE events_id_seq RESTART;
      ALTER SEQUENCE audit_log_id_seq RESTART;
      INSERT INTO people (email) VALUES ('alice'), ('bob');
      INSERT INTO user_sessions (login, generation) VALUES ('alice', 0), ('bob', 0);
      INSERT INTO projects (key, name) VALUES ('DIRTY', 'Dirty');
      INSERT INTO issues (key, project_key, title) VALUES ('DIRTY-1', 'DIRTY', 'Leftover');
      INSERT INTO empty_notes (id, issue_key, body) VALUES ('e-1', 'DIRTY-1', 'Should vanish');
      INSERT INTO graph_nodes (kind, id, label) VALUES ('comment', 'dirty-node', 'Dirty');
      INSERT INTO graph_tuples (from_kind, from_id, predicate, to_id) VALUES
        ('comment', 'dirty-node', 'mentions', 'n-1');
      INSERT INTO owed_queue (kind, id) VALUES ('comment', 'leftover-from-reset');
    `);

    await restoreCorpus(miniSchema, "mini-full");

    const actualTables = await readEveryCoveredTable();
    expect(actualTables).toEqual(expectedTables);
    expect(await readOwnedSequences()).toEqual(expectedSequences);
    // The trigger on `issues` writes to `owed_queue` on insert, and the dirty row left a row in
    // `owed_queue`; after restore it must be empty, proving both queue clearing and replica role.
    expect(await sql("SELECT count(*) FROM owed_queue")).toBe("0");

    // Sequences continue from their restored values without colliding with restored ids.
    expect(
      await sql(
        "WITH inserted AS (INSERT INTO events (issue_key, body) VALUES ('CORE-1', 'after') RETURNING id) SELECT id FROM inserted"
      )
    ).toBe("4");
    expect(
      await sql(
        "WITH inserted AS (INSERT INTO audit_log (note) VALUES ('after') RETURNING id) SELECT id FROM inserted"
      )
    ).toBe("3");
    await dropCorpus("mini-full");
  });

  test("restoreCorpus refuses when the schema changed after the snapshot was taken", async () => {
    await snapshotCorpus(miniSchema, "mini-schema-refusal", { ok: true }, Date.now());
    await sql("ALTER TABLE issue_notes ADD COLUMN extra text");
    try {
      await expect(restoreCorpus(miniSchema, "mini-schema-refusal")).rejects.toThrow(
        "have changed since it was taken"
      );
    } finally {
      await sql("ALTER TABLE issue_notes DROP COLUMN extra");
      await dropCorpus("mini-schema-refusal");
    }
  });

  test("snapshotCopyOf names a copied table's snapshot relation and undefined for an uncopied or dropped one", async () => {
    await snapshotCorpus(miniSchema, "mini-copy-lookup", { ok: true }, Date.now());
    try {
      const notesCopy = await snapshotCopyOf("mini-copy-lookup", "issue_notes");
      expect(notesCopy).toMatch(/^e2e_snapshots\.c[0-9a-f]{10}_issue_notes$/);
      expect(await snapshotCopyOf("mini-copy-lookup", "empty_notes")).toBeUndefined();
      const changed = await sql(
        `WITH updated AS (
           UPDATE ${notesCopy} SET body = 'tampered' WHERE id = 'note-1' RETURNING 1
         ) SELECT count(*) FROM updated`
      );
      expect(changed).toBe("1");
      await restoreCorpus(miniSchema, "mini-copy-lookup");
      expect(await sql("SELECT body FROM issue_notes WHERE id = 'note-1'")).toBe("tampered");
    } finally {
      await sql(
        "UPDATE issue_notes SET body = 'Reached through the closure alone' WHERE id = 'note-1'"
      );
      await dropCorpus("mini-copy-lookup");
    }
    expect(await snapshotCopyOf("mini-copy-lookup", "issue_notes")).toBeUndefined();
  });

  test("restoreCorpus puts back a trigger-written queue outside the closure as the snapshot held it and drops the reset's rows", async () => {
    const readTermQueue = async () =>
      JSON.parse(
        await sql(`
          SELECT coalesce(json_agg(json_build_object(
            'id', id, 'xid', xid::text, 'op', op, 'issue_key', issue_key, 'old_title', old_title
          ) ORDER BY id), '[]'::json) FROM term_queue
        `)
      ) as {
        readonly id: number;
        readonly xid: string;
        readonly op: string;
        readonly issue_key: string;
        readonly old_title: string | null;
      }[];

    const expected = await readTermQueue();
    expect(expected.length).toBeGreaterThan(0);
    const maxRestoredId = Math.max(...expected.map((row) => row.id));

    await snapshotCorpus(miniSchema, "mini-side-queue", { ok: true }, Date.now());
    try {
      // Emulate a reset deleting issues (which fires the DELETE trigger into `term_queue`) plus
      // a dirty row inserting another issue before restore runs.
      await sql(`
        DELETE FROM issue_notes;
        DELETE FROM empty_notes;
        DELETE FROM events;
        DELETE FROM issues;
        INSERT INTO issues (key, project_key, title) VALUES ('CORE-99', 'CORE', 'Dirty issue');
      `);
      const afterReset = await readTermQueue();
      expect(afterReset.some((row) => row.op === "DELETE" && row.issue_key === "CORE-1")).toBe(
        true
      );
      expect(afterReset.some((row) => row.issue_key === "CORE-99")).toBe(true);

      await restoreCorpus(miniSchema, "mini-side-queue");

      // Exact snapshot rows back (including original id and xid) and none of the reset's rows.
      expect(await readTermQueue()).toEqual(expected);
      expect(
        await sql(
          "SELECT bool_and(pg_visible_in_snapshot(xid, pg_current_snapshot())) FROM term_queue"
        )
      ).toBe("t");

      // Post-restore writes still fire triggers normally and get a sequence id past the restored
      // rows without colliding.
      await sql("INSERT INTO issues (key, project_key, title) VALUES ('CORE-77', 'CORE', 'After')");
      const afterWrite = await readTermQueue();
      const added = afterWrite.find((row) => row.issue_key === "CORE-77");
      expect(added).toBeDefined();
      expect(added?.id).toBeGreaterThan(maxRestoredId);

      // Restore back to clean corpus state so later tests in any `--seed` order see the seed.
      await restoreCorpus(miniSchema, "mini-side-queue");
      expect(await readTermQueue()).toEqual(expected);
    } finally {
      await dropCorpus("mini-side-queue");
    }
  });
});

/** Reads every row of `table` as sorted JSON lines, so any difference in rows or columns fails
 *  under that table's name. */
async function readTableRows(table: string): Promise<string[]> {
  const raw = await sql(
    `SELECT coalesce(json_agg(row_to_json(t)::text ORDER BY row_to_json(t)::text), '[]'::json) FROM ${table} t`
  );
  return JSON.parse(raw) as string[];
}

/** Empties every closure table and scenario graph row on the real Dispatch schema with DELETE
 *  statements (firing every real DELETE trigger, as `resetDatabaseOnce` in `e2e/seed.ts` does),
 *  restarts closure sequences and re-inserts reset logins. */
async function resetRealSchemaByDeletes(): Promise<void> {
  await sql(`DO $$
    DECLARE
      targets regclass[] := ${closureOf(harnessSchema.tables)};
      target regclass;
      logging regclass[];
      deletes text[];
      refilled boolean;
      emptied regclass[] := '{}';
      holds_rows boolean;
      passes int := 0;
      sequence_name text;
    BEGIN
      SELECT coalesce(array_agg(DISTINCT t.tgrelid::regclass), '{}') INTO logging
        FROM pg_trigger t
        WHERE t.tgrelid = ANY (targets::oid[]) AND NOT t.tgisinternal AND (t.tgtype & 8) <> 0;
      LOOP
        deletes := '{}';
        refilled := false;
        FOREACH target IN ARRAY targets LOOP
          EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s)', target) INTO holds_rows;
          IF holds_rows THEN
            emptied := emptied || target;
            deletes := deletes || format('d%s AS (DELETE FROM %s)', cardinality(deletes), target);
            refilled := refilled OR target = ANY (logging);
          END IF;
        END LOOP;
        EXIT WHEN cardinality(deletes) = 0;
        EXECUTE 'WITH ' || array_to_string(deletes, ', ') || ' SELECT 1';
        EXIT WHEN NOT refilled;
        passes := passes + 1;
        IF passes > 3 THEN
          RAISE EXCEPTION 'tables still held rows after % delete passes', passes;
        END IF;
      END LOOP;
      ${storeDeletes.map((entry) => `DELETE FROM ${entry.rows};`).join("\n      ")}
      FOR sequence_name IN
        SELECT DISTINCT s.oid::regclass::text
          FROM pg_class s
          JOIN pg_depend d ON d.classid = 'pg_class'::regclass AND d.objid = s.oid
            AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')
          WHERE s.relkind = 'S' AND d.refobjid = ANY (emptied::oid[])
      LOOP
        EXECUTE format('ALTER SEQUENCE %s RESTART', sequence_name);
      END LOOP;
      ${signedInRows(harnessSchema.logins)}
    END
  $$`);
}

/** The server's `searchTermItemsSQL` (packages/envoy/internal/dispatch/api/related_terms.go),
 *  parameterised by SQL literal `projectLiteral`. */
function realSearchTermItemsSql(projectLiteral: string): string {
  return `
    SELECT i.search FROM issues i WHERE i.project_key = ${projectLiteral}
    UNION ALL
    SELECT d.search FROM document_search d
      JOIN artifacts a ON a.id = d.artifact_id
     WHERE a.kind = 'doc' AND a.project_key = ${projectLiteral}
    UNION ALL
    SELECT c.search FROM comments c
      LEFT JOIN issues i ON i.key = c.issue_key
      LEFT JOIN artifacts a ON a.id = c.artifact_id
     WHERE coalesce(i.project_key, a.project_key) = ${projectLiteral}
    UNION ALL
    SELECT k.search FROM asks k
      LEFT JOIN issues i ON i.key = k.issue_key
      LEFT JOIN artifacts a ON a.id = coalesce(k.artifact_id, k.block_artifact_id)
     WHERE coalesce(i.project_key, a.project_key) = ${projectLiteral}
    UNION ALL
    SELECT m.search FROM messages m JOIN issues i ON i.key = m.issue_key WHERE i.project_key = ${projectLiteral}`;
}

/** Runs the server's full rebuild (`searchTermStatsRebuild`, `api/related_terms.go`) for `project`
 *  in one transaction, writing `search_term_stats`, `search_term_totals` (with `snapshot`) and
 *  draining visible `search_term_queue` rows for that project. */
async function runRealSearchTermRebuild(project: string): Promise<void> {
  const p = sqlLiteral(project);
  const itemsSql = realSearchTermItemsSql(p);
  await sql(
    "BEGIN",
    `INSERT INTO search_term_totals (project_key, items, refreshed_at)
       VALUES (${p}, 0, now()) ON CONFLICT (project_key) DO NOTHING`,
    `DELETE FROM search_term_stats WHERE project_key = ${p}`,
    `WITH snapshot AS MATERIALIZED (
       SELECT pg_current_snapshot() AS taken, statement_timestamp() AS at
     ),
     stats AS (
       INSERT INTO search_term_stats (project_key, lexeme, ndoc)
       SELECT ${p}, word, ndoc FROM ts_stat(${sqlLiteral(itemsSql)})
     ),
     drained AS (
       DELETE FROM search_term_queue q USING snapshot sn
        WHERE pg_visible_in_snapshot(q.xid, sn.taken)
          AND coalesce(
                (SELECT i.project_key FROM issues i WHERE i.key = q.issue_key),
                (SELECT a.project_key FROM artifacts a WHERE a.id = q.artifact_id AND (q.kind <> 'document' OR a.kind = 'doc'))
              ) = ${p}
     )
     UPDATE search_term_totals t
        SET items = (SELECT count(*) FROM (${itemsSql}) items),
            refreshed_at = sn.at,
            snapshot = sn.taken,
            snapshot_at = sn.at
       FROM snapshot sn
      WHERE t.project_key = ${p}`,
    "COMMIT"
  );
}

/** Runs the server's incremental step (`searchTermStatsStep`, `api/related_terms.go`) for `project`
 *  in one transaction, applying visible `search_term_queue` rows on top of `search_term_stats` and
 *  `search_term_totals`. */
async function runRealSearchTermStep(project: string): Promise<void> {
  const p = sqlLiteral(project);
  await sql(`
    WITH snapshot AS MATERIALIZED (
      SELECT pg_current_snapshot() AS taken, statement_timestamp() AS at
    ),
    queued AS (
      SELECT q.id, q.kind, q.issue_key, q.artifact_id, q.item_id, q.old_search
        FROM search_term_queue q, snapshot sn
       WHERE pg_visible_in_snapshot(q.xid, sn.taken)
         AND coalesce(
               (SELECT i.project_key FROM issues i WHERE i.key = q.issue_key),
               (SELECT a.project_key FROM artifacts a WHERE a.id = q.artifact_id AND (q.kind <> 'document' OR a.kind = 'doc'))
             ) = ${p}
    ),
    drained AS (
      DELETE FROM search_term_queue d WHERE d.id IN (SELECT id FROM queued)
    ),
    changed AS (
      SELECT DISTINCT ON (kind, coalesce(item_id::text, issue_key, artifact_id::text))
             kind, issue_key, artifact_id, item_id, old_search
        FROM queued
       ORDER BY kind, coalesce(item_id::text, issue_key, artifact_id::text), id
    ),
    held AS (
      SELECT it.old_search, v.search AS now_search, v.present
        FROM changed it
        LEFT JOIN LATERAL (
          SELECT i.search, true AS present FROM issues i
           WHERE it.kind = 'issue' AND i.key = it.issue_key AND i.project_key = ${p}
          UNION ALL
          SELECT d.search, true FROM document_search d
            JOIN artifacts a ON a.id = d.artifact_id
           WHERE it.kind = 'document' AND d.artifact_id = it.artifact_id AND a.kind = 'doc' AND a.project_key = ${p}
          UNION ALL
          SELECT c.search, true FROM comments c
            LEFT JOIN issues i ON i.key = c.issue_key
            LEFT JOIN artifacts a ON a.id = c.artifact_id
           WHERE it.kind = 'comment' AND c.id = it.item_id AND coalesce(i.project_key, a.project_key) = ${p}
          UNION ALL
          SELECT k.search, true FROM asks k
            LEFT JOIN issues i ON i.key = k.issue_key
            LEFT JOIN artifacts a ON a.id = coalesce(k.artifact_id, k.block_artifact_id)
           WHERE it.kind = 'ask' AND k.id = it.item_id AND coalesce(i.project_key, a.project_key) = ${p}
          UNION ALL
          SELECT m.search, true FROM messages m
            JOIN issues i ON i.key = m.issue_key
           WHERE it.kind = 'message' AND m.id = it.item_id AND i.project_key = ${p}
        ) v ON true
    ),
    held_before AS (
      SELECT u.lexeme, count(*) AS n FROM held h CROSS JOIN LATERAL unnest(h.old_search) u GROUP BY u.lexeme
    ),
    held_now AS (
      SELECT u.lexeme, count(*) AS n FROM held h CROSS JOIN LATERAL unnest(h.now_search) u GROUP BY u.lexeme
    ),
    counted AS (
      SELECT coalesce(b.lexeme, n.lexeme) AS lexeme,
             coalesce(s.ndoc, 0) + coalesce(n.n, 0) - coalesce(b.n, 0) AS ndoc
        FROM held_before b
        FULL JOIN held_now n ON n.lexeme = b.lexeme
        LEFT JOIN search_term_stats s ON s.project_key = ${p} AND s.lexeme = coalesce(b.lexeme, n.lexeme)
       WHERE coalesce(n.n, 0) <> coalesce(b.n, 0)
    ),
    dropped AS (
      DELETE FROM search_term_stats s
       WHERE s.project_key = ${p} AND s.lexeme IN (SELECT lexeme FROM counted WHERE ndoc <= 0)
    ),
    written AS (
      INSERT INTO search_term_stats (project_key, lexeme, ndoc)
      SELECT ${p}, lexeme, ndoc FROM counted WHERE ndoc > 0
      ON CONFLICT (project_key, lexeme) DO UPDATE SET ndoc = excluded.ndoc
    )
    UPDATE search_term_totals t
       SET items = t.items + (SELECT count(*) FILTER (WHERE h.present)
                                   - count(*) FILTER (WHERE h.old_search IS NOT NULL) FROM held h),
           refreshed_at = sn.at,
           snapshot = sn.taken,
           snapshot_at = sn.at
      FROM snapshot sn
     WHERE t.project_key = ${p} AND EXISTS (SELECT 1 FROM queued)
  `);
}

/** Reads what `relatedTermsSQL` (`api/related_terms.go`) answers for `text` in `project` (with no
 *  excluded owner): each lexeme's tf, df from `search_term_stats`, and `search_term_totals.items`. */
async function readRelatedTerms(project: string, text: string): Promise<string[]> {
  const p = sqlLiteral(project);
  const raw = await sql(`
    WITH body AS (
      SELECT search_document_text(${sqlLiteral(text)}) AS text
    ),
    text_lexemes AS (
      SELECT u.lexeme, coalesce(array_length(u.positions, 1), 1) AS tf
        FROM body CROSS JOIN LATERAL unnest(search_vector('', body.text)) u
    ),
    totals AS (
      SELECT items, refreshed_at FROM search_term_totals WHERE project_key = ${p}
    )
    SELECT coalesce(json_agg(json_build_object(
      'lexeme', l.lexeme, 'tf', l.tf, 'df', s.ndoc, 'items', t.items
    )::text ORDER BY l.lexeme), '[]'::json)
      FROM text_lexemes l
      LEFT JOIN totals t ON true
      LEFT JOIN search_term_stats s ON t.items IS NOT NULL AND s.project_key = ${p} AND s.lexeme = l.lexeme
  `);
  return JSON.parse(raw) as string[];
}

describe.skipIf(!liveRealSchema)("restore SQL on the real Dispatch schema", () => {
  let stack: StackDatabase | undefined;
  let restoreNames: (() => void) | undefined;

  // Registered before `temporaryDirectory` so Bun stops the postmaster before deleting its data dir.
  afterAll(
    async () => {
      restoreNames?.();
      resetSession();
      await stack?.stop(false);
    },
    // Stopping the temporary Postgres cluster waits on pg_ctl stop -w, bounded by PGCTLTIMEOUT
    // rather than by this file; sixty seconds leaves room for an immediate shutdown under load.
    60_000
  );

  const dir = temporaryDirectory("dispatch-corpus-snapshot-real-");

  beforeAll(
    async () => {
      const provider = stackPostgres({
        dir,
        env: {
          ...process.env,
          [pgConnectionsVariable]: "20",
        },
        run: `corpus-snapshot-real-${randomUUID().slice(0, 8)}`,
      });
      if (provider === undefined) {
        throw new Error("expected a stackPostgres provider when liveRealSchema is true");
      }
      stack = await provider.start(0);
      if (goTool === null) {
        throw new Error("expected go on PATH when liveRealSchema is true");
      }
      await execFileAsync(goTool, ["run", "./cmd/dispatch", "backfill-graph-store"], {
        cwd: envoyDirectory,
        env: { ...process.env, DATABASE_URL: stack.url },
      });
      restoreNames = captureEnvironment([
        "DATABASE_URL",
        "PLAYWRIGHT_BASE_URL",
        "PLAYWRIGHT_DATABASE_URL",
      ]);
      resetSession();
      process.env.DATABASE_URL = stack.url;
      delete process.env.PLAYWRIGHT_BASE_URL;
      delete process.env.PLAYWRIGHT_DATABASE_URL;
    },
    // Starting one stack Postgres and applying all real Dispatch migrations via go run can take
    // up to a minute on a cold build cache; three minutes leaves headroom on a busy host.
    180_000
  );

  test("harnessSchema sideTables and drainedQueues are outside closureOf(resetTables) and storeDeletes", async () => {
    const closureRaw = await sql(
      `SELECT coalesce(json_agg(rel::text ORDER BY rel::text), '[]'::json) FROM unnest(${closureOf(harnessSchema.tables)}) AS rel`
    );
    const closure = new Set(JSON.parse(closureRaw) as string[]);
    const store = new Set(harnessSchema.store.map((entry) => entry.table));
    for (const table of [...harnessSchema.drainedQueues, ...harnessSchema.sideTables]) {
      expect(await sql(`SELECT to_regclass(${sqlLiteral(table)}) IS NOT NULL`)).toBe("t");
      expect(closure.has(table)).toBe(false);
      expect(store.has(table)).toBe(false);
    }
  });

  test("restoreCorpus preserves search_term_queue, related-term stats and every copied side table identically to an API seed", async () => {
    await resetRealSchemaByDeletes();
    // Clear any residual rows from earlier tests in side tables so the seed starts clean.
    for (const table of [...harnessSchema.drainedQueues, ...harnessSchema.sideTables]) {
      await sql(`DELETE FROM ${table}`);
    }

    const docId = "11111111-1111-4111-8111-111111111111";
    const commentOneId = "22222222-2222-4222-8222-222222222222";
    const commentTwoId = "33333333-3333-4333-8333-333333333333";

    // Seed a small corpus through normal SQL inserts so every real trigger fires as an API seed
    // fires it.
    await sql(`
      INSERT INTO projects (key, name, default_assignee) VALUES ('REV', 'Review', 'alice');
      INSERT INTO issues (key, project_key, number, title, status, created_by, rank) VALUES
        ('REV-1', 'REV', 1, 'Zephyr telemetry calibration', 'todo', '{"kind":"user","id":"alice"}', 'U'),
        ('REV-2', 'REV', 2, 'Quasar scheduler backoff', 'todo', '{"kind":"user","id":"alice"}', 'V');
      INSERT INTO artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
        VALUES ('${docId}', 'REV-1', 'REV', 'spec-md', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}');
      INSERT INTO artifact_versions (artifact_id, number, markdown, authors)
        VALUES ('${docId}', 1, 'Calibration notes for zephyr telemetry sensors.', '[{"kind":"user","id":"alice"}]');
      INSERT INTO comments (id, issue_key, author, body)
        VALUES ('${commentOneId}', 'REV-1', '{"kind":"user","id":"alice"}', 'Confirmed zephyr calibration drift.');
      INSERT INTO refs (from_kind, from_id, kind, to_kind, to_id)
        VALUES ('comment', '${commentOneId}', 'mentions', 'issue', 'REV-2');
      INSERT INTO session_projects (session_id, project_key) VALUES ('ses-rev-1', 'REV');
      INSERT INTO pull_request_reads_owed (repo, number, reason) VALUES ('org/repo', 42, 'failure');
    `);

    // Run a real full search-term refresh (as the server's boot pass or an issue create does),
    // leaving search_term_totals with a snapshot and search_term_stats populated, then insert one
    // more comment so search_term_queue holds a real post-refresh queued row with its own xid.
    await runRealSearchTermRebuild("REV");
    await sql(`
      INSERT INTO comments (id, issue_key, author, body)
        VALUES ('${commentTwoId}', 'REV-2', '{"kind":"user","id":"bob"}', 'Observed quasar telemetry spike.');
    `);

    // Drain the re-index queues and block-index markers as `awaitQuiet` leaves them.
    await sql(`
      DELETE FROM refs_grammar_owed;
      DELETE FROM refs_forms_owed;
      DELETE FROM block_grammar_owed;
      UPDATE comment_block_state SET owed_at = NULL;
      UPDATE document_block_versions SET version = 1;
    `);

    const readSnapshotTables = async () => ({
      document_search: await readTableRows("document_search"),
      embeddings: await readTableRows("embeddings"),
      pull_request_reads_owed: await readTableRows("pull_request_reads_owed"),
      search_coverage_counts: await readTableRows("search_coverage_counts"),
      search_coverage_deltas: await readTableRows("search_coverage_deltas"),
      search_coverage_issues: await readTableRows("search_coverage_issues"),
      search_items_queue: await readTableRows("search_items_queue"),
      search_term_queue: await readTableRows("search_term_queue"),
      search_term_stats: await readTableRows("search_term_stats"),
      search_term_totals: await readTableRows("search_term_totals"),
      session_projects: await readTableRows("session_projects"),
    });

    const expectedAfterSeed = await readSnapshotTables();
    expect(expectedAfterSeed.search_term_queue.length).toBe(1);
    expect(expectedAfterSeed.search_term_stats.length).toBeGreaterThan(0);
    expect(expectedAfterSeed.search_term_totals.length).toBe(1);
    expect(expectedAfterSeed.document_search.length).toBe(1);
    expect(expectedAfterSeed.embeddings.length).toBe(2);
    expect(expectedAfterSeed.search_coverage_issues.length).toBe(2);
    expect(expectedAfterSeed.session_projects.length).toBe(1);
    expect(expectedAfterSeed.pull_request_reads_owed.length).toBe(1);

    await snapshotCorpus(harnessSchema, "real-related-terms", { project: "REV" }, Date.now());
    try {
      const probeQuery = "zephyr quasar telemetry calibration spike";

      // Run two full reset -> dirty -> restore cycles to prove no drift accumulates across
      // repeated restores (the exact regression measured over 16 restores in CI).
      for (let cycle = 0; cycle < 2; cycle++) {
        await resetRealSchemaByDeletes();

        // Confirm the real DELETE triggers polluted the queues and emptied session_projects and
        // search_coverage_issues as they do in a real reset.
        expect(
          Number(await sql("SELECT count(*) FROM search_term_queue WHERE old_search IS NOT NULL"))
        ).toBeGreaterThan(0);
        expect(Number(await sql("SELECT count(*) FROM search_items_queue"))).toBeGreaterThan(0);
        expect(Number(await sql("SELECT count(*) FROM refs_forms_owed"))).toBeGreaterThan(0);
        expect(await sql("SELECT count(*) FROM session_projects")).toBe("0");
        expect(await sql("SELECT count(*) FROM search_coverage_issues")).toBe("0");

        // Also emulate dirty-row mutations to outside tables reset never empties.
        await sql(`
          DELETE FROM document_search WHERE artifact_id = '${docId}';
          INSERT INTO pull_request_reads_owed (repo, number, reason)
            VALUES ('org/dirty', 99, 'failure') ON CONFLICT DO NOTHING;
          UPDATE embeddings SET text_snapshot = 'corrupted' WHERE kind = 'issue' AND id = 'REV-1';
        `);

        await restoreCorpus(harnessSchema, "real-related-terms");

        // Every copied table matches the exact post-seed state, drained queues are empty, and
        // every restored search_term_queue.xid is visible to pg_current_snapshot().
        expect(await readSnapshotTables()).toEqual(expectedAfterSeed);
        expect(await sql("SELECT count(*) FROM refs_grammar_owed")).toBe("0");
        expect(await sql("SELECT count(*) FROM refs_forms_owed")).toBe("0");
        expect(await sql("SELECT count(*) FROM block_grammar_owed")).toBe("0");
        expect(
          await sql(
            "SELECT bool_and(pg_visible_in_snapshot(xid, pg_current_snapshot())) FROM search_term_queue"
          )
        ).toBe("t");

        // Now run the server's incremental related-term step pass (what a live server runs when
        // search_term_totals holds a snapshot) and prove its stats, totals and relatedTermsSQL
        // answer match a fresh full rebuild (what an API seed produces).
        await runRealSearchTermStep("REV");
        expect(await sql("SELECT count(*) FROM search_term_queue")).toBe("0");
        const stepStats = await readTableRows("search_term_stats");
        const stepItems = await sql(
          "SELECT items FROM search_term_totals WHERE project_key = 'REV'"
        );
        const stepRelated = await readRelatedTerms("REV", probeQuery);

        await runRealSearchTermRebuild("REV");
        const fullStats = await readTableRows("search_term_stats");
        const fullItems = await sql(
          "SELECT items FROM search_term_totals WHERE project_key = 'REV'"
        );
        const fullRelated = await readRelatedTerms("REV", probeQuery);

        expect(stepItems).toBe(fullItems);
        expect(stepStats).toEqual(fullStats);
        expect(stepRelated).toEqual(fullRelated);
      }
    } finally {
      await dropCorpus("real-related-terms");
      await resetRealSchemaByDeletes();
      for (const table of [...harnessSchema.drainedQueues, ...harnessSchema.sideTables]) {
        await sql(`DELETE FROM ${table}`);
      }
    }
  });
});
