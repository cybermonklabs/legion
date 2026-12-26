import type { Migration, RefreshStep } from "../../../model";
import type { StoreReader } from "../../../sources/store";
import {
  decodeEstimateComment,
  decodeLife,
  decodeSnapshot,
  type Life,
  workCommentsSql,
  workLivesSql,
  workSnapshotsSql,
} from "./source";

export const workMigrations: readonly Migration[] = [
  {
    id: "overview.work.001",
    sql: `
    CREATE TABLE overview_work_key (
      issue_key TEXT PRIMARY KEY, project TEXT NOT NULL
    ) STRICT;
    CREATE INDEX overview_work_project ON overview_work_key (project, issue_key);
    CREATE TABLE overview_work_ancestor (
      ancestor TEXT NOT NULL, issue_key TEXT NOT NULL, PRIMARY KEY (ancestor, issue_key)
    ) STRICT;
    CREATE TABLE overview_work_snapshot (
      issue_key TEXT NOT NULL, at INTEGER NOT NULL, event_id INTEGER NOT NULL, observed_at INTEGER NOT NULL,
      title TEXT, status TEXT, owner TEXT, state TEXT NOT NULL, created INTEGER NOT NULL, ancestors TEXT NOT NULL,
      kind TEXT, PRIMARY KEY (issue_key, at, event_id, observed_at)
    ) STRICT;
    CREATE INDEX overview_work_created ON overview_work_snapshot (issue_key, at, observed_at) WHERE created = 1;
    CREATE TABLE overview_work_edge (
      issue_key TEXT NOT NULL, at INTEGER NOT NULL, event_id INTEGER NOT NULL, observed_at INTEGER NOT NULL,
      blocker TEXT NOT NULL, PRIMARY KEY (issue_key, at, event_id, observed_at, blocker)
    ) STRICT;
    CREATE TABLE overview_work_comment (
      issue_key TEXT NOT NULL, id TEXT NOT NULL, at INTEGER NOT NULL, event_id INTEGER NOT NULL,
      observed_at INTEGER NOT NULL, author TEXT, estimate TEXT,
      PRIMARY KEY (issue_key, id, at, event_id, observed_at)
    ) STRICT;
  `,
  },
  {
    id: "overview.work.002",
    sql: `
    ALTER TABLE overview_work_snapshot
      ADD COLUMN source TEXT NOT NULL DEFAULT 'dispatch' CHECK (source IN ('dispatch', 'life'));
  `,
  },
  {
    id: "overview.work.003",
    sql: `
    ALTER TABLE overview_work_snapshot ADD COLUMN priority INTEGER;
    ALTER TABLE overview_work_snapshot ADD COLUMN resolved_priority INTEGER;
    ALTER TABLE overview_work_snapshot ADD COLUMN claimed INTEGER CHECK (claimed IN (0, 1));
  `,
  },
];

const estimate =
  /^(?:ETA|Owner estimate): (\d{4}-\d{2}-\d{2})(?:T\d{2}:\d{2}:\d{2}(?:\.\d{1,3})?Z)?$/;
const openStatuses = new Set([
  "triage",
  "icebox",
  "backlog",
  "todo",
  "in_progress",
  "testing",
  "needs_review",
  "retro",
]);

function stateOf(status: string | null, closed: boolean) {
  if (status === "done") return "done";
  if (closed) return "closedOther";
  return status !== null && openStatuses.has(status) ? "open" : "unknown";
}

function inForce<T>(times: readonly number[], values: readonly T[]) {
  let last = -1;
  return (at: number) => {
    while ((times[last + 1] ?? Number.POSITIVE_INFINITY) <= at) last++;
    return values[last];
  };
}

function lifeSnapshots(life: Life) {
  const status = inForce(life.statusAt, life.statusTo);
  const owner = inForce(life.assigneeAt, life.assigneeTo);
  const blockers = inForce(life.blockedAt, life.blockedBy);
  const times = new Set([...life.statusAt, ...life.assigneeAt, ...life.blockedAt]);
  return [...times]
    .sort((a, b) => a - b)
    .map((at) => ({
      at,
      status: status(at) ?? null,
      owner: owner(at) ?? null,
      blockers: blockers(at) ?? [],
    }));
}

/**
 * Saves each Dispatch issue snapshot and its prerequisite links, and each owner estimate comment.
 * Dispatch has no estimate field, so an estimate is only an explicit dated statement such as
 * `ETA: 2026-12-28`, never a due date or a reading of prose.
 * A Dispatch snapshot also keeps the issue's own priority, the priority Dispatch resolved for it
 * and whether anyone held a claim on it at that record.
 * An issue with no snapshot gets one from its issue life at each time its status, assignee or
 * prerequisite set changed, with the title and labels of the life, no ancestors, the source
 * `life`, event id 0, since a life has no events, and a receipt time equal to its event time, since
 * a life has no receipt time. A life carries no priority and no claim, so a life snapshot leaves
 * all three null, and an issue known only from its life has no known priority.
 * Each Dispatch snapshot has the source `dispatch`.
 */
export function workRefresh(store: StoreReader): readonly RefreshStep[] {
  return [
    {
      surface: "overview",
      async prepare(cut, signal) {
        const observedAt = cut.observedAt ?? cut.to;
        const params = { to: cut.to, observedAt };
        const [snapshots, comments, lives] = await Promise.all([
          Array.fromAsync(store(workSnapshotsSql, params, decodeSnapshot, signal)),
          Array.fromAsync(store(workCommentsSql, params, decodeEstimateComment, signal)),
          Array.fromAsync(store(workLivesSql, params, decodeLife, signal)),
        ]);
        return (db) => {
          db.exec(`
          DELETE FROM overview_work_key;
          DELETE FROM overview_work_ancestor;
          DELETE FROM overview_work_snapshot;
          DELETE FROM overview_work_edge;
          DELETE FROM overview_work_comment;
        `);
          const key = db.query("INSERT OR IGNORE INTO overview_work_key VALUES (?, ?)");
          const snapshot = db.query(
            "INSERT OR IGNORE INTO overview_work_snapshot VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
          );
          const edge = db.query("INSERT OR IGNORE INTO overview_work_edge VALUES (?, ?, ?, ?, ?)");
          const comment = db.query(
            "INSERT OR IGNORE INTO overview_work_comment VALUES (?, ?, ?, ?, ?, ?, ?)"
          );
          for (const row of snapshots) {
            key.run(row.key, row.project);
            snapshot.run(
              row.key,
              row.at,
              row.event,
              row.observedAt,
              row.title,
              row.status,
              row.owner,
              stateOf(row.status, row.type === "issue.closed"),
              Number(row.type === "issue.created"),
              JSON.stringify(row.ancestors),
              row.labels.find((label) => label.startsWith("type:")) ?? null,
              "dispatch",
              row.priority,
              row.resolvedPriority,
              Number(row.claimed)
            );
            for (const blocker of row.blockers)
              edge.run(row.key, row.at, row.event, row.observedAt, blocker);
          }
          const recorded = new Set(snapshots.map((row) => row.key));
          for (const life of lives) {
            if (recorded.has(life.key)) continue;
            key.run(life.key, life.project);
            const kind = life.labels.find((label) => label.startsWith("type:")) ?? null;
            for (const row of lifeSnapshots(life)) {
              snapshot.run(
                life.key,
                row.at,
                0,
                row.at,
                life.title,
                row.status,
                row.owner,
                stateOf(row.status, false),
                Number(row.at === life.filedAt),
                "[]",
                kind,
                "life",
                null,
                null,
                null
              );
              for (const blocker of row.blockers) edge.run(life.key, row.at, 0, row.at, blocker);
            }
          }
          for (const row of comments) {
            const match = row.body?.match(estimate);
            const date = match?.[1];
            const time =
              row.body === null ? NaN : Date.parse(row.body.slice(row.body.indexOf(": ") + 2));
            const text =
              date && Number.isFinite(time) && new Date(time).toISOString().startsWith(`${date}T`)
                ? row.body
                : null;
            comment.run(row.key, row.id, row.at, row.event, row.observedAt, row.author, text);
          }
          return undefined;
        };
      },
    },
  ];
}
