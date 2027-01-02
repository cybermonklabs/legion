import { expect, test } from "bun:test";

import {
  activityIssueAddress,
  activitySessionAddress,
  type DetailScope,
  detailWindow,
} from "./detail-address";

const READ_AT = Date.parse("2027-01-02T07:00:00.000Z");
const DAY = 24 * 60 * 60 * 1_000;

test("a window with no times ends when the page was read and reaches seven days back", () => {
  expect(detailWindow("", "", "", READ_AT)).toEqual({
    from: new Date(READ_AT - 7 * DAY).toISOString(),
    to: new Date(READ_AT).toISOString(),
  });
});

test("a lone end or a lone cut ends the window there, never at the time the page was read", () => {
  const end = "2026-12-20T10:00:00.000Z";
  const week = new Date(Date.parse(end) - 7 * DAY).toISOString();
  expect(detailWindow("", end, "", READ_AT)).toEqual({ from: week, to: end });
  expect(detailWindow("", "", end, READ_AT)).toEqual({ from: week, to: end });
  expect(detailWindow("", "later", end, READ_AT)).toEqual({ from: week, to: end });
});

test("a start more than seven days before the end gives a seven-day window, and a start at or after the end stays", () => {
  const end = "2026-12-20T10:00:00.000Z";
  const week = new Date(Date.parse(end) - 7 * DAY).toISOString();
  expect(detailWindow("2026-12-01T00:00:00.000Z", end, "", READ_AT)).toEqual({
    from: week,
    to: end,
  });
  expect(detailWindow("2026-12-21T00:00:00.000Z", end, "", READ_AT)).toEqual({
    from: "2026-12-21T00:00:00.000Z",
    to: end,
  });
  expect(detailWindow("2026-12-21T00:00:00.000Z", "", end, READ_AT)).toEqual({
    from: "2026-12-21T00:00:00.000Z",
    to: end,
  });
  expect(detailWindow("2026-12-19T00:00:00.000Z", end, "", READ_AT)).toEqual({
    from: "2026-12-19T00:00:00.000Z",
    to: end,
  });
});

test("the window keeps each time of the address as it was written, to the microsecond", () => {
  const end = "2026-12-20T10:00:00.123456Z";
  const start = "2026-12-19T00:00:00.000001Z";
  expect(detailWindow(start, end, "", READ_AT)).toEqual({ from: start, to: end });
  expect(detailWindow("", "", end, READ_AT).to).toBe(end);
  expect(detailWindow("2026-12-19", end, "", READ_AT)).toEqual({
    from: "2026-12-19T00:00:00.000Z",
    to: end,
  });
});

const LIVE: DetailScope = {
  cut: "",
  from: "2026-12-26T07:00:00.000Z",
  pinned: false,
  project: "INFRA",
  to: "2027-01-02T07:00:00.000Z",
};

test("a live page's links carry no window, so the next page reads to its own now", () => {
  const address = new URL(activityIssueAddress("INFRA-9412", LIVE), "https://dispatch.test");
  expect(address.pathname).toBe("/activity/issues/INFRA-9412");
  expect([...address.searchParams.keys()]).toEqual(["project"]);
});

test("a pinned page's links carry its window and cut, and a session link names its issue", () => {
  const pinned = { ...LIVE, cut: "2027-01-01T07:00:00.000Z", pinned: true };
  const address = new URL(
    activitySessionAddress("01a2f3c4", pinned, "INFRA-9412"),
    "https://dispatch.test"
  );
  expect(address.pathname).toBe("/activity/sessions/01a2f3c4");
  expect(Object.fromEntries(address.searchParams)).toEqual({
    cut: pinned.cut,
    from: pinned.from,
    issue: "INFRA-9412",
    project: "INFRA",
    to: pinned.to,
  });
});
