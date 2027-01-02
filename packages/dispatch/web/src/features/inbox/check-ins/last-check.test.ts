import { afterEach, expect, setSystemTime, test } from "bun:test";
import { cleanup, renderHook } from "@testing-library/react";
import { type KeptLook, lookAt, useLastCheck, VISIT_GAP } from "./last-check";

const NOW = Date.parse("2027-01-02T00:00:00Z");
const MINUTE = 60_000;
const EARLIER_MARK = "2027-01-01T17:00:00Z";
const OWN_MARK = "2027-01-01T23:58:00Z";
const ELSEWHERE_MARK = "2027-01-01T23:59:00Z";

afterEach(() => {
  cleanup();
  setSystemTime();
  sessionStorage.clear();
});

test("a first visit measures from the read mark the Inbox row holds, one that Mark all read set included", () => {
  expect(lookAt(undefined, "thread-1", EARLIER_MARK, NOW)).toEqual({
    mark: EARLIER_MARK,
    own: null,
    seen: NOW,
    thread: "thread-1",
  });
});

test("a reopen soon after keeps the mark the visit began with while the row holds that mark or the one the visit set", () => {
  const kept: KeptLook = {
    mark: EARLIER_MARK,
    own: OWN_MARK,
    seen: NOW - 5 * MINUTE,
    thread: "thread-1",
  };
  expect(lookAt(kept, "thread-1", OWN_MARK, NOW)).toEqual({ ...kept, seen: NOW });
  expect(lookAt(kept, "thread-1", EARLIER_MARK, NOW)).toEqual({ ...kept, seen: NOW });
});

test("a mark set elsewhere, on another device or by Mark all read, begins a new visit at the next opening, within the visit gap too", () => {
  const kept: KeptLook = {
    mark: EARLIER_MARK,
    own: OWN_MARK,
    seen: NOW - 5 * MINUTE,
    thread: "thread-1",
  };
  expect(lookAt(kept, "thread-1", ELSEWHERE_MARK, NOW)).toEqual({
    mark: ELSEWHERE_MARK,
    own: null,
    seen: NOW,
    thread: "thread-1",
  });
});

test("after the person was away for the visit gap, a new visit takes the row's read mark", () => {
  const kept: KeptLook = {
    mark: EARLIER_MARK,
    own: OWN_MARK,
    seen: NOW - VISIT_GAP,
    thread: "thread-1",
  };
  expect(lookAt(kept, "thread-1", OWN_MARK, NOW).mark).toBe(OWN_MARK);
});

test("a visit kept for another thread, or kept in the future, is not this visit", () => {
  const other: KeptLook = { mark: EARLIER_MARK, own: null, seen: NOW - MINUTE, thread: "thread-2" };
  expect(lookAt(other, "thread-1", OWN_MARK, NOW).mark).toBe(OWN_MARK);
  const ahead: KeptLook = { mark: EARLIER_MARK, own: null, seen: NOW + MINUTE, thread: "thread-1" };
  expect(lookAt(ahead, "thread-1", OWN_MARK, NOW).mark).toBe(OWN_MARK);
});

test("a thread the person never read has no mark", () => {
  expect(lookAt(undefined, "thread-1", undefined, NOW).mark).toBeNull();
});

test("the pane keeps the mark its visit set, so a reopen after its own read mark measures from the mark before the visit, and a reopen after a mark set elsewhere measures from that one", () => {
  setSystemTime(NOW);
  const first = renderHook(() => useLastCheck("thread-1", EARLIER_MARK, OWN_MARK));
  expect(first.result.current).toBe(Date.parse(EARLIER_MARK));
  first.unmount();

  setSystemTime(NOW + 5 * MINUTE);
  const again = renderHook(() => useLastCheck("thread-1", OWN_MARK, OWN_MARK));
  expect(again.result.current, "its own read mark does not begin a new visit").toBe(
    Date.parse(EARLIER_MARK)
  );
  again.unmount();

  setSystemTime(NOW + 6 * MINUTE);
  const elsewhere = renderHook(() => useLastCheck("thread-1", ELSEWHERE_MARK, ELSEWHERE_MARK));
  expect(elsewhere.result.current, "a mark set elsewhere begins one").toBe(
    Date.parse(ELSEWHERE_MARK)
  );
});
