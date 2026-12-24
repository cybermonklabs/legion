import type { Database } from "bun:sqlite";
import { z } from "zod";
import type { Migration, RefreshStep } from "../../model";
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
];

/** Heads of runs received in this span before now get their ancestry each refresh; it covers the
 * page's seven-day default windows. It ends at the current time, not at the read model's cut,
 * because a comparison reads the store's runs whatever window the timeline retains. */
export const headSpanMs = 8 * 24 * 3_600_000;

const headsSql = `/* change-effect: heads */
SELECT repository, groupUniqArray(head_sha) AS heads
FROM events.ci_runs_public
WHERE repository IN {repositories:Array(String)} AND head_sha != ''
    AND received_at >= fromUnixTimestamp64Milli(arrayMin({starts:Array(Int64)}), 'UTC')
    AND received_at <= fromUnixTimestamp64Milli({to:Int64}, 'UTC')
    AND arrayExists((s, e) -> received_at >= fromUnixTimestamp64Milli(s, 'UTC')
        AND received_at < fromUnixTimestamp64Milli(e, 'UTC'), {starts:Array(Int64)}, {ends:Array(Int64)})
GROUP BY repository`;
const headsRow = z.object({ repository: z.string(), heads: z.array(z.string()) });

export type Window = { from: number; to: number };
export type Mirrored =
  | { repository: string; snapshot: MirrorSnapshot }
  | { repository: string; error: string };

export function mirrorStep({
  store,
  git,
  root,
  repositories,
  windows,
  remote = (repository) => `https://github.com/${repository}.git`,
  now = Date.now,
  deadlineMs,
}: {
  store: StoreReader;
  git: Git;
  root: string;
  repositories: readonly string[];
  windows: readonly Window[];
  remote?: (repository: string) => string;
  now?: () => number;
  deadlineMs?: number;
}): RefreshStep {
  const message = (cause: unknown) => (cause instanceof Error ? cause.message : String(cause));
  return {
    async prepare(_cut, signal) {
      if (repositories.length === 0) return () => undefined;
      const end = now();
      const results: Mirrored[] = [];
      let heads: Map<string, string[]> | null = null;
      try {
        heads = await readHeads(
          store,
          repositories,
          [{ from: end - headSpanMs, to: end }, ...windows],
          signal
        );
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

export async function readHeads(
  store: StoreReader,
  repositories: readonly string[],
  spans: readonly Window[],
  signal: AbortSignal
) {
  const heads = new Map<string, string[]>();
  for await (const row of store(
    headsSql,
    {
      repositories,
      to: Math.max(...spans.map((span) => span.to)),
      starts: spans.map((span) => span.from),
      ends: spans.map((span) => span.to),
    },
    (raw) => headsRow.parse(raw),
    signal
  )) {
    heads.set(row.repository, row.heads);
  }
  return heads;
}

export function writeMirror(db: Database, result: Mirrored) {
  if ("error" in result) {
    db.query(
      `INSERT INTO change_effect_mirrors (repository, failed_at, error) VALUES (?, ?, ?)
       ON CONFLICT (repository) DO UPDATE SET failed_at = excluded.failed_at, error = excluded.error`
    ).run(result.repository, Date.now(), result.error.slice(0, 2000));
    return;
  }
  const { repository, branch, chain, bytes, fetchedAt, heads } = result.snapshot;
  db.query(
    `INSERT INTO change_effect_mirrors (repository, branch, length, bytes, fetched_at, failed_at, error)
     VALUES (?, ?, ?, ?, ?, NULL, NULL)
     ON CONFLICT (repository) DO UPDATE SET branch = excluded.branch, length = excluded.length,
       bytes = excluded.bytes, fetched_at = excluded.fetched_at, failed_at = NULL, error = NULL`
  ).run(repository, branch, chain.length, bytes, fetchedAt);
  db.query("DELETE FROM change_effect_chain WHERE repository = ?").run(repository);
  const link = db.query("INSERT INTO change_effect_chain VALUES (?, ?, ?)");
  for (const [index, commit] of chain.entries()) link.run(repository, commit, index + 1);
  // Whether one commit contains another never changes, so an answer found once is kept with the
  // history length it was found at when a later refresh cannot reach the head any more.
  const head = db.query(
    `INSERT INTO change_effect_heads VALUES (?, ?, ?, ?)
     ON CONFLICT (repository, head) DO UPDATE SET
       contained = coalesce(excluded.contained, change_effect_heads.contained),
       checked = CASE WHEN excluded.contained IS NULL AND change_effect_heads.contained IS NOT NULL
         THEN change_effect_heads.checked ELSE excluded.checked END`
  );
  for (const row of heads) head.run(repository, row.head, row.contained, row.checked);
}

export type MirrorView = {
  branch: string | null;
  length: number | null;
  bytes: number | null;
  fetchedAt: number | null;
  error: string | null;
  changeDepth: number | null;
  heads: Map<string, { contained: number | null; checked: number }>;
};

export type MirrorReader = (
  repository: string,
  change: string,
  heads: readonly string[]
) => MirrorView | null;

// db.query caches each statement, so preparing at the call keeps a model without these tables
// usable until a request asks for them.
export function mirrorReader(db: Database): MirrorReader {
  return (repository, change, heads) => {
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
    const rows = db
      .query<{ head: string; contained: number | null; checked: number }, [string, string]>(
        `SELECT head, contained, checked FROM change_effect_heads
         WHERE repository = ? AND head IN (SELECT value FROM json_each(?))`
      )
      .all(repository, JSON.stringify([...new Set(heads)]));
    return {
      branch: found.branch,
      length: found.length,
      bytes: found.bytes,
      fetchedAt: found.fetched_at,
      error: found.error,
      changeDepth: depth?.depth ?? null,
      heads: new Map(rows.map(({ head, contained, checked }) => [head, { contained, checked }])),
    };
  };
}
