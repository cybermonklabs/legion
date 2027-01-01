import { expect, spyOn, test } from "bun:test";
import { act, type RenderResult, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { PLAN_WORDS } from "../../issue-page/page-words";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { appKeymap, useKeymapScope } from "../../shell/keymap";
import { axisFor, axisTicksFor, GanttChart } from "./GanttChart";
import { SHAPE_MIN_WIDTH, spanStyle } from "./GanttTimeMarks";
import { type GanttTick, wallClock } from "./gantt-time";
import { type GanttRow, planChart, planOrder } from "./plan-order";
import { treeEnterKey } from "./row-focus";

const MINUTE = 60_000;

/** The clock of the cases that fix one: the moment v-plan reads the chart at. */
const NOW = Date.parse("2026-11-24T19:00:00Z");

const OUTSIDE = "Outside the chart";

// R4: the chart allows one tick for each 3 rem of its axis column, 48 px in a font of 16 px, and
// never more than 12: no tick on a column too narrow for one label, one tick below 96 px and two
// from 96 px, and 12 from 576 px up.
test("`axisTicksFor` allows 0 ticks at 47 px, 1 at 95 px, 2 at 96 px, 4 at 228 px, 12 at 624 px and 12 at 700 px, and one for each 96 px in a font of 32 px", () => {
  const widths = [47, 95, 96, 228, 624, 700];
  expect(widths.map((width) => axisTicksFor(width, 16))).toEqual([0, 1, 2, 4, 12, 12]);
  expect(widths.map((width) => axisTicksFor(width, 32))).toEqual([0, 0, 1, 2, 6, 7]);
});

const DATE_WIDTHS = { "en-US": 42, "pt-BR": 61 } as const;

function axisWords(
  locale: keyof typeof DATE_WIDTHS,
  [from, to]: readonly [string, string],
  width: number
): readonly string[] {
  const date = new Intl.DateTimeFormat(locale, { day: "numeric", month: "short", timeZone: "UTC" });
  const wordsOf = ({ at, day }: GanttTick) =>
    day ? date.format(at) : new Date(at).toISOString().slice(11, 16);
  const widthOf = (words: string) => (words.includes(":") ? 31 : DATE_WIDTHS[locale]);
  const axis = axisFor(
    { from: Date.parse(from), step: 0, ticks: [], to: Date.parse(to) },
    { family: "", rem: 16, width, widthOf },
    wordsOf,
    wallClock("UTC")
  );
  return axis.ticks.map(wordsOf);
}

test("where only hours are drawn, the length of a date takes none of them away", () => {
  const plan = ["2026-11-25T00:05:00Z", "2026-11-25T02:55:00Z"] as const;
  expect(axisWords("pt-BR", plan, 184), "65 px apart").toEqual(["01:00", "02:00"]);
});

test("a date that fits after an hour keeps the step of the hours", () => {
  const plan = ["2026-11-25T00:10:00Z", "2026-11-26T00:20:00Z"] as const;
  const kept = ["06:00", "12:00", "18:00", "Nov 26"];
  expect(axisWords("en-US", plan, 194), "48.2 px apart").toEqual(kept);
  expect(axisWords("pt-BR", plan, 270), "67 px apart").toEqual([
    "06:00",
    "12:00",
    "18:00",
    "26 de nov.",
  ]);
});

test("a date that would stand on the hour before it takes the next step", () => {
  const plan = ["2026-11-25T00:10:00Z", "2026-11-26T00:20:00Z"] as const;
  expect(axisWords("pt-BR", plan, 194), "48.2 px apart").toEqual(["12:00", "26 de nov."]);
});

test("dates of months that would touch take the multiple of 28 days that gives them room", () => {
  const years = ["2025-01-01T12:00:00Z", "2026-11-24T19:00:00Z"] as const;
  expect(axisWords("en-US", years, 228), "196 days").toEqual([
    "Jan 2",
    "Jul 17",
    "Jan 29",
    "Aug 13",
  ]);
  expect(axisWords("pt-BR", years, 228), "224 days").toEqual([
    "2 de jan.",
    "14 de ago.",
    "26 de mar.",
    "5 de nov.",
  ]);
});

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

type DrawnChart = RenderResult & {
  readonly entered: string[];
  readonly focusedRows: string[];
};

/** Draws `GanttChart` alone over `rows`, laid out at `now` with `due` and 12 ticks in the reader's
 *  zone: for the shapes of rows given as the chart's own type rather than made from a plan. */
function renderChart(
  rows: readonly GanttRow[],
  {
    due,
    links,
    now,
    reveal,
  }: {
    due?: string;
    links?: Readonly<Record<string, string>>;
    now: number;
    reveal?: string;
  }
): DrawnChart {
  const timeZone = new Intl.DateTimeFormat().resolvedOptions().timeZone;
  const layout = planChart(planOrder(rows), { due, now, ticks: 12, timeZone });
  const entered: string[] = [];
  const focusedRows: string[] = [];
  const said = (to: EventTarget | null | undefined): string =>
    to instanceof Element
      ? (to.getAttribute("data-node-id") ?? to.textContent ?? "")
      : to === null
        ? "nothing"
        : "no target";
  const view = render(
    <KeymapProvider>
      <IssueScope />
      <GanttChart
        heading={PLAN_WORDS.steps}
        holdsEscape={false}
        layout={layout}
        onEnterRow={(key) => entered.push(key)}
        onFocusRow={(key, to) => focusedRows.push(key ?? `left for ${said(to)}`)}
        reveal={reveal}
        rowMarks={(key) => ({ "data-node-id": key, "data-node-row": "" })}
        {...(links === undefined ? {} : { thirdHeading: PLAN_WORDS.steps })}
        timeZone={timeZone}
      >
        {(part) => {
          if (part.kind === "label") return part.row.label;
          if (part.kind === "cycle") {
            return (
              <p data-plan-cycle="">
                {PLAN_WORDS.cycle}{" "}
                {part.rows.map((row) => (
                  <a href={`#${row.key}`} key={row.key}>
                    {row.label}
                  </a>
                ))}
              </p>
            );
          }
          const href = part.kind === "third" ? links?.[part.row.key] : undefined;
          return href === undefined ? null : <a href={href}>{part.row.label}</a>;
        }}
      </GanttChart>
      <button type="button">{OUTSIDE}</button>
    </KeymapProvider>
  );
  return { ...view, entered, focusedRows };
}

/** The drawn row of `key` in a chart, whatever kind of row it is. */
function chartRow(view: RenderResult, key: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(`[data-plan-bar-row="${CSS.escape(key)}"]`);
  if (row === null) throw new Error(`the chart draws no row of ${key}`);
  return row;
}

function focusedRow(): string | null {
  return document.activeElement?.getAttribute("data-node-id") ?? null;
}

function tabStops(view: RenderResult, attribute: string): (string | null)[] {
  return [...view.container.querySelectorAll('[role="treeitem"][tabindex="0"]')].map((row) =>
    row.getAttribute(attribute)
  );
}

async function aTurn(): Promise<void> {
  await act(async () => {
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, 0);
    await promise;
  });
}

/** Three rows of 30 minutes, t2 after t3 after t1. */
const CHAINED: readonly GanttRow[] = [
  { dependsOn: ["t1"], estimate: 30, key: "t3", label: "Task t3" },
  { dependsOn: [], estimate: 30, key: "t1", label: "Task t1" },
  { dependsOn: ["t3"], estimate: 30, key: "t2", label: "Task t2" },
];

// R3: an arrow is marked as in the warning colour only where the actual times break its order: X
// started while Y, which X is blocked by, had not ended. Z, blocked by Y too and not started, is not.
test("only the arrow whose actual times break its order carries `data-plan-link-warning`", () => {
  const view = renderChart(
    [
      {
        dependsOn: [],
        end: NOW - 30 * MINUTE,
        estimate: 60,
        key: "Y",
        label: "Y",
        start: NOW - 120 * MINUTE,
      },
      {
        dependsOn: ["Y"],
        estimate: 30,
        key: "X",
        label: "X",
        start: NOW - 60 * MINUTE,
      },
      { dependsOn: ["Y"], estimate: 30, key: "Z", label: "Z" },
    ],
    { now: NOW }
  );
  try {
    const arrow = (key: string) => view.container.querySelector(`[data-plan-link="Y ${key}"]`);
    expect(["X", "Z"].map((key) => arrow(key)?.hasAttribute("data-plan-link-warning"))).toEqual([
      true,
      false,
    ]);
  } finally {
    view.unmount();
  }
});

/** The instants a row's times are written in, as the chart writes them in the reader's zone. */
function rowTimes(): Intl.DateTimeFormat {
  return new Intl.DateTimeFormat(undefined, {
    day: "numeric",
    hour: "2-digit",
    hourCycle: "h23",
    minute: "2-digit",
    month: "short",
    timeZone: new Intl.DateTimeFormat().resolvedOptions().timeZone,
  });
}

/** A row's name: its label, then its words, matched as they are written. */
function named(label: string, words: string): RegExp {
  return new RegExp(
    `^${label}${words === "" ? "" : `\\s*${words.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}`}$`
  );
}

// R6539 M2: the actual bar, the overrun and the arrows are hidden from a screen reader, so each row
// says in words what they show, and its name reads them. Y, which ran from 17:00 to 18:30, says when
// it started and ended. X, which started at 18:00 while Y was open and is past its planned end of
// 18:30, says when it started, that it is past its planned end and that it started before the end
// of Y. Z, which has not started and is not past its planned end, says none of these. The arrow
// from Y to X, in the warning colour, is dashed, so its colour is not all that tells it apart; the
// arrow from Y to Z is not.
test("a row's name says when it ran, that it is past its planned end and which row it started before the end of, and its warning arrow is dashed", () => {
  const view = renderChart(
    [
      {
        dependsOn: [],
        end: NOW - 30 * MINUTE,
        estimate: 60,
        key: "Y",
        label: "Y",
        start: NOW - 120 * MINUTE,
      },
      { dependsOn: ["Y"], estimate: 30, key: "X", label: "X", start: NOW - 60 * MINUTE },
      { dependsOn: ["Y"], estimate: 30, key: "Z", label: "Z" },
    ],
    { now: NOW }
  );
  try {
    const format = rowTimes();
    expect(chartRow(view, "Y")).toHaveAccessibleName(
      named(
        "Y",
        `${PLAN_WORDS.started} ${format.format(NOW - 120 * MINUTE)} ${PLAN_WORDS.ended} ${format.format(NOW - 30 * MINUTE)}`
      )
    );
    expect(chartRow(view, "X")).toHaveAccessibleName(
      named(
        "X",
        `${PLAN_WORDS.started} ${format.format(NOW - 60 * MINUTE)} ${PLAN_WORDS.past_planned_end} ${PLAN_WORDS.started_before_end_of} Y`
      )
    );
    expect(chartRow(view, "Z")).toHaveAccessibleName(named("Z", ""));
    const dash = (key: string) =>
      view.container.querySelector(`[data-plan-link="Y ${key}"]`)?.getAttribute("stroke-dasharray");
    expect(["X", "Z"].map(dash)).toEqual(["5 3", null]);
  } finally {
    view.unmount();
  }
});

// TD6539 N2, as the plan owner ruled. S, a finished task whose end landed at 18:30 and whose
// start never did, draws no bar and says in its track "Ended" and its end, then that its start is
// not recorded; its name says its end once. N, a task that never ran on an issue closed at 18:50,
// draws no bar and says it did not run and when the issue closed. C, a task a default that has
// ended carries, with no record of its own, draws no bar and says no time is recorded for it.
test("a finished task with no start says when it ended and that its start is not recorded, a task that never ran says when the issue closed, and a carried task with no record says no time is recorded", () => {
  const view = renderChart(
    [
      { dependsOn: [], end: NOW - 30 * MINUTE, estimate: 60, key: "S", label: "S" },
      { closed: NOW - 10 * MINUTE, dependsOn: [], estimate: 30, key: "N", label: "N" },
      { dependsOn: [], ended: true, estimate: 30, key: "C", label: "C" },
    ],
    { now: NOW }
  );
  try {
    const format = rowTimes();
    const endedAt = `${PLAN_WORDS.ended} ${format.format(NOW - 30 * MINUTE)}`;
    const ended = `${endedAt}${PLAN_WORDS.start_not_recorded}`;
    const notRun = `${PLAN_WORDS.not_run} ${format.format(NOW - 10 * MINUTE)}`;
    expect(
      ["S", "N", "C"].map((key) => {
        const row = chartRow(view, key);
        return [
          row.getAttribute("data-plan-reason"),
          row.querySelector("[data-plan-bar]") !== null,
          row.querySelector("[data-plan-track-reason]")?.textContent,
        ];
      })
    ).toEqual([
      ["no-start", false, ended],
      ["not-run", false, notRun],
      ["no-time", false, "No time recorded for this task"],
    ]);
    expect(ended).toBe(`Ended ${format.format(NOW - 30 * MINUTE)}; start not recorded`);
    expect(notRun).toBe(`Not run; the issue closed ${format.format(NOW - 10 * MINUTE)}`);
    // The name says S's end once, and the words after it. The test's DOM parts two sibling spans
    // with a space when it computes a name, so it reads one between the time and those words.
    expect(chartRow(view, "S")).toHaveAccessibleName(
      new RegExp(`^S\\s*${endedAt}\\s?${PLAN_WORDS.start_not_recorded}$`)
    );
    expect(chartRow(view, "N")).toHaveAccessibleName(named("N", notRun));
  } finally {
    view.unmount();
  }
});

// TD6539 F2: an actual bar whose end `planChart` holds at its start - here a step the server
// started 3 minutes after the browser's now - has no length; it is drawn from its start at the
// narrowest width a shape takes. A shape of no length at the axis's end grows to the left from
// there, so it stays inside the column.
test("an actual bar with no length is drawn from its start at the narrowest width, inside its column", () => {
  const timeZone = new Intl.DateTimeFormat().resolvedOptions().timeZone;
  const started = NOW + 3 * MINUTE;
  const layout = planChart(planOrder([{ dependsOn: [], key: "S", label: "S", start: started }]), {
    now: NOW,
    ticks: 12,
    timeZone,
  });
  const line = layout.rows[0];
  const actual = line?.kind === "row" ? line.actual : undefined;
  expect(actual).toEqual({ from: started, to: started });
  const { axis } = layout;
  const at = ((started - axis.from) / (axis.to - axis.from)) * 100;
  expect(actual === undefined ? undefined : spanStyle(axis, actual)).toEqual({
    left: `${at}%`,
    minWidth: SHAPE_MIN_WIDTH,
    width: "0%",
  });
  expect(spanStyle(axis, { from: axis.to, to: axis.to })).toEqual({
    minWidth: SHAPE_MIN_WIDTH,
    right: "0%",
    width: "0%",
  });
});

test("ticks follow the reader's clock across local midnight", () => {
  const local = (day: number, hour: number) => new Date(2026, 10, day, hour).toISOString();
  const view = renderChart(
    [{ dependsOn: [], estimate: 300, key: "A", label: "A", plansFrom: Date.parse(local(24, 21)) }],
    { now: Date.parse(local(24, 21)) }
  );
  try {
    expect(
      [...view.container.querySelectorAll("[data-plan-head] [data-plan-tick]")].map((tick) =>
        tick.getAttribute("data-at")
      )
    ).toEqual([
      local(24, 21),
      local(24, 22),
      local(24, 23),
      local(25, 0),
      local(25, 1),
      local(25, 2),
    ]);
  } finally {
    view.unmount();
  }
});

// R2, R6: a row that draws no planned bar says why in its track, in muted words: a task with no
// size says "No estimate", and a task that waits on a row whose end is not known says "Waits on"
// and that row's label, the task's own line.
test("a row with no planned bar says why in its track: Waits on and a label, or No estimate", () => {
  const view = renderChart(
    [
      { dependsOn: [], key: "t1", label: "Task t1" },
      { dependsOn: ["t1"], estimate: 30, key: "t2", label: "Task t2" },
    ],
    { now: NOW }
  );
  try {
    expect(
      ["t1", "t2"].map((key) => {
        const row = chartRow(view, key);
        return [
          row.querySelector("[data-plan-bar]") !== null,
          row.getAttribute("data-plan-reason"),
          row.getAttribute("data-plan-waits-on"),
          row.querySelector("[data-plan-track]")?.textContent,
        ];
      })
    ).toEqual([
      [false, "no-estimate", null, PLAN_WORDS.no_estimate],
      [false, "waits", "t1", `${PLAN_WORDS.waits_on} Task t1`],
    ]);
  } finally {
    view.unmount();
  }
});

test("a due date draws the due mark in the head and on each row, and no due date draws none", () => {
  const rows: readonly GanttRow[] = [
    { dependsOn: [], estimate: 30, key: "t1", label: "Task t1" },
    { dependsOn: ["t1"], estimate: 30, key: "t2", label: "Task t2" },
  ];
  const due = renderChart(rows, { due: "2026-11-25", now: NOW });
  try {
    const end = new Date(2026, 10, 26).toISOString();
    expect(
      due.container.querySelector("[data-plan-head] [data-plan-due]")?.getAttribute("data-at")
    ).toBe(end);
    expect(
      ["t1", "t2"].map((key) =>
        [...chartRow(due, key).querySelectorAll("[data-plan-due]")].map((mark) =>
          mark.getAttribute("data-at")
        )
      )
    ).toEqual([[end], [end]]);
  } finally {
    due.unmount();
  }
  const none = renderChart(rows, { now: NOW });
  try {
    expect(none.container.querySelectorAll("[data-plan-due]")).toHaveLength(0);
  } finally {
    none.unmount();
  }
});

// R8: the chart registers the outline's keys under the ids the outline registers them with, each
// once, so `?` names each once: its one tab stop's key, and j, Down, k, Up, Home, End, f, Enter
// and Escape.
test("the chart registers its one tab stop and the outline's nine keys under the outline's ids", () => {
  const view = renderChart([{ dependsOn: [], estimate: 30, key: "t1", label: "Task t1" }], {
    now: NOW,
  });
  try {
    const enter = treeEnterKey({ entry: { armed: true }, moveTo: () => {}, rows: () => [] }).id;
    const issueKeys = appKeymap.describe().filter((binding) => binding.scope === "issue");
    const keysOf = (id: string) =>
      issueKeys.filter((binding) => binding.id === id).map((binding) => [...binding.keys]);
    expect(
      [
        enter,
        "tree-next",
        "tree-previous",
        "tree-first",
        "tree-last",
        "tree-link",
        "tree-edit",
        "tree-leave",
      ].map((id) => [id, keysOf(id)])
    ).toEqual([
      [enter, [["Tab", "Shift+Tab"]]],
      ["tree-next", [["j", "ArrowDown"]]],
      ["tree-previous", [["k", "ArrowUp"]]],
      ["tree-first", [["Home"]]],
      ["tree-last", [["End"]]],
      ["tree-link", [["f"]]],
      ["tree-edit", [["Enter"]]],
      ["tree-leave", [["Escape"]]],
    ]);
  } finally {
    view.unmount();
  }
});

test("the keys reach the bars in order, and the focused row goes to the caller", async () => {
  const user = userEvent.setup();
  const view = renderChart(
    [
      { dependsOn: [], key: "t1", label: "Task t1" },
      { dependsOn: ["t1"], key: "t2", label: "Task t2" },
      { dependsOn: ["t2"], key: "t3", label: "Task t3" },
    ],
    { links: { t1: "/issues/CORE-1/spec#b-r1" }, now: NOW }
  );
  try {
    act(() => chartRow(view, "t1").focus());
    expect(view.focusedRows.at(-1)).toBe("t1");
    await user.keyboard("{ArrowDown}");
    expect(focusedRow()).toBe("t2");
    expect(view.focusedRows.at(-1)).toBe("t2");
    await user.keyboard("j");
    expect(focusedRow()).toBe("t3");
    await user.keyboard("j");
    expect(focusedRow()).toBe("t3");
    await user.keyboard("k");
    expect(focusedRow()).toBe("t2");
    await user.keyboard("{Home}");
    expect(focusedRow()).toBe("t1");
    await user.keyboard("{End}");
    expect(focusedRow()).toBe("t3");
    expect(tabStops(view, "data-node-id")).toEqual(["t3"]);
    await user.keyboard("{Home}f");
    expect(document.activeElement?.getAttribute("href")).toBe("/issues/CORE-1/spec#b-r1");
    await user.keyboard("{Escape}");
    expect(focusedRow()).toBe("t1");
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(document.body);
    await user.keyboard("{Tab}");
    expect(focusedRow()).toBe("t1");
    await user.keyboard("{End}{Escape}");
    expect(document.activeElement).toBe(document.body);
    await user.keyboard("{Tab}");
    expect(focusedRow()).toBe("t3");
    act(() => chartRow(view, "t2").focus());
    expect(view.focusedRows.at(-1)).toBe("t2");
    const link = chartRow(view, "t1").querySelector<HTMLElement>("a[href]");
    expect(link?.getAttribute("href")).toBe("/issues/CORE-1/spec#b-r1");
    act(() => link?.focus());
    expect(document.activeElement).toBe(link);
    expect(view.focusedRows.at(-1)).toBe("t1");
    expect(tabStops(view, "data-node-id")).toEqual(["t1"]);
    act(() => chartRow(view, "t2").focus());
    await user.keyboard("{Enter}");
    expect(view.entered).toEqual(["t2"]);
  } finally {
    view.unmount();
  }
});

test("a key move focuses the row without the browser's scroll, then brings it on screen at the nearest edge", async () => {
  const user = userEvent.setup();
  const view = renderChart(CHAINED, { links: { t1: "/issues/CORE-1/spec#b-r1" }, now: NOW });
  const moves: string[] = [];
  try {
    for (const key of ["t1", "t2", "t3"]) {
      const row = chartRow(view, key);
      spyOn(row, "focus").mockImplementation((options) => {
        moves.push(`${key} focus ${JSON.stringify(options)}`);
        HTMLElement.prototype.focus.call(row, options);
      });
      spyOn(row, "scrollIntoView").mockImplementation((options) => {
        moves.push(`${key} scrollIntoView ${JSON.stringify(options)}`);
      });
    }
    act(() => chartRow(view, "t1").focus());
    moves.length = 0;
    await user.keyboard("j{End}{Home}f{Escape}{Escape}{Tab}");
    const moved = (key: string) => [
      `${key} focus {"preventScroll":true}`,
      `${key} scrollIntoView {"block":"nearest"}`,
    ];
    expect(moves).toEqual([
      ...moved("t3"),
      ...moved("t2"),
      ...moved("t1"),
      ...moved("t1"),
      ...moved("t1"),
    ]);
  } finally {
    view.unmount();
  }
});

test("a row lets go of its mark when the focus leaves the chart for another control, at once or once the press has ended", async () => {
  const view = renderChart(CHAINED, { now: NOW });
  try {
    const outside = view.getByRole("button", { name: OUTSIDE });
    const marked = () => chartRow(view, "t2").classList.contains("bg-page-step-tint");
    const curve = () =>
      view.container.querySelector('[data-plan-link="t3 t2"]')?.getAttribute("stroke-width");
    act(() => chartRow(view, "t2").focus());
    expect([marked(), curve(), view.focusedRows.at(-1)]).toEqual([true, "2", "t2"]);
    act(() => outside.focus());
    expect([marked(), curve(), view.focusedRows.at(-1)]).toEqual([
      false,
      "1.4",
      `left for ${OUTSIDE}`,
    ]);

    const user = userEvent.setup();
    act(() => chartRow(view, "t2").focus());
    await user.pointer({ keys: "[MouseLeft>]", target: outside });
    expect(document.activeElement).toBe(outside);
    expect([marked(), curve()]).toEqual([true, "2"]);
    await user.pointer({ keys: "[/MouseLeft]", target: outside });
    await aTurn();
    expect([marked(), curve(), view.focusedRows.at(-1)]).toEqual([
      false,
      "1.4",
      `left for ${OUTSIDE}`,
    ]);
  } finally {
    view.unmount();
  }
});

test("the caller hears the focus leave the chart on the blur itself, with where it went, and not a move between rows", async () => {
  const user = userEvent.setup();
  const view = renderChart(CHAINED, { now: NOW });
  try {
    const outside = view.getByRole("button", { name: OUTSIDE });
    act(() => chartRow(view, "t2").focus());
    act(() => chartRow(view, "t1").focus());
    expect(view.focusedRows).toEqual(["t2", "t1"]);
    await user.pointer({ keys: "[MouseLeft>]", target: outside });
    expect([
      view.focusedRows,
      chartRow(view, "t1").classList.contains("bg-page-step-tint"),
    ]).toEqual([["t2", "t1", `left for ${OUTSIDE}`], true]);
    await user.pointer({ keys: "[/MouseLeft]", target: outside });
    await aTurn();
    act(() => chartRow(view, "t1").focus());
    act(() => chartRow(view, "t1").blur());
    expect(view.focusedRows).toEqual(["t2", "t1", `left for ${OUTSIDE}`, "t1", "left for nothing"]);
  } finally {
    view.unmount();
  }
});

test("a press that ends with the focus back on the row keeps the row's mark", async () => {
  const user = userEvent.setup();
  const view = renderChart(CHAINED, { now: NOW });
  try {
    const outside = view.getByRole("button", { name: OUTSIDE });
    const marked = () => chartRow(view, "t2").classList.contains("bg-page-step-tint");
    act(() => chartRow(view, "t2").focus());
    await user.pointer({ keys: "[MouseLeft>]", target: outside });
    expect([document.activeElement === outside, marked()]).toEqual([true, true]);
    act(() => chartRow(view, "t2").focus());
    await user.pointer({ keys: "[/MouseLeft]", target: outside });
    await aTurn();
    expect([focusedRow(), marked()]).toEqual(["t2", true]);
  } finally {
    view.unmount();
  }
});

test("Escape during a press that took the focus from the chart drops the row's mark at once", async () => {
  const user = userEvent.setup();
  const view = renderChart(CHAINED, { now: NOW });
  try {
    const outside = view.getByRole("button", { name: OUTSIDE });
    const marked = () => chartRow(view, "t2").classList.contains("bg-page-step-tint");
    act(() => chartRow(view, "t2").focus());
    await user.pointer({ keys: "[MouseLeft>]", target: outside });
    expect(marked()).toBe(true);
    await user.keyboard("{Escape}");
    expect(marked()).toBe(false);
    await user.pointer({ keys: "[/MouseLeft]", target: outside });
    await aTurn();
    expect(marked()).toBe(false);
  } finally {
    view.unmount();
  }
});

test("a cycle's row stands for the row the address names, takes the focus as a bar row does, and the keys pass over it", async () => {
  const user = userEvent.setup();
  const rows: readonly GanttRow[] = [
    { dependsOn: ["t5"], estimate: 30, key: "t6", label: "Task t6" },
    { dependsOn: ["t5", "t1"], estimate: 30, key: "t4", label: "Task t4" },
    { dependsOn: ["t4"], estimate: 30, key: "t5", label: "Task t5" },
    { dependsOn: [], estimate: 30, key: "t1", label: "Task t1" },
  ];
  const view = renderChart(rows, { now: NOW, reveal: "t5" });
  try {
    const drawn = [
      ...view.container.querySelectorAll(
        "[data-plan-chart] :is([data-plan-bar-row], [data-plan-cycle])"
      ),
    ].map((row) => row.getAttribute("data-node-id") ?? "cycle");
    expect(drawn).toEqual(["t1", "cycle", "t6"]);
    const lines = [...view.container.querySelectorAll("[data-plan-cycle]")];
    expect(lines).toHaveLength(1);
    expect(lines[0]?.textContent).toContain(PLAN_WORDS.cycle);
    const cycle = view.container.querySelector<HTMLElement>("[data-plan-cycle-row]");
    expect(cycle?.getAttribute("data-plan-cycle-row")).toBe("t4 t5");
    expect(tabStops(view, "data-plan-cycle-row")).toEqual(["t4 t5"]);
    act(() => cycle?.focus());
    expect([focusedRow(), view.focusedRows.at(-1)]).toEqual(["t5", "t5"]);
    await user.keyboard("{Enter}");
    expect(view.entered).toEqual(["t5"]);
    await user.keyboard("j");
    expect(focusedRow()).toBe("t6");
    act(() => cycle?.focus());
    await user.keyboard("k");
    expect(focusedRow()).toBe("t1");
    expect(view.focusedRows.at(-1)).toBe("t1");
    const link = cycle?.querySelector<HTMLElement>("a[href]") ?? null;
    expect(link?.getAttribute("href")).toBe("#t4");
    act(() => link?.focus());
    expect(document.activeElement).toBe(link);
    expect(tabStops(view, "data-plan-cycle-row")).toEqual(["t4 t5"]);
    expect(view.focusedRows.at(-1)).toBe("t5");
  } finally {
    view.unmount();
  }
});

test("a chart whose every row is in a cycle draws the cycle's row as its one tab stop", () => {
  const view = renderChart(
    [
      { dependsOn: ["t2"], key: "t1", label: "Task t1" },
      { dependsOn: ["t1"], key: "t2", label: "Task t2" },
    ],
    { now: NOW }
  );
  try {
    expect(view.container.querySelectorAll("[data-plan-bar-row]")).toHaveLength(0);
    expect(view.container.querySelectorAll("[data-plan-cycle]")).toHaveLength(1);
    expect(view.container.querySelectorAll('[role="tree"]')).toHaveLength(1);
    expect(tabStops(view, "data-plan-cycle-row")).toEqual(["t1 t2"]);
  } finally {
    view.unmount();
  }
});
