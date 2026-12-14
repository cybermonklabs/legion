import { expect, jest, spyOn, test } from "bun:test";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import shownValues from "../../../../../contracts/fixtures/shown-values.json";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { issuePriorityOf } from "../../features/issue/issue-priority";
import { columnText } from "../../features/search/blocks/block-cells";
import { CompactAge, TICK_INTERVAL_MS, Timestamp } from "./age";
import { PriorityValue } from "./priority";
import { relativeTimeLabel } from "./relative-time";

test("Timestamp renders the current relative label for a frozen clock", () => {
  const now = Date.parse("2026-09-10T12:00:00.000Z");
  const at = new Date(now - 5 * 60_000).toISOString();
  const nowSpy = spyOn(Date, "now").mockReturnValue(now);
  const view = render(<Timestamp at={at} />);

  try {
    const time = view.getByText("5 minutes ago");
    expect(time.tagName).toBe("TIME");
    expect(time.getAttribute("dateTime")).toBe(at);
    expect(time.getAttribute("title")).toBe(new Date(at).toLocaleString());
  } finally {
    view.unmount();
    nowSpy.mockRestore();
  }
});

test("Timestamp reflects a future time as 'in N minutes'", () => {
  const now = Date.parse("2026-09-10T12:00:00.000Z");
  const at = new Date(now + 2 * 60_000).toISOString();
  const nowSpy = spyOn(Date, "now").mockReturnValue(now);
  const view = render(<Timestamp at={at} />);

  try {
    expect(view.getByText("in 2 minutes")).toBeDefined();
  } finally {
    view.unmount();
    nowSpy.mockRestore();
  }
});

// packages/contracts/fixtures/shown-values.json holds the words the web writes for a priority and
// for a time relative to now, across each threshold of relativeTimeLabel. A priority row that
// holds an issue's resolved_priority and priority_from beside its own priority is the priority the
// issue works at, as every surface of the bar draws it (`PriorityValue`): one it takes from an
// issue above it with that issue, "P0 · from ACME-1". The command bar's agent gives its model the
// same words beside each such value of a tool result, and its Go test holds it to the same rows,
// so the agent's answer and the page say each value alike: a change of either rule fails a test
// until the fixture and the other side follow it.
test("the web writes each priority and time as packages/contracts' shown-values fixture says", () => {
  const times = shownValues.rows.filter((row) => row.kind === "time");
  const priorities = shownValues.rows.filter((row) => row.kind === "priority");
  expect(times.length).toBeGreaterThan(0);
  expect(priorities.map((row) => row.value)).toEqual([0, 1, 2, 3, null, null]);
  for (const row of times) {
    const written = relativeTimeLabel(new Date(String(row.value)), Date.parse(row.now));
    expect(`${row.value} at ${row.now}: ${written}`).toBe(
      `${row.value} at ${row.now}: ${row.shown}`
    );
  }
  let inherited = 0;
  for (const row of priorities) {
    let written = columnText("priority", row.value);
    if ("resolved_priority" in row) {
      inherited += 1;
      const drawn = render(
        <MemoryRouter>
          <PriorityValue priority={issuePriorityOf({ ...row, priority: row.value })} />
        </MemoryRouter>
      );
      written = drawn.container.textContent ?? "";
      drawn.unmount();
    }
    expect(`priority ${JSON.stringify(row)}: ${written}`).toBe(
      `priority ${JSON.stringify(row)}: ${row.shown}`
    );
  }
  expect(inherited).toBe(1);
});

const NOW = Date.parse("2026-09-10T12:00:00.000Z");
const MINUTE = 60_000;
const DAY = 24 * 60 * MINUTE;

test.each([
  [0, "just now", "just now"],
  [59_000, "just now", "just now"],
  [90 * MINUTE, "1 hour ago", "1h ago"],
  [47 * 60 * MINUTE, "2 days ago", "2d ago"],
  [49 * 60 * MINUTE, "2 days ago", "2d ago"],
  [400 * DAY, "last year", "1y ago"],
  [-3 * DAY, "in 3 days", "in 3d"],
])("Timestamp at elapsed %d ms draws %s and %s", (elapsed, long, short) => {
  const at = new Date(NOW - elapsed).toISOString();
  const view = render(<Timestamp at={at} now={NOW} />);
  try {
    expect(view.container.querySelector("time")?.textContent).toBe(long);
    view.rerender(<Timestamp at={at} now={NOW} shortUnder="ask-body" />);
    const time = view.container.querySelector("time");
    if (long === short) {
      expect(time?.textContent).toBe(short);
      expect(time?.querySelector("[data-time-form]")).toBeNull();
    } else {
      expect(time?.querySelector('[data-time-form="long"]')?.textContent).toBe(long);
      expect(time?.querySelector('[data-time-form="short"]')?.textContent).toBe(short);
    }
  } finally {
    view.unmount();
  }
});

/** The ages the forms are read at, each with the value and unit `Intl.RelativeTimeFormat` says
 *  it in: two-digit minutes and hours, one day back (25 hours, which rounds to a day), one week
 *  back and one month back - the three the long form says as a word ("yesterday", "last week",
 *  "last month") and the short form as a number. */
const AGES = [
  { ago: 45 * MINUTE, unit: "minute", value: -45 },
  { ago: 23 * 60 * MINUTE, unit: "hour", value: -23 },
  { ago: 25 * 60 * MINUTE, unit: "day", value: -1 },
  { ago: 8 * DAY, unit: "week", value: -1 },
  { ago: 40 * DAY, unit: "month", value: -1 },
] as const;

test("relativeTimeLabel's short form is the locale's narrow words with a number for every unit, and its long form is unchanged", () => {
  const narrow = new Intl.RelativeTimeFormat(undefined, { numeric: "always", style: "narrow" });
  const long = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
  for (const { ago, unit, value } of AGES) {
    const at = new Date(NOW - ago);
    expect(relativeTimeLabel(at, NOW, "short"), `${value} ${unit}, short`).toBe(
      narrow.format(value, unit)
    );
    expect(relativeTimeLabel(at, NOW, "long"), `${value} ${unit}, long`).toBe(
      long.format(value, unit)
    );
    expect(relativeTimeLabel(at, NOW), `${value} ${unit}, by default`).toBe(
      long.format(value, unit)
    );
  }
});

test("relativeTimeLabel says 'just now' in both forms under a minute", () => {
  const at = new Date(NOW - 59_000);
  expect(relativeTimeLabel(at, NOW, "short")).toBe("just now");
  expect(relativeTimeLabel(at, NOW, "long")).toBe("just now");
});

test("relativeTimeLabel leaves an unreadable timestamp without a label", () => {
  const at = new Date("not a date");
  expect(relativeTimeLabel(at, NOW)).toBeUndefined();
  expect(relativeTimeLabel(at, NOW, "short")).toBeUndefined();
});

test("Timestamp with shortUnder draws both forms in one time, each keyed to the container, and keeps its instant", () => {
  const at = new Date(NOW - 45 * MINUTE).toISOString();
  const nowSpy = spyOn(Date, "now").mockReturnValue(NOW);
  const view = render(<Timestamp at={at} shortUnder="ask-body" />);

  try {
    const times = view.container.querySelectorAll("time");
    expect(times).toHaveLength(1);
    const time = times[0];
    expect(time?.getAttribute("dateTime")).toBe(at);
    expect(time?.getAttribute("title")).toBe(new Date(at).toLocaleString());
    const long = time?.querySelector('[data-time-form="long"]');
    const short = time?.querySelector('[data-time-form="short"]');
    expect(long?.textContent).toBe("45 minutes ago");
    expect(short?.textContent).toBe("45m ago");
    // `hidden` is `display: none`, which takes the form out of the accessibility tree.
    expect(long?.className).toBe("@max-[32rem]/ask-body:hidden");
    expect(short?.className).toBe("hidden @max-[32rem]/ask-body:inline");
  } finally {
    view.unmount();
    nowSpy.mockRestore();
  }
});

test("Timestamp with shortUnder draws 'just now' once, since both forms say it", () => {
  const at = new Date(NOW - 5_000).toISOString();
  const nowSpy = spyOn(Date, "now").mockReturnValue(NOW);
  const view = render(<Timestamp at={at} shortUnder="ask-body" />);

  try {
    const time = view.getByText("just now");
    expect(time.tagName).toBe("TIME");
    expect(time.querySelector("[data-time-form]")).toBeNull();
  } finally {
    view.unmount();
    nowSpy.mockRestore();
  }
});

test("one shared tick advances every mounted relative form and stops after the last unmount", async () => {
  await onFakeClock(async () => {
    jest.setSystemTime(NOW);
    const at = new Date(NOW - 45 * MINUTE).toISOString();
    const timeout = spyOn(globalThis, "setTimeout");
    const scheduledTicks = () =>
      timeout.mock.calls.filter(([, delay]) => delay === TICK_INTERVAL_MS).length;
    const first = render(<Timestamp at={at} />);
    const second = render(<Timestamp at={at} shortUnder="ask-body" />);
    try {
      expect(scheduledTicks()).toBe(1);
      expect(first.container.querySelector("time")?.textContent).toBe("45 minutes ago");
      expect(second.container.querySelector('[data-time-form="long"]')?.textContent).toBe(
        "45 minutes ago"
      );
      expect(second.container.querySelector('[data-time-form="short"]')?.textContent).toBe(
        "45m ago"
      );
      await jump(2 * TICK_INTERVAL_MS);
      expect(scheduledTicks()).toBeGreaterThan(1);
      expect(first.container.querySelector("time")?.textContent).toBe("46 minutes ago");
      expect(second.container.querySelector('[data-time-form="long"]')?.textContent).toBe(
        "46 minutes ago"
      );
      expect(second.container.querySelector('[data-time-form="short"]')?.textContent).toBe(
        "46m ago"
      );
      expect(first.container.querySelector("time")).toHaveAttribute("datetime", at);
      expect(second.container.querySelector("time")).toHaveAttribute("datetime", at);
      first.unmount();
      await jump(2 * TICK_INTERVAL_MS);
      expect(scheduledTicks()).toBeGreaterThan(2);
      expect(second.container.querySelector('[data-time-form="long"]')?.textContent).toBe(
        "47 minutes ago"
      );
      expect(second.container.querySelector('[data-time-form="short"]')?.textContent).toBe(
        "47m ago"
      );
      expect(second.container.querySelector("time")).toHaveAttribute("datetime", at);
      second.unmount();
      const afterUnmount = scheduledTicks();
      await jump(2 * TICK_INTERVAL_MS);
      expect(scheduledTicks()).toBe(afterUnmount);
    } finally {
      first.unmount();
      second.unmount();
      timeout.mockRestore();
    }
  });
});

test("an unreadable timestamp keeps its text without an invalid datetime", () => {
  const view = render(<Timestamp at="not a date" />);
  try {
    const time = view.getByText("not a date");
    expect(time.tagName).toBe("TIME");
    expect(time).not.toHaveAttribute("datetime");
    expect(time).not.toHaveAttribute("title");
    expect(time).toHaveAttribute("data-list-part", "age");
    expect(time).toHaveAttribute("data-list-form", "relative");
  } finally {
    view.unmount();
  }
});

test("CompactAge keeps its compact words and host classes without a title or tick", async () => {
  await onFakeClock(async () => {
    jest.setSystemTime(NOW);
    const at = new Date(NOW - 45 * MINUTE).toISOString();
    const view = render(<CompactAge at={at} className="shrink-0 text-xs" />);
    try {
      const time = view.getByText("45m");
      expect(view.container.querySelectorAll("time")).toHaveLength(1);
      expect(time).toHaveAttribute("datetime", at);
      expect(time).toHaveAttribute("class", "shrink-0 text-xs");
      expect(time).toHaveAttribute("data-list-part", "age");
      expect(time).toHaveAttribute("data-list-form", "compact");
      expect(time).not.toHaveAttribute("title");
      expect(jest.getTimerCount()).toBe(0);
      await jump(2 * TICK_INTERVAL_MS);
      expect(time.textContent).toBe("45m");
    } finally {
      view.unmount();
    }
  });
});
