import { expect, test } from "bun:test";
import { openModel } from "../../model";
import type { StoreReader } from "../../sources/store";
import { migrations } from "./index";
import { readLaunchKindUsage } from "./launch-kinds";
import { readSubagentWork } from "./source";

const quarter = 900_000;
const cut = { from: quarter, to: 2 * quarter, observedAt: 3 * quarter, previous: null };
const parents = [
  ["box-a", "parent"],
  ["box-b", "parent"],
] as const;

test("batches exact launch kinds across hours and rejects same-hour duplicate job paths", async () => {
  const later = 8 * 3_600_000;
  let lookups = 0;
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql.includes("agent_work_selected_jobs")) {
      lookups++;
      expect(params.jobs).toEqual(["Reviewer", "Reviewer", "Reviewer"]);
      expect(params.hosts).toEqual(["box-a", "box-b", "box-a"]);
      expect(params.jobFrom).toEqual([quarter, quarter, later]);
      yield decode({
        host: "box-a",
        sessionId: "parent",
        job: "Reviewer",
        fromAt: quarter,
        kind: "scout",
      });
      yield decode({
        host: "box-b",
        sessionId: "parent",
        job: "Reviewer",
        fromAt: quarter,
        kind: "reviewer",
      });
      yield decode({
        host: "box-a",
        sessionId: "parent",
        job: "Reviewer",
        fromAt: later,
        kind: "tester",
      });
      return;
    }
    for (const [host, id, job, at] of [
      ["box-a", "first", "Reviewer", quarter],
      ["box-a", "second", "Reused", quarter],
      ["box-a", "third", "Reused", quarter],
      ["box-b", "fourth", "Reviewer", quarter],
      ["box-a", "fifth", "Reviewer", later],
    ] as const) {
      yield decode({
        host,
        sessionId: "parent",
        id,
        at,
        endedAt: at + 15_000,
        title: "Recorded title",
        role: "worker",
        format: "omp",
        ...(sql.includes(" AS job") && { job }),
      });
    }
  };
  const launches = await Array.fromAsync(
    readSubagentWork(
      store,
      { ...cut, to: later + quarter, observedAt: later + 2 * quarter },
      parents,
      new AbortController().signal
    )
  );
  expect(
    launches.map(({ childSession, name, agentKind }) => [childSession, name, agentKind ?? null])
  ).toEqual([
    ["first", "Recorded title", "scout"],
    ["second", "Recorded title", null],
    ["third", "Recorded title", null],
    ["fourth", "Recorded title", "reviewer"],
    ["fifth", "Recorded title", "tester"],
  ]);
  expect(lookups).toBe(1);
});

test("kind totals count scoped launches and omit masked and unlinked spans", () => {
  const model = openModel(":memory:", migrations);
  try {
    model.db.run("INSERT INTO agent_work_fill_state VALUES (1,'kept',9000,1000,8000,1,1,'[]')");
    const kind = model.db.query("INSERT INTO agent_work_launch_kinds VALUES (?,?,?,?)");
    const launch = model.db.query("INSERT INTO agent_work_launches VALUES (?,?,?,?,?,?)");
    const rows = [
      ["box-a", "one", 1000, 1500, "reviewer"],
      ["box-a", "two", 2000, null, "reviewer"],
      ["box-a", "three", 3000, 11000, "scout"],
      ["box-a", "masked", 5000, 6000, "scout"],
      ["box-b", "outside", 4000, 5000, "scout"],
      ["box-a", "unlinked", 4000, 5000, null],
    ] as const;
    for (const [host, child, from, last, recordedKind] of rows) {
      launch.run(host, "parent", child, from, last, "Recorded title");
      if (recordedKind) kind.run(host, "parent", child, recordedKind);
    }
    const prefix =
      "WITH periods(host,session_id,from_at,to_at) AS (VALUES ('box-a','parent',1000,8000))";
    const params = { from: 1000, to: 8000 };
    const gaps = [{ from: 5000, to: 6000 }];
    expect(readLaunchKindUsage(model.db, "kept", prefix, params, gaps)).toEqual({
      knownLaunches: 3,
      top: [
        { kind: "reviewer", launches: 2, timed: 1, durationMs: 500 },
        { kind: "scout", launches: 1, timed: 1, durationMs: 5000 },
      ],
    });
    expect(readLaunchKindUsage(model.db, "later core", prefix, params, gaps)).toBeUndefined();
  } finally {
    model.close();
  }
});
