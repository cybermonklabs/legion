import { afterAll, beforeAll, expect, test } from "bun:test";
import assert from "node:assert/strict";
import { mkdtempSync, renameSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { deadlineFor } from "@legion/test-fixtures/deadline";
import { errorSchema } from "../../../shared/contract";
import { subagentsSchema, timelineSchema } from "../../../shared/timeline";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import {
  type BoundParameters,
  type Recording,
  recordSql,
  replaySql,
} from "../../sources/sql-workload";
import { createReader } from "../../sources/store";
import { storeAnswer, withReplicaFixture } from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { migrations, routes } from "./index";

const recordingFile = new URL("./subagents.recording.json", import.meta.url);
const clickhouse = process.env.ACTIVITY_SKILLS_CLICKHOUSE;
const nativeBudget = clickhouse ? deadlineFor(performance.now(), "native subagent checks").left : 0;
const binary = Number.isFinite(nativeBudget) && nativeBudget >= 55_000 ? clickhouse : undefined;
const record = process.env.ACTIVITY_RECORD_SUBAGENTS === "1";

const minute = 60_000;
const hour = 60 * minute;
const from = Date.parse("2025-05-01T00:30:00.000Z");
const to = Date.parse("2025-05-01T01:30:00.000Z");
const dayFrom = to - 24 * hour;
const observedAt = to + 30 * minute;
const main = "fixture-main";
const other = "fixture-other";
const replacedHost = "fixture-replaced";
const resetHost = "fixture-reset";
const openHost = "fixture-open";
const laggingHost = "fixture-lagging";
const uncoveredHost = "fixture-uncovered";
const storeHosts = [main, other, replacedHost, resetHost, openHost, laggingHost];
const issue = "DEMO-1";
const experiment = "fixture-trial";
const timeoutParent = "timeout-parent";
const movedReplicaParent = "moved-replica-parent";
const backendHeader = "X-ClickHouse-Server-Display-Name";

const dt = "DateTime64(3, 'UTC')";
const ndt = `Nullable(${dt})`;
const noMerges =
  "SETTINGS max_bytes_to_merge_at_max_space_in_pool=1, max_bytes_to_merge_at_min_space_in_pool=1";
const ddl = [
  "CREATE DATABASE transcripts",
  "CREATE DATABASE events",
  `CREATE TABLE transcripts.loads (host String, batch UInt64, loaded_at ${dt}) ENGINE=ReplacingMergeTree(loaded_at) ORDER BY (host, batch)`,
  `CREATE TABLE transcripts.load_starts (host String, batch UInt64, started_at ${dt}) ENGINE=MergeTree ORDER BY (host, batch)`,
  `CREATE TABLE transcripts.sessions (host String, session_id String, batch UInt64, parent_session Nullable(String), role Nullable(String), started_at ${ndt}, ended_at ${ndt}, raw_file String) ENGINE=ReplacingMergeTree(batch) ORDER BY (session_id, host) ${noMerges}`,
  "CREATE TABLE transcripts.resets (host String, session_id String, raw_file String, batch UInt64, scope Nullable(String)) ENGINE=ReplacingMergeTree ORDER BY (host, batch, session_id, raw_file)",
  "CREATE TABLE events.session_batches (host String, batch UInt64, session_id String) ENGINE=ReplacingMergeTree ORDER BY (host, batch, session_id)",
];

type Field = string | number | null;
function literal(value: Field): string {
  if (typeof value === "string")
    return `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
  return value === null ? "NULL" : String(value);
}

function insert(table: string, rows: readonly (readonly Field[])[]) {
  return `INSERT INTO ${table} VALUES ${rows.map((row) => `(${row.map(literal).join(",")})`).join(",")}`;
}

function utc(at: number | null) {
  return at === null ? null : new Date(at).toISOString().replace("T", " ").slice(0, -1);
}

type Row = {
  host?: string;
  id: string;
  parent: string | null;
  start: number | null;
  end: number | null;
  batch?: number;
};

function session({ host = main, id, parent, start, end, batch = 2 }: Row) {
  return [host, id, batch, parent, "worker", utc(start), utc(end), "transcript.jsonl"] as const;
}

const rows: Row[] = [
  { id: "parent", parent: null, start: from - hour, end: to - 1 },
  { id: "edge-start", parent: "parent", start: from + minute, end: from + 2 * minute },
  { id: "edge-straddle", parent: "parent", start: from + minute - 1, end: from + minute + 1 },
  { id: "before-window", parent: "parent", start: from - 10 * minute, end: from + 30_000 },
  { id: "ends-at-start", parent: "parent", start: from - minute, end: from },
  { id: "starts-at-end", parent: "parent", start: to, end: to + 5 * minute },
  { id: "last-bucket", parent: "parent", start: to - 1, end: to + 5 * minute },
  { id: "empty-span", parent: "parent", start: from + 10 * minute, end: from + 10 * minute },
  { id: "retimed", parent: "parent", start: from + 2 * minute, end: from + 3 * minute },
  { id: "grandchild", parent: "edge-start", start: from + minute, end: from + 2 * minute },
  { id: "sibling", parent: "other-parent", start: from + 4 * minute, end: from + 6 * minute },
  { id: "undated-before", parent: "other-parent", start: null, end: from - 1 },
  { id: "carried-child", parent: "carried-parent", start: from - 30 * minute, end: from + 90_000 },
  { id: "loading-committed", parent: "loading-parent", start: from, end: from + minute },
  { id: "undated-child", parent: "undated-parent", start: null, end: from + 5 * minute },
  { id: "timeout-child", parent: timeoutParent, start: from, end: from + minute },
  { id: "replica-child", parent: movedReplicaParent, start: from, end: from + minute },
  { host: other, id: "parent", parent: null, start: from - hour, end: to - 1 },
  { host: other, id: "foreign-child", parent: "parent", start: from + 5 * minute, end: to + 1 },
  { host: replacedHost, id: "steady-child", parent: "replaced-parent", start: from, end: to },
  { host: resetHost, id: "steady-child", parent: "reset-parent", start: from, end: to },
  { host: openHost, id: "steady-child", parent: "open-parent", start: from, end: to },
  { host: laggingHost, id: "steady-child", parent: "lagging-parent", start: from, end: to },
];
const uncommitted: Row[] = [
  { id: "retimed", parent: "parent", start: from + 2 * minute, end: from + 20 * minute, batch: 3 },
  { id: "pending-child", parent: "loading-parent", start: from + minute, end: to, batch: 3 },
  {
    host: replacedHost,
    id: "moved-child",
    parent: "elsewhere",
    start: from,
    end: to,
    batch: 3,
  },
];
const touches = [
  ...rows.map(({ host = main, id, batch = 2 }) => [host, batch, id] as const),
  ...uncommitted.map(({ host = main, id, batch = 2 }) => [host, batch, id] as const),
  [replacedHost, 2, "moved-child"] as const,
  [resetHost, 2, "reset-child"] as const,
];
const loads = storeHosts.flatMap((host) => [
  [host, 1, utc(observedAt - 2)],
  [host, 2, utc(observedAt - 1)],
  [host, 3, utc(observedAt)],
]);
const setup = [
  ...ddl,
  insert("transcripts.loads", loads),
  insert("transcripts.load_starts", [
    ...storeHosts.map((host) => [host, 3, utc(observedAt - 1)]),
    [openHost, 4, utc(observedAt + 1)],
  ]),
  insert("transcripts.sessions", rows.map(session)),
  insert("transcripts.sessions", uncommitted.map(session)),
  insert("transcripts.resets", [[resetHost, "reset-child", "transcript.jsonl", 3, null]]),
  insert("events.session_batches", touches),
];

function nativeStore(binary: string) {
  const path = mkdtempSync(join(tmpdir(), "activity-subagents-"));
  function run(sql: string, params: BoundParameters = []) {
    const result = Bun.spawnSync(
      [
        binary,
        "local",
        "--path",
        path,
        "--max_threads=2",
        "--multiquery",
        ...params.map(([name, value]) => `--param_${name}=${value}`),
        "--query",
        sql,
      ],
      { timeout: 30_000 }
    );
    assert.equal(result.exitCode, 0, `ClickHouse local failed\n${result.stderr.toString()}`);
    return result.stdout.toString();
  }
  return {
    prepare: () => run(setup.join(";\n")),
    read: (sql: string, params: BoundParameters) => run(`${sql} FORMAT JSONEachRow`, params),
    close: () => rmSync(path, { recursive: true, force: true }),
  };
}

const memberSpan = { startedAt: dayFrom - hour, endedAt: to - 1, title: null, role: "worker" };
const members = [
  ...[
    "parent",
    "other-parent",
    "loading-parent",
    "undated-parent",
    "carried-parent",
    timeoutParent,
    movedReplicaParent,
  ].map((sessionId) => ({ host: main, sessionId })),
  { host: main, sessionId: "early", startedAt: dayFrom - hour, endedAt: from - hour },
  { host: other, sessionId: "parent" },
  { host: replacedHost, sessionId: "replaced-parent" },
  { host: resetHost, sessionId: "reset-parent" },
  { host: openHost, sessionId: "open-parent" },
  { host: laggingHost, sessionId: "lagging-parent" },
  { host: uncoveredHost, sessionId: "uncovered-parent" },
];
const sources: Sources = {
  async *issues() {
    yield { key: issue, project: "DEMO", title: "Synthetic case", status: "open", ancestors: [] };
  },
  async *memberships() {
    for (const row of members)
      yield { ...memberSpan, ...row, issueKey: issue, evidence: ["title"] };
  },
  experimentHosts: { modern: main, legacy: null },
  async *experiments() {
    yield {
      ...memberSpan,
      host: main,
      sessionId: "parent",
      experimentId: experiment,
      evidence: "experiment_path",
    };
  },
  async *transcriptSpans() {
    for (const row of members) {
      const { startedAt, endedAt } = { ...memberSpan, ...row };
      yield { host: row.host, sessionId: row.sessionId, from: startedAt, to: endedAt };
    }
  },
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async transcript() {
    return [];
  },
  async coverage() {
    return storeHosts.map((host) => ({
      source: "transcripts",
      host,
      through: host === laggingHost ? to - 10 * minute : to,
      state: "complete",
      detail: null,
    }));
  },
};

type ReadSql = (sql: string, params: BoundParameters) => string | Promise<string>;
type Result = { path: string; status: number; text: string; body: unknown; reads: number };
type Client = {
  generation: string;
  get(path: string, selector: Record<string, string>): Promise<Result>;
  close(): Promise<void>;
};

async function routeFixture(read: ReadSql): Promise<Client> {
  const model = openModel(":memory:", migrations);
  let failure: unknown;
  let reads = 0;
  const answer = withReplicaFixture(async (request) => {
    try {
      const form = await request.formData();
      const sql = form.get("query");
      assert(typeof sql === "string", "Missing SQL");
      form.delete("query");
      const params = Array.from(form, ([key, value]): [string, string] => {
        assert(key.startsWith("param_") && typeof value === "string", "Invalid SQL binding");
        return [key.slice(6), value];
      });
      reads++;
      if (form.get("param_session") === timeoutParent)
        return new Response("Timeout exceeded", {
          status: 500,
          headers: { "X-ClickHouse-Exception-Code": "159" },
        });
      return storeAnswer(await read(sql.replaceAll("\r\n", "\n"), params));
    } catch (error) {
      failure ??= error;
      return new Response(null, { status: 422 });
    }
  });
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.clone().formData();
      const response = await answer(request);
      if (form.get("param_session") === movedReplicaParent)
        response.headers.set(backendHeader, "fixture-other-replica");
      return response;
    },
  });
  try {
    const generation = await model.refresh(
      sources,
      { from: dayFrom - 24 * hour, to, observedAt },
      AbortSignal.timeout(20_000)
    );
    const reader = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href });
    const handler = createHandler(routes({ model, sources, store: reader }), {
      deadlineMs: 40_000,
    });
    const activity = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: handler });
    return {
      generation: generation.id,
      async get(path: string, selector: Record<string, string>): Promise<Result> {
        const query = new URLSearchParams({
          from: new Date(from).toISOString(),
          to: new Date(to).toISOString(),
          generation: generation.id,
          ...selector,
        });
        const url = `/api/timeline${path ? `/${path}` : ""}?${query}`;
        const before = reads;
        const response = await fetch(new URL(url, activity.url), {
          headers: { "Tailscale-User-Login": "fixture@example.invalid" },
        });
        const text = await response.text();
        if (failure !== undefined) {
          const cause = failure;
          failure = undefined;
          throw cause;
        }
        assert(response.status < 500, `${url} answered ${response.status}: ${text}`);
        return {
          path: url,
          status: response.status,
          text,
          body: JSON.parse(text),
          reads: reads - before,
        };
      },
      async close() {
        await activity.stop(true);
        await store.stop(true);
        model.close();
      },
    };
  } catch (error) {
    await store.stop(true);
    model.close();
    throw error;
  }
}

function inIssue(session: string, host = main, selector: Record<string, string> = {}) {
  return { project: "DEMO", issue, host, session, ...selector };
}

async function subagents(client: Client, selector: Record<string, string>) {
  const result = await client.get("subagents", selector);
  assert.equal(result.status, 200, `${result.path}: ${result.text}`);
  const body = subagentsSchema.parse(result.body);
  expect(body.receipt.generation).toBe(client.generation);
  return { ...body, reads: result.reads };
}

function sparse(length: number, counts: Record<number, number>) {
  return Array.from({ length }, (_, index) => counts[index] ?? 0);
}

async function unknown(client: Client, selector: Record<string, string>, detail: RegExp) {
  const body = await subagents(client, selector);
  expect(body.buckets).toBeNull();
  expect(body.sessions).toBeNull();
  expect(body.reason).toMatch(/could not count this session's subagents/);
  expect(body.reason).toMatch(detail);
  return body;
}

const cases: { name: string; run(client: Client): Promise<void> }[] = [
  {
    name: "counts direct children per bucket of the density grid, edges half open",
    async run(client) {
      const page = timelineSchema.parse((await client.get("", { project: "DEMO" })).body);
      assert(page.density);
      const body = await subagents(client, inIssue("parent"));
      expect(page.bucketMs).toBe(minute);
      expect(body.buckets).toEqual(sparse(page.density.length, { 0: 2, 1: 2, 2: 1, 59: 1 }));
      expect(body.sessions).toBe(5);
      expect(body.reason).toBeUndefined();
      expect(body.reads).toBe(1);
    },
  },
  {
    name: "a child that started before the window counts in the window's first buckets",
    async run(client) {
      const body = await subagents(client, inIssue("carried-parent"));
      expect(body.buckets).toEqual(sparse(60, { 0: 1, 1: 1 }));
      expect(body.sessions).toBe(1);
    },
  },
  {
    name: "a day window counts in the density grid's nine-minute buckets",
    async run(client) {
      const day = { from: new Date(dayFrom).toISOString() };
      const page = timelineSchema.parse((await client.get("", { project: "DEMO", ...day })).body);
      assert(page.density);
      expect(page.bucketMs).toBe(9 * minute);
      const body = await subagents(client, inIssue("parent", main, day));
      expect(body.buckets).toEqual(sparse(page.density.length, { 152: 1, 153: 5, 159: 1 }));
      expect(body.sessions).toBe(6);
    },
  },
  {
    name: "children of another session or host are not counted",
    async run(client) {
      const sibling = await subagents(client, inIssue("other-parent"));
      expect(sibling.buckets).toEqual(sparse(60, { 4: 1, 5: 1 }));
      expect(sibling.sessions).toBe(1);
      const foreign = await subagents(client, inIssue("parent", other));
      expect(foreign.buckets).toEqual(
        sparse(60, Object.fromEntries(Array.from({ length: 55 }, (_, index) => [index + 5, 1])))
      );
      expect(foreign.sessions).toBe(1);
    },
  },
  {
    name: "an experiment row reads the same grid",
    async run(client) {
      const body = await subagents(client, {
        experiment,
        experimentId: experiment,
        host: main,
        session: "parent",
      });
      expect(body.buckets).toEqual(sparse(60, { 0: 2, 1: 2, 2: 1, 59: 1 }));
      expect(body.sessions).toBe(5);
    },
  },
  {
    name: "a child only in a batch loaded after the cut makes the counts unknown",
    async run(client) {
      await unknown(client, inIssue("loading-parent"), /did not commit/);
    },
  },
  {
    name: "a child row replaced after the cut makes the counts unknown",
    async run(client) {
      await unknown(client, inIssue("replaced-parent", replacedHost), /replaced/);
    },
  },
  {
    name: "a reset after the cut of a committed row makes the counts unknown",
    async run(client) {
      await unknown(client, inIssue("reset-parent", resetHost), /replaced/);
    },
  },
  {
    name: "an open load on the host makes the counts unknown",
    async run(client) {
      await unknown(client, inIssue("open-parent", openHost), /load in progress/);
    },
  },
  {
    name: "a child with no recorded start makes the counts unknown",
    async run(client) {
      await unknown(client, inIssue("undated-parent"), /no recorded start or end/);
    },
  },
  {
    name: "host transcripts that are not complete through the window leave the store unread",
    async run(client) {
      const lagging = await unknown(
        client,
        inIssue("lagging-parent", laggingHost),
        /complete through 2025-05-01T01:20:00.000Z/
      );
      expect(lagging.reads).toBe(0);
      const uncovered = await unknown(
        client,
        inIssue("uncovered-parent", uncoveredHost),
        /no complete transcript coverage/
      );
      expect(uncovered.reads).toBe(0);
    },
  },
  {
    name: "a store timeout or a replica change during the read makes the counts unknown",
    async run(client) {
      await unknown(client, inIssue(timeoutParent), /timed out/);
      await unknown(client, inIssue(movedReplicaParent), /backend changed/);
    },
  },
  {
    name: "a session outside the row or window is refused before any store read",
    async run(client) {
      for (const selector of [
        inIssue("stranger"),
        inIssue("early"),
        inIssue("parent", replacedHost),
      ]) {
        const result = await client.get("subagents", selector);
        assert.equal(result.status, 404, `${result.path}: ${result.text}`);
        expect(errorSchema.parse(result.body).error.code).toBe("session_not_in_scope");
        expect(result.reads).toBe(0);
      }
    },
  },
];

let client: Client | undefined;
let closeNative: (() => void) | undefined;
let recorded: (() => Recording[]) | undefined;
let assertUsed: (() => void) | undefined;
let passed = 0;

beforeAll(async () => {
  if (binary) {
    const native = nativeStore(binary);
    closeNative = native.close;
    native.prepare();
    const recorder = recordSql(native.read);
    recorded = recorder.recordings;
    client = await routeFixture(recorder.read);
  } else {
    assert(!record, "Recording requires ACTIVITY_SKILLS_CLICKHOUSE and bun test --timeout=120000");
    const replay = replaySql(await Bun.file(recordingFile).json());
    assertUsed = replay.assertUsed;
    client = await routeFixture(replay.read);
  }
});

afterAll(async () => {
  await client?.close();
  closeNative?.();
  if (recorded && record) {
    assert.equal(passed, cases.length, "Recording requires every native case to pass");
    const temporary = new URL(`${recordingFile.href}.${process.pid}.tmp`);
    await Bun.write(temporary, `${JSON.stringify(recorded(), null, 2)}\n`);
    renameSync(temporary, recordingFile);
  }
});

for (const { name, run } of cases) {
  test(`Timeline subagents ${binary ? "native" : "replay"}: ${name}`, async () => {
    assert(client, "The fixture did not start");
    await run(client);
    passed++;
  });
}

test(`Timeline subagents ${binary ? "native" : "replay"}: every recorded read is used`, () => {
  if (assertUsed) assertUsed();
  else expect(recorded?.().length).toBeGreaterThan(0);
});
