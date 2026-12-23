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
