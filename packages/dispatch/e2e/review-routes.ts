import {
  expect,
  type Locator,
  type Page,
  type Request,
  type TestInfo,
  test,
} from "@playwright/test";

import type { WalkRoutePath } from "./two-builds-routes";

export interface ReviewSeed {
  readonly issue: string;
  readonly project: string;
  readonly machine: string;
  readonly person: string;
  readonly broadcast: string;
  readonly projectDocumentSlug: string;
  readonly issueArtifactSlug: string;
  readonly priority: string;
  readonly readMarks: SeededReadMarks;
}

export interface SeededReadMarks {
  readonly agents: Readonly<Record<string, readonly string[]>>;
  readonly documents: Readonly<Record<string, number>>;
}

export interface VisualSeed extends ReviewSeed {
  readonly seededAt: string;
}

export type ReviewLayer = "scan" | "shoot" | "shoot-phone";

export type ReviewRoute =
  | {
      readonly kind: "reviewed";
      readonly name: string;
      readonly pattern: WalkRoutePath;
      readonly path: (seed: ReviewSeed) => string;
      readonly ready: (page: Page) => readonly Locator[];
      readonly layers: readonly ReviewLayer[];
      readonly phoneCapture?: "scroll";
    }
  | {
      readonly kind: "excluded";
      readonly name: string;
      readonly pattern: WalkRoutePath;
      readonly reason: string;
    };

const bothLayers: readonly ReviewLayer[] = ["scan", "shoot"];

export const WIDE_LAYOUT_MIN_PX = 1280;

function wideLayout(page: Page): boolean {
  return (page.viewportSize()?.width ?? 0) >= WIDE_LAYOUT_MIN_PX;
}

export function inboxApprovalDrawn(page: Page): Locator {
  return page
    .getByTestId("inbox-pane")
    .filter({ has: page.getByTestId("pane-approval-question") })
    .getByRole("article", { exact: true, name: "Document" })
    .filter({ hasText: /\S/ });
}

function documentDrawn(page: Page): readonly Locator[] {
  return [
    page.getByRole("status", { name: "connected" }),
    page.getByRole("textbox", { name: "Document editor" }),
    page
      .getByRole("article", { exact: true, name: "Document" })
      .and(page.locator('[data-document-drawn="true"]')),
  ];
}

export const reviewRoutes: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: [...bothLayers, "shoot-phone"],
    name: "inbox",
    path: () => "/",
    pattern: "/",
    ready: (page) => {
      const heading = page.getByRole("heading", { level: 1, name: /^Inbox( \d+)?$/ });
      const wideEnoughForPane = wideLayout(page);
      return wideEnoughForPane
        ? [
            heading,
            page.getByRole("button", { name: "Skip to the answer" }).or(inboxApprovalDrawn(page)),
          ]
        : [
            heading
              .or(page.getByRole("button", { exact: true, name: "Back to the Inbox list" }))
              .first(),
          ];
    },
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "done",
    path: () => "/?show=done",
    pattern: "/",
    ready: (page) => [
      page
        .locator('[data-done-control][aria-pressed="true"]')
        .or(page.locator("[data-inbox-phone-bar] h1").filter({ hasText: /^Done$/ }))
        .or(page.getByRole("button", { exact: true, name: "Back to the Inbox list" }))
        .filter({ visible: true })
        .first(),
      page
        .locator("[data-inbox-row] [data-done-act-line]")
        .or(page.locator('[data-inbox-pane-body="answered"]'))
        .filter({ visible: true })
        .first(),
    ],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "agents",
    path: () => "/agents",
    pattern: "/agents",
    ready: (page) => [page.getByRole("region", { exact: true, name: "Agents" })],
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "agent-workspace",
    path: () => "/agents/workspace",
    pattern: "/agents/workspace",
    ready: (page) => [page.getByText("Open an agent from Agents or the sidebar.")],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "broadcasts",
    path: () => "/agents/broadcasts",
    pattern: "/agents/broadcasts",
    ready: (page) => [page.getByRole("region", { name: "Broadcasts" })],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "broadcast",
    path: (seed) => `/agents/broadcasts/${seed.broadcast}`,
    pattern: "/agents/broadcasts/:id",
    ready: (page) => [page.getByRole("region", { name: "Broadcast" })],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-dashboard",
    path: (seed) => `/issues/${seed.issue}/dashboard`,
    pattern: "/issues/:key/*",
    ready: (page) => {
      const panel = page.locator("#issue-dashboard-panel");
      return [
        panel.getByTestId("dashboard-waiting-count"),
        panel.getByRole("region", { exact: true, name: "Progress" }),
        panel.locator('[role="meter"][aria-label="Checks passed"]:not([aria-valuemax="0"])'),
      ];
    },
  },
  {
    kind: "reviewed",
    layers: [...bothLayers, "shoot-phone"],
    name: "issue-spec",
    path: (seed) => `/issues/${seed.issue}/spec`,
    pattern: "/issues/:key/*",
    ready: (page) => {
      const wideEnoughForMargin = wideLayout(page);
      return wideEnoughForMargin
        ? [
            ...documentDrawn(page),
            page
              .locator("[data-margin-item] [data-decision-statements]")
              .getByText("One command, a seeded corpus, a signed-in browser."),
          ]
        : documentDrawn(page);
    },
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "issue-conversation",
    path: (seed) => `/issues/${seed.issue}/conversation`,
    pattern: "/issues/:key/*",
    ready: (page) => [page.getByRole("list", { name: "Conversation turns" })],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-children",
    path: (seed) => `/issues/${seed.issue}/children`,
    pattern: "/issues/:key/*",
    ready: (page) => [page.locator("#issue-children-panel > ul > li").first()],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-artifacts",
    path: (seed) => `/issues/${seed.issue}/artifacts`,
    pattern: "/issues/:key/*",
    ready: (page) => [page.getByTestId("artifact-spec")],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-activity",
    path: (seed) => `/issues/${seed.issue}/activity`,
    pattern: "/issues/:key/*",
    ready: (page) => [page.getByRole("list", { name: "Issue activity" })],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-plan",
    path: (seed) => `/issues/${seed.issue}/plan`,
    pattern: "/issues/:key/*",
    ready: (page) => [
      page.getByTestId("plan-task-needs").getByRole("link", { name: "Write the route table." }),
      page.getByTestId("plan-tab").locator("a.dispatch-reference svg[data-status-glyph]"),
    ],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-verification",
    path: (seed) => `/issues/${seed.issue}/verification`,
    pattern: "/issues/:key/*",
    ready: (page) => [
      page.getByTestId("verification-tab").locator("a.dispatch-reference svg[data-status-glyph]"),
    ],
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "issue-decisions",
    path: (seed) => `/issues/${seed.issue}/decisions`,
    pattern: "/issues/:key/*",
    ready: (page) => [
      page.getByRole("region", { name: "Waiting for your review" }),
      page
        .locator("[data-decision-statements]")
        .getByRole("link", { name: "One command, a seeded corpus, a signed-in browser." }),
    ],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "issue-artifact",
    path: (seed) => `/issues/${seed.issue}/artifacts/${seed.issueArtifactSlug}`,
    pattern: "/issues/:key/*",
    ready: documentDrawn,
  },
  {
    kind: "reviewed",
    layers: [...bothLayers, "shoot-phone"],
    name: "priorities",
    path: () => "/priorities",
    pattern: "/priorities",
    ready: (page) => [
      page.getByRole("table", { name: "Priorities table" }).getByRole("row", { name: /^#1 / }),
    ],
  },
  {
    kind: "reviewed",
    layers: [...bothLayers, "shoot-phone"],
    name: "priorities-in-flight",
    path: () => "/priorities?tab=none",
    pattern: "/priorities",
    ready: (page) => [
      page
        .getByRole("table", { exact: true, name: "Active under no priority table" })
        .getByRole("row", { name: /Broadcast recipients keep their send order/ }),
    ],
  },
  {
    kind: "reviewed",
    layers: [...bothLayers, "shoot-phone"],
    name: "priorities-backlog",
    path: () => "/priorities?tab=backlog",
    pattern: "/priorities",
    ready: (page) => [
      page
        .getByRole("table", { exact: true, name: "Priority work in backlog or icebox table" })
        .getByRole("row", { name: /Agents page freshness folds/ }),
    ],
  },
  {
    kind: "reviewed",
    layers: [...bothLayers, "shoot-phone"],
    name: "priority",
    phoneCapture: "scroll",
    path: (seed) => `/priorities/${seed.priority}`,
    pattern: "/priorities/:id",
    ready: (page) => [
      page.getByTestId("priority-header").getByRole("heading", { level: 1 }),
      page.getByRole("complementary", { name: "Margin" }).getByRole("listitem").first(),
      page
        .getByRole("table", { name: "Priority issues table" })
        .getByRole("row", { name: /Local testing workflow for Dispatch/ }),
    ],
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "project-issues",
    path: (seed) => `/projects/${seed.project}/issues`,
    pattern: "/projects/:key/issues",
    ready: (page) => [page.locator("#project-issues-panel tr[data-issue-row]").first()],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "project-documents",
    path: (seed) => `/projects/${seed.project}/documents`,
    pattern: "/projects/:key/documents",
    ready: (page) => [page.locator("#project-documents-panel").getByRole("listitem").first()],
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "project-access",
    path: (seed) => `/projects/${seed.project}/access`,
    pattern: "/projects/:key/access",
    ready: (page) => [page.getByRole("heading", { name: "People on the access list" })],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "project-document",
    path: (seed) => `/projects/${seed.project}/documents/${seed.projectDocumentSlug}`,
    pattern: "/projects/:key/documents/:slug",
    ready: documentDrawn,
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "settings",
    path: () => "/settings",
    pattern: "/settings",
    ready: (page) => [
      page.getByRole("heading", { level: 1, name: "Settings" }),
      page.getByText("No agent tokens yet.", { exact: true }),
    ],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "person",
    path: (seed) => `/people/${encodeURIComponent(seed.person)}`,
    pattern: "/people/:login",
    ready: (page) => [
      page.getByRole("region", { exact: true, name: "Person" }),
      page
        .getByRole("list", { name: "Person nodes" })
        .getByText("Thanks - the order the sender ticked is the whole point."),
    ],
  },
  {
    kind: "reviewed",
    layers: bothLayers,
    name: "not-found",
    path: () => "/no-such-page",
    pattern: "*",
    ready: (page) => [page.getByRole("heading", { name: "Page not found" })],
  },
  {
    kind: "excluded",
    name: "project",
    pattern: "/projects/:key",
    reason:
      "With no architecture source it redirects to /projects/:key/issues, which the " +
      "project-issues entry already reviews (e2e/architecture.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "project-architecture",
    pattern: "/projects/:key/architecture",
    reason:
      "It needs a fake-GitHub repository and a synced architecture source, and without one the " +
      "tab does not render at all (e2e/architecture.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "project-delivery",
    pattern: "/projects/:key/delivery",
    reason:
      "It redirects to /projects/:key/issues, which the project-issues entry already reviews " +
      "(e2e/pipeline.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "project-pipeline",
    pattern: "/projects/:key/pipeline",
    reason:
      "It redirects to /projects/:key/issues, which the project-issues entry already reviews " +
      "(e2e/pipeline.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "unsent-edits",
    pattern: "/unsent-edits",
    reason:
      "It lists only the edits this browser saved and could not send, which a review browser " +
      "starts with none of, so it would show its empty state alone; the rows that fill it " +
      "review the page (e2e/kept-edits.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "unsent-edits-document",
    pattern: "/unsent-edits/:artifactId",
    reason:
      "The same page narrowed to one document's saved edits, which a review browser holds none " +
      "of (e2e/kept-edits.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "agent-live",
    pattern: "/agents/:sessionId/live",
    reason:
      "Its content arrives over a live socket as stream frames and the view auto-scrolls as " +
      "they land, so neither a scan nor a shot would read the same page twice " +
      "(e2e/agent-view.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "agent-artifact",
    pattern: "/agents/:sessionId/artifacts/:slug",
    reason:
      "It draws the same ArtifactHeader chrome the issue-artifact and project-document entries " +
      "already review, over an uploaded picture.",
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "machines",
    path: () => "/machines",
    pattern: "/machines",
    ready: (page) => [page.getByTestId("machines-page")],
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "machine",
    path: (seed) => `/machines/${encodeURIComponent(seed.machine)}`,
    pattern: "/machines/:machine",
    ready: (page) => [page.getByTestId("machine-page").getByRole("heading", { level: 1 })],
  },
  {
    kind: "excluded",
    name: "credentials",
    pattern: "/credentials/*",
    reason:
      "It draws InboxPage, the same component as / (the inbox entry of ROUTES, web/src/route-data.ts).",
  },
  {
    kind: "excluded",
    name: "answers-redirect",
    pattern: "/answers",
    reason:
      "It sends its reader on to Done (`/?show=done`, ROUTES in web/src/route-data.ts), which the `done` entry reviews.",
  },
  {
    kind: "excluded",
    name: "replies-redirect",
    pattern: "/replies",
    reason:
      "It opens the Inbox with Threads selected (ROUTES in web/src/route-data.ts), which the `inbox` entry reviews.",
  },
  {
    kind: "excluded",
    name: "delivery-redirect",
    pattern: "/delivery",
    reason:
      "It opens the Inbox (ROUTES in web/src/route-data.ts), which the `inbox` entry reviews (e2e/pipeline.e2e.ts).",
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "credentials-machine",
    path: () => "/credentials/machine",
    pattern: "/credentials/machine",
    ready: (page) => [page.getByLabel("Code shown on the machine")],
  },
];

export type ReviewedRoute = Extract<ReviewRoute, { kind: "reviewed" }>;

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

type ScrollOperation =
  | "seed"
  | "with-alice"
  | "new-context"
  | "sign-in"
  | "new-page"
  | "viewport"
  | "goto"
  | "route-ready"
  | "ready-fact"
  | "pending-markdown"
  | "sweep"
  | "close"
  | "close-after-error";

export async function scrollOperation<T>(
  operation: ScrollOperation,
  body: () => Promise<T>,
  routeName?: string,
  readyFact?: number
): Promise<T> {
  let info: TestInfo;
  try {
    info = test.info();
  } catch {
    return body();
  }
  const row = info.title.match(
    /^on each page at (1280|390) px wide, part ([12]) of 2, every box that scrolls, found by computed style, has a name or no Tab stop @firefox$/u
  );
  if (
    !info.file.endsWith("/scroll-box-names.e2e.ts") ||
    row === null ||
    (info.project.name !== "chromium" && info.project.name !== "firefox")
  ) {
    return body();
  }
  const identity = {
    project: info.project.name,
    width: Number(row[1]),
    part: Number(row[2]),
    operation,
    route:
      routeName === undefined
        ? undefined
        : (scannedRoutes.find((route) => route.name === routeName)?.name ?? "unknown"),
    readyFact,
  };
  const startedAt = performance.now();
  console.log(`SCROLL-BOUNDARY ${JSON.stringify({ ...identity, outcome: "enter", elapsedMs: 0 })}`);
  let outcome: "ok" | "error" = "error";
  try {
    const result = await body();
    outcome = "ok";
    return result;
  } finally {
    console.log(
      `SCROLL-BOUNDARY ${JSON.stringify({
        ...identity,
        outcome,
        elapsedMs: Math.round(performance.now() - startedAt),
      })}`
    );
  }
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
  let readyFact = 0;
  for (const locator of route.ready(page)) {
    readyFact++;
    await scrollOperation(
      "ready-fact",
      () => expect(locator, `${route.name} did not draw its ready fact`).toBeVisible(settleBound),
      route.name,
      readyFact
    );
  }
  await scrollOperation(
    "pending-markdown",
    () =>
      expect(
        page.locator("[data-markdown-pending]"),
        `${route.name} kept a body that waits for its formatting`
      ).toHaveCount(0, settleBound),
    route.name
  );
}

const INBOX_COUNT_QUIET_MS = 500;

const INBOX_COUNT_PENDING = "[data-inbox-count-pending]";

function feedsInboxCount(url: string): boolean {
  const { pathname } = new URL(url);
  return (
    pathname === "/api/v1/credential-requests" ||
    pathname === "/auth/whoami" ||
    pathname.startsWith("/api/v1/me/")
  );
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
