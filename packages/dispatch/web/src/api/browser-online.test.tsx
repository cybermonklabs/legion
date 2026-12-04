import { expect, jest, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import { realClock } from "../__tests__/fake-clock";
import { formatLocalHourMinute, isBrowserOnline, useBrowserOnline } from "./browser-online";

test("a browser that starts offline records its load time and updates on online and offline events", () => {
  jest.useFakeTimers();
  const start = new Date(2026, 9, 12, 9, 45);
  jest.setSystemTime(start);
  const original = Object.getOwnPropertyDescriptor(navigator, "onLine");
  Object.defineProperty(navigator, "onLine", { configurable: true, value: false });
  const { result, unmount } = renderHook(useBrowserOnline);
  try {
    expect(result.current).toEqual({ online: false, offlineSince: start.getTime() });
    expect(isBrowserOnline()).toBe(false);
    expect(formatLocalHourMinute(start.getTime())).toBe(
      new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit" }).format(start)
    );

    act(() => window.dispatchEvent(new Event("online")));
    expect(result.current).toEqual({ online: true, offlineSince: null });
    expect(isBrowserOnline()).toBe(true);

    const later = start.getTime() + 150_000;
    jest.setSystemTime(later);
    act(() => window.dispatchEvent(new Event("offline")));
    expect(result.current).toEqual({ online: false, offlineSince: later });
    const offline = result.current;
    jest.setSystemTime(later + 60_000);
    act(() => window.dispatchEvent(new Event("offline")));
    expect(result.current).toBe(offline);
  } finally {
    unmount();
    if (original === undefined) Reflect.deleteProperty(navigator, "onLine");
    else Object.defineProperty(navigator, "onLine", original);
    window.dispatchEvent(new Event("online"));
    realClock();
  }
});
