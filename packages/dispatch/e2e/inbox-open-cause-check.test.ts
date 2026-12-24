import { describe, expect, test } from "bun:test";
import { type CauseFacts, checkCauseRecord } from "../scripts/inbox-open-cause-check";
import type { JudgedCell, Run } from "../scripts/inbox-open-causes";

const FACTS: CauseFacts = {
  configuredLoginMarks: 0,
  deferredIssue: "LINUX-1",
  historicalMarks: 0,
  partSumToleranceMs: 1,
};

function gate(side: string, runId: string, cells: readonly JudgedCell[]): Run {
  return {
    access: [],
    cells,
    mode: "gate",
    placement: { builtCommit: "a".repeat(40), runId, side },
    presses: [],
  };
}

const cell = (p90: JudgedCell["p90"], p90Range: JudgedCell["p90Range"]): JudgedCell => ({
  kind: "issue-comment",
  layout: "desktop",
  p90,
  p90Range,
  sequence: "first",
});

const details = (runs: readonly Run[], rule: string) =>
  checkCauseRecord("", runs, FACTS)
    .filter((offence) => offence.rule === rule)
    .map(({ detail, where }) => `${where}: ${detail}`);

describe("the cause check counts missing data as unknown", () => {
  test("refuses a run set with no candidate gate run, and checks a candidate run once one is there", () => {
    const none =
      "candidate gate runs: no directory holds a candidate gate run, so no candidate run of record is checked";
    for (const runs of [[], [gate("base", "base-1", [cell(120, [100, 150])])]]) {
      expect(details(runs, "bound-link")).toContain(none);
      expect(details(runs, "over-target")).toContain(none);
    }
    const checked = [gate("candidate", "candidate-1", [cell(120, [100, 150])])];
    expect(details(checked, "bound-link")).not.toContain(none);
    expect(details(checked, "over-target")).toEqual([]);
  });

  test("refuses a candidate run whose report judged no cell", () => {
    expect(details([gate("candidate", "candidate-2", [])], "over-target")).toEqual([
      "candidate-2: its report judged no cell, so no cell's 90th percentile is checked",
    ]);
  });

  test.each([
    ["a 90th percentile of unknown time", cell("unknown", [100, 150])],
    ["an unknown upper end of its range", cell(120, [100, null])],
    ["an upper end over the target", cell(120, [100, 240])],
  ] as const)("needs an over-target step for a cell with %s", (_what, judged) => {
    const [offence] = details([gate("candidate", "candidate-3", [judged])], "over-target");
    expect(offence).toStartWith("candidate-3 desktop issue-comment first: p90 ");
    expect(offence).toEndWith("can be over 200 ms and no over-target step lists it");
  });
});
