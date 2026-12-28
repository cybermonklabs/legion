import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { openModel } from "../../../model";
import type { SurfacePreparation } from "../../../model/surface-steps";
import { formFieldLimitBytes, type Params, type StoreReader } from "../../../sources/store";
import type { ReadCut } from "../../../sources/types";
import { checkinMigrations } from "../checkin";
import { workMigrations, workRefresh } from "./index";
import {
  type Life,
  workCommentChangesSql,
  workCommentsSql,
  workLivesKeyedSql,
  workLivesSql,
  workSnapshotChangesSql,
  workSnapshotsSql,
} from "./source";

const at = (time: string) => Date.parse(`2026-12-23T${time}Z`);

type Snapshot = {
  key: string;
  project: string;
  event: string;
  at: number;
  observedAt: number;
  visibleAt?: number;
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
  visibleAt?: number;
  id: string;
  author: string | null;
  body: string | null;
};

const snapshot = (
  key: string,
  event: number,
  happened: number,
  status: string,
  written = happened,
  visibleAt = written
): Snapshot => ({
  key,
  project: key.slice(0, key.lastIndexOf("-")),
  event: String(event),
  at: happened,
  observedAt: written,
  visibleAt,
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
const eventIds = (snapshots: Snapshot[]) => snapshots.map(({ event }) => Number(event));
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
  /** The versions of the estimate comments. */
  comments?: Comment[];
  /** The comment change read that the store refuses, counted from 0 in this refresh. */
  refusedCommentChange?: number;
};
type Read = { sql: string; params: Params; snapshotEvents?: number[] };

/**
 * The store's answers: the full reads as of the cut, and the change reads as the rows of the full
 * reads written from `lower` or issued after `previousTo`. A read observed before a row's
 * `visibleAt`, its write by default, does not see it. The lives read leaves out the issues with a
 * snapshot visible at the cut, or, in its keyed form, the issues it names.
 */
function storeOf(world: World, reads: Read[]): StoreReader {
  return async function* (sql, params, decode) {
    const read: Read = { sql, params };
    reads.push(read);
    if (
      sql === workCommentChangesSql &&
      reads.filter((read) => read.sql === sql).length - 1 === world.refusedCommentChange
    )
      throw new Error("The store refused the request.");
    const number = (name: string) => Number(params[name]);
    const visible = (row: Snapshot | Comment) =>
      row.at <= number("to") &&
      row.observedAt <= number("observedAt") &&
      (row.visibleAt ?? row.observedAt) <= number("observedAt");
    const changed = (row: Snapshot | Comment) =>
      visible(row) && (row.observedAt >= number("lower") || row.at > number("previousTo"));
    const columns = ({ visibleAt: _, ...row }: Snapshot | Comment) => row;
    const snapshots =
      sql === workSnapshotsSql
        ? world.snapshots.filter(visible)
        : sql === workSnapshotChangesSql
          ? world.snapshots.filter(changed)
          : null;
    if (snapshots !== null) read.snapshotEvents = eventIds(snapshots);
    const rows =
      snapshots?.map(columns) ??
      (sql === workLivesSql
        ? (world.lives ?? []).filter(
            ({ key }) => !world.snapshots.some((row) => row.key === key && visible(row))
          )
        : sql === workLivesKeyedSql
          ? (world.lives ?? []).filter(
              ({ key }) => !(params.snapshotKeys as string[]).includes(key)
            )
          : sql === workCommentsSql
            ? (world.comments ?? []).filter(visible).map(columns)
            : sql === workCommentChangesSql
              ? (world.comments ?? []).filter(changed).map(columns)
              : null);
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
      generation: { experimentHosts: () => [], hasExperimentMembers: () => false },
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
const snapshotEventsRead = (reads: Read[]) =>
  reads.flatMap(({ snapshotEvents }) => (snapshotEvents === undefined ? [] : [snapshotEvents]));
const publishedSnapshotEvents = (db: Database) =>
  db
    .query<{ event_id: number }, []>("SELECT event_id FROM overview_work_snapshot ORDER BY at")
    .all()
    .map(({ event_id }) => event_id);

test("a refresh after a kept one reads the snapshots the store wrote since it, or issued after its window end, and keeps the rest", async () => {
  const shownLate = snapshot("TEST-5", 501, at("11:50:00"), "todo", at("11:50:00"), at("12:05:00"));
  const world: World = {
    snapshots: [
      snapshot("TEST-1", 101, at("10:00:00"), "todo"),
      snapshot("TEST-2", 201, at("11:00:00"), "todo"),
      snapshot("TEST-2", 202, at("11:30:00"), "blocked"),
      shownLate,
    ],
  };
  const { db, close } = model();
  try {
    await refresh(db, world, first, null);
    expect(publishedSnapshotEvents(db)).toEqual([101, 201, 202]);
    world.snapshots.push(
      // Written after the kept read.
      snapshot("TEST-1", 102, at("12:05:00"), "in_progress"),
      snapshot("TEST-3", 301, at("12:07:00"), "todo"),
      // Issued before the kept read's window end, written after its read.
      snapshot("TEST-2", 203, at("11:58:00"), "todo", at("12:06:00")),
      // Issued after the kept read's window end, written before its read and its overlap.
      snapshot("TEST-4", 401, at("12:01:00"), "todo", at("11:40:00"))
    );
    const reads = await refresh(db, world, second, first.observedAt);
    expect(named(reads, workSnapshotsSql)).toEqual([]);
    expect(
      named(reads, workSnapshotChangesSql).map(({ params: { lower: _, ...params } }) => params)
    ).toEqual([{ to: second.to, observedAt: second.observedAt, previousTo: first.to }]);
    expect(snapshotEventsRead(reads)).toEqual([[501, 102, 301, 203, 401]]);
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
      ["TEST-5", 501],
    ]);
  } finally {
    close();
  }
});

test("a fixed window end reads new snapshots, while an earlier end drops snapshots beyond it", async () => {
  const initial = snapshot("TEST-1", 101, at("10:00:00"), "todo");
  const later = snapshot("TEST-1", 102, at("11:30:00"), "done");
  const lateWrite = snapshot("TEST-2", 201, at("11:50:00"), "todo", at("12:05:00"));
  const world: World = { snapshots: [initial, later, lateWrite] };
  const sameEnd = { ...first, observedAt: second.observedAt };
  const earlier = { to: at("11:00:00"), observedAt: second.observedAt };
  for (const { cut, returned, published } of [
    { cut: sameEnd, returned: [lateWrite], published: world.snapshots },
    { cut: earlier, returned: [initial], published: [initial] },
  ]) {
    const { db, close } = model();
    try {
      await refresh(db, world, first, null);
      const reads = await refresh(db, world, cut, first.observedAt);
      expect(publishedSnapshotEvents(db)).toEqual(eventIds(published));
      expect(snapshotEventsRead(reads)).toEqual([eventIds(returned)]);
      expect(rowsOf(db)).toEqual(await fullRead(world, cut));
    } finally {
      close();
    }
  }
});

test("a missing or mismatched work checkpoint rereads snapshots missed by that preparation", async () => {
  const third = { to: at("12:45:00"), observedAt: at("12:45:00") };
  const fourth = { to: at("13:00:00"), observedAt: at("13:00:00") };
  const initial = snapshot("TEST-1", 101, at("10:00:00"), "todo");
  const lateWrite = snapshot("TEST-1", 102, at("11:30:00"), "done", at("12:10:00"));
  const world: World = { snapshots: [initial, lateWrite] };
  for (const { seed, last, cut, returned } of [
    { seed: true, last: first.observedAt, cut: second, returned: [lateWrite] },
    { seed: false, last: first.observedAt, cut: second, returned: world.snapshots },
    { seed: true, last: third.observedAt, cut: fourth, returned: world.snapshots },
  ]) {
    const { db, close } = model();
    try {
      if (seed) await refresh(db, world, first, null);
      const reads = await refresh(db, world, cut, last);
      expect(publishedSnapshotEvents(db)).toEqual(eventIds(world.snapshots));
      expect(snapshotEventsRead(reads)).toEqual([eventIds(returned)]);
      expect(rowsOf(db)).toEqual(await fullRead(world, cut));
    } finally {
      close();
    }
  }
});

test("the issue-life read excludes kept and newly read snapshot keys and replaces obsolete life rows", async () => {
  const kept = snapshot("TEST-1", 101, at("10:00:00"), "todo");
  const gained = snapshot("TEST-9", 901, at("12:04:00"), "in_progress");
  const keptLife = life(kept.key, [[at("09:00:00"), "todo"]]);
  const replacedLife = life(gained.key, [[at("09:30:00"), "todo"]]);
  const changingKey = "TEST-8";
  const history: [number, string][] = [
    [at("09:00:00"), "todo"],
    [at("12:10:00"), "in_progress"],
  ];
  const world: World = {
    snapshots: [kept],
    lives: [keptLife, life(changingKey, history.slice(0, 1)), replacedLife],
  };
  const livesRead = (reads: Read[]) =>
    reads.flatMap(({ sql, params }) =>
      sql === workLivesKeyedSql ? [params.snapshotKeys] : sql === workLivesSql ? ["scan"] : []
    );
  const { db, close } = model();
  try {
    await refresh(db, world, first, null);
    expect(
      db.query("SELECT source FROM overview_work_snapshot WHERE issue_key = ?").values(gained.key)
    ).toEqual([["life"]]);
    world.snapshots.push(gained);
    world.lives = [keptLife, life(changingKey, history), replacedLife];
    const reads = await refresh(db, world, second, first.observedAt);
    expect(livesRead(reads)).toEqual([[kept.key, gained.key]]);
    expect(snapshotEventsRead(reads)).toEqual([eventIds([gained])]);
    expect(
      db
        .query(
          "SELECT issue_key, source, status FROM overview_work_snapshot ORDER BY issue_key, at"
        )
        .values()
    ).toEqual([
      [kept.key, "dispatch", kept.status],
      ...history.map(([, status]) => [changingKey, "life", status]),
      [gained.key, "dispatch", gained.status],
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
  const comments = [
    version(102, at("11:00:00"), "ETA: 2026-12-28"),
    { ...version(104, at("11:50:00"), "ETA: 2026-12-30"), visibleAt: at("12:05:00") },
  ];
  const world: World = {
    snapshots: [snapshot("TEST-1", 101, at("10:00:00"), "todo")],
    comments,
  };
  const { db, close } = model();
  try {
    await refresh(db, world, first, null);
    expect(db.query("SELECT event_id FROM overview_work_comment").values()).toEqual([[102]]);
    comments.push(version(103, at("12:10:00"), "ETA: 2026-12-29"));
    const reads = await refresh(db, world, second, first.observedAt);
    expect(named(reads, workCommentsSql)).toEqual([]);
    expect(
      named(reads, workCommentChangesSql).map(({ params: { lower: _, ...params } }) => params)
    ).toEqual([
      {
        to: second.to,
        observedAt: second.observedAt,
        previousTo: first.to,
        keptKeys: ["TEST-1"],
        keptIds: [kept],
      },
    ]);
    expect(
      db.query("SELECT event_id, estimate FROM overview_work_comment ORDER BY at").values()
    ).toEqual([
      [102, "ETA: 2026-12-28"],
      [104, "ETA: 2026-12-30"],
      [103, "ETA: 2026-12-29"],
    ]);
  } finally {
    close();
  }
});

// The store refuses a request whose form field passes its limit, so the comment change read names
// the kept estimate comments in parts that each fit, and the refresh keeps nothing until every part
// answered. Fails if the read sends every kept comment in one request, or keeps the parts that
// answered before one the store refused.
test("the comment change read names the kept estimate comments in parts under the store's form-field limit, and keeps nothing when one fails", async () => {
  const author = "11111111-1111-4111-8111-000000000001";
  const ids = Array.from(
    { length: 5_000 },
    (_, index) => `22222222-2222-4222-8222-${String(index).padStart(12, "0")}`
  );
  const world: World = {
    snapshots: [snapshot("TEST-1", 101, at("10:00:00"), "todo")],
    comments: ids.map((id, index) => ({
      key: "TEST-1",
      event: String(1_000 + index),
      at: at("11:00:00"),
      observedAt: at("11:00:00"),
      id,
      author,
      body: "ETA: 2026-12-28",
    })),
  };
  const { db, close } = model();
  try {
    await refresh(db, world, first, null);
    const kept = rowsOf(db);
    world.refusedCommentChange = 1;
    const refused = await refresh(db, world, second, first.observedAt).then(
      () => null,
      (error: Error) => error
    );
    expect(refused?.message).toBe("The store refused the request.");
    expect(rowsOf(db)).toEqual(kept);
    world.refusedCommentChange = undefined;
    const reads = named(await refresh(db, world, second, first.observedAt), workCommentChangesSql);
    expect(reads.length).toBeGreaterThan(1);
    const field = (value: unknown) =>
      `[${(value as string[]).map((item) => `'${item}'`).join(",")}]`;
    for (const { params } of reads)
      for (const name of ["keptKeys", "keptIds"])
        expect(Buffer.byteLength(field(params[name]))).toBeLessThanOrEqual(formFieldLimitBytes);
    expect(reads.flatMap(({ params }) => params.keptIds as string[])).toEqual(ids);
    expect(rowsOf(db)).toEqual(kept);
  } finally {
    close();
  }
});

// A list of snapshot keys longer than the store's form-field limit would be refused, so that
// refresh leaves the issues out by a scan of the snapshots instead. Fails on a writer that sends
// the long list, and on one that always scans: the short list is sent.
test("an issue-life read whose snapshot keys pass the form-field limit scans the snapshots instead", async () => {
  const many = Array.from({ length: 12_000 }, (_, index) =>
    snapshot(`TEST-${100_000 + index}`, 101, at("10:00:00"), "todo")
  );
  const lives = [
    life("TEST-99", [[at("09:00:00"), "todo"]]),
    life("TEST-100000", [[at("09:00:00"), "todo"]]),
  ];
  for (const [snapshots, read] of [
    [many.slice(0, 100), workLivesKeyedSql],
    [many, workLivesSql],
  ] as const) {
    const { db, close } = model();
    try {
      const reads = await refresh(db, { snapshots: [...snapshots], lives }, first, null);
      expect(
        reads
          .filter(({ sql }) => sql === workLivesSql || sql === workLivesKeyedSql)
          .map(({ sql }) => sql)
      ).toEqual([read]);
      expect(
        db
          .query("SELECT DISTINCT issue_key FROM overview_work_snapshot WHERE source = 'life'")
          .values()
      ).toEqual([["TEST-99"]]);
    } finally {
      close();
    }
  }
});
