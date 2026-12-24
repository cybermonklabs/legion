import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { installResizeObserver, type ResizeControl } from "../../../__tests__/scroll-box";
import { answerChart } from "../../../theme/classes";
import type { BlockOf } from "./block-cells";
import { ChartBlock, chartPoints } from "./ChartBlock";

let sizes: ResizeControl;
beforeEach(() => {
  sizes = installResizeObserver();
});
afterEach(() => {
  cleanup();
  sizes.restore();
});

const byStatus: BlockOf<"chart"> = {
  kind: "chart",
  title: "DEMO issues by status",
  spec: { mark: "bar", params: {}, source: "run", table: "chain", x: "status", y: "issues" },
  rows: [
    { issues: 1, status: "todo" },
    { issues: 2, status: "in_progress" },
    { issues: "many", status: "done" },
  ],
};

test("a chart's points are its rows with a number, each place in Dispatch's words", () => {
  expect(chartPoints(byStatus)).toEqual([
    { label: "Todo", value: 1 },
    { label: "In progress", value: 2 },
  ]);
});

test("a chart by status puts its places in the order of the board's columns", () => {
  const outOfOrder: BlockOf<"chart"> = {
    ...byStatus,
    rows: ["todo", "triage", "someday", "done", "backlog", "icebox", "in_progress"].map(
      (status) => ({ issues: 1, status })
    ),
  };
  expect(chartPoints(outOfOrder).map((point) => point.label)).toEqual([
    "Triage",
    "Icebox",
    "Backlog",
    "Todo",
    "In progress",
    "Done",
    "someday",
  ]);
  const byPriority: BlockOf<"chart"> = {
    ...byStatus,
    spec: { ...byStatus.spec, x: "priority" },
    rows: [2, 0, 1].map((priority) => ({ issues: 1, priority })),
  };
  expect(chartPoints(byPriority).map((point) => point.label)).toEqual(["P2", "P0", "P1"]);
});

const SEVEN = [
  ["triage", "Triage", 3],
  ["icebox", "Icebox", 1],
  ["backlog", "Backlog", 4],
  ["todo", "Todo", 1],
  ["in_progress", "In progress", 5],
  ["testing", "Testing", 9],
  ["done", "Done", 2],
] as const;
const sevenStatuses: BlockOf<"chart"> = {
  ...byStatus,
  rows: SEVEN.map(([status, , issues]) => ({ issues, status })),
};
const SEVEN_LABELS = SEVEN.map(([, label]) => label);
const SEVEN_VALUES = SEVEN.map(([, , value]) => value);

function drawChart(block: BlockOf<"chart">): {
  readonly host: HTMLElement;
  readonly resize: (width: number) => void;
} {
  render(<ChartBlock block={block} />);
  const host = screen.getByTestId("going-block-chart");
  return {
    host,
    resize: (width) => {
      Object.defineProperty(host, "clientWidth", { configurable: true, value: width });
      sizes.resize(host);
    },
  };
}

function at(shape: Element | null, name: string): number {
  if (shape === null) throw new Error(`no shape to read ${name} from`);
  return Number(shape.getAttribute(name));
}

function drawnTicks(host: HTMLElement): { readonly value: number; readonly y: number }[] {
  return Array.from(host.querySelectorAll('[data-testid="going-block-chart-tick"]'), (tick) => ({
    value: Number(tick.textContent),
    y: at(tick, "y"),
  }));
}

const PLOT_TOP = 20;
const PLOT_FOOT = 152;

function axisScale(host: HTMLElement): (value: number) => number {
  const ticks = drawnTicks(host);
  const low = ticks[0];
  const high = ticks.at(-1);
  if (low === undefined || high === undefined || low === high) {
    throw new Error("the chart draws no value axis");
  }
  expect(high.y).toBeCloseTo(PLOT_TOP);
  expect(low.y).toBeCloseTo(PLOT_FOOT);
  const y = (value: number) =>
    low.y + ((value - low.value) / (high.value - low.value)) * (high.y - low.y);
  for (const tick of ticks) expect(tick.y).toBeCloseTo(y(tick.value));
  return y;
}

function drawnMarks(host: HTMLElement): HTMLElement[] {
  return within(host).getAllByRole("img");
}

function expectBarsAt(host: HTMLElement, values: readonly number[]): number[] {
  const y = axisScale(host);
  const marks = drawnMarks(host);
  expect(marks).toHaveLength(values.length);
  const centres = marks.map((mark, index) => {
    const bar = mark.querySelector(`rect.${answerChart.bar}`);
    const value = values[index] ?? Number.NaN;
    expect(at(bar, "y")).toBeCloseTo(Math.min(y(0), y(value)));
    expect(at(bar, "height")).toBeCloseTo(Math.abs(y(value) - y(0)));
    expect(mark.querySelector("text")?.textContent).toBe(String(value));
    return at(bar, "x") + at(bar, "width") / 2;
  });
  for (const [index, centre] of centres.entries()) {
    if (index > 0) expect(centre).toBeGreaterThan(centres[index - 1] ?? centre);
  }
  return centres;
}

function labelRow(host: HTMLElement): HTMLElement {
  const row = host.querySelector<HTMLElement>('[data-testid="going-block-chart-labels"]');
  if (row === null) throw new Error("the chart draws no row of labels");
  return row;
}

function tipLines(host: HTMLElement): string[] {
  const tip = host.querySelector('[data-testid="going-block-chart-tip"]');
  return tip === null ? [] : Array.from(tip.children, (line) => line.textContent ?? "");
}

test("a bar chart draws a bar per point, in order, each from 0 to its value on its axis's scale, under its place's label", () => {
  const { host, resize } = drawChart(sevenStatuses);
  expect(host.getAttribute("data-chart-drawn")).toBe("false");
  expect(within(host).queryAllByRole("img")).toHaveLength(0);

  resize(720);
  expect(host.getAttribute("data-chart-drawn")).toBe("true");
  expect(drawnTicks(host).map((tick) => tick.value)).toEqual([0, 5, 10]);
  expectBarsAt(host, SEVEN_VALUES);
  expect(drawnMarks(host).map((mark) => mark.getAttribute("aria-label"))).toEqual(
    SEVEN.map(([, label, value]) => `${label}, Issues: ${value}`)
  );
  for (const mark of drawnMarks(host)) {
    expect(mark.querySelector(`rect.${answerChart.bar}`)?.getAttribute("class")).toBe(
      answerChart.bar
    );
  }
  const row = labelRow(host);
  expect(Array.from(row.children, (label) => label.textContent)).toEqual(SEVEN_LABELS);
  const firstPlace = drawnMarks(host)[0]?.querySelector("rect") ?? null;
  expect(row.style.marginLeft).toBe(`${at(firstPlace, "x")}px`);
  expect(row.style.gridTemplateColumns).toBe("repeat(7, minmax(0, 1fr))");
});

test("a bar that falls below 0 runs down from the axis, and a count axis steps by whole numbers", () => {
  const { host, resize } = drawChart({
    ...byStatus,
    rows: [
      { issues: -2, status: "todo" },
      { issues: 3, status: "in_progress" },
    ],
  });
  resize(720);
  expect(drawnTicks(host).map((tick) => tick.value)).toEqual([-2, 0, 2, 4]);
  expectBarsAt(host, [-2, 3]);
  cleanup();

  const counts = drawChart(byStatus);
  counts.resize(720);
  expect(drawnTicks(counts.host).map((tick) => tick.value)).toEqual([0, 1, 2]);
  expectBarsAt(counts.host, [1, 2]);
  cleanup();

  const shares = drawChart({
    ...byStatus,
    rows: [
      { issues: 0.25, status: "todo" },
      { issues: 0.5, status: "in_progress" },
    ],
  });
  shares.resize(720);
  expect(drawnTicks(shares.host).map((tick) => tick.value)).toEqual([0, 0.2, 0.4, 0.6]);
  expect(
    Array.from(
      shares.host.querySelectorAll('[data-testid="going-block-chart-tick"]'),
      (tick) => tick.textContent
    )
  ).toEqual(["0", "0.2", "0.4", "0.6"]);
  expectBarsAt(shares.host, [0.25, 0.5]);
});

test("a line chart draws a point per value, in order, each at its value on its axis's scale, joined by one line", () => {
  const { host, resize } = drawChart({
    ...sevenStatuses,
    spec: { ...sevenStatuses.spec, mark: "line" },
  });
  resize(720);
  const y = axisScale(host);
  const marks = drawnMarks(host);
  expect(marks.map((mark) => mark.getAttribute("aria-label"))).toEqual(
    SEVEN.map(([, label, value]) => `${label}, Issues: ${value}`)
  );
  expect(host.querySelectorAll(`rect.${answerChart.bar}`)).toHaveLength(0);
  const points = marks.map((mark) => mark.querySelector(`circle.${answerChart.point}`));
  for (const [index, point] of points.entries()) {
    expect(at(point, "cy")).toBeCloseTo(y(SEVEN_VALUES[index] ?? Number.NaN));
    expect(marks[index]?.querySelector("text")?.textContent).toBe(String(SEVEN_VALUES[index]));
    if (index > 0) expect(at(point, "cx")).toBeGreaterThan(at(points[index - 1] ?? null, "cx"));
  }
  const line = host.querySelector('[data-testid="going-block-chart-line"]');
  expect(line?.getAttribute("class")).toBe(answerChart.line);
  expect(line?.getAttribute("points")).toBe(
    points.map((point) => `${at(point, "cx")},${at(point, "cy")}`).join(" ")
  );
});

test("hovering a bar or a point, or giving it the focus, shows its place and its value, and the keys move the focus along the points", async () => {
  for (const mark of ["bar", "line"] as const) {
    const user = userEvent.setup();
    const { host, resize } = drawChart({ ...sevenStatuses, spec: { ...sevenStatuses.spec, mark } });
    resize(720);
    const marks = drawnMarks(host);
    expect(tipLines(host)).toEqual([]);

    await user.hover(marks[4] as HTMLElement);
    expect(tipLines(host)).toEqual(["In progress", "Issues: 5"]);
    await user.unhover(marks[4] as HTMLElement);
    expect(tipLines(host)).toEqual([]);

    expect(marks.map((each) => each.tabIndex)).toEqual([0, -1, -1, -1, -1, -1, -1]);
    await user.tab();
    expect(document.activeElement).toBe(marks[0] as HTMLElement);
    expect(tipLines(host)).toEqual(["Triage", "Issues: 3"]);
    await user.keyboard("{ArrowRight}");
    expect(document.activeElement).toBe(marks[1] as HTMLElement);
    expect(tipLines(host)).toEqual(["Icebox", "Issues: 1"]);
    await user.keyboard("{End}");
    expect(document.activeElement).toBe(marks[6] as HTMLElement);
    expect(tipLines(host)).toEqual(["Done", "Issues: 2"]);
    await user.keyboard("{ArrowRight}");
    expect(document.activeElement).toBe(marks[6] as HTMLElement);
    await user.keyboard("{Home}");
    expect(document.activeElement).toBe(marks[0] as HTMLElement);
    await user.keyboard("{ArrowLeft}");
    expect(document.activeElement).toBe(marks[0] as HTMLElement);
    await user.keyboard("{ArrowRight}{ArrowRight}");
    expect(tipLines(host)).toEqual(["Backlog", "Issues: 4"]);
    expect(marks.map((each) => each.tabIndex)).toEqual([-1, -1, 0, -1, -1, -1, -1]);
    await user.tab();
    expect(host.contains(document.activeElement)).toBe(false);
    expect(tipLines(host)).toEqual([]);
    cleanup();
  }
});

test("the chart's drawing is named by the caption its table carries, and the table under it holds its points", () => {
  const { host, resize } = drawChart(byStatus);
  resize(720);
  expect(within(host).getByLabelText("DEMO issues by status") as Element).toBe(
    host.querySelector("svg") as Element
  );
  const table = screen.getByTestId("going-block-chart-data");
  expect(within(table).getByRole("table", { name: "DEMO issues by status" })).toBeTruthy();
  expect(
    screen
      .getAllByTestId("going-block-chart-point")
      .map((row) => Array.from(row.querySelectorAll("td"), (cell) => cell.textContent))
  ).toEqual([
    ["Todo", "1"],
    ["In progress", "2"],
  ]);
  cleanup();

  const untitled = drawChart({ ...byStatus, title: "" });
  untitled.resize(720);
  expect(within(untitled.host).getByLabelText("Issues by Status") as Element).toBe(
    untitled.host.querySelector("svg") as Element
  );
});

test("every place shows its label, level where a word fits and slanted where it does not, drawn again as the width changes", () => {
  const { host, resize } = drawChart(sevenStatuses);
  resize(720);
  expect(labelRow(host).getAttribute("data-labels")).toBe("level");
  expect(Array.from(labelRow(host).children, (label) => label.textContent)).toEqual(SEVEN_LABELS);
  const wide = expectBarsAt(host, SEVEN_VALUES);

  resize(344);
  expect(labelRow(host).getAttribute("data-labels")).toBe("slanted");
  expect(Array.from(labelRow(host).children, (label) => label.textContent)).toEqual(SEVEN_LABELS);
  expect(
    Array.from(labelRow(host).querySelectorAll("[title]"), (label) => label.getAttribute("title"))
  ).toEqual(SEVEN_LABELS);
  const narrow = expectBarsAt(host, SEVEN_VALUES);
  expect(narrow).not.toEqual(wide);
  expect(Math.max(...narrow)).toBeLessThan(344);
});

test("at the side panel's width, a place narrower than its label's longest word slants the labels", () => {
  const { host, resize } = drawChart(sevenStatuses);
  resize(395);
  expect(labelRow(host).getAttribute("data-labels")).toBe("slanted");
  expect(
    Array.from(labelRow(host).querySelectorAll("[title]"), (label) => label.getAttribute("title"))
  ).toEqual(SEVEN_LABELS);
});

test("each label's words are measured in the labels' face, again as a face arrives, and the widest decides whether the labels slant", () => {
  let character = 10;
  const context = {
    font: "",
    measureText: (text: string) => ({ width: text.length * character }),
  };
  const canvas = spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(
    (() => context) as unknown as HTMLCanvasElement["getContext"]
  );
  const fonts = new EventTarget();
  Object.defineProperty(document, "fonts", { configurable: true, value: fonts });
  document.documentElement.style.fontFamily = "Inter, sans-serif";
  try {
    const { host, resize } = drawChart(sevenStatuses);
    resize(720);
    expect(context.font).toBe("12px Inter, sans-serif");
    expect(labelRow(host).getAttribute("data-labels")).toBe("level");

    character = 12;
    act(() => {
      fonts.dispatchEvent(new Event("loadingdone"));
    });
    expect(labelRow(host).getAttribute("data-labels")).toBe("slanted");
  } finally {
    canvas.mockRestore();
    Reflect.deleteProperty(document, "fonts");
    document.documentElement.style.removeProperty("font-family");
  }
});
