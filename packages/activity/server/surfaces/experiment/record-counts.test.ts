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
  expect(one.reason).toContain("fewer than two readings");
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
  // Not judged: the grader gave no verdicts at the window's newest reading, so the count is not
  // known, and the judged reading before it does not stand in.
  const unjudged = [...readings, reading(from + 2 * hour, judged(90, 90, 0, 0))];
  expect(graderCountsOf(unjudged, from, to, null).functions).toMatchObject({
    end: null,
    added: null,
    through: null,
    linked: null,
    unmeasured: null,
  });
  // Control: judged, the newest reading ends the count.
  const all = unjudged.map((r) => ({ ...r, values: { ...r.values, "functions.judged": 1 } }));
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
    expect(count.reason).toContain(`newest reading of the record, at ${iso(from + hour)}`);
  }
  // A judged reading that lacks functions.unmeasured holds no verdicts the tool can show.
  const { "functions.unmeasured": _left, ...partial } = judged(40, 12, 95);
  expect(graderCountsOf([reading(from + hour, partial)], from, to, null).functions.end).toBeNull();
});

test("each count the tool reads is a whole number of 0 or more, or the reading does not hold it", () => {
  const counted = (values: Values) =>
    graderCountsOf([reading(from - hour, values), reading(from + hour, values)], from, to, null);
  for (const unmeasured of [2.5, -1])
    expect([unmeasured, counted(judged(40, 12, unmeasured)).functions.end]).toEqual([
      unmeasured,
      null,
    ]);
  for (const [proved, linked] of [
    [40.5, 12],
    [40, -12],
  ] as const)
    expect([proved, linked, counted(judged(proved, linked, 95)).functions.end]).toEqual([
      proved,
      linked,
      null,
    ]);
  for (const points of [12.5, -3])
    expect([points, counted({ "checked.points": points }).points.end]).toEqual([points, null]);
  // Control: whole counts of 0 or more are counts.
  expect(counted(judged(40, 12, 0)).functions.end).toBe(52);
  expect(counted({ "checked.points": 0 }).points.end).toBe(0);
});

test("the window's newest push ends each count: one whose reading does not hold it leaves the count unknown, and no older push stands in", () => {
  const standing = reading(from - hour, { "checked.points": 5 });
  const graded = reading(from + hour, { "checked.points": 7 });
  // The recorder writes a push that CI did not grade with its build counts, when the build is ok,
  // and the not-graded mark, but no point count.
  const notGraded = reading(from + 2 * hour, { "checked.built.proofs": 9, "ci.not_graded": 1 });
  const count = graderCountsOf([standing, graded, notGraded], from, to, null).points;
  expect(count).toMatchObject({ start: 5, end: null, added: null, through: null });
  expect(count.reason).toBe(
    `the window's newest reading of the record, at ${iso(from + 2 * hour)}, does not hold the grader's point theorems (checked.points), and no older reading stands in for it`
  );
  // A push with only the mark, because no source of its result was ok, ends the count too.
  const markOnly = reading(from + 2 * hour, { "ci.not_graded": 1 });
  expect(graderCountsOf([standing, graded, markOnly], from, to, null).points.added).toBeNull();
  // Control: without the ungraded push, the graded one ends the count.
  expect(graderCountsOf([standing, graded], from, to, null).points.added).toBe(2);
});

test("the newest push in the seven days before the window starts each count: one that does not hold it leaves the count unknown", () => {
  const older = reading(from - 3 * hour, { "checked.points": 5 });
  const notGraded = reading(from - hour, { "ci.not_graded": 1 });
  const graded = reading(from + hour, { "checked.points": 14 });
  const count = graderCountsOf([older, notGraded, graded], from, to, null).points;
  expect(count).toMatchObject({ start: null, end: 14, added: null, from: null });
  expect(count.reason).toContain(
    `the newest reading of the record in the seven days before the window, at ${iso(from - hour)}, does not hold`
  );
  // Control: without the ungraded push, the older standing push starts the count.
  expect(graderCountsOf([older, graded], from, to, null).points.added).toBe(9);
});

test("with no push in the seven days before the window, the window's oldest push starts each count: one that does not hold it leaves the count unknown", () => {
  const notGraded = reading(from + hour, { "ci.not_graded": 1 });
  const first = reading(from + 2 * hour, { "checked.points": 10 });
  const last = reading(from + 3 * hour, { "checked.points": 15 });
  // As in the CI grades, a push that CI did not grade is still the oldest push of the window, and
  // no later push stands in for it.
  const ungraded = graderCountsOf([notGraded, first, last], from, to, null).points;
  expect(ungraded).toMatchObject({ start: null, end: 15, added: null, from: null });
  expect(ungraded.reason).toBe(
    `the window's oldest reading of the record, at ${iso(from + hour)}, does not hold the grader's point theorems (checked.points), and no other reading stands in for it`
  );
  // Control: without the ungraded push, the oldest push starts the count.
  expect(graderCountsOf([first, last], from, to, null).points).toMatchObject({
    start: 10,
    end: 15,
    added: 5,
    coversWindow: false,
  });
  // One push is not enough to start and end a change.
  const one = graderCountsOf([last], from, to, null).points;
  expect(one).toMatchObject({ start: null, end: 15, added: null });
  expect(one.reason).toContain("fewer than two readings");
  // The oldest push that holds other counts but not this one leaves the change unknown too.
  const unheld = reading(from + hour, { "checked.built.proofs": 3 });
  const count = graderCountsOf([unheld, first, last], from, to, null).points;
  expect(count).toMatchObject({ start: null, added: null });
  expect(count.reason).toContain(
    `the window's oldest reading of the record, at ${iso(from + hour)}`
  );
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
