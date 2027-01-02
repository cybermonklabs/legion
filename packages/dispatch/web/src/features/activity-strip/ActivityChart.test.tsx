import { afterEach, expect, test } from "bun:test";
import { cleanup, render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { ActivityChart } from "./ActivityChart";
import type { AgentRow, ChartRow, ChartWindow, MarkRow, SubagentRow } from "./chart-model";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const NOW = Date.parse("2026-12-30T05:00:00.000Z");
const WINDOW: ChartWindow = { amber: false, first: NOW - 6 * HOUR, last: NOW, now: NOW };
const originalMatchMedia = window.matchMedia;
const ownClientWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");

afterEach(() => {
  cleanup();
  window.matchMedia = originalMatchMedia;
  if (ownClientWidth === undefined) {
    Reflect.deleteProperty(HTMLElement.prototype, "clientWidth");
  } else {
    Object.defineProperty(HTMLElement.prototype, "clientWidth", ownClientWidth);
  }
});

function stripWide(px: number): void {
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return this.hasAttribute("data-chart-ticks") ? px : 0;
    },
  });
}

const AGENT: AgentRow = {
  compactions: [NOW - 150 * MINUTE, NOW - 90 * MINUTE],
  hours: "1.5",
  id: "architect",
  kind: "agent",
  label: {
    compactions: 2,
    text: "architect",
    title: "architect · 29 Dec 23:00 to 30 Dec 04:00",
    to: "/activity/sessions/s1",
  },
  open: { from: NOW - 6 * HOUR, to: NOW - HOUR },
  size: "normal",
  stages: [
    { at: NOW - 2 * HOUR, passed: true, title: "review passed 30 Dec 03:00" },
    { at: NOW - 70 * MINUTE, passed: false, title: "tester failed 30 Dec 03:50" },
  ],
  state: {
    lead: "failed",
    text: "stopped 1 h ago · last step 03:55",
    title: "last step 30 Dec 03:55",
    tone: "bad",
  },
  stop: { at: NOW - HOUR, failed: true },
  work: [
    { ms: HOUR, start: NOW - 4 * HOUR, unknownMs: 0, waitMs: 15 * MINUTE, workMs: 30 * MINUTE },
    { ms: HOUR, start: NOW - 3 * HOUR, unknownMs: 0, waitMs: 30 * MINUTE, workMs: 60 * MINUTE },
    { ms: HOUR, start: NOW - 2 * HOUR, unknownMs: 10 * MINUTE, waitMs: 20 * MINUTE, workMs: 0 },
  ],
};

function subagents(id: string, count: number, size: SubagentRow["size"]): SubagentRow {
  return {
    cap: 20,
    counts: [{ count, ms: HOUR, start: NOW - 3 * HOUR }],
    hours: null,
    id,
    kind: "subagents",
    label: { compactions: 891, text: `${count} subagents` },
    size,
    state: { text: `peak ${count} per hour · last 02:00`, tone: "muted" },
  };
}

const PEOPLE: MarkRow = {
  id: "people",
  kind: "marks",
  label: { text: "people" },
  marks: [
    { at: NOW - 5 * HOUR, kind: "person", title: "devon 30 Dec 00:00: keep the old queue" },
    { at: NOW - 4 * HOUR, kind: "question", title: "architect 30 Dec 01:00: asked: which queue?" },
    { at: NOW - 30 * MINUTE, kind: "merged", title: "#11516 merged 30 Dec 04:30" },
    { at: NOW - 10 * HOUR, kind: "closed", title: "closed the issue 29 Dec 19:00" },
  ],
  state: { text: "1 person event · 1 question · 1 merged", tone: "plain" },
};

function show(rows: readonly ChartRow[], window = WINDOW, note?: ReactNode) {
  return render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <ActivityChart label="Agents on OSSV-472" rows={rows} window={window}>
        {note}
      </ActivityChart>
    </MemoryRouter>
  );
}

function rowOf(id: string): HTMLElement {
  const row = document.querySelector<HTMLElement>(`[data-chart-row="${id}"]`);
  if (row === null) throw new Error(`no chart row ${id}`);
  return row;
}

function numberOf(element: Element | null | undefined, name: string): number {
  return Number(element?.getAttribute(name));
}

function legendWords(): string[] {
  return [...document.querySelectorAll("[data-chart-legend-kind]")].map(
    (item) => item.textContent ?? ""
  );
}

function narrowScreen(): void {
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => false,
      matches: query === "(max-width: 719px)",
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
}

test("an agent row draws each hour's work as tall as its worked share, with its waiting on top", () => {
  show([AGENT]);
  const row = rowOf("architect");
  const work = [...row.querySelectorAll('[data-chart-bar="work"]')];
  const wait = [...row.querySelectorAll('[data-chart-bar="wait"]')];
  expect(work).toHaveLength(2);
  expect(wait).toHaveLength(2);
  const [half, full] = work;
  expect(numberOf(half, "height") / numberOf(full, "height")).toBeCloseTo(0.5);
  expect(numberOf(full, "y") + numberOf(full, "height")).toBe(21);
  const [halfWait, waitOnly] = wait;
  expect(numberOf(halfWait, "y") + numberOf(halfWait, "height")).toBeCloseTo(numberOf(half, "y"));
  expect(numberOf(halfWait, "height") / numberOf(half, "height")).toBeCloseTo(0.5);
  expect(numberOf(waitOnly, "y") + numberOf(waitOnly, "height")).toBe(21);
  expect(half?.getAttribute("fill")).toBe("var(--color-progress)");
  expect(halfWait?.getAttribute("fill")).toBe("var(--color-sky-200)");
  expect(half?.parentElement?.querySelector("title")?.textContent).toBe(
    "30 Dec 01:00: 30 min work, 15 min waiting"
  );
  expect(full?.parentElement?.querySelector("title")?.textContent).toBe(
    "30 Dec 02:00: 60 min work, 30 min waiting"
  );
  expect(waitOnly?.parentElement?.querySelector("title")?.textContent).toBe(
    "30 Dec 03:00: 20 min waiting, 10 min not known"
  );
});

test("an hour's time not known as work or waiting draws hatched grey on top, and the legend names it", () => {
  show([AGENT]);
  const unknown = [...rowOf("architect").querySelectorAll('[data-chart-bar="unknown"]')];
  expect(unknown).toHaveLength(1);
  const [band] = unknown;
  const wait = band?.parentElement?.querySelector('[data-chart-bar="wait"]');
  expect(numberOf(band, "y") + numberOf(band, "height")).toBeCloseTo(numberOf(wait, "y"));
  expect(numberOf(band, "height") / numberOf(wait, "height")).toBeCloseTo(0.5);
  const fill = band?.getAttribute("fill") ?? "";
  const id = /^url\(#(.+)\)$/u.exec(fill)?.[1] ?? "";
  expect(document.getElementById(id)?.tagName.toLowerCase()).toBe("pattern");
  expect(legendWords()).toContain("not known if work or waiting");
});

test("an agent row draws its open time as a thin line, a tick per compaction, its stage dots and a red stop bar when it failed", () => {
  show([AGENT]);
  const row = rowOf("architect");
  const open = row.querySelector("[data-chart-open]");
  expect(numberOf(open, "height")).toBe(2);
  expect(open?.querySelector("title")?.textContent).toBe("open 29 Dec 23:00 to 30 Dec 04:00");
  const compactions = [...row.querySelectorAll("[data-chart-compaction]")];
  expect(compactions.map((tick) => tick.querySelector("title")?.textContent)).toEqual([
    "compaction 30 Dec 02:30",
    "compaction 30 Dec 03:30",
  ]);
  for (const tick of compactions) expect(numberOf(tick, "y1")).toBe(0);
  const stop = row.querySelector("[data-chart-stop]");
  expect(stop?.getAttribute("data-chart-stop")).toBe("failed");
  expect(stop?.getAttribute("stroke")).toBe("var(--color-danger)");
  expect(numberOf(stop, "stroke-width")).toBe(3);
  expect(stop?.querySelector("title")?.textContent).toBe("failed, stopped 30 Dec 04:00");
  expect(
    [...row.querySelectorAll("[data-chart-stage]")].map((dot) => [
      dot.getAttribute("data-chart-stage"),
      dot.getAttribute("stroke"),
    ])
  ).toEqual([
    ["passed", "var(--color-success)"],
    ["failed", "var(--color-danger)"],
  ]);
  expect(row.querySelector("svg")?.getAttribute("aria-hidden")).toBe("true");
  expect(row.querySelector("[data-chart-now]")).not.toBeNull();
});

test("a stopped agent that did not fail draws a dark stop bar", () => {
  show([{ ...AGENT, stop: { at: NOW - HOUR, failed: false } }]);
  const stop = rowOf("architect").querySelector("[data-chart-stop]");
  expect(stop?.getAttribute("data-chart-stop")).toBe("stopped");
  expect(stop?.getAttribute("stroke")).toBe("var(--color-ink-secondary)");
  expect(legendWords()).toContain("stopped");
  expect(legendWords()).not.toContain("stopped, failed");
});

test("subagent rows share the card's cap and one bar scale, so equal counts draw equal bars", () => {
  show([subagents("few", 5, "kid"), subagents("most", 20, "kid"), subagents("big", 20, "big")]);
  const few = rowOf("few").querySelector('[data-chart-bar="count"]');
  const most = rowOf("most").querySelector('[data-chart-bar="count"]');
  const big = rowOf("big").querySelector('[data-chart-bar="count"]');
  expect(numberOf(few, "height") / numberOf(most, "height")).toBeCloseTo(0.25);
  expect(numberOf(most, "height")).toBe(16 - 1 - 7);
  expect(numberOf(big, "height")).toBe(16 - 1 - 7);
  expect(rowOf("few").querySelector("svg")?.getAttribute("height")).toBe("16");
  expect(rowOf("big").querySelector("svg")?.getAttribute("height")).toBe("34");
  expect(few?.querySelector("title")?.textContent).toBe("30 Dec 02:00: 5 subagents");
  expect(within(rowOf("few")).getByTitle("891 compactions").textContent).toBe("▼891");
});

test("a mark row draws a tick per mark inside the window, merges tall, and the legend names only what the rows draw", () => {
  show([AGENT, subagents("kids", 10, "kid"), PEOPLE]);
  const marks = [...rowOf("people").querySelectorAll("[data-chart-mark]")];
  expect(marks.map((mark) => mark.getAttribute("data-chart-mark"))).toEqual([
    "person",
    "question",
    "merged",
  ]);
  const [person, question, merged] = marks;
  expect(person?.getAttribute("stroke")).toBe("var(--color-ink-muted)");
  expect(question?.getAttribute("stroke")).toBe("var(--color-danger)");
  expect(merged?.getAttribute("stroke")).toBe("var(--color-success)");
  expect(numberOf(merged, "y1")).toBeLessThan(numberOf(person, "y1"));
  expect(question?.querySelector("title")?.textContent).toBe(
    "architect 30 Dec 01:00: asked: which queue?"
  );
  expect(legendWords()).toEqual([
    "at work, taller = more of the hour",
    "subagents, taller = more of them",
    "waiting",
    "not known if work or waiting",
    "open, not working",
    "▼ compaction",
    "stopped, failed",
    "stage failed",
    "stage passed",
    "person",
    "question",
    "merged",
  ]);
});

test("the work hours column is named only when a row has hours", () => {
  const view = show([AGENT, PEOPLE]);
  expect(screen.getByText("work h")).toBeInTheDocument();
  view.unmount();
  show([{ ...AGENT, hours: null }, subagents("none", 2, "kid"), PEOPLE]);
  expect(screen.queryByText("work h")).toBeNull();
});

test("a long quiet time before now folds into an amber band in every lane, named in the axis and the legend", () => {
  const window: ChartWindow = {
    amber: true,
    first: NOW - 30 * HOUR,
    last: NOW - 20 * HOUR,
    now: NOW,
  };
  const earlier = { at: NOW - 25 * HOUR, kind: "person" as const, title: "devon 29 Dec 04:00: hi" };
  const idle = { ...AGENT, compactions: [], open: null, stages: [], stop: null, work: [] };
  show([{ ...PEOPLE, marks: [earlier] }, idle], window);
  const bands = [...document.querySelectorAll("[data-chart-fold]")];
  expect(bands).toHaveLength(2);
  expect(numberOf(rowOf("people").querySelector("[data-chart-mark]"), "x1")).toBeGreaterThan(130);
  for (const band of bands) {
    expect(band.getAttribute("data-chart-fold")).toBe("amber");
    expect(numberOf(band.querySelector("rect"), "width")).toBeCloseTo(130);
  }
  expect(document.querySelector("[data-chart-fold-label]")?.textContent).toBe("20 h quiet");
  expect(legendWords()).toEqual(["person", "quiet time, folded"]);
});

test("on a 455 px strip the fold label sits after now and drops the word quiet, so the two never overlap", () => {
  stripWide(455);
  const window: ChartWindow = {
    amber: true,
    first: NOW - 7 * HOUR,
    last: NOW - 6 * HOUR,
    now: NOW,
  };
  show([{ ...AGENT, compactions: [], open: null, stages: [], stop: null, work: [] }], window);
  const fold = document.querySelector("[data-chart-fold-label]");
  expect(fold?.textContent).toBe("6 h");
  expect(fold?.previousElementSibling?.textContent).toBe("now");
  expect(fold?.parentElement?.className).toContain("flex");
  const ticks = [...document.querySelectorAll<HTMLElement>("[data-chart-tick]")];
  expect(ticks.length).toBeGreaterThan(1);
  for (const tick of ticks) expect(Number.parseFloat(tick.style.left)).toBeGreaterThan(20);
});

test("on a strip too narrow for even the hours, the fold label is left out", () => {
  stripWide(200);
  const window: ChartWindow = {
    amber: true,
    first: NOW - 7 * HOUR,
    last: NOW - 6 * HOUR,
    now: NOW,
  };
  show([{ ...AGENT, compactions: [], open: null, stages: [], stop: null, work: [] }], window);
  expect(document.querySelector("[data-chart-fold-label]")).toBeNull();
  expect(document.querySelector("[data-chart-fold]")).not.toBeNull();
});

test("under 720 px the fold takes a fifth of the strip, its label drops the word, and lanes are 28 px tall", () => {
  narrowScreen();
  const window: ChartWindow = {
    amber: false,
    first: NOW - 30 * HOUR,
    last: NOW - 20 * HOUR,
    now: NOW,
  };
  show([PEOPLE, subagents("kids", 10, "kid"), { ...AGENT, size: "big" }], window);
  expect(document.querySelector("[data-chart-fold]")?.getAttribute("data-chart-fold")).toBe("grey");
  expect(numberOf(document.querySelector("[data-chart-fold] rect"), "width")).toBeCloseTo(200);
  expect(document.querySelector("[data-chart-fold-label]")?.textContent).toBe("20 h");
  expect(rowOf("people").querySelector("svg")?.getAttribute("height")).toBe("28");
  expect(rowOf("kids").querySelector("svg")?.getAttribute("height")).toBe("28");
  expect(rowOf("architect").querySelector("svg")?.getAttribute("height")).toBe("34");
});

test("a label with an address is a link with its title, then its count and compactions", () => {
  show([
    AGENT,
    { ...PEOPLE, id: "others", label: { count: "24", strong: true, text: "other agents" } },
  ]);
  const link = screen.getByRole("link", { name: "architect" });
  expect(link.getAttribute("href")).toBe("/activity/sessions/s1");
  expect(within(link).getByTitle("architect · 29 Dec 23:00 to 30 Dec 04:00")).not.toBeNull();
  expect(within(rowOf("architect")).getByTitle("2 compactions").textContent).toBe("▼2");
  const others = within(rowOf("others"));
  expect(others.queryByRole("link")).toBeNull();
  expect(others.getByText("other agents").className).toContain("font-semibold");
  expect(others.getByText("24")).not.toBeNull();
});

test("the state shows its lead in bold before its words, in its tone, one line with its title", () => {
  show([AGENT, PEOPLE]);
  const state = within(rowOf("architect")).getByTitle("last step 30 Dec 03:55");
  expect(state.textContent).toBe("failed · stopped 1 h ago · last step 03:55");
  expect(state.className).toContain("truncate");
  expect(state.className).toContain("text-danger");
  expect(within(state).getByText("failed").className).toContain("font-semibold");
  const plain = within(rowOf("people")).getByTitle("1 person event · 1 question · 1 merged");
  expect(plain.className).toContain("text-ink-secondary");
});

test("the card is a labelled figure with each row's hours, its note under the rows and the legend last", () => {
  show([AGENT, PEOPLE], WINDOW, "Before 22 Dec: architect stopped 19 Dec");
  const figure = screen.getByRole("figure", { name: "Agents on OSSV-472" });
  expect(within(rowOf("architect")).getByText("1.5")).not.toBeNull();
  const note = figure.querySelector("[data-chart-note]");
  expect(note?.textContent).toBe("Before 22 Dec: architect stopped 19 Dec");
  expect(note?.previousElementSibling?.getAttribute("data-chart-row")).toBe("people");
  expect(note?.nextElementSibling?.hasAttribute("data-chart-legend")).toBe(true);
  expect(within(figure).getByText("work h")).not.toBeNull();
});

test("a card with no rows draws no legend", () => {
  show([]);
  expect(document.querySelector("[data-chart-legend]")).toBeNull();
  expect(document.querySelector("[data-chart-row]")).toBeNull();
});
