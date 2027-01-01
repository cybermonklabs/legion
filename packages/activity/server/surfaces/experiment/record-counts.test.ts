import { expect, test } from "bun:test";
import { iso } from "../../selection";
import { gradeBaselineMs } from "./grades";
import { graderCountsOf } from "./record";

const hour = 3_600_000;
const from = Date.parse("2026-12-26T00:00:00Z");
const to = from + 24 * hour;

type Values = Parameters<typeof graderCountsOf>[0][number]["values"];
const reading = (at: number, values: Values) => ({ at, step: 1, values });
/** A reading of the grader's functions with every level, judged unless `verdicts` is not 1. */
const judged = (proved: number, linked: number, unmeasured: number, verdicts = 1): Values => ({
  "functions.proved": proved,
  "functions.linked": linked,
  "functions.not_proved": 7,
  "functions.unmeasured": unmeasured,
  "functions.judged": verdicts,
  "total.functions": 480,
});

test("a standing reading in the seven days before the window starts the change, and the window's newest ends it", () => {
  const readings = [
    reading(from - 3 * hour, { "checked.points": 10, "total.points": 53 }),
    reading(from + hour, { "checked.points": 12, "total.points": 53 }),
    reading(from + 5 * hour, { "checked.points": 15, "total.points": 54 }),
  ];
  expect(graderCountsOf(readings, from, to, null).points).toEqual({
    start: 10,
    end: 15,
    added: 5,
    from: iso(from - 3 * hour),
    through: iso(from + 5 * hour),
    coversWindow: true,
    total: 54,
    reason: null,
  });
  // Control: without the standing reading, the window's oldest starts the change, and the count
  // does not cover the window's start.
  expect(graderCountsOf(readings.slice(1), from, to, null).points).toMatchObject({
    start: 12,
    end: 15,
    added: 3,
    from: iso(from + hour),
    coversWindow: false,
    reason: null,
  });
});

test("the standing reading may be exactly seven days old, and one a millisecond older does not count", () => {
  const inWindow = reading(from + hour, { "checked.points": 15 });
  const edge = reading(from - gradeBaselineMs, { "checked.points": 10 });
  expect(graderCountsOf([edge, inWindow], from, to, null).points).toMatchObject({
    start: 10,
    added: 5,
    coversWindow: true,
  });
  const older = reading(from - gradeBaselineMs - 1, { "checked.points": 10 });
  const one = graderCountsOf([older, inWindow], from, to, null).points;
  expect(one).toMatchObject({ start: null, end: 15, added: null, coversWindow: null });
  expect(one.reason).toContain("the window holds only one");
});

test("a window with one reading and no standing reading, or with none, has an unknown change with its reason, never 0", () => {
  const one = graderCountsOf([reading(from + hour, { "checked.points": 15 })], from, to, null);
  expect(one.points).toMatchObject({ added: null, end: 15, through: iso(from + hour) });
  expect(one.points.reason).toContain("seven days before the window");
  // A standing reading with no reading in the window: no graded commit in the window, so the change
  // is unknown, not 0. The standing value shows as the start.
  const none = graderCountsOf([reading(from - hour, { "checked.points": 15 })], from, to, null);
  expect(none.points).toMatchObject({ start: 15, end: null, added: null, through: null });
  expect(none.points.reason).toContain("no reading of the record in the window");
  // A reading at the window's end is after it.
  const atEnd = graderCountsOf(
    [reading(from - hour, { "checked.points": 10 }), reading(to, { "checked.points": 15 })],
    from,
    to,
    null
  );
  expect(atEnd.points.added).toBeNull();
});

test("the grader may count fewer at the window's end: the change is negative", () => {
  const readings = [
    reading(from - hour, { "checked.points": 20 }),
    reading(from + hour, { "checked.points": 15 }),
  ];
  expect(graderCountsOf(readings, from, to, null).points).toMatchObject({
    start: 20,
    end: 15,
    added: -5,
    reason: null,
  });
});

test("proved functions are functions.proved plus functions.linked at judged readings, with linked and unmeasured beside them", () => {
  const readings = [
    reading(from - hour, judged(30, 10, 100)),
    reading(from + hour, judged(40, 12, 95)),
    // Not judged: the grader gave no verdicts at this reading, so it is not a count, though it is
    // the window's newest.
    reading(from + 2 * hour, judged(90, 90, 0, 0)),
  ];
  expect(graderCountsOf(readings, from, to, null).functions).toEqual({
    start: 40,
    end: 52,
    added: 12,
    from: iso(from - hour),
    through: iso(from + hour),
    coversWindow: true,
    total: 480,
    reason: null,
    linked: 12,
    unmeasured: 95,
  });
  // Control: judged, the newest reading would end the count.
  const all = readings.map((r) => ({ ...r, values: { ...r.values, "functions.judged": 1 } }));
  expect(graderCountsOf(all, from, to, null).functions.end).toBe(180);
});

test("a count of files that build is never a count of proved functions or point theorems", () => {
  const built = {
    "checked.built.functions": 40,
    "checked.built.proofs": 41,
    "checked.built.links": 42,
    "total.functions": 480,
  };
  const counts = graderCountsOf(
    [reading(from - hour, built), reading(from + hour, built)],
    from,
    to,
    null
  );
  for (const count of [counts.points, counts.functions]) {
    expect(count).toMatchObject({ start: null, end: null, added: null });
    expect(count.reason).toContain("no reading of the record in the window");
  }
  // A judged reading that lacks functions.unmeasured holds no verdicts the tool can show.
  const { "functions.unmeasured": _left, ...partial } = judged(40, 12, 95);
  expect(graderCountsOf([reading(from + hour, partial)], from, to, null).functions.end).toBeNull();
});

test("a window past the record's last read says so beside a known count and beside an unknown one", () => {
  const readAt = from + 6 * hour;
  const readings = [
    reading(from - hour, { "checked.points": 10 }),
    reading(from + hour, { "checked.points": 15 }),
  ];
  const known = graderCountsOf(readings, from, to, readAt).points;
  expect(known.added).toBe(5);
  expect(known.reason).toBe(
    `the record was last read at ${iso(readAt)}, so a grade after that read is not counted`
  );
  const unknown = graderCountsOf(readings.slice(0, 1), from, to, readAt).points;
  expect(unknown.added).toBeNull();
  expect(unknown.reason).toContain("no reading of the record in the window");
  expect(unknown.reason).toContain(`the record was last read at ${iso(readAt)}`);
  // Control: not past the read, a known count has no reason.
  expect(graderCountsOf(readings, from, to, null).points.reason).toBeNull();
});
