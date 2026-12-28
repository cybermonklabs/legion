import type { Migration, RefreshStep } from "../../../model";
import { partsWithinFieldLimit, type StoreReader, visibleSince } from "../../../sources/store";
import { keepsRecordedVisibility, recordVisibleProjects } from "../../../sources/visibility";
import {
  decodeEstimateComment,
  decodeLife,
  decodeSnapshot,
  type Life,
  workCommentChangesSql,
  workCommentsSql,
  workLivesKeyedSql,
  workLivesSql,
  workSnapshotChangesSql,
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
  // The cut of the read the work tables hold, so the next refresh reads only what changed since.
  {
    id: "overview.work.004",
    sql: `
    CREATE TABLE overview_work_publication (
      observed INTEGER NOT NULL, cut_to INTEGER NOT NULL
    ) STRICT;
  `,
  },
  {
    id: "overview.work.005",
    sql: "ALTER TABLE overview_work_publication ADD COLUMN visible TEXT;",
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
 *
 * After a read the work tables hold (`overview_work_publication`, written with the step's kept
 * preparation, `context.last`), a refresh reads only the snapshots and comment versions that read
 * does not hold (`workSnapshotChangesSql`, `workCommentChangesSql`, which names the kept estimate
 * comments in parts under the store's form-field limit) and adds them to the kept rows. It reads
 * everything again when it has no such read, when its window end is before that read's, or when
 * the projects whose Dispatch rows the store shows are not those it showed to that read
 * (`keepsRecordedVisibility`): a visibility change writes no row, so a read of what changed would
 * keep a hidden project's rows and miss the older rows of one shown since.
 * A life has no write time in the store, so each refresh reads every life and replaces the life
 * rows. The life read leaves out the issues with a Dispatch snapshot by their keys, the kept ones
 * and those read now (`workLivesKeyedSql`), so the store scans no snapshot for it; when that list
 * would pass the store's form-field limit, or is empty, it scans the snapshots instead
 * (`workLivesSql`).
 */
export function workRefresh(store: StoreReader): readonly RefreshStep[] {
  return [
    {
      surface: "overview",
      async prepare(cut, signal, { db, last, generation }) {
        const observedAt = cut.observedAt ?? cut.to;
        const params = { to: cut.to, observedAt };
        const visible = generation.visibleProjects?.() ?? null;
        const kept = db
          .query<{ observed: number; cut_to: number; visible: string | null }, []>(
            "SELECT observed, cut_to, visible FROM overview_work_publication"
          )
          .get();
        const changes =
          last?.observedAt != null &&
          kept?.observed === last.observedAt &&
          kept.cut_to <= cut.to &&
          keepsRecordedVisibility(kept.visible, visible)
            ? {
                ...params,
                lower: visibleSince(last.observedAt),
                previousTo: kept.cut_to,
              }
            : null;
        const estimates =
          changes === null
            ? []
            : db
                .query<{ key: string; id: string }, []>(
                  "SELECT DISTINCT issue_key AS key, id FROM overview_work_comment ORDER BY key, id"
                )
                .all();
        const snapshotRead = Array.fromAsync(
          changes === null
            ? store(workSnapshotsSql, params, decodeSnapshot, signal)
            : store(workSnapshotChangesSql, changes, decodeSnapshot, signal)
        );
        // The keys of the issues with a Dispatch snapshot at this cut: those kept and those read now.
        const keptSnapshotKeys =
          changes === null
            ? []
            : db
                .query<{ key: string }, []>(
                  "SELECT DISTINCT issue_key AS key FROM overview_work_snapshot WHERE source = 'dispatch'"
                )
                .all()
                .map(({ key }) => key);
        const readLives = async (read: readonly { key: string }[]) => {
          const snapshotKeys = [
            ...new Set([...keptSnapshotKeys, ...read.map(({ key }) => key)]),
          ].sort();
          const oneField =
            snapshotKeys.length > 0 &&
            Array.from(partsWithinFieldLimit(snapshotKeys, (key) => [key])).length === 1;
          return Array.fromAsync(
            oneField
              ? store(workLivesKeyedSql, { ...params, snapshotKeys }, decodeLife, signal)
              : store(workLivesSql, params, decodeLife, signal)
          );
        };
        const [snapshots, comments, lives] = await Promise.all([
          snapshotRead,
          (async () => {
            if (changes === null)
              return Array.fromAsync(store(workCommentsSql, params, decodeEstimateComment, signal));
            // The kept comments go in parts under the store's form-field limit, one read each. A
            // part's read also takes every version of a changed estimate comment that another part
            // names, which the kept rows already hold, so the parts together hold every row of the
            // read in one request. Nothing is kept until every part answered.
            const parts =
              estimates.length === 0
                ? [estimates]
                : Array.from(partsWithinFieldLimit(estimates, ({ key, id }) => [key, id]));
            const rows = [];
            for (const part of parts)
              rows.push(
                ...(await Array.fromAsync(
                  store(
                    workCommentChangesSql,
                    {
                      ...changes,
                      keptKeys: part.map(({ key }) => key),
                      keptIds: part.map(({ id }) => id),
                    },
                    decodeEstimateComment,
                    signal
                  )
                ))
              );
            return rows;
          })(),
          snapshotRead.then(readLives),
        ]);
        return (db) => {
          if (changes === null)
            db.exec(`
            DELETE FROM overview_work_key;
            DELETE FROM overview_work_ancestor;
            DELETE FROM overview_work_snapshot;
            DELETE FROM overview_work_edge;
            DELETE FROM overview_work_comment;
          `);
          else
            db.exec(`
            DELETE FROM overview_work_edge WHERE event_id = 0;
            DELETE FROM overview_work_snapshot WHERE source = 'life';
            DELETE FROM overview_work_key
              WHERE issue_key NOT IN (SELECT issue_key FROM overview_work_snapshot);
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
          const recorded = db.query<unknown, [string]>(
            "SELECT 1 FROM overview_work_snapshot WHERE issue_key = ? AND source = 'dispatch' LIMIT 1"
          );
          for (const life of lives) {
            if (recorded.get(life.key) !== null) continue;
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
          db.run("DELETE FROM overview_work_publication");
          db.run(
            "INSERT INTO overview_work_publication (observed, cut_to, visible) VALUES (?, ?, ?)",
            [observedAt, cut.to, recordVisibleProjects(visible)]
          );
          return undefined;
        };
      },
    },
  ];
}
