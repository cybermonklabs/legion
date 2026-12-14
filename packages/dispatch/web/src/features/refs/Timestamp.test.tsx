import { expect, jest, spyOn, test } from "bun:test";
import { render } from "@testing-library/react";

import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { setPeriodForTests } from "../../lib/periods";
import { relativeTimeLabel } from "./relative-time";
import { Timestamp } from "./Timestamp";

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

const NOW = Date.parse("2026-09-10T12:00:00.000Z");
const MINUTE = 60_000;
const DAY = 24 * 60 * MINUTE;

test("a timestamp redraws once its injected tick passes, not before", async () => {
  const tickMs = 79;
  setPeriodForTests("timestampTick", tickMs);
  await onFakeClock(async () => {
    jest.setSystemTime(NOW);
    const at = new Date(NOW - (MINUTE - tickMs));
    const view = render(<Timestamp at={at.toISOString()} />);
    try {
      await jump(tickMs - 2);
      expect(view.getByText("just now")).toBeInTheDocument();
      await jump(0);
      const label = relativeTimeLabel(at, NOW + tickMs);
      if (label === undefined) throw new Error("the valid timestamp has no relative label");
      expect(view.getByText(label)).toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });
});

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
    // Wider than 32rem of the ask body the long form shows and the short one is `hidden`, which
    // is `display: none` and takes the form out of the accessibility tree; the container query of
    // the ask body's own width swaps them under it.
    expect(long).not.toHaveClass("hidden");
    expect(short).toHaveClass("hidden");
    expect(long).toHaveClass("@max-[32rem]/ask-body:hidden");
    expect(short).toHaveClass("@max-[32rem]/ask-body:inline");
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
