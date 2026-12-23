import { expect, test } from "bun:test";
import { type AskDependencies, runAsk } from "./ask";

const scope = {
  rootKey: "VLX-5003",
  relatedRoots: ["VLX-5011"],
  issueKeys: ["VLX-5003", "VLX-5011", "VLX-5012"],
};
const to = "2026-12-23T07:17:00.000Z";
const from = "2026-12-22T07:17:00.000Z";
const schema = async () => "events.issue_events_public (at DateTime64, issue_key String)";

test("uses named UTC time rather than the supplied default and reports the executed preview", async () => {
  const rows = Array.from({ length: 51 }, (_, id) => ({ id }));
  const answer = await runAsk(
    { question: "What changed since 03:44 UTC today?", from, to, scope },
    {
      schema,
      complete: async (system) =>
        system.includes('"reading"')
          ? { reading: "The first event is represented by row 0." }
          : {
              sql: "SELECT issue_key AS id FROM events.issue_events_public WHERE has(activity_issue_keys, issue_key) AND at >= activity_from AND at < activity_to ORDER BY at DESC",
            },
      query: async (_sql, limit, _signal, params) => {
        expect(limit).toBe(51);
        expect(params?.from).toBe("2026-12-23T03:44:00.000Z");
        return rows;
      },
    }
  );
  expect(answer.rows.length).toBe(50);
  expect(answer.limitReached).toBe(true);
  expect(answer.reading).toContain("at least 51");
  expect(answer.receipt.scope).toEqual({
    mode: "tree",
    roots: ["VLX-5003", "VLX-5011"],
    issueCount: 3,
    bindingUsed: true,
  });
  expect(answer.receipt.window).toEqual({
    from: "2026-12-23T03:44:00.000Z",
    to,
    source: "question",
    bindingUsed: true,
  });
  expect(
    answer.receipt.controls.some((check) => check.stage === "preview" && check.outcome === "ok")
  ).toBe(true);
});

test("uses the canonical store spelling of literals in host filters only", async () => {
  const query: AskDependencies["query"] = async (sql) => {
    expect(sql).toContain("host IN ('legion-linux')");
    expect(sql).toContain("title = 'LEGION-LINUX'");
    return [{ host: "legion-linux" }];
  };
  const answer = await runAsk(
    { question: "Find LEGION-LINUX sessions", from, to },
    {
      schema,
      hosts: async () => ["legion-linux"],
      query,
      complete: async (system) =>
        system.includes('"reading"')
          ? { reading: "One row matched on LEGION-LINUX." }
          : {
              sql: "SELECT host FROM transcripts.sessions_latest WHERE host IN ('LEGION-LINUX') AND title = 'LEGION-LINUX' LIMIT 1",
            },
    }
  );
  expect(answer.reading).toContain("legion-linux");
  expect(answer.rows).toEqual([{ host: "legion-linux" }]);
  expect(
    answer.receipt.controls.some(
      (check) => check.stage === "host-normalization" && check.detail?.includes("legion-linux")
    )
  ).toBe(true);
});

test("reports the failed stage and both attempts without returning upstream payloads", async () => {
  const deps: AskDependencies = {
    schema,
    complete: async () => ({ sql: "SELECT 1" }),
    query: async () => {
      throw new Error("private upstream payload");
    },
  };
  try {
    await runAsk({ question: "What ran?", from, to }, deps);
    throw new Error("Expected failure");
  } catch (error) {
    expect(error).toMatchObject({
      stage: "execute",
      receipt: {
        window: { from, to },
        controls: expect.arrayContaining([{ stage: "execute", outcome: "failed", attempt: 2 }]),
      },
    });
    expect(JSON.stringify(error)).not.toContain("private upstream payload");
  }
});
