import { expect, test } from "bun:test";
import { paneTicks, wordsSpan } from "./gantt-lanes";

test("a pane's head row leaves out each tick whose words would meet the words of Now or of the due mark", () => {
  const box = { family: "sans-serif", rem: 16, width: 1000, widthOf: () => 40 };
  const tick = (at: number) => ({ at, day: true });
  const axis = { from: 0, step: 50, ticks: [100, 150, 300, 500, 700].map(tick), to: 1000 };
  const shown = paneTicks(axis, box, () => "Jan 1", [
    [500, "Now"],
    [110, "Due Jan 3"],
  ]);
  expect(shown.map(({ at }) => at)).toEqual([100, 300, 700]);
  expect(paneTicks(axis, box, () => "Jan 1", []).map(({ at }) => at)).toEqual([
    100, 150, 300, 500, 700,
  ]);
});

test("words end at their line, or start at it in the axis's first third, and stay inside the axis", () => {
  expect(wordsSpan(300, 60, 600)).toEqual({ from: 240, to: 300 });
  expect(wordsSpan(100, 60, 600)).toEqual({ from: 100, to: 160 });
  expect(wordsSpan(580, 60, 600)).toEqual({ from: 520, to: 580 });
  expect(wordsSpan(10, 60, 600)).toEqual({ from: 10, to: 70 });
  expect(wordsSpan(-50, 60, 600)).toEqual({ from: 0, to: 60 });
});
