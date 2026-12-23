import { expect, test } from "bun:test";
import { issueRowSchema, workTimeParts } from "./timeline";

const zero = { work: 0, waiting: 0, stalled: 0, interrupted: 0, outsideClassifier: 0, unknown: 0 };

test("r6 time parts account for each state without folding wait or gaps into work", () => {
  expect(
    workTimeParts({
      model: 1,
      tool_work: 2,
      message_wait: 4,
      poll_loop: 8,
      parked: 16,
      stalled: 32,
      interrupted: 64,
      outside_classifier: 128,
      future_work: 256,
      constructor: 512,
    })
  ).toEqual({
    work: 3,
    waiting: 28,
    stalled: 32,
    interrupted: 64,
    outsideClassifier: 128,
    unknown: 768,
  });
});

test("no measurement stays null and a measured empty split sums to zero", () => {
  expect(workTimeParts(null)).toBeNull();
  expect(workTimeParts({})).toEqual(zero);
});

test("timeline rows require grouped parts and still accept future raw states", () => {
  const row = {
    key: "TEST-1",
    title: null,
    status: null,
    sessions: 1,
    buckets: [],
    marks: [],
    timeByState: { future_work: 3 },
    partialWorkSessions: 0,
    activityThrough: null,
  };
  expect(issueRowSchema.safeParse(row).success).toBe(false);
  expect(issueRowSchema.parse({ ...row, timeByPart: { ...zero, unknown: 3 } })).toMatchObject({
    timeByState: { future_work: 3 },
    timeByPart: { unknown: 3, work: 0 },
  });
  expect(issueRowSchema.safeParse({ ...row, timeByPart: { ...zero, work: -1 } }).success).toBe(
    false
  );
  expect(issueRowSchema.safeParse({ ...row, timeByState: null, timeByPart: null }).success).toBe(
    true
  );
});
