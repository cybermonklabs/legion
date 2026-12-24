import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Sources } from "../sources/types";
import { migrate, openModel, openReadModel, type RefreshStep } from "./index";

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

test("keeps the old generation available during fetch and rolls back a registered step that writes then fails", async () => {
  const model = openModel(":memory:", [
    { id: "timeline.001", sql: "CREATE TABLE extension (generation TEXT)" },
  ]);
  const release = Promise.withResolvers<void>();
  const prepared = Promise.withResolvers<void>();
  const step: RefreshStep = {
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
      async prepare(cut) {
        expect(cut.previous).toBe(200);
        return (db, generation) => {
          db.run("INSERT INTO extension VALUES (?)", [generation]);
          throw new Error("forced rollback");
        };
      },
    };
    const failed = model.refresh(nextSource, second, signal(), [step, broken]);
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
    await expect(failed).rejects.toThrow("publishing the generation");
    expect(model.current()).toEqual({
      ...before,
      refreshError: "The activity data refresh failed.",
    });
    expect(model.db.query("SELECT issue_key FROM issues").all()).toEqual([{ issue_key: "DEMO-1" }]);
    expect(model.db.query("SELECT generation FROM extension").all()).toEqual([
      { generation: before.id },
    ]);
    const after = await model.refresh(nextSource, second, signal(), [step]);
    expect(after.id).not.toBe(before.id);
    expect(after.refreshError).toBeNull();
    expect(model.db.query("SELECT issue_key FROM issues").all()).toEqual([{ issue_key: "DEMO-2" }]);
    expect(model.db.query("SELECT generation FROM extension ORDER BY rowid").all()).toEqual([
      { generation: before.id },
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
    expect(cut).toMatchObject({ previous: 200, previousTo: 100, observedAt: 300 });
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
    await model.refresh(input, second, signal());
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

test("replaces interval rows for changed classifier revisions even with no new activity", async () => {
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
  input.intervalRevisions = async function* (cut) {
    yield { host: "a", sessionId: "same", revision: cut.to === first.to ? "7" : "8" };
    if (cut.to === first.to) yield { host: "b", sessionId: "same", revision: "4" };
  };
  input.intervals = async function* (cut) {
    if (cut.sessions)
      expect(cut.sessions).toEqual([
        { host: "a", sessionId: "same" },
        { host: "b", sessionId: "same" },
      ]);
    yield {
      host: "a",
      sessionId: "same",
      from: 20,
      to: 40,
      state: cut.to === first.to ? "waiting" : "interrupted",
      classifier: "v1",
    };
    if (cut.to === first.to)
      yield { host: "b", sessionId: "same", from: 20, to: 40, state: "tool", classifier: "v1" };
  };
  try {
    await model.refresh(input, first, signal());
    await model.refresh(input, second, signal());
    expect(model.db.query("SELECT host, state FROM intervals ORDER BY host").all()).toEqual([
      { host: "a", state: "interrupted" },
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
const walDirectory = temporaryDirectories("activity-wal", {
  root: memoryRoot({ need: 1024 * 1024 }),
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
      const before = await model.refresh(source(), first, signal());
      const replacement = source();
      replacement.issues = async function* () {
        yield { key: "DEMO-2", project: "DEMO", title: null, status: null, ancestors: [] };
      };
      const whilePublishing: RefreshStep = {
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
      expect(reader.current()).toEqual(after);
      expect(reader.db.query("SELECT issue_key FROM issues").get()).toEqual({
        issue_key: "DEMO-2",
      });
    } finally {
      reader.close();
    }
  } finally {
    model.close();
  }
});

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
        yield { host, sessionId, from: 10, to: 30, state: "model", classifier: "r1", revision };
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
  try {
    await model.refresh(data, first, signal());
    expect(
      model.db.query("SELECT host, session_id, complete_through FROM session_work_coverage").all()
    ).toEqual([{ host: "lagging", session_id: "valid", complete_through: 95 }]);
    expect(model.db.query("SELECT certified_generation_id AS id FROM generation").get()).toEqual({
      id: model.current()?.id,
    });
  } finally {
    model.close();
  }
});

test("an incremental publish retains only unchanged interval proofs", async () => {
  const model = openModel(":memory:");
  const keys = ["stable", "changed"];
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
      if (cut.sessions !== undefined) {
        expect(cut.sessions).toEqual([{ host: "same-host", sessionId: "changed" }]);
        return;
      }
      for (const sessionId of keys)
        yield {
          host: "same-host",
          sessionId,
          from: 0,
          to: 100,
          state: "model",
          classifier: "v1",
          revision: "10",
        };
    },
    async *intervalRevisions() {
      for (const sessionId of keys)
        yield { host: "same-host", sessionId, revision: "10", certified: true };
    },
    async *changedSessions() {
      yield { host: "same-host", sessionId: "changed" };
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
    expect(certificates()).toEqual([{ session_id: "changed" }, { session_id: "stable" }]);
    await model.refresh(data, second, signal());
    expect(certificates()).toEqual([{ session_id: "stable" }]);
  } finally {
    model.close();
  }
});

test("retains separate interval gaps inside and outside the classifier's span", async () => {
  const model = openModel(":memory:");
  const data = source();
  data.transcriptSpans = async function* () {
    yield { host: "sample", sessionId: "one", from: 0, to: 100 };
  };
  data.intervals = async function* () {
    yield { host: "sample", sessionId: "one", from: 10, to: 20, state: "model", classifier: "v1" };
    yield { host: "sample", sessionId: "one", from: 40, to: 80, state: "model", classifier: "v1" };
  };
  try {
    await model.refresh(data, first, signal());
    expect(
      model.db
        .query(
          "SELECT start_at AS lo, end_at AS hi, state FROM outside_intervals ORDER BY start_at"
        )
        .all()
    ).toEqual([
      { lo: 0, hi: 10, state: "outside_classifier" },
      { lo: 20, hi: 40, state: "residual_gap" },
      { lo: 80, hi: 100, state: "outside_classifier" },
    ]);
  } finally {
    model.close();
  }
});
