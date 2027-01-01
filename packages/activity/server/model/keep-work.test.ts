import { expect, test } from "bun:test";
import { apiRoutes } from "../../shared/routes";
import { sessionsSchema } from "../../shared/timeline";
import { createHandler } from "../http";
import type { Sources } from "../sources/types";
import { migrations, refresh, routes } from "../surfaces/timeline";
import { openModel, stageTables } from "./index";
import { publishWorkSums } from "./work-sums";

const host = "example-host";
const sessionId = "session-1";

type StagedWork = {
  member: "issue" | "experiment" | "none";
  covered: boolean;
  replacement?: number;
};

function publishChangedSession({ member, covered, replacement }: StagedWork) {
  const model = openModel(":memory:");
  const { db } = model;
  try {
    stageTables(db);
    db.run("INSERT INTO work_hours VALUES (?, ?, 0, 'model', 'v1', 100, 1, NULL)", [
      host,
      sessionId,
    ]);
    db.run("INSERT INTO changed_sessions VALUES (?, ?)", [host, sessionId]);
    if (member === "issue")
      db.run("INSERT INTO stage_memberships VALUES ('DEMO-1', ?, ?, NULL, NULL, 0, 100, ?)", [
        host,
        sessionId,
        '["folder"]',
      ]);
    if (member === "experiment")
      db.run(
        "INSERT INTO stage_experiment_memberships VALUES ('experiment-1', ?, ?, NULL, NULL, 0, 100, ?)",
        [host, sessionId, '["folder"]']
      );
    if (covered)
      db.run("INSERT INTO stage_session_work_coverage VALUES (?, ?, 100)", [host, sessionId]);
    if (replacement !== undefined)
      db.run("INSERT INTO stage_work_hours VALUES (?, ?, 0, 'model', 'v2', ?, 1, NULL)", [
        host,
        sessionId,
        replacement,
      ]);
    publishWorkSums(db, false, 0, "next-generation");
    return db.query("SELECT classifier_tag, ms FROM work_hours").all();
  } finally {
    model.close();
  }
}

test("a changed issue member with staged coverage and no replacement keeps its published hours", () => {
  expect(publishChangedSession({ member: "issue", covered: true })).toEqual([
    { classifier_tag: "v1", ms: 100 },
  ]);
});

test("a changed experiment member with staged coverage and no replacement keeps its published hours", () => {
  expect(publishChangedSession({ member: "experiment", covered: true })).toEqual([
    { classifier_tag: "v1", ms: 100 },
  ]);
});

test("a changed session that left the membership loses its published hours", () => {
  expect(publishChangedSession({ member: "none", covered: true })).toEqual([]);
});

test("a changed member without staged coverage loses its published hours", () => {
  expect(publishChangedSession({ member: "issue", covered: false })).toEqual([]);
});

test("a changed member with staged replacement hours loses its old rows", () => {
  expect(publishChangedSession({ member: "issue", covered: true, replacement: 40 })).toEqual([
    { classifier_tag: "v2", ms: 40 },
  ]);
});

test("a relinked member reuses its certified hours and records their measured bounds", async () => {
  const model = openModel(":memory:", migrations);
  const keys = [
    { host, sessionId },
    { host, sessionId: "unchanged" },
  ];
  const interval = { from: 40, to: 100, state: "model", classifier: "v1", revision: "10" };
  const intervalReads: string[] = [];
  const sources: Sources = {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {
      for (const key of keys)
        yield {
          issueKey: "DEMO-1",
          ...key,
          title: null,
          role: "worker",
          startedAt: 40,
          endedAt: 100,
          evidence: ["folder"],
        };
    },
    async *changedSessions() {
      yield { host, sessionId };
    },
    async *intervalRevisions() {
      for (const key of keys) yield { ...key, revision: interval.revision, certified: true };
    },
    async *activity(cut) {
      for (const key of cut.sessions ?? keys) yield { ...key, at: 70, count: 1 };
    },
    async *transcriptSpans(cut) {
      for (const key of cut.sessions ?? keys) yield { ...key, from: 40, to: 99 };
    },
    async *intervals(cut) {
      for (const key of cut.sessions ?? keys) {
        intervalReads.push(key.sessionId);
        yield { ...key, classified: { from: 40, to: 100 }, intervals: [interval] };
      }
    },
    async *recoverableWork() {},
    async *recoverableWorkProofs() {},
    async *markers() {},
    async coverage() {
      return [{ source: "transcripts", host, through: 150, state: "complete", detail: null }];
    },
    async transcript() {
      return [];
    },
  };
  const coverage = model.db.query(
    "SELECT complete_through FROM session_work_coverage WHERE host = ? AND session_id = ?"
  );
  const history = model.db.query(
    "SELECT from_at, to_at, revision FROM session_work_history WHERE host = ? AND session_id = ?"
  );
  const signal = new AbortController().signal;
  try {
    await model.refresh(sources, { from: 0, to: 200, observedAt: 220 }, signal, refresh());
    expect(intervalReads).toEqual([sessionId, "unchanged"]);
    expect(coverage.get(host, sessionId)).toEqual({ complete_through: 150 });
    expect(history.get(host, sessionId)).toBeNull();

    intervalReads.length = 0;
    const generation = await model.refresh(
      sources,
      { from: 10, to: 250, observedAt: 270 },
      signal,
      refresh()
    );
    expect(intervalReads).toEqual([]);
    expect(coverage.get(host, sessionId)).toEqual({ complete_through: 150 });
    expect(model.db.query("SELECT cause FROM uncounted_work").all()).toEqual([]);

    const search = new URLSearchParams({
      project: "DEMO",
      issue: "DEMO-1",
      role: "worker",
      generation: generation.id,
      from: new Date(10).toISOString(),
      to: new Date(150).toISOString(),
    });
    const response = await createHandler(routes({ model, sources }))(
      new Request(`http://localhost${apiRoutes.timelineSessions}?${search}`, {
        headers: { "Tailscale-User-Login": "operator@example.com" },
      })
    );
    expect(response.status).toBe(200);
    const { sessions: page } = sessionsSchema.parse(await response.json());
    expect(
      page.rows.map(({ sessionId, timeByState, partialWorkSessions }) => ({
        sessionId,
        timeByState,
        partialWorkSessions,
      }))
    ).toEqual([
      { sessionId, timeByState: { model: 60 }, partialWorkSessions: 0 },
      { sessionId: "unchanged", timeByState: { model: 60 }, partialWorkSessions: 0 },
    ]);
    expect(history.get(host, sessionId)).toEqual({ from_at: 10, to_at: 200, revision: "10" });
  } finally {
    model.close();
  }
});
