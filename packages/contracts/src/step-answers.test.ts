import { expect, test } from "bun:test";

import { answeredText, isActiveRun, type StepRecordModels, setModelText } from "./step-answers";

const ENDED = "2026-11-16T09:40:00Z";

const fiveRecords: readonly StepRecordModels[] = [
  { ended_at: ENDED, set_model: "", answers: null },
  { ended_at: null, result: "", set_model: "", answers: null },
  { ended_at: ENDED, set_model: "A", answers: null },
  {
    ended_at: ENDED,
    set_model: "A",
    answers: [
      { model: "A", calls: 41 },
      { model: "B", calls: 3 },
    ],
  },
  { ended_at: ENDED, set_model: "A", answers: [] },
];

test("answeredText reads the five records as running, unknown, none or each model's calls", () => {
  expect(fiveRecords.map((record) => answeredText(record))).toEqual([
    "unknown",
    "running",
    "unknown",
    "A=41(93%),B=3(7%)",
    "none",
  ]);
});

test("setModelText names the set model of the five records, and null where a record holds none", () => {
  expect(fiveRecords.map((record) => setModelText(record))).toEqual([null, null, "A", "A", "A"]);
});

test("a record with no answers key reads unknown, and one with no set_model key names none", () => {
  expect(answeredText({ ended_at: ENDED })).toBe("unknown");
  expect(setModelText({ ended_at: ENDED })).toBeNull();
});

test("answeredText keeps the record's order and rounds each share to a whole percent", () => {
  const ended = (answers: StepRecordModels["answers"]) =>
    answeredText({ ended_at: ENDED, answers });

  expect(
    ended([
      { model: "B", calls: 3 },
      { model: "A", calls: 41 },
    ])
  ).toBe("B=3(7%),A=41(93%)");
  expect(
    ended([
      { model: "A", calls: 1 },
      { model: "B", calls: 1 },
      { model: "C", calls: 1 },
    ])
  ).toBe("A=1(33%),B=1(33%),C=1(33%)");
  expect(ended([{ model: "anthropic/claude-opus-5-5", calls: 2 }])).toBe(
    "anthropic/claude-opus-5-5=2(100%)"
  );
});

test("a run with no end and no result reads running, whatever answers it holds", () => {
  const active: StepRecordModels = {
    ended_at: null,
    result: "",
    answers: [{ model: "A", calls: 1 }],
  };
  expect(isActiveRun(active)).toBe(true);
  expect(answeredText(active)).toBe("running");
});

test("a run with a result, a run whose result is left out and a run with an end are not active", () => {
  for (const run of [
    { ended_at: null, result: "stopped" },
    { ended_at: null },
    { ended_at: ENDED, result: "" },
  ] as const) {
    expect(isActiveRun(run)).toBe(false);
    expect(answeredText(run)).toBe("unknown");
  }
});
