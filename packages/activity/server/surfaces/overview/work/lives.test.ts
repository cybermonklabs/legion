import { expect, test } from "bun:test";
import { openModel } from "../../../model";
import type { StoreReader } from "../../../sources/store";
import { checkinMigrations } from "../checkin";
import { workMigrations, workRefresh } from "./index";
import { openPrerequisites } from "./prerequisites";
import {
  type Life,
  workCommentsSql,
  workLivesKeyedSql,
  workLivesSql,
  workSnapshotsSql,
} from "./source";

const from = Date.parse("2026-12-23T15:00:00Z");
const to = Date.parse("2026-12-23T21:00:24.364Z");
const observedAt = to + 1000;
const at = (time: string) => Date.parse(`2026-12-23T${time}Z`);
const owner = "owner@example.com";

const snapshot = (key: string, event: number, happened: number, status: string) => ({
  key,
  project: "TEST",
  event: String(event),
  at: happened,
  observedAt: happened,
  type: event === 1 ? "issue.created" : "issue.updated",
  title: `Record of ${key}`,
  status,
  owner,
  priority: null,
  resolvedPriority: null,
  claimed: false,
  ancestors: [],
  blockers: [],
  labels: [],
});

type Change<T> = [at: number, to: T];
const life = (
  key: string,
  status: Change<string>[],
  assignee: Change<string | null>[] = [[status[0]?.[0] ?? 0, null]],
  blocked: Change<string[]>[] = [[status[0]?.[0] ?? 0, []]]
): Life => ({
  key,
  project: "TEST",
  title: `Life of ${key}`,
  labels: ["type:task"],
  filedAt: status[0]?.[0] ?? 0,
  statusAt: status.map(([time]) => time),
  statusTo: status.map(([, value]) => value),
  assigneeAt: assignee.map(([time]) => time),
  assigneeTo: assignee.map(([, value]) => value),
  blockedAt: blocked.map(([time]) => time),
  blockedBy: blocked.map(([, value]) => value),
});

async function modelWith(
  snapshots: { at: number; observedAt: number }[],
  lives: Life[],
  keys: string[]
) {
  const model = openModel(":memory:", [...checkinMigrations, ...workMigrations]);
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql === workCommentsSql) return;
    const rows =
      sql === workSnapshotsSql
        ? snapshots.filter(
            (row) => row.at <= Number(params.to) && row.observedAt <= Number(params.observedAt)
          )
        : sql === workLivesSql
          ? lives
          : sql === workLivesKeyedSql
            ? lives.filter(({ key }) => !(params.snapshotKeys as string[]).includes(key))
            : null;
    if (rows === null) throw new Error("Unrecognized work source query.");
    for (const row of rows) yield decode(row);
  };
  const cut = { from, to, observedAt, previous: null };
  try {
    for (const step of workRefresh(store)) {
      const result = await step.prepare(cut, AbortSignal.timeout(1_000), {
        db: model.db,
        generation: { experimentHosts: () => [], hasExperimentMembers: () => false },
        last: null,
        budgetEndsAt: Date.now() + 1_000,
      });
      const write = typeof result === "function" ? result : result.write;
      model.db.transaction(() => write(model.db, "sample"))();
    }
    for (const key of keys) {
      model.db.run("INSERT INTO issues VALUES (?, 'TEST', ?, 'todo')", [key, `Title for ${key}`]);
      if (key !== "TEST-1") model.db.run("INSERT INTO issue_ancestors VALUES ('TEST-1', ?)", [key]);
      model.db.run("INSERT INTO issue_tree_nodes VALUES (?, 'TEST', ?, 'todo', ?, 1)", [
        key,
        `Title for ${key}`,
        key === "TEST-1" ? null : "TEST-1",
      ]);
    }
    model.db.run(
      `UPDATE generation SET id = 'sample', start_at = ?, end_at = ?,
      observed_at = ?, published_at = ?`,
      [from, to, observedAt, observedAt]
    );
    // The receipt the read model's refresh writes when it holds every issue's snapshot.
    model.db.run(
      `INSERT INTO coverage (source, host, through, state, detail, complete_through)
        VALUES ('issue snapshots', NULL, ?1, 'complete', NULL, ?1)`,
      [to]
    );
    model.db.run(
      "INSERT OR REPLACE INTO surface_preparations VALUES ('overview', 'sample', ?, NULL, NULL, NULL)",
      [observedAt]
    );
    return Object.assign(model, { [Symbol.dispose]: () => model.close() });
  } catch (error) {
    model.close();
    throw error;
  }
}

const root = snapshot("TEST-1", 1, at("12:00:00"), "todo");
const prerequisite = life("TEST-3", [[at("14:00:00"), "todo"]]);
const quiet = life(
  "TEST-2",
  [
    [at("16:00:00"), "triage"],
    [at("16:30:00"), "todo"],
    [at("19:30:00"), "done"],
  ],
  [
    [at("16:00:00"), null],
    [at("17:00:00"), "first@example.com"],
    [at("19:00:00"), "second@example.com"],
  ],
  [
    [at("16:00:00"), []],
    [at("17:30:00"), ["TEST-3"]],
    [at("18:30:00"), []],
  ]
);

test("an issue with only a life holds the prerequisites of its blocked history at the cut", async () => {
  using model = await modelWith([root], [quiet, prerequisite], ["TEST-1", "TEST-2", "TEST-3"]);
  expect(
    Object.fromEntries(openPrerequisites(model.db, ["TEST-2"], at("18:00:00"), observedAt))
  ).toEqual({
    "TEST-2": {
      issueKey: "TEST-2",
      blocker: "TEST-3",
      open: 1,
      linkedAt: at("17:30:00"),
      linkObservedAt: at("17:30:00"),
    },
  });
  // The control: the life drops the link at 18:30, so a later cut holds no prerequisite.
  expect(openPrerequisites(model.db, ["TEST-2"], to, observedAt).size).toBe(0);
});

test("a life's rows have the source life, a receipt time equal to their event time and no ancestors", async () => {
  using model = await modelWith([root], [quiet], ["TEST-1", "TEST-2"]);
  expect<unknown[][]>(
    model.db
      .query(
        `SELECT at, source, observed_at, status, owner, created, ancestors, kind
        FROM overview_work_snapshot WHERE issue_key = 'TEST-2' ORDER BY at`
      )
      .values()
  ).toEqual([
    [at("16:00:00"), "life", at("16:00:00"), "triage", null, 1, "[]", "type:task"],
    [at("16:30:00"), "life", at("16:30:00"), "todo", null, 0, "[]", "type:task"],
    [at("17:00:00"), "life", at("17:00:00"), "todo", "first@example.com", 0, "[]", "type:task"],
    [at("17:30:00"), "life", at("17:30:00"), "todo", "first@example.com", 0, "[]", "type:task"],
    [at("18:30:00"), "life", at("18:30:00"), "todo", "first@example.com", 0, "[]", "type:task"],
    [at("19:00:00"), "life", at("19:00:00"), "todo", "second@example.com", 0, "[]", "type:task"],
    [at("19:30:00"), "life", at("19:30:00"), "done", "second@example.com", 0, "[]", "type:task"],
  ]);
  expect(
    model.db.query("SELECT source FROM overview_work_snapshot WHERE issue_key = 'TEST-1'").values()
  ).toEqual([["dispatch"]]);
});

test("an issue with stream records keeps only those and ignores its life", async () => {
  const contrary = life(
    "TEST-1",
    [
      [at("11:00:00"), "todo"],
      [at("13:00:00"), "done"],
    ],
    [[at("11:00:00"), "other@example.com"]],
    [[at("11:00:00"), ["TEST-3"]]]
  );
  using model = await modelWith([root], [contrary, prerequisite], ["TEST-1", "TEST-3"]);
  expect<unknown[][]>(
    model.db
      .query(
        `SELECT at, source, status, owner FROM overview_work_snapshot
        WHERE issue_key = 'TEST-1' ORDER BY at`
      )
      .values()
  ).toEqual([[at("12:00:00"), "dispatch", "todo", owner]]);
  expect(openPrerequisites(model.db, ["TEST-1"], to, observedAt).size).toBe(0);
});
