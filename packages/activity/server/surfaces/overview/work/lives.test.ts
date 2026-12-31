import { expect, test } from "bun:test";
import { openModel, type ReadModel } from "../../../model";
import { type Bindings, withSelection } from "../../../selection";
import type { StoreReader } from "../../../sources/store";
import { checkinMigrations } from "../checkin/storage";
import { issuesAtCut, openPrerequisites } from "./read";
import {
  type Life,
  workCommentsSql,
  workLivesKeyedSql,
  workLivesSql,
  workSnapshotsSql,
} from "./source";
import { workMigrations, workRefresh } from "./storage";

const from = Date.parse("2026-12-23T15:00:00Z");
const to = Date.parse("2026-12-23T21:00:24.364Z");
const observedAt = to + 1000;
const at = (time: string) => Date.parse(`2026-12-23T${time}Z`);
const iso = (ms: number) => new Date(ms).toISOString();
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

type IssueAtCut = {
  key: string;
  title: string | null;
  status: string | null;
  owner: string | null;
  state: string;
};

function readAt(model: ReadModel, cut: number) {
  return withSelection(
    model,
    {
      scope: { kind: "roots" as const, roots: ["TEST-1"] },
      window: { from: iso(from), to: iso(cut) },
    },
    (read) =>
      model.db
        .query<IssueAtCut, [Bindings]>(
          `${issuesAtCut(read, true)}
          SELECT issue_key AS key, title, status, owner, state FROM work ORDER BY issue_key`
        )
        .all({ ...read.bindings, observedAt })
  );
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

test("an issue with only a life has the status, assignee and prerequisites of its histories at the cut", async () => {
  using model = await modelWith([root], [quiet, prerequisite], ["TEST-1", "TEST-2", "TEST-3"]);
  const cut = at("18:00:00");
  const before = readAt(model, cut);
  expect(before.map(({ key, state }) => [key, state])).toEqual([
    ["TEST-1", "open"],
    ["TEST-2", "open"],
    ["TEST-3", "open"],
  ]);
  expect(before.find((row) => row.key === "TEST-2")).toEqual({
    key: "TEST-2",
    title: "Life of TEST-2",
    status: "todo",
    owner: "first@example.com",
    state: "open",
  });
  expect(Object.fromEntries(openPrerequisites(model.db, ["TEST-2"], cut, observedAt))).toEqual({
    "TEST-2": {
      issueKey: "TEST-2",
      blocker: "TEST-3",
      open: 1,
      linkedAt: at("17:30:00"),
      linkObservedAt: at("17:30:00"),
    },
  });
  expect(readAt(model, to).map(({ key, state }) => [key, state])).toEqual([
    ["TEST-1", "open"],
    ["TEST-2", "done"],
    ["TEST-3", "open"],
  ]);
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
  const work = readAt(model, to);
  expect(work.map(({ key, state }) => [key, state])).toEqual([
    ["TEST-1", "open"],
    ["TEST-3", "open"],
  ]);
  expect(work[0]).toMatchObject({ title: "Record of TEST-1", status: "todo", owner });
  expect(openPrerequisites(model.db, ["TEST-1"], to, observedAt).size).toBe(0);
  expect(
    model.db
      .query("SELECT count(*) FROM overview_work_snapshot WHERE issue_key = 'TEST-1'")
      .values()
  ).toEqual([[1]]);
});

test("an issue with only a life is open at the cut, where without it the issue is unknown", async () => {
  const atCut = async (lives: Life[]) => {
    using model = await modelWith([root], lives, ["TEST-1", "TEST-3"]);
    return readAt(model, to).map(({ key, status, state }) => [key, status, state]);
  };
  expect(await atCut([])).toEqual([
    ["TEST-1", "todo", "open"],
    ["TEST-3", null, "unknown"],
  ]);
  expect(await atCut([prerequisite])).toEqual([
    ["TEST-1", "todo", "open"],
    ["TEST-3", "todo", "open"],
  ]);
});

test("an issue filed in its life after the cut is not yet created, while one first recorded by a later update stays unknown", async () => {
  const updatedLater = snapshot("TEST-4", 2, at("17:00:00"), "todo");
  using model = await modelWith([root, updatedLater], [quiet], ["TEST-1", "TEST-2", "TEST-4"]);
  const read = (cut: number) => readAt(model, cut).map(({ key, state }) => [key, state]);
  expect(read(at("15:30:00"))).toEqual([
    ["TEST-1", "open"],
    ["TEST-4", "unknown"],
  ]);
  expect(read(at("16:30:00"))).toEqual([
    ["TEST-1", "open"],
    ["TEST-2", "open"],
    ["TEST-4", "unknown"],
  ]);
});
