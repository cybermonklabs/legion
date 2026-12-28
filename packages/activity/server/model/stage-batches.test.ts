import { expect, spyOn, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { UnreadSessionsError } from "../sources/store";
import type { Sources } from "../sources/types";
import { openModel } from "./index";

const temp = temporaryDirectories("activity-stage-batches");
const host = "trials";
// 200 member sessions of 100 activity points each, in the order of the store's activity query
// (host, session, time).
const sessions = Array.from({ length: 200 }, (_, i) => `session-${String(i).padStart(3, "0")}`);
const points = sessions.flatMap((sessionId) =>
  Array.from({ length: 100 }, (_, at) => ({ host, sessionId, at, count: 1 + (at % 7) }))
);
/** The bytes this process has passed to write calls. */
const written = () => Number(/^wchar: (\d+)$/m.exec(readFileSync("/proc/self/io", "utf8"))?.[1]);

const store: Sources = {
  async *issues() {
    yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
  },
  async *memberships() {
    for (const sessionId of sessions)
      yield {
        issueKey: "DEMO-1",
        host,
        sessionId,
        title: null,
        role: null,
        startedAt: 0,
        endedAt: 100,
        evidence: ["title"],
      };
  },
  async *activity() {
    yield* points;
  },
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

test.skipIf(!existsSync("/proc/self/io"))(
  "a refresh stages the activity read's 20,000 rows with less than 1 KB of writes a row, and publishes each row",
  async () => {
    const model = openModel(join(await temp(), "model.sqlite"));
    try {
      // Before a production refresh reads activity, a TEMP statement has journaled more than
      // SQLite's 64 KiB in-memory journal, so the connection's TEMP journal is a file; here too.
      model.db.run("CREATE TEMP TABLE journaled (x BLOB)");
      model.db.run(`INSERT INTO journaled WITH RECURSIVE n(i) AS (
        SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 100
      ) SELECT randomblob(1000) FROM n`);
      model.db.run("UPDATE journaled SET x = randomblob(1000)");
      model.db.run("DROP TABLE journaled");
      let start: number | undefined;
      let end: number | undefined;
      await model.refresh(
        store,
        { from: 0, to: 100, observedAt: 200 },
        new AbortController().signal,
        [],
        {
          onOperation(name) {
            if (name === "reading activity") start = written();
            else if (start !== undefined && end === undefined) end = written();
          },
        }
      );
      expect(
        model.db
          .query(
            "SELECT host, session_id AS sessionId, at, count FROM activity ORDER BY host, session_id, at"
          )
          .all()
      ).toEqual(points);
      expect(start).toBeNumber();
      expect(end).toBeNumber();
      expect(((end ?? 0) - (start ?? 0)) / points.length).toBeLessThan(1024);
    } finally {
      model.close();
    }
  }
);

// Fails if a failure of the read hides a failure to stage a row read before it. A commit for each
// row fails at the refused row and reads no further, so the refresh names the SQLite code.
test("a refused staged row fails the refresh with its SQLite code, also when the read then fails", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => {});
  const row = { host, sessionId: "session-000", at: 0, count: 1 };
  const failing: Sources = {
    ...store,
    async *activity() {
      yield row;
      yield row;
      throw new Error("The store closed the connection.");
    },
  };
  try {
    await expect(
      model.refresh(failing, { from: 0, to: 100, observedAt: 200 }, new AbortController().signal)
    ).rejects.toThrow(
      "Activity refresh failed while reading activity (SQLITE_CONSTRAINT_PRIMARYKEY)."
    );
  } finally {
    errors.mockRestore();
    model.close();
  }
});

// Fails if the rows that a read gave before it failed are lost when the refresh handles the
// failure: here the revisions read stops for one session after it gave another's revision.
test("a refresh keeps the revisions read before the read failed for other sessions", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => {});
  const partial: Sources = {
    ...store,
    async *intervalRevisions() {
      yield { host, sessionId: "session-000", revision: "7", certified: true };
      throw new UnreadSessionsError([{ host, sessionId: "session-001" }], 159);
    },
  };
  try {
    const published = await model.refresh(
      partial,
      { from: 0, to: 100, observedAt: 200 },
      new AbortController().signal
    );
    expect(published.refreshError).toBeNull();
    expect(
      model.db.query("SELECT host, session_id AS sessionId, revision FROM interval_revisions").all()
    ).toEqual([{ host, sessionId: "session-000", revision: "7" }]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});
