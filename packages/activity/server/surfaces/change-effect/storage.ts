import type { Database } from "bun:sqlite";
import { z } from "zod";
import { type Migration, type RefreshStep, surfacePreparation } from "../../model";
import { type StoreReader, storeVisibilityMarginMs } from "../../sources/store";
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
  {
    // The revisions the slice reads found: each head and each merged change with its latest
    // receipt in the slice (`received_at`) and whether a receipt is in a case window (`windowed`).
    // `change_effect_received_read` holds the cutoff of the read that wrote them (`read_to`) and
    // what it read (`scope`: the repositories, the case windows and the span).
    id: "change_effect.004",
    sql: `
      CREATE TABLE IF NOT EXISTS change_effect_received (
        repository TEXT NOT NULL, kind TEXT NOT NULL, revision TEXT NOT NULL,
        received_at INTEGER NOT NULL, windowed INTEGER NOT NULL,
        PRIMARY KEY (repository, kind, revision)
      ) STRICT;
      CREATE TABLE IF NOT EXISTS change_effect_received_read (
        scope TEXT NOT NULL, read_to INTEGER NOT NULL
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

// The slice is what the store received from `recentFrom` on or inside a case window. A read takes
// only the rows the store wrote (`written_at`, its own write time) from `since` until `to`: a
// receipt can reach the store many minutes after its receipt time, so `received_at` cannot say
// what is new since a read.
const windowed = `arrayExists((s, e) -> received_at >= fromUnixTimestamp64Milli(s, 'UTC')
        AND received_at < fromUnixTimestamp64Milli(e, 'UTC'), {windowStarts:Array(Int64)}, {windowEnds:Array(Int64)})`;
const sliceFilter = `written_at >= fromUnixTimestamp64Milli({since:Int64}, 'UTC')
    AND written_at < fromUnixTimestamp64Milli({to:Int64}, 'UTC')
    AND received_at >= fromUnixTimestamp64Milli(arrayMin(arrayPushBack({windowStarts:Array(Int64)}, {recentFrom:Int64})), 'UTC')
    AND (received_at >= fromUnixTimestamp64Milli({recentFrom:Int64}, 'UTC') OR ${windowed})`;
// Each revision once, with its latest receipt in the read and whether one is in a case window.
const latest = `toUnixTimestamp64Milli(max(received_at)) AS received_ms, max(${windowed}) AS windowed`;

const headsSql = `/* change-effect: heads */
SELECT repository, head AS revision, ${latest}
FROM (
    SELECT repository, head_sha AS head, received_at
    FROM events.ci_runs_public
    WHERE repository IN {repositories:Array(String)} AND ${sliceFilter}
    UNION ALL
    SELECT repository, JSONExtractString(payload, 'after') AS head, received_at
    FROM events.github_deliveries_public
    WHERE repository IN {repositories:Array(String)} AND kind = 'push' AND ${sliceFilter}
)
WHERE head != '' AND head != '${"0".repeat(40)}'
GROUP BY repository, head`;

// Each merged pull request's revision is a change a comparison may ask about. One on the default
// branch's first-parent history is answered by position; one off it, such as a merge into a
// release branch, is checked against every head.
const targetsSql = `/* change-effect: targets */
SELECT repository, JSONExtractString(payload, 'merge_commit_sha') AS revision, ${latest}
FROM events.github_deliveries_public
WHERE repository IN {repositories:Array(String)} AND kind = 'pr' AND action = 'closed'
    AND JSONExtractString(payload, 'merged') = 'true'
    AND JSONExtractString(payload, 'merge_commit_sha') != ''
    AND ${sliceFilter}
GROUP BY repository, revision`;

const receivedRow = z
  .object({
    repository: z.string(),
    revision: z.string(),
    received_ms: z
      .union([z.int(), z.string().regex(/^\d+$/).transform(Number)])
      .pipe(z.int().nonnegative()),
    windowed: z.union([z.literal(0), z.literal(1)]),
  })
  .transform(({ received_ms, windowed, ...row }) => ({
    ...row,
    received: received_ms,
    windowed: windowed === 1,
  }));
/** A revision in the slice, with its latest receipt there and whether a receipt is in a case
 * window. */
export type Received = z.output<typeof receivedRow>;
type Kind = "head" | "target";
type Kept = Received & { kind: Kind };
/** The heads and changes of each repository in the slice, and the merged rows of a read. */
type Slice = { heads: Map<string, string[]>; targets: Map<string, string[]>; changed: Kept[] };

/** One read of the slice: the rows the store wrote from `since` until `to`, received from
 * `recentFrom` on or inside one of `windows`. */
export type SliceRead = {
  since: number;
  to: number;
  recentFrom: number;
  windows: readonly Window[];
};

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
  // The step's kept write keeps what its read found and the cutoff of that read, so a refresh
  // reads only what the store wrote since the step's last kept read of the same scope; a refresh
  // whose read or write failed leaves both as they were.
  const scope = JSON.stringify({
    repositories: repositories.toSorted(),
    windows: windows.toSorted((a, b) => a.from - b.from || a.to - b.to),
    spanMs: headSpanMs,
  });
  return {
    surface,
    async prepare(_cut, signal, { db }) {
      if (repositories.length === 0) return () => undefined;
      const end = now();
      const last = db
        .query<{ read_to: number }, [string]>(
          "SELECT read_to FROM change_effect_received_read WHERE scope = ?"
        )
        .get(scope);
      // The read takes again what the store wrote `storeVisibilityMarginMs` before the last kept
      // read's cutoff, so a row that reached the store's replica up to that late is still read.
      const read: SliceRead = {
        since: last === null ? 0 : last.read_to - storeVisibilityMarginMs,
        to: end,
        recentFrom: end - headSpanMs,
        windows,
      };
      const kept = (
        last === null
          ? []
          : db
              .query<Omit<Kept, "windowed"> & { windowed: number }, []>(
                `SELECT repository, kind, revision, received_at AS received, windowed
                 FROM change_effect_received`
              )
              .all()
      ).map((row): Kept => ({ ...row, windowed: row.windowed === 1 }));
      const results: Mirrored[] = [];
      let slice: Slice | null = null;
      try {
        const [heads, targets] = await Promise.all([
          readHeads(store, repositories, read, signal),
          readTargets(store, repositories, read, signal),
        ]);
        slice = mergeSlice(kept, { head: heads, target: targets }, read.recentFrom);
      } catch (cause) {
        signal.throwIfAborted();
        const error = `The store did not return the run heads: ${message(cause)}`;
        for (const repository of repositories) results.push({ repository, error });
      }
      for (const repository of slice ? repositories : []) {
        try {
          const snapshot = await refreshMirror(
            git,
            {
              root,
              repository,
              remote: remote(repository),
              heads: slice?.heads.get(repository) ?? [],
              targets: [
                ...(slice?.targets.get(repository) ?? []),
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
      return (writer) => {
        if (slice) writeSlice(writer, scope, read, last === null, slice.changed);
        for (const result of results) writeMirror(writer, result);
        return undefined;
      };
    },
  };
}

/**
 * The heads and changes of each repository that the slice holds at `recentFrom`: the rows kept
 * from the last kept read with the rows read since, less each revision whose latest receipt is
 * before `recentFrom` with none in a case window. `changed` holds the merged rows of the
 * revisions read now.
 */
function mergeSlice(
  kept: readonly Kept[],
  found: Record<Kind, readonly Received[]>,
  recentFrom: number
): Slice {
  const key = (row: Kept) => `${row.kind} ${row.repository} ${row.revision}`;
  const rows = new Map(kept.map((row) => [key(row), row]));
  const changed: Kept[] = [];
  for (const kind of ["head", "target"] as const) {
    for (const row of found[kind]) {
      const before = rows.get(key({ ...row, kind }));
      const merged: Kept = {
        ...row,
        kind,
        received: Math.max(row.received, before?.received ?? row.received),
        windowed: row.windowed || (before?.windowed ?? false),
      };
      rows.set(key(merged), merged);
      changed.push(merged);
    }
  }
  const held: Record<Kind, Map<string, string[]>> = { head: new Map(), target: new Map() };
  for (const row of rows.values()) {
    if (!row.windowed && row.received < recentFrom) continue;
    const revisions = held[row.kind].get(row.repository) ?? [];
    revisions.push(row.revision);
    held[row.kind].set(row.repository, revisions);
  }
  return { heads: held.head, targets: held.target, changed };
}

// A whole read replaces the kept rows; a read since the last kept read updates the revisions it
// found. Both drop the revisions that left the slice, as `mergeSlice` does.
function writeSlice(
  db: Database,
  scope: string,
  read: SliceRead,
  whole: boolean,
  changed: readonly Kept[]
) {
  if (whole) db.run("DELETE FROM change_effect_received");
  const row = db.query(
    `INSERT INTO change_effect_received VALUES (?, ?, ?, ?, ?)
     ON CONFLICT (repository, kind, revision) DO UPDATE SET
       received_at = excluded.received_at, windowed = excluded.windowed`
  );
  for (const { repository, kind, revision, received, windowed } of changed)
    row.run(repository, kind, revision, received, windowed ? 1 : 0);
  db.run("DELETE FROM change_effect_received WHERE windowed = 0 AND received_at < ?", [
    read.recentFrom,
  ]);
  db.run("DELETE FROM change_effect_received_read");
  db.run("INSERT INTO change_effect_received_read VALUES (?, ?)", [scope, read.to]);
}

async function readReceived(
  store: StoreReader,
  sql: string,
  repositories: readonly string[],
  read: SliceRead,
  signal: AbortSignal
) {
  const found: Received[] = [];
  const params = {
    repositories,
    since: read.since,
    to: read.to,
    recentFrom: read.recentFrom,
    windowStarts: read.windows.map((window) => window.from),
    windowEnds: read.windows.map((window) => window.to),
  };
  for await (const row of store(sql, params, (raw) => receivedRow.parse(raw), signal))
    found.push(row);
  return found;
}

/** Each head that a run or a push to a branch names in `read`. */
export function readHeads(
  store: StoreReader,
  repositories: readonly string[],
  read: SliceRead,
  signal: AbortSignal
) {
  return readReceived(store, headsSql, repositories, read, signal);
}

/** Each merged pull request's revision in `read`. */
export function readTargets(
  store: StoreReader,
  repositories: readonly string[],
  read: SliceRead,
  signal: AbortSignal
) {
  return readReceived(store, targetsSql, repositories, read, signal);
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
