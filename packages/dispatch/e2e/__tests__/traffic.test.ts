import { expect, test } from "bun:test";
import type { Frame, Page, Request, Response } from "@playwright/test";

import { isLiveSocket, loadsDocument, watchApiRequests, watchTraffic } from "../traffic";

// Like e2e/__tests__/sends.test.ts, this file drives a helper of the suite through a stand-in for
// the part of a page the helper touches, so it starts no browser. Every row that drives a watcher
// reads `quietFor(0)`, which asks only whether a request is still in flight, so no row waits on
// the clock. Each such row reads every watcher before it asserts, so a failure names each watcher
// that failed it.

/** The frame a stand-in page loads its documents into, which the watchers compare a request's
 *  frame with. As a page's frame does, it answers `url()` with the URL it last committed: a row
 *  sets `committed` before it fires `framenavigated` of this frame. */
const MAIN_FRAME = {
  committed: "about:blank",
  url(): string {
    return this.committed;
  },
};

/** A page whose request and frame events the row fires itself: the only part of a page the
 *  watchers touch. */
function eventPage(): {
  page: Page;
  emit(event: string, target: Frame | Request | Response): void;
} {
  const handlers = new Map<string, ((target: Frame | Request | Response) => void)[]>();
  const page = {
    mainFrame: () => MAIN_FRAME,
    on: (event: string, handler: (target: Frame | Request | Response) => void) => {
      handlers.set(event, [...(handlers.get(event) ?? []), handler]);
    },
  } as unknown as Page;
  return {
    emit: (event, target) => {
      for (const handler of handlers.get(event) ?? []) handler(target);
    },
    page,
  };
}

/** A request as the watchers read it: its URL, its method, and whether it loads a new document
 *  into the page's main frame (`load`). */
function request(url: string, load = false): Request {
  return {
    frame: () => MAIN_FRAME,
    isNavigationRequest: () => load,
    method: () => "GET",
    url: () => url,
  } as unknown as Request;
}

/** Both watchers by name, as far as this file reads them: whether the page has gone quiet. */
const watchers: readonly (readonly [string, (page: Page) => { quietFor(ms: number): boolean }])[] =
  [
    ["watchTraffic", watchTraffic],
    ["watchApiRequests", watchApiRequests],
  ];

/** The two events that end a request in flight: its answer, and its failure. */
const ends = ["requestfinished", "requestfailed"];

// Playwright can report the live socket's upgrade as a request that stays in flight for as long
// as the socket is open: in a CI trace a load's `GET /ws/live` (status 101) was open 29,998.5 ms
// though every read had answered within 0.5 s, so a watcher that held it in flight never let the
// page go quiet.
test("a live socket's upgrade that never finishes does not keep the page from going quiet", () => {
  const quiet = watchers.map(([watcher, watch]) => {
    const { emit, page } = eventPage();
    const traffic = watch(page);
    emit("request", request("http://127.0.0.1/ws/live"));
    const read = request("http://127.0.0.1/api/v1/issues/LAY-3");
    emit("request", read);
    emit("requestfinished", read);
    return { quiet: traffic.quietFor(0), watcher };
  });
  expect(quiet).toEqual(watchers.map(([watcher]) => ({ quiet: true, watcher })));
});

// The other direction, which also proves the stand-in's events reach each watcher: a read under
// `/api/` with no answer yet keeps the page from going quiet, and its end, answered or failed,
// lets it go quiet.
test("a read still in flight keeps the page from going quiet", () => {
  const quiet = watchers.flatMap(([watcher, watch]) =>
    ends.map((end) => {
      const { emit, page } = eventPage();
      const traffic = watch(page);
      const read = request("http://127.0.0.1/api/v1/issues/LAY-3");
      emit("request", read);
      const inFlight = traffic.quietFor(0);
      emit(end, read);
      return { end, inFlight, ended: traffic.quietFor(0), watcher };
    })
  );
  expect(quiet).toEqual(
    watchers.flatMap(([watcher]) =>
      ends.map((end) => ({ end, ended: true, inFlight: false, watcher }))
    )
  );
});

// A full load of another page ends every request of the page it leaves, and Playwright reports
// no end for some of them: in a run of the browser suite a watch started on Settings still held
// three of its reads in flight after a load of an issue, so that issue page never went quiet. A
// watcher drops such a read when the main frame commits the new document (`framenavigated` at the
// URL of the navigation's request), and counts the navigation's own request until it finishes.
test("a request that a navigation leaves with no answer does not keep the page from going quiet", () => {
  const quiet = watchers.map(([watcher, watch]) => {
    const { emit, page } = eventPage();
    const traffic = watch(page);
    emit("request", request("http://127.0.0.1/api/v1/signins"));
    const load = request("http://127.0.0.1/issues/LAY-3", true);
    emit("request", load);
    const loading = traffic.quietFor(0);
    MAIN_FRAME.committed = load.url();
    emit("framenavigated", MAIN_FRAME as unknown as Frame);
    emit("requestfinished", load);
    return { loaded: traffic.quietFor(0), loading, watcher };
  });
  expect(quiet).toEqual(watchers.map(([watcher]) => ({ loaded: true, loading: false, watcher })));
});

// `e2e/refetch-budget.e2e.ts` keeps a watcher of its own, which this file does not drive, and
// leaves the socket out through this same predicate, so the predicate is held here directly: a
// path under `/ws/` is the socket, and a path that holds `ws` anywhere else is a read like any
// other.
test("a path under /ws/ is the live socket, and no other path is", () => {
  const paths = ["/ws/live", "/api/v1/ws/x", "/wsx"];
  expect(
    paths.map((path) => ({ path, socket: isLiveSocket(new URL(path, "http://127.0.0.1")) }))
  ).toEqual([
    { path: "/ws/live", socket: true },
    { path: "/api/v1/ws/x", socket: false },
    { path: "/wsx", socket: false },
  ]);
});

// `e2e/refetch-budget.e2e.ts`'s own watcher drops what is in flight by `loadsDocument` too, so
// that predicate is held here directly: a navigation of the page's main frame loads a new
// document into it, and a navigation of a frame inside the page, or a read, does not.
test("only a navigation of the page's main frame loads a new document into it", () => {
  const { page } = eventPage();
  const load = request("http://127.0.0.1/issues/LAY-3", true);
  const framed = { ...load, frame: () => ({}) } as unknown as Request;
  const read = request("http://127.0.0.1/api/v1/issues/LAY-3");
  expect([load, framed, read].map((one) => loadsDocument(page, one))).toEqual([true, false, false]);
});

test("a reload drops an unanswered credential poll but retains the new document's reads", () => {
  const outcomes = watchers.map(([watcher, watch]) => {
    const { emit, page } = eventPage();
    const traffic = watch(page);
    const document = "http://127.0.0.1/issues/LAY-3";
    MAIN_FRAME.committed = document;
    const poll = request("http://127.0.0.1/api/v1/credential-requests?approver=me");
    emit("request", poll);
    emit("response", { request: () => poll, status: () => 200 } as Response);
    const waitingForBody = !traffic.quietFor(0);
    const reload = request(document, true);
    emit("request", reload);
    emit("framenavigated", MAIN_FRAME as unknown as Frame);
    emit("requestfinished", reload);
    const reloaded = traffic.quietFor(0);
    const fresh = request("http://127.0.0.1/api/v1/issues/LAY-3/summary");
    emit("request", fresh);
    const waitingForNewRead = !traffic.quietFor(0);
    emit("requestfinished", fresh);
    return { reloaded, settled: traffic.quietFor(0), waitingForBody, waitingForNewRead, watcher };
  });
  expect(outcomes).toEqual(
    watchers.map(([watcher]) => ({
      reloaded: true,
      settled: true,
      waitingForBody: true,
      waitingForNewRead: true,
      watcher,
    }))
  );
});
