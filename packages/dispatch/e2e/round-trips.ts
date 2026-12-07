import { expect, type Page } from "@playwright/test";

/**
 * The round trips a row makes after it has run the page's clock forward (`page.clock.runFor`),
 * so that what the page's timers sent in that span has reached this process before the row
 * reads that nothing was sent.
 *
 * `runFor` fires every page timer that falls due in its span and answers once the last of them
 * has run (playwright-core 1.64.1's injected clock, `_runTo`), but a request or a socket frame a
 * timer starts is reported to this process on its own, and can arrive after that answer: the
 * answer says the timers ran, not that the row has seen what they did. A round trip the page
 * makes after the jump, over the channel the act would take, is what says it: the page reports
 * what it sends over that channel in the order it sends it, so once the round trip has come back
 * an act sent before it has been seen. Each round trip below names its channel. None waits on a
 * number: each ends when the page has made its round trip, and `spendPageClock` once what the row
 * watches has settled after it.
 */

/** The read `requestRoundTrip` makes: the reader's own per-issue state, a route that writes
 *  nothing (`readWritesNothing`, `route_api_v1_me_state+get.go` in the Go server), the read a row
 *  of `phone-conversation.e2e.ts` makes after a jump of its own. No absence a calling row reads is
 *  of this path, and a watch of the requests still out counts it only until its answer has been
 *  read, which the round trip itself waits for. */
const ROUND_TRIP_READ = "/api/v1/me/state";

/** The path of the socket `routeSocketRoundTrips` routes: no route of Dispatch's, and not the
 *  live socket's (`isLiveSocketUrl`, `/ws/live`), so no other route of a row takes it. */
const ROUND_TRIP_SOCKET = "/ws/round-trip";

/**
 * Has the page fetch a read of Dispatch and read its whole answer, and waits for that. The page's
 * evaluation answers only once the read's answer has come back, and the browser reports each
 * request the page starts over the same connection as that answer, ahead of it, so once this
 * returns every request the page had started by then - one a timer of the jump started, or one
 * that the work such a timer queued started while the read was out - has reached the row's own
 * `page.on("request")` watch. Whether that request has been answered is the watch's to say.
 */
async function requestRoundTrip(page: Page): Promise<void> {
  await page.evaluate(async (path) => {
    // The whole answer is read, so the round trip's own request has ended for every watch that
    // counts requests still out.
    await (await fetch(path)).text();
  }, ROUND_TRIP_READ);
}

/**
 * Spends `ms` of the page's own clock at once (`page.clock.runFor`), which fires every page timer
 * due in them, makes the read round trip (`requestRoundTrip`), so every request those timers
 * started has reached the row's watch, and then polls `settled` until it answers `value`, failing
 * with `message`: a row reads an absence once an act that was coming has landed. The row installs
 * the page's clock (`page.clock.install()`) before the page's first load, so every timer the page
 * sets is the clock's.
 */
export async function spendPageClock<T>(
  page: Page,
  ms: number,
  settled: () => T | Promise<T>,
  value: T,
  message: string
): Promise<void> {
  await page.clock.runFor(ms);
  // The date goes back to the wall clock's, as `spendPageTime` (`e2e/agents.ts`) sets it: the
  // page replaces a live socket that carried no frame for 45 s by its own date
  // (`LIVE_SOCKET_SILENT_MS`), and the seeds and the fakes date what they write by the wall clock.
  await page.clock.setSystemTime(Date.now());
  await requestRoundTrip(page);
  await expect.poll(settled, { message }).toBe(value);
}

/**
 * Routes a socket path no route of Dispatch serves, and answers with the round trip over it: a
 * call that has the page open a socket there and waits until the page holds it open. A row routes
 * it before the page opens, as every route is, and makes the round trip after each jump of the
 * page's clock.
 *
 * Playwright's socket routing (`page.routeWebSocket`, playwright-core 1.64.1's `webSocketMock`)
 * hands this process a routed socket's opening, and every frame the page sends on any routed
 * socket, through one binding (`__pwWebSocketBinding`), in the order the page made them, and opens
 * the page's side of a socket only once the route's handler has run. So once the page holds this
 * socket open, every frame it sent on a routed socket before it opened this one - a subscribe
 * frame a timer of the jump sent among them - has reached the handler of the route that watches
 * that socket.
 */
export async function routeSocketRoundTrips(page: Page): Promise<() => Promise<void>> {
  // The handler says nothing on the socket and connects it to no server: the socket's opening
  // reaching it is the whole of the round trip.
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
      // A socket no route took goes on to Dispatch, which serves no such path, and closes
      // without opening. Once the socket has opened, its close settles nothing.
      socket.addEventListener("close", () =>
        reject(new Error(`${path} closed before it opened: no route took it`))
      );
      return promise;
    }, ROUND_TRIP_SOCKET);
  };
}
