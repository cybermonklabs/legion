import type { Route } from "@playwright/test";

import {
  type AccessLine,
  accessLinesSince,
  awaitAccessLines,
  serverLogOffset,
} from "./backlink-count-pages-helpers";

/** What the reset uses of the page; Playwright's `Page` holds each. */
export interface TurnResetPage {
  goto(url: string): Promise<unknown>;
  route(url: string, handler: (route: Route) => unknown): Promise<unknown>;
  unroute(url: string, handler: (route: Route) => unknown): Promise<unknown>;
}

export interface TurnReset {
  readonly page: TurnResetPage;
  readonly settled: () => Promise<void>;
  readonly from: number;
  readonly sockets: number;
}

const API_REQUESTS = "**/api/**";

/** Leaves the turn's page once nothing it sent is in flight, with each API request it sends from
 *  the reset's start aborted in the browser, and answers the server log's offset the next turn
 *  starts from. */
export async function resetTurn({ page, settled, from, sockets }: TurnReset): Promise<number> {
  const hold = (route: Route) => route.abort();
  await page.route(API_REQUESTS, hold);
  try {
    await settled();
    await page.goto("about:blank");
  } finally {
    await page.unroute(API_REQUESTS, hold);
  }
  await awaitAccessLines(
    from,
    Array.from({ length: sockets }, () => ({ method: "GET", path: "/ws/live" }))
  );
  return serverLogOffset();
}

/** The failed requests of the server's log since `offset`: each one whose client closed it before
 *  its answer (499) and each one the server failed (5xx). */
export function failedRequestsSince(offset: number): readonly AccessLine[] {
  return accessLinesSince(offset).filter((line) => line.status === 499 || line.status >= 500);
}
