import type { Database } from "bun:sqlite";
import { z } from "zod";
import { type Migration, type RefreshStep, surfacePreparation } from "../../model";
import type { StoreReader } from "../../sources/store";
import { type Git, type MirrorSnapshot, refreshMirror } from "./mirror";

export const migrations: readonly Migration[] = [
  {
    id: "change_effect.001",
    sql: `
      CREATE TABLE IF NOT EXISTS change_effect_mirrors (
        repository TEXT PRIMARY KEY, branch TEXT, length INTEGER, bytes INTEGER,
        fetched_at INTEGER, failed_at INTEGER, error TEXT
      ) STRICT;
      CREATE TABLE IF NOT EXISTS change_effect_chain (
        repository TEXT NOT NULL, commit_sha TEXT NOT NULL, depth INTEGER NOT NULL,
        PRIMARY KEY (repository, commit_sha)
      ) STRICT;
      CREATE TABLE IF NOT EXISTS change_effect_heads (
        repository TEXT NOT NULL, head TEXT NOT NULL, contained INTEGER, checked INTEGER NOT NULL,
        PRIMARY KEY (repository, head)
      ) STRICT;
    `,
  },
  {
    // A row stored before this migration has no tip, so it is not current until a refresh
    // finds the head again.
    id: "change_effect.002",
    sql: `
      ALTER TABLE change_effect_heads ADD COLUMN tip TEXT;
      ALTER TABLE change_effect_heads ADD COLUMN seen INTEGER;
      CREATE TABLE IF NOT EXISTS change_effect_targets (
        repository TEXT NOT NULL, change TEXT NOT NULL, checked_at INTEGER NOT NULL,
        PRIMARY KEY (repository, change)
      ) STRICT;
      CREATE TABLE IF NOT EXISTS change_effect_target_heads (
        repository TEXT NOT NULL, change TEXT NOT NULL, head TEXT NOT NULL,
        PRIMARY KEY (repository, change, head)
      ) STRICT;
    `,
  },
  {
    // Each branch's tip at the latest successful fetch, which closes a branch's last known state,
    // and when that fetch began (`seen_at`), the latest time each tip is known to have held.
    id: "change_effect.003",
    sql: `
      CREATE TABLE IF NOT EXISTS change_effect_tips (
        repository TEXT NOT NULL, branch TEXT NOT NULL, tip TEXT NOT NULL, seen_at INTEGER NOT NULL,
        PRIMARY KEY (repository, branch)
      ) STRICT;
    `,
  },
];

/** Heads of runs, and revisions branches were pushed to, received in this span before now get
 * their ancestry each refresh; it covers a seven-day baseline before a change and a seven-day
 * comparison after it. It ends at the current time, not at the read model's cut, because a
 * comparison reads the store's runs whatever window the timeline retains. */
export const headSpanMs = 16 * 24 * 3_600_000;

/** A checked change off the default branch that no refresh has checked for this long is dropped
 * with the heads found to contain it. */
const targetKeepMs = 32 * 24 * 3_600_000;

const spanFilter = `received_at >= fromUnixTimestamp64Milli(arrayMin({starts:Array(Int64)}), 'UTC')
    AND received_at <= fromUnixTimestamp64Milli({to:Int64}, 'UTC')
    AND arrayExists((s, e) -> received_at >= fromUnixTimestamp64Milli(s, 'UTC')
        AND received_at < fromUnixTimestamp64Milli(e, 'UTC'), {starts:Array(Int64)}, {ends:Array(Int64)})`;

const headsSql = `/* change-effect: heads */
SELECT repository, groupUniqArray(head) AS heads
FROM (
    SELECT repository, head_sha AS head
    FROM events.ci_runs_public
    WHERE repository IN {repositories:Array(String)} AND ${spanFilter}
    UNION ALL
    SELECT repository, JSONExtractString(payload, 'after') AS head
    FROM events.github_deliveries_public
    WHERE repository IN {repositories:Array(String)} AND kind = 'push' AND ${spanFilter}
)
WHERE head != '' AND head != '${"0".repeat(40)}'
GROUP BY repository`;
const headsRow = z.object({ repository: z.string(), heads: z.array(z.string()) });

// Each merged pull request's revision is a change a comparison may ask about. One on the default
// branch's first-parent history is answered by position; one off it, such as a merge into a
// release branch, is checked against every head.
const targetsSql = `/* change-effect: targets */
SELECT repository, groupUniqArray(JSONExtractString(payload, 'merge_commit_sha')) AS revisions
FROM events.github_deliveries_public
WHERE repository IN {repositories:Array(String)} AND kind = 'pr' AND action = 'closed'
    AND JSONExtractString(payload, 'merged') = 'true'
    AND JSONExtractString(payload, 'merge_commit_sha') != ''
    AND ${spanFilter}
GROUP BY repository`;
const targetsRow = z.object({ repository: z.string(), revisions: z.array(z.string()) });

export type Window = { from: number; to: number };
export type Mirrored =
  | { repository: string; snapshot: MirrorSnapshot }
  | { repository: string; error: string };

/** The surface name of Change effect's refresh step. */
const surface = "change-effect";

export function mirrorStep({
  store,
  git,
  root,
  repositories,
  windows,
  changes = [],
  remote = (repository) => `https://github.com/${repository}.git`,
  now = Date.now,
  deadlineMs,
}: {
  store: StoreReader;
  git: Git;
  root: string;
  repositories: readonly string[];
  windows: readonly Window[];
  /** Configured changes, checked whether or not the store holds their merge. */
  changes?: readonly { repository: string; revision: string }[];
  remote?: (repository: string) => string;
  now?: () => number;
  deadlineMs?: number;
}): RefreshStep {
  const message = (cause: unknown) => (cause instanceof Error ? cause.message : String(cause));
  return {
    surface,
    async prepare(_cut, signal) {
      if (repositories.length === 0) return () => undefined;
      const end = now();
      const spans = [{ from: end - headSpanMs, to: end }, ...windows];
      const results: Mirrored[] = [];
      let heads: Map<string, string[]> | null = null;
      let targets: Map<string, string[]> | null = null;
      try {
        [heads, targets] = await Promise.all([
          readHeads(store, repositories, spans, signal),
          readTargets(store, repositories, spans, signal),
        ]);
      } catch (cause) {
        signal.throwIfAborted();
        const error = `The store did not return the run heads: ${message(cause)}`;
        for (const repository of repositories) results.push({ repository, error });
      }
      for (const repository of heads ? repositories : []) {
        try {
          const snapshot = await refreshMirror(
            git,
            {
              root,
              repository,
              remote: remote(repository),
              heads: heads?.get(repository) ?? [],
              targets: [
                ...(targets?.get(repository) ?? []),
                ...changes
                  .filter((change) => change.repository === repository)
                  .map((change) => change.revision),
              ],
              ...(deadlineMs !== undefined && { deadlineMs }),
            },
            signal
          );
          results.push({ repository, snapshot });
        } catch (cause) {
          signal.throwIfAborted();
          results.push({ repository, error: message(cause) });
        }
      }
      return (db) => {
        for (const result of results) writeMirror(db, result);
        return undefined;
      };
    },
  };
}

async function readByRepository<T extends { repository: string }>(
  store: StoreReader,
  sql: string,
  schema: z.ZodType<T>,
  repositories: readonly string[],
  spans: readonly Window[],
  signal: AbortSignal
) {
  const found: T[] = [];
  for await (const row of store(
    sql,
    {
      repositories,
      to: Math.max(...spans.map((span) => span.to)),
      starts: spans.map((span) => span.from),
      ends: spans.map((span) => span.to),
    },
    (raw) => schema.parse(raw),
    signal
  )) {
    found.push(row);
  }
  return found;
}

export async function readHeads(
  store: StoreReader,
  repositories: readonly string[],
  spans: readonly Window[],
  signal: AbortSignal
) {
  const found = await readByRepository(store, headsSql, headsRow, repositories, spans, signal);
  return new Map(found.map((row) => [row.repository, row.heads]));
}

export async function readTargets(
  store: StoreReader,
  repositories: readonly string[],
  spans: readonly Window[],
  signal: AbortSignal
) {
  const found = await readByRepository(store, targetsSql, targetsRow, repositories, spans, signal);
  return new Map(found.map((row) => [row.repository, row.revisions]));
}

export function writeMirror(db: Database, result: Mirrored) {
  if ("error" in result) {
    db.query(
      `INSERT INTO change_effect_mirrors (repository, failed_at, error) VALUES (?, ?, ?)
       ON CONFLICT (repository) DO UPDATE SET failed_at = excluded.failed_at, error = excluded.error`
    ).run(result.repository, Date.now(), result.error.slice(0, 2000));
    return;
  }
  const { repository, branch, chain, bytes, fetchedAt, heads, targets } = result.snapshot;
  db.query(
    `INSERT INTO change_effect_mirrors (repository, branch, length, bytes, fetched_at, failed_at, error)
     VALUES (?, ?, ?, ?, ?, NULL, NULL)
     ON CONFLICT (repository) DO UPDATE SET branch = excluded.branch, length = excluded.length,
       bytes = excluded.bytes, fetched_at = excluded.fetched_at, failed_at = NULL, error = NULL`
  ).run(repository, branch, chain.length, bytes, fetchedAt);
  db.query("DELETE FROM change_effect_chain WHERE repository = ?").run(repository);
  const link = db.query("INSERT INTO change_effect_chain VALUES (?, ?, ?)");
  for (const [index, commit] of chain.entries()) link.run(repository, commit, index + 1);
  db.query("DELETE FROM change_effect_tips WHERE repository = ?").run(repository);
  // A tip without the time its fetch began cannot close an interval, so it is not stored.
  const seenAt = result.snapshot.tipsAt;
  const tip = db.query("INSERT OR REPLACE INTO change_effect_tips VALUES (?, ?, ?, ?)");
  if (seenAt !== undefined) {
    for (const row of result.snapshot.tips ?? []) tip.run(repository, row.branch, row.tip, seenAt);
  }
  // Whether one commit contains another never changes, so an answer found once is kept, with the
  // history it was found against, when a later refresh cannot reach the head any more. `seen`
  // names the last refresh that held the head.
  const head = db.query(
    `INSERT INTO change_effect_heads (repository, head, contained, checked, tip, seen)
     VALUES (?, ?, ?, ?, ?, ?)
     ON CONFLICT (repository, head) DO UPDATE SET
       checked = CASE WHEN excluded.contained IS NULL AND change_effect_heads.contained IS NOT NULL
         THEN change_effect_heads.checked ELSE excluded.checked END,
       tip = CASE WHEN excluded.contained IS NULL AND change_effect_heads.contained IS NOT NULL
         THEN change_effect_heads.tip ELSE excluded.tip END,
       contained = coalesce(excluded.contained, change_effect_heads.contained),
       seen = coalesce(excluded.seen, change_effect_heads.seen)`
  );
  const holds = db.query("INSERT OR IGNORE INTO change_effect_target_heads VALUES (?, ?, ?)");
  for (const row of heads) {
    const held = row.contained === null ? null : fetchedAt;
    head.run(repository, row.head, row.contained, row.checked, row.tip, held);
    for (const target of row.targets) holds.run(repository, target, row.head);
  }
  const checkedTarget = db.query(
    `INSERT INTO change_effect_targets VALUES (?, ?, ?)
     ON CONFLICT (repository, change) DO UPDATE SET checked_at = excluded.checked_at`
  );
  for (const target of targets) checkedTarget.run(repository, target, fetchedAt);
  const stale = fetchedAt - targetKeepMs;
  db.query(
    `DELETE FROM change_effect_target_heads WHERE repository = ?1 AND change IN
       (SELECT change FROM change_effect_targets WHERE repository = ?1 AND checked_at < ?2)`
  ).run(repository, stale);
  db.query("DELETE FROM change_effect_targets WHERE repository = ? AND checked_at < ?").run(
    repository,
    stale
  );
}

export type HeadView = {
  contained: number | null;
  checked: number;
  /** The stored position refers to the default branch's history as it is now. */
  current: boolean;
  /** The latest refresh held the head. */
  present: boolean;
  /** The head contains the change, found by a check of that change off the default branch. */
  holdsChange: boolean;
};

export type MirrorView = {
  branch: string | null;
  length: number | null;
  bytes: number | null;
  fetchedAt: number | null;
  error: string | null;
  changeDepth: number | null;
  /** The latest refresh checked the change, off the default branch, against every head. */
  changeChecked: boolean;
  heads: Map<string, HeadView>;
  /** The asked branches' tips at the latest successful fetch, each known to have held up to
   * `tipsAt`, when that fetch began, which is before `fetchedAt`. */
  tips?: ReadonlyMap<string, string>;
  tipsAt?: number | null;
};

export type MirrorReader = (
  repository: string,
  change: string,
  heads: readonly string[],
  branches?: readonly string[]
) => MirrorView | null;

// The refresh publishes from another process, so one request reads its statements in one
// transaction: a change's position from one refresh with heads from another places unrelated
// heads. db.query caches each statement, so preparing at the call keeps a model without these
// tables usable until a request asks for them.
export function mirrorReader(db: Database): MirrorReader {
  return (repository, change, heads, branches = []) =>
    db.transaction(() => readMirror(db, repository, change, heads, branches))();
}

function readMirror(
  db: Database,
  repository: string,
  change: string,
  heads: readonly string[],
  branches: readonly string[]
): MirrorView | null {
  const found = db
    .query<
      {
        branch: string | null;
        length: number | null;
        bytes: number | null;
        fetched_at: number | null;
        error: string | null;
      },
      [string]
    >(
      "SELECT branch, length, bytes, fetched_at, error FROM change_effect_mirrors WHERE repository = ?"
    )
    .get(repository);
  if (!found) return null;
  const depth = db
    .query<{ depth: number }, [string, string]>(
      "SELECT depth FROM change_effect_chain WHERE repository = ? AND commit_sha = ?"
    )
    .get(repository, change);
  const target = db
    .query<{ checked_at: number }, [string, string]>(
      "SELECT checked_at FROM change_effect_targets WHERE repository = ? AND change = ?"
    )
    .get(repository, change);
  const rows = db
    .query<
      {
        head: string;
        contained: number | null;
        checked: number;
        seen: number | null;
        current: number;
        holds: number;
      },
      [string, string, string]
    >(
      `SELECT h.head, h.contained, h.checked, h.seen,
           EXISTS (SELECT 1 FROM change_effect_chain c WHERE c.repository = h.repository
             AND c.commit_sha = h.tip AND c.depth = h.checked) AS current,
           EXISTS (SELECT 1 FROM change_effect_target_heads t WHERE t.repository = h.repository
             AND t.change = ?2 AND t.head = h.head) AS holds
         FROM change_effect_heads h
         WHERE h.repository = ?1 AND h.head IN (SELECT value FROM json_each(?3))`
    )
    .all(repository, change, JSON.stringify([...new Set(heads)]));
  const tips = db
    .query<{ branch: string; tip: string; seen_at: number }, [string, string]>(
      `SELECT branch, tip, seen_at FROM change_effect_tips
       WHERE repository = ?1 AND branch IN (SELECT value FROM json_each(?2))`
    )
    .all(repository, JSON.stringify([...new Set(branches)]));
  return {
    branch: found.branch,
    length: found.length,
    bytes: found.bytes,
    fetchedAt: found.fetched_at,
    // A refresh step that failed as a whole (past its budget, or its write) left this row as it was.
    error: found.error ?? surfacePreparation(db, surface)?.reason ?? null,
    changeDepth: depth?.depth ?? null,
    changeChecked: target !== null && target.checked_at === found.fetched_at,
    heads: new Map(
      rows.map((row) => [
        row.head,
        {
          contained: row.contained,
          checked: row.checked,
          current: row.current === 1,
          present: row.seen !== null && row.seen === found.fetched_at,
          holdsChange: row.holds === 1,
        },
      ])
    ),
    tips: new Map(tips.map((row) => [row.branch, row.tip])),
    tipsAt: tips.length ? Math.min(...tips.map((row) => row.seen_at)) : null,
  };
}
