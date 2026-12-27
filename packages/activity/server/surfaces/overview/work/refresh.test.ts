import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { openModel } from "../../../model";
import type { SurfacePreparation } from "../../../model/surface-steps";
import type { Params, StoreReader } from "../../../sources/store";
import type { ReadCut } from "../../../sources/types";
import { checkinMigrations } from "../checkin";
import { workMigrations, workRefresh } from "./index";
import {
  type Life,
  workCommentChangesSql,
  workCommentsSql,
  workLivesSql,
  workSnapshotChangesSql,
  workSnapshotsSql,
} from "./source";

const at = (time: string) => Date.parse(`2026-12-23T${time}Z`);
const minute = 60_000;

type Snapshot = {
  key: string;
  project: string;
  event: string;
  at: number;
  observedAt: number;
  type: string;
  title: string;
  status: string;
  owner: string;
  priority: number | null;
  resolvedPriority: number | null;
  claimed: boolean;
  ancestors: string[];
  blockers: string[];
  labels: string[];
};
type Comment = {
  key: string;
  event: string;
  at: number;
  observedAt: number;
  id: string;
  author: string | null;
  body: string | null;
};

const snapshot = (
  key: string,
  event: number,
  happened: number,
  status: string,
  written = happened
): Snapshot => ({
  key,
  project: key.slice(0, key.lastIndexOf("-")),
  event: String(event),
  at: happened,
  observedAt: written,
  type: event % 100 === 1 ? "issue.created" : "issue.updated",
  title: `Title of ${key}`,
  status,
  owner: "owner@example.test",
  priority: null,
  resolvedPriority: null,
  claimed: false,
  ancestors: [],
  blockers: status === "blocked" ? ["TEST-90"] : [],
  labels: [],
});
const life = (key: string, statuses: [number, string][]): Life => ({
  key,
  project: "TEST",
  title: `Life of ${key}`,
  labels: [],
  filedAt: statuses[0]?.[0] ?? 0,
  statusAt: statuses.map(([time]) => time),
  statusTo: statuses.map(([, status]) => status),
  assigneeAt: [statuses[0]?.[0] ?? 0],
  assigneeTo: [null],
  blockedAt: [statuses[0]?.[0] ?? 0],
  blockedBy: [[]],
});

/** What the store holds; a test changes it between two refreshes. */
type World = {
  snapshots: Snapshot[];
  lives?: Life[];
  /** The answer to the full comment read, and to the read of comment changes. */
  comments?: Comment[];
  commentChanges?: Comment[];
};
type Read = { sql: string; params: Params };

/**
 * The store's answers: the full reads as of the cut, and the change read of snapshots as the
 * snapshots written from `lower` or issued after `previousTo`.
 */
function storeOf(world: World, reads: Read[]): StoreReader {
  return async function* (sql, params, decode) {
    reads.push({ sql, params });
    const number = (name: string) => Number(params[name]);
    const visible = (row: Snapshot) =>
      row.at <= number("to") && row.observedAt <= number("observedAt");
    const rows =
      sql === workSnapshotsSql
        ? world.snapshots.filter(visible)
        : sql === workSnapshotChangesSql
          ? world.snapshots.filter(
              (row) =>
                visible(row) && (row.observedAt >= number("lower") || row.at > number("previousTo"))
            )
          : sql === workLivesSql
            ? (world.lives ?? [])
            : sql === workCommentsSql
              ? (world.comments ?? [])
              : sql === workCommentChangesSql
                ? (world.commentChanges ?? [])
                : null;
    if (rows === null) throw new Error("Unrecognized work source query.");
    for (const row of rows) yield decode(row);
  };
}

/** One refresh of the work step, kept as the writer keeps it, with its reads. */
async function refresh(
  db: Database,
  world: World,
  cut: { to: number; observedAt: number },
  last: number | null
) {
  const reads: Read[] = [];
  const readCut: ReadCut = { from: cut.to - 86_400_000, ...cut, previous: last };
  const preparation: SurfacePreparation | null =
    last === null
      ? null
      : { generation: "kept", observedAt: last, completeFrom: null, failedAt: null, reason: null };
  for (const step of workRefresh(storeOf(world, reads))) {
    const result = await step.prepare(readCut, AbortSignal.timeout(1_000), {
      db,
      last: preparation,
      budgetEndsAt: Date.now() + 1_000,
    });
    const write = typeof result === "function" ? result : result.write;
    db.transaction(() => write(db, "generation"))();
  }
  return reads;
}

const tables = {
  overview_work_key: "issue_key",
  overview_work_snapshot: "issue_key, at, event_id, observed_at",
  overview_work_edge: "issue_key, at, event_id, observed_at, blocker",
  overview_work_comment: "issue_key, id, at, event_id, observed_at",
};
const rowsOf = (db: Database) =>
  Object.fromEntries(
    Object.entries(tables).map(([table, order]) => [
      table,
      db.query(`SELECT * FROM ${table} ORDER BY ${order}`).all(),
    ])
  );
function model() {
  const opened = openModel(":memory:", [...checkinMigrations, ...workMigrations]);
  return { db: opened.db, close: () => opened.close() };
}

/** The work rows of a refresh with no kept preparation, at `cut`. */
async function fullRead(world: World, cut: { to: number; observedAt: number }) {
  const full = model();
  try {
    const reads = await refresh(full.db, world, cut, null);
    expect(reads.map(({ sql }) => sql)).toContain(workSnapshotsSql);
    return rowsOf(full.db);
  } finally {
    full.close();
  }
}

const first = { to: at("12:00:00"), observedAt: at("12:00:00") };
const second = { to: at("12:15:00"), observedAt: at("12:15:00") };
const named = (reads: Read[], sql: string) => reads.filter((read) => read.sql === sql);

test("a refresh after a kept one reads the snapshots the store wrote since it, or issued after its window end, and keeps the rest", async () => {
  const world: World = {
    snapshots: [
      snapshot("TEST-1", 101, at("10:00:00"), "todo"),
      snapshot("TEST-2", 201, at("11:00:00"), "todo"),
      snapshot("TEST-2", 202, at("11:30:00"), "blocked"),
    ],
  };
  const { db, close } = model();
  try {
    await refresh(db, world, first, null);
    world.snapshots.push(
      // Written after the kept read.
      snapshot("TEST-1", 102, at("12:05:00"), "in_progress"),
      snapshot("TEST-3", 301, at("12:07:00"), "todo"),
      // Issued before the kept read's window end, written after its read.
      snapshot("TEST-2", 203, at("11:58:00"), "todo", at("12:06:00")),
      // Issued after the kept read's window end, written before its read and its overlap.
      snapshot("TEST-4", 401, at("12:01:00"), "todo", at("11:55:00"))
    );
    const reads = await refresh(db, world, second, first.observedAt);
    expect(named(reads, workSnapshotsSql)).toEqual([]);
    expect(named(reads, workSnapshotChangesSql).map(({ params }) => params)).toEqual([
      {
        to: second.to,
        observedAt: second.observedAt,
        lower: first.observedAt - 2 * minute,
        previousTo: first.to,
      },
    ]);
    expect(rowsOf(db)).toEqual(await fullRead(world, second));
    expect(
      db
        .query("SELECT issue_key, event_id FROM overview_work_snapshot ORDER BY issue_key, at")
        .values()
    ).toEqual([
      ["TEST-1", 101],
      ["TEST-1", 102],
      ["TEST-2", 201],
      ["TEST-2", 202],
      ["TEST-2", 203],
      ["TEST-3", 301],
      ["TEST-4", 401],
    ]);
  } finally {
    close();
  }
});

test("a window end earlier than the kept read's reads the snapshots in full and drops the records after it", async () => {
  const world: World = {
    snapshots: [
      snapshot("TEST-1", 101, at("10:00:00"), "todo"),
      snapshot("TEST-1", 102, at("11:50:00"), "done"),
    ],
  };
  const { db, close } = model();
  try {
    await refresh(db, world, first, null);
    const earlier = { to: at("11:00:00"), observedAt: at("12:15:00") };
    const reads = await refresh(db, world, earlier, first.observedAt);
    expect(named(reads, workSnapshotChangesSql)).toEqual([]);
    expect(named(reads, workSnapshotsSql)).toHaveLength(1);
    expect(db.query("SELECT event_id FROM overview_work_snapshot").values()).toEqual([[101]]);
    expect(rowsOf(db)).toEqual(await fullRead(world, earlier));
  } finally {
    close();
  }
});

test("a kept preparation the work tables hold no read of is read in full", async () => {
  const world: World = { snapshots: [snapshot("TEST-1", 101, at("10:00:00"), "todo")] };
  const { db, close } = model();
  try {
    // The surface kept a write, the check-in's, but the work step never kept one.
    const reads = await refresh(db, world, second, first.observedAt);
    expect(named(reads, workSnapshotChangesSql)).toEqual([]);
    expect(named(reads, workSnapshotsSql)).toHaveLength(1);
    expect(rowsOf(db)).toEqual(await fullRead(world, second));
  } finally {
    close();
  }
});

test("each refresh replaces the issue lives, and an issue that gains its first snapshot keeps no row of its life", async () => {
  const world: World = {
    snapshots: [snapshot("TEST-1", 101, at("10:00:00"), "todo")],
    lives: [life("TEST-8", [[at("09:00:00"), "todo"]]), life("TEST-9", [[at("09:30:00"), "todo"]])],
  };
  const { db, close } = model();
  try {
    await refresh(db, world, first, null);
    // TEST-9 gains its first Dispatch record, so the lives read leaves it out; TEST-8's life moves.
    world.snapshots.push(snapshot("TEST-9", 901, at("12:04:00"), "in_progress"));
    world.lives = [
      life("TEST-8", [
        [at("09:00:00"), "todo"],
        [at("12:10:00"), "in_progress"],
      ]),
    ];
    await refresh(db, world, second, first.observedAt);
    expect(
      db
        .query(
          "SELECT issue_key, source, status FROM overview_work_snapshot ORDER BY issue_key, at"
        )
        .values()
    ).toEqual([
      ["TEST-1", "dispatch", "todo"],
      ["TEST-8", "life", "todo"],
      ["TEST-8", "life", "in_progress"],
      ["TEST-9", "dispatch", "in_progress"],
    ]);
    expect(rowsOf(db)).toEqual(await fullRead(world, second));
  } finally {
    close();
  }
});

test("the comment change read names the kept estimate comments, and adds its versions to the kept ones", async () => {
  const author = "11111111-1111-4111-8111-000000000001";
  const kept = "22222222-2222-4222-8222-000000000001";
  const version = (event: number, happened: number, body: string): Comment => ({
    key: "TEST-1",
    event: String(event),
    at: happened,
    observedAt: happened,
    id: kept,
    author,
    body,
  });
  const world: World = {
    snapshots: [snapshot("TEST-1", 101, at("10:00:00"), "todo")],
    comments: [version(102, at("11:00:00"), "ETA: 2026-12-28")],
  };
  const { db, close } = model();
  try {
    await refresh(db, world, first, null);
    world.commentChanges = [version(103, at("12:10:00"), "ETA: 2026-12-29")];
    const reads = await refresh(db, world, second, first.observedAt);
    expect(named(reads, workCommentsSql)).toEqual([]);
    expect(named(reads, workCommentChangesSql).map(({ params }) => params)).toEqual([
      {
        to: second.to,
        observedAt: second.observedAt,
        lower: first.observedAt - 2 * minute,
        previousTo: first.to,
        keptKeys: ["TEST-1"],
        keptIds: [kept],
      },
    ]);
    expect(
      db.query("SELECT event_id, estimate FROM overview_work_comment ORDER BY at").values()
    ).toEqual([
      [102, "ETA: 2026-12-28"],
      [103, "ETA: 2026-12-29"],
    ]);
  } finally {
    close();
  }
});
