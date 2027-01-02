import { expect, test } from "bun:test";

import {
  ACTIVITY_MAX_WINDOW_MS,
  ACTIVITY_WINDOW_MS,
  activityAddress,
  activitySessionAddress,
  activityWindowOf,
} from "./activity-address";

const READ_AT = Date.parse("2027-01-02T05:00:00Z");

const SCOPE = {
  project: "INFRA",
  root: "INFRA-9398",
  window: { from: "2027-01-01T05:00:00.000Z", to: "2027-01-02T05:00:00.000Z" },
};

test("with no window in the address the page reads the last 24 hours up to the read", () => {
  expect(activityWindowOf("", "", READ_AT)).toEqual({
    from: new Date(READ_AT - ACTIVITY_WINDOW_MS).toISOString(),
    to: new Date(READ_AT).toISOString(),
  });
});

test("the window of the address is kept exactly", () => {
  const window = activityWindowOf("2026-12-30T00:00:00Z", "2027-01-01T12:00:00Z", READ_AT);
  expect(window).toEqual({
    from: "2026-12-30T00:00:00.000Z",
    to: "2027-01-01T12:00:00.000Z",
  });
});

test("a window longer than 7 days is cut to the 7 days before its end", () => {
  const window = activityWindowOf("2026-12-01T00:00:00Z", "2027-01-01T00:00:00Z", READ_AT);
  expect(window.to).toBe("2027-01-01T00:00:00.000Z");
  expect(Date.parse(window.to) - Date.parse(window.from)).toBe(ACTIVITY_MAX_WINDOW_MS);
});

test("a window that is not a time, or ends before it starts, falls back to the last 24 hours", () => {
  const fallback = {
    from: new Date(READ_AT - ACTIVITY_WINDOW_MS).toISOString(),
    to: new Date(READ_AT).toISOString(),
  };
  expect(activityWindowOf("yesterday", "2027-01-01T00:00:00Z", READ_AT)).toEqual(fallback);
  expect(activityWindowOf("2027-01-01T00:00:00Z", "2026-12-01T00:00:00Z", READ_AT)).toEqual(
    fallback
  );
});

test("an Activity address carries the project, the issue tree and the window", () => {
  const address = new URL(activityAddress("/activity", SCOPE), "http://dispatch.test");
  expect(address.pathname).toBe("/activity");
  expect(address.searchParams.get("project")).toBe("INFRA");
  expect(address.searchParams.get("root")).toBe("INFRA-9398");
  expect(address.searchParams.get("from")).toBe(SCOPE.window.from);
  expect(address.searchParams.get("to")).toBe(SCOPE.window.to);
});

test("a session address holds the host and the id in its path and keeps the scope in its query", () => {
  const address = new URL(
    activitySessionAddress({ host: "g1-chain", id: "01JQ8Z3M7K9P2R4T6V8X0Y2A4C" }, SCOPE),
    "http://dispatch.test"
  );
  expect(address.pathname).toBe("/activity/sessions/g1-chain/01JQ8Z3M7K9P2R4T6V8X0Y2A4C");
  expect(address.searchParams.get("project")).toBe("INFRA");
  expect(address.searchParams.get("from")).toBe(SCOPE.window.from);
  expect(address.searchParams.get("to")).toBe(SCOPE.window.to);
});

test("an issue tree that is not chosen is left out of the address", () => {
  const address = new URL(
    activityAddress("/activity", { ...SCOPE, root: "" }),
    "http://dispatch.test"
  );
  expect(address.searchParams.has("root")).toBe(false);
});
