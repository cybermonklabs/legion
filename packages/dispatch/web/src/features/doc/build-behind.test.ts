import { expect, jest, spyOn, test } from "bun:test";
import type { PageOfDashboardBuildV2 } from "@legion/contracts/dispatch-api-v2";
import { act, renderHook } from "@testing-library/react";

import { runningPage } from "../../__tests__/running-page";
import { useBuildBehind } from "./build-behind";

test("a page learns only at the end of a roll that its build is behind, and then asks no more", async () => {
  const entry = runningPage("/assets/index-current.js");
  let live = ["/assets/index-current.js", "/assets/index-next.js"];
  const answer = Object.assign(
    async () =>
      Response.json({
        items: live.map((entry, index) => ({ entry, serving: index === 0 })),
        limit: 50,
        offset: 0,
        total: live.length,
      } satisfies PageOfDashboardBuildV2),
    { preconnect: () => {} }
  );
  const fetch = spyOn(globalThis, "fetch").mockImplementation(answer);
  jest.useFakeTimers();
  try {
    const aMinute = () =>
      act(async () => {
        jest.advanceTimersByTime(60_000);
      });
    const { rerender, result } = renderHook((asking: boolean) => useBuildBehind(asking), {
      initialProps: false,
    });
    await aMinute();
    expect(fetch).toHaveBeenCalledTimes(0);

    rerender(true);
    await act(async () => {});
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(result.current, "while both builds are served").toBe(false);

    live = ["/assets/index-next.js"];
    await aMinute();
    expect(result.current).toBe(true);
    await aMinute();
    expect(fetch).toHaveBeenCalledTimes(2);
  } finally {
    jest.useRealTimers();
    fetch.mockRestore();
    entry.remove();
  }
});
