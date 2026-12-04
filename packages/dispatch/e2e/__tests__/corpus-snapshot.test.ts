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
import { randomUUID } from "node:crypto";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import {
  type CorpusSchema,
  dropCorpus,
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
import { closureOf } from "../seed";

const withoutPsql = hostTool("psql") === null;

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

/** A small schema exercising every shape the Dispatch schema holds: named tables, foreign-key
 *  children reached only by the closure (`issue_notes`, `empty_notes`), a stored generated column
 *  (`issues.title_upper`), a serial sequence (`events.id`), a GENERATED ALWAYS identity column
 *  (`audit_log.id`), a trigger that writes outside the closure (`issues_queue_trigger` ->
 *  `owed_queue`), the scenario/schema split of `graph_nodes` and `graph_tuples`, and `people` /
 *  `user_sessions` reconciled on restore. */
const miniSchema: CorpusSchema = {
  logins: ["alice", "bob"],
  queues: ["owed_queue"],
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
});
