/** `blockStates` (e2e/reset.ts): one seeded state for each describe block, seeded in the worker's
 *  first row and restored in place before each later row. The steps are recorded calls here; the
 *  snapshot and the restore themselves run against a real PostgreSQL, on a schema of this file's
 *  own, in this process's psql session (`sql`, e2e/psql.ts). e2e/block-state.e2e.ts holds the
 *  restore to the migrated schema and the server. */
import { afterAll, beforeAll, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { hostTool } from "@legion/test-fixtures/host-tools";

import * as api from "../api";
import {
  interleavedWriter,
  snapshotBlock,
  snapshotDifference,
  snapshotRowCount,
} from "../harness-postgres";
import { dropDatabase, resetSession, sql, sqlAt } from "../psql";
import {
  askRunStates,
  type BlockSeed,
  type BlockStateHarness,
  blockKey,
  blockStates,
  restoreBlock,
  type SeededIds,
} from "../reset";
import { answerWorkers, type StacksFree } from "../run-block-states";

/** The PostgreSQL server this run may make a database on (psql-session.test.ts says where each
 *  run gets one); the cases that need it skip without it. */
const server = process.env.LEGION_TEST_PG_DSN ?? "";
const missing = [
  ...(hostTool("psql") === null ? ["psql on this host's PATH"] : []),
  ...(server === ""
    ? ["LEGION_TEST_PG_DSN, naming a server this run may create a database on"]
    : []),
];
const live = missing.length === 0;
if (!live) {
  console.warn(
    `Skipped the tests in ${import.meta.path} that need a database. This run does not have: ` +
      `${missing.join("; ")}. Supply what is missing and run the tests again.`
  );
}

const database = `dispatch_block_state_${randomUUID().replaceAll("-", "_")}`;
let restoreNames: (() => void) | undefined;

beforeAll(async () => {
  if (!live) return;
  await sqlAt(server, [`create database ${database}`]);
  restoreNames = captureEnvironment([
    "DATABASE_URL",
    "PLAYWRIGHT_BASE_URL",
    "PLAYWRIGHT_DATABASE_URL",
  ]);
  const url = new URL(server);
  url.pathname = `/${database}`;
  process.env.DATABASE_URL = url.href;
  delete process.env.PLAYWRIGHT_BASE_URL;
  delete process.env.PLAYWRIGHT_DATABASE_URL;
});

afterAll(async () => {
  restoreNames?.();
  resetSession();
  if (live) await dropDatabase(server, database);
});

/** A seed that records its run, named `name` with `params`. */
function seedOf(name: string, params: Record<string, unknown>, calls: string[]): BlockSeed {
  return {
    fakes: async () => {
      calls.push(`${name} fakes`);
    },
    name,
    params,
    run: async () => {
      calls.push(`${name} run`);
      return { issue: `${name}-1` };
    },
  };
}

/** A harness whose steps record themselves in `calls`; `overrides` replaces any. */
function recording(calls: string[], overrides: Partial<BlockStateHarness> = {}): BlockStateHarness {
  return {
    afterRestore: async () => {
      calls.push("afterRestore");
    },
    api,
    drop: async (schemas) => {
      calls.push(`drop ${schemas.join(" ")}`);
    },
    forget: async () => calls.push("forget"),
    quiesce: async () => calls.push("quiesce"),
    reset: async () => {
      calls.push("reset");
    },
    restore: async (schema) => {
      calls.push(`restore ${schema}`);
    },
    snapshot: async (schema) => {
      calls.push(`snapshot ${schema}`);
    },
    step: async (title, body) => {
      calls.push(`step ${title.replace(/ [0-9a-f]{16}$/u, "")}`);
      return body();
    },
    ...overrides,
  };
}

test("a block's first row seeds and snapshots it, and each later row restores it in place", async () => {
  const calls: string[] = [];
  const states = blockStates(recording(calls));
  const seed = seedOf("corpus", { size: 2 }, calls);
  const { schema } = blockKey(seed);
  expect(await states.state(seed)).toEqual({ issue: "corpus-1" });
  expect(calls).toEqual([
    "step blockState seed corpus",
    "reset",
    "corpus run",
    "step quiesce",
    "quiesce",
    "step snapshot",
    `snapshot ${schema}`,
    "step fakes",
    "corpus fakes",
  ]);
  calls.length = 0;
  expect(await states.state(seed)).toEqual({ issue: "corpus-1" });
  expect(calls).toEqual([
    "step blockState restore corpus",
    "step quiesce",
    "quiesce",
    "step restore",
    `restore ${schema}`,
    "step forget",
    "forget",
    "step fakes",
    "afterRestore",
    "corpus fakes",
  ]);
  calls.length = 0;
  await states.dispose();
  expect(calls).toEqual([`drop ${schema}`]);
});

test("the same name with other parameters is another block, with a snapshot of its own", async () => {
  const calls: string[] = [];
  const states = blockStates(recording(calls));
  const one = seedOf("corpus", { size: 2 }, calls);
  const two = seedOf("corpus", { size: 3 }, calls);
  await states.state(one);
  await states.state(two);
  expect(blockKey(one).schema).not.toBe(blockKey(two).schema);
  expect(calls.filter((call) => call.startsWith("snapshot "))).toEqual([
    `snapshot ${blockKey(one).schema}`,
    `snapshot ${blockKey(two).schema}`,
  ]);
  // The parameters' order does not make another block.
  expect(blockKey({ name: "corpus", params: { a: 1, b: 2 } }).schema).toBe(
    blockKey({ name: "corpus", params: { b: 2, a: 1 } }).schema
  );
});

test("a state the run seeded is restored for every row, the first included, and never dropped", async () => {
  const calls: string[] = [];
  const seed = seedOf("run state", {}, calls);
  const { schema } = blockKey(seed);
  const states = blockStates(
    recording(calls, { adopted: async () => new Map([[schema, { issue: "seeded" }]]) })
  );
  expect(await states.state(seed)).toEqual({ issue: "seeded" });
  expect(calls).not.toContain("run state run");
  expect(calls).toContain(`restore ${schema}`);
  calls.length = 0;
  await states.dispose();
  expect(calls).toEqual(["drop "]);
});

test("a worker asks the run for its stack's states and gets the run's failure where it failed", async () => {
  const states = { e2e_block_0123456789abcdef: { issue: "A-1" } };
  const ok = Promise.withResolvers<Readonly<Record<string, SeededIds>>>();
  const failed = Promise.withResolvers<Readonly<Record<string, SeededIds>>>();
  const free: StacksFree = new Map([
    [0, ok],
    [1, failed],
  ]);
  const answering = await answerWorkers(free);
  try {
    ok.resolve(states);
    // The run itself never leaves a stack's failure unheard (`seedRunBlockStates`).
    failed.promise.catch(() => undefined);
    failed.reject(new Error("the seed of stack 1 failed"));
    expect(Object.fromEntries(await askRunStates(answering.address, 0))).toEqual(states);
    await expect(askRunStates(answering.address, 1)).rejects.toThrow("the seed of stack 1 failed");
  } finally {
    answering.close();
  }
});

/** The toy schema's snapshot set: every table but `kept_server`, with `vectors` locked as the
 *  reset locks its partitioned tables. */
const toySet = `SELECT c.oid::regclass AS rel, c.relname = 'vectors' AS row_locked,
    CASE WHEN c.relname = 'nodes' THEN 'NOT (kind = ''schema'')' END AS scenario
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
    AND c.relname NOT IN ('kept_server', 'schema_migrations')`;

test.skipIf(!live)(
  "the restore puts every table of the snapshot back, cycles, generated and identity columns and sequences included, and leaves the rest",
  async () => {
    await sql(
      "create table schema_migrations (version bigint primary key)",
      "create table asks (id int primary key, reply_id int)",
      "create table comments (id int primary key, ask_id int references asks (id), body text not null)",
      "alter table asks add foreign key (reply_id) references comments (id)",
      "create table threads (id int primary key, read int not null, unread boolean generated always as (read = 0) stored)",
      "create table steps (id bigint generated always as identity primary key, note text)",
      "create table events (id bigserial primary key, note text)",
      "create table counts (n int not null)",
      "create table kept_server (beat int not null)",
      "create function count_comment() returns trigger language plpgsql as $$ begin update counts set n = n + 1; return new; end $$",
      "create trigger comment_counted after insert on comments for each row execute function count_comment()",
      "insert into counts values (0), (0)",
      "begin",
      "set constraints all deferred",
      "insert into asks values (1, null)",
      "insert into comments values (10, 1, 'reply')",
      "update asks set reply_id = 10",
      "commit",
      "insert into threads (id, read) values (1, 0)",
      "insert into steps (note) values ('seeded')",
      "insert into events (note) values ('first')",
      "insert into kept_server values (1)",
      // A store table: the migration's rows (kind 'schema') stay out of the snapshot and the
      // restore, as the reset keeps them; a scenario's rows go back.
      "create table nodes (kind text not null, id int primary key)",
      "insert into nodes values ('schema', 1), ('scenario', 2)"
    );
    const schema = "e2e_block_00000000000000aa";
    await snapshotBlock(schema, toySet);
    expect(await snapshotRowCount(schema, "steps")).toBe(1);
    expect(await snapshotRowCount(schema, "nodes")).toBe(1);
    // A row's writes: new rows under each key, the seeded ones changed, a sequence moved on, and
    // the server's own table written.
    // So the restore must reinsert both rows of the asks and comments cycle, a seeded identity row
    // and a threads row whose generated column follows, and put back the counts' two equal rows.
    await sql(
      "insert into comments values (11, 1, 'row')",
      "update comments set body = 'edited' where id = 10",
      "update asks set reply_id = null where id = 1",
      "update threads set read = 1",
      "delete from steps where note = 'seeded'",
      "insert into steps (note) values ('row')",
      "insert into events (note) values ('row')",
      "update kept_server set beat = 2",
      "insert into nodes values ('scenario', 3)"
    );
    await restoreBlock(schema);
    for (const table of ["asks", "comments", "threads", "steps", "events", "counts", "nodes"]) {
      expect(`${table}: ${(await snapshotDifference(schema, table)).join("; ")}`).toBe(
        `${table}: `
      );
    }
    expect(await sql("select unread from threads")).toBe("t");
    expect(
      await sql(
        "with added as (insert into events (note) values ('next') returning id) select id from added"
      )
    ).toBe("2");
    expect(
      await sql(
        "with added as (insert into steps (note) values ('next') returning id) select id from added"
      )
    ).toBe("2");
    expect(await sql("select beat from kept_server")).toBe("2");
    expect(await sql("select string_agg(kind || id, ' ' order by id) from nodes")).toBe(
      "schema1 scenario2"
    );

    // A transaction that took its id before a restore and changes a row in place after it leaves
    // the table's row count as it was; the next restore still puts the row back.
    const writer = await interleavedWriter("dispatch-e2e-block-writer");
    try {
      await writer.run("BEGIN", "SELECT pg_current_xact_id()");
      await restoreBlock(schema);
      await writer.run("UPDATE comments SET body = 'older' WHERE id = 10", "COMMIT");
      expect(await sql("select body from comments where id = 10")).toBe("older");
      await restoreBlock(schema);
      expect(await sql("select body from comments where id = 10")).toBe("reply");
    } finally {
      writer.close();
    }
  }
);
