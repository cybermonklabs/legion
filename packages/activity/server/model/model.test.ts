import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { mkdtempSync, statSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { firstGenerationWatch } from "../first-generation";
import type { Sources } from "../sources/types";
import { loadActivityPointsSlice } from "./activity-index";
import {
  forgetMemoryImages,
  type Model,
  migrate,
  openModel,
  openReadModel,
  type RefreshStep,
  surfacePreparation,
} from "./index";
import { belongingPeriods, StaleSessionSpansError, sessionSpans } from "./session-spans";
import { readWork, type Work } from "./work-sums";

const first = { from: 0, to: 100, observedAt: 200 };
const second = { from: 20, to: 120, observedAt: 300 };
const signal = () => new AbortController().signal;

function source(gate?: Promise<void>): Sources {
  return {
    async *issues() {
      await gate;
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
}

test("runs registered migrations once, rolls back a failing migration, and preserves the database", () => {
  using db = new Database(":memory:");
  const migrations = [{ id: "timeline.001", sql: "CREATE TABLE extension (value INTEGER)" }];
  migrate(db, migrations);
  db.run("INSERT INTO extension VALUES (9)");
  migrate(db, migrations);
  expect(db.query("SELECT value FROM extension").get()).toEqual({ value: 9 });
  expect(() =>
    migrate(db, [
      { id: "timeline.002", sql: "CREATE TABLE bad (value); INSERT INTO missing VALUES (1)" },
    ])
  ).toThrow();
  expect(db.query("SELECT name FROM sqlite_schema WHERE name = 'bad'").get()).toBeNull();
  migrate(db, [{ id: "timeline.002", sql: "CREATE TABLE bad (value)" }]);
  expect(db.query("SELECT name FROM sqlite_schema WHERE name = 'bad'").get()).toEqual({
    name: "bad",
  });
});

test("keeps the old generation available during fetch, and publishes it without a surface whose write fails", async () => {
  const model = openModel(":memory:", [
    { id: "timeline.001", sql: "CREATE TABLE extension (generation TEXT)" },
  ]);
  const release = Promise.withResolvers<void>();
  const prepared = Promise.withResolvers<void>();
  const step: RefreshStep = {
    surface: "extension",
    async prepare() {
      return (db, generation) => {
        db.run("INSERT INTO extension VALUES (?)", [generation]);
        return undefined;
      };
    },
  };
  try {
    const before = await model.refresh(source(), first, signal(), [step]);
    expect(model.db.query("SELECT generation FROM extension").all()).toEqual([
      { generation: before.id },
    ]);
    const nextSource = source();
    nextSource.issues = async function* () {
      prepared.resolve();
      await release.promise;
      yield { key: "DEMO-2", project: "DEMO", title: null, status: null, ancestors: [] };
    };
    const broken: RefreshStep = {
      surface: "broken",
      async prepare(cut) {
        expect(cut.previous).toBe(200);
        return (db, generation) => {
          db.run("INSERT INTO extension VALUES (?)", [generation]);
          throw new Error("forced rollback");
        };
      },
    };
    const next = model.refresh(nextSource, second, signal(), [step, broken]);
    await prepared.promise;
    let entered = false;
    const overlapping = source();
    const readIssues = overlapping.issues;
    overlapping.issues = (cut, readSignal) => {
      entered = true;
      return readIssues(cut, readSignal);
    };
    await expect(model.refresh(overlapping, second, signal())).rejects.toThrow(
      "already in progress"
    );
    expect(entered).toBe(false);
    expect(model.current()).toEqual(before);
    expect(model.db.query("SELECT issue_key FROM issues").all()).toEqual([{ issue_key: "DEMO-1" }]);
    release.resolve();
    // The broken surface's write is rolled back to its savepoint; the core and the other surface
    // publish.
    const published = await next;
    expect(model.current()).toEqual(published);
    expect(published.id).not.toBe(before.id);
    expect(published.refreshError).toBeNull();
    expect(model.db.query("SELECT issue_key FROM issues").all()).toEqual([{ issue_key: "DEMO-2" }]);
    expect(model.db.query("SELECT generation FROM extension ORDER BY rowid").all()).toEqual([
      { generation: before.id },
      { generation: published.id },
    ]);
    expect(surfacePreparation(model.db, "broken")).toMatchObject({
      generation: null,
      reason: "its write failed",
    });
    const after = await model.refresh(nextSource, second, signal(), [step]);
    expect(after.id).not.toBe(published.id);
    expect(model.db.query("SELECT generation FROM extension ORDER BY rowid").all()).toEqual([
      { generation: before.id },
      { generation: published.id },
      { generation: after.id },
    ]);
  } finally {
    model.close();
  }
});

test("replaces changed session rows, retains unchanged pairs, and prunes expired rows", async () => {
  const model = openModel(":memory:");
  const input = source();
  input.memberships = async function* () {
    for (const host of ["a", "b"])
      yield {
        issueKey: "DEMO-1",
        host,
        sessionId: "same",
        title: null,
        role: null,
        startedAt: 0,
        endedAt: 90,
        evidence: ["title"],
      };
  };
  input.activity = async function* (cut) {
    if (!cut.sessions) {
      yield { host: "a", sessionId: "same", at: 40, count: 2 };
      yield { host: "a", sessionId: "same", at: 50, count: 3 };
      yield { host: "b", sessionId: "same", at: 40, count: 4 };
      yield { host: "b", sessionId: "old", at: 10, count: 1 };
    } else {
      expect(cut.sessions).toEqual([{ host: "a", sessionId: "same" }]);
      yield { host: "a", sessionId: "same", at: 40, count: 6 };
    }
  };
  input.changedSessions = async function* (cut) {
    expect(cut).toMatchObject({ previous: 100, previousTo: 100, observedAt: 450 });
    yield { host: "a", sessionId: "same" };
    yield { host: "c", sessionId: "unlinked" };
  };
  input.markers = async function* (cut) {
    const marker = {
      issueKey: "DEMO-1",
      at: 40,
      kind: "compaction",
      label: "Recorded compaction",
      href: null,
    };
    if (cut.sessions) {
      expect(cut.sessions).toEqual([{ host: "a", sessionId: "same" }]);
      yield { ...marker, id: "new-a", host: "a", sessionId: "same" };
    } else {
      yield { ...marker, id: "old-a", host: "a", sessionId: "same" };
      yield { ...marker, id: "unchanged-b", host: "b", sessionId: "same" };
      yield { ...marker, id: "expired-b", host: "b", sessionId: "same", at: 10 };
    }
    yield { ...marker, kind: "comment", id: cut.sessions ? "new-issue" : "old-issue" };
  };
  try {
    await model.refresh(input, first, signal());
    await model.refresh(input, second, signal(), [], { now: () => 450 });
    expect(model.db.query("SELECT * FROM activity ORDER BY host, session_id, at").all()).toEqual([
      { host: "a", session_id: "same", at: 40, count: 6 },
      { host: "b", session_id: "same", at: 40, count: 4 },
    ]);
    expect(model.db.query("SELECT id FROM markers ORDER BY id").all()).toEqual([
      { id: "new-a" },
      { id: "new-issue" },
      { id: "unchanged-b" },
    ]);
  } finally {
    model.close();
  }
});

test("refreshes the first partial activity minute for an unchanged member", async () => {
  const incremental = openModel(":memory:");
  const full = openModel(":memory:");
  const key = { host: "fixture-host", sessionId: "fixture-session" };
  const minute = Date.UTC(2026, 0, 1);
  const window = 48 * 60 * 60_000;
  const before = { from: minute + 20_000, to: minute + window + 20_000 };
  const after = { from: minute + 40_000, to: minute + window + 40_000 };
  const watch = firstGenerationWatch();
  const stages: { operation: string; detail: string; progress: number }[] = [];
  let changeReads = 0;
  const activityReads: { from: number; to: number; progressDetail: string }[] = [];
  const input: Sources = {
    ...source(),
    async *memberships() {
      yield {
        ...key,
        issueKey: "DEMO-1",
        title: null,
        role: null,
        startedAt: minute + 25_000,
        endedAt: minute + 55_000,
        evidence: ["title"],
      };
    },
    async *transcriptSpans() {
      yield { ...key, from: minute + 25_000, to: minute + 55_000 };
    },
    async *activity(cut) {
      activityReads.push({ from: cut.from, to: cut.to, progressDetail: watch.building().detail });
      if (
        (cut.observedAt ?? cut.to) <= minute + 55_000 ||
        (cut.sessions &&
          !cut.sessions.some(
            (session) => session.host === key.host && session.sessionId === key.sessionId
          ))
      )
        return;
      const events = [25_000, 45_000, 50_000].filter(
        (at) => cut.from <= minute + at && minute + at < cut.to
      );
      const first = events[0];
      const last = events.at(-1);
      if (first === undefined || last === undefined) return;
      yield { ...key, at: minute + first, count: Math.max(1, events.length - 1) };
      if (first !== last) yield { ...key, at: minute + last, count: 1 };
    },
    async *intervalRevisions() {
      yield { ...key, revision: "1", certified: true };
    },
    async *changedSessions() {
      changeReads++;
      yield* [];
    },
  };
  const points = "SELECT at, count FROM activity ORDER BY at";
  const index = "SELECT origin, last_at, points FROM activity_index";
  try {
    await incremental.refresh(input, { ...before, observedAt: before.to }, signal());
    expect(incremental.db.query(points).all()).toEqual([
      { at: minute + 25_000, count: 2 },
      { at: minute + 50_000, count: 1 },
    ]);
    await full.refresh(input, { ...after, observedAt: after.to }, signal());
    expect(full.db.query(points).all()).toEqual([
      { at: minute + 45_000, count: 1 },
      { at: minute + 50_000, count: 1 },
    ]);
    activityReads.length = 0;
    await incremental.refresh(input, { ...after, observedAt: after.to }, signal(), [], {
      onOperation(operation) {
        watch.observe({ kind: "refresh-operation", operation });
        stages.push({ operation, ...watch.building() });
      },
    });
    expect(changeReads).toBe(1);
    expect(activityReads).toEqual([
      {
        from: after.from,
        to: minute + 60_000,
        progressDetail: expect.stringContaining("reading the first partial minute of activity"),
      },
    ]);
    for (const { operation, detail } of stages) expect(detail).toContain(`: ${operation}.`);
    const progress = stages.map((stage) => stage.progress);
    expect(progress).toEqual([...progress].sort((a, b) => a - b));
    expect(incremental.db.query(points).all()).toEqual(full.db.query(points).all());
    expect(incremental.db.query(index).all()).toEqual(full.db.query(index).all());
  } finally {
    incremental.close();
    full.close();
  }
});

test.each(["Foundation", "Timeline"] as const)(
  "keeps experiment activity and coverage correct after a %s publish",
  async (writer) => {
    const model = openModel(":memory:");
    const session = { host: "linux-experiments", sessionId: "experiment-session" };
    const third = { from: 30, to: 130, observedAt: 400 };
    const changeCuts: (number | null)[] = [];
    const data: Sources = {
      ...source(),
      experimentHosts: { modern: session.host, legacy: null },
      async *experiments(cut) {
        yield {
          ...session,
          experimentId: "test-experiment",
          title: null,
          role: null,
          startedAt: 35,
          endedAt: cut.to === first.to ? 90 : 110,
          evidence: "experiment_path",
        };
      },
      async *changedSessions(cut) {
        changeCuts.push(cut.previous);
        // The new batch was observed by generation two, not generation three: generation two's
        // read starts at the first window's end.
        if (cut.previous === first.to) yield session;
      },
      async *activity(cut) {
        const selected = cut.sessions?.some(
          ({ host, sessionId }) => host === session.host && sessionId === session.sessionId
        );
        if (!selected) return;
        yield { ...session, at: 40, count: 2 };
        if (cut.to > 110) yield { ...session, at: 110, count: 3 };
      },
      async coverage(cut) {
        return [
          {
            source: "transcripts",
            host: session.host,
            through: cut.to,
            state: "complete",
            detail: null,
          },
        ];
      },
    };
    const activity = model.db.query("SELECT at, count FROM activity ORDER BY at");
    try {
      await model.refresh(data, first, signal());
      expect(activity.all()).toEqual([{ at: 40, count: 2 }]);
      if (writer === "Foundation") {
        // The old writer dropped the changed session's activity and replaced coverage,
        // but did not maintain experiment membership or stamp the Timeline indexes.
        model.db.transaction(() => {
          model.db.run("DELETE FROM activity WHERE host = ? AND session_id = ?", [
            session.host,
            session.sessionId,
          ]);
          model.db.run(
            "DELETE FROM coverage WHERE source IN ('experiment membership', 'legacy trial membership')"
          );
          model.db.run(
            "UPDATE coverage SET through = ?1, complete_through = ?1 WHERE source = 'transcripts'",
            [second.to]
          );
          model.db.run(
            `UPDATE generation SET id = ?1, certified_generation_id = ?1,
              start_at = ?2, end_at = ?3, observed_at = ?4`,
            ["foundation", second.from, second.to, second.observedAt]
          );
        })();
        expect(activity.all()).toEqual([]);
        // A Foundation generation holds no work sums, so the next refresh rebuilds them.
        expect(model.hasCertifiedGeneration()).toBe(false);
        expect(model.ensureTimelineIndexes()).toBe(true);
        expect(model.hasTimelineIndexes("foundation")).toBe(true);
      } else {
        await model.refresh(data, second, signal());
      }

      await model.refresh(data, third, signal());
      expect(activity.all()).toEqual([
        { at: 40, count: 2 },
        { at: 110, count: 3 },
      ]);
      expect(
        model.db
          .query(`SELECT source, state, through, complete_through FROM coverage
            WHERE host = ? ORDER BY source`)
          .all(session.host)
      ).toEqual([
        {
          source: "experiment membership",
          state: "unknown",
          through: null,
          complete_through: null,
        },
        { source: "transcripts", state: "complete", through: 130, complete_through: 130 },
      ]);
      expect(changeCuts).toEqual(writer === "Foundation" ? [] : [first.to, second.to]);
    } finally {
      model.close();
    }
  }
);

test("replaces work sums for changed classifier revisions even with no new activity", async () => {
  const model = openModel(":memory:");
  const input = source();
  input.memberships = async function* () {
    for (const host of ["a", "b"])
      yield {
        issueKey: "DEMO-1",
        host,
        sessionId: "same",
        title: null,
        role: null,
        startedAt: 0,
        endedAt: 90,
        evidence: ["title"],
      };
  };
  input.changedSessions = async function* () {};
  input.coverage = async (cut) =>
    ["a", "b"].map((host) => ({
      source: "transcripts",
      host,
      through: cut.to,
      state: "complete",
      detail: null,
    }));
  input.intervalRevisions = async function* (cut) {
    const revision = cut.to === first.to ? "7" : "8";
    yield { host: "a", sessionId: "same", revision, certified: true };
    if (cut.to === first.to) yield { host: "b", sessionId: "same", revision: "4", certified: true };
  };
  input.intervals = async function* (cut) {
    if (cut.sessions)
      expect(cut.sessions).toEqual([
        { host: "a", sessionId: "same" },
        { host: "b", sessionId: "same" },
      ]);
    const state = cut.to === first.to ? "waiting" : "interrupted";
    yield {
      host: "a",
      sessionId: "same",
      classified: { from: 20, to: 40 },
      intervals: [
        { from: 20, to: 40, state, classifier: "v1", revision: cut.to === first.to ? "7" : "8" },
      ],
    };
    if (cut.to === first.to)
      yield {
        host: "b",
        sessionId: "same",
        classified: { from: 20, to: 40 },
        intervals: [{ from: 20, to: 40, state: "tool", classifier: "v1", revision: "4" }],
      };
  };
  try {
    await model.refresh(input, first, signal());
    await model.refresh(input, second, signal());
    expect(model.db.query("SELECT host, state, ms FROM work_hours ORDER BY host").all()).toEqual([
      { host: "a", state: "interrupted", ms: 20 },
      { host: "b", state: "tool", ms: 20 },
    ]);
  } finally {
    model.close();
  }
});

test("rejects duplicate markers before fetching the heavy session rows", async () => {
  const model = openModel(":memory:");
  const input = source();
  let fetchedActivity = false;
  const readActivity = input.activity;
  input.activity = (cut, readSignal) => {
    fetchedActivity = true;
    return readActivity(cut, readSignal);
  };
  input.markers = async function* () {
    const row = {
      issueKey: "DEMO-1",
      id: "duplicate",
      at: 10,
      kind: "comment",
      label: "First marker",
      href: null,
    };
    yield row;
    yield { ...row, label: "Conflicting marker" };
  };
  try {
    await expect(model.refresh(input, first, signal())).rejects.toThrow("reading markers");
    expect(fetchedActivity).toBe(false);
    expect(model.current()).toBeNull();
  } finally {
    model.close();
  }
});

// The row migrates and publishes a SQLite file, so a busy shared disk would set its time.
// Each row makes its folders in one folder of the file, which is removed once after the last
// row: a removal starts a process, and one after each row took much of this file's time.
const walDirectoryRoot = temporaryDirectory("activity-wal", {
  root: memoryRoot({ need: 8 * 1024 * 1024 }),
});
const walDirectory = (suffix?: string) =>
  mkdtempSync(join(walDirectoryRoot, `${suffix ?? "row"}-`));

test("a read model that an earlier build migrated through core.015 gets the claims stamp and reads", async () => {
  const path = join(await walDirectory(), "core015.sqlite");
  // The schema an earlier build left: the claims table, and no stamp column.
  const earlier = openModel(path);
  earlier.db.run("ALTER TABLE generation DROP COLUMN membership_claims_generation_id");
  earlier.db.run("DELETE FROM schema_migrations WHERE id = 'core.016'");
  earlier.close();
  const model = openModel(path);
  try {
    const columns = model.db
      .query<{ name: string }, []>("SELECT name FROM pragma_table_info('generation')")
      .all()
      .map(({ name }) => name);
    expect(columns).toContain("membership_claims_generation_id");
    expect(model.hasCertifiedGeneration()).toBe(false);
    model.db.run("UPDATE generation SET id = 'g', session_spans_generation_id = 'g'");
    expect(() =>
      model.db
        .query(
          `SELECT * FROM (${belongingPeriods(model.db, "g", "SELECT * FROM memberships", "issue")})`
        )
        .all()
    ).not.toThrow();
  } finally {
    model.close();
  }
});

test("a read model that has the claims stamp inside core.015 opens and records core.016", async () => {
  const path = join(await walDirectory(), "core015-stamped.sqlite");
  // The schema an earlier build of this change left: the stamp column already there, no core.016.
  const earlier = openModel(path);
  earlier.db.run("DELETE FROM schema_migrations WHERE id = 'core.016'");
  earlier.close();
  const model = openModel(path);
  try {
    expect(model.db.query("SELECT id FROM schema_migrations WHERE id = 'core.016'").get()).toEqual({
      id: "core.016",
    });
  } finally {
    model.close();
  }
});

test("claim periods count only for the generation whose writer wrote them, and a rolled-back writer's generation forces a full refresh", async () => {
  const path = join(await walDirectory(), "claims.sqlite");
  const model = openModel(path);
  try {
    // A claim-only link stored from 0 to 100, a session seen from 0 to 100, and its two claims.
    model.db.run(`UPDATE generation SET id = 'g1', start_at = 0, end_at = 100, observed_at = 100,
      published_at = 100, transcript_coverage_ready = 1, work_sums_generation_id = 'g1',
      session_spans_generation_id = 'g1', membership_claims_generation_id = 'g1'`);
    model.db.run(
      `INSERT INTO memberships VALUES ('DEMO-1', 'h', 's', NULL, 'worker', 0, 100, '["claim"]')`
    );
    model.db.run("INSERT INTO session_spans VALUES ('h', 's', 0, 100)");
    model.db.run(
      "INSERT INTO membership_claims VALUES ('DEMO-1', 'h', 's', 10, 20), ('DEMO-1', 'h', 's', 40, NULL)"
    );
    const periods = (generation: string) =>
      model.db
        .query(
          `SELECT from_at, to_at FROM (${belongingPeriods(model.db, generation, "SELECT * FROM memberships", "issue")}) ORDER BY from_at`
        )
        .all();
    expect(periods("g1")).toEqual([
      { from_at: 10, to_at: 20 },
      { from_at: 40, to_at: 100 },
    ]);
    // A kind this version does not name is a tie of its own: that link keeps its whole span, and
    // its claim periods are not read. A claim with no other word still narrows.
    model.db.run(
      `INSERT INTO memberships VALUES ('DEMO-2', 'h', 's', NULL, 'worker', 0, 100, '["claim","other"]')`
    );
    model.db.run(
      "INSERT INTO membership_claims VALUES ('DEMO-2', 'h', 's', 10, 20), ('DEMO-2', 'h', 's', 40, NULL)"
    );
    expect(
      model.db
        .query(
          `SELECT issue_key, from_at, to_at FROM (${belongingPeriods(model.db, "g1", "SELECT * FROM memberships WHERE issue_key = 'DEMO-2'", "issue")}) ORDER BY from_at`
        )
        .all()
    ).toEqual([{ issue_key: "DEMO-2", from_at: 0, to_at: 100 }]);
    model.db.run("DELETE FROM memberships WHERE issue_key = 'DEMO-2'");
    model.db.run("DELETE FROM membership_claims WHERE issue_key = 'DEMO-2'");
    expect(model.hasCertifiedGeneration()).toBe(true);
    // An earlier writer publishes the next generation: it stamps its work sums and spans but knows
    // no claims table.
    model.db.run(
      "UPDATE generation SET id = 'g2', work_sums_generation_id = 'g2', session_spans_generation_id = 'g2'"
    );
    expect(periods("g2")).toEqual([{ from_at: 0, to_at: 100 }]);
    expect(model.hasCertifiedGeneration()).toBe(false);
  } finally {
    model.close();
  }
});

// Fails if a read of session spans or periods returns SQL for a generation whose spans a
// rolled-back writer left from another generation: a count from them would silently add or miss
// sessions, with no signal.
test("session spans and periods refuse a generation whose spans another generation left", () => {
  const model = openModel(":memory:");
  try {
    model.db.run(
      "UPDATE generation SET id = 'g1', session_spans_generation_id = 'g1', membership_claims_generation_id = 'g1'"
    );
    model.db.run(
      `INSERT INTO memberships VALUES ('DEMO-1', 'h', 's', NULL, 'worker', 0, 100, '["title"]')`
    );
    model.db.run(
      `INSERT INTO experiment_memberships VALUES ('trial-a', 'h', 's', NULL, 'worker', 0, 100, '["experiment_path"]')`
    );
    model.db.run("INSERT INTO session_spans VALUES ('h', 's', 0, 100)");
    const members = { issue: "memberships", experiment: "experiment_memberships" } as const;
    expect(
      model.db.query(`SELECT host, from_at, to_at FROM ${sessionSpans(model.db, "g1")}`).all()
    ).toEqual([{ host: "h", from_at: 0, to_at: 100 }]);
    for (const kind of ["issue", "experiment"] as const)
      expect(
        model.db
          .query(
            `SELECT from_at, to_at FROM (${belongingPeriods(model.db, "g1", `SELECT * FROM ${members[kind]}`, kind)})`
          )
          .all()
      ).toEqual([{ from_at: 0, to_at: 100 }]);
    // A rolled-back writer publishes g2 and leaves the spans that g1 stamped.
    model.db.run("UPDATE generation SET id = 'g2'");
    expect(() => sessionSpans(model.db, "g2")).toThrow(StaleSessionSpansError);
    for (const kind of ["issue", "experiment"] as const)
      expect(() =>
        belongingPeriods(model.db, "g2", `SELECT * FROM ${members[kind]}`, kind)
      ).toThrow(StaleSessionSpansError);
    // A writer that never stamped spans leaves none to read.
    model.db.run("UPDATE generation SET session_spans_generation_id = NULL");
    expect(() => sessionSpans(model.db, "g2")).toThrow(StaleSessionSpansError);
  } finally {
    model.close();
  }
});

test("a publish leaves an empty WAL, also while a reader has the file open", async () => {
  const path = join(await walDirectory(), "timeline.sqlite");
  const model = openModel(path);
  const reader = openReadModel(path);
  const issues = Array.from({ length: 2_000 }, (_, i) => `DEMO-${i + 1}`);
  const data: Sources = {
    ...source(),
    async *issues() {
      for (const key of issues)
        yield { key, project: "DEMO", title: key, status: null, ancestors: [] };
    },
  };
  try {
    await model.refresh(data, first, signal());
    // The reader holds no transaction between requests, so the checkpoint can finish.
    expect(reader.current()?.id).toBeString();
    expect(statSync(`${path}-wal`).size).toBe(0);
  } finally {
    reader.close();
    model.close();
  }
});

test("a readonly WAL connection sees the old snapshot during publication and advances after commit", async () => {
  const path = join(await walDirectory(), "timeline.sqlite");
  const model = openModel(path);
  try {
    const reader = openReadModel(path);
    try {
      expect(reader.db.query("PRAGMA journal_mode").get()).toEqual({ journal_mode: "wal" });
      expect(reader.db.query("SELECT name FROM sqlite_temp_schema").all()).toEqual([]);
      expect(() => reader.db.run("DELETE FROM issues")).toThrow(/readonly/i);
      expect(reader.current()).toBeNull();
      const original = source();
      original.activity = async function* () {
        yield { host: "good", sessionId: "old", at: 10, count: 1 };
      };
      const before = await model.refresh(original, first, signal());
      const warmReader = openReadModel(path);
      try {
        expect(warmReader.activityPointsFor(before.id)?.get("good")?.has("old")).toBe(true);
        const replacement = source();
        replacement.issues = async function* () {
          yield { key: "DEMO-2", project: "DEMO", title: null, status: null, ancestors: [] };
        };
        const whilePublishing: RefreshStep = {
          surface: "observer",
          async prepare() {
            return (db) => {
              expect(db.inTransaction).toBe(true);
              expect(db.query("SELECT issue_key FROM issues").get()).toEqual({
                issue_key: "DEMO-2",
              });
              expect(reader.current()).toEqual(before);
              expect(reader.db.query("SELECT issue_key FROM issues").get()).toEqual({
                issue_key: "DEMO-1",
              });
              return undefined;
            };
          },
        };
        const after = await model.refresh(replacement, second, signal(), [whilePublishing]);
        // A failed check inside the write would only drop the surface, so check it was kept.
        expect(surfacePreparation(model.db, "observer")).toMatchObject({
          generation: after.id,
          reason: null,
        });
        expect(reader.current()).toEqual(after);
        expect(reader.db.query("SELECT issue_key FROM issues").get()).toEqual({
          issue_key: "DEMO-2",
        });
        // A read never loads points, so no request waits for the load: until the worker loads the
        // new generation's points between requests, reads of it fall back to SQLite.
        expect(warmReader.pointsBehind()).toBe(true);
        expect(warmReader.activityPointsFor(after.id)).toBeUndefined();
        await warmReader.loadPoints();
        expect(warmReader.pointsBehind()).toBe(false);
        const fresh = warmReader.activityPointsFor(after.id);
        expect(fresh).toBeDefined();
        expect(fresh?.get("good")?.has("old") ?? false).toBe(false);
        expect(warmReader.activityPointsFor(before.id)).toBeUndefined();
        expect(warmReader.activityPointsFor(after.id)).toBe(fresh);
        // The writer's model does not preload, so it is never behind.
        expect(model.pointsBehind()).toBe(false);
      } finally {
        warmReader.close();
      }
    } finally {
      reader.close();
    }
  } finally {
    model.close();
  }
});

test("a points load reads in slices and lets other work run between them, and gives up when the generation changes", async () => {
  const path = join(await walDirectory(), "slices.sqlite");
  const model = openModel(path);
  try {
    const many = (prefix: string) => {
      const data = source();
      data.activity = async function* () {
        for (let index = 0; index < 5_000; index++)
          yield { host: "good", sessionId: `${prefix}-${index}`, at: 50, count: 1 };
      };
      return data;
    };
    await model.refresh(many("a"), first, signal());
    const reader = openReadModel(path);
    try {
      const loaded = await model.refresh(many("b"), second, signal());
      expect(reader.pointsBehind()).toBe(true);
      // Other work runs while the 5,000 sessions load, 2,000 a slice.
      let turns = 0;
      const ticker = setInterval(() => turns++, 0);
      await reader.loadPoints();
      clearInterval(ticker);
      expect(turns).toBeGreaterThan(0);
      expect(reader.activityPointsFor(loaded.id)?.get("good")?.size).toBe(5_000);

      // The generation changes after the first slice: the load gives up instead of keeping
      // points that could mix two generations.
      const next = await model.refresh(many("c"), { ...second, to: second.to + 1 }, signal());
      const loading = reader.loadPoints();
      model.db.run("UPDATE generation SET id = 'moved'");
      await loading;
      expect(reader.activityPointsFor(next.id)).toBeUndefined();
      expect(reader.activityPointsFor("moved")).toBeUndefined();
      model.db.run("UPDATE generation SET id = ?", [next.id]);
      await reader.loadPoints();
      expect(reader.activityPointsFor(next.id)?.get("good")?.has("c-4999")).toBe(true);
    } finally {
      reader.close();
    }
  } finally {
    model.close();
  }
});

test("a points slice stops at its time budget, however many sessions it may still read", async () => {
  const path = join(await walDirectory(), "budget.sqlite");
  const model = openModel(path);
  try {
    const data = source();
    data.activity = async function* () {
      for (let index = 0; index < 50; index++)
        yield { host: "good", sessionId: `s-${String(index).padStart(2, "0")}`, at: 50, count: 1 };
    };
    await model.refresh(data, first, signal());
    // A clock that moves 1 ms each time the slice reads it: one read at the start, one per row.
    let clock = 0;
    const now = () => clock++;
    const cache = new Map();
    const next = loadActivityPointsSlice(model.db, cache, null, {
      sessions: 2_000,
      budgetMs: 5,
      now,
    });
    expect(cache.get("good")?.size).toBe(5);
    expect(next).toEqual(["good", "s-04"]);
    // The count still bounds a slice whose rows are fast.
    const rest = loadActivityPointsSlice(model.db, cache, next, {
      sessions: 10,
      budgetMs: 1_000,
      now: () => 0,
    });
    expect([cache.get("good")?.size, rest]).toEqual([15, ["good", "s-14"]]);
  } finally {
    model.close();
  }
});

test("a points load yields before every slice, so a read that arrives meanwhile runs before the next slice, and gets the old generation's points until the load completes", async () => {
  const path = join(await walDirectory(), "yields.sqlite");
  const model = openModel(path);
  try {
    const data = (prefix: string) => {
      const sources = source();
      sources.activity = async function* () {
        for (let index = 0; index < 10; index++)
          yield { host: "good", sessionId: `${prefix}-${index}`, at: 50, count: 1 };
      };
      return sources;
    };
    const old = await model.refresh(data("a"), first, signal());
    const reader = openReadModel(path);
    try {
      const loaded = await model.refresh(data("b"), second, signal());
      const events: string[] = [];
      // Each turn is where the worker's event loop would handle a read: record one there. Such a
      // read gets the old generation's whole points and none of the new one's.
      const yieldTurn = async () => {
        events.push("turn");
        expect(reader.activityPointsFor(old.id)?.get("good")?.size).toBe(10);
        expect(reader.activityPointsFor(loaded.id)).toBeUndefined();
        events.push("read answered");
      };
      const load = reader.loadPoints({ yieldTurn, limits: { sessions: 3, budgetMs: 1_000 } });
      // A second call while the load runs gets the same load, not a second one.
      expect(reader.loadPoints({ yieldTurn })).toBe(load);
      await load;
      // Four slices of at most three sessions, with a turn, and so a read, before each one. The
      // turn before the first slice lets a read through when the load starts from a timer.
      expect(events).toEqual(Array.from({ length: 4 }, () => ["turn", "read answered"]).flat());
      expect(reader.activityPointsFor(loaded.id)?.get("good")?.size).toBe(10);
    } finally {
      reader.close();
    }
  } finally {
    model.close();
  }
});

// Holds the only lock on `path` from another process for 400 ms.
async function holdLock(path: string) {
  const holder = Bun.spawn({
    cmd: [
      process.execPath,
      "-e",
      `const { Database } = require("bun:sqlite");
      const db = new Database(${JSON.stringify(path)});
      db.exec("PRAGMA locking_mode = EXCLUSIVE; BEGIN EXCLUSIVE");
      console.log("locked");
      setTimeout(() => { db.exec("COMMIT"); db.close(); process.exit(0); }, 400);`,
    ],
    stdout: "pipe",
    stderr: "inherit",
  });
  const lines = holder.stdout.getReader();
  const chunk = await lines.read();
  if (new TextDecoder().decode(chunk.value).trim() !== "locked")
    throw new Error("The lock holder stopped before it took the lock.");
  lines.releaseLock();
  return holder;
}

test.each(["read", "write"])(
  "a %s connection waits for a lock another process holds instead of failing",
  async (kind) => {
    const path = join(await walDirectory(), "timeline.sqlite");
    openModel(path).close();
    const holder = await holdLock(path);
    try {
      const begun = performance.now();
      // Read workers that start together wait the same way while the first rebuilds the WAL index.
      const model = kind === "read" ? openReadModel(path) : openModel(path);
      try {
        expect(performance.now() - begun).toBeGreaterThan(200);
        expect(model.current()).toBeNull();
      } finally {
        model.close();
      }
    } finally {
      holder.kill();
      await holder.exited;
    }
  }
);

test("records each host-qualified interval proof only if that version was read", async () => {
  const model = openModel(":memory:");
  const data: Sources = {
    ...source(),
    async *intervalRevisions() {
      yield { host: "lagging", sessionId: "valid", revision: "11", certified: true };
      yield { host: "lagging", sessionId: "pending", revision: "11", certified: false };
      yield { host: "lagging", sessionId: "raced", revision: "12", certified: true };
      yield { host: "unknown", sessionId: "valid", revision: "11", certified: true };
    },
    async *intervals() {
      for (const [host, sessionId, revision] of [
        ["lagging", "valid", "11"],
        ["lagging", "pending", "11"],
        ["lagging", "raced", "13"],
        ["unknown", "valid", "11"],
      ] as const)
        yield {
          host,
          sessionId,
          classified: { from: 10, to: 30 },
          intervals: [{ from: 10, to: 30, state: "model", classifier: "r1", revision }],
        };
    },
    async coverage() {
      return [
        { source: "transcripts", host: "lagging", through: 95, state: "partial", detail: null },
        {
          source: "intervals",
          host: "lagging",
          through: 90,
          state: "partial",
          detail: "one pending",
        },
      ];
    },
  };
  let workSeenByRefreshStep: Work[] = [];
  const readPreparedWork: RefreshStep = {
    surface: "prepared-work",
    async prepare({ from, to }) {
      return (db) => {
        workSeenByRefreshStep = readWork(
          db,
          `WITH population AS (
            SELECT 'sample' AS rowKey, 'lagging' AS host, 'valid' AS session_id,
              NULL AS from_at, NULL AS to_at
          )`,
          { from, to }
        );
        return undefined;
      };
    },
  };
  try {
    await model.refresh(data, first, signal(), [readPreparedWork]);
    expect(workSeenByRefreshStep).toEqual([
      { rowKey: "sample", state: "model", classifier: "r1", ms: 20 },
    ]);
    expect(
      model.db.query("SELECT host, session_id, complete_through FROM session_work_coverage").all()
    ).toEqual([{ host: "lagging", session_id: "valid", complete_through: 95 }]);
    expect(
      model.db
        .query(
          "SELECT work_sums_generation_id AS id, certified_generation_id AS old FROM generation"
        )
        .get()
    ).toEqual({ id: model.current()?.id, old: null });
  } finally {
    model.close();
  }
});

test("publishes the member sessions whose work is not counted and leaves the host interval receipt to the source", async () => {
  const model = openModel(":memory:");
  const member = (sessionId: string) => ({
    host: "h",
    sessionId,
    title: null,
    role: null,
    startedAt: 0,
    endedAt: 100,
  });
  const data: Sources = {
    ...source(),
    async *memberships() {
      for (const sessionId of ["counted", "unmeasured", "waiting", "refused"])
        yield { ...member(sessionId), issueKey: "DEMO-1", evidence: ["title"] };
    },
    experimentHosts: { modern: "h", legacy: null },
    async *experiments() {
      yield { ...member("run"), experimentId: "trial", evidence: "experiment_path" };
    },
    async *intervalRevisions() {
      yield { host: "h", sessionId: "counted", revision: "3", certified: true };
      yield { host: "h", sessionId: "unmeasured", revision: "3", certified: true };
      yield { host: "h", sessionId: "waiting", revision: "2", certified: false };
      yield { host: "h", sessionId: "refused", revision: "1", certified: false, refused: true };
    },
    async *intervals() {
      yield {
        host: "h",
        sessionId: "counted",
        classified: { from: 10, to: 30 },
        intervals: [{ from: 10, to: 30, state: "model", classifier: "r1", revision: "3" }],
      };
    },
    async coverage() {
      return [
        { source: "transcripts", host: "h", through: 100, state: "complete", detail: null },
        { source: "intervals", host: "h", through: 100, state: "complete", detail: null },
      ];
    },
  };
  try {
    const { id } = await model.refresh(data, first, signal());
    expect(
      model.db.query("SELECT host, session_id, cause FROM uncounted_work ORDER BY session_id").all()
    ).toEqual([
      { host: "h", session_id: "refused", cause: "refused" },
      { host: "h", session_id: "run", cause: "waiting" },
      { host: "h", session_id: "unmeasured", cause: "unmeasured" },
      { host: "h", session_id: "waiting", cause: "waiting" },
    ]);
    expect(
      model.db.query("SELECT uncounted_work_generation_id AS id FROM generation").get()
    ).toEqual({ id });
    expect(
      model.db
        .query("SELECT state, detail, complete_through FROM coverage WHERE source = 'intervals'")
        .all()
    ).toEqual([{ state: "complete", detail: null, complete_through: 100 }]);
  } finally {
    model.close();
  }
});

test("an incremental publish rechecks changed sessions and keeps their previous proof while waiting", async () => {
  const model = openModel(":memory:");
  const keys = ["stable", "changed", "newly-certified", "no-longer-certified"];
  const data: Sources = {
    ...source(),
    async *memberships() {
      for (const sessionId of keys)
        yield {
          issueKey: "DEMO-1",
          host: "same-host",
          sessionId,
          title: null,
          role: null,
          startedAt: 0,
          endedAt: 100,
          evidence: ["title"],
        };
    },
    async *intervals(cut) {
      const interval = { from: 0, to: 100, state: "model", classifier: "v1", revision: "10" };
      const classified = { from: 0, to: 100 };
      if (cut.sessions !== undefined) {
        expect(cut.sessions).toEqual(
          ["changed", "newly-certified"].map((sessionId) => ({
            host: "same-host",
            sessionId,
          }))
        );
        yield {
          host: "same-host",
          sessionId: "newly-certified",
          classified,
          intervals: [interval],
        };
        return;
      }
      for (const sessionId of keys)
        yield { host: "same-host", sessionId, classified, intervals: [interval] };
    },
    async *intervalRevisions(cut) {
      for (const sessionId of keys)
        yield {
          host: "same-host",
          sessionId,
          revision: "10",
          certified:
            (sessionId !== "newly-certified" || cut.observedAt === second.observedAt) &&
            (sessionId !== "no-longer-certified" || cut.observedAt === first.observedAt),
        };
    },
    async *changedSessions() {
      yield { host: "same-host", sessionId: "changed" };
      yield { host: "same-host", sessionId: "newly-certified" };
    },
    async coverage(cut) {
      return [
        {
          source: "transcripts",
          host: "same-host",
          through: cut.to,
          state: "complete",
          detail: null,
        },
      ];
    },
  };
  try {
    await model.refresh(data, first, signal());
    const certificates = () =>
      model.db.query("SELECT session_id FROM session_work_coverage ORDER BY session_id").all();
    expect(certificates()).toEqual([
      { session_id: "changed" },
      { session_id: "no-longer-certified" },
      { session_id: "stable" },
    ]);
    await model.refresh(data, second, signal());
    expect(
      model.db
        .query("SELECT session_id, complete_through FROM session_work_coverage ORDER BY session_id")
        .all()
    ).toEqual([
      { session_id: "changed", complete_through: first.to },
      { session_id: "newly-certified", complete_through: second.to },
      { session_id: "no-longer-certified", complete_through: first.to },
      { session_id: "stable", complete_through: second.to },
    ]);
  } finally {
    model.close();
  }
});

test("a retreated classifier revision cannot extend retained work coverage", async () => {
  const key = { host: "h", sessionId: "retained" };
  const data: Sources = {
    ...source(),
    async *memberships() {
      yield {
        ...key,
        issueKey: "DEMO-1",
        title: null,
        role: null,
        startedAt: 30,
        endedAt: null,
        evidence: ["title"],
      };
    },
    async *changedSessions() {},
    async *intervalRevisions(cut) {
      yield { ...key, revision: cut.to === first.to ? "10" : "9", certified: true };
    },
    async *intervals() {
      yield {
        ...key,
        classified: { from: 30, to: 90 },
        intervals: [{ from: 30, to: 90, state: "model", classifier: "v1", revision: "10" }],
      };
    },
    async *recoverableWork() {},
    async *recoverableWorkProofs() {},
    async coverage(cut) {
      return [
        { source: "transcripts", host: key.host, through: cut.to, state: "complete", detail: null },
      ];
    },
  };
  const model = openModel(":memory:");
  try {
    const coverage = model.db.query("SELECT complete_through FROM session_work_coverage");
    await model.refresh(data, first, signal());
    expect(coverage.get()).toEqual({ complete_through: first.to });

    await model.refresh(data, second, signal());
    expect(model.db.query("SELECT revision FROM revision_answers").get()).toEqual({
      revision: "9",
    });
    expect(coverage.get()).toEqual({ complete_through: first.to });
  } finally {
    model.close();
  }
});

// Fails if a span ignores the transcript span, activity or counted intervals, counts intervals of
// an uncertified session or of a session whose read intervals belong to another revision than the
// certified one, reads the stored membership span, or an incremental publish keeps a span that a
// full publish of the same cut would not.
test("each session's observed span is the same after an incremental publish as after a full one", async () => {
  const recorded: Record<
    string,
    {
      span?: [number, number];
      activity: number[];
      work?: [number, number];
      certified: boolean;
      revision?: string;
    }
  > = {
    "transcript-and-work": { span: [5, 30], activity: [10], work: [3, 35], certified: true },
    "activity-after-span": { span: [50, 60], activity: [70], certified: true },
    "activity-only": { activity: [25, 95], certified: true },
    uncertified: { activity: [40], work: [0, 99], certified: false },
    // The store certifies revision 2, but the intervals read are revision 1, so none is counted.
    "other-revision": { activity: [45], work: [0, 99], certified: true, revision: "2" },
    "before-cut": { span: [1, 15], activity: [], certified: true },
  };
  let increment = false;
  const ids = Object.keys(recorded);
  const data: Sources = {
    ...source(),
    async *memberships() {
      for (const sessionId of ids)
        yield {
          issueKey: "DEMO-1",
          host: "h",
          sessionId,
          title: null,
          role: null,
          startedAt: 90,
          endedAt: 91,
          evidence: ["title"],
        };
    },
    async *activity(cut) {
      if (increment) recorded["activity-after-span"]?.activity.push(110);
      for (const sessionId of ids)
        if (!cut.sessions || cut.sessions.some((s) => s.sessionId === sessionId))
          for (const at of recorded[sessionId]?.activity ?? [])
            if (at >= cut.from && at < cut.to) yield { host: "h", sessionId, at, count: 1 };
    },
    async *transcriptSpans(cut) {
      for (const sessionId of ids) {
        const span = recorded[sessionId]?.span;
        if (span && span[0] < cut.to && span[1] > cut.from)
          if (!cut.sessions || cut.sessions.some((s) => s.sessionId === sessionId))
            yield { host: "h", sessionId, from: span[0], to: span[1] };
      }
    },
    async *intervals(cut) {
      for (const sessionId of ids) {
        const work = recorded[sessionId]?.work;
        if (work && (!cut.sessions || cut.sessions.some((s) => s.sessionId === sessionId)))
          yield {
            host: "h",
            sessionId,
            classified: { from: work[0], to: work[1] },
            intervals: [
              { from: work[0], to: work[1], state: "model", classifier: "v1", revision: "1" },
            ],
          };
      }
    },
    async *intervalRevisions() {
      for (const sessionId of ids)
        yield {
          host: "h",
          sessionId,
          revision: recorded[sessionId]?.revision ?? "1",
          certified: recorded[sessionId]?.certified,
        };
    },
    async *changedSessions() {
      yield { host: "h", sessionId: "activity-after-span" };
    },
    async coverage(cut) {
      return [
        { source: "transcripts", host: "h", through: cut.to, state: "complete", detail: null },
      ];
    },
  };
  const spans = (model: Model) =>
    model.db
      .query("SELECT session_id, from_at, to_at FROM session_spans ORDER BY session_id")
      .all();
  const model = openModel(":memory:");
  const full = openModel(":memory:");
  try {
    await model.refresh(data, first, signal());
    expect(spans(model)).toEqual([
      { session_id: "activity-after-span", from_at: 50, to_at: 71 },
      { session_id: "activity-only", from_at: 25, to_at: 96 },
      { session_id: "before-cut", from_at: 1, to_at: 16 },
      { session_id: "other-revision", from_at: 45, to_at: 46 },
      { session_id: "transcript-and-work", from_at: 3, to_at: 35 },
      { session_id: "uncertified", from_at: 40, to_at: 41 },
    ]);
    increment = true;
    const fetched: string[] = [];
    const readActivity = data.activity;
    data.activity = (cut, readSignal) => {
      fetched.push(JSON.stringify(cut.sessions ?? "all"));
      return readActivity(cut, readSignal);
    };
    await model.refresh(data, second, signal());
    expect(fetched).toEqual([JSON.stringify([{ host: "h", sessionId: "activity-after-span" }])]);
    increment = false;
    await full.refresh(data, second, signal());
    expect(spans(model)).toEqual(spans(full));
    expect(spans(model)).toEqual([
      { session_id: "activity-after-span", from_at: 50, to_at: 111 },
      { session_id: "activity-only", from_at: 25, to_at: 96 },
      { session_id: "other-revision", from_at: 45, to_at: 46 },
      { session_id: "transcript-and-work", from_at: 20, to_at: 35 },
      { session_id: "uncertified", from_at: 40, to_at: 41 },
    ]);
  } finally {
    model.close();
    full.close();
  }
});

test("after an older writer's publish, the next publish rebuilds every observed session span", async () => {
  const recorded: Record<string, [number, number]> = { stable: [10, 110], changed: [30, 115] };
  const spanReads: string[] = [];
  const data: Sources = {
    ...source(),
    async *memberships() {
      for (const sessionId of Object.keys(recorded))
        yield {
          issueKey: "DEMO-1",
          host: "h",
          sessionId,
          title: null,
          role: null,
          startedAt: 0,
          endedAt: null,
          evidence: ["title"],
        };
    },
    async *transcriptSpans(cut) {
      spanReads.push(cut.sessions?.map(({ sessionId }) => sessionId).join() ?? "all");
      for (const [sessionId, [from, to]] of Object.entries(recorded))
        if (from < cut.to && to > cut.from)
          if (!cut.sessions || cut.sessions.some((s) => s.sessionId === sessionId))
            yield { host: "h", sessionId, from, to };
    },
    async *changedSessions() {
      yield { host: "h", sessionId: "changed" };
    },
    async coverage(cut) {
      return [
        { source: "transcripts", host: "h", through: cut.to, state: "complete", detail: null },
      ];
    },
  };
  const model = openModel(":memory:");
  const spans = () =>
    model.db
      .query("SELECT session_id, from_at, to_at FROM session_spans ORDER BY session_id")
      .all();
  try {
    await model.refresh(data, first, signal());
    expect(model.hasCertifiedGeneration()).toBe(true);
    // An older writer publishes the next generation. It stamps its work sums but knows nothing of
    // session spans, so they stay as this writer left them, and they are stale: in that copy the
    // "stable" session ends at 60.
    model.db.run(
      "UPDATE generation SET id = 'older-writer', work_sums_generation_id = 'older-writer'"
    );
    model.db.run("UPDATE session_spans SET to_at = 60 WHERE session_id = 'stable'");
    expect(model.hasCertifiedGeneration()).toBe(false);
    spanReads.length = 0;
    await model.refresh(data, second, signal());
    expect(spanReads).toEqual(["all"]);
    // A stored span ends one past the last recorded time.
    expect(spans()).toEqual([
      { session_id: "changed", from_at: 30, to_at: 116 },
      { session_id: "stable", from_at: 20, to_at: 111 },
    ]);
  } finally {
    model.close();
  }
});

test("a model opened in memory starts from its own migrations, and not from another model's rows", () => {
  const probe = "SELECT name FROM sqlite_schema WHERE name = 'memory_image_probe'";
  const applied = (model: Model) =>
    model.db.query<{ id: string }, []>("SELECT id FROM schema_migrations ORDER BY id").all();
  const models: Model[] = [];
  const open = (migrations?: Parameters<typeof openModel>[1]) => {
    const model = openModel(":memory:", migrations);
    models.push(model);
    return model;
  };
  const withProbe = () =>
    open([{ id: "test.memory-image", sql: "CREATE TABLE memory_image_probe (x INTEGER) STRICT" }]);
  try {
    // No copy is kept when the check starts, as for the first models of a process: a test before
    // this one that opened a model in memory must not hide a copy kept under the wrong key.
    forgetMemoryImages();
    // A list with one more migration first: a model of the package's own list must not take its
    // table, as it would from a copy kept for the path alone.
    const probed = withProbe();
    expect(probed.db.query(probe).get()).toEqual({ name: "memory_image_probe" });
    probed.db.run("INSERT INTO memory_image_probe VALUES (1)");
    expect(withProbe().db.query("SELECT count(*) AS n FROM memory_image_probe").get()).toEqual({
      n: 0,
    });
    const first = open();
    expect(first.db.query(probe).get()).toBeNull();
    first.db.run("INSERT INTO issues VALUES ('DEMO-1', 'DEMO', NULL, NULL)");
    const second = open();
    expect(second.db.query("SELECT count(*) AS n FROM issues").get()).toEqual({ n: 0 });
    expect(applied(second)).toEqual(applied(first));
    // A list with the same migration IDs and other SQL must not take the probe list's copy, as it
    // would from a copy kept for the IDs alone.
    const other = open([
      { id: "test.memory-image", sql: "CREATE TABLE memory_image_other (y INTEGER) STRICT" },
    ]);
    expect(
      other.db
        .query("SELECT name FROM sqlite_schema WHERE name LIKE 'memory_image_%' ORDER BY name")
        .all()
    ).toEqual([{ name: "memory_image_other" }]);
    // A list with the probe's SQL under another ID must record its own ID, as it would not from a
    // copy kept for the SQL alone.
    const renamed = open([
      {
        id: "test.memory-image-renamed",
        sql: "CREATE TABLE memory_image_probe (x INTEGER) STRICT",
      },
    ]);
    const renamedIds = applied(renamed).map(({ id }) => id);
    expect([
      renamedIds.includes("test.memory-image-renamed"),
      renamedIds.includes("test.memory-image"),
    ]).toEqual([true, false]);
    // The probe's ID and SQL with a presentWhen that holds: the migration counts as applied and its
    // SQL does not run, as it would run in a copy kept without the presentWhen.
    const present = open([
      {
        id: "test.memory-image",
        sql: "CREATE TABLE memory_image_probe (x INTEGER) STRICT",
        presentWhen: "SELECT 1",
      },
    ]);
    expect(present.db.query(probe).get()).toBeNull();
  } finally {
    for (const model of models) model.close();
  }
});
