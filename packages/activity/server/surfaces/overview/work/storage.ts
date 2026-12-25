import type { Migration, RefreshStep } from "../../../model";
import type { StoreReader } from "../../../sources/store";
import { decodeEstimateComment, decodeSnapshot, workCommentsSql, workSnapshotsSql } from "./source";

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

/**
 * Saves each Dispatch issue snapshot and its prerequisite links, and each owner estimate comment.
 * Dispatch has no estimate field, so an estimate is only an explicit dated statement such as
 * `ETA: 2026-12-28`, never a due date or a reading of prose.
 */
export function workRefresh(store: StoreReader): readonly RefreshStep[] {
  return [
    {
      surface: "overview",
      async prepare(cut, signal) {
        const observedAt = cut.observedAt ?? cut.to;
        const params = { to: cut.to, observedAt };
        const [snapshots, comments] = await Promise.all([
          Array.fromAsync(store(workSnapshotsSql, params, decodeSnapshot, signal)),
          Array.fromAsync(store(workCommentsSql, params, decodeEstimateComment, signal)),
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
            "INSERT OR IGNORE INTO overview_work_snapshot VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
          );
          const edge = db.query("INSERT OR IGNORE INTO overview_work_edge VALUES (?, ?, ?, ?, ?)");
          const comment = db.query(
            "INSERT OR IGNORE INTO overview_work_comment VALUES (?, ?, ?, ?, ?, ?, ?)"
          );
          for (const row of snapshots) {
            const state =
              row.status === "done"
                ? "done"
                : row.type === "issue.closed"
                  ? "closedOther"
                  : row.status !== null && openStatuses.has(row.status)
                    ? "open"
                    : "unknown";
            key.run(row.key, row.project);
            snapshot.run(
              row.key,
              row.at,
              row.event,
              row.observedAt,
              row.title,
              row.status,
              row.owner,
              state,
              Number(row.type === "issue.created"),
              JSON.stringify(row.ancestors),
              row.labels.find((label) => label.startsWith("type:")) ?? null
            );
            for (const blocker of row.blockers)
              edge.run(row.key, row.at, row.event, row.observedAt, blocker);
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
