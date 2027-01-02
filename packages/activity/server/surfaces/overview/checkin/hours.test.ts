import { expect, test } from "bun:test";
import { workTimeClassification } from "../../../../shared/timeline";
import { openModel } from "../../../model";
import type { SelectionRead } from "../../../selection";
import { migrations as timelineMigrations } from "../../timeline/storage";
import { stampTargets } from "../../timeline/target-work";
import { readIssueHours } from "./hours";

const hour = 3_600_000;
const epoch = Date.parse("2026-12-25T00:00:00.000Z");
const from = epoch;
const to = epoch + 6 * hour;
const generation = "first";
const host = "alpha";

/** What the hours reader takes from a selection: the generation its prepared rows must carry. */
const read = { receipt: { generation } } as SelectionRead;

/**
 * A read model whose prepared issue ties are direct ties only, as the Timeline writes them.
 * `tie` ties one session to one issue for the whole window; `work` gives that session a whole
 * measured hour. Only a model or tool state of the current classifier counts as work, so the
 * rows carry that classifier; anything else would read as unknown time, not as hours.
 */
function model() {
  const open = openModel(":memory:", timelineMigrations);
  const { db } = open;
  db.query("UPDATE generation SET id = ?1, work_sums_generation_id = ?1").run(generation);
  db.run(
    "INSERT INTO issue_ancestors (ancestor, issue_key) VALUES ('DEMO-1','DEMO-2'),('DEMO-1','DEMO-3')"
  );
  const tie = (target: string, session: string) =>
    db.run(
      `INSERT INTO timeline_ties (kind, target, host, session_id, from_at, to_at)
        VALUES ('issue', ?, ?, ?, ?, ?)`,
      [target, host, session, from, to]
    );
  const work = (session: string, at: number, ms: number) => {
    db.run(
      "INSERT OR IGNORE INTO session_work_coverage (host, session_id, complete_through) VALUES (?, ?, ?)",
      [host, session, to]
    );
    db.run(
      `INSERT INTO work_hours (host, session_id, hour, state, classifier_tag, ms, slope, edges)
        VALUES (?, ?, ?, 'model', ?, ?, 0, NULL)`,
      [host, session, at, workTimeClassification.classifierVersion, ms]
    );
  };
  stampTargets(db, generation, null);
  return { db, tie, work, close: () => open.close() };
}

test("a row's hours are the tree's: the root's tie and every descendant's, summed once each", () => {
  const { db, tie, work, close } = model();
  try {
    // A session on the root and one on each descendant: a direct read sees the root's alone.
    tie("DEMO-1", "s0");
    tie("DEMO-2", "s1");
    tie("DEMO-3", "s2");
    work("s0", epoch + hour, 60_000);
    work("s1", epoch + hour, 1_800_000);
    work("s2", epoch + 2 * hour, 900_000);
    const rows = readIssueHours(db, read, ["DEMO-1", "DEMO-9"], from, to) ?? expect.unreachable();
    expect(rows.get("DEMO-1")).toBe(60_000 + 1_800_000 + 900_000);
    // A direct-only read would report the root's own tie alone, which this rejects.
    expect(rows.get("DEMO-1")).not.toBe(60_000);
    // A tree with no measured tie gets no number, never a zero.
    expect(rows.has("DEMO-9")).toBe(false);
  } finally {
    close();
  }
});

test("one session tied to two issues of a tree counts once, and two distinct sessions sum", () => {
  // The tester's case: one session is tied to both descendants of DEMO-1 with one measured
  // hour. Adding the per-issue aggregates counts it twice (120,000 ms); merging the tree's
  // periods per host and session, as the Timeline does, counts it once (60,000 ms).
  const shared = model();
  try {
    shared.tie("DEMO-2", "s1");
    shared.tie("DEMO-3", "s1");
    shared.work("s1", epoch + hour, 60_000);
    const rows = readIssueHours(shared.db, read, ["DEMO-1"], from, to) ?? expect.unreachable();
    expect(rows.get("DEMO-1")).toBe(60_000);
    expect(rows.get("DEMO-1")).not.toBe(120_000);
  } finally {
    shared.close();
  }
  const distinct = model();
  try {
    distinct.tie("DEMO-2", "s1");
    distinct.tie("DEMO-3", "s2");
    distinct.work("s1", epoch + hour, 60_000);
    distinct.work("s2", epoch + hour, 60_000);
    const rows = readIssueHours(distinct.db, read, ["DEMO-1"], from, to) ?? expect.unreachable();
    expect(rows.get("DEMO-1")).toBe(120_000);
  } finally {
    distinct.close();
  }
});

test("the hours are not known when the prepared rows are not this generation's", () => {
  const { db, tie, work, close } = model();
  try {
    tie("DEMO-1", "s0");
    work("s0", epoch + hour, 60_000);
    expect(readIssueHours(db, read, ["DEMO-1"], from, to)).not.toBeNull();
    stampTargets(db, "another", null);
    expect(readIssueHours(db, read, ["DEMO-1"], from, to)).toBeNull();
    // An empty list reads the same source, so it answers the same way.
    expect(readIssueHours(db, read, [], from, to)).toBeNull();
  } finally {
    close();
  }
});

test("the hours are not known when the prepared rows start after the period", () => {
  const { db, tie, work, close } = model();
  try {
    tie("DEMO-2", "s1");
    work("s1", epoch + hour, 1_800_000);
    work("s1", epoch + 2 * hour, 900_000);
    stampTargets(db, generation, from + hour);
    expect(readIssueHours(db, read, ["DEMO-1"], from, to)).toBeNull();
    stampTargets(db, generation, from);
    expect(readIssueHours(db, read, ["DEMO-1"], from, to)?.get("DEMO-1")).toBe(2_700_000);
  } finally {
    close();
  }
});

test("an earlier hours read does not use the generation-end tree", () => {
  const { db, tie, work, close } = model();
  try {
    db.run("UPDATE generation SET end_at = ?, observed_at = ?", [to, to]);
    db.run("INSERT INTO issue_tree_read VALUES (NULL, 'complete', NULL, ?, ?, ?)", [
      to,
      to,
      generation,
    ]);
    // While a tree read is staged, `issue_ancestors` holds the walk over the checked parents
    // alone, so the census's tree replaces the snapshot links that `model()` wrote.
    db.run("DELETE FROM issue_ancestors");
    db.run("INSERT INTO issue_ancestors VALUES ('DEMO-1', 'DEMO-3')");
    tie("DEMO-1", "root-session");
    tie("DEMO-3", "child-session");
    work("root-session", from + hour, 60_000);
    work("child-session", from + hour, 120_000);
    expect(readIssueHours(db, read, ["DEMO-1"], from, to - hour)?.get("DEMO-1")).toBe(60_000);
    expect(readIssueHours(db, read, ["DEMO-1"], from, to)?.get("DEMO-1")).toBe(180_000);
  } finally {
    close();
  }
});
