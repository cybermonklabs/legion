import { expect, type Page } from "@playwright/test";

import { DWELL_MS } from "../web/src/features/shell/useDwell";
import type { ApiRequests } from "./traffic";

const ROUND_TRIP_READ = "/api/v2/me/marks?kind=issue&limit=1";

const ROUND_TRIP_SOCKET = "/ws/round-trip";

export async function requestRoundTrip(page: Page): Promise<void> {
  await page.evaluate(async (path) => {
    await (await fetch(path)).text();
  }, ROUND_TRIP_READ);
}

export async function spendPageClock<T>(
  page: Page,
  ms: number,
  settled: () => T | Promise<T>,
  value: T,
  message: string
): Promise<void> {
  await page.clock.runFor(ms);
  await page.clock.setSystemTime(Date.now());
  await requestRoundTrip(page);
  await expect.poll(settled, { message }).toBe(value);
}

export async function spendTwoDwells(page: Page, traffic: ApiRequests): Promise<void> {
  const ended = () => traffic.quietFor(0);
  await expect
    .poll(ended, { intervals: [20], message: "a request of the page never ended" })
    .toBe(true);
  for (const half of ["first", "second"] as const) {
    await page.evaluate(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      const probe = new IntersectionObserver(() => {
        probe.disconnect();
        resolve();
      });
      probe.observe(document.documentElement);
      return promise;
    });
    if (half === "first") await page.clock.runFor(DWELL_MS);
    else await spendPageClock(page, DWELL_MS, ended, true, "a request the span sent never ended");
  }
}

export async function routeSocketRoundTrips(page: Page): Promise<() => Promise<void>> {
  await page.routeWebSocket(
    (url) => url.pathname === ROUND_TRIP_SOCKET,
    () => undefined
  );
  return async () => {
    await page.evaluate((path) => {
      const { promise, resolve, reject } = Promise.withResolvers<void>();
      const socket = new WebSocket(new URL(path, location.href).href.replace(/^http/, "ws"));
      socket.addEventListener("open", () => {
        resolve();
        socket.close();
      });
      socket.addEventListener("close", () =>
        reject(new Error(`${path} closed before it opened: no route took it`))
      );
      return promise;
    }, ROUND_TRIP_SOCKET);
  };
}
