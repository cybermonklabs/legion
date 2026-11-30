import { expect, test } from "bun:test";

import { boxLayout, COMPARE } from "../../__tests__/evals-fixture";
import type { ChartModel, ChartRenderer, ChartValue } from "./chart-model";
import { CategoryBars, PerDayBars, PerDayLine, PerDaySpread, Timing } from "./chart-renderers";
import { figureHeight, gridHeight, noDataHeight, tileHeight } from "./sectionSizes";
import { stackHeight } from "./textLayout";

// The heights a section's parts take (dispatch://INFRA-2918, the architect's (c)), each written
// out from its parts as the stubbed canvas measures their words (`boxLayout`: a character 0.5 of
// its face's size wide, 0.55 at 500 and 0.6 at 600; `text-xs` 16 px a line, `text-sm` 20,
// `text-lg` 28, `text-[11px]` 16.5): a chart's caption row (its title, the Graph | Table toggle,
// 101 px wide and 26 tall, and Compare, 59 px wide and 16 tall, `gap-2`), each series' figures
// (`gap-x-3`, its lines `gap-y-0.5`), its compare legend, and its graph (a per-day series 28, a
// spread 36, a timing 36 + 4 + 28, a role's bar 16), 4 apart; a box's frame 18 around its parts 4
// apart; a grid's rows 8 apart.

/** A plain figure of `label`. */
function figure(label: string): ChartValue {
  return { label, note: null, state: "plain", value: 1 };
}

/** A model titled `title` of one series whose headline figures are `figures` (each its statistic
 *  and its words), its notes `notes`, at `points` places, its compare range `compare`. */
function model({
  compare = false,
  figures = [],
  notes = [],
  points = 0,
  title = "An eval",
}: {
  compare?: boolean;
  figures?: readonly [string, string][];
  notes?: readonly (string | null)[];
  points?: number;
  title?: string;
}): ChartModel {
  return {
    axis: { label: "Day", many: "days", one: "day" },
    comparable: true,
    compareRange: compare ? COMPARE : null,
    kind: "line",
    name: "an-eval",
    series: [
      {
        dataNote: notes[0] ?? null,
        headline: figures.map(([id]) => id),
        label: "Series",
        name: "series",
        noun: "values",
        points: Array.from({ length: points }, (_, at) => ({
          change: null,
          compare: null,
          label: `Role ${at}`,
          partial: false,
          values: { median: figure("1") },
          x: `role-${at}`,
        })),
        repositoryNote: notes[1] ?? null,
        statistics: [
          { id: "median", label: "Median" },
          ...figures.flatMap(([id]) => (id === "median" ? [] : [{ id, label: id }])),
        ],
        target: null,
        unit: "count",
        window: {
          change: null,
          compare: null,
          label: "Window",
          partial: false,
          values: Object.fromEntries(figures.map(([id, label]) => [id, figure(label)])),
          x: "window",
        },
      },
    ],
    title,
  };
}

/** Each per-day graph's height, one series. */
const GRAPHS: [string, ChartRenderer, number][] = [
  ["per-day bars", PerDayBars, 28],
  ["a per-day line", PerDayLine, 28],
  ["a spread", PerDaySpread, 36],
  ["a timing", Timing, 36 + 4 + 28],
];

test.each(GRAPHS)("a chart's graph: %s", (_name, renderer, graph) => {
  // The caption row on one line (42 + 8 + 101 + 8 + 59 px of 300), the series' empty figures.
  expect(figureHeight(boxLayout(300), model({}), renderer, 300)).toBe(26 + 4 + 0 + 4 + graph);
});

test("a chart's caption row: one line where its title and its controls fit, else as Chromium wraps a flex row", () => {
  const layout = boxLayout(300);
  const at = (title: string, width: number) =>
    figureHeight(layout, model({ title }), PerDayBars, width) - (4 + 0 + 4 + 28);
  expect(at("An eval", 300)).toBe(26);
  // A title of 180 px holds the toggle beside it (180 + 8 + 101 px), and Compare goes under.
  expect(at("a".repeat(30), 300)).toBe(26 + 8 + 16);
  // A title wider than the row stands on lines of its own (two of 300 px), the controls under it,
  // each on a line of its own where they do not fit one together (101 + 8 + 59 px of 150).
  const long = Array.from({ length: 10 }, (_, index) => `word${index}`).join(" ");
  expect(at(long, 300)).toBe(32 + 8 + 26);
  expect(at(long, 150)).toBe(48 + 8 + 26 + 8 + 16);
  // A word longer than the row overflows its line rather than adding one.
  expect(at("a".repeat(60), 300)).toBe(16 + 8 + 26);
});

test("a series' figures: a line holding a figure in text-lg is 28 px, a line of notes 16", () => {
  const layout = boxLayout(300);
  const figures: [string, string][] = [
    ["median", "4.0 h"],
    ["n", "3"],
  ];
  const rest = 26 + 4 + 4 + 28;
  // 4.0 h median (54 + 4 + 36 px), then 3 n (8.4 + 4 + 6), one line.
  expect(figureHeight(layout, model({ figures }), PerDayBars, 300) - rest).toBe(28);
  // The data note fits beside them (124.4 + 12 + 150 px of 300); the repository note goes under.
  const notes = ["no data before 2026-09-01", "2 by default repository"];
  expect(figureHeight(layout, model({ figures, notes }), PerDayBars, 300) - rest).toBe(28 + 2 + 16);
  // Notes alone: one line of 16 px, or each its own where they do not fit together.
  expect(figureHeight(layout, model({ notes }), PerDayBars, 300) - rest).toBe(16);
  expect(figureHeight(layout, model({ notes }), PerDayBars, 200) - rest - 8 - 16).toBe(16 + 2 + 16);
});

test("a chart's compare legend wraps its words at 16.5 px a line", () => {
  // "compare 2026-10-29 to 2026-10-31: no data", 225.5 px of 11px words; Compare under the toggle
  // at 200 px.
  const shown = model({ compare: true });
  expect(figureHeight(boxLayout(300), shown, PerDayBars, 300)).toBe(26 + 4 + 0 + 4 + 16.5 + 4 + 28);
  expect(figureHeight(boxLayout(200), shown, PerDayBars, 200)).toBe(
    26 + 8 + 16 + 4 + 0 + 4 + 33 + 4 + 28
  );
});

test("a category chart's bars: a row a place, a label wider than its 8rem column on more lines", () => {
  const layout = boxLayout(300);
  expect(figureHeight(layout, model({ points: 3 }), CategoryBars, 300)).toBe(
    26 + 4 + 0 + 4 + stackHeight([16, 16, 16], 4)
  );
});

test("a box, a grid and a stack add their parts and their gaps", () => {
  const layout = boxLayout(1000);
  expect(tileHeight(layout, [110], "an-eval")).toBe(18 + 110);
  expect(tileHeight(layout, [110, 0], "an-eval")).toBe(18 + 110 + 4);
  expect(stackHeight([], 8)).toBe(0);
  expect(stackHeight([36, 20], 8)).toBe(64);
  // "no data" under a title of one line, and of two at 100 px, with what its series says.
  expect(noDataHeight(layout, "Work time", null, 300)).toBe(16 + 4 + 20);
  expect(noDataHeight(layout, "Work time and more", "its input has not begun", 100)).toBe(
    32 + 4 + 20 + 4 + 32
  );
  // Below 1280px the title is a button of the page's floor, 44 px tall, whatever its lines.
  const floored = boxLayout(1000, { floor: true });
  expect(noDataHeight(floored, "Work time", null, 300, true)).toBe(44 + 4 + 20);
  expect(noDataHeight(floored, "Work time", null, 300)).toBe(16 + 4 + 20);
  // Two boxes a row from 42rem (672 px), each row as tall as its tallest; one a row below it.
  const tiles = [128, 150, 100].map((height) => () => height);
  expect(gridHeight(layout, 672, tiles)).toBe(150 + 8 + 100);
  expect(gridHeight(layout, 671, tiles)).toBe(128 + 150 + 100 + 2 * 8);
  // Each box's parts are as wide as the box less its border and padding: (672 - 8) / 2 - 22.
  const widths: number[] = [];
  gridHeight(layout, 672, [
    (inner) => {
      widths.push(inner);
      return 0;
    },
  ]);
  gridHeight(layout, 360, [
    (inner) => {
      widths.push(inner);
      return 0;
    },
  ]);
  expect(widths).toEqual([310, 338]);
});

test("below 1280px a caption's buttons and its Compare box take the page's 44 px floor", () => {
  const layout = boxLayout(300, { floor: true });
  const at = (title: string, width: number) =>
    figureHeight(layout, model({ title }), PerDayBars, width) - (4 + 0 + 4 + 28);
  // The title's button (44 px, its line centred), the toggle's (44 px in its 1 px border) and
  // Compare's label (44 px) on one line: 44 + 8 + 101 + 8 + 59 px of 300.
  expect(at("An eval", 300)).toBe(46);
  // Each on a line of its own at 100 px.
  expect(at("An eval", 100)).toBe(44 + 8 + 46 + 8 + 44);
  // A title of three lines is taller than the floor: 48 px.
  const long = Array.from({ length: 10 }, (_, index) => `word${index}`).join(" ");
  expect(at(long, 150)).toBe(48 + 8 + 46 + 8 + 44);
});
