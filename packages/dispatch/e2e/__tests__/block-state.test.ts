import { afterAll, beforeAll, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { hostTool } from "@legion/test-fixtures/host-tools";

import * as api from "../api";
import {
  interleavedWriter,
  restoreNotices,
  snapshotBlock,
  snapshotDifference,
  snapshotRowCount,
} from "../harness-postgres";
import { dropDatabase, resetSession, spawnPsql, sql, sqlAt } from "../psql";
import {
  type BlockSeed,
  type BlockStateHarness,
  blockKey,
  blockStates,
  keptClasses,
  keptIfPresentTables,
  keptTables,
  rebuiltTables,
  restoreBlock,
  restoredKeptTables,
} from "../reset";

const server = process.env.LEGION_TEST_PG_DSN ?? "";
const missing = [
  ...(hostTool("psql") === null ? ["psql on this host's PATH"] : []),
  ...(server === ""
    ? ["LEGION_TEST_PG_DSN, naming a server this run may create a database on"]
    : []),
];
const live = missing.length === 0;
if (!live) {
  const refusal =
    `The tests in ${import.meta.path} that need a database cannot run. This run does not have: ` +
    `${missing.join("; ")}.`;
  // Bazel's target supplies both (services postgres_bun, tools postgresql): there a missing one
  // is a broken target, which a skip would hide.
  if (process.env.TEST_SRCDIR !== undefined) throw new Error(refusal);
  console.warn(`${refusal} Supply what is missing and run the tests again.`);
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

test("every table the reset keeps has one class, and every class names a table the reset keeps", () => {
  const listed = [...keptTables, ...keptIfPresentTables];
  const kept = new Set(listed);
  const unclassed = listed.filter((table) => !Object.hasOwn(keptClasses, table)).sort();
  const stale = Object.keys(keptClasses)
    .filter((table) => !kept.has(table))
    .sort();
  const unknown = Object.entries(keptClasses)
    .filter(([, kind]) => !["restored", "fires", "server"].includes(kind))
    .map(([table, kind]) => `${table}: ${kind}`);
  const twice = keptTables.filter((table) => keptIfPresentTables.includes(table));
  const rebuiltKept = rebuiltTables.filter((table) => kept.has(table));
  expect(
    { rebuiltKept, stale, twice, unclassed, unknown },
    "the kept, keptIfPresent and rebuiltByTriggers lists in e2e/reset.ts disagree"
  ).toEqual({ rebuiltKept: [], stale: [], twice: [], unclassed: [], unknown: [] });
  expect(restoredKeptTables).toEqual(
    keptTables.filter((table) => keptClasses[table] === "restored")
  );
});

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
  expect(blockKey({ name: "corpus", params: { a: 1, b: 2 } }).schema).toBe(
    blockKey({ name: "corpus", params: { b: 2, a: 1 } }).schema
  );
});

const toySet = `SELECT c.oid::regclass AS rel, c.relname = 'vectors' AS row_locked,
    CASE WHEN c.relname = 'nodes' THEN 'NOT (kind = ''schema'')' END AS scenario
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
    AND c.relname NOT IN ('kept_server', 'schema_migrations')`;

test.skipIf(!live)(
  "the restore puts every table of the snapshot back, cycles, generated and identity columns and sequences included, and leaves the rest",
  async () => {
    await sql(
      "create table if not exists schema_migrations (version bigint primary key)",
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
      "create table nodes (kind text not null, id int primary key)",
      "insert into nodes values ('schema', 1), ('scenario', 2)"
    );
    const schema = "e2e_block_00000000000000aa";
    await snapshotBlock(schema, toySet);
    expect(await snapshotRowCount(schema, "steps")).toBe(1);
    expect(await snapshotRowCount(schema, "nodes")).toBe(1);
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

test("a block's parameters must be plain JSON, so two different instants cannot share a key", () => {
  const at = (ms: number) => ({ name: "corpus", params: { at: new Date(ms) } });
  expect(() => blockKey(at(0))).toThrow(/not plain JSON/u);
  expect(() => blockKey(at(86_400_000))).toThrow(/not plain JSON/u);
  for (const params of [
    { kinds: new Map([["a", 1]]) },
    { kinds: new Set(["a"]) },
    { read: () => 1 },
    { size: Number.NaN },
    { size: 2n },
    { left: undefined },
  ]) {
    expect(() => blockKey({ name: "corpus", params })).toThrow(/not plain JSON/u);
  }
  expect(
    blockKey({ name: "corpus", params: { list: [1, "a", null, true, { b: [] }] } }).schema
  ).toMatch(/^e2e_block_[0-9a-f]{16}$/u);
});

test("a seed's ids must be plain JSON, so no row gets an instant back as a string", async () => {
  const calls: string[] = [];
  const states = blockStates(recording(calls));
  const seed: BlockSeed = {
    name: "dated",
    params: {},
    run: async () => ({ at: new Date(0) }),
  };
  await expect(states.state(seed)).rejects.toThrow(/not plain JSON/u);
});

test("an array with a property beside its elements, or another shape JSON drops or changes, is no block parameter", () => {
  const scoped = (scope: string) => ({
    name: "corpus",
    params: { kinds: Object.assign(["a", "b"], { scope }) },
  });
  // JSON writes both as {"kinds":["a","b"]}, so both would key one block.
  expect(() => blockKey(scoped("one"))).toThrow(
    'params.kinds has the property "scope" beside its elements'
  );
  expect(() => blockKey(scoped("two"))).toThrow(/not plain JSON/u);
  class Kinds extends Array<string> {}
  const looped: Record<string, unknown> = {};
  looped.self = looped;
  for (const [params, fault] of [
    [{ kinds: Kinds.from(["a"]) }, "params.kinds is a Kinds"],
    [{ kinds: Object.assign(["a"], { [Symbol("scope")]: 1 }) }, "params.kinds has a symbol key"],
    // 4294967295 is no array index (the last is 4294967294), so it is a property JSON drops.
    [
      { kinds: Object.assign(["a"], { "4294967295": "one" }) },
      'params.kinds has the property "4294967295" beside its elements',
    ],
    [
      Object.defineProperty({ size: 1 }, "scope", { value: "one" }),
      "params.scope is not enumerable",
    ],
    [
      {
        get size() {
          return 1;
        },
      },
      "params.size is a getter",
    ],
    [{ size: -0 }, "params.size is -0"],
    [looped, "params.self holds itself"],
  ] as const) {
    expect(() => blockKey({ name: "corpus", params })).toThrow(fault);
  }
});

async function listening(channels: readonly string[]): Promise<{
  /** The notices printed since the listener started or since the call before, in order. */
  readonly heard: () => Promise<{ channel: string; payload: string }[]>;
  readonly close: () => void;
}> {
  const child = spawnPsql("dispatch-e2e-block-listener");
  let out = "";
  let errors = "";
  let wake = (): void => undefined;
  child.stdout.setEncoding("utf8").on("data", (chunk: string) => {
    out += chunk;
    wake();
  });
  child.stderr.setEncoding("utf8").on("data", (chunk: string) => {
    errors += chunk;
  });
  child.once("exit", () => wake());
  const answered = async (statements: string): Promise<void> => {
    const mark = `mark-${randomUUID()}`;
    child.stdin.write(`${statements} SELECT '${mark}';\n`);
    while (!out.includes(mark)) {
      if (child.exitCode !== null) throw new Error(`psql ended before ${mark}: ${errors}`);
      const woken = Promise.withResolvers<void>();
      wake = woken.resolve;
      await woken.promise;
    }
  };
  const done = "e2e_block_listener_done";
  await answered([...channels, done].map((channel) => `LISTEN ${channel};`).join(" "));
  out = "";
  const notices =
    /^Asynchronous notification "([^"]+)"(?: with payload "(.*)")? received from server process with PID [0-9]+\.$/gmu;
  return {
    close: () => child.kill(),
    heard: async () => {
      // The listener's server sends a notice once its session is idle, and psql prints it after
      // the result of its next query, so a query can end before the restore's notices reach
      // psql. PostgreSQL delivers the notices of committed transactions in commit order, so once
      // the notice sent after the restore committed is printed, every notice of the restore is.
      await sql(`NOTIFY ${done}`);
      while (![...out.matchAll(notices)].some(([, channel]) => channel === done)) {
        await answered("");
      }
      const heard = [...out.matchAll(notices)]
        .map(([, channel = "", payload = ""]) => ({ channel, payload }))
        .filter(({ channel }) => channel !== done);
      out = "";
      return heard;
    },
  };
}

const deliverySettings = [
  `create table delivery_settings (id int primary key, deploy_repo text not null,
     last_event_at timestamptz, last_reconcile_at timestamptz, last_error text)`,
  `create function delivery_settings_changed() returns trigger language plpgsql as $$
   begin
     perform pg_notify('dispatch_delivery_settings', '');
     if tg_op <> 'DELETE' then
       perform pg_notify('delivery_freshness', json_build_object(
         'last_event_at', new.last_event_at, 'last_reconcile_at', new.last_reconcile_at,
         'last_error', case when new.last_error is not null then 'The last delivery reconcile failed.' end)::text);
     end if;
     return null;
   end $$`,
  `create trigger delivery_settings_changed after insert or update or delete on delivery_settings
     for each row execute function delivery_settings_changed()`,
];

// Each channel a restore can send on (restoreNotices), so a listener hears any notice it sends.
const noticeChannels = [...new Set(restoreNotices.map(({ channel }) => channel))];

function tableSet(table: string, scenario = "NULL::text"): string {
  return `SELECT '${table}'::regclass AS rel, false AS row_locked, ${scenario} AS scenario`;
}

test.skipIf(!live)(
  "a restore sends the notices that the ordinary triggers of the tables it puts back would send",
  async () => {
    await sql(
      // The restore's lock list reads schema_migrations (recordedTables); the toy test above may
      // not have run before this one.
      "create table if not exists schema_migrations (version bigint primary key)",
      ...deliverySettings,
      "insert into delivery_settings values (1, 'acme/seeded', '2026-01-02T03:04:05Z', null, 'seeded')"
    );
    const schema = "e2e_block_00000000000000bb";
    await snapshotBlock(schema, tableSet("delivery_settings"));
    await sql("update delivery_settings set deploy_repo = 'acme/row', last_error = 'the row'");
    const listener = await listening(["dispatch_delivery_settings", "delivery_freshness"]);
    try {
      await restoreBlock(schema);
      expect(await sql("select deploy_repo from delivery_settings")).toBe("acme/seeded");
      const heard = await listener.heard();
      expect(heard.map(({ channel }) => channel).sort()).toEqual([
        "delivery_freshness",
        "dispatch_delivery_settings",
      ]);
      const freshness = JSON.parse(
        heard.find(({ channel }) => channel === "delivery_freshness")?.payload ?? "{}"
      ) as { last_event_at?: string; last_error?: string; last_reconcile_at?: unknown };
      expect(Date.parse(freshness.last_event_at ?? "")).toBe(Date.parse("2026-01-02T03:04:05Z"));
      // The error's own words stay in the row (migration 20261230134816): any login may listen.
      expect(freshness.last_error).toBe("The last delivery reconcile failed.");
      expect(freshness.last_reconcile_at).toBeNull();
    } finally {
      listener.close();
      await sql(
        `DROP SCHEMA IF EXISTS ${schema} CASCADE`,
        "drop table delivery_settings",
        "drop function delivery_settings_changed()"
      );
    }
  }
);

test.skipIf(!live)(
  "a restore sends only the notices of the tables its snapshot holds, and a row's notice only for the rows it puts back",
  async () => {
    await sql(
      "create table if not exists schema_migrations (version bigint primary key)",
      ...deliverySettings,
      "create table github_read_attempts (read text primary key)",
      `create function github_read_attempts_notify() returns trigger language plpgsql as $$
       begin
         perform pg_notify('dispatch_github_read_attempts', new.read);
         return null;
       end $$`,
      `create trigger github_read_attempts_notify after insert or update on github_read_attempts
         for each row execute function github_read_attempts_notify()`,
      "create table e2e_notice_rows (id int primary key)",
      "insert into delivery_settings (id, deploy_repo) values (1, 'acme/seeded')",
      "insert into github_read_attempts values ('kept'), ('seeded')",
      "insert into e2e_notice_rows values (1)"
    );
    const rowsOnly = "e2e_block_00000000000000cc";
    const readsOnly = "e2e_block_00000000000000dd";
    await snapshotBlock(rowsOnly, tableSet("e2e_notice_rows"));
    await snapshotBlock(readsOnly, tableSet("github_read_attempts", "'read <> ''kept'''"));
    await sql(
      "insert into e2e_notice_rows values (2)",
      "insert into github_read_attempts values ('row')"
    );
    const listener = await listening(noticeChannels);
    try {
      await restoreBlock(rowsOnly);
      expect(await sql("select string_agg(id::text, ' ' order by id) from e2e_notice_rows")).toBe(
        "1"
      );
      // No table any notice comes from is in this snapshot: delivery_settings and
      // github_read_attempts hold rows, and the restore touched neither.
      expect(await listener.heard()).toEqual([]);
      await restoreBlock(readsOnly);
      expect(
        await sql("select string_agg(read, ' ' order by read) from github_read_attempts")
      ).toBe("kept seeded");
      // The restore put back 'seeded' alone: 'kept' is outside the snapshot's rows.
      expect(await listener.heard()).toEqual([
        { channel: "dispatch_github_read_attempts", payload: "seeded" },
      ]);
    } finally {
      listener.close();
      await sql(
        `DROP SCHEMA IF EXISTS ${rowsOnly}, ${readsOnly} CASCADE`,
        "drop table delivery_settings, github_read_attempts, e2e_notice_rows",
        "drop function delivery_settings_changed(), github_read_attempts_notify()"
      );
    }
  }
);

test.skipIf(!live)(
  "a restore of a snapshot with no delivery settings, after a row that wrote them, sends dispatch_delivery_settings",
  async () => {
    await sql(
      "create table if not exists schema_migrations (version bigint primary key)",
      ...deliverySettings
    );
    const schema = "e2e_block_00000000000000ee";
    await snapshotBlock(schema, tableSet("delivery_settings"));
    await sql(
      "insert into delivery_settings (id, deploy_repo, last_error) values (1, 'acme/row', 'the row')"
    );
    const listener = await listening(noticeChannels);
    try {
      await restoreBlock(schema);
      expect(await sql("select count(*) from delivery_settings")).toBe("0");
      // The delivery workers read their settings again on dispatch_delivery_settings and find
      // none. delivery_changes is the other notice an ordinary trigger of delivery_settings
      // sends (restoreNotices); delivery_freshness reads a row, and the snapshot has none.
      expect((await listener.heard()).map(({ channel }) => channel).sort()).toEqual([
        "delivery_changes",
        "dispatch_delivery_settings",
      ]);
    } finally {
      listener.close();
      await sql(
        `DROP SCHEMA IF EXISTS ${schema} CASCADE`,
        "drop table delivery_settings",
        "drop function delivery_settings_changed()"
      );
    }
  }
);
