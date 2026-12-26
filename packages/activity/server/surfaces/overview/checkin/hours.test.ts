import { expect, test } from "bun:test";
import { workTimeClassification } from "../../../../shared/timeline";
import { openModel } from "../../../model";
import type { SelectionRead } from "../../../selection";
import { migrations as timelineMigrations } from "../../timeline/storage";
import { effortByKey, stampTargets, targetWork } from "../../timeline/target-work";
import { readIssueHours } from "./hours";

const hour = 3_600_000;
const epoch = Date.parse("2026-12-25T00:00:00.000Z");
const from = epoch;
const to = epoch + 6 * hour;
const generation = "first";

/** What the hours reader takes from a selection: the generation its prepared rows must carry. */
const read = { receipt: { generation } } as SelectionRead;

/**
 * A read model whose prepared issue ties are direct ties only, as the Timeline writes them: the
 * root has one tied session, a descendant has the rest, and a second root has none at all.
 */
function model() {
  const open = openModel(":memory:", timelineMigrations);
  const { db } = open;
  db.query("UPDATE generation SET id = ?").run(generation);
  db.run(
    "INSERT INTO issue_ancestors (ancestor, issue_key) VALUES ('DEMO-1','DEMO-2'),('DEMO-1','DEMO-3')"
  );
  // Only a model or tool state of the current classifier counts as work, so the prepared rows
  // carry that classifier; anything else would read as unknown time, not as hours.
  const hours = (target: string, at: number, ms: number) =>
    db.run(
      `INSERT INTO timeline_target_hours (kind, target, hour, state, classifier_tag, ms)
        VALUES ('issue', ?, ?, 'model', ?, ?)`,
      [target, at, workTimeClassification.classifierVersion, ms]
    );
  hours("DEMO-1", epoch + hour, 60_000);
  hours("DEMO-2", epoch + hour, 1_800_000);
  hours("DEMO-3", epoch + 2 * hour, 900_000);
  stampTargets(db, generation, null);
  return { db, close: () => open.close() };
}

test("a row's hours are the tree's, the same total the Timeline reads for that root", () => {
  const { db, close } = model();
  try {
    const rows = readIssueHours(db, read, ["DEMO-1", "DEMO-9"], from, to) ?? expect.unreachable();
    // The Timeline's own reader over the same root and its descendants, at the same generation
    // and period: the row must say what it says.
    const timeline = effortByKey(
      (targetWork(db, generation, "issue", ["DEMO-1", "DEMO-2", "DEMO-3"], from, to) ?? []).map(
        (row) => ({ ...row, rowKey: "DEMO-1" })
      )
    );
    expect(rows.get("DEMO-1")).toBe(timeline.get("DEMO-1") ?? expect.unreachable());
    expect(rows.get("DEMO-1")).toBe(60_000 + 1_800_000 + 900_000);
    // A direct-only read would report the root's own tie alone, which this rejects.
    expect(rows.get("DEMO-1")).not.toBe(60_000);
    // A tree the prepared rows measure nothing for gets no number, never a zero.
    expect(rows.has("DEMO-9")).toBe(false);
  } finally {
    close();
  }
});

test("the hours are not known when the prepared rows are not this generation's", () => {
  const { db, close } = model();
  try {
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
  const { db, close } = model();
  try {
    stampTargets(db, generation, from + hour);
    expect(readIssueHours(db, read, ["DEMO-1"], from, to)).toBeNull();
    stampTargets(db, generation, from);
    expect(readIssueHours(db, read, ["DEMO-1"], from, to)?.get("DEMO-1")).toBe(2_760_000);
  } finally {
    close();
  }
});
