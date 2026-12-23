import { expect, test } from "bun:test";
import { readonlySelect, runAsk } from "./ask";
import { discover } from "./discovery";
import { openDiscovery } from "./discovery-store";

for (const sql of [
  "SELECT 1; SELECT 2",
  "INSERT INTO t SELECT 1",
  "SELECT 1 INTO OUTFILE 'x'",
  "SELECT 1 SETTINGS readonly=0",
  "SELECT 1 FORMAT JSON",
  "SELECT * FROM url('https://example.org')",
  "SELECT * FROM azureBlobStorageCluster('external')",
  "SELECT * FROM `u\\rl`('https://example.org')",
  "SELECT * FROM system.settings",
  "SELECT 1) UNION ALL SELECT (2",
  "SELECT 1 /* comment */",
  "WITH x AS (DELETE FROM t) SELECT 1",
]) {
  test(`rejects unsafe SQL: ${sql}`, () => expect(() => readonlySelect(sql)).toThrow());
}

test("allows a CTE, quoted semicolons, a trailing semicolon and readonly SQL", () => {
  expect(readonlySelect("WITH x AS (SELECT 'it''s; -- fine' AS s) SELECT s FROM x;")).toBe(
    "WITH x AS (SELECT 'it''s; -- fine' AS s) SELECT s FROM x"
  );
});

test("uses the query error for exactly one retry and does not turn an empty read into zero", async () => {
  const attempts: string[] = [];
  const output = await runAsk(
    { question: "What ran?" },
    {
      schema: async () => "events.activity (at DateTime)",
      complete: async (_system, input) => {
        attempts.push(input);
        return { sql: attempts.length === 1 ? "SELECT no_such_column" : "SELECT 1" };
      },
      query: async (sql, limit) => {
        expect(limit).toBe(2_000);
        if (sql.includes("no_such_column")) throw new Error("Unknown identifier no_such_column");
        return [];
      },
    }
  );
  expect(attempts).toHaveLength(2);
  expect(attempts[1]).toContain("Unknown identifier no_such_column");
  expect(output.reading).toContain("unknown");
  expect(output.sql).toBe("SELECT 1");
});

test("retries a roots-only miss when the Timeline records a descendant session", async () => {
  const scope = {
    rootKey: "VLX-5003",
    relatedRoots: ["VLX-5011"],
    issueKeys: ["VLX-5003", "VLX-5011", "VLX-5012"],
  };
  const attempts: { system: string; input: string }[] = [];
  const child = { id: "session-on-child", issueKey: "VLX-5012", role: "reviewer" };
  const answer = await runAsk(
    {
      question: "Which sessions ran in these trees?",
      scope,
      from: "2026-01-01T00:00:00Z",
      to: "2026-01-01T12:00:00Z",
    },
    {
      schema: async () => "transcripts.sessions_latest (session_id: String)",
      complete: async (system, input) => {
        attempts.push({ system, input });
        if (attempts.length === 1)
          return { sql: "SELECT id FROM activity_sessions WHERE issueKey = 'VLX-5003'" };
        if (attempts.length === 2)
          return { sql: "SELECT id, issueKey, role FROM activity_sessions" };
        return { reading: "A reviewer session ran on VLX-5012." };
      },
      query: async (sql, limit, _signal, params) => {
        expect(params?.keys).toEqual(scope.issueKeys);
        if (limit === 1) return [{ id: child.id, issueKey: child.issueKey }];
        return sql.includes("WHERE issueKey = 'VLX-5003'") ? [] : [child];
      },
    }
  );
  expect(attempts[0]?.input).toContain('"VLX-5012"');
  expect(attempts[0]?.system).toContain("events.dispatch_events_public");
  expect(attempts[1]?.input).toContain("Timeline");
  expect(attempts[1]?.input).toContain("VLX-5012");
  expect(attempts[2]?.system).toContain("activity_sessions relation is already filtered");
  expect(attempts[2]?.input).toContain('"VLX-5012"');
  expect(answer.rows).toEqual([child]);
});

test("does not spend another model call when both the query and the Timeline are empty", async () => {
  let modelCalls = 0;
  const answer = await runAsk(
    {
      question: "Which sessions ran in this tree?",
      scope: { rootKey: "VLX-5003", relatedRoots: [], issueKeys: ["VLX-5003"] },
    },
    {
      schema: async () => "transcripts.sessions_latest (session_id: String)",
      complete: async () => {
        modelCalls++;
        return { sql: "SELECT id FROM activity_sessions" };
      },
      query: async () => [],
    }
  );
  expect(modelCalls).toBe(1);
  expect(answer.reading).toContain("unknown");
});

test("uses a recorded Timeline event as the retry hint if there are no sessions", async () => {
  const inputs: string[] = [];
  const answer = await runAsk(
    {
      question: "Which issue changed?",
      scope: { rootKey: "VLX-5003", relatedRoots: [], issueKeys: ["VLX-5003"] },
    },
    {
      schema: async () => "events.dispatch_events_public (type: String)",
      complete: async (_system, input) => {
        inputs.push(input);
        return { sql: "SELECT issue_key FROM events.dispatch_events_public LIMIT 1" };
      },
      query: async (sql) =>
        sql.includes("FROM markers ORDER BY") ? [{ issueKey: "VLX-5003" }] : [],
    }
  );
  expect(inputs).toHaveLength(2);
  expect(inputs[1]).toContain("recorded event on VLX-5003");
  expect(answer.rows).toEqual([]);
});

test("a later discovery of the same episode does not reset its review", () => {
  const store = openDiscovery(":memory:");
  try {
    const row = {
      key: "one:pr-12",
      title: "Three reviews",
      reason: "Three review receipts",
      occurredAt: "2026-01-01T00:00:00.000Z",
      evidence: [{ label: "Pull request", url: "https://github.com/example/test/pull/12" }],
    };
    expect(store.record([row])).toBe(1);
    const [candidate] = store.list();
    expect(candidate?.status).toBe("candidate");
    expect(store.resolve(candidate?.id ?? 0, "confirmed")).toBe(true);
    expect(store.record([row])).toBe(0);
    expect(store.list().map((value) => value.status)).toEqual(["confirmed"]);
  } finally {
    store.close();
  }
});

test("Discovery keeps valid episodes when another result does not point to evidence", async () => {
  const store = openDiscovery(":memory:");
  try {
    const run = await discover(
      {
        schema: async () => "events.activity (at DateTime)",
        complete: async () => ({
          checks: [
            { question: "A read that returns one good and one bad row", sql: "SELECT 1" },
            { question: "A read that finds no candidates", sql: "SELECT 2" },
          ],
        }),
        query: async (sql) =>
          sql.includes("\nSELECT 1\n")
            ? [
                {
                  episode_key: "one",
                  title: "A candidate",
                  reason: "Two records disagree",
                  occurred_at: "2026-01-01 05:00:00",
                  evidence: "https://github.com/example/repo/pull/12",
                },
                {
                  episode_key: "two",
                  title: "No link",
                  reason: "Needs evidence",
                  occurred_at: "2026-01-01 05:00:00",
                  evidence: "https://elsewhere.example",
                },
              ]
            : [],
      },
      store,
      new URL("https://dispatch.example/"),
      new Date("2026-01-01T06:00:00Z")
    );
    expect(run.added).toBe(1);
    expect(store.list().map((row) => row.evidence[0]?.url)).toEqual([
      "https://github.com/example/repo/pull/12",
    ]);
    expect(
      run.checks.find((check) => check.question.startsWith("A read that returns"))
    ).toMatchObject({ hits: 1, error: expect.any(String) });
  } finally {
    store.close();
  }
});
