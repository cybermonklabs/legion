import { expect, test } from "bun:test";
import { iso } from "../../selection";
import type { GradePushes, ListedPush } from "./graded";
import { gradeBaselineMs } from "./grades";
import { graderCountsOf } from "./record";

const unlisted = "this test reads no CI grade listing";
/** The reason beside a known count that no CI grade listing checks. */
const unchecked = `the CI grades do not name the window's pushes (${unlisted}), so the count does not check for an endpoint push whose grade failed, one that CI is still grading, or one whose grading saved no result`;
/** Why a reading with the recorder's not-graded mark gives no count where no listing is read. */
const marked =
  "holds ci.not_graded, the recorder's mark of a push that CI did not grade, of the zero that a submission's fault scores, or of pushes at one time whose order it could not prove";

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
  expect(graderCountsOf(readings, from, to, null, unlisted).points).toEqual({
    start: 10,
    end: 15,
    added: 5,
    from: iso(from - 3 * hour),
    through: iso(from + 5 * hour),
    coversWindow: true,
    total: 54,
    reason: unchecked,
  });
  // Control: without the standing reading, the window's oldest starts the change, and the count
  // does not cover the window's start.
  expect(graderCountsOf(readings.slice(1), from, to, null, unlisted).points).toMatchObject({
    start: 12,
    end: 15,
    added: 3,
    from: iso(from + hour),
    coversWindow: false,
    reason: unchecked,
  });
});

test("the standing reading may be exactly seven days old, and one a millisecond older does not count", () => {
  const inWindow = reading(from + hour, { "checked.points": 15 });
  const edge = reading(from - gradeBaselineMs, { "checked.points": 10 });
  expect(graderCountsOf([edge, inWindow], from, to, null, unlisted).points).toMatchObject({
    start: 10,
    added: 5,
    coversWindow: true,
  });
  const older = reading(from - gradeBaselineMs - 1, { "checked.points": 10 });
  const one = graderCountsOf([older, inWindow], from, to, null, unlisted).points;
  expect(one).toMatchObject({ start: null, end: 15, added: null, coversWindow: null });
  expect(one.reason).toContain("fewer than two readings");
});

test("a window with one reading and no standing reading, or with none, has an unknown change with its reason, never 0", () => {
  const one = graderCountsOf(
    [reading(from + hour, { "checked.points": 15 })],
    from,
    to,
    null,
    unlisted
  );
  expect(one.points).toMatchObject({ added: null, end: 15, through: iso(from + hour) });
  expect(one.points.reason).toContain("seven days before the window");
  // A standing reading with no reading in the window: no graded commit in the window, so the change
  // is unknown, not 0. The standing value shows as the start.
  const none = graderCountsOf(
    [reading(from - hour, { "checked.points": 15 })],
    from,
    to,
    null,
    unlisted
  );
  expect(none.points).toMatchObject({ start: 15, end: null, added: null, through: null });
  expect(none.points.reason).toContain("no reading of the record is in the window");
  // A reading at the window's end is after it.
  const atEnd = graderCountsOf(
    [reading(from - hour, { "checked.points": 10 }), reading(to, { "checked.points": 15 })],
    from,
    to,
    null,
    unlisted
  );
  expect(atEnd.points.added).toBeNull();
});

test("the grader may count fewer at the window's end: the change is negative", () => {
  const readings = [
    reading(from - hour, { "checked.points": 20 }),
    reading(from + hour, { "checked.points": 15 }),
  ];
  expect(graderCountsOf(readings, from, to, null, unlisted).points).toMatchObject({
    start: 20,
    end: 15,
    added: -5,
    reason: unchecked,
  });
});

test("proved functions are functions.proved plus functions.linked at judged readings, with linked and unmeasured beside them", () => {
  const readings = [
    reading(from - hour, judged(30, 10, 100)),
    reading(from + hour, judged(40, 12, 95)),
  ];
  expect(graderCountsOf(readings, from, to, null, unlisted).functions).toEqual({
    start: 40,
    end: 52,
    added: 12,
    from: iso(from - hour),
    through: iso(from + hour),
    coversWindow: true,
    total: 480,
    reason: unchecked,
    linked: 12,
    unmeasured: 95,
  });
  // Not judged: the grader gave no verdicts at the window's newest reading, so the count is not
  // known, and the judged reading before it does not stand in.
  const unjudged = [...readings, reading(from + 2 * hour, judged(90, 90, 0, 0))];
  expect(graderCountsOf(unjudged, from, to, null, unlisted).functions).toMatchObject({
    end: null,
    added: null,
    through: null,
    linked: null,
    unmeasured: null,
  });
  // Control: judged, the newest reading ends the count.
  const all = unjudged.map((r) => ({ ...r, values: { ...r.values, "functions.judged": 1 } }));
  expect(graderCountsOf(all, from, to, null, unlisted).functions.end).toBe(180);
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
    null,
    unlisted
  );
  for (const count of [counts.points, counts.functions]) {
    expect(count).toMatchObject({ start: null, end: null, added: null });
    expect(count.reason).toContain(`newest reading of the record, at ${iso(from + hour)}`);
  }
  // A judged reading that lacks functions.unmeasured holds no verdicts the tool can show.
  const { "functions.unmeasured": _left, ...partial } = judged(40, 12, 95);
  expect(
    graderCountsOf([reading(from + hour, partial)], from, to, null, unlisted).functions.end
  ).toBeNull();
});

test("each count the tool reads is a whole number of 0 or more, or the reading does not hold it", () => {
  const counted = (values: Values) =>
    graderCountsOf(
      [reading(from - hour, values), reading(from + hour, values)],
      from,
      to,
      null,
      unlisted
    );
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
  const count = graderCountsOf([standing, graded, notGraded], from, to, null, unlisted).points;
  expect(count).toMatchObject({ start: 5, end: null, added: null, through: null });
  expect(count.reason).toBe(
    `the window's newest reading of the record, at ${iso(from + 2 * hour)}, ${marked}, so it gives no point theorem count, and no older reading stands in for it`
  );
  // A push with only the mark, because no source of its result was ok, ends the count too.
  const markOnly = reading(from + 2 * hour, { "ci.not_graded": 1 });
  expect(
    graderCountsOf([standing, graded, markOnly], from, to, null, unlisted).points.added
  ).toBeNull();
  // Control: without the ungraded push, the graded one ends the count.
  expect(graderCountsOf([standing, graded], from, to, null, unlisted).points.added).toBe(2);
});

test("the newest push in the seven days before the window starts each count: one that does not hold it leaves the count unknown", () => {
  const older = reading(from - 3 * hour, { "checked.points": 5 });
  const notGraded = reading(from - hour, { "ci.not_graded": 1 });
  const graded = reading(from + hour, { "checked.points": 14 });
  const count = graderCountsOf([older, notGraded, graded], from, to, null, unlisted).points;
  expect(count).toMatchObject({ start: null, end: 14, added: null, from: null });
  expect(count.reason).toContain(
    `the newest reading of the record in the seven days before the window, at ${iso(from - hour)}, ${marked}`
  );
  // Control: without the ungraded push, the older standing push starts the count.
  expect(graderCountsOf([older, graded], from, to, null, unlisted).points.added).toBe(9);
});

test("with no push in the seven days before the window, the window's oldest push starts each count: one that does not hold it leaves the count unknown", () => {
  const notGraded = reading(from + hour, { "ci.not_graded": 1 });
  const first = reading(from + 2 * hour, { "checked.points": 10 });
  const last = reading(from + 3 * hour, { "checked.points": 15 });
  // As in the CI grades, a push that CI did not grade is still the oldest push of the window, and
  // no later push stands in for it.
  const ungraded = graderCountsOf([notGraded, first, last], from, to, null, unlisted).points;
  expect(ungraded).toMatchObject({ start: null, end: 15, added: null, from: null });
  expect(ungraded.reason).toBe(
    `the window's oldest reading of the record, at ${iso(from + hour)}, ${marked}, so it gives no point theorem count, and no other reading stands in for it`
  );
  // Control: without the ungraded push, the oldest push starts the count.
  expect(graderCountsOf([first, last], from, to, null, unlisted).points).toMatchObject({
    start: 10,
    end: 15,
    added: 5,
    coversWindow: false,
  });
  // One push is not enough to start and end a change.
  const one = graderCountsOf([last], from, to, null, unlisted).points;
  expect(one).toMatchObject({ start: null, end: 15, added: null });
  expect(one.reason).toContain("fewer than two readings");
  // The oldest push that holds other counts but not this one leaves the change unknown too.
  const unheld = reading(from + hour, { "checked.built.proofs": 3 });
  const count = graderCountsOf([unheld, first, last], from, to, null, unlisted).points;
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
  const known = graderCountsOf(readings, from, to, readAt, unlisted).points;
  expect(known.added).toBe(5);
  expect(known.reason).toBe(
    `${unchecked}; the record was last read at ${iso(readAt)}, so a grade after that read is not counted`
  );
  const unknown = graderCountsOf(readings.slice(0, 1), from, to, readAt, unlisted).points;
  expect(unknown.added).toBeNull();
  expect(unknown.reason).toContain("no reading of the record is in the window");
  expect(unknown.reason).toContain(`the record was last read at ${iso(readAt)}`);
  // Control: not past the read, a known count has only the reason that no listing checks it.
  expect(graderCountsOf(readings, from, to, null, unlisted).points.reason).toBe(unchecked);
});

test("a reason names the key a reading lacks, a functions.judged other than 1, or a value that is not a whole number", () => {
  const newestReason = (values: Values, kind: "points" | "functions") =>
    graderCountsOf(
      [reading(from - hour, judged(30, 10, 100)), reading(from + hour, values)],
      from,
      to,
      null,
      unlisted
    )[kind].reason;
  const { "functions.unmeasured": _, ...noUnmeasured } = judged(40, 12, 95);
  expect(newestReason(noUnmeasured, "functions")).toContain(
    "does not hold functions.unmeasured, so it gives no proved function count"
  );
  expect(newestReason(judged(40, 12, 2.5), "functions")).toContain(
    "holds functions.unmeasured 2.5, which is not a whole number of 0 or more"
  );
  expect(newestReason(judged(40, 12, 95, 0), "functions")).toContain(
    "holds functions.judged 0, not 1, so the grader judged no function there"
  );
  expect(newestReason({ "checked.points": -3 }, "points")).toContain(
    "holds checked.points -3, which is not a whole number of 0 or more"
  );
  expect(newestReason({ "checked.built.proofs": 3 }, "points")).toContain(
    "does not hold checked.points"
  );
  expect(newestReason({ "ci.not_graded": 1 }, "points")).toContain(marked);
});

test("without a grade listing, a reading with the not-graded mark gives no count, also beside counts", () => {
  const standing = reading(from - hour, { "checked.points": 10 });
  // The recorder writes the mark beside the counts of a submission's graded zero, and at the one
  // step of two pushes at one time whose order it could not prove, beside the counts already there.
  for (const [values, unmarkedAdded] of [
    [{ "checked.points": 0, ...judged(0, 0, 100), "ci.not_graded": 1 }, -10],
    [{ "checked.points": 17, ...judged(40, 12, 95), "ci.not_graded": 1 }, 7],
  ] as const) {
    const counts = graderCountsOf(
      [standing, reading(from + hour, values)],
      from,
      to,
      null,
      unlisted
    );
    expect([counts.points.added, counts.functions.added]).toEqual([null, null]);
    expect(counts.points.reason).toContain(marked);
    // Control: the same reading without the mark gives the count.
    const { "ci.not_graded": _, ...unmarked } = values;
    const control = graderCountsOf(
      [standing, reading(from + hour, unmarked)],
      from,
      to,
      null,
      unlisted
    );
    expect(control.points.added).toBe(unmarkedAdded);
  }
});

test("without a grade listing, of two readings at one time the one with the higher step is the newer push", () => {
  const standing = { at: from - hour, step: 1, values: { "checked.points": 10 } };
  const at = from + 9 * hour;
  const count = (lowStep: number, highStep: number) =>
    graderCountsOf(
      [
        standing,
        { at, step: lowStep, values: { "checked.points": 17 } },
        { at, step: highStep, values: { "checked.points": 20 } },
      ],
      from,
      to,
      null,
      unlisted
    ).points.added;
  expect(count(2, 3)).toBe(10);
  // Control: with the steps the other way round, the other reading is the newer push.
  expect(count(3, 2)).toBe(7);
});

// The CI grade listing's pushes, as `readGraded` gives them: each reading of the record names its
// push by the first 12 hex digits of its commit as a number (`sample.revision12`).
const commitOf = (name: string) => new Bun.CryptoHasher("sha1").update(name).digest("hex");
const push = (name: string, at: number, grade: string | null = null): ListedPush => ({
  commit: commitOf(name),
  at,
  grade,
});
const stored = (name: string, at: number, step: number, values: Values) => ({
  at,
  step,
  values: { ...values, "sample.revision12": Number.parseInt(commitOf(name).slice(0, 12), 16) },
});
const listing = (
  prior: ListedPush | null,
  oldest: ListedPush | null,
  newest: ListedPush | null
): Exclude<GradePushes, string> => ({ prior, oldest, newest, caveat: null });

test("with a grade listing, the record counts between the listed pushes, found by their revision", () => {
  const readings = [
    stored("standing", from - 6 * hour, 1, { "checked.points": 10 }),
    stored("first-in", from + 2 * hour, 2, { "checked.points": 12 }),
    stored("last-in", from + 9 * hour, 3, { "checked.points": 17 }),
  ];
  const listed = listing(push("standing", from - 6 * hour), null, push("last-in", from + 9 * hour));
  expect(graderCountsOf(readings, from, to, null, listed).points).toEqual({
    start: 10,
    end: 17,
    added: 7,
    from: iso(from - 6 * hour),
    through: iso(from + 9 * hour),
    coversWindow: true,
    total: null,
    reason: null,
  });
  // With no push before the window, the listing's oldest graded push starts the change, not the
  // record's oldest reading.
  const oldest = listing(null, push("first-in", from + 2 * hour), push("last-in", from + 9 * hour));
  expect(graderCountsOf(readings, from, to, null, oldest).points).toMatchObject({
    start: 12,
    added: 5,
    coversWindow: false,
    reason: null,
  });
});

test("a listed push the record holds no reading of leaves the change unknown, and no older reading stands in", () => {
  const standing = stored("standing", from - 6 * hour, 1, { "checked.points": 10 });
  const firstIn = stored("first-in", from + 2 * hour, 2, { "checked.points": 10 });
  // The newest push saved no result, so the recorder wrote nothing for it.
  const newest = graderCountsOf(
    [standing, firstIn],
    from,
    to,
    null,
    listing(push("standing", from - 6 * hour), null, push("last-in", from + 9 * hour))
  ).points;
  expect(newest).toMatchObject({ end: null, added: null, coversWindow: null, through: null });
  expect(newest.reason).toBe(
    `the record holds no reading of the window's newest push that the CI grades list, ${commitOf("last-in").slice(0, 12)} at ${iso(from + 9 * hour)}, and no other reading stands in for it`
  );
  // The newest push of the seven days before the window saved no result; an older one holds 8.
  const older = stored("older", from - 30 * hour, 1, { "checked.points": 8 });
  const last = stored("last-in", from + 9 * hour, 3, { "checked.points": 17 });
  const prior = graderCountsOf(
    [older, firstIn, last],
    from,
    to,
    null,
    listing(push("standing", from - 6 * hour), null, push("last-in", from + 9 * hour))
  ).points;
  expect(prior).toMatchObject({ start: null, end: 17, added: null });
  expect(prior.reason).toContain(
    "the record holds no reading of the newest push in the seven days before the window that the CI grades list"
  );
  // Control: with the readings of the listed pushes, both counts are known.
  expect(
    graderCountsOf(
      [standing, firstIn, last],
      from,
      to,
      null,
      listing(push("standing", from - 6 * hour), null, push("last-in", from + 9 * hour))
    ).points.added
  ).toBe(7);
});

test("a listed push later than the record's newest reading, such as one graded after the record's read, leaves the change unknown", () => {
  const readings = [
    stored("standing", from - 6 * hour, 1, { "checked.points": 10 }),
    stored("first-in", from + 2 * hour, 2, { "checked.points": 12 }),
  ];
  const count = graderCountsOf(
    readings,
    from,
    to,
    null,
    listing(push("standing", from - 6 * hour), null, push("late", to - hour))
  ).points;
  expect(count).toMatchObject({ added: null, through: null });
  expect(count.reason).toContain("the record holds no reading of the window's newest push");
});

test("of two pushes at one time, the listing's newer push ends the count, whatever the record's steps", () => {
  const readings = [
    stored("standing", from - 6 * hour, 1, { "checked.points": 10 }),
    stored("same-a", from + 9 * hour, 3, { "checked.points": 17 }),
    stored("same-b", from + 9 * hour, 2, { "checked.points": 20 }),
  ];
  const listed = (newest: string) =>
    listing(push("standing", from - 6 * hour), null, push(newest, from + 9 * hour));
  expect(graderCountsOf(readings, from, to, null, listed("same-b")).points.added).toBe(10);
  expect(graderCountsOf(readings, from, to, null, listed("same-a")).points.added).toBe(7);
});

test("a listing with no push in the window, or with nothing to start the change, leaves it unknown", () => {
  const readings = [stored("first-in", from + 2 * hour, 1, { "checked.points": 12 })];
  const none = graderCountsOf(readings, from, to, null, listing(null, null, null)).points;
  expect(none).toMatchObject({ added: null, end: null });
  expect(none.reason).toBe("the CI grades list no push in the window");
  const start = graderCountsOf(
    readings,
    from,
    to,
    null,
    listing(null, null, push("first-in", from + 2 * hour))
  ).points;
  expect(start).toMatchObject({ added: null, end: 12 });
  expect(start.reason).toContain(
    "the CI grades list no push in the seven days before the window and fewer than two graded pushes in it"
  );
});

test("a listed push whose grade does not stand leaves the change unknown, also where the record holds its counts", () => {
  const readings = [
    stored("standing", from - 6 * hour, 1, { "checked.points": 10 }),
    stored("first-in", from + 2 * hour, 2, { "checked.points": 12 }),
    stored("last-in", from + 9 * hour, 3, { "checked.points": 17 }),
  ];
  const standing = (grade: string | null) => push("standing", from - 6 * hour, grade);
  const firstIn = (grade: string | null) => push("first-in", from + 2 * hour, grade);
  const lastIn = (grade: string | null) => push("last-in", from + 9 * hour, grade);
  // A red grading run whose collector counted: the record holds its counts, but its grade failed.
  const failed = "the grade failed";
  // A push CI is still grading, which the record may not hold yet.
  const grading = "the run has no standing grade: unknown, result_missing";
  for (const [listed, words, at] of [
    [listing(standing(null), null, lastIn(failed)), "the window's newest push", from + 9 * hour],
    [listing(standing(null), null, lastIn(grading)), "the window's newest push", from + 9 * hour],
    [
      listing(standing(failed), null, lastIn(null)),
      "the newest push in the seven days before the window",
      from - 6 * hour,
    ],
    [
      listing(standing(grading), null, lastIn(null)),
      "the newest push in the seven days before the window",
      from - 6 * hour,
    ],
    [
      listing(null, firstIn(failed), lastIn(null)),
      "the window's oldest graded push",
      from + 2 * hour,
    ],
  ] as const) {
    const counts = graderCountsOf(readings, from, to, null, listed);
    expect([counts.points.added, counts.functions.added]).toEqual([null, null]);
    const endpoint = [listed.prior, listed.oldest, listed.newest].find((one) => one?.grade);
    const name = endpoint?.commit?.slice(0, 12);
    expect(counts.points.reason).toBe(
      `the CI grades give ${words}, ${name} at ${iso(at)}, no grade that stands (${endpoint?.grade}), so the record gives no count there, and no other reading stands in for it`
    );
  }
  // Control: the same pushes, each with a grade that stands, give the record's change.
  expect(
    graderCountsOf(readings, from, to, null, listing(standing(null), null, lastIn(null))).points
      .added
  ).toBe(7);
  expect(
    graderCountsOf(readings, from, to, null, listing(null, firstIn(null), lastIn(null))).points
      .added
  ).toBe(5);
});

test("with a grade listing, the not-graded mark beside a push's counts does not decide; the push's grade does", () => {
  // Two pushes at one time: the recorder marked their one step, beside the counts of the push it
  // wrote first, and the listing names that push, with a grade that stands, as the newer one.
  const readings = [
    stored("standing", from - 6 * hour, 1, { "checked.points": 10 }),
    stored("same-a", from + 9 * hour, 2, { "checked.points": 17, "ci.not_graded": 1 }),
  ];
  const listed = (newest: string) =>
    listing(push("standing", from - 6 * hour), null, push(newest, from + 9 * hour));
  expect(graderCountsOf(readings, from, to, null, listed("same-a")).points.added).toBe(7);
  // Where the listing's newer push is the other one, the record holds no reading of it.
  const other = graderCountsOf(readings, from, to, null, listed("same-b")).points;
  expect(other.added).toBeNull();
  expect(other.reason).toContain("the record holds no reading of the window's newest push");
  // Control: without a listing, the marked reading gives no count.
  expect(graderCountsOf(readings, from, to, null, unlisted).points.reason).toContain(marked);
});
