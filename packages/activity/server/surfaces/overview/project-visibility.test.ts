import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { openModel, type RefreshStep } from "../../model";
import type { StoreReader } from "../../sources/store";
import {
  checkinHistorySql,
  checkinMigrations,
  checkinRefresh,
  checkinWindowSql,
} from "./checkin/storage";
import {
  workCommentChangesSql,
  workCommentsSql,
  workLivesKeyedSql,
  workLivesSql,
  workSnapshotChangesSql,
  workSnapshotsSql,
} from "./work/source";
import { workMigrations, workRefresh } from "./work/storage";

const at = (time: string) => Date.parse(`2026-12-23T${time}Z`);
const projectOf = (key: string) => key.slice(0, key.lastIndexOf("-"));

type Event = {
  key: string;
  event: number;
  at: number;
  kind: "issue.created" | "comment.created";
  text: string;
};
const events: readonly Event[] = [
  { key: "PRIV-1", event: 101, at: at("10:00:00"), kind: "issue.created", text: "Private plan" },
  {
    key: "PRIV-1",
    event: 102,
    at: at("10:10:00"),
    kind: "comment.created",
    text: "ETA: 2026-12-30",
  },
  {
    key: "LATE-1",
    event: 201,
    at: at("10:30:00"),
    kind: "issue.created",
    text: "Made public later",
  },
  {
    key: "LATE-1",
    event: 202,
    at: at("10:40:00"),
    kind: "comment.created",
    text: "ETA: 2026-12-31",
  },
  { key: "OPEN-1", event: 301, at: at("11:00:00"), kind: "issue.created", text: "Always public" },
];
const first = { to: at("12:00:00"), observedAt: at("12:00:00") };
const second = { to: at("12:15:00"), observedAt: at("12:15:00") };

/**
 * A store whose Dispatch views show the events of `shown` projects only, as the store's `_public`
 * views do, answering each statement the Overview work and check-in steps read; a read with a
 * lower bound takes the events written since it (or, for work, issued after `previousTo`).
 */
function store(shown: { projects: ReadonlySet<string> }, reads: string[]): StoreReader {
  return async function* <T>(
    sql: string,
    params: Readonly<Record<string, unknown>>,
    decode: (raw: unknown) => T
  ) {
    const n = (name: string) => Number(params[name] ?? 0);
    const visible = events.filter(
      (e) =>
        shown.projects.has(projectOf(e.key)) &&
        (params.to === undefined || e.at <= n("to")) &&
        e.at < n("observedAt")
    );
    const workChanged = (e: Event) => e.at >= n("lower") || e.at > n("previousTo");
    const snapshot = (e: Event) => ({
      key: e.key,
      project: projectOf(e.key),
      event: String(e.event),
      at: e.at,
      observedAt: e.at,
      type: e.kind,
      title: e.text,
      status: "todo",
      owner: "owner@example.test",
      priority: null,
      resolvedPriority: null,
      claimed: false,
      ancestors: [],
      blockers: [],
      labels: [],
    });
    const comment = (e: Event) => ({
      key: e.key,
      event: String(e.event),
      at: e.at,
      observedAt: e.at,
      id: `00000000-0000-4000-8000-000000000${e.event}`,
      author: "owner@example.test",
      body: e.text,
    });
    const receipt = (e: Event) => ({
      id: String(e.event),
      issueKey: e.key,
      kind: e.kind,
      at: e.at,
      observedAt: e.at,
      actor: "owner@example.test",
      actorKind: "user",
      object: "",
      text: e.text,
      version: 0,
      state: "",
      repo: "",
      number: 0,
      credit: "",
      commit: "",
      nativeAt: "",
      askId: "",
    });
    const snapshots = visible.filter((e) => e.kind === "issue.created");
    const comments = visible.filter((e) => e.kind === "comment.created");
    const received = visible.filter((e) => e.at >= n("lower"));
    let rows: unknown[];
    if (sql === workSnapshotsSql) rows = snapshots.map(snapshot);
    else if (sql === workSnapshotChangesSql) rows = snapshots.filter(workChanged).map(snapshot);
    else if (sql === workCommentsSql) rows = comments.map(comment);
    else if (sql === workCommentChangesSql) rows = comments.filter(workChanged).map(comment);
    else if (sql === workLivesSql || sql === workLivesKeyedSql) rows = [];
    else if (sql === checkinHistorySql)
      rows = received.filter((e) => e.kind === "issue.created").map(receipt);
    else if (sql === checkinWindowSql)
      rows = received
        .filter(
          (e) => e.kind === "comment.created" && e.at >= n("sliceFrom") && e.at < n("sliceTo")
        )
        .map(receipt);
    else throw new Error("The fixture store has no answer for this statement.");
    reads.push(
      sql === workSnapshotChangesSql || sql === workCommentChangesSql
        ? "work changes"
        : sql === workSnapshotsSql || sql === workCommentsSql
          ? "work whole"
          : sql === checkinHistorySql
            ? `check-in history from ${n("lower") === 0 ? "the start" : "the last read"}`
            : "other"
    );
    for (const row of rows) yield decode(row);
  } as StoreReader;
}

async function refresh(
  db: Database,
  steps: readonly RefreshStep[],
  cut: { to: number; observedAt: number },
  last: number | null,
  projects: ReadonlySet<string>
) {
  const readCut = { from: cut.to - 86_400_000, ...cut, previous: last };
  const preparation =
    last === null
      ? null
      : { generation: "kept", observedAt: last, completeFrom: null, failedAt: null, reason: null };
  for (const step of steps) {
    const result = await step.prepare(readCut, AbortSignal.timeout(5_000), {
      db,
      generation: {
        experimentHosts: () => [],
        hasExperimentMembers: () => false,
        visibleProjects: () => [...projects].sort(),
      },
      last: preparation,
      budgetEndsAt: Date.now() + 5_000,
    });
    const write = typeof result === "function" ? result : result.write;
    db.transaction(() => write(db, "generation"))();
  }
}

const rows = (db: Database) => ({
  snapshots: db
    .query<{ issue_key: string; title: string | null }, []>(
      "SELECT DISTINCT issue_key, title FROM overview_work_snapshot ORDER BY issue_key"
    )
    .all(),
  comments: db
    .query("SELECT DISTINCT issue_key, estimate FROM overview_work_comment ORDER BY issue_key")
    .all(),
  checkin: db
    .query<{ issue_key: string; kind: string; text: string }, []>(
      "SELECT issue_key, kind, text FROM checkin_dispatch ORDER BY seq"
    )
    .all(),
});

async function refreshTwice(before: readonly string[], after: readonly string[]) {
  const shown = { projects: new Set(before) };
  const reads: string[] = [];
  const steps = [...workRefresh(store(shown, reads)), ...checkinRefresh(store(shown, reads))];
  const kept = openModel(":memory:", [...checkinMigrations, ...workMigrations]);
  const whole = openModel(":memory:", [...checkinMigrations, ...workMigrations]);
  try {
    await refresh(kept.db, steps, first, null, shown.projects);
    shown.projects = new Set(after);
    reads.length = 0;
    await refresh(kept.db, steps, second, first.observedAt, shown.projects);
    const secondReads = [...reads];
    await refresh(whole.db, steps, second, null, shown.projects);
    return { incremental: rows(kept.db), full: rows(whole.db), reads: secondReads };
  } finally {
    kept.close();
    whole.close();
  }
}

test.each<{ change: string; before: string[]; after: string[]; keys: string[] }>([
  {
    change: "a project made private and another made public",
    before: ["OPEN", "PRIV"],
    after: ["LATE", "OPEN"],
    keys: ["LATE-1", "OPEN-1"],
  },
  {
    change: "a project made private, none made public",
    before: ["OPEN", "PRIV"],
    after: ["OPEN"],
    keys: ["OPEN-1"],
  },
  {
    change: "a project made public, none made private",
    before: ["OPEN"],
    after: ["LATE", "OPEN"],
    keys: ["LATE-1", "OPEN-1"],
  },
])(
  "Overview work and check-in, $change: the next refresh equals a full read at its cut",
  async ({ before, after, keys }) => {
    const { incremental, full, reads } = await refreshTwice(before, after);
    expect(incremental).toEqual(full);
    expect(incremental.snapshots.map(({ issue_key }) => issue_key)).toEqual(keys);
    expect([...new Set(incremental.checkin.map(({ issue_key }) => issue_key))].sort()).toEqual(
      keys
    );
    expect(reads).toContain("work whole");
    expect(reads).toContain("check-in history from the start");
  },
  30_000
);

test("Overview work and check-in read only what changed while the same projects stay visible", async () => {
  const { incremental, full, reads } = await refreshTwice(["OPEN", "PRIV"], ["OPEN", "PRIV"]);
  expect(incremental).toEqual(full);
  expect(incremental.snapshots.map(({ issue_key }) => issue_key)).toEqual(["OPEN-1", "PRIV-1"]);
  expect(reads).not.toContain("work whole");
  expect(reads).toContain("work changes");
  expect(reads).toContain("check-in history from the last read");
}, 30_000);
