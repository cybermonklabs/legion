import { expect, test } from "bun:test";
import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { axisOf, HOUR, wallClock } from "../plan-filter/gantt-time";
import { compactMilestoneWords } from "./milestone-owner-dates";
import type { MilestoneSign } from "./milestone-sign";
import type { Frame } from "./TimelineRows";
import { forecasts } from "./timeline-arithmetic";
import { TIMELINE_NOW as NOW, timelineRun, timelineTask } from "./timeline-fixture";
import { type MilestoneItem, milestoneItems } from "./timeline-milestone-rows";
import { milestoneParts } from "./timeline-milestones";
import { TIMELINE_WORDS } from "./timeline-words";

const UTC = wallClock("UTC");
const day = (at: number) =>
  new Intl.DateTimeFormat("en-US", { day: "numeric", month: "short", timeZone: "UTC" }).format(at);

function frameOf(compact: boolean): Frame {
  return {
    axis: axisOf(NOW - 72 * HOUR, NOW + 240 * HOUR, 12, UTC),
    closed: false,
    compact,
    cut: undefined,
    day,
    finish: undefined,
    freed: new Map(),
    historyFailed: false,
    issueKey: "CORE-1",
    late: new Set(),
    most: 1,
    names: new Map(),
    now: NOW,
    ratio: null,
    room: 800,
    sameDay: (one, other) => {
      const first = UTC.read(one);
      const second = UTC.read(other);
      return first.year === second.year && first.month === second.month && first.day === second.day;
    },
    when: day,
  };
}

function itemOf(sign: MilestoneSign): MilestoneItem {
  const tasks = [
    timelineTask("a", { estimate_minutes: 60, runs: [timelineRun("implement", -2, null)] }),
  ];
  const milestone = {
    ask_details: [],
    done_at: null,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    expected_at: null,
    expected_first_at: null,
    expected_set_at: null,
    expected_set_by: null,
    id: "m1",
    issue_details: [],
    issues: [],
    missing_tasks: [],
    name: "Proved",
    omitted_issues: 0,
    order: 0,
    status: null,
    status_note: null,
    status_set_at: null,
    status_set_by: null,
    tasks: ["a"],
    updated_at: new Date(NOW - 48 * HOUR).toISOString(),
    updated_by: { id: "architect", kind: "session" },
    waits_for: {
      asks: [],
      issues: [],
      milestone_details: [],
      milestones: [],
      omitted_asks: 0,
      omitted_issues: 0,
      omitted_milestones: 0,
    },
    waits_until: null,
  } satisfies MilestoneRead;
  const [item] = milestoneItems([milestone], tasks, tasks, forecasts(tasks, NOW), NOW, UTC, null);
  if (item === undefined) throw new Error("no milestone item");
  return { ...item, sign };
}

function drawn(item: MilestoneItem, compact: boolean) {
  const parts = milestoneParts({
    focused: false,
    frame: frameOf(compact),
    item,
    onToggle: () => {},
    open: true,
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <div data-part="facts">{parts.facts}</div>
        <div data-part="details">{parts.details}</div>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

const NOTE =
  "waits for the approval of the statements and the choice of the proof tool, which the owner asked for in the plan";
const UNDER_WAY = { from: "tasks", kind: "under_way" } as const;
const BLOCKED: MilestoneSign = {
  by: "owner",
  found: UNDER_WAY,
  kind: "blocked",
  note: NOTE,
  setAt: NOW - 30 * HOUR,
  setBy: { id: "owner@example.test", kind: "user" },
};

test("a blocked milestone in a pane says Blocked beside its bar and not its note, and its opened row says the whole note in words, then who marked it and when, where a pointer, the keyboard and a phone reach it; the issue page's row says it whole and repeats nothing", () => {
  const pane = drawn(itemOf(BLOCKED), true);
  const mark = pane.container.querySelector(
    '[data-part="facts"] [data-timeline-milestone-blocked]'
  );
  expect(mark?.textContent).toBe("Blocked");
  expect(pane.container.querySelector('[data-part="facts"]')?.textContent).not.toContain(NOTE);
  const whole = pane.container.querySelector(
    '[data-part="details"] [data-timeline-milestone-blocked-note]'
  );
  expect(whole?.textContent).toBe(TIMELINE_WORDS.milestone_blocked(NOTE));
  expect(
    pane.container.querySelector('[data-part="details"] [data-timeline-milestone-status-by]')
      ?.textContent
  ).toBe(
    TIMELINE_WORDS.milestone_status_set_by("blocked", "owner@example.test", day(NOW - 30 * HOUR))
  );
  expect(whole?.closest(".sr-only, [hidden], [title]")).toBeNull();
  expect(whole?.classList.contains("truncate")).toBe(false);
  pane.unmount();

  const page = drawn(itemOf(BLOCKED), false);
  const facts = page.container.querySelector('[data-part="facts"]')?.textContent ?? "";
  expect(facts.startsWith(TIMELINE_WORDS.milestone_blocked(NOTE))).toBe(true);
  expect(facts.split(TIMELINE_WORDS.milestone_blocked(NOTE)).length).toBe(2);
  expect(page.container.querySelector("[data-timeline-milestone-blocked-note]")).toBeNull();
  page.unmount();

  const clear = drawn(itemOf({ by: "derived", found: UNDER_WAY, kind: "under_way" }), true);
  expect(clear.container.querySelector("[data-timeline-milestone-blocked-note]")).toBeNull();
  expect(clear.container.querySelector("[data-timeline-milestone-blocked]")).toBeNull();
  clear.unmount();
});

test("a pane's opened milestone offers no due-day box, which stays on the issue page", () => {
  const sign: MilestoneSign = { by: "derived", found: UNDER_WAY, kind: "under_way" };
  const pane = drawn(itemOf(sign), true);
  expect(pane.container.querySelector("[data-timeline-milestone-due-control]")).toBeNull();
  pane.unmount();
  const page = drawn(itemOf(sign), false);
  expect(page.container.querySelector("[data-timeline-milestone-due-control]")).not.toBeNull();
  page.unmount();
});

test("a pane judges a milestone late by its owner's date alone, as its row's words do: a forecast past the due day beside an owner's date in time says no Likely late", () => {
  const item = itemOf({ by: "derived", found: UNDER_WAY, kind: "under_way" });
  const due = NOW + 96 * HOUR;
  const inTime: MilestoneItem = {
    ...item,
    estimate: { at: NOW + 48 * HOUR, firstAt: undefined, setAt: NOW - HOUR, setBy: undefined },
    forecast: { at: NOW + 144 * HOUR, late: true },
    standing: { ...item.standing, due },
  };
  const factsOf = (shown: MilestoneItem) => {
    const pane = drawn(shown, true);
    const facts = pane.container.querySelector('[data-part="facts"]')?.textContent ?? "";
    pane.unmount();
    return facts;
  };
  expect(factsOf(inTime)).not.toContain("Likely late");
  expect(compactMilestoneWords(inTime, NOW, day).red).toBe(false);

  const after: MilestoneItem = {
    ...inTime,
    estimate: { at: due + 24 * HOUR, firstAt: undefined, setAt: NOW - HOUR, setBy: undefined },
  };
  expect(factsOf(after)).toContain("Likely late");
  expect(compactMilestoneWords(after, NOW, day).red).toBe(true);

  const atTheEnd: MilestoneItem = {
    ...inTime,
    estimate: { at: due, firstAt: undefined, setAt: NOW - HOUR, setBy: undefined },
  };
  expect(factsOf(atTheEnd)).toContain("Likely late");
  expect(compactMilestoneWords(atTheEnd, NOW, day).red).toBe(true);
});
