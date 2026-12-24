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
type PopulationRow = { rowKey: string; host: string; session_id: string };
export type ActivityPointCache = Map<string, Map<string, PackedPoints>>;

export function loadActivityPoints(db: Database): ActivityPointCache {
  const cache: ActivityPointCache = new Map();
  for (const { host, session_id, ...entry } of db
    .query<Omit<PopulationRow, "rowKey"> & PackedPoints, []>(
      "SELECT host, session_id, origin, last_at, points FROM activity_index"
    )
    .iterate()) {
    let sessions = cache.get(host);
    if (!sessions) {
      sessions = new Map();
      cache.set(host, sessions);
    }
    sessions.set(session_id, entry);
  }
  return cache;
}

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
  // Keep population on the outside so SQLite seeks only the selected session keys.
  const selected = cache
    ? db
        .query<PopulationRow, Bindings>(`${base} SELECT rowKey, host, session_id FROM population`)
        .iterate(bindings)
    : db
        .query<{ rowKey: string } & PackedPoints, Bindings>(
          `${base}
        SELECT p.rowKey, a.origin, a.last_at, a.points FROM population p
        CROSS JOIN activity_index a USING (host, session_id)
        WHERE a.origin < $to AND a.last_at >= $from`
        )
        .iterate(bindings);
  const buckets = Math.ceil((to - from) / bucket);
  const rows = new Map<string, Uint32Array>();
  for (const row of selected) {
    const data = "points" in row ? row : cache?.get(row.host)?.get(row.session_id);
    if (!data || data.origin >= to || data.last_at < from) continue;
    const { rowKey } = row;
    const { origin, last_at, points } = data;
    const view = new DataView(points.buffer, points.byteOffset, points.byteLength);
    const size = pointSize(origin, last_at);
    const length = points.byteLength / size;
    const at =
      size === 4
        ? (i: number) => origin + view.getUint32(i * 4, true)
        : (i: number) => view.getFloat64(i * 8, true);
    const firstAtLeast = (value: number, start: number) => {
      let lo = start;
      let hi = length;
      while (lo < hi) {
        const mid = (lo + hi) >>> 1;
        if (at(mid) < value) lo = mid + 1;
        else hi = mid;
      }
      return lo;
    };
    let counts = rows.get(rowKey);
    // A session counts once per bucket, so jump past the rest of each bucket's points.
    for (let i = firstAtLeast(from, 0); i < length; ) {
      const point = at(i);
      if (point >= to) break;
      const index = Math.floor((point - from) / bucket);
      if (!counts) {
        counts = new Uint32Array(buckets);
        rows.set(rowKey, counts);
      }
      counts[index] = (counts[index] ?? 0) + 1;
      i = firstAtLeast(from + (index + 1) * bucket, i + 1);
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
