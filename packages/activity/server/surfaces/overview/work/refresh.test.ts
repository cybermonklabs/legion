import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { openModel } from "../../../model";
import type { SurfacePreparation } from "../../../model/surface-steps";
import {
  formFieldLimitBytes,
  type Params,
  type StoreReader,
  storeVisibilityMarginMs,
} from "../../../sources/store";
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
  /** The comment change read that the store refuses, counted from 0 in this refresh. */
  refusedCommentChange?: number;
};
type Read = { sql: string; params: Params };

/**
 * The store's answers: the full reads as of the cut, and the change read of snapshots as the
 * snapshots written from `lower` or issued after `previousTo`. The lives read leaves out the issues
 * with a snapshot visible at the cut, or, in its keyed form, the issues it names.
 */
function storeOf(world: World, reads: Read[]): StoreReader {
  return async function* (sql, params, decode) {
    reads.push({ sql, params });
    if (
      sql === workCommentChangesSql &&
      reads.filter((read) => read.sql === sql).length - 1 === world.refusedCommentChange
    )
      throw new Error("The store refused the request.");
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
            ? (world.lives ?? []).filter(
                ({ key }) => !world.snapshots.some((row) => row.key === key && visible(row))
              )
            : sql === workLivesKeyedSql
              ? (world.lives ?? []).filter(
                  ({ key }) => !(params.snapshotKeys as string[]).includes(key)
                )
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
        lower: first.observedAt - storeVisibilityMarginMs,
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

// A refresh at the kept read's window end reads only changes; one at an earlier end reads in full
// and drops the kept records after that end. Fails on a writer that always reads in full, and on
// one that reads changes at the earlier end: it keeps snapshot 102, issued after that end.
test("a window end earlier than the kept read's reads the snapshots in full and drops the records after it", async () => {
  const world: World = {
    snapshots: [
      snapshot("TEST-1", 101, at("10:00:00"), "todo"),
      snapshot("TEST-1", 102, at("11:50:00"), "done"),
    ],
  };
  const sameEnd = { to: first.to, observedAt: at("12:15:00") };
  const earlier = { to: at("11:00:00"), observedAt: at("12:15:00") };
  for (const [cut, read, events] of [
    [sameEnd, workSnapshotChangesSql, [[101], [102]]],
    [earlier, workSnapshotsSql, [[101]]],
  ] as const) {
    const { db, close } = model();
    try {
      await refresh(db, world, first, null);
      const reads = await refresh(db, world, cut, first.observedAt);
      expect(
        reads.filter(({ sql }) => sql === workSnapshotsSql || sql === workSnapshotChangesSql)
      ).toEqual([expect.objectContaining({ sql: read })]);
      expect(db.query("SELECT event_id FROM overview_work_snapshot ORDER BY at").values()).toEqual(
        events.map((event) => [...event])
      );
      expect(rowsOf(db)).toEqual(await fullRead(world, cut));
    } finally {
      close();
    }
  }
});

// The work tables decide the change read only when they hold the read of the kept preparation.
// Fails on a writer that always reads in full (the first case reads changes), and on one that
// reads changes from a kept preparation whose work write is not held: from 12:45 less the margin it
// misses snapshot 102, written at 12:10.
test("a kept preparation the work tables hold no read of is read in full", async () => {
  const third = { to: at("12:45:00"), observedAt: at("12:45:00") };
  const fourth = { to: at("13:00:00"), observedAt: at("13:00:00") };
  const cases = [
    // The work tables hold the read of the kept preparation.
    { kept: [first], last: first.observedAt, cut: second, read: workSnapshotChangesSql },
    // The surface kept a write, the check-in's, but the work step never kept one.
    { kept: [], last: first.observedAt, cut: second, read: workSnapshotsSql },
    // The work tables hold the read at 12:00, and the kept preparation is a later one.
    { kept: [first], last: third.observedAt, cut: fourth, read: workSnapshotsSql },
  ];
  for (const { kept, last, cut, read } of cases) {
    const world: World = { snapshots: [snapshot("TEST-1", 101, at("10:00:00"), "todo")] };
    const { db, close } = model();
    try {
      for (const keptCut of kept) await refresh(db, world, keptCut, null);
      world.snapshots.push(snapshot("TEST-1", 102, at("11:30:00"), "done", at("12:10:00")));
      const reads = await refresh(db, world, cut, last);
      expect(
        reads.filter(({ sql }) => sql === workSnapshotsSql || sql === workSnapshotChangesSql)
      ).toEqual([expect.objectContaining({ sql: read })]);
      expect(rowsOf(db)).toEqual(await fullRead(world, cut));
    } finally {
      close();
    }
  }
});

// Each refresh reads every life and replaces the life rows. It leaves out the issues with a
// Dispatch snapshot, kept or read now, by one list of their keys, so the store scans no snapshot
// for it. Fails on a writer that reads the snapshots in full on each refresh, on one that keeps
// the life rows of the read before (TEST-9's), on one that scans the snapshots for the lives, and on
// one that names only the snapshots read now.
test("each refresh replaces the issue lives, leaving out by their keys the issues with a kept or read snapshot", async () => {
  const world: World = {
    snapshots: [
      snapshot("TEST-1", 101, at("10:00:00"), "todo"),
      snapshot("TEST-2", 201, at("11:00:00"), "todo"),
    ],
    lives: [
      life("TEST-1", [[at("09:00:00"), "todo"]]),
      life("TEST-8", [[at("09:00:00"), "todo"]]),
      life("TEST-9", [[at("09:30:00"), "todo"]]),
    ],
  };
  const livesRead = (reads: Read[]) =>
    reads.flatMap(({ sql, params }) =>
      sql === workLivesKeyedSql ? [params.snapshotKeys] : sql === workLivesSql ? ["scan"] : []
    );
  const { db, close } = model();
  try {
    expect(livesRead(await refresh(db, world, first, null))).toEqual([["TEST-1", "TEST-2"]]);
    // TEST-9 gains its first Dispatch record, so the lives read leaves it out; TEST-8's life moves.
    world.snapshots.push(snapshot("TEST-9", 901, at("12:04:00"), "in_progress"));
    world.lives = [
      life("TEST-1", [[at("09:00:00"), "todo"]]),
      life("TEST-8", [
        [at("09:00:00"), "todo"],
        [at("12:10:00"), "in_progress"],
      ]),
      life("TEST-9", [[at("09:30:00"), "todo"]]),
    ];
    const reads = await refresh(db, world, second, first.observedAt);
    expect(named(reads, workSnapshotsSql)).toEqual([]);
    expect(livesRead(reads)).toEqual([["TEST-1", "TEST-2", "TEST-9"]]);
    expect(
      db
        .query(
          "SELECT issue_key, source, status FROM overview_work_snapshot ORDER BY issue_key, at"
        )
        .values()
    ).toEqual([
      ["TEST-1", "dispatch", "todo"],
      ["TEST-2", "dispatch", "todo"],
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
        lower: first.observedAt - storeVisibilityMarginMs,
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
