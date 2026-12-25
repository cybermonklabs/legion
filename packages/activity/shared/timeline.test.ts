import { expect, test } from "bun:test";
import { issueRowSchema, markerSchema, workTimeParts } from "./timeline";

const classifier = "r6-2026-12-22.2";
const unsupported = "r6-2026-12-22.1";
const zero = {
  work: 0,
  waiting: 0,
  stalled: 0,
  interrupted: 0,
  outsideClassifier: 0,
  residualGap: 0,
  unknown: 0,
};

test("r6 time parts account for each state without folding wait or gaps into work", () => {
  expect(
    workTimeParts([
      { state: "model", classifier, ms: 1 },
      { state: "tool_work", classifier, ms: 2 },
      { state: "message_wait", classifier, ms: 4 },
      { state: "poll_loop", classifier, ms: 8 },
      { state: "parked", classifier, ms: 16 },
      { state: "stalled", classifier, ms: 32 },
      { state: "interrupted", classifier, ms: 64 },
      { state: "outside_classifier", classifier: null, ms: 128 },
      { state: "future_work", classifier, ms: 256 },
      { state: "constructor", classifier, ms: 512 },
      { state: "residual_gap", classifier: null, ms: 1024 },
    ])
  ).toEqual({
    work: 3,
    waiting: 28,
    stalled: 32,
    interrupted: 64,
    outsideClassifier: 128,
    residualGap: 1024,
    unknown: 768,
  });
});

test("only the exact classifier version can map labels to classified parts", () => {
  expect(
    workTimeParts([
      { state: "model", classifier, ms: 1 },
      { state: "model", classifier: unsupported, ms: 2 },
      { state: "model", classifier: null, ms: 4 },
    ])
  ).toEqual({ ...zero, work: 1, unknown: 6 });
});

test("classifier rows cannot claim synthetic gap labels", () => {
  expect(
    workTimeParts([
      { state: "outside_classifier", classifier, ms: 1 },
      { state: "outside_classifier", classifier: unsupported, ms: 2 },
      { state: "residual_gap", classifier, ms: 4 },
      { state: "residual_gap", classifier: unsupported, ms: 8 },
    ])
  ).toEqual({ ...zero, unknown: 15 });
});

test("no measurement stays null and a measured zero sums to zero", () => {
  expect(workTimeParts([])).toBeNull();
  expect(workTimeParts([{ state: "model", classifier, ms: 0 }])).toEqual(zero);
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
  const { residualGap: _residualGap, ...withoutResidualGap } = zero;
  expect(
    issueRowSchema.safeParse({ ...row, timeByPart: { ...withoutResidualGap, unknown: 3 } }).success
  ).toBe(false);
  const timeByPart = { ...zero, residualGap: 2, unknown: 3 };
  const measured = { ...row, timeByState: { ...row.timeByState, residual_gap: 2 }, timeByPart };
  expect(issueRowSchema.parse(measured)).toEqual(measured);
  expect(issueRowSchema.safeParse({ ...row, timeByPart: { ...zero, work: -1 } }).success).toBe(
    false
  );
  expect(issueRowSchema.safeParse({ ...row, timeByState: null, timeByPart: null }).success).toBe(
    true
  );
});

test("a marker row may say that its label was cut", () => {
  const marker = {
    id: "m1",
    at: "2026-01-01T00:00:00.000Z",
    kind: "comment",
    label: "x",
    href: null,
  };
  expect(markerSchema.parse({ ...marker, truncated: true }).truncated).toBe(true);
  expect(markerSchema.parse(marker).truncated).toBeUndefined();
  expect(markerSchema.safeParse({ ...marker, truncated: false }).success).toBe(false);
});
