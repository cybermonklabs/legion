import type { Database } from "bun:sqlite";

type Bindings = Record<string, string | number | null>;
type ActivityBucket = { rowKey: string; bucket: number; count: number };

export const activityIndexMigrationSql = `
  CREATE TABLE activity_index (
    host TEXT NOT NULL, session_id TEXT NOT NULL,
    origin INTEGER NOT NULL, last_at INTEGER NOT NULL, points BLOB NOT NULL,
    PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT;
  CREATE INDEX activity_index_origin ON activity_index (origin);
`;

const maxOffset = 0xffff_ffff;

// Store offsets when they fit. Wider spans store absolute milliseconds, which are
// exact in Float64 for the safe integers used by the read model.
function pointSize(origin: number, last: number): 4 | 8 {
  return last - origin <= maxOffset ? 4 : 8;
}

export function publishActivityIndex(db: Database, full: boolean): void {
  if (full) db.run("DELETE FROM activity_index");
  const input = db.query<{ host: string; session_id: string; at: number | null }, []>(
    full
      ? "SELECT host, session_id, at FROM activity ORDER BY host, session_id, at"
      : // A rolling cut can prune old points without changing the session. Any
        // packed origin before the first surviving point needs to be rebuilt.
        `WITH affected AS MATERIALIZED (
          SELECT host, session_id FROM changed_sessions
          UNION SELECT host, session_id FROM stage_activity_boundary
          UNION
          SELECT host, session_id FROM activity_index
          WHERE origin < coalesce((SELECT min(at) FROM activity), 9223372036854775807)
        )
        SELECT p.host, p.session_id, a.at FROM affected p
        LEFT JOIN activity a USING (host, session_id)
        ORDER BY p.host, p.session_id, a.at`
  );
  const replace = db.query(
    `INSERT INTO activity_index (host, session_id, origin, last_at, points) VALUES (?, ?, ?, ?, ?)
    ON CONFLICT (host, session_id) DO UPDATE SET
      origin = excluded.origin, last_at = excluded.last_at, points = excluded.points`
  );
  const remove = db.query("DELETE FROM activity_index WHERE host = ? AND session_id = ?");
  const times: number[] = [];
  let host = "";
  let session = "";
  const writePoints = () => {
    const origin = times[0];
    const last = times.at(-1);
    if (origin === undefined || last === undefined) return;
    const size = pointSize(origin, last);
    const bytes = new Uint8Array(times.length * size);
    const points = new DataView(bytes.buffer);
    let byte = 0;
    for (const at of times) {
      if (size === 4) points.setUint32(byte, at - origin, true);
      else points.setFloat64(byte, at, true);
      byte += size;
    }
    replace.run(host, session, origin, last, bytes);
    times.length = 0;
  };

  for (const { host: nextHost, session_id: nextSession, at } of input.iterate()) {
    if (nextHost !== host || nextSession !== session) {
      if (times.length) writePoints();
      host = nextHost;
      session = nextSession;
    }
    if (at === null) remove.run(host, session);
    else times.push(at);
  }
  if (times.length) writePoints();
}

type PackedPoints = { origin: number; last_at: number; points: Uint8Array };
// `at[i] + base` is a point in milliseconds: offsets from the origin when they fit, else absolute.
type Points = { first: number; last: number; base: number; at: Uint32Array | Float64Array };
export type ActivityPointCache = Map<string, Map<string, Points>>;

// The packed points are little-endian, as are the typed arrays on every platform Bun supports.
function unpack({ origin, last_at, points }: PackedPoints): Points {
  const size = pointSize(origin, last_at);
  const aligned = points.byteOffset % size === 0 ? points : points.slice();
  const { buffer, byteOffset, byteLength } = aligned;
  return size === 4
    ? {
        first: origin,
        last: last_at,
        base: origin,
        at: new Uint32Array(buffer, byteOffset, byteLength / 4),
      }
    : {
        first: origin,
        last: last_at,
        base: 0,
        at: new Float64Array(buffer, byteOffset, byteLength / 8),
      };
}

export function loadActivityPoints(db: Database): ActivityPointCache {
  const cache: ActivityPointCache = new Map();
  for (const row of db
    .query<unknown, []>("SELECT host, session_id, origin, last_at, points FROM activity_index")
    .values() as [string, string, number, number, Uint8Array][]) {
    addPoints(cache, row);
  }
  return cache;
}

function addPoints(
  cache: ActivityPointCache,
  [host, session, origin, last_at, points]: [string, string, number, number, Uint8Array]
) {
  let sessions = cache.get(host);
  if (!sessions) {
    sessions = new Map();
    cache.set(host, sessions);
  }
  sessions.set(session, unpack({ origin, last_at, points }));
}

export type SliceLimits = {
  /** At most this many sessions. */
  sessions: number;
  /** Stop after the session that brings the slice's time to this many milliseconds. */
  budgetMs: number;
  /** The clock; `performance.now` unless a test drives it. */
  now?: () => number;
};

/**
 * Adds the sessions after `after` (in key order) to `cache` until the slice reaches either limit,
 * and returns the last key read, or null when no session is left. Rows are read one at a time, so
 * a slice stops within one session of its time budget, however large the sessions are. A caller
 * that reads a whole generation this way checks its generation in the same transaction as each
 * slice.
 */
export function loadActivityPointsSlice(
  db: Database,
  cache: ActivityPointCache,
  after: readonly [string, string] | null,
  { sessions, budgetMs, now = () => performance.now() }: SliceLimits
): [string, string] | null {
  const started = now();
  const rows =
    after === null
      ? db
          .query<unknown, [number]>(
            "SELECT host, session_id, origin, last_at, points FROM activity_index ORDER BY host, session_id LIMIT ?"
          )
          .iterate(sessions)
      : db
          .query<unknown, [string, string, number]>(
            "SELECT host, session_id, origin, last_at, points FROM activity_index WHERE (host, session_id) > (?, ?) ORDER BY host, session_id LIMIT ?"
          )
          .iterate(after[0], after[1], sessions);
  let read = 0;
  let last: [string, string] | null = null;
  for (const row of rows as Iterable<{
    host: string;
    session_id: string;
    origin: number;
    last_at: number;
    points: Uint8Array;
  }>) {
    addPoints(cache, [row.host, row.session_id, row.origin, row.last_at, row.points]);
    read++;
    last = [row.host, row.session_id];
    if (now() - started >= budgetMs) return last;
  }
  return read < sessions ? null : last;
}

// The first index at or after `start` whose stored value is at least `value`.
function firstAtLeast(at: Uint32Array | Float64Array, value: number, start: number) {
  let lo = start;
  let hi = at.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if ((at[mid] as number) < value) lo = mid + 1;
    else hi = mid;
  }
  return lo;
}

/**
 * Counts, per row and bucket, the sessions with a point inside one of their periods for that row.
 * `base` defines `population` with `rowKey, host, session_id, from_at, to_at`; a session may have
 * several periods in one row, and still counts once in each bucket.
 */
export function readIndexedActivity(
  db: Database,
  base: string,
  bindings: Bindings,
  cache?: ActivityPointCache
): ActivityBucket[] {
  const { from, to, bucket } = bindings;
  if (
    typeof from !== "number" ||
    typeof to !== "number" ||
    typeof bucket !== "number" ||
    !Number.isSafeInteger(from) ||
    !Number.isSafeInteger(to) ||
    !Number.isSafeInteger(bucket) ||
    to <= from ||
    bucket <= 0
  ) {
    throw new RangeError("Invalid activity bucket window.");
  }
  const periods = db
    .query<unknown, Bindings>(
      `${base} SELECT rowKey, host, session_id, max(from_at, $from), min(to_at, $to) FROM population
      WHERE from_at < $to AND to_at > $from ORDER BY rowKey, host, session_id, 4`
    )
    .values(bindings) as [string, string, string, number, number][];
  const packed = db.query<PackedPoints, [string, string]>(
    "SELECT origin, last_at, points FROM activity_index WHERE host = ? AND session_id = ?"
  );
  const pointsOf = (host: string, session: string) => {
    if (cache) return cache.get(host)?.get(session);
    const row = packed.get(host, session);
    return row === null ? undefined : unpack(row);
  };
  const buckets = Math.ceil((to - from) / bucket);
  const rows = new Map<string, Uint32Array>();
  let row: string | undefined;
  let host: string | undefined;
  let session: string | undefined;
  let data: Points | undefined;
  // The last bucket already counted for the current session in the current row.
  let counted = -1;
  for (const [rowKey, nextHost, nextSession, lo, hi] of periods) {
    if (rowKey !== row || nextHost !== host || nextSession !== session) {
      [row, host, session] = [rowKey, nextHost, nextSession];
      data = pointsOf(nextHost, nextSession);
      counted = -1;
    }
    if (!data || data.first >= hi || data.last < lo) continue;
    const { base: zero, at } = data;
    let counts = rows.get(rowKey);
    // Jump past the rest of each counted bucket's points.
    const start = Math.max(lo, from + (counted + 1) * bucket);
    for (let i = firstAtLeast(at, start - zero, 0); i < at.length; ) {
      const point = (at[i] as number) + zero;
      if (point >= hi) break;
      const index = Math.floor((point - from) / bucket);
      if (!counts) {
        counts = new Uint32Array(buckets);
        rows.set(rowKey, counts);
      }
      counts[index] = (counts[index] ?? 0) + 1;
      counted = index;
      i = firstAtLeast(at, from + (index + 1) * bucket - zero, i + 1);
    }
  }
  const result: ActivityBucket[] = [];
  for (const [rowKey, counts] of [...rows].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))) {
    counts.forEach((count, index) => {
      if (count > 0) result.push({ rowKey, bucket: index, count });
    });
  }
  return result;
}
