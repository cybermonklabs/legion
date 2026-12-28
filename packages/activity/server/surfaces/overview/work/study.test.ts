import { expect, test } from "bun:test";
import { openModel } from "../../../model";
import type { StoreReader } from "../../../sources/store";
import { checkinMigrations } from "../checkin";
import { workMigrations, workRefresh } from "./index";
import { readStudy } from "./read";
import {
  type Life,
  workCommentsSql,
  workLivesKeyedSql,
  workLivesSql,
  workSnapshotsSql,
} from "./source";

const from = Date.parse("2026-12-23T15:00:00Z");
const to = Date.parse("2026-12-23T21:00:00Z");
const observedAt = to + 1000;
const at = (time: string) => Date.parse(`2026-12-23T${time}Z`);

const snapshot = (event: number, happened: number, status: string) => ({
  key: "TEST-1",
  project: "TEST",
  event: String(event),
  at: happened,
  observedAt: happened,
  type: event === 1 ? "issue.created" : "issue.updated",
  title: "Record of TEST-1",
  status,
  owner: "owner@example.com",
  priority: null,
  resolvedPriority: null,
  claimed: false,
  ancestors: [],
  blockers: [],
  labels: ["type:task"],
});
const life: Life = {
  key: "TEST-2",
  project: "TEST",
  title: "Life of TEST-2",
  labels: ["type:task"],
  filedAt: at("12:00:00"),
  statusAt: [at("12:00:00"), at("14:00:00")],
  statusTo: ["todo", "done"],
  assigneeAt: [at("12:00:00")],
  assigneeTo: [null],
  blockedAt: [at("12:00:00")],
  blockedBy: [[]],
};

test("the forecast study reads only Dispatch's own records: an issue known only from its life is not in it", async () => {
  const model = openModel(":memory:", [...checkinMigrations, ...workMigrations]);
  try {
    const snapshots = [snapshot(1, at("12:00:00"), "todo"), snapshot(2, at("14:00:00"), "done")];
    const store: StoreReader = async function* (sql, params, decode) {
      if (sql === workCommentsSql) return;
      const rows =
        sql === workSnapshotsSql
          ? snapshots
          : sql === workLivesSql
            ? [life]
            : sql === workLivesKeyedSql
              ? [life].filter(({ key }) => !(params.snapshotKeys as string[]).includes(key))
              : null;
      if (rows === null) throw new Error("Unrecognized work source query.");
      for (const row of rows) yield decode(row);
    };
    for (const step of workRefresh(store)) {
      const result = await step.prepare(
        { from, to, observedAt, previous: null },
        AbortSignal.timeout(1_000),
        {
          db: model.db,
          generation: { experimentHosts: () => [], hasExperimentMembers: () => false },
          last: null,
          budgetEndsAt: Date.now() + 1_000,
        }
      );
      const write = typeof result === "function" ? result : result.write;
      model.db.transaction(() => write(model.db, "sample"))();
    }
    const lifeRows = model.db
      .query<{ n: number }, []>(
        "SELECT count(*) AS n FROM overview_work_snapshot WHERE issue_key = 'TEST-2' AND state = 'done'"
      )
      .get();
    expect(lifeRows?.n).toBe(1);
    const study = readStudy(model.db, to, observedAt);
    expect(study.map(({ key, finishAt }) => [key, finishAt])).toEqual([["TEST-1", at("14:00:00")]]);
    expect(readStudy(model.db, to, observedAt, ["TEST-2"]).map(({ key }) => key)).toEqual([
      "TEST-1",
    ]);
  } finally {
    model.close();
  }
});
