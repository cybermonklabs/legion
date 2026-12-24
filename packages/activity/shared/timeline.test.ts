import { expect, test } from "bun:test";
import { issueRowSchema, workTimeClassification, workTimeParts } from "./timeline";

const { classifierVersion } = workTimeClassification;
const unsupportedClassifier = `${classifierVersion}-unsupported`;
const zero = {
  work: 0,
  waiting: 0,
  stalled: 0,
  interrupted: 0,
  outsideClassifier: 0,
  residualGap: 0,
  unknown: 0,
};

test("the supported classifier groups work, wait, stall and interruption", () => {
  expect(
    workTimeParts([
      { state: "model", classifier: classifierVersion, ms: 1 },
      { state: "tool_work", classifier: classifierVersion, ms: 2 },
      { state: "message_wait", classifier: classifierVersion, ms: 4 },
      { state: "poll_loop", classifier: classifierVersion, ms: 8 },
      { state: "parked", classifier: classifierVersion, ms: 16 },
      { state: "stalled", classifier: classifierVersion, ms: 32 },
      { state: "interrupted", classifier: classifierVersion, ms: 64 },
    ])
  ).toEqual({ ...zero, work: 3, waiting: 28, stalled: 32, interrupted: 64 });
});

test("the same model label counts as work only for the supported classifier", () => {
  expect(
    workTimeParts([
      { state: "model", classifier: classifierVersion, ms: 1 },
      { state: "model", classifier: unsupportedClassifier, ms: 2 },
      { state: "model", classifier: null, ms: 4 },
    ])
  ).toEqual({ ...zero, work: 1, unknown: 6 });
});

test("unrecognized labels from the supported classifier count as unknown", () => {
  expect(
    workTimeParts([
      { state: "future_work", classifier: classifierVersion, ms: 256 },
      { state: "constructor", classifier: classifierVersion, ms: 512 },
    ])
  ).toEqual({ ...zero, unknown: 768 });
});

test("only synthetic rows count as outside the classifier or as residual gaps", () => {
  expect(
    workTimeParts([
      { state: "outside_classifier", classifier: null, ms: 1 },
      { state: "outside_classifier", classifier: classifierVersion, ms: 2 },
      { state: "outside_classifier", classifier: unsupportedClassifier, ms: 4 },
      { state: "residual_gap", classifier: null, ms: 8 },
      { state: "residual_gap", classifier: classifierVersion, ms: 16 },
      { state: "residual_gap", classifier: unsupportedClassifier, ms: 32 },
    ])
  ).toEqual({ ...zero, outsideClassifier: 1, residualGap: 8, unknown: 54 });
});

test("no rows yield null, distinct from a row with zero duration", () => {
  expect(workTimeParts([])).toBeNull();
  expect(workTimeParts([{ state: "model", classifier: classifierVersion, ms: 0 }])).toEqual(zero);
});

test("timeline wire rows keep raw totals by label and require grouped parts", () => {
  const row = {
    key: "TEST-1",
    title: null,
    status: null,
    sessions: 1,
    buckets: [],
    marks: [],
    timeByState: { model: 3, future_work: 4, outside_classifier: 8, residual_gap: 16 },
    partialWorkSessions: 0,
    activityThrough: null,
  };
  expect(issueRowSchema.safeParse(row).success).toBe(false);
  const timeByPart = workTimeParts([
    { state: "model", classifier: classifierVersion, ms: 1 },
    { state: "model", classifier: unsupportedClassifier, ms: 2 },
    { state: "future_work", classifier: classifierVersion, ms: 4 },
    { state: "outside_classifier", classifier: null, ms: 8 },
    { state: "residual_gap", classifier: null, ms: 16 },
  ]);
  expect(issueRowSchema.parse({ ...row, timeByPart })).toEqual({
    ...row,
    timeByPart: { ...zero, work: 1, outsideClassifier: 8, residualGap: 16, unknown: 6 },
  });
  expect(issueRowSchema.safeParse({ ...row, timeByPart: { ...zero, work: -1 } }).success).toBe(
    false
  );
  expect(
    issueRowSchema.safeParse({ ...row, timeByState: null, timeByPart: workTimeParts([]) }).success
  ).toBe(true);
});
