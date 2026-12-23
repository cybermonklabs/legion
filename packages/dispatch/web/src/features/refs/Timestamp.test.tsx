import { expect, jest, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";

import { relativeTimeLabel } from "./relative-time";
import { resetTimestampTick, TICK_INTERVAL_MS, Timestamp } from "./Timestamp";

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

const AGES = [
  { ago: 45 * MINUTE, unit: "minute", value: -45 },
  { ago: 23 * 60 * MINUTE, unit: "hour", value: -23 },
  { ago: 25 * 60 * MINUTE, unit: "day", value: -1 },
  { ago: 8 * DAY, unit: "week", value: -1 },
  { ago: 40 * DAY, unit: "month", value: -1 },
] as const;

// If this test fails because it is brittle, delete it.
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

test("relativeTimeLabel leaves an unreadable timestamp without a label", () => {
  const at = new Date("not a date");
  expect(relativeTimeLabel(at, NOW)).toBeUndefined();
  expect(relativeTimeLabel(at, NOW, "short")).toBeUndefined();
});

test("a tick moves each timestamp to the moved clock's words", () => {
  jest.useFakeTimers();
  const start = Date.now();
  const turning = new Date(start - 45_000).toISOString();
  const standing = new Date(start - 3 * DAY).toISOString();
  const view = render(
    <>
      <Timestamp at={turning} shortUnder="ask-body" />
      <Timestamp at={standing} />
    </>
  );
  const [turningTime, standingTime] = view.container.querySelectorAll("time");
  const drawnForms = () => ({
    long: turningTime?.querySelector('[data-time-form="long"]')?.textContent ?? null,
    short: turningTime?.querySelector('[data-time-form="short"]')?.textContent ?? null,
    whole: turningTime?.textContent ?? null,
  });

  try {
    expect(turningTime?.textContent).toBe("just now");
    expect(standingTime?.textContent).toBe("3 days ago");
    for (const [tick, long, short] of [
      [1, "1 minute ago", "1m ago"],
      [2, "2 minutes ago", "2m ago"],
      [3, "2 minutes ago", "2m ago"],
      [4, "3 minutes ago", "3m ago"],
      [5, "3 minutes ago", "3m ago"],
    ] as const) {
      act(() => {
        jest.advanceTimersByTime(TICK_INTERVAL_MS);
      });
      expect(drawnForms(), `the moved clock's words at tick ${tick}`).toEqual({
        long,
        short,
        whole: `${long}${short}`,
      });
      expect(standingTime?.textContent).toBe("3 days ago");
    }
    for (const [time, at] of [
      [turningTime, turning],
      [standingTime, standing],
    ] as const) {
      expect(time?.getAttribute("dateTime")).toBe(at);
      expect(time?.getAttribute("title")).toBe(new Date(at).toLocaleString());
    }
  } finally {
    view.unmount();
    resetTimestampTick();
    jest.useRealTimers();
  }
});
