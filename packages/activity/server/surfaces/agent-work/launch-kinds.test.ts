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

test("reads the explicit launch kind for one parent and rejects duplicate child job paths", async () => {
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql.includes("agent_work_selected_jobs")) {
      expect(params.jobs).toEqual(["Reviewer", "Reviewer"]);
      expect(params.hosts).toEqual(["box-a", "box-b"]);
      yield decode({ host: "box-a", sessionId: "parent", job: "Reviewer", kind: "scout" });
      yield decode({ host: "box-b", sessionId: "parent", job: "Reviewer", kind: "reviewer" });
      return;
    }
    for (const [host, id, job] of [
      ["box-a", "first", "Reviewer"],
      ["box-a", "second", "Reused"],
      ["box-a", "third", "Reused"],
      ["box-b", "fourth", "Reviewer"],
    ]) {
      yield decode({
        host,
        sessionId: "parent",
        id,
        at: quarter,
        endedAt: quarter + 15_000,
        title: "Recorded title",
        role: "worker",
        format: "omp",
        ...(sql.includes(" AS job") && { job }),
      });
    }
  };
  const launches = await Array.fromAsync(
    readSubagentWork(store, cut, parents, new AbortController().signal)
  );
  expect(
    launches.map(({ childSession, name, agentKind }) => [childSession, name, agentKind ?? null])
  ).toEqual([
    ["first", "Recorded title", "scout"],
    ["second", "Recorded title", null],
    ["third", "Recorded title", null],
    ["fourth", "Recorded title", "reviewer"],
  ]);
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
