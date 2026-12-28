import type { Database } from "bun:sqlite";
import { z } from "zod";
import { type Migration, type RefreshStep, surfacePreparation } from "../../model";
import { type StoreReader, visibleSince } from "../../sources/store";
import { keepsVisibleRows, visibleRepositories } from "../../sources/visibility";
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
  {
    id: "change_effect.005",
    sql: `
      CREATE TABLE change_effect_run_heads (
        repository TEXT NOT NULL, run TEXT NOT NULL, attempt INTEGER NOT NULL,
        revision TEXT NOT NULL, received_at INTEGER NOT NULL, windowed INTEGER NOT NULL,
        PRIMARY KEY (repository, run, attempt)
      ) STRICT;
    `,
  },
  {
    id: "change_effect.006",
    sql: `
      DROP TABLE change_effect_received;
      CREATE TABLE change_effect_received (
        repository TEXT NOT NULL, kind TEXT NOT NULL, fact TEXT NOT NULL, revision TEXT NOT NULL,
        received_at INTEGER NOT NULL, windowed INTEGER NOT NULL,
        PRIMARY KEY (repository, kind, fact)
      ) STRICT;
      ALTER TABLE change_effect_received_read ADD COLUMN visible TEXT;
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

const zeroRevision = "0".repeat(40);
const windowed = `arrayExists((s, e) -> received_at >= fromUnixTimestamp64Milli(s, 'UTC')
        AND received_at < fromUnixTimestamp64Milli(e, 'UTC'), {windowStarts:Array(Int64)}, {windowEnds:Array(Int64)})`;
const writtenBeforeCutoff = `written_at < fromUnixTimestamp64Milli({to:Int64}, 'UTC')`;
const writtenInRead = `written_at >= fromUnixTimestamp64Milli({since:Int64}, 'UTC')
    AND ${writtenBeforeCutoff}`;
const receivedInSlice = `received_at >= fromUnixTimestamp64Milli({recentFrom:Int64}, 'UTC') OR ${windowed}`;
const sliceFilter = `${writtenInRead}
    AND received_at >= fromUnixTimestamp64Milli(arrayMin(arrayPushBack({windowStarts:Array(Int64)}, {recentFrom:Int64})), 'UTC')
    AND (${receivedInSlice})`;
const newestCopy = (revision: string) =>
  `argMax(tuple(${revision}, received_at, ${windowed}), tuple(written_at, subject)) AS copy`;
const copyColumns =
  "copy.1 AS revision, toUnixTimestamp64Milli(copy.2) AS received_ms, copy.3 AS windowed";

const headsSql = `/* change-effect: heads */
SELECT repository, fact, ${copyColumns}
FROM (
    SELECT repository, fact_key AS fact, ${newestCopy("JSONExtractString(payload, 'after')")}
    FROM events.github_deliveries_public
    WHERE repository IN {repositories:Array(String)} AND kind = 'push' AND ${sliceFilter}
    GROUP BY repository, fact
)`;

const runHeadsSql = `/* change-effect: run-heads */
WITH changed_attempts AS (
    SELECT DISTINCT repository, run_id, run_attempt
    FROM events.ci_runs_public
    WHERE repository IN {repositories:Array(String)} AND ${writtenInRead}
        AND ({since:Int64} > 0 OR (${receivedInSlice}))
)
SELECT repository, toString(run_id) AS run_id, run_attempt, revision,
    toUnixTimestamp64Milli(received_at) AS received_ms, ${windowed} AS windowed
FROM (
    SELECT repository, run_id, run_attempt, winner.1 AS revision, winner.2 AS received_at
    FROM (
        SELECT repository, run_id, run_attempt,
            argMax(tuple(head_sha, received_at), tuple(action_rank, written_at)) AS winner
        FROM events.ci_runs_public
        WHERE repository IN {repositories:Array(String)} AND ${writtenBeforeCutoff}
            AND (repository, run_id, run_attempt) IN (SELECT * FROM changed_attempts)
        GROUP BY repository, run_id, run_attempt
    )
)
WHERE {since:Int64} > 0 OR ((${receivedInSlice}) AND revision != '' AND revision != '${zeroRevision}')`;

// Each merged pull request's revision is a change a comparison may ask about. One on the default
// branch's first-parent history is answered by position; one off it, such as a merge into a
// release branch, is checked against every head.
const targetsSql = `/* change-effect: targets */
SELECT repository, fact, ${copyColumns}
FROM (
    SELECT repository, fact_key AS fact,
        ${newestCopy("if(JSONExtractString(payload, 'merged') = 'true', JSONExtractString(payload, 'merge_commit_sha'), '')")}
    FROM events.github_deliveries_public
    WHERE repository IN {repositories:Array(String)} AND kind = 'pr' AND action = 'closed'
        AND ${sliceFilter}
    GROUP BY repository, fact
)`;

const receivedFields = z.object({
  repository: z.string(),
  revision: z.string(),
  received_ms: z
    .union([z.int(), z.string().regex(/^\d+$/).transform(Number)])
    .pipe(z.int().nonnegative()),
  windowed: z.union([z.literal(0), z.literal(1)]),
});
const decodeReceived = <Row extends z.output<typeof receivedFields>>({
  received_ms,
  windowed,
  ...row
}: Row) => ({ ...row, received: received_ms, windowed: windowed === 1 });
const receiptRow = receivedFields.extend({ fact: z.string().min(1) }).transform(decodeReceived);
const runHeadRow = receivedFields
  .extend({ run_id: z.string().regex(/^[1-9]\d*$/), run_attempt: z.int().nonnegative() })
  .transform(({ run_id, run_attempt, ...row }) => ({
    ...decodeReceived(row),
    run: run_id,
    attempt: run_attempt,
  }));
/** One push or merge delivery in the slice by the store's key (`fact`): the revision its newest
 * stored copy names, empty or zero when it names none, that copy's receipt and whether the receipt
 * is in a case window. */
export type Received = z.output<typeof receiptRow>;
type RunHead = z.output<typeof runHeadRow>;
type Kind = "head" | "target";
type Kept = Received & { kind: Kind };
const visibleSet = z.array(z.string());
/** The heads and changes of each repository in the slice, and the merged rows of a read. */
type Slice = {
  heads: Map<string, Set<string>>;
  targets: Map<string, Set<string>>;
  changed: Kept[];
  runHeads: RunHead[];
};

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
  // Keep the cutoff with the receipts so a failed read or write leaves both available for retry.
  const scope = JSON.stringify({
    repositories: repositories.toSorted(),
    windows: windows.toSorted((a, b) => a.from - b.from || a.to - b.to),
    spanMs: headSpanMs,
    runHeads: "attempt",
  });
  return {
    surface,
    async prepare(_cut, signal, { db }) {
      if (repositories.length === 0) return () => undefined;
      const end = now();
      const last = db
        .query<{ read_to: number; visible: string | null }, [string]>(
          "SELECT read_to, visible FROM change_effect_received_read WHERE scope = ?"
        )
        .get(scope);
      const named = db
        .query<{ repository: string }, []>(
          "SELECT repository FROM change_effect_received UNION SELECT repository FROM change_effect_run_heads"
        )
        .all()
        .map(({ repository }) => repository);
      const results: Mirrored[] = [];
      let slice: Slice | null = null;
      let visible: string[] = [];
      let whole = true;
      let read: SliceRead = { since: 0, to: end, recentFrom: end - headSpanMs, windows };
      try {
        visible = [...(await visibleRepositories(store, repositories, signal))].sort();
        const keptVisible =
          last?.visible == null ? null : visibleSet.parse(JSON.parse(last.visible));
        whole = last === null || !keepsVisibleRows(keptVisible, visible, named);
        // Overlap the write window so a delivery that becomes visible late can still be found.
        if (last !== null && !whole) read = { ...read, since: visibleSince(last.read_to) };
        const kept = (
          whole
            ? []
            : db
                .query<Omit<Kept, "windowed"> & { windowed: number }, []>(
                  `SELECT repository, kind, fact, revision, received_at AS received, windowed
                   FROM change_effect_received`
                )
                .all()
        ).map((row): Kept => ({ ...row, windowed: row.windowed === 1 }));
        const keptRunHeads = (
          whole
            ? []
            : db
                .query<Omit<RunHead, "windowed"> & { windowed: number }, []>(
                  `SELECT repository, run, attempt, revision, received_at AS received, windowed
                   FROM change_effect_run_heads`
                )
                .all()
        ).map((row): RunHead => ({ ...row, windowed: row.windowed === 1 }));
        const [heads, targets, runHeads] = await Promise.all([
          readHeads(store, repositories, read, signal),
          readTargets(store, repositories, read, signal),
          readRunHeads(store, repositories, read, signal),
        ]);
        slice = mergeSlice(
          kept,
          { head: heads, target: targets },
          keptRunHeads,
          runHeads,
          read.recentFrom
        );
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
              heads: [...(slice?.heads.get(repository) ?? [])],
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
        if (slice) writeSlice(writer, scope, read, whole, visible, slice);
        for (const result of results) writeMirror(writer, result);
        return undefined;
      };
    },
  };
}

/**
 * A push or merge receipt replaces the contribution of its delivery (`fact`, the store's key, of
 * which the store keeps one copy), and a run receipt replaces its attempt's. Keep a head or target
 * if any contribution names a revision and qualifies at `recentFrom`.
 */
function mergeSlice(
  kept: readonly Kept[],
  found: Record<Kind, readonly Received[]>,
  keptRunHeads: readonly RunHead[],
  runHeads: RunHead[],
  recentFrom: number
): Slice {
  const factKey = (row: Kept) => `${row.kind} ${row.repository} ${row.fact}`;
  const receipts = new Map(kept.map((row) => [factKey(row), row]));
  const changed: Kept[] = [];
  for (const kind of ["head", "target"] as const) {
    for (const row of found[kind]) {
      const receipt: Kept = { ...row, kind };
      receipts.set(factKey(receipt), receipt);
      changed.push(receipt);
    }
  }
  const attemptKey = (row: RunHead) => `${row.repository} ${row.run} ${row.attempt}`;
  const attempts = new Map(keptRunHeads.map((row) => [attemptKey(row), row]));
  for (const row of runHeads) attempts.set(attemptKey(row), row);
  const held: Record<Kind, Map<string, Set<string>>> = { head: new Map(), target: new Map() };
  const keep = (kind: Kind, row: Received | RunHead) => {
    if (row.revision === "" || row.revision === zeroRevision) return;
    if (!row.windowed && row.received < recentFrom) return;
    const revisions = held[kind].get(row.repository) ?? new Set<string>();
    revisions.add(row.revision);
    held[kind].set(row.repository, revisions);
  };
  for (const row of receipts.values()) keep(row.kind, row);
  for (const row of attempts.values()) keep("head", row);
  return { heads: held.head, targets: held.target, changed, runHeads };
}

// The rows and their checkpoint publish together so a declined write repeats the same window.
function writeSlice(
  db: Database,
  scope: string,
  read: SliceRead,
  whole: boolean,
  visible: readonly string[],
  { changed, runHeads }: Slice
) {
  if (whole) {
    db.run("DELETE FROM change_effect_received");
    db.run("DELETE FROM change_effect_run_heads");
  }
  const row = db.query(
    `INSERT INTO change_effect_received VALUES (?, ?, ?, ?, ?, ?)
     ON CONFLICT (repository, kind, fact) DO UPDATE SET
       revision = excluded.revision, received_at = excluded.received_at, windowed = excluded.windowed`
  );
  for (const { repository, kind, fact, revision, received, windowed } of changed)
    row.run(repository, kind, fact, revision, received, windowed ? 1 : 0);
  db.run(
    `DELETE FROM change_effect_received
     WHERE (windowed = 0 AND received_at < ?) OR revision = '' OR revision = ?`,
    [read.recentFrom, zeroRevision]
  );
  const attempt = db.query(
    `INSERT INTO change_effect_run_heads VALUES (?, ?, ?, ?, ?, ?)
     ON CONFLICT (repository, run, attempt) DO UPDATE SET
       revision = excluded.revision, received_at = excluded.received_at, windowed = excluded.windowed`
  );
  for (const { repository, run, attempt: number, revision, received, windowed } of runHeads)
    attempt.run(repository, run, number, revision, received, windowed ? 1 : 0);
  db.run(
    `DELETE FROM change_effect_run_heads
     WHERE (windowed = 0 AND received_at < ?) OR revision = '' OR revision = ?`,
    [read.recentFrom, zeroRevision]
  );
  db.run("DELETE FROM change_effect_received_read");
  db.run("INSERT INTO change_effect_received_read (scope, read_to, visible) VALUES (?, ?, ?)", [
    scope,
    read.to,
    JSON.stringify(visible),
  ]);
}

async function readReceived<Row>(
  store: StoreReader,
  sql: string,
  repositories: readonly string[],
  read: SliceRead,
  schema: z.ZodType<Row>,
  signal: AbortSignal
) {
  const found: Row[] = [];
  const params = {
    repositories,
    since: read.since,
    to: read.to,
    recentFrom: read.recentFrom,
    windowStarts: read.windows.map((window) => window.from),
    windowEnds: read.windows.map((window) => window.to),
  };
  for await (const row of store(sql, params, (raw) => schema.parse(raw), signal)) found.push(row);
  return found;
}

/** The newest stored copy of each push delivery in the slice read, with the revision it pushed. */
export function readHeads(
  store: StoreReader,
  repositories: readonly string[],
  read: SliceRead,
  signal: AbortSignal
) {
  return readReceived(store, headsSql, repositories, read, receiptRow, signal);
}

/** The winning receipt of each workflow attempt whose rows the slice read reaches. */
export function readRunHeads(
  store: StoreReader,
  repositories: readonly string[],
  read: SliceRead,
  signal: AbortSignal
) {
  return readReceived(store, runHeadsSql, repositories, read, runHeadRow, signal);
}

/** The newest stored copy of each closed pull request delivery in `read`, with its merge revision,
 * empty when it did not merge. */
export function readTargets(
  store: StoreReader,
  repositories: readonly string[],
  read: SliceRead,
  signal: AbortSignal
) {
  return readReceived(store, targetsSql, repositories, read, receiptRow, signal);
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
