import { expect, type Locator, type Page, type Request } from "@playwright/test";

import { apiPath } from "./api-path";
import { type ReviewedName, reviewContributions } from "./review.generated";
import { type ReviewedRoute, type ReviewRoute, wideLayout } from "./review-kit";

// Each route's review is a `*.review.ts` file in the directory of the feature whose module the route
// loads (ROUTES of web/src/route-data.ts); `bun run contributions` renders them into
// review.generated.ts, in the order of their route, then by name.
export const reviewRoutes: readonly ReviewRoute[] = reviewContributions;

// A ReviewedName, so that renaming that review, or excluding it, fails the typecheck on this line.
const issueFileVideoName: ReviewedName = "issue-file-video";
const issueFileVideo = reviewRoutes.find((route) => route.name === issueFileVideoName);
if (issueFileVideo?.kind !== "reviewed")
  throw new Error(`the review ${issueFileVideoName} is not a reviewed entry`);

export const issueFileVideoRoute: ReviewedRoute = issueFileVideo;

export const reviewedRoutes: readonly ReviewedRoute[] = reviewRoutes.filter(
  (route): route is ReviewedRoute => route.kind === "reviewed"
);

export const scannedRoutes: readonly ReviewedRoute[] = reviewedRoutes.filter((route) =>
  route.layers.includes("scan")
);

export const shotRoutes: readonly ReviewedRoute[] = reviewedRoutes.filter((route) =>
  route.layers.includes("shoot")
);

export const phoneShotRoutes: readonly ReviewedRoute[] = reviewedRoutes.filter((route) =>
  route.layers.includes("shoot-phone")
);

export function routeGroup(route: ReviewedRoute): string {
  return route.pattern.split("/")[1] ?? route.pattern;
}

export function routeRows(perRow: number): ReviewedRoute[][] {
  const groups = new Map<string, ReviewedRoute[]>();
  for (const route of reviewedRoutes) {
    const group = routeGroup(route);
    groups.set(group, [...(groups.get(group) ?? []), route]);
  }
  const rows: ReviewedRoute[][] = [];
  for (const group of groups.values()) {
    for (let start = 0; start < group.length; start += perRow) {
      const part = group.slice(start, start + perRow);
      const last = rows.at(-1);
      if (last !== undefined && last.length + part.length <= perRow) last.push(...part);
      else rows.push(part);
    }
  }
  return rows;
}

const settleBound = { timeout: 0 } as const;

export async function waitForRouteSettled(
  page: Page,
  route: Pick<ReviewedRoute, "name" | "ready">,
  requests: PageRequests
): Promise<void> {
  await waitForRouteDrawn(page, route);
  switch (requests.answers) {
    case "routes":
      await waitForInboxCountUnmarked(page, route, requests.inFlight);
      return;
    case "server":
      await expect(
        page.locator('[data-testid="artifact-header"].ring-2'),
        `${route.name} kept an artifact header's landing ring`
      ).toHaveCount(0, settleBound);
      await waitForInboxCountQuiet(page, route, requests.inFlight);
      return;
    case "server, read only":
      await expect(
        page.locator('[data-testid="artifact-header"].ring-2'),
        `${route.name} kept an artifact header's landing ring`
      ).toHaveCount(0, settleBound);
      await waitForInboxCountUnmarked(page, route, requests.inFlight);
      return;
    default:
      throw new Error(
        `no Inbox wait for the requests of ${JSON.stringify(requests satisfies never)}`
      );
  }
}

export async function waitForRouteDrawn(
  page: Page,
  route: Pick<ReviewedRoute, "name" | "ready">
): Promise<void> {
  for (const locator of route.ready(page)) {
    await expect(locator, `${route.name} did not draw its ready fact`).toBeVisible(settleBound);
  }
  await expect(
    page.locator("[data-markdown-pending]"),
    `${route.name} kept a body that waits for its formatting`
  ).toHaveCount(0, settleBound);
}

const INBOX_COUNT_QUIET_MS = 500;

const INBOX_COUNT_PENDING = "[data-inbox-count-pending]";

function feedsInboxCount(url: string): boolean {
  const { pathname } = new URL(url);
  const path = apiPath(pathname) ?? "";
  return path === "credential-requests" || path.startsWith("me/") || pathname === "/auth/whoami";
}

type InFlightRequests = () => Promise<readonly string[]>;

interface ServerAnsweredRequests {
  readonly answers: "server";
  readonly inFlight: InFlightRequests;
}

export interface RouteAnsweredRequests {
  readonly answers: "routes";
  readonly inFlight: InFlightRequests;
}

interface ReadOnlyRowRequests {
  readonly answers: "server, read only";
  readonly inFlight: InFlightRequests;
}

type PageRequests = ReadOnlyRowRequests | RouteAnsweredRequests | ServerAnsweredRequests;

export function listedRequests(page: Page): ServerAnsweredRequests {
  return {
    answers: "server",
    inFlight: async () => {
      const waiting: string[] = [];
      for (const request of await requestsOfThisDocument(page)) {
        if (feedsInboxCount(request.url()) && stillAnswering(request)) waiting.push(request.url());
      }
      return waiting;
    },
  };
}

export function readOnlyRowRequests(page: Page): ReadOnlyRowRequests {
  return { answers: "server, read only", inFlight: listedRequests(page).inFlight };
}

export async function trackDocumentRequests(page: Page): Promise<RouteAnsweredRequests> {
  const cdp = await page.context().newCDPSession(page);
  const inFlight = new Map<string, { readonly document: string; readonly url: string }>();
  let shown = "";
  cdp.on("Network.requestWillBeSent", (event) => {
    inFlight.set(event.requestId, { document: event.loaderId, url: event.request.url });
  });
  cdp.on("Network.loadingFinished", (event) => inFlight.delete(event.requestId));
  cdp.on("Network.loadingFailed", (event) => inFlight.delete(event.requestId));
  cdp.on("Page.frameNavigated", (event) => {
    if (event.frame.parentId === undefined) shown = event.frame.loaderId;
  });
  await cdp.send("Network.enable");
  await cdp.send("Page.enable");
  shown = (await cdp.send("Page.getFrameTree")).frameTree.frame.loaderId;
  return {
    answers: "routes",
    inFlight: async () =>
      [...inFlight.values()].filter((sent) => sent.document === shown).map((sent) => sent.url),
  };
}

export function railInboxLink(page: Page): Locator {
  return page.getByRole("navigation", { name: "Navigation" }).getByRole("link", { name: /^Inbox/ });
}

export function topBarInboxBadge(page: Page): Locator {
  return page
    .locator("header")
    .first()
    .getByText(/^Inbox( \d+)?$/);
}

async function waitForInboxCountQuiet(
  page: Page,
  route: Pick<ReviewedRoute, "name">,
  inFlight: InFlightRequests
): Promise<void> {
  const count = wideLayout(page) ? railInboxLink(page) : topBarInboxBadge(page);
  let held: string | undefined;
  let heldSince = Date.now();
  await expect
    .poll(
      async () => {
        const waiting = (await inFlight()).some(feedsInboxCount);
        const reading = (await count.allTextContents()).join(" | ");
        if (waiting || reading !== held) {
          held = reading;
          heldSince = Date.now();
        }
        return Date.now() - heldSince;
      },
      {
        ...settleBound,
        intervals: [100],
        message: `${route.name}: the Inbox number did not hold one value for ${INBOX_COUNT_QUIET_MS}ms with none of its requests in flight`,
      }
    )
    .toBeGreaterThanOrEqual(INBOX_COUNT_QUIET_MS);
}

async function waitForInboxCountUnmarked(
  page: Page,
  route: Pick<ReviewedRoute, "name">,
  inFlight: InFlightRequests
): Promise<void> {
  const marked = page.locator(INBOX_COUNT_PENDING);
  let finalBefore = false;
  await expect
    .poll(
      async () => {
        const waiting = (await inFlight()).filter(feedsInboxCount);
        if (waiting.length > 0) {
          finalBefore = false;
          return `in flight: ${waiting.join(", ")}`;
        }
        const count = await marked.count();
        if (count > 0) {
          finalBefore = false;
          return `${count} element(s) marked ${INBOX_COUNT_PENDING}`;
        }
        if (!finalBefore) {
          finalBefore = true;
          return "final once";
        }
        return "final";
      },
      {
        ...settleBound,
        intervals: [20, 50, 100],
        message: `${route.name}: the Inbox number stayed marked ${INBOX_COUNT_PENDING}, or a request that feeds it stayed in flight`,
      }
    )
    .toBe("final");
}

async function requestsOfThisDocument(page: Page): Promise<readonly Request[]> {
  const requests = await page.requests();
  const mainFrame = page.mainFrame();
  let first = 0;
  for (const [index, request] of requests.entries()) {
    if (request.isNavigationRequest() && request.frame() === mainFrame) first = index + 1;
  }
  return requests.slice(first);
}

const endedOnServer = new WeakMap<Request, boolean>();

function stillAnswering(request: Request): boolean {
  if (request.existingResponse() !== null || request.failure() !== null) return false;
  const ended = endedOnServer.get(request);
  if (ended === true) return false;
  if (ended === undefined) {
    endedOnServer.set(request, false);
    const end = () => {
      endedOnServer.set(request, true);
    };
    void request.response().then(end, end);
  }
  return true;
}
