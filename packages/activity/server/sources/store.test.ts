import { Database } from "bun:sqlite";
import { expect, spyOn, test } from "bun:test";
import { getEventListeners } from "node:events";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { settled } from "@legion/test-fixtures/wait";
import type { Socket } from "bun";
import { z } from "zod";
import { createHandler, defineRoute } from "../http";
import { withReplicaScope } from "./replica";
import {
  createReader,
  formFieldLimitBytes,
  isRecoveryReadFailure,
  nameStatements,
  operatorCause,
  type Params,
  partsWithinFieldLimit,
  recoveryFailureSummary,
  StoreAnswerError,
  StoreIncompleteError,
  type StoreReader,
  StoreResponseError,
  StoreUnavailableError,
  statementLabel,
  UnreadSessionsError,
  visibleSince,
} from "./store";
import { readyReplicaProjection, replicaStatusRows, storeAnswer } from "./store.fixture";

test("a key list splits into parts whose form field each stays within the store's limit", () => {
  const keys = Array.from(
    { length: 3_000 },
    (_, i) => [`host-${i % 7}`, `session-${"x".repeat(60)}-${i}`] as const
  );
  const parts = [...partsWithinFieldLimit(keys, (key) => [...key])];
  const field = (part: readonly (readonly string[])[]) =>
    `[${part.map(([host, session]) => `['${host}','${session}']`).join(",")}]`;
  expect(Buffer.byteLength(field(keys))).toBeGreaterThan(formFieldLimitBytes);
  expect(parts.length).toBeGreaterThan(1);
  for (const [index, part] of parts.entries()) {
    expect(Buffer.byteLength(field(part))).toBeLessThanOrEqual(formFieldLimitBytes);
    const next = parts[index + 1]?.[0];
    if (next)
      expect(Buffer.byteLength(field([...part, next]))).toBeGreaterThan(formFieldLimitBytes);
  }
  expect(parts.flat()).toEqual(keys);
});

test("a key list that fits stays one part, and an empty list makes no part", () => {
  expect([...partsWithinFieldLimit(["a", "b"], (key) => key)]).toEqual([["a", "b"]]);
  expect([...partsWithinFieldLimit([], (key: string) => key)]).toEqual([]);
});

test("an incremental read starts 15 minutes before its previous cut, and never before 0", () => {
  expect(visibleSince(1_900_000_900_000)).toBe(1_900_000_000_000);
  expect(visibleSince(900_000)).toBe(0);
  expect(visibleSince(60_000)).toBe(0);
  expect(visibleSince(0)).toBe(0);
});

const valueSchema = z.strictObject({ value: z.number() });
const decode = (row: unknown) => valueSchema.parse(row);

test("uses the Activity store URL when both URLs are configured", async () => {
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const path = new URL(request.url).pathname;
      if (path === "/activity") return storeAnswer('{"value":1}\n');
      if (path === "/deployment") return storeAnswer('{"value":2}\n');
      return new Response(null, { status: 404 });
    },
  });
  try {
    const read = createReader({
      ACTIVITY_TRANSCRIPT_STORE_URL: new URL("/activity", store.url).href,
      TRANSCRIPT_STORE_URL: new URL("/deployment", store.url).href,
    });
    const rows = await Array.fromAsync(
      read("SELECT 1 AS value", {}, decode, new AbortController().signal)
    );
    expect(rows).toEqual([{ value: 1 }]);
  } finally {
    await store.stop(true);
  }
});

test("pairs store URLs with their own credentials before making a request", async () => {
  const requests: string[] = [];
  const serve = (name: string, token: string, value: number) =>
    Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        requests.push(name);
        return request.headers.get("Authorization") === `Bearer ${token}`
          ? storeAnswer(`${JSON.stringify({ value })}\n`)
          : new Response(null, { status: 401 });
      },
    });
  using deployment = serve("deployment", "deployment-fixture", 1);
  using activity = serve("activity", "activity-fixture", 2);
  const directory = await mkdtemp(join(tmpdir(), "activity-store-pairs-"));
  try {
    const deploymentToken = join(directory, "deployment");
    const activityToken = join(directory, "activity");
    await Bun.write(deploymentToken, "deployment-fixture\n");
    await Bun.write(activityToken, "activity-fixture\n");
    const deploymentEnvironment = {
      TRANSCRIPT_STORE_URL: deployment.url.href,
      TRANSCRIPT_STORE_TOKEN_FILE: deploymentToken,
    };
    const crossed = { ...deploymentEnvironment, ACTIVITY_TRANSCRIPT_STORE_URL: activity.url.href };
    const pairedActivity = { ...crossed, ACTIVITY_TRANSCRIPT_STORE_TOKEN_FILE: activityToken };
    for (const [env, value] of [
      [deploymentEnvironment, 1],
      [pairedActivity, 2],
    ] as const) {
      const read = createReader(env);
      const rows = await Array.fromAsync(
        read(`SELECT ${value} AS value`, {}, decode, new AbortController().signal)
      );
      expect(rows).toEqual([{ value }]);
    }
    expect(() => createReader(crossed)).toThrow(/\bACTIVITY_TRANSCRIPT_STORE_TOKEN_FILE\b/);
    expect(() =>
      createReader({
        TRANSCRIPT_STORE_URL: deployment.url.href,
        ACTIVITY_TRANSCRIPT_STORE_IDENTITY_URL: activity.url.href,
      })
    ).toThrow(/\bTRANSCRIPT_STORE_IDENTITY_URL\b/);
    expect(requests).toEqual(["deployment", "activity"]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("a second query uses the original deadline after a slow identity response", async () => {
  let identityCalls = 0;
  let elapsedMs = 0;
  const queries: {
    query: FormDataEntryValue | null;
    cap: number;
    authorization: string | null;
  }[] = [];
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (url.pathname === "/identity") {
        // Advance the same handler clock when the second identity response arrives.
        if (++identityCalls === 2) elapsedMs = 900;
        return new Response("test-token\n");
      }
      const form = await request.formData();
      queries.push({
        query: form.get("query"),
        cap: Number(url.searchParams.get("max_execution_time")),
        authorization: request.headers.get("Authorization"),
      });
      return storeAnswer('{"value":1}\n');
    },
  });
  const clock = spyOn(performance, "now").mockImplementation(() => elapsedMs);
  try {
    const read: StoreReader = createReader({
      ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
      ACTIVITY_TRANSCRIPT_STORE_IDENTITY_URL: new URL("/identity", store.url).href,
    });
    const fetchHandler = createHandler(
      [
        defineRoute({
          path: "/api/probe",
          schema: z.array(valueSchema),
          async handle({ signal }) {
            const first = await Array.fromAsync(read("SELECT 1 AS value", {}, decode, signal));
            const second = await Array.fromAsync(read("SELECT 2 AS value", {}, decode, signal));
            const tighter = await Array.fromAsync(
              read("SELECT 3 AS value", {}, decode, signal, 1.5)
            );
            return [...first, ...second, ...tighter];
          },
        }),
      ],
      { deadlineMs: 3_500 }
    );
    const response = await fetchHandler(
      new Request("http://localhost/api/probe", {
        headers: { "Tailscale-User-Login": "operator@example.com" },
      })
    );
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual([{ value: 1 }, { value: 1 }, { value: 1 }]);
    expect(queries.map(({ query, authorization }) => [query, authorization])).toEqual([
      ["SELECT 1 AS value", "Bearer test-token"],
      ["SELECT 2 AS value", "Bearer test-token"],
      ["SELECT 3 AS value", "Bearer test-token"],
    ]);
    expect(queries.map(({ cap }) => cap)).toEqual([3, 2, 1]);
  } finally {
    clock.mockRestore();
    await store.stop(true);
  }
});

test.each([9_000, 9_999, 10_001])(
  "does not send the second query when identity arrives at %i ms of a 10000 ms deadline",
  async (tokenAtMs) => {
    let elapsedMs = 0;
    let identities = 0;
    let queries = 0;
    const store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        if (new URL(request.url).pathname === "/identity") {
          if (++identities === 2) elapsedMs = tokenAtMs;
          return new Response("test-token");
        }
        queries++;
        return storeAnswer('{"value":1}\n');
      },
    });
    // Advance the monotonic clock without firing the timer. Both fetches still use loopback.
    const clock = spyOn(performance, "now").mockImplementation(() => elapsedMs);
    try {
      const read = createReader({
        TRANSCRIPT_STORE_URL: store.url.href,
        TRANSCRIPT_STORE_IDENTITY_URL: new URL("/identity", store.url).href,
      });
      const fetchHandler = createHandler(
        [
          defineRoute({
            path: "/api/probe",
            schema: z.null(),
            async handle({ signal }) {
              await Array.fromAsync(read("SELECT 1 AS value", {}, decode, signal));
              await Array.fromAsync(read("SELECT 2 AS value", {}, decode, signal));
              return null;
            },
          }),
        ],
        { deadlineMs: 10_000 }
      );
      const response = await fetchHandler(
        new Request("http://localhost/api/probe", {
          headers: { "Tailscale-User-Login": "operator@example.com" },
        })
      );
      expect(response.status).toBe(503);
      expect(await response.json()).toMatchObject({ error: { code: "busy" } });
      expect(identities).toBe(2);
      expect(queries).toBe(1);
    } finally {
      clock.mockRestore();
      await store.stop(true);
    }
  }
);

test("reads outside an HTTP request use 30 seconds unless the caller sets a tighter cap", async () => {
  const caps: (string | null)[] = [];
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      caps.push(new URL(request.url).searchParams.get("max_execution_time"));
      return storeAnswer('{"value":1}\n');
    },
  });
  try {
    const read = createReader({ TRANSCRIPT_STORE_URL: store.url.href });
    const { signal } = new AbortController();
    const query = (cap?: number) =>
      Array.fromAsync(read("SELECT 1 AS value", {}, decode, signal, cap));
    expect(await query()).toEqual([{ value: 1 }]);
    expect(await query(1.75)).toEqual([{ value: 1 }]);
    expect(await query(60)).toEqual([{ value: 1 }]);
    await expect(query(0)).rejects.toBeInstanceOf(RangeError);
    await expect(query(0.75)).rejects.toBeInstanceOf(RangeError);
    expect(caps).toEqual(["30", "1", "30"]);
  } finally {
    await store.stop(true);
  }
});

test("a reader with retry repeats a read the store's door refused before any row, and only then", async () => {
  const answers: (number | "rows" | "clickhouse" | "partial")[] = [];
  let requests = 0;
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch() {
      requests++;
      const answer = answers.shift() ?? "rows";
      if (answer === "rows") return storeAnswer('{"value":1}\n{"value":2}\n');
      if (answer === "clickhouse")
        return new Response("Code: 241", {
          status: 500,
          headers: { "X-ClickHouse-Exception-Code": "241" },
        });
      // One row, then a body the reader cannot parse: a failure after a returned row.
      if (answer === "partial")
        return new Response('{"value":1}\n{"value":', {
          headers: { "X-ClickHouse-Summary": '{"result_rows":"2"}' },
        });
      return new Response("", { status: answer });
    },
  });
  const retried: number[] = [];
  const read = createReader(
    { TRANSCRIPT_STORE_URL: store.url.href },
    { retry: { delaysMs: [1, 1, 1], onRetry: (_cause, attempt) => retried.push(attempt) } }
  );
  const query = () =>
    Array.fromAsync(read("SELECT 1 AS value", {}, decode, new AbortController().signal));
  try {
    answers.push(503, 502, 504);
    expect(await query()).toEqual([{ value: 1 }, { value: 2 }]);
    expect([requests, retried]).toEqual([4, [1, 2, 3]]);
    // After the last try, the caller gets a plain "unavailable" error that keeps the refusal.
    answers.push(503, 503, 503, 503);
    const refused = await query().catch((error: unknown) => error);
    expect(refused).toBeInstanceOf(StoreUnavailableError);
    expect(String((refused as Error).cause)).toContain("HTTP 503");
    // A refusal that a retry cannot fix, and a failure after a returned row, are not repeated.
    for (const answer of [500, 404, "clickhouse", "partial"] as const) {
      requests = 0;
      answers.push(answer);
      await expect(query()).rejects.toThrow();
      expect(requests).toBe(1);
    }
    // Without the option a reader makes one try.
    requests = 0;
    answers.push(503);
    const once = await Array.fromAsync(
      createReader({ TRANSCRIPT_STORE_URL: store.url.href })(
        "SELECT 1 AS value",
        {},
        decode,
        new AbortController().signal
      )
    ).catch((error: unknown) => error);
    expect(once).toBeInstanceOf(StoreUnavailableError);
    expect(requests).toBe(1);
  } finally {
    await store.stop(true);
  }
});

// Fails if a read loses its query ID, or if a retry reuses the first try's ID: the store's query
// log then cannot tell the tries apart.
test("a read sends its query ID and each retry sends its own", async () => {
  const ids: (string | null)[] = [];
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      ids.push(new URL(request.url).searchParams.get("query_id"));
      return ids.length === 1 ? new Response("", { status: 503 }) : storeAnswer('{"value":1}\n');
    },
  });
  const read = createReader({ TRANSCRIPT_STORE_URL: store.url.href }, { retry: { delaysMs: [1] } });
  try {
    const rows = await Array.fromAsync(
      read("SELECT 1 AS value", {}, decode, new AbortController().signal, 30, "ask-1")
    );
    expect(rows).toEqual([{ value: 1 }]);
    expect(ids).toEqual(["ask-1", "ask-1-retry2"]);
  } finally {
    await store.stop(true);
  }
});

async function withRecordingStore(
  run: (read: StoreReader, queries: string[]) => Promise<void>
): Promise<void> {
  const queries: string[] = [];
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      queries.push(String((await request.formData()).get("query")));
      return storeAnswer('{"value":1}\n');
    },
  });
  try {
    await run(createReader({ TRANSCRIPT_STORE_URL: store.url.href }), queries);
  } finally {
    await store.stop(true);
  }
}

test("the fixed replica probe reads grade metadata while the store reader refuses raw grade rows", async () => {
  let requests = 0;
  let gradeLagging = false;
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const query = String((await request.formData()).get("query"));
      requests++;
      const rows = query.includes("FROM events.activity_replica_status_v1")
        ? [readyReplicaProjection]
        : replicaStatusRows(
            query,
            (table): Record<string, number> =>
              gradeLagging && table === "events.graded_runs" ? { queue_size: 1 } : {}
          );
      return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), {
        headers: { "X-ClickHouse-Server-Display-Name": "fixture" },
      });
    },
  });
  try {
    const signal = new AbortController().signal;
    const read = createReader({ TRANSCRIPT_STORE_URL: store.url.href });
    await expect(
      Array.fromAsync(read("SELECT * FROM events.graded_runs", {}, decode, signal))
    ).rejects.toThrow("the scoped grade read");
    expect(requests).toBe(0);
    const prove = read.proveReplica;
    if (prove === undefined) throw new Error("The reader has no replica probe.");
    const check = withReplicaScope(() => prove(signal));
    await check();
    gradeLagging = true;
    await expect(check()).rejects.toMatchObject({
      reason: "replication is behind for events.graded_runs",
    });
  } finally {
    await store.stop(true);
  }
});

type StatementCase = { name: string; sql: string; params?: Params };

test.each<StatementCase>([
  { name: "events.graded_runs FINAL", sql: "SELECT 1 AS value FROM events.graded_runs FINAL" },
  { name: "the name in upper case", sql: "select 1 as value from EVENTS.GRADED_RUNS" },
  { name: "backtick quoting", sql: "SELECT 1 AS value FROM `events`.`graded_runs`" },
  { name: "double-quote quoting", sql: 'SELECT 1 AS value FROM "events"."graded_runs"' },
  {
    name: "a backtick-quoted name right before FINAL",
    sql: "SELECT 1 AS value FROM events.`graded_runs`FINAL",
  },
  {
    name: "a block comment between the dot and the name",
    sql: "SELECT 1 AS value FROM events./* x */graded_runs",
  },
  {
    name: "a nested block comment between the dot and the name",
    sql: "SELECT 1 AS value FROM events./* a /* b */ c */graded_runs",
  },
  {
    name: "a line comment between the dot and the name",
    sql: "SELECT 1 AS value FROM events.-- x\ngraded_runs",
  },
  {
    name: "a block comment right between the name and FINAL",
    sql: "SELECT 1 AS value FROM events.graded_runs/**/FINAL",
  },
  {
    name: "a merge() table pattern",
    sql: "SELECT 1 AS value FROM merge('events', '^graded_runs$')",
  },
  { name: "a '--' string before the name", sql: "SELECT '--' AS x, * FROM events.graded_runs" },
  { name: 'a "--" identifier before the name', sql: 'SELECT 1 AS "--", * FROM events.graded_runs' },
  { name: "a `--` identifier before the name", sql: "SELECT 1 AS `--`, * FROM events.graded_runs" },
  {
    name: "a string with an escaped quote and -- before the name",
    sql: "SELECT 'it\\'s -- ' AS x, * FROM events.graded_runs",
  },
  {
    name: "a $$ heredoc holding -- before the name",
    sql: "SELECT $$ -- $$ AS x, * FROM events.graded_runs",
  },
  {
    name: "a $q$ heredoc holding -- before the name",
    sql: "SELECT $q$ -- $q$ AS x, * FROM events.graded_runs",
  },
  {
    name: "a heredoc right after a number before the name",
    sql: "SELECT 1$$ -- $$ AS x, * FROM events.graded_runs",
  },
  {
    name: "an alias ending in $$ before a string holding $$ and --",
    sql: "SELECT 1 AS a$$, '$$ -- ' AS x, * FROM events.graded_runs",
  },
  { name: "a ‘--’ string before the name", sql: "SELECT ‘ -- ’ AS x, * FROM events.graded_runs" },
  {
    name: "a “--” identifier before the name",
    sql: "SELECT 1 AS “ -- ”, * FROM events.graded_runs",
  },
  {
    name: "a \\x67 escape inside backticks",
    sql: "SELECT 1 AS value FROM events.`\\x67raded_runs`",
  },
  {
    name: "a \\x6Z escape inside backticks, which ClickHouse 26.8 reads as _",
    sql: "SELECT 1 AS value FROM events.`graded\\x6Zruns`",
  },
  {
    name: "a \\N escape inside backticks, which ClickHouse reads as nothing",
    sql: "SELECT 1 AS value FROM events.`graded_runs\\N`",
  },
  {
    name: "a query parameter",
    sql: "SELECT 1 AS value FROM events.{table:Identifier}",
    params: { table: "graded_runs" },
  },
  {
    name: "a nested array query parameter",
    sql: "SELECT 1 AS value FROM merge('events', arrayStringConcat({tables:Array(Array(String))}[2], '|'))",
    params: { tables: [["sessions"], ["loads", "graded_runs"]] },
  },
])(
  "a statement that names graded_runs through $name is refused before it reaches the store, with an error that names the scoped grade read and no issue key",
  async ({ sql, params = {} }) => {
    await withRecordingStore(async (read, queries) => {
      const refusal = await Array.fromAsync(
        read(sql, params, decode, new AbortController().signal)
      ).then(
        () => undefined,
        (error: unknown) => error
      );
      expect(refusal).toBeInstanceOf(Error);
      expect((refusal as Error).message).toContain(
        "events.experiment_grade_facts_scoped(project, experiment_id, since, until)"
      );
      expect((refusal as Error).message).not.toMatch(/\b[A-Z][A-Z\d]*-\d+\b/);
      expect(queries).toEqual([]);
    });
  }
);

test.each<StatementCase>([
  { name: "events.graded_runs_public", sql: "SELECT 1 AS value FROM events.graded_runs_public" },
  { name: "main_graded_runs", sql: "SELECT 1 AS value FROM events.main_graded_runs" },
  { name: "graded_run_records", sql: "SELECT 1 AS value FROM events.graded_run_records" },
  {
    name: "events.graded_runs_accepted",
    sql: "SELECT 1 AS value FROM events.graded_runs_accepted",
  },
  { name: "events.graded_run_states", sql: "SELECT 1 AS value FROM events.graded_run_states" },
  {
    name: "a query parameter naming graded_runs_public",
    sql: "SELECT 1 AS value FROM events.{table:Identifier}",
    params: { table: "graded_runs_public" },
  },
  { name: "graded_runs only inside a -- comment", sql: "SELECT 1 AS value -- graded_runs" },
  { name: "graded_runs only inside a // comment", sql: "SELECT 1 AS value // graded_runs" },
  { name: "graded_runs only inside a # comment", sql: "SELECT 1 AS value # graded_runs" },
  { name: "graded_runs only inside a #! comment", sql: "SELECT 1 AS value #!graded_runs" },
  {
    name: "graded_runs only inside a nested block comment",
    sql: "SELECT 1 AS value /* a /* b */ graded_runs */",
  },
])(
  "a statement that does not read graded_runs ($name) reaches the store once and returns its row",
  async ({ sql, params = {} }) => {
    await withRecordingStore(async (read, queries) => {
      expect(
        await Array.fromAsync(read(sql, params, decode, new AbortController().signal))
      ).toEqual([{ value: 1 }]);
      expect(queries).toEqual([sql]);
    });
  }
);

test("a read the store refuses keeps the start of the store's own error text in storeText, and none of it in the message", async () => {
  const refusal =
    "Code: 241. DB::Exception: Memory limit (for query) exceeded: would use 1.81 GiB, maximum: 1.75 GiB. (MEMORY_LIMIT_EXCEEDED)";
  let body = refusal;
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () =>
      new Response(`${body}\n`, {
        status: 500,
        headers: { "X-ClickHouse-Exception-Code": "241" },
      }),
  });
  const read = createReader({ TRANSCRIPT_STORE_URL: store.url.href });
  const query = async () => {
    const error = await Array.fromAsync(
      read("SELECT 1 AS value", {}, decode, new AbortController().signal)
    ).catch((cause: unknown) => cause);
    if (!(error instanceof StoreResponseError)) throw new Error("The store read did not fail.");
    return error;
  };
  try {
    const refused = await query();
    expect(refused).toBeInstanceOf(StoreResponseError);
    expect(refused.clickHouseCode).toBe(241);
    expect(refused.storeText).toBe(refusal);
    expect(refused.message).not.toContain("DB::Exception");
    body = "x".repeat(100_000);
    const long = await query();
    expect(long.storeText.length).toBeLessThan(2_100);
    expect(long.message).not.toContain("xxxx");
  } finally {
    await store.stop(true);
  }
});

test("a refused read names its statement and the store's query ID, and the operator's cause carries them and none of the read's text", async () => {
  const requested: (string | null)[] = [];
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: (request) => {
      requested.push(new URL(request.url).searchParams.get("query_id"));
      return new Response("Code: 241. DB::Exception: Query memory limit exceeded\n", {
        status: 500,
        headers: { "X-ClickHouse-Exception-Code": "241", "X-ClickHouse-Query-Id": "5f0c3b5e-q1" },
      });
    },
  });
  const read = createReader({ TRANSCRIPT_STORE_URL: store.url.href });
  const refusal = async (sql: string) => {
    const error = await Array.fromAsync(
      read(sql, { hosts: ["private-host"] }, decode, new AbortController().signal)
    ).catch((cause: unknown) => cause);
    if (!(error instanceof StoreResponseError)) throw new Error("The store read did not fail.");
    return error;
  };
  const named = "SELECT value FROM fixture_named WHERE host IN {hosts:Array(String)}";
  nameStatements([["fixtureNamed", named]]);
  try {
    const refused = await refusal(named);
    expect(refused.statement).toBe("fixtureNamed");
    expect(refused.queryId).toBe("5f0c3b5e-q1");
    const line = operatorCause(refused);
    expect(line).toBe(
      "StoreResponseError (ClickHouse 241, statement fixtureNamed, query id 5f0c3b5e-q1)"
    );
    for (const text of ["SELECT", "fixture_named", "private-host", "DB::Exception", "memory"])
      expect(line).not.toContain(text);
    // A statement with no name takes its leading comment's label, else a hash of its text.
    expect((await refusal("/* pulls:credits */ SELECT 1 AS value")).statement).toBe(
      "pulls:credits"
    );
    const hashed = (await refusal("SELECT 2 AS value")).statement;
    expect(hashed).toMatch(/^sql-[0-9a-f]{12}$/);
    expect(statementLabel("SELECT 2 AS value")).toBe(hashed as string);
    expect(statementLabel("SELECT 3 AS value")).not.toBe(hashed as string);
    expect(requested).toEqual([null, null, null]);
  } finally {
    await store.stop(true);
  }
});

test("a refused read keeps a query ID the reader set when the store's answer names none, and drops an ID of another shape", async () => {
  let id: string | undefined;
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () =>
      new Response("Code: 241.\n", {
        status: 500,
        headers: {
          "X-ClickHouse-Exception-Code": "241",
          ...(id === undefined ? {} : { "X-ClickHouse-Query-Id": id }),
        },
      }),
  });
  const read = createReader({ TRANSCRIPT_STORE_URL: store.url.href });
  const refusal = async () => {
    const error = await Array.fromAsync(
      read("SELECT 1 AS value", {}, decode, new AbortController().signal, undefined, "refresh-7")
    ).catch((cause: unknown) => cause);
    if (!(error instanceof StoreResponseError)) throw new Error("The store read did not fail.");
    return error;
  };
  try {
    expect((await refusal()).queryId).toBe("refresh-7");
    id = "a b; SELECT secret";
    expect((await refusal()).queryId).toBeUndefined();
  } finally {
    await store.stop(true);
  }
});

test("a refusal whose body never ends is still tried again, and keeps the text that came first", async () => {
  let requests = 0;
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => {
      requests++;
      return new Response(
        new ReadableStream({
          start(controller) {
            controller.enqueue(new TextEncoder().encode("upstream connect error"));
          },
        }),
        { status: 503 }
      );
    },
  });
  const read = createReader(
    { TRANSCRIPT_STORE_URL: store.url.href },
    { retry: { delaysMs: [1, 1, 1] } }
  );
  try {
    const started = performance.now();
    const refused = await Array.fromAsync(
      read("SELECT 1 AS value", {}, decode, AbortSignal.timeout(10_000))
    ).catch((error: unknown) => error);
    expect(refused).toBeInstanceOf(StoreUnavailableError);
    expect(requests).toBe(4);
    expect(performance.now() - started).toBeLessThan(3_000);
    const cause = refused instanceof Error ? refused.cause : null;
    expect(cause instanceof StoreResponseError ? cause.storeText : null).toBe(
      "upstream connect error"
    );
  } finally {
    await store.stop(true);
  }
});

test("a reader with retry repeats a read whose connection the store closed, and stops waiting on abort", async () => {
  let connections = 0;
  const door = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        connections++;
        if (connections === 1) {
          socket.end();
          return;
        }
        socket.end(
          'HTTP/1.1 200 OK\r\nContent-Length: 12\r\nConnection: close\r\nX-ClickHouse-Summary: {"result_rows":"1"}\r\n\r\n{"value":1}\n'
        );
      },
      data() {},
    },
  });
  try {
    const url = `http://127.0.0.1:${door.port}/`;
    const read = createReader({ TRANSCRIPT_STORE_URL: url }, { retry: { delaysMs: [1] } });
    expect(
      await Array.fromAsync(read("SELECT 1 AS value", {}, decode, new AbortController().signal))
    ).toEqual([{ value: 1 }]);
    expect(connections).toBe(2);
    // An abort during the wait ends the read at once, not after the delay.
    connections = 0;
    const waiting = createReader({ TRANSCRIPT_STORE_URL: url }, { retry: { delaysMs: [60_000] } });
    const controller = new AbortController();
    const started = performance.now();
    const result = Array.fromAsync(waiting("SELECT 1 AS value", {}, decode, controller.signal));
    setTimeout(() => controller.abort(new Error("stopped")), 50);
    await expect(result).rejects.toThrow("stopped");
    expect(performance.now() - started).toBeLessThan(5_000);
  } finally {
    door.stop(true);
  }
});

// One row, then a reset inside the chunked body when the test calls `reset`, once the reader has
// the row: Bun's fetch drops the part of a body its reader has not taken when its connection
// closes.
function rowThenReset() {
  let connections = 0;
  let newest: Socket | undefined;
  const door = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        connections++;
        newest = socket;
      },
      data(socket) {
        socket.write(
          'HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\nX-ClickHouse-Summary: {"result_rows":"2"}\r\n\r\nc\r\n{"value":1}\n\r\n'
        );
      },
    },
  });
  return {
    url: `http://127.0.0.1:${door.port}/`,
    connections: () => connections,
    reset: () => newest?.terminate(),
    stop: () => door.stop(true),
  };
}

test("a store failure after the first row is not tried again, even one a retry could fix", async () => {
  const store = rowThenReset();
  try {
    const read = createReader({ TRANSCRIPT_STORE_URL: store.url }, { retry: { delaysMs: [1, 1] } });
    const rows: unknown[] = [];
    let failure: unknown;
    try {
      for await (const row of read("SELECT 1 AS value", {}, decode, new AbortController().signal)) {
        rows.push(row);
        store.reset();
      }
    } catch (error) {
      failure = error;
    }
    // A reset before the first row is tried again; after it, a retry would repeat the row.
    expect((failure as { code?: unknown } | undefined)?.code).toBe("ECONNRESET");
    expect(rows).toEqual([{ value: 1 }]);
    expect(store.connections()).toBe(1);
  } finally {
    store.stop();
  }
});

// A store whose door refuses every query, as during a replica restart.
function refusingStore(
  answer: (request: number) => Response = () => new Response("", { status: 503 })
) {
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => answer(++requests),
  });
  return { url: server.url.href, requests: () => requests, stop: () => server.stop(true) };
}

test("a cancelled read is not tried again and does not wait, whatever the reason it was cancelled with", async () => {
  const controller = new AbortController();
  // The reason is one the retry would take, so only the cancellation stops the retry.
  const reason = Object.assign(new Error("The caller went away."), { code: "ECONNRESET" });
  const store = refusingStore(() => {
    controller.abort(reason);
    return new Response("", { status: 503 });
  });
  try {
    const retried: number[] = [];
    const read = createReader(
      { TRANSCRIPT_STORE_URL: store.url },
      { retry: { delaysMs: [60_000], onRetry: (_cause, attempt) => retried.push(attempt) } }
    );
    await expect(
      settled(
        "the cancelled read to end",
        Array.fromAsync(read("SELECT 1 AS value", {}, decode, controller.signal))
      )
    ).rejects.toBe(reason);
    expect(retried).toEqual([]);
    expect(store.requests()).toBe(1);
  } finally {
    await store.stop();
  }
});

test("a read cancelled after its retry was chosen does not wait for the delay", async () => {
  const controller = new AbortController();
  const store = refusingStore();
  try {
    // The cancellation lands after the reader chose to retry and before its wait starts.
    const read = createReader(
      { TRANSCRIPT_STORE_URL: store.url },
      { retry: { delaysMs: [60_000], onRetry: () => controller.abort(new Error("stopped")) } }
    );
    await expect(
      settled(
        "the cancelled read to end",
        Array.fromAsync(read("SELECT 1 AS value", {}, decode, controller.signal))
      )
    ).rejects.toThrow("stopped");
    expect(store.requests()).toBe(1);
  } finally {
    await store.stop();
  }
});

test("a retry whose wait ends on its timer leaves no abort listener on the caller's signal", async () => {
  const store = refusingStore((request) =>
    request === 1 ? new Response("", { status: 503 }) : storeAnswer('{"value":1}\n')
  );
  try {
    const read = createReader({ TRANSCRIPT_STORE_URL: store.url }, { retry: { delaysMs: [1] } });
    const { signal } = new AbortController();
    expect(await Array.fromAsync(read("SELECT 1 AS value", {}, decode, signal))).toEqual([
      { value: 1 },
    ]);
    expect(store.requests()).toBe(2);
    expect(getEventListeners(signal, "abort")).toHaveLength(0);
  } finally {
    await store.stop();
  }
});

test("a request whose store read the door refused answers 503 with Retry-After, and a store error stays 500", async () => {
  const store = refusingStore((request) =>
    request === 1
      ? new Response("", { status: 503 })
      : new Response("Code: 241", {
          status: 500,
          headers: { "X-ClickHouse-Exception-Code": "241" },
        })
  );
  // A port with nothing listening: the connection is refused.
  const closed = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response("") });
  const closedUrl = closed.url.href;
  await closed.stop(true);
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    const route = (url: string) =>
      defineRoute({
        path: "/api/store",
        schema: z.array(valueSchema),
        handle: ({ signal }) =>
          Array.fromAsync(
            createReader({ TRANSCRIPT_STORE_URL: url })("SELECT 1 AS value", {}, decode, signal)
          ),
      });
    const ask = (url: string) =>
      createHandler([route(url)])(
        new Request("http://localhost/api/store", {
          headers: { "Tailscale-User-Login": "operator@example.com" },
        })
      );
    const unavailable = {
      error: {
        code: "unavailable",
        message: "The transcript store is not available. Try again in a few seconds.",
      },
    };
    for (const url of [store.url, closedUrl]) {
      const answer = await ask(url);
      expect([answer.status, answer.headers.get("Retry-After"), await answer.json()]).toEqual([
        503,
        "2",
        unavailable,
      ]);
    }
    const failed = await ask(store.url);
    expect([failed.status, (await failed.json()).error.code]).toEqual([500, "internal_error"]);
  } finally {
    errors.mockRestore();
    await store.stop();
  }
});

test("a request whose store read fails after rows came back answers 500, not a partial result", async () => {
  // One row, then the connection closes inside the chunked body, once the reader has decoded the
  // row. The row comes 100 ms after the head, as it can on a loaded machine: a close at a fixed
  // time after the head (50 ms, before) comes first then, and no row comes back.
  const { promise: rowDecoded, resolve: decodedRow } = Promise.withResolvers<void>();
  const door = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      data(socket) {
        socket.write(
          'HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\nX-ClickHouse-Summary: {"result_rows":"2"}\r\n\r\n'
        );
        setTimeout(() => socket.write('c\r\n{"value":1}\n\r\n'), 100);
        void rowDecoded.then(() => socket.terminate());
      },
    },
  });
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    const handle = createHandler([
      defineRoute({
        path: "/api/store",
        schema: z.array(valueSchema),
        handle: ({ signal }) =>
          Array.fromAsync(
            createReader({ TRANSCRIPT_STORE_URL: `http://127.0.0.1:${door.port}/` })(
              "SELECT 1 AS value",
              {},
              (raw) => {
                const row = decode(raw);
                decodedRow();
                return row;
              },
              signal
            )
          ),
      }),
    ]);
    const answer = await handle(
      new Request("http://localhost/api/store", {
        headers: { "Tailscale-User-Login": "operator@example.com" },
      })
    );
    // A retry would repeat rows, and the rows so far are not the whole result.
    expect([
      answer.status,
      answer.headers.get("Retry-After"),
      (await answer.json()).error.code,
    ]).toEqual([500, null, "internal_error"]);
  } finally {
    errors.mockRestore();
    door.stop(true);
  }
});

/** A store whose answer is status 200 with `body`, and `summary` as its X-ClickHouse-Summary. */
async function answering(body: string, summary?: string) {
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () =>
      new Response(body, {
        headers: summary === undefined ? {} : { "X-ClickHouse-Summary": summary },
      }),
  });
  const read = createReader({ TRANSCRIPT_STORE_URL: store.url.href }, { retry: { delaysMs: [1] } });
  const rows: { value: number }[] = [];
  try {
    for await (const row of read("SELECT value", {}, decode, new AbortController().signal))
      rows.push(row);
    return { rows: rows.length, error: null };
  } catch (error) {
    return { rows: rows.length, error };
  } finally {
    await store.stop(true);
  }
}
const lines = (n: number) =>
  Array.from({ length: n }, (_, value) => `${JSON.stringify({ value })}\n`).join("");
const summary = (rows: number) =>
  JSON.stringify({ read_rows: "1000", result_rows: String(rows), result_bytes: "1" });

test("an answer that ends cleanly before the server's row count fails, and a complete one does not", async () => {
  // As the door sends it: the server's count of the answer's rows in X-ClickHouse-Summary.
  expect(await answering(lines(1000), summary(1000))).toEqual({ rows: 1000, error: null });
  const short = await answering(lines(500), summary(1000));
  expect(short.rows).toBe(500);
  expect(short.error).toBeInstanceOf(StoreIncompleteError);
  expect(String(short.error)).toContain("ended after 500 of 1000 rows");
  const uncounted = await answering(lines(3));
  expect(uncounted.rows).toBe(0);
  expect(uncounted.error).toBeInstanceOf(StoreIncompleteError);
  // An empty answer that the server counted as empty is complete.
  expect(await answering("", summary(0))).toEqual({ rows: 0, error: null });
});

type Framing = "length" | "chunked" | "close";

async function framedAnswer<T>(
  framing: Framing,
  rows: number,
  header: string | null,
  decodeRow: (raw: unknown) => T = decode as (raw: unknown) => T
) {
  const body = lines(rows);
  const head = [
    "HTTP/1.1 200 OK",
    "Content-Type: application/x-ndjson; charset=UTF-8",
    "Connection: close",
    ...(header === null ? [] : [`X-ClickHouse-Summary: ${header}`]),
    ...(framing === "length" ? [`Content-Length: ${Buffer.byteLength(body)}`] : []),
    ...(framing === "chunked" ? ["Transfer-Encoding: chunked"] : []),
  ].join("\r\n");
  const framed =
    framing === "chunked"
      ? `${body ? `${Buffer.byteLength(body).toString(16)}\r\n${body}\r\n` : ""}0\r\n\r\n`
      : body;
  let requests = 0;
  const answered = new WeakSet<object>();
  const door = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      data(socket) {
        if (answered.has(socket)) return;
        answered.add(socket);
        requests++;
        socket.end(`${head}\r\n\r\n${framed}`);
      },
    },
  });
  const read = createReader(
    { TRANSCRIPT_STORE_URL: `http://127.0.0.1:${door.port}/` },
    { retry: { delaysMs: [1, 1] } }
  );
  const received: T[] = [];
  try {
    for await (const row of read("SELECT value", {}, decodeRow, new AbortController().signal))
      received.push(row);
    return { received, error: null as unknown, requests };
  } catch (error) {
    return { received, error, requests };
  } finally {
    door.stop(true);
  }
}

const proofs: { name: string; rows: number; summary: string | null; stated: number | null }[] = [
  { name: "one row and no summary", rows: 1, summary: null, stated: null },
  { name: "no row and no summary", rows: 0, summary: null, stated: null },
  { name: "a summary without result_rows", rows: 1, summary: '{"read_rows":"1"}', stated: null },
  { name: "a result_rows that is a word", rows: 1, summary: '{"result_rows":"one"}', stated: null },
  { name: "a negative result_rows", rows: 1, summary: '{"result_rows":"-1"}', stated: null },
  { name: "a fractional result_rows", rows: 1, summary: '{"result_rows":"1.5"}', stated: null },
  { name: "a summary that is not JSON", rows: 1, summary: "result_rows=1", stated: null },
  { name: "two counted and one sent", rows: 1, summary: '{"result_rows":"2"}', stated: 2 },
  { name: "one counted and two sent", rows: 2, summary: '{"result_rows":"1"}', stated: 1 },
  { name: "one counted and one sent", rows: 1, summary: '{"result_rows":"1"}', stated: 1 },
  { name: "none counted and none sent", rows: 0, summary: '{"result_rows":"0"}', stated: 0 },
  { name: "three counted and three sent", rows: 3, summary: summary(3), stated: 3 },
];

test.each(
  (["length", "chunked", "close"] as const).flatMap((framing) =>
    proofs.map((proof) => ({ framing, ...proof }))
  )
)(
  "a $framing-framed answer with $name that ends cleanly is read only when the count proves it whole",
  async ({ framing, rows, summary: header, stated }) => {
    const answer = await framedAnswer(framing, rows, header);
    expect(answer.requests).toBe(1);
    if (stated === rows) {
      expect(answer.error).toBeNull();
      expect(answer.received).toEqual(Array.from({ length: rows }, (_, value) => ({ value })));
      return;
    }
    expect(answer.error).toBeInstanceOf(StoreIncompleteError);
    if (stated === null) expect(answer.received).toEqual([]);
  }
);

test("the count is checked against the rows the answer holds, not the rows a decoder keeps", async () => {
  const keepEven = (raw: unknown) => {
    const { value } = valueSchema.parse(raw);
    return value % 2 === 0 ? value : undefined;
  };
  const whole = await framedAnswer("chunked", 3, summary(3), keepEven);
  expect([whole.error, whole.received]).toEqual([null, [0, undefined, 2]]);
  const kept = await framedAnswer("chunked", 3, summary(2), keepEven);
  expect(kept.error).toBeInstanceOf(StoreIncompleteError);
  const uncounted = await framedAnswer("chunked", 3, null, keepEven);
  expect([uncounted.error instanceof StoreIncompleteError, uncounted.received]).toEqual([true, []]);
});

test("store read hides a row decoder's raw JSON error", async () => {
  const payload = "fixture data held by the decoder";
  const answer = await framedAnswer("chunked", 1, summary(1), () => {
    throw new SyntaxError(payload);
  });
  expect(answer.received).toEqual([]);
  expect(answer.error).toBeInstanceOf(StoreAnswerError);
  expect(String(answer.error)).not.toContain(payload);
});

test("recovery defers refused reads with missing, short and surplus row counts", async () => {
  const uncounted = (await framedAnswer("length", 1, null)).error;
  const short = (await framedAnswer("length", 1, summary(2))).error;
  const surplus = (await framedAnswer("length", 2, summary(1))).error;
  for (const [error, expected, received, rowCountFailure] of [
    [uncounted, null, 0, "missing"],
    [short, 2, 1, "short"],
    [surplus, 1, 2, "surplus"],
  ] as const) {
    expect(error).toBeInstanceOf(StoreIncompleteError);
    expect(error).toMatchObject({ expected, received, rowCountFailure });
    expect(isRecoveryReadFailure(error)).toBe(true);
  }
  expect(operatorCause(uncounted)).toContain("StoreIncompleteError");
  expect(operatorCause(uncounted)).not.toBe(operatorCause(short));
  expect(String(uncounted)).not.toBe(String(short));
  for (const text of [
    operatorCause(uncounted),
    recoveryFailureSummary(uncounted),
    String(uncounted),
  ])
    expect(text).not.toContain('"value"');
});

test("an answer whose body ends in the server's exception text fails as invalid", async () => {
  const text = `${lines(500)}Code: 241. DB::Exception: Memory limit (for query) exceeded. (MEMORY_LIMIT_EXCEEDED)\n`;
  const failed = await answering(text, summary(1000));
  expect(failed.rows).toBe(500);
  expect(String(failed.error)).toContain("invalid JSON");
  const row = `${lines(500)}${JSON.stringify({ exception: "Code: 241. DB::Exception: Memory limit" })}\n`;
  expect((await answering(row, summary(1000))).error).toBeInstanceOf(Error);
});

test("an answer whose connection closes before its last chunk fails, after the rows already read", async () => {
  const body = lines(500);
  let connection: Socket | undefined;
  const raw = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        connection = socket;
      },
      data(socket) {
        socket.write(
          "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n" +
            `X-ClickHouse-Summary: ${summary(1000)}\r\n\r\n` +
            `${Buffer.byteLength(body).toString(16)}\r\n${body}\r\n`
        );
      },
    },
  });
  try {
    const read = createReader({ TRANSCRIPT_STORE_URL: `http://127.0.0.1:${raw.port}/` });
    const rows: unknown[] = [];
    let error: unknown = null;
    try {
      for await (const row of read("SELECT value", {}, decode, new AbortController().signal)) {
        rows.push(row);
        if (rows.length === 500) connection?.end();
      }
    } catch (cause) {
      error = cause;
    }
    expect(rows).toHaveLength(500);
    expect(error).toBeInstanceOf(Error);
  } finally {
    raw.stop(true);
  }
});

test("a recovery read that ended early defers its sessions, as other transport failures do", () => {
  const short = new StoreIncompleteError(2, 1);
  expect(isRecoveryReadFailure(short)).toBe(true);
  expect(isRecoveryReadFailure(new StoreUnavailableError(short))).toBe(true);
  // Invalid SQL is still no recovery failure.
  expect(isRecoveryReadFailure(new Error("The activity store returned invalid JSON."))).toBe(false);
});

test("the operator's cause names the error's class and its code, and no query or answer", () => {
  expect(operatorCause(new StoreIncompleteError(2, 1))).toBe("StoreIncompleteError (1 of 2 rows)");
  expect(operatorCause(new StoreResponseError(503))).toBe("StoreResponseError (HTTP 503)");
  expect(operatorCause(new StoreResponseError(500, 159, "Code: 159. DB::Exception: Timeout"))).toBe(
    "StoreResponseError (ClickHouse 159)"
  );
  expect(operatorCause(new UnreadSessionsError([{ host: "a", sessionId: "b" }], 241))).toBe(
    "UnreadSessionsError (ClickHouse 241, 1 session)"
  );
  expect(
    operatorCause(
      new UnreadSessionsError([{ host: "a", sessionId: "b" }], 241, {
        statement: "memberRangeIntervalRevisions",
        queryId: "q-2",
      })
    )
  ).toBe(
    "UnreadSessionsError (ClickHouse 241, 1 session, statement memberRangeIntervalRevisions, query id q-2)"
  );
  expect(
    operatorCause(
      new StoreUnavailableError(
        new StoreResponseError(503, undefined, "", undefined, "q-3", "changes")
      )
    )
  ).toBe("StoreUnavailableError (HTTP 503, statement changes, query id q-3)");
  expect(
    operatorCause(
      new UnreadSessionsError(
        [
          { host: "a", sessionId: "b" },
          { host: "a", sessionId: "c" },
        ],
        159
      )
    )
  ).toBe("UnreadSessionsError (ClickHouse 159, 2 sessions)");
  // A real SQLite error: its class is in `name`, not in the constructor Bun builds it from.
  let sqlite: unknown = null;
  try {
    new Database(":memory:").run("SELECT nothing FROM nowhere");
  } catch (error) {
    sqlite = error;
  }
  expect((sqlite as Error).name).toBe("SQLiteError");
  expect(operatorCause(sqlite)).toBe("SQLiteError (SQLITE_ERROR)");
  expect(operatorCause(Object.assign(new Error("SQLite failed"), { code: "SQLITE_FULL" }))).toBe(
    "Error (SQLITE_FULL)"
  );
  // A class with no plain name, and a value that is no error, say only what they are.
  class $Odd extends Error {}
  const odd = new $Odd("odd");
  odd.name = "";
  expect(operatorCause(odd)).toBe("Error");
  expect(operatorCause(null)).toBe("object");
  // A code that is not a plain name, and a value that is no error at all, say only the class.
  expect(operatorCause(Object.assign(new Error("odd"), { code: "SELECT 1 FROM t" }))).toBe("Error");
  expect(operatorCause("a string")).toBe("string");
  for (const text of [
    operatorCause(new StoreResponseError(500, 159, "Code: 159. DB::Exception: Timeout")),
    operatorCause(new StoreUnavailableError(new StoreResponseError(502, undefined, "bad gateway"))),
  ]) {
    expect(text).not.toContain("DB::Exception");
    expect(text).not.toContain("gateway");
  }
});

test("wrapped row count errors retain their cause and give distinct operator summaries", () => {
  const standalone = (n: number) => new RegExp(`(?<![\\w.,:-])${n}(?![\\w.,:-])`);
  const shortError = new StoreIncompleteError(2, 1);
  const short = new StoreUnavailableError(shortError);
  const longer = new StoreUnavailableError(new StoreIncompleteError(3, 1));
  expect(short.cause).toBe(shortError);
  expect(short.cause).toMatchObject({ expected: 2, received: 1, rowCountFailure: "short" });
  expect(longer.cause).toMatchObject({ expected: 3, received: 1, rowCountFailure: "short" });

  const inner = operatorCause(short.cause);
  expect(inner).toContain("StoreIncompleteError");
  expect(inner).toMatch(standalone(1));
  expect(inner).toMatch(standalone(2));
  const longerInner = operatorCause(longer.cause);
  expect(longerInner).toMatch(standalone(3));
  expect(longerInner).not.toMatch(standalone(2));

  expect(operatorCause(short)).toStartWith("StoreUnavailableError");
  const wrappedCauses = [
    new StoreUnavailableError(new StoreIncompleteError(null, 0)),
    short,
    new StoreUnavailableError(new StoreIncompleteError(1, 2)),
    new StoreUnavailableError(new Error("synthetic failure")),
  ].map(operatorCause);
  expect(new Set(wrappedCauses).size).toBe(4);
});
