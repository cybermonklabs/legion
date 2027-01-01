import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { ClassifiedInterval, Sources, TranscriptSpan } from "../sources/types";
import { migratedModelImage, openModel } from "./index";
import {
  readWork,
  verifiedWorkCoverage,
  workHourMs,
  workHourRows,
  workIncomplete,
  workWithin,
} from "./work-sums";

const H = workHourMs;
const origin = Date.UTC(2026, 11, 23);
const signal = () => new AbortController().signal;
// The migration row runs migrations on a SQLite file, so a busy shared disk would set its time.
const temp = temporaryDirectories("activity-work-sums", {
  root: memoryRoot({ need: 2 * 1024 * 1024 }),
});
const population = `WITH RECURSIVE population(rowKey, host, session_id, from_at, to_at) AS (
  SELECT DISTINCT json_extract(value, '$[0]'), json_extract(value, '$[1]'), json_extract(value, '$[2]'),
    json_extract(value, '$[3]'), json_extract(value, '$[4]')
  FROM json_each($rows)
)`;
type Member =
  | [rowKey: string, host: string, sessionId: string]
  | [rowKey: string, host: string, sessionId: string, from: number, to: number | null];
type Totals = Record<string, number>;
type Gap = { host: string; sessionId: string; from: number; to: number; state: string };

function random(seed: number) {
  let state = seed >>> 0;
  return (lo: number, hi: number) => {
    state = (state + 0x6d2b79f5) >>> 0;
    let x = Math.imul(state ^ (state >>> 15), 1 | state);
    x = (x + Math.imul(x ^ (x >>> 7), 61 | x)) ^ x;
    return lo + Math.floor((((x ^ (x >>> 14)) >>> 0) / 4294967296) * (hi - lo));
  };
}

// A session's whole classifier result; the fake source returns only the part inside the window.
type Session = { host: string; sessionId: string; intervals: ClassifiedInterval[] };

function inWindow(session: Session, from: number, to: number) {
  return session.intervals.filter((i) => i.from < to && i.to > from);
}

function sources(
  groups: () => Session[],
  spans: () => TranscriptSpan[],
  through: number,
  changed: () => { host: string; sessionId: string }[] = () => []
): Sources {
  const keys = () => {
    const all = new Map<string, { host: string; sessionId: string }>();
    for (const { host, sessionId } of [...groups(), ...spans()])
      all.set(`${host}\u0000${sessionId}`, { host, sessionId });
    return [...all.values()];
  };
  return {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {
      for (const { host, sessionId } of keys())
        yield {
          issueKey: "DEMO-1",
          host,
          sessionId,
          title: null,
          role: null,
          startedAt: origin,
          endedAt: null,
          evidence: ["title"],
        };
    },
    async *activity() {},
    async *intervals(cut) {
      const wanted =
        cut.sessions && new Set(cut.sessions.map((s) => `${s.host}\u0000${s.sessionId}`));
      for (const group of groups()) {
        const intervals = inWindow(group, cut.from, cut.to);
        if (
          intervals.length === 0 ||
          (wanted && !wanted.has(`${group.host}\u0000${group.sessionId}`))
        )
          continue;
        const classified = {
          from: Math.min(...group.intervals.map((i) => i.from)),
          to: Math.max(...group.intervals.map((i) => i.to)),
        };
        yield { host: group.host, sessionId: group.sessionId, classified, intervals };
      }
    },
    async *transcriptSpans(cut) {
      const wanted =
        cut.sessions && new Set(cut.sessions.map((s) => `${s.host}\u0000${s.sessionId}`));
      for (const span of spans())
        if (!wanted || wanted.has(`${span.host}\u0000${span.sessionId}`)) yield span;
    },
    async *intervalRevisions() {
      for (const group of groups())
        yield {
          host: group.host,
          sessionId: group.sessionId,
          revision: group.intervals[0]?.revision ?? "1",
          certified: true,
        };
    },
    async *changedSessions() {
      yield* changed();
    },
    async *markers() {},
    async coverage() {
      return [...new Set(keys().map(({ host }) => host))].map((host) => ({
        source: "transcripts",
        host,
        through,
        state: "complete" as const,
        detail: null,
      }));
    },
    async transcript() {
      return [];
    },
  };
}

// An independent SQL derivation of the gaps. The classifier bounds span the whole result.
function oracleGaps(groups: Session[], spans: TranscriptSpan[], from: number, to: number) {
  using db = new Database(":memory:");
  db.run("CREATE TABLE stage_spans (host TEXT, session_id TEXT, start_at INTEGER, end_at INTEGER)");
  db.run(
    "CREATE TABLE stage_intervals (host TEXT, session_id TEXT, start_at INTEGER, end_at INTEGER)"
  );
  db.run("CREATE TABLE stage_bounds (host TEXT, session_id TEXT, first INTEGER, last INTEGER)");
  for (const s of spans)
    db.run("INSERT INTO stage_spans VALUES (?, ?, ?, ?)", [s.host, s.sessionId, s.from, s.to]);
  for (const g of groups) {
    const read = inWindow(g, from, to);
    if (read.length === 0) continue;
    db.run("INSERT INTO stage_bounds VALUES (?, ?, ?, ?)", [
      g.host,
      g.sessionId,
      Math.min(...g.intervals.map((i) => i.from)),
      Math.max(...g.intervals.map((i) => i.to)),
    ]);
    for (const i of read)
      db.run("INSERT INTO stage_intervals VALUES (?, ?, ?, ?)", [
        g.host,
        g.sessionId,
        i.from,
        i.to,
      ]);
  }
  return db
    .query<Gap, [number, number]>(`
    WITH spans AS (
      SELECT host, session_id, max(start_at, ?1) AS lo, min(end_at, ?2) AS hi FROM stage_spans
      WHERE start_at < ?2 AND end_at > ?1
    ), ranges AS (
      SELECT s.host, s.session_id, max(s.lo, i.start_at) AS lo, min(s.hi, i.end_at) AS hi
      FROM spans s JOIN stage_intervals i USING (host, session_id)
      WHERE i.start_at < s.hi AND i.end_at > s.lo
      UNION ALL SELECT host, session_id, lo, lo FROM spans
      UNION ALL SELECT host, session_id, hi, hi FROM spans
    ), gaps AS (
      SELECT r.host, r.session_id, r.lo, max(r.hi) OVER (
        PARTITION BY r.host, r.session_id ORDER BY r.lo, r.hi
        ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING
      ) AS previous_end, b.first, b.last
      FROM ranges r LEFT JOIN stage_bounds b USING (host, session_id)
    )
    SELECT host, session_id AS sessionId, previous_end AS "from", lo AS "to",
      CASE WHEN previous_end > first AND lo < last
        THEN 'residual_gap' ELSE 'outside_classifier' END AS state
    FROM gaps WHERE previous_end < lo`)
    .all(from, to);
}

// Clip every raw interval, classified or gap, to the window and the session frontier. The sessions,
// their raw intervals and each row's merged periods do not depend on the window, so they are built
// once and each window only clips.
function bruteForce(
  groups: Session[],
  gaps: Gap[],
  members: Member[],
  refresh: { from: number; to: number },
  through: number
): (from: number, to: number) => Totals {
  const certified = new Set(
    groups
      .filter((g) => inWindow(g, refresh.from, refresh.to).length > 0)
      .map((g) => `${g.host}\u0000${g.sessionId}`)
  );
  // Each session's raw intervals, in the order of the whole list.
  const raw = new Map<string, { from: number; to: number; state: string; tag: string }[]>();
  for (const i of [
    ...groups.flatMap((g) =>
      g.intervals.map((i) => ({ host: g.host, sessionId: g.sessionId, ...i, tag: i.classifier }))
    ),
    ...gaps.map((g) => ({ ...g, tag: "" })),
  ]) {
    const key = `${i.host}\u0000${i.sessionId}`;
    const list = raw.get(key);
    if (list === undefined) raw.set(key, [i]);
    else list.push(i);
  }
  // One session's periods in one row merge, so overlapping periods count once.
  const periods = new Map<
    string,
    { rowKey: string; host: string; sessionId: string; spans: number[][] }
  >();
  for (const [rowKey, host, sessionId, start, end] of members) {
    if (!certified.has(`${host}\u0000${sessionId}`)) continue;
    const member = `${rowKey}\u0000${host}\u0000${sessionId}`;
    const entry = periods.get(member) ?? { rowKey, host, sessionId, spans: [] };
    entry.spans.push([start ?? Number.NEGATIVE_INFINITY, end ?? Number.POSITIVE_INFINITY]);
    periods.set(member, entry);
  }
  const rows = [...periods.values()].map(({ rowKey, host, sessionId, spans }) => {
    spans.sort((a, b) => (a[0] as number) - (b[0] as number));
    const merged: number[][] = [];
    for (const [a, b] of spans as [number, number][]) {
      const last = merged.at(-1);
      if (last && a <= (last[1] as number)) last[1] = Math.max(last[1] as number, b);
      else merged.push([a, b]);
    }
    return { rowKey, raw: raw.get(`${host}\u0000${sessionId}`) ?? [], merged };
  });
  return (from, to) => {
    const measuredTo = Math.min(to, through);
    const totals: Totals = {};
    if (measuredTo <= from) return totals;
    for (const { rowKey, raw, merged } of rows)
      for (const i of raw)
        for (const [a, b] of merged as [number, number][]) {
          const ms = Math.min(i.to, measuredTo, b) - Math.max(i.from, refresh.from, from, a);
          if (ms <= 0) continue;
          const key = `${rowKey}|${i.state}|${i.tag}`;
          totals[key] = (totals[key] ?? 0) + ms;
        }
    return totals;
  };
}

function read(db: Database, members: Member[], from: number, to: number): Totals {
  const totals: Totals = {};
  for (const row of readWork(db, population, { from, to, rows: JSON.stringify(members) }))
    totals[`${row.rowKey}|${row.state}|${row.classifier ?? ""}`] = row.ms;
  return totals;
}

function scenario(seed: number) {
  const draw = random(seed);
  const groups: Session[] = [];
  const spans: TranscriptSpan[] = [];
  for (const host of ["host-a", "host-b"])
    for (let s = 0; s < 4; s++) {
      const sessionId = `session-${s}`;
      const intervals = [];
      const count = draw(0, 40);
      for (let n = 0; n < count; n++) {
        // Snap some edges to an hour so boundary handling is exercised, not just interiors.
        const start = draw(0, 4) === 0 ? origin + draw(-2, 30) * H : origin + draw(-2 * H, 30 * H);
        const length = draw(0, 3) === 0 ? draw(1, 50) : draw(1, 5 * H);
        intervals.push({
          from: start,
          to: start + length,
          state: ["model", "tool_work", "stalled"][draw(0, 3)] as string,
          classifier: ["c1", "c2"][draw(0, 2)] as string,
          revision: "1",
        });
      }
      groups.push({ host, sessionId, intervals });
      if (draw(0, 5) > 0) {
        const lo = Math.min(origin + 30 * H, ...intervals.map((i) => i.from)) - draw(0, 2 * H);
        const hi = Math.max(lo + 1, ...intervals.map((i) => i.to)) + draw(0, 2 * H);
        spans.push({ host, sessionId, from: lo + draw(0, 3) * draw(0, 3 * H), to: hi });
      }
    }
  const periodStart = () => origin + draw(-3 * H, 26 * H);
  const members: Member[] = [
    ...groups.map(({ host, sessionId }): Member => ["all", host, sessionId]),
    ["host-a only", "host-a", "session-1"],
    ["host-a only", "host-a", "session-1"],
    ["host-a only", "host-a", "session-2"],
    // Tied periods, some overlapping in one session and one open-ended, must count once.
    ...groups.flatMap(({ host, sessionId }): Member[] => {
      const start = periodStart();
      const second = start + draw(-2 * H, 4 * H);
      return [
        ["tied", host, sessionId, start, start + draw(1, 6 * H)],
        ["tied", host, sessionId, second, draw(0, 3) === 0 ? null : second + draw(1, 3 * H)],
      ];
    }),
  ];
  return { draw, groups, spans, members };
}

function windows(draw: (lo: number, hi: number) => number, lo: number, hi: number) {
  const result: [number, number][] = [
    [lo, hi],
    [Math.ceil(lo / H) * H, Math.floor(hi / H) * H],
    [lo + 17, lo + 18],
  ];
  for (let n = 0; n < 120; n++) {
    const a = draw(0, 4) === 0 ? Math.ceil(draw(lo, hi) / H) * H : draw(lo, hi);
    const b = draw(0, 4) === 0 ? Math.floor(draw(a + 1, hi + 1) / H) * H : draw(a + 1, hi + 1);
    if (a < b && b <= hi) result.push([a, b]);
  }
  return result;
}

test.each([1, 2, 3, 4, 5, 6])(
  "work sums equal clipped raw intervals and an independent gap derivation for any window (seed %i)",
  async (seed) => {
    const { draw, groups, spans, members } = scenario(seed);
    const range = { from: origin, to: origin + 24 * H, observedAt: origin + 24 * H };
    const through = origin + 20 * H + 123;
    const model = openModel(":memory:");
    try {
      await model.refresh(
        sources(
          () => groups,
          () => spans,
          through
        ),
        range,
        signal()
      );
      const expectedIn = bruteForce(
        groups,
        oracleGaps(groups, spans, range.from, range.to),
        members,
        range,
        through
      );
      let compared = 0;
      for (const [from, to] of windows(draw, range.from, range.to)) {
        const expected = expectedIn(from, to);
        expect(read(model.db, members, from, to)).toEqual(expected);
        compared += Object.keys(expected).length;
      }
      expect(compared).toBeGreaterThan(100);
    } finally {
      model.close();
    }
  }
);

test("an incremental publish matches a full rebuild at the same cut", async () => {
  const { draw, groups, spans, members } = scenario(11);
  const first = { from: origin, to: origin + 24 * H, observedAt: origin + 24 * H };
  const second = { from: origin + 5 * H + 17, to: origin + 30 * H, observedAt: origin + 30 * H };
  const through = origin + 28 * H;
  // Unchanged sessions have no source rows after the first cut.
  const before = groups.map((g) => ({
    ...g,
    intervals: g.intervals
      .filter((i) => i.from < first.to)
      .map((i) => ({ ...i, to: Math.min(i.to, first.to) })),
  }));
  const beforeSpans = spans.map((s) => ({ ...s, to: Math.min(s.to, first.to) }));
  const changed = { host: "host-b", sessionId: "session-1" };
  const isChanged = (s: { host: string; sessionId: string }) =>
    s.host === changed.host && s.sessionId === changed.sessionId;
  const after = before.map((g) =>
    isChanged(g)
      ? {
          ...g,
          intervals: [
            {
              from: origin + 23 * H,
              to: origin + 29 * H + 5,
              state: "stalled",
              classifier: "c3",
              revision: "2",
            },
          ],
        }
      : g
  );
  const afterSpans = [
    ...beforeSpans.filter((s) => !isChanged(s)),
    { ...changed, from: origin + 22 * H, to: origin + 29 * H + 9 },
  ];
  let current = before;
  let currentSpans = beforeSpans;
  const incremental = openModel(":memory:");
  const full = openModel(":memory:");
  try {
    const data = sources(
      () => current,
      () => currentSpans,
      through,
      () => [changed]
    );
    await incremental.refresh(data, first, signal());
    expect(incremental.hasCertifiedGeneration()).toBe(true);
    current = after;
    currentSpans = afterSpans;
    await incremental.refresh(data, second, signal());
    await full.refresh(
      sources(
        () => after,
        () => afterSpans,
        through
      ),
      second,
      signal()
    );
    expect(
      incremental.db
        .query("SELECT count(*) AS n FROM work_hours WHERE hour + ? <= ?")
        .get(H, second.from)
    ).toEqual({ n: 0 });
    for (const [from, to] of windows(draw, second.from, second.to))
      expect(read(incremental.db, members, from, to)).toEqual(read(full.db, members, from, to));
    expect(read(incremental.db, members, second.from, second.to)).toHaveProperty(
      "all|stalled|c3",
      through - (origin + 23 * H)
    );
  } finally {
    incremental.close();
    full.close();
  }
});

test("a gap at a window edge is residual when the classifier covered time beyond that edge", async () => {
  const interval = (from: number, to: number) => ({
    from: origin + from * H,
    to: origin + to * H,
    state: "model",
    classifier: "c1",
    revision: "1",
  });
  const session = { host: "host-a", sessionId: "edges" };
  const spans = [{ ...session, from: origin - 3 * H, to: origin + 32 * H }];
  const window = { from: origin, to: origin + 24 * H, observedAt: origin + 24 * H };
  async function parts(intervals: ClassifiedInterval[]) {
    const model = openModel(":memory:");
    try {
      await model.refresh(
        sources(
          () => [{ ...session, intervals }],
          () => spans,
          window.to
        ),
        window,
        signal()
      );
      return read(model.db, [["x", session.host, session.sessionId]], window.from, window.to);
    } finally {
      model.close();
    }
  }
  expect(await parts([interval(-2, -1), interval(2, 3), interval(30, 31)])).toEqual({
    "x|model|c1": H,
    "x|residual_gap|": 23 * H,
  });
  // Without results outside the window, the same gaps lie before and after the classifier.
  expect(await parts([interval(2, 3)])).toEqual({
    "x|model|c1": H,
    "x|outside_classifier|": 23 * H,
  });
});

test("an hour that one interval covers stores no change list, and a read decodes only edges", async () => {
  const groups = [
    {
      host: "host-a",
      sessionId: "long",
      intervals: [
        {
          from: origin + 30 * 60_000,
          to: origin + 3 * H,
          state: "model",
          classifier: "c1",
          revision: "1",
        },
      ],
    },
  ];
  const model = openModel(":memory:");
  try {
    await model.refresh(
      sources(
        () => groups,
        () => [],
        origin + 4 * H
      ),
      { from: origin, to: origin + 4 * H, observedAt: origin + 4 * H },
      signal()
    );
    const rows = model.db
      .query<{ hour: number; ms: number; slope: number; edges: Uint8Array | null }, []>(
        "SELECT hour, ms, slope, edges FROM work_hours ORDER BY hour"
      )
      .all();
    expect(
      rows.map(({ hour, ms, slope, edges }) => [hour - origin, ms, slope, edges === null])
    ).toEqual([
      [0, 30 * 60_000, 0, false],
      [H, H, 1, true],
      [2 * H, H, 1, true],
    ]);
    const [edge] = rows;
    if (!edge) throw new Error("No first hour.");
    expect(workWithin(edge.slope, edge.edges, H)).toBe(edge.ms);
    expect(workWithin(edge.slope, edge.edges, 45 * 60_000)).toBe(15 * 60_000);
    const members: Member[] = [["x", "host-a", "long"]];
    expect(read(model.db, members, origin + 45 * 60_000, origin + 2 * H)).toEqual({
      "x|model|c1": 15 * 60_000 + H,
    });
    // A corrupted change list must move the edge total, or the decode is not being read.
    const corrupt = Uint8Array.from(edge.edges ?? []);
    corrupt[corrupt.length - 1] = 2;
    model.db.run("UPDATE work_hours SET edges = ? WHERE hour = ?", [corrupt, origin]);
    expect(read(model.db, members, origin + 45 * 60_000, origin + 2 * H)).toEqual({
      "x|model|c1": 30 * 60_000 + H,
    });
    expect(read(model.db, members, origin + H, origin + 2 * H)).toEqual({ "x|model|c1": H });
  } finally {
    model.close();
  }
});

test("a publish clears the tables and proof column an earlier artifact reads", async () => {
  const groups = [
    {
      host: "host-a",
      sessionId: "s",
      intervals: [
        { from: origin, to: origin + H, state: "model", classifier: "c1", revision: "1" },
      ],
    },
  ];
  const model = openModel(":memory:");
  try {
    model.db.run("INSERT INTO intervals VALUES ('host-a', 's', ?, ?, 'model', 'c1')", [
      origin,
      origin + 5,
    ]);
    model.db.run("UPDATE generation SET id = 'old', certified_generation_id = 'old'");
    const { id } = await model.refresh(
      sources(
        () => groups,
        () => [],
        origin + 2 * H
      ),
      { from: origin, to: origin + 2 * H, observedAt: origin + 2 * H },
      signal()
    );
    expect(
      model.db
        .query(
          "SELECT certified_generation_id AS old, work_sums_generation_id AS sums FROM generation"
        )
        .get()
    ).toEqual({ old: null, sums: id });
    for (const table of [
      "intervals",
      "outside_intervals",
      "work_index_prefix",
      "work_index_states",
    ])
      expect(model.db.query(`SELECT count(*) AS n FROM ${table}`).get()).toEqual({ n: 0 });
  } finally {
    model.close();
  }
});

test("the work-sums migration leaves an earlier reader no certified raw rows to read as zero", async () => {
  const path = join(await temp(), "earlier.sqlite");
  // The file starts as the database every migration gives, without running them here.
  writeFileSync(path, migratedModelImage());
  // Return the file to its state before core.012: an earlier writer's certified raw rows.
  using earlier = new Database(path, { strict: true });
  earlier.exec(`
    DELETE FROM schema_migrations WHERE id = 'core.012';
    DROP TABLE work_hours;
    ALTER TABLE generation DROP COLUMN work_sums_generation_id;
    UPDATE generation SET id = 'earlier', certified_generation_id = 'earlier';
    INSERT INTO intervals VALUES ('host-a', 's', 0, 10, 'model', 'c1');
    INSERT INTO work_index_states VALUES ('host-a', 's', 'model', 'c1', 0, 10, 10);
  `);
  earlier.close();
  const model = openModel(path);
  try {
    expect(
      model.db
        .query(
          "SELECT id, certified_generation_id AS proof, work_sums_generation_id AS sums FROM generation"
        )
        .get()
    ).toEqual({ id: "earlier", proof: null, sums: null });
    expect(model.db.query("SELECT count(*) AS n FROM intervals").get()).toEqual({ n: 0 });
    expect(model.db.query("SELECT count(*) AS n FROM work_index_states").get()).toEqual({ n: 0 });
    expect(model.hasCertifiedGeneration()).toBe(false);
  } finally {
    model.close();
  }
});

test("the work read seeks each selected session's hours instead of scanning by hour", () => {
  const model = openModel(":memory:");
  try {
    // A population drawn from memberships, as Timeline's is, made SQLite prefer the hour index.
    const base = `WITH RECURSIVE scoped AS (SELECT issue_key FROM issues WHERE project = $project),
      population AS (SELECT m.issue_key AS rowKey, host, session_id, started_at AS from_at,
        ended_at AS to_at FROM memberships m JOIN scoped USING (issue_key))`;
    const reads = model.db
      .query<{ detail: string }, Record<string, number | string>>(
        `EXPLAIN QUERY PLAN ${base}${workHourRows}`
      )
      .all({ from: origin, to: origin + H, project: "DEMO" })
      .map(({ detail }) => detail)
      .filter((detail) => /\bw\b/.test(detail));
    expect(reads).toHaveLength(1);
    for (const detail of reads)
      expect(detail).toMatch(/USING PRIMARY KEY \(host=\? AND session_id=\? AND hour/);
  } finally {
    model.close();
  }
});

test("the coverage read seeks each selected session's certificate without an automatic index", () => {
  const model = openModel(":memory:");
  try {
    model.db.exec(`
      PRAGMA automatic_index = OFF;
      UPDATE generation SET id = 'saved', work_sums_generation_id = 'saved';
      INSERT INTO memberships VALUES
        ('DEMO-1', 'a', 'same', NULL, NULL, 10, 90, '["title"]'),
        ('DEMO-1', 'b', 'same', NULL, NULL, 10, 90, '["title"]');
      INSERT INTO session_work_coverage VALUES ('a', 'same', 100), ('b', 'same', 100);
      INSERT INTO session_work_history VALUES
        ('saved', 'a', 'same', 25, 100, 0, '1', '1'),
        ('older', 'b', 'same', 25, 100, 0, '1', '1');
      INSERT INTO session_spans VALUES ('a', 'same', 10, 90), ('b', 'same', 10, 90);
    `);
    const sql = `WITH ${verifiedWorkCoverage}, present AS (
      SELECT DISTINCT host, session_id FROM memberships
    )
    SELECT count(*) AS sessions, count(*) FILTER (WHERE ${workIncomplete}) AS incomplete
    FROM present p LEFT JOIN verified_work_coverage w USING (host, session_id)
    LEFT JOIN session_spans s USING (host, session_id)`;
    const window = { from: 10, to: 90 };
    expect(model.db.query(sql).get(window)).toEqual({ sessions: 2, incomplete: 1 });
    const plan = model.db
      .query<{ detail: string }, typeof window>(`EXPLAIN QUERY PLAN ${sql}`)
      .all(window)
      .map(({ detail }) => detail)
      .join("\n");
    expect(plan).toMatch(
      /SEARCH .*USING INDEX sqlite_autoindex_session_work_coverage_1 \(host=\? AND session_id=\?\) LEFT-JOIN/
    );
    expect(plan.match(/SEARCH h USING PRIMARY KEY \(host=\? AND session_id=\?\)/g)).toHaveLength(1);
  } finally {
    model.close();
  }
});
