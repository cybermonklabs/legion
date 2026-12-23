import { randomUUID } from "node:crypto";

import {
  type BrowserContext,
  expect,
  type Frame,
  type Page,
  type Request,
  test,
} from "@playwright/test";

import type { QueryActivity } from "../web/src/api/query-activity";

export async function untilEarlierTrafficReported(page: Page): Promise<void> {
  const path = `/live-socket-fence/${randomUUID()}`;
  await Promise.all([
    page.waitForRequest((request) => new URL(request.url()).pathname === path),
    page.evaluate(async (url) => {
      await fetch(url, { cache: "no-store" });
    }, path),
  ]);
}

interface LiveEventReading {
  readonly type: string;
  readonly issue_key?: string;
  readonly project?: string;
  readonly login?: unknown;
  readonly changed?: unknown;
}

const APPLIED_LIVE_EVENT = "dispatch:e2e:applied-live-event ";

export async function watchAppliedLiveEvents(page: Page): Promise<void> {
  await page.addInitScript((marker) => {
    const NativeWebSocket = window.WebSocket;
    window.WebSocket = class extends NativeWebSocket {
      constructor(url: string | URL, protocols?: string | string[]) {
        super(url, protocols);
        if (new URL(this.url).pathname !== "/ws/live") return;
        this.addEventListener("message", ({ data }) => {
          if (typeof data !== "string") return;
          const frame = JSON.parse(data) as {
            type?: string;
            event?: LiveEventReading & { payload?: Record<string, unknown> };
          };
          if (frame.type !== "event" || frame.event === undefined) return;
          const { type, issue_key, project, payload } = frame.event;
          const reading = `${marker}${JSON.stringify({
            type,
            issue_key,
            project,
            login: payload?.login,
            changed: payload?.changed,
          })}`;
          // A new task runs after the app's WebSocket message handler has queued its refresh.
          const { port1, port2 } = new MessageChannel();
          port1.onmessage = () => {
            console.debug(reading);
            port1.close();
            port2.close();
          };
          port2.postMessage(null);
        });
      }
    };
  }, APPLIED_LIVE_EVENT);
}

export async function appliedLiveEvent(
  page: Page,
  matches: (event: LiveEventReading) => boolean
): Promise<void> {
  await page.waitForEvent("console", (message) => {
    const line = message.text();
    return (
      line.startsWith(APPLIED_LIVE_EVENT) &&
      matches(JSON.parse(line.slice(APPLIED_LIVE_EVENT.length)) as LiveEventReading)
    );
  });
}

/** What one page sends: its GETs under `/api/` since the last `reset`, every read of one issue's
 *  detail since the page opened, and whether any request is still in flight. The event feed rides
 *  the page's live socket (`/ws/live`). Playwright can report the socket's upgrade as a request
 *  that stays in flight for as long as the socket is open, so a request whose path starts with
 *  `/ws/` is left out of the requests in flight (`isLiveSocket`), and no count here holds it. */
export interface Traffic {
  /** Path and query of each GET under `/api/` since the last `reset`. */
  readonly gets: string[];
  /** How many times `GET /api/v1/issues/<key>` (the full issue, not its summary) was sent. */
  issueReads(key: string): number;
  /** Whether no request has been in flight for `ms`, as `watchInFlight` counts one. */
  quietFor(ms: number): boolean;
  reset(): void;
}

/** Whether a request is the page's live socket: its path starts with `/ws/`. The socket stays open
 *  for the page's whole life and is no read of the page, so no watcher of a page's requests holds
 *  it in flight. In a CI trace the upgrade of a load's `GET /ws/live` (status 101) was reported as
 *  a request that stayed open 29,998.5 ms, though every read had answered within 0.5 s. */
export function isLiveSocket(url: URL): boolean {
  return url.pathname.startsWith("/ws/");
}

/** Whether `request` loads a new document into the page's main frame. Such a load ends every
 *  request of the document it replaces, and Playwright reports no end for some of them: three
 *  reads Settings still had open stayed in flight after a load of an issue, so a watch started on
 *  Settings never went quiet. So `refetch-budget.e2e.ts`'s own watcher drops what is in flight
 *  when such a load starts; the two watchers here drop a request of the old document only once
 *  its frame commits the new one (`watchInFlight`). */
export function loadsDocument(page: Page, request: Request): boolean {
  return request.isNavigationRequest() && request.frame() === page.mainFrame();
}

/** A URL as a navigation commits it: the fragment is never sent, so a frame's URL is compared with
 *  its navigation request's without one. */
function withoutFragment(url: string): string {
  const at = url.indexOf("#");
  return at === -1 ? url : url.slice(0, at);
}

/** The frame that sent `request`, or null where Playwright has none: `request.frame()` throws for
 *  a navigation request whose frame does not exist yet, and for a service worker's request. A
 *  request under no frame stops counting only at its own `requestfinished` or `requestfailed`. */
function frameOf(request: Request): Frame | null {
  try {
    return request.frame();
  } catch {
    return null;
  }
}

/**
 * Whether nothing has been in flight on `page` for `ms`. A request counts from its `request`
 * event until its `requestfinished` or `requestfailed`, or until the frame that sent it commits a
 * new document. A small `PUT` or `DELETE` outlives the document that sent it: `send` in
 * `web/src/api/client.ts` lets a write with no body, or a JSON body under
 * `maxKeepaliveBodyBytes`, finish as the page goes (`keepalive`), and Chromium reports no end to
 * it once that document is gone, since its answer reaches no page. A request of the document a
 * `page.goto` tears down may never end either. So when a frame commits a new document
 * (a `framenavigated` at the URL of the navigation request
 * that frame sent last), what the old document sent and still waits on stops counting, and the
 * navigation's own request and what the new document sends count as before. A navigation inside
 * one document (`history.pushState`, a fragment) sends no navigation request, and a navigation
 * request that ends without a commit (it fails, or is answered 204 or 205) stops being its
 * frame's, so such a change of URL ends no count. The live socket's upgrade (`isLiveSocket`)
 * never counts at all: Playwright can report it as a request in flight for as long as the socket
 * is open.
 */
function watchInFlight(page: Page): {
  count(): number;
  quietFor(ms: number): boolean;
  started(): number;
} {
  /** Each request in flight, by the frame whose next commit of a new document ends its count.
   *  The navigation's own request is under none: it belongs to the document it loads, so that
   *  document's commit must not end it. */
  const inFlight = new Map<Request, Frame | null>();
  /** Each frame's newest navigation request, until the frame commits it or it ends without a
   *  commit. */
  const navigating = new Map<Frame, Request>();
  let lastSettledAt = Date.now();
  let started = 0;
  const settle = (request: Request) => {
    if (inFlight.delete(request)) lastSettledAt = Date.now();
  };
  /** Stops `request` being its frame's navigation, where it still is. */
  const noCommit = (request: Request) => {
    const frame = frameOf(request);
    if (frame !== null && navigating.get(frame) === request) navigating.delete(frame);
  };
  page.on("request", (request) => {
    if (isLiveSocket(new URL(request.url()))) return;
    started += 1;
    const navigation = request.isNavigationRequest();
    const frame = frameOf(request);
    if (navigation && frame !== null) navigating.set(frame, request);
    inFlight.set(request, navigation ? null : frame);
  });
  page.on("response", (response) => {
    const request = response.request();
    if (!request.isNavigationRequest()) return;
    // An answer of 204 or 205 leaves the frame on the document it had: no commit follows it.
    const status = response.status();
    if (status === 204 || status === 205) noCommit(request);
  });
  page.on("requestfinished", settle);
  page.on("requestfailed", (request) => {
    settle(request);
    if (request.isNavigationRequest()) noCommit(request);
  });
  page.on("framenavigated", (frame) => {
    const navigation = navigating.get(frame);
    if (
      navigation === undefined ||
      withoutFragment(navigation.url()) !== withoutFragment(frame.url())
    ) {
      return;
    }
    navigating.delete(frame);
    for (const [request, sentBy] of inFlight) {
      if (sentBy === frame) settle(request);
    }
  });
  return {
    count: () => inFlight.size,
    quietFor: (ms) => inFlight.size === 0 && Date.now() - lastSettledAt >= ms,
    started: () => started,
  };
}

export function watchTraffic(page: Page): Traffic {
  const gets: string[] = [];
  const issueReads = new Map<string, number>();
  const { quietFor } = watchInFlight(page);
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET" || !url.pathname.startsWith("/api/")) return;
    gets.push(`${url.pathname}${url.search}`);
    const issue = /^\/api\/v1\/issues\/([^/]+)$/.exec(url.pathname)?.[1];
    if (issue !== undefined) {
      const key = decodeURIComponent(issue);
      issueReads.set(key, (issueReads.get(key) ?? 0) + 1);
    }
  });
  return {
    gets,
    issueReads: (key) => issueReads.get(key) ?? 0,
    quietFor,
    reset: () => {
      gets.length = 0;
    },
  };
}

/** One request under `/api/`, as `watchApiRequests` counts it. */
export interface ApiRequest {
  readonly method: string;
  /** Path and query, as sent. */
  readonly path: string;
  /** The path with its ids replaced, which is what `byRoute` groups by. */
  readonly route: string;
}

/** How many requests one route took, for the per-route breakdown. */
export interface RouteCount {
  readonly count: number;
  readonly route: string;
}

/** Every request the page sends under `/api/`, whatever its method: the total and the count per
 *  route, which is what a request budget is read against. A caller measures one load by calling
 *  `reset()` at the navigation and reading the counts once the page is quiet (`quietFor`). */
export interface ApiRequests {
  /** The count per route, most sent first and then by route, so two runs print one order. */
  byRoute(): readonly RouteCount[];
  /** How many requests are in flight now - every request the page makes but the live socket's
   *  upgrade (`isLiveSocket`), not only the ones counted here, as `watchInFlight` counts one. */
  inFlight(): number;
  /** Whether nothing has been in flight for `ms` - every request the page makes but the live
   *  socket's upgrade (`isLiveSocket`), not only the ones counted here, as `watchInFlight` counts
   *  one. This is how the recorded baseline measures one load
   *  ("between navigation and network idle
   *  (nothing in flight for 1500 ms)"), and why a caller polls it rather than Playwright's own
   *  `networkidle`, which calls a page idle after 500 ms and so stops counting before a read
   *  that waits on another read's answer has been sent. */
  quietFor(ms: number): boolean;
  /** Every request since the last `reset`, in the order the page sent them. */
  readonly requests: readonly ApiRequest[];
  reset(): void;
  /** How many requests the page has started since it was watched - every request but the live
   *  socket's upgrade (`isLiveSocket`), a script chunk as much as a read, and never reset - so a
   *  caller can tell whether something it did started one. */
  started(): number;
  /** How many requests under `/api/` were sent since the last `reset`. */
  total(): number;
}

/**
 * The route one `/api/` path belongs to: the path with every id replaced by `:id`, and the query
 * dropped, so `GET /api/v1/issues/LAY-3/references?to=…` is the one route
 * `/api/v1/issues/:id/references` whatever its query. A segment is read as an id by its shape,
 * because the path alone says nothing about which collection addresses by id: a route's own words
 * are lowercase letters and hyphens (`references`, `architecture-sources`), the API version is
 * `v<digits>`, and anything else - an issue key (`LAY-3`), a numeric id, a UUID, a session id -
 * is an id, as is a hex token of seven characters or more, which is a commit (no route word is
 * hex throughout). A name made of lowercase words - a document slug, a repository owner - is
 * therefore its own route rather than an id, which is why this is read as a grouping and never as
 * a route table.
 */
export function apiRoute(pathname: string): string {
  return pathname
    .split("/")
    .map((segment) =>
      segment === "" ||
      /^v\d+$/.test(segment) ||
      (/^[a-z][a-z-]*$/.test(segment) && !/^[0-9a-f]{7,}$/.test(segment))
        ? segment
        : ":id"
    )
    .join("/");
}

export function watchApiRequests(page: Page): ApiRequests {
  const requests: ApiRequest[] = [];
  const inFlight = watchInFlight(page);
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (!url.pathname.startsWith("/api/")) return;
    requests.push({
      method: request.method(),
      path: `${url.pathname}${url.search}`,
      route: apiRoute(url.pathname),
    });
  });
  return {
    byRoute: () => {
      const counts = new Map<string, number>();
      for (const request of requests) {
        counts.set(request.route, (counts.get(request.route) ?? 0) + 1);
      }
      return [...counts]
        .map(([route, count]) => ({ count, route }))
        .sort((a, b) => b.count - a.count || a.route.localeCompare(b.route));
    },
    inFlight: inFlight.count,
    quietFor: inFlight.quietFor,
    requests,
    reset: () => {
      requests.length = 0;
    },
    started: inFlight.started,
    total: () => requests.length,
  };
}

/** The context whose clock `watchLoad` installed, so a second page of it installs no second one. */
const clocked = new WeakSet<BrowserContext>();

/** The window property `watchLoad`'s init script sets in each document that loads after the
 *  page clock was installed, which is how `expectNothingLater` knows that every timer of the
 *  document it reads is the clock's to run. */
const LOAD_ON_CLOCK = "__dispatchLoadOnPageClock";

/**
 * `watchApiRequests` for a load a row counts, or reads for what it did not send: it first installs
 * the page clock in `page`'s context (`page.clock.install()`), once for the context, so that every
 * timer a document loaded from now on sets is the clock's, and `expectNothingLater` can run them
 * forward instead of waiting them out. Call it before the load: a timer set by a document that
 * loaded before the clock is the browser's own. The clock still runs with the wall clock until a
 * row moves it. A row that moves the page clock itself calls this in place of its own
 * `page.clock.install()`, since a context installs one clock.
 */
export async function watchLoad(page: Page): Promise<ApiRequests> {
  const context = page.context();
  if (!clocked.has(context)) {
    clocked.add(context);
    await context.clock.install();
    await context.addInitScript((property) => {
      Reflect.set(window, property, true);
    }, LOAD_ON_CLOCK);
  }
  return watchApiRequests(page);
}

/** How long nothing may be in flight before a load is counted finished where the page reads out
 *  no query activity: `expectQueriesSettled` on a build made without `DISPATCH_TEST_HOOKS=1` (any
 *  build but the test build, package.json's `build:web:test`), and the rows that read a page's
 *  quiet themselves (`doc-links.e2e.ts`). It is the recorded baseline's own window ("between
 *  navigation and network idle (nothing in flight for 1500 ms)"). */
export const LOAD_QUIET_MS = 1_500;

/** What a load still has to do, as `expectQueriesSettled` reads it: the page's own activity
 *  (`web/src/api/query-activity.ts`) and the requests `traffic` holds in flight. */
interface LoadActivity extends QueryActivity {
  inFlight: number;
}

/** A load with nothing left to do. */
const SETTLED: LoadActivity = { fetching: 0, inFlight: 0, mutating: 0, owed: 0, scheduled: 0 };

/** The page's query activity, read after two animation frames, so the work its last answers set
 *  off has had a frame to start; null where the build reads none out. */
function activityAfterFrames(page: Page): Promise<QueryActivity | null> {
  return page.evaluate(() => {
    const read = Promise.withResolvers<QueryActivity | null>();
    requestAnimationFrame(() =>
      requestAnimationFrame(() => read.resolve(window.__dispatchQueryActivity?.() ?? null))
    );
    return read.promise;
  });
}

/**
 * Fails unless the load's started work is done: the moment a row may act on what the load drew. A
 * row that counts what a load sent, or checks that it sent nothing, calls `expectNothingLater`,
 * which also runs the page's timers forward. This first awaits `loaded`, the caller's web-first
 * assertion of the content it waits for: an answer can start a read on a timer, or the notify
 * scheduler (`web/src/api/notify-scheduler.ts`) can tell an observer its answer in a later task,
 * so zero activity read before that content is drawn can come before the last read starts. Then
 * it reads, each time after two animation frames, until the page has no read or write of
 * TanStack Query in flight, no refresh it already owes, no notification queued and not yet told,
 * and `traffic` holds no request in flight. A refresh the app owes is an event batch its live
 * feed holds (`web/src/api/event-feed.ts`) or a read its refresh scheduler holds back
 * (`web/src/api/query-refresh.ts`); the helper reads both from the state the test build exposes,
 * never from a timer or a duration, and there is no fixed window. So it settles the reads that
 * have started and the refreshes the app already owes when it reads, and nothing a later event,
 * a later render or a page timer will start: a caller waits for such a read on its own fact, the
 * content that read draws, or, for a refresh that draws nothing new, the event itself, whose
 * refresh the app owes from then on; `expectNothingLater` runs the timers.
 *
 * The test build (package.json's `build:web:test`, whose note says which builds set its switch)
 * reads its activity out (`__dispatchQueryActivity`, `main.tsx`); a build made without
 * `DISPATCH_TEST_HOOKS=1` does not, and there it waits, after `loaded`, until nothing has been in
 * flight for `LOAD_QUIET_MS`. Playwright's own `networkidle` is no stand-in for either: measured
 * on this pod, the same unchanged page counted 39, 35 and 38 requests at it, since its 500 ms of
 * quiet is less than a read waiting on another read's answer takes under load.
 */
export async function expectQueriesSettled(
  page: Page,
  traffic: ApiRequests,
  loaded: () => Promise<unknown>
): Promise<void> {
  await loaded();
  // Null means the build exposes no activity reader, which no later instant changes.
  if ((await activityAfterFrames(page)) === null) {
    await quietWindow(traffic);
    return;
  }
  await untilSettled(page, traffic);
}

/** The wait on a build made without `DISPATCH_TEST_HOOKS=1`, which reads out no page activity:
 *  nothing in flight for `LOAD_QUIET_MS`, under a step that says so. */
async function quietWindow(traffic: ApiRequests): Promise<void> {
  await test.step(`no query activity on this build: wait for ${LOAD_QUIET_MS} ms with nothing in flight`, async () => {
    await expect
      .poll(() => traffic.quietFor(LOAD_QUIET_MS), {
        message: "the page never went quiet, so its load has no settled cost",
        // The predicate reads only local state, so the default backoff would only add time.
        intervals: [100],
        timeout: 30_000,
      })
      .toBe(true);
  });
}

/** Reads the page's activity, after two animation frames each time, until it and `traffic` show
 *  nothing left to do. */
async function untilSettled(page: Page, traffic: ApiRequests): Promise<void> {
  await expect
    .poll(
      async (): Promise<LoadActivity | null> => {
        const activity = await activityAfterFrames(page);
        return activity === null ? null : { ...activity, inFlight: traffic.inFlight() };
      },
      {
        message:
          "the page's reads, writes, owed refreshes, queued notifications or requests in flight never all ended, so its load has no settled cost",
        // Each reading waits two frames in the page, so no backoff is added between readings.
        intervals: [0],
        timeout: 30_000,
      }
    )
    .toEqual(SETTLED);
}

/**
 * `expectQueriesSettled`, and then what the page's own timers start: for a row that counts what a
 * load sent, or checks that it sent nothing, at the moment it reads. `expectQueriesSettled` reads
 * no timer, so a read, a write or a script chunk that a timer of the page starts after the load's
 * last answer would start after it returned: a thread's read mark 1 s after it is shown
 * (`useDwell`), the issue's, a catch-up read, a fetch the page makes once it is idle. The window
 * of 1.5 s of quiet this helper replaced counted each such request that came inside it.
 *
 * So once the load has settled, this runs the page clock forward `LOAD_QUIET_MS` at once, which
 * fires every page timer due inside it, waits for the page's activity to settle again, and runs
 * the clock again for as long as a run started a request. It spends no wall-clock time on the
 * timers, and returns once a run of `LOAD_QUIET_MS` of page time started nothing: the window the
 * quiet window gave a load's timers, in the page's own time. It requires the page clock that
 * `watchLoad` installs before the load, and fails without it, since a timer the browser owns
 * cannot be run forward. A timer due more than `LOAD_QUIET_MS` after the last run started still
 * fires after this returns, as it did after the quiet window (the steps catch-up's read at 2 s),
 * and each run moves the page's later timers earlier in real time, so a poll can land in a count
 * sooner than it did. On a build made without `DISPATCH_TEST_HOOKS=1`, which reads out no
 * activity, the quiet window covers the same timers in real time, and the clock is not run.
 */
export async function expectNothingLater(
  page: Page,
  traffic: ApiRequests,
  loaded: () => Promise<unknown>
): Promise<void> {
  await loaded();
  // Null means the build exposes no activity reader, which no later instant changes.
  if ((await activityAfterFrames(page)) === null) {
    await quietWindow(traffic);
    return;
  }
  await untilSettled(page, traffic);
  expect(
    await page.evaluate((property) => Reflect.get(window, property) === true, LOAD_ON_CLOCK),
    "the page loaded before its clock was installed, so its timers cannot be run forward: watch the load with watchLoad"
  ).toBe(true);
  await test.step(`run the page's clock ${LOAD_QUIET_MS} ms at a time until a run starts no request`, async () => {
    const deadline = Date.now() + 30_000;
    for (;;) {
      const before = traffic.started();
      await page.clock.runFor(LOAD_QUIET_MS);
      await untilSettled(page, traffic);
      if (traffic.started() === before) return;
      if (Date.now() > deadline) {
        throw new Error(
          "the page's timers kept starting requests for 30 s, so its load has no settled cost"
        );
      }
    }
  });
}
