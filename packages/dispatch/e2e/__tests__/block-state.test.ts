/** `blockStates` (e2e/reset.ts) against a real PostgreSQL: one seeded state for each describe
 *  block, copied for each row (INFRA-8839's plan, B0). The harness here stands up each step the
 *  stack's harness takes with the database alone: the seed writes through this process's own psql
 *  session (`sql`, e2e/psql.ts) on a database of this run, and the server's hold, release and
 *  quiesce are recorded calls. The copies are the real ones (`databaseCopies`,
 *  e2e/harness-postgres.ts), in that same session. */
import { afterAll, beforeAll, expect, test } from "bun:test";
import type { ChildProcessWithoutNullStreams } from "node:child_process";
import { randomUUID } from "node:crypto";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { hostTool } from "@legion/test-fixtures/host-tools";

import * as api from "../api";
import {
  dumpBlockTemplate,
  importBlockTemplate,
  type RestoreParts,
  writeTemplateData,
} from "../harness-postgres";
import { dropDatabase, resetSession, spawnPsql, sql, sqlAt } from "../psql";
import {
  askRunStates,
  type BlockSeed,
  type BlockStateHarness,
  blockKey,
  blockStates,
  type SeededIds,
} from "../reset";
import { answerWorkers } from "../run-block-states";

/** The PostgreSQL server this run may make a database on (psql-session.test.ts says where each
 *  run gets one); the cases skip without it. */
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

/** This run's own name part: its database, and the names of its seeds, whose templates are named
 *  by a hash of the seed's name and parameters on a server other runs may share. */
const runId = randomUUID().replaceAll("-", "_");
const database = `dispatch_block_state_${runId}`;
const databaseUrl = (): string => {
  const url = new URL(server);
  url.pathname = `/${database}`;
  return url.href;
};

/** A copy waits up to five seconds for another session to leave its source before it refuses. */
const copyBound = 60_000;

let restoreNames: (() => void) | undefined;

beforeAll(async () => {
  if (!live) return;
  await sqlAt(server, [`create database ${database}`]);
  restoreNames = captureEnvironment([
    "DATABASE_URL",
    "PLAYWRIGHT_BASE_URL",
    "PLAYWRIGHT_DATABASE_URL",
  ]);
  process.env.DATABASE_URL = databaseUrl();
  delete process.env.PLAYWRIGHT_BASE_URL;
  delete process.env.PLAYWRIGHT_DATABASE_URL;
}, copyBound);

afterAll(async () => {
  restoreNames?.();
  resetSession();
  if (live) await dropDatabase(server, database);
}, copyBound);

/** What the harness did, in order: each step's title and each call. */
let calls: string[] = [];

/** The test's harness: `overrides` replaces any step. Of the steps, it records the block's own
 *  (`blockState …`), not the parts of a copy inside them, which the calls name. */
function harness(overrides: Partial<BlockStateHarness> = {}): BlockStateHarness {
  return {
    afterCopy: async () => {
      calls.push("afterCopy");
    },
    api,
    databaseUrl,
    hold: async () => calls.push("hold"),
    quiesce: async () => calls.push("quiesce"),
    release: async () => calls.push("release"),
    reset: async () => {
      calls.push("reset");
      await sql(
        "drop table if exists issues",
        "create table issues (id bigserial primary key, title text not null)"
      );
    },
    step: async (title, body) => {
      if (title.startsWith("blockState ")) calls.push(title);
      return body();
    },
    ...overrides,
  };
}

/** A row's insert of an issue, through the session: its id. */
async function insertIssue(title: string): Promise<number> {
  return Number(
    await sql(
      `with made as (insert into issues (title) values ('${title}') returning id) select id from made`
    )
  );
}

/** The titles of every issue, in id order. */
const titles = (): Promise<string> =>
  sql("select coalesce(string_agg(title, ',' order by id), '') from issues");

/** A block's seed of one issue for each of `params.titles`, named for this run. */
function corpus(params: Record<string, unknown>): BlockSeed<{ issues: number[] }> {
  return {
    name: `corpus ${runId}`,
    params,
    run: async (_api, given) => {
      const issues: number[] = [];
      for (const title of given.titles as string[]) issues.push(await insertIssue(title));
      return { issues };
    },
  };
}

/** The databases of this run's seeds that the server holds, from the seed steps' titles: each
 *  template, with, by default, the copy of it that waits for the next row and the database a
 *  restore took out. */
async function templatesOf(
  seedTitles: readonly string[],
  ends: readonly string[] = ["", "_next", "_old"]
): Promise<number> {
  const names = seedTitles.flatMap((title) => ends.map((end) => `'${templateOf(title)}${end}'`));
  return Number(
    await sqlAt(server, [`select count(*) from pg_database where datname in (${names.join(", ")})`])
  );
}

/** The template a seed step's title names. */
function templateOf(seedTitle: string): string {
  return `dispatch_e2e_block_${seedTitle.split(" ").at(-1)}`;
}

/** The oid of the database `name`, once the server holds it. The copy made beside the row runs in
 *  a psql of its own that nothing awaits - that it runs beside the row is the point - so the server
 *  is read until the database is there. */
async function oidOf(name: string): Promise<string> {
  for (const started = Date.now(); Date.now() - started < copyBound / 2; ) {
    const oid = await sqlAt(server, [`select oid from pg_database where datname = '${name}'`]);
    if (oid !== "") return oid;
    await Bun.sleep(50);
  }
  throw new Error(`The server holds no database ${name}.`);
}

const seedSteps = (): string[] => calls.filter((call) => call.startsWith("blockState seed "));

test.skipIf(!live)(
  "two rows of one block see the same seeded issue by the returned id",
  async () => {
    calls = [];
    const states = blockStates(harness());
    try {
      const seed = corpus({ titles: ["alpha"] });
      const first = await states.state(seed);
      expect(await sql(`select title from issues where id = ${first.issues[0]}`)).toBe("alpha");
      const second = await states.state(seed);
      expect(second).toEqual(first);
      // Each row is given a copy of the ids, never the object the seed returned or another row's.
      expect(second).not.toBe(first);
      expect(await sql(`select title from issues where id = ${second.issues[0]}`)).toBe("alpha");
      // One reset and one seed for the block, whose row takes the database the seed left; for
      // every copy, the template's and the next row's, the documents closed, the server held and
      // released around it, and the harness's own session closed before it: release comes after
      // each copy is in place, which is when the server forgets what it kept of the database
      // before (forgetDatabaseReads, database_test_hooks.go).
      const [seedTitle] = seedSteps();
      const restoreTitle = `blockState restore ${seedTitle?.slice("blockState seed ".length)}`;
      const copy = ["quiesce", "hold", "release"];
      expect(calls).toEqual([seedTitle, "reset", ...copy, restoreTitle, ...copy, "afterCopy"]);
    } finally {
      await states.dispose();
    }
  },
  copyBound
);

test.skipIf(!live)(
  "a row that writes does not change what the next row sees, and no id goes back",
  async () => {
    calls = [];
    const states = blockStates(harness());
    try {
      const seed = corpus({ titles: ["bravo"] });
      const first = await states.state(seed);
      await sql(`update issues set title = 'changed' where id = ${first.issues[0]}`);
      const madeInFirst = await insertIssue("made in the first row");
      expect(await titles()).toBe("changed,made in the first row");

      await states.state(seed);
      expect(await titles()).toBe("bravo");
      // The copy puts the sequences back no further than they stood: the server keeps ids it has
      // seen, so the next row's id is past the one the row before it made.
      expect(await insertIssue("made in the second row")).toBeGreaterThan(madeInFirst);
    } finally {
      await states.dispose();
    }
  },
  copyBound
);

test.skipIf(!live)(
  "a block with the same name and other parameters gets its own template, and the worker's end drops both",
  async () => {
    calls = [];
    const states = blockStates(harness());
    try {
      const one = await states.state(corpus({ order: 1, titles: ["charlie"] }));
      expect(await titles()).toBe("charlie");
      await states.state(corpus({ order: 2, titles: ["delta", "echo"] }));
      expect(await titles()).toBe("delta,echo");
      // The first block's parameters in another key order are the first block's state.
      expect(await states.state(corpus({ titles: ["charlie"], order: 1 }))).toEqual(one);
      expect(await titles()).toBe("charlie");

      const seeds = seedSteps();
      expect(seeds).toHaveLength(2);
      expect(new Set(seeds).size).toBe(2);
      // The copies beside the rows come and go as the rows run; the templates stay until the end.
      expect(await templatesOf(seeds, [""])).toBe(2);
      await states.dispose();
      expect(await templatesOf(seeds)).toBe(0);
    } finally {
      await states.dispose();
    }
  },
  copyBound
);

test.skipIf(!live)(
  "a state the run seeded before the worker's first row is read from a copy of the run's template, seeded no more, and left at the worker's end",
  async () => {
    calls = [];
    const run = blockStates(harness());
    const seed = corpus({ titles: ["hotel"] });
    try {
      const seeded = await run.state(seed);
      await run.settled();
      const { template, title } = blockKey(seed);
      await sql(`update issues set title = 'changed' where id = ${seeded.issues[0]}`);
      calls = [];
      const worker = blockStates({
        ...harness(),
        adopted: async () => new Map([[template, seeded]]),
      });
      try {
        expect(await worker.state(seed)).toEqual(seeded);
        expect(await titles()).toBe("hotel");
        // No reset and no seed: the worker's first row waits for the run's states, then restores,
        // as every later row does.
        expect(calls).toEqual([
          "blockState wait for the run's states",
          `blockState restore ${title}`,
          "quiesce",
          "hold",
          "release",
          "afterCopy",
        ]);
      } finally {
        await worker.dispose();
      }
      expect(await templatesOf([`blockState seed ${title}`], [""])).toBe(1);
    } finally {
      await run.dispose();
    }
  },
  copyBound
);

// The run seeds its states beside the workers' start (e2e/run-block-states.ts), so a worker that
// asks before its stack is free must not be answered until it is, whatever another stack's state.
test("a worker that asks for the run's states is answered once its own stack is free, and with the seeding's failure where it failed", async () => {
  type States = Readonly<Record<string, SeededIds>>;
  const free = new Map([
    [0, Promise.withResolvers<States>()],
    [1, Promise.withResolvers<States>()],
  ]);
  const answering = await answerWorkers(free);
  try {
    const { address } = answering;
    const states: States = { dispatch_e2e_block_x: { issue: "CORE-1" } };
    let stackZero = "unanswered";
    const asked = askRunStates(address, 0).then(
      (answer) => {
        stackZero = `answered ${JSON.stringify(Object.fromEntries(answer))}`;
      },
      (error: unknown) => {
        stackZero = `refused ${error instanceof Error ? error.message : String(error)}`;
      }
    );
    free.get(1)?.resolve(states);
    expect(Object.fromEntries(await askRunStates(address, 1))).toEqual(states);
    // Stack 1's answer came back over its own connection after stack 0 asked, and stack 0 is still
    // not free.
    expect(stackZero).toBe("unanswered");
    free.get(0)?.reject(new Error("the seed of stack 0 failed"));
    await asked;
    expect(stackZero).toContain(
      "refused The run's block states failed: Error: the seed of stack 0 failed"
    );
    await expect(askRunStates(address, 7)).rejects.toThrow("the run has no stack 7");
  } finally {
    answering.close();
  }
});

test.skipIf(!live)(
  "a restore puts in place the copy made beside the row before it, in the harness's own psql session",
  async () => {
    calls = [];
    const states = blockStates(harness());
    try {
      const seed = corpus({ titles: ["golf"] });
      await states.state(seed);
      // A variable of the psql session, which a psql started again would not hold.
      await sql("\\set block_state_session kept");
      const waiting = await oidOf(`${templateOf(seedSteps()[0] ?? "")}_next`);
      await states.state(seed);
      expect(await sql("select oid from pg_database where datname = current_database()")).toBe(
        waiting
      );
      expect(await sql("select :'block_state_session'")).toBe("kept");
      expect(await titles()).toBe("golf");
    } finally {
      await states.dispose();
    }
  },
  copyBound
);

test.skipIf(!live)(
  "a copy put in place while another harness session stays on the database fails with PostgreSQL's refusal, and the server is still released",
  async () => {
    calls = [];
    const states = blockStates(harness());
    const seed = corpus({ titles: ["foxtrot"] });
    let other: ChildProcessWithoutNullStreams | undefined;
    try {
      await states.state(seed);
      // The control of the refusal: a harness psql of its own, left open on the database.
      other = spawnPsql();
      const connected = Promise.withResolvers<void>();
      other.stdout.on("data", (chunk: Buffer) => {
        if (chunk.toString().includes("connected")) connected.resolve();
      });
      other.stdin.write("select 'connected';\n");
      await connected.promise;
      await expect(states.state(seed)).rejects.toThrow(/is being accessed by other users/);
      expect(calls.at(-1)).toBe("release");
    } finally {
      other?.kill();
      resetSession();
      await states.dispose();
    }
  },
  copyBound
);

/** The client binaries a template's import runs (`pgClientDirectory` gives the harness's), and
 *  whether the login may set `session_replication_role`, as a stack's own superuser may: the
 *  import loads its rows in that role. */
const pgRestore = hostTool("pg_restore");
const superuser =
  live &&
  (await sqlAt(server, ["select rolsuper from pg_roles where rolname = current_user"])) === "t";
if (live && (!superuser || pgRestore === null)) {
  console.warn(
    `Skipped the import test in ${import.meta.path}: it needs pg_restore on this host's PATH and a ` +
      "superuser login in LEGION_TEST_PG_DSN."
  );
}

test.skipIf(!superuser || pgRestore === null)(
  "a stack's import of another stack's template holds the dump's rows of every table but the server-process ones, which stay the importing stack's, fires no trigger as it loads, and leaves each trigger in its mode",
  async () => {
    const bin = dirname(pgRestore as string);
    const [seeding, importing, base, template] = ["seeding", "importing", "base", "template"].map(
      (part) => `bi_${part}_${runId}`
    ) as [string, string, string, string];
    const urlOf = (name: string): string => {
      const url = new URL(server);
      url.pathname = `/${name}`;
      return url.href;
    };
    // Two stacks of one schema: a comment's insert marks its issue's watermark, and a guard
    // refuses a watermark's delete, both in every session (ENABLE ALWAYS), as migration
    // 20261213074229's do; an issue's insert writes an audit row in replica sessions alone.
    const schema = [
      "create table issues (id serial primary key, title text not null)",
      "create table comments (id serial primary key, issue_id int not null references issues (id), body text)",
      "create table comment_watermarks (issue_id int primary key, seq bigint not null)",
      "create function mark() returns trigger language plpgsql as $$ begin insert into public.comment_watermarks values (new.issue_id, 1) on conflict (issue_id) do update set seq = public.comment_watermarks.seq + 1; return null; end $$",
      "create trigger comments_watermark after insert on comments for each row execute function mark()",
      "alter table comments enable always trigger comments_watermark",
      "create function guard() returns trigger language plpgsql as $$ begin raise exception 'a watermark is never deleted'; end $$",
      "create trigger comment_watermarks_guard before delete on comment_watermarks for each row execute function guard()",
      "alter table comment_watermarks enable always trigger comment_watermarks_guard",
      "create table audit (issue_id int)",
      "create function audit_it() returns trigger language plpgsql as $$ begin insert into public.audit values (new.id); return null; end $$",
      "create trigger issues_audit after insert on issues for each row execute function audit_it()",
      "alter table issues enable replica trigger issues_audit",
      "create table events (id bigserial, at date not null) partition by range (at)",
      "create table events_2026 partition of events for values from ('2026-01-01') to ('2027-01-01')",
      "create table server_processes (id text primary key)",
    ];
    const rows = (name: string, table: string): Promise<string> =>
      sqlAt(urlOf(name), [
        `select coalesce(string_agg(t::text, ';' order by t::text), '') from ${table} t`,
      ]);
    const out = mkdtempSync(join(tmpdir(), "block-import-"));
    try {
      for (const [name, own, issues] of [
        [seeding, "a", 3],
        [importing, "b", 1],
      ] as const) {
        await sqlAt(server, [`create database ${name}`]);
        await sqlAt(urlOf(name), [
          ...schema,
          `insert into server_processes values ('${own}')`,
          `insert into issues (title) select '${name} ' || n from generate_series(1, ${issues}) n`,
          `insert into comments (issue_id, body) select 1 + n % ${issues}, 'c' || n from generate_series(1, ${2 * issues}) n`,
          `insert into events (at) select date '2026-03-01' + n from generate_series(1, ${issues}) n`,
        ]);
      }
      await sqlAt(server, [`create database ${base} template ${importing} strategy file_copy`]);
      const tables = ["issues", "comments", "comment_watermarks", "events", "audit"];
      // The control: every table with rows holds other rows in the importing stack, so a load
      // that left the base's rows in place reads otherwise than the seeding stack.
      for (const table of tables.slice(0, 4)) {
        expect(await rows(base, table)).not.toBe(await rows(seeding, table));
      }
      const dump = join(out, "seeding.dump");
      await dumpBlockTemplate(bin, server, seeding, dump, ["server_processes"]);
      const data = await writeTemplateData(bin, dump, ["server_processes"], join(out, "rows.sql"));
      expect(data.tables).not.toContain('"public"."server_processes"');
      await importBlockTemplate({ base, bin, data, template, url: server });
      for (const table of tables) {
        expect(`${table}: ${await rows(template, table)}`).toBe(
          `${table}: ${await rows(seeding, table)}`
        );
      }
      expect(await rows(template, "server_processes")).toBe("(b)");
      const modes =
        "select string_agg(tgname || ' ' || tgenabled::text, ', ' order by tgname) from pg_trigger where not tgisinternal";
      expect(await sqlAt(urlOf(template), [modes])).toBe(
        "comment_watermarks_guard A, comments_watermark A, issues_audit R"
      );
      const sequences =
        "select string_agg(sequencename || ' ' || last_value, ', ' order by sequencename) from pg_sequences";
      expect(await sqlAt(urlOf(template), [sequences])).toBe(
        await sqlAt(urlOf(seeding), [sequences])
      );
      expect(
        await sqlAt(server, [`select count(*) from pg_database where datname = '${template}_next'`])
      ).toBe("1");
    } finally {
      rmSync(out, { force: true, recursive: true });
      for (const name of [seeding, importing, base, template, `${template}_next`]) {
        await dropDatabase(server, name);
      }
    }
  },
  copyBound
);

test.skipIf(!superuser)(
  "a restore leaves the server-process rows as they stand on the stack's database, not as the template holds them, and carries only the tables whose rows differ from the template's",
  async () => {
    calls = [];
    // Two server-process tables of `processTables` (e2e/reset.ts): their rows are the server's
    // own, and the heartbeat moves on after the template is made, where the duty does not.
    await sql(
      "create table server_processes (id text primary key, heartbeat int not null)",
      "insert into server_processes values ('this server', 1)",
      "create table duty_holds (duty text primary key)",
      "insert into duty_holds values ('index')"
    );
    const carried: string[] = [];
    const states = blockStates(
      harness({
        note: (type, description) =>
          carried.push(`${type}: ${(JSON.parse(description) as RestoreParts).carried.join(" ")}`),
      })
    );
    try {
      const seed = corpus({ titles: ["india"] });
      await states.state(seed);
      await states.settled();
      await sql("update server_processes set heartbeat = 2", "update issues set title = 'juliet'");
      await states.state(seed);
      expect(await titles()).toBe("india");
      expect(await sql("select id || ' ' || heartbeat from server_processes")).toBe(
        "this server 2"
      );
      const madeBefore = await insertIssue("kilo");
      await sql("update server_processes set heartbeat = 3");
      await states.state(seed);
      expect(await titles()).toBe("india");
      expect(await sql("select id || ' ' || heartbeat from server_processes")).toBe(
        "this server 3"
      );
      expect(await sql("select duty from duty_holds")).toBe("index");
      expect(await insertIssue("lima")).toBeGreaterThan(madeBefore);
      // A table no restore carried yet, written after the template: the next restore carries it.
      await sql("update duty_holds set duty = 'search'");
      await states.state(seed);
      expect(await sql("select duty from duty_holds")).toBe("search");
      expect(await sql("select id || ' ' || heartbeat from server_processes")).toBe(
        "this server 3"
      );
      // Each restore carries only the tables whose rows differ from the template's: the duty
      // stays as the template holds it until it is written.
      expect(carried).toEqual([
        "blockState copy: server_processes",
        "blockState copy: server_processes",
        "blockState copy: duty_holds server_processes",
      ]);
    } finally {
      await states.dispose();
      await sql("drop table server_processes", "drop table duty_holds");
    }
  },
  copyBound
);
