import {
  type BrowserContext,
  expect,
  type Frame,
  type Locator,
  type Page,
  type Request,
  test,
} from "@playwright/test";

import type { QueryActivity } from "../web/src/api/query-activity";
import { chunkHolding, webDistOf } from "./harness-processes";

export interface Traffic {
  readonly gets: string[];
  issueReads(key: string): number;
  quietFor(ms: number): boolean;
  reset(): void;
}

export function isLiveSocket(url: URL): boolean {
  return url.pathname.startsWith("/ws/");
}

export function issueAskReads(key: string) {
  const path = `/issues/${encodeURIComponent(key)}/asks`;
  const ofDocument = (url: URL) => url.pathname === `/api/v1${path}`;
  const ofIssue = (url: URL) => url.pathname === `/api/v2${path}`;
  const everyState = (url: URL) => (url.searchParams.get("state") ?? "all") === "all";
  return {
    any: (url: URL) => ofDocument(url) || ofIssue(url),
    document: (id: string | null | undefined) => (url: URL) =>
      id != null &&
      ofDocument(url) &&
      everyState(url) &&
      url.searchParams.get("document") === id &&
      url.searchParams.get("include_issue_open") === "1",
    whole: (url: URL) => ofIssue(url) && everyState(url),
  };
}

export function loadsDocument(page: Page, request: Request): boolean {
  return request.isNavigationRequest() && request.frame() === page.mainFrame();
}

function withoutFragment(url: string): string {
  const at = url.indexOf("#");
  return at === -1 ? url : url.slice(0, at);
}

function frameOf(request: Request): Frame | null {
  try {
    return request.frame();
  } catch {
    return null;
  }
}

function watchInFlight(page: Page): {
  count(): number;
  quietFor(ms: number): boolean;
  restartQuiet(): void;
  started(): number;
} {
  const inFlight = new Map<Request, Frame | null>();
  const navigating = new Map<Frame, Request>();
  let lastSettledAt = Date.now();
  let started = 0;
  const settle = (request: Request) => {
    if (inFlight.delete(request)) lastSettledAt = Date.now();
  };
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
    restartQuiet: () => {
      lastSettledAt = Date.now();
    },
    started: () => started,
  };
}

export function watchTraffic(page: Page): Traffic {
  const gets: string[] = [];
  const issueReads = new Map<string, number>();
  const { quietFor, restartQuiet } = watchInFlight(page);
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
      restartQuiet();
    },
  };
}

export interface ApiRequest {
  readonly method: string;
  readonly path: string;
  readonly route: string;
}

export interface RouteCount {
  readonly count: number;
  readonly route: string;
}

export interface ApiRequests {
  byRoute(): readonly RouteCount[];
  inFlight(): number;
  quietFor(ms: number): boolean;
  readonly requests: readonly ApiRequest[];
  reset(): void;
  started(): number;
  total(): number;
}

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
      inFlight.restartQuiet();
    },
    started: inFlight.started,
    total: () => requests.length,
  };
}

const clocked = new WeakSet<BrowserContext>();

const LOAD_ON_CLOCK = "__dispatchLoadOnPageClock";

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

export const LOAD_QUIET_MS = 1_500;

export async function expectLoadSettled(traffic: Pick<ApiRequests, "quietFor">): Promise<void> {
  await quietWindow(traffic);
}

interface LoadActivity extends QueryActivity {
  inFlight: number;
}

const SETTLED: LoadActivity = { fetching: 0, inFlight: 0, mutating: 0, owed: 0, scheduled: 0 };

export function activityAfterFrames(page: Page): Promise<QueryActivity | null> {
  return page.evaluate(() => {
    const read = Promise.withResolvers<QueryActivity | null>();
    requestAnimationFrame(() =>
      requestAnimationFrame(() => read.resolve(window.__dispatchQueryActivity?.() ?? null))
    );
    return read.promise;
  });
}

export async function expectQueriesSettled(
  page: Page,
  traffic: ApiRequests,
  loaded: () => Promise<unknown>
): Promise<void> {
  await loaded();
  if ((await activityAfterFrames(page)) === null) {
    await quietWindow(traffic);
    return;
  }
  await untilSettled(page, traffic);
}

async function quietWindow(traffic: Pick<ApiRequests, "quietFor">): Promise<void> {
  await test.step(`wait for ${LOAD_QUIET_MS} ms with nothing in flight`, async () => {
    await expect
      .poll(() => traffic.quietFor(LOAD_QUIET_MS), {
        message: "the page never went quiet, so its load has no settled cost",
        intervals: [100],
        timeout: 30_000,
      })
      .toBe(true);
  });
}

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
        intervals: [0],
        timeout: 30_000,
      }
    )
    .toEqual(SETTLED);
}

export async function expectNothingLater(
  page: Page,
  traffic: ApiRequests,
  loaded: () => Promise<unknown>
): Promise<void> {
  await loaded();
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

const tableSource = "packages/dispatch/web/src/components/DataTable.tsx";

export function watchTableChunk(page: Page) {
  const chunk = chunkHolding(webDistOf("a"), tableSource);
  const requests: string[] = [];
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === chunk) requests.push(request.url());
  });
  return {
    chunk,
    requests,
    async clickList(list: Locator) {
      await list.evaluate((button) => {
        button.addEventListener("click", () => performance.mark("activate-list"), {
          capture: true,
          once: true,
        });
      });
      await list.click();
    },
    async expectAfterListClick() {
      expect(requests, `requests for ${chunk}, the script that holds ${tableSource}`).toHaveLength(
        1
      );
      const [request] = requests;
      if (request === undefined) throw new Error(`${chunk} was not requested`);
      const { click, start } = await page.evaluate(
        (url) => ({
          click: performance.getEntriesByName("activate-list", "mark")[0]?.startTime,
          start: performance.getEntriesByName(url, "resource")[0]?.startTime,
        }),
        request
      );
      if (click === undefined || start === undefined) {
        throw new Error(`Missing click or request timing: click=${click}, request=${start}`);
      }
      expect(start, "the table request started after List was clicked").toBeGreaterThanOrEqual(
        click
      );
    },
  };
}
