import { Database } from "bun:sqlite";
import { rmSync } from "node:fs";

/** The answers file beside the read model at `dbPath`. */
export const answerCachePath = (dbPath: string) => `${dbPath}.answers`;

/**
 * The layout of the answers file's rows. Each row holds the layout and the revision that wrote it,
 * and a process reads only rows of its own: a process of another code version reads none.
 */
export const answerCacheLayout = 1;

export type AnswerLimits = {
  /** The most answers the file keeps, and their most bytes together. */
  answers: number;
  bytes: number;
  /** The most queries the warm process recomputes, and how long one stays wanted after it was asked. */
  wanted: number;
  wantedMs: number;
};

export const answerLimits: AnswerLimits = {
  answers: 32,
  bytes: 32 * 1024 * 1024,
  wanted: 16,
  wantedMs: 24 * 3_600_000,
};

export type KeptAnswer = { body: string; proof: string };

/**
 * Route answers that every read process of one service shares, kept by request and by the read
 * model's commit stamp (`commitStamp`). A read worker that the pool kills at the deadline loses
 * none, and a repeat request on another worker reads the same row. A failure of the file itself
 * never fails a request: the route then computes its answer.
 */
export interface AnswerCache {
  /** The answer kept for `request` at `stamp`; it becomes the most recently used. */
  get(request: string, stamp: string): KeptAnswer | undefined;
  /** Whether an answer is kept for `request` at `stamp`. */
  has(request: string, stamp: string): boolean;
  /**
   * Keeps `body` for `request` at `stamp`, the read model's current stamp. The answers of any
   * other stamp, layout or revision can no longer be served, so they leave first; then the least
   * recently used leave until the limits hold.
   */
  keep(request: string, stamp: string, body: string, proof: string): void;
  /** Deletes every kept answer. */
  drop(): void;
  /** Records that a client asked for `request` at `url`, for the warm process. */
  want(request: string, url: string): void;
  /** The most recently asked queries that are still wanted, newest first. */
  wanted(): { request: string; url: string }[];
  close(): void;
}

const schema = `
  CREATE TABLE IF NOT EXISTS answers (
    request TEXT PRIMARY KEY, stamp TEXT NOT NULL, body TEXT NOT NULL, proof TEXT NOT NULL,
    bytes INTEGER NOT NULL, used INTEGER NOT NULL, layout INTEGER NOT NULL, revision TEXT NOT NULL
  ) STRICT;
  CREATE TABLE IF NOT EXISTS wanted (
    request TEXT PRIMARY KEY, url TEXT NOT NULL, asked_at INTEGER NOT NULL
  ) WITHOUT ROWID, STRICT;`;

/**
 * Deletes the answers file and creates it empty. The service runs it at each start, so no answer
 * of an earlier start or another revision is served.
 */
export function resetAnswerCache(path: string): void {
  for (const suffix of ["", "-wal", "-shm"]) rmSync(`${path}${suffix}`, { force: true });
  const db = new Database(path, { create: true, strict: true });
  try {
    db.run("PRAGMA journal_mode = WAL");
    db.exec(schema);
  } finally {
    db.close();
  }
}

// Read workers and the warm process each hold the file for one short statement at a time.
const busyMs = 2_000;

export function openAnswerCache(
  path: string,
  revision: string,
  { limits = answerLimits, now = Date.now }: { limits?: AnswerLimits; now?: () => number } = {}
): AnswerCache {
  let db: Database | undefined;
  let warned = false;
  // The file opens at first use: a process that never serves a cached route never opens it.
  const open = () => {
    if (db) return db;
    const opened = new Database(path, { create: true, strict: true });
    try {
      opened.run(`PRAGMA busy_timeout = ${busyMs}`);
      opened.exec(schema);
    } catch (cause) {
      opened.close();
      throw cause;
    }
    db = opened;
    return db;
  };
  const safely = <T>(fallback: T, run: (db: Database) => T): T => {
    try {
      return run(open());
    } catch (cause) {
      if (!warned) {
        warned = true;
        console.error(
          "Activity could not use its answer cache; requests compute their answers.",
          cause instanceof Error ? cause.name : "unknown error"
        );
      }
      return fallback;
    }
  };
  const nextUse = "(SELECT coalesce(max(used), 0) + 1 FROM answers)";
  return {
    get: (request, stamp) =>
      safely(undefined, (db) =>
        // Immediate: a read that then marks the row used would otherwise fail, not wait, when
        // another process wrote the file after its read.
        db
          .transaction(() => {
            const row = db
              .query<KeptAnswer, [string, string, number, string]>(
                "SELECT body, proof FROM answers WHERE request = ? AND stamp = ? AND layout = ? AND revision = ?"
              )
              .get(request, stamp, answerCacheLayout, revision);
            if (row) db.run(`UPDATE answers SET used = ${nextUse} WHERE request = ?`, [request]);
            return row ?? undefined;
          })
          .immediate()
      ),
    has: (request, stamp) =>
      safely(
        false,
        (db) =>
          db
            .query(
              "SELECT 1 FROM answers WHERE request = ? AND stamp = ? AND layout = ? AND revision = ?"
            )
            .get(request, stamp, answerCacheLayout, revision) !== null
      ),
    keep(request, stamp, body, proof) {
      const bytes = Buffer.byteLength(body);
      // An answer larger than every kept answer may be together would only empty the cache.
      if (bytes > limits.bytes) return;
      safely(undefined, (db) =>
        db
          .transaction(() => {
            db.run("DELETE FROM answers WHERE stamp <> ? OR layout <> ? OR revision <> ?", [
              stamp,
              answerCacheLayout,
              revision,
            ]);
            db.run(`INSERT OR REPLACE INTO answers VALUES (?, ?, ?, ?, ?, ${nextUse}, ?, ?)`, [
              request,
              stamp,
              body,
              proof,
              bytes,
              answerCacheLayout,
              revision,
            ]);
            db.run(
              `DELETE FROM answers WHERE request IN (
                SELECT request FROM (
                  SELECT request, row_number() OVER newest AS n, sum(bytes) OVER newest AS total
                  FROM answers WINDOW newest AS (ORDER BY used DESC)
                ) WHERE n > ? OR total > ?
              )`,
              [limits.answers, limits.bytes]
            );
          })
          .immediate()
      );
    },
    drop() {
      safely(undefined, (db) => db.run("DELETE FROM answers"));
    },
    want(request, url) {
      safely(undefined, (db) =>
        db
          .transaction(() => {
            const at = now();
            db.run(
              `INSERT INTO wanted VALUES (?, ?, ?)
               ON CONFLICT (request) DO UPDATE SET url = excluded.url, asked_at = excluded.asked_at`,
              [request, url, at]
            );
            db.run(
              `DELETE FROM wanted WHERE asked_at < ? OR request NOT IN (
                SELECT request FROM wanted ORDER BY asked_at DESC, request LIMIT ?
              )`,
              [at - limits.wantedMs, limits.wanted]
            );
          })
          .immediate()
      );
    },
    wanted: () =>
      safely([], (db) =>
        db
          .query<{ request: string; url: string }, [number, number]>(
            "SELECT request, url FROM wanted WHERE asked_at >= ? ORDER BY asked_at DESC, request LIMIT ?"
          )
          .all(now() - limits.wantedMs, limits.wanted)
      ),
    close() {
      db?.close();
      db = undefined;
    },
  };
}
