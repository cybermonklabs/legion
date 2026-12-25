import { expect, test } from "bun:test";
import { openModel } from "./index";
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
