// The reset between two turns of an awaited act whose next run loads its page afresh
// (`e2e/backlink-count-awaited.e2e.ts`): the turn's page goes, and the server has logged what it
// sent before the other side's turn starts. A request whose page goes before its answer is logged
// as failed (status 499, `accesslog.StatusClientClosed`), so the page goes only once nothing it
// sent is in flight, and nothing it would send after that reaches the server.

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
  /** Resolves once nothing the page sent is in flight. */
  readonly settled: () => Promise<void>;
  /** The server log's offset at the turn's start (`serverLogOffset`). */
  readonly from: number;
  /** How many live sockets the page opened since the turn's start. */
  readonly sockets: number;
}

/** The page's requests to the server's API, which the reset holds from its start. */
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
  // Playwright drops a socket's close event when its document goes; the server logs the
  // upgrade's completion only once its handler and socket have closed.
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
