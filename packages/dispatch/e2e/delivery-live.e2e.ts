/** @stack real `sql` writes delivered as live frames */
import { setTimeout as sleep } from "node:timers/promises";

import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { DAY_MS } from "../web/src/features/delivery/lib/window";
import { commitSha, seedDeliveryFixture, seedPipelineFixture } from "./delivery-seed";
import { deploysWindow, windowQuery } from "./evals-seed";
import {
  ciFigure,
  DELIVERY_PROJECT,
  evalsSection,
  evalsTabPath,
  expectEvalsTab,
  openEvalsTimeline,
  paintedSection,
} from "./evals-tab";
import { seedDeliveryReconcileGithub } from "./fake-github-helpers";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import { expect, type Page, type TestInfo, test, type WebSocketRoute } from "./test";
import { asUser } from "./users";

interface LiveRecord {
  readonly [key: string]: unknown;
}

interface LiveFrame extends LiveRecord {
  readonly type: string;
}

interface LiveSocket {
  readonly frames: LiveFrame[];
  readonly opened: Promise<void>;
  /** The subscriptions the page sent for a `project-timeline` view: the merge timeline's. */
  readonly timelineSubs: Set<string>;
}

/** A GET of a route the Evals tab's views mirror over the live socket (the project's timeline,
 *  evals and items), or of a route the retired Delivery and Pipeline pages read: the tab, opened
 *  and left alone, reads none of them by a GET. */
const deliveryGet =
  /^\/api\/v1\/(?:delivery\/(?:timeline|measures|pipeline)|projects\/[^/]+\/(?:timeline|evals(?:\/[^/]+\/items)?))$/;

/** Stores review screenshots outside Playwright's success-cleaned output when a caller requests it. */
function screenshotPath(testInfo: TestInfo, name: string): string {
  const directory = process.env.DISPATCH_DELIVERY_LIVE_SCREENSHOT_DIR;
  return directory === undefined ? testInfo.outputPath(name) : `${directory}/${name}`;
}

function isLiveRecord(value: unknown): value is LiveRecord {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function isLiveFrame(value: unknown): value is LiveFrame {
  return isLiveRecord(value) && typeof value.type === "string";
}

/** Decodes one server frame at the test boundary, so the assertions below never mistake malformed
 * transport data for an application update. */
function parseLiveFrame(payload: string): LiveFrame {
  const frame: unknown = JSON.parse(payload);
  if (!isLiveFrame(frame)) {
    throw new Error(`Delivery socket sent a frame without a string type: ${payload}`);
  }
  return frame;
}

/** Whether one observed delta contains the named pull-request upsert: a merge row of the
 *  project-timeline view's one list, `items`, keyed by the pull request's id. */
function deltaIncludesPR(frame: LiveFrame, id: string): boolean {
  if (frame.type !== "delta" || !isLiveRecord(frame.items) || !isLiveRecord(frame.items.items)) {
    return false;
  }
  const upsert = frame.items.items.upsert;
  return Array.isArray(upsert) && upsert.some((row) => isLiveRecord(row) && row.id === id);
}

/** The count entries a delta changed, preserving the family and facet that own every value. */
function deltaCounts(
  frame: LiveFrame
): { family: string; facet: string; value: string; count: unknown }[] {
  if (!isLiveRecord(frame.counts)) return [];
  const entries: { family: string; facet: string; value: string; count: unknown }[] = [];
  for (const [family, facets] of Object.entries(frame.counts)) {
    if (!isLiveRecord(facets)) continue;
    for (const [facet, values] of Object.entries(facets)) {
      if (!isLiveRecord(values)) continue;
      for (const [value, count] of Object.entries(values)) {
        entries.push({ family, facet, value, count });
      }
    }
  }
  return entries;
}

/** A snapshot count by its family, facet and value; undefined means the earlier body held none. */
function snapshotCount(frame: LiveFrame, family: string, facet: string, value: string): unknown {
  if (!isLiveRecord(frame.body) || !isLiveRecord(frame.body[family])) return undefined;
  const facets = frame.body[family];
  if (!isLiveRecord(facets[facet])) return undefined;
  return facets[facet][value];
}

/** The merged pull requests of a project-timeline GET answer, by id, for comparison with the
 *  resumed page's list. */
function timelineMergeIDs(body: unknown): string[] {
  if (!isLiveRecord(body) || !Array.isArray(body.items)) {
    throw new Error("the project timeline GET answered without its items");
  }
  return body.items.flatMap((row) => {
    if (!isLiveRecord(row)) {
      throw new Error("the project timeline GET answered a row that is no object");
    }
    // A deploy or failed_run row's id is its run's number; only a merge row is keyed by its PR.
    if (row.kind !== "merge") return [];
    if (typeof row.id !== "string") {
      throw new Error("the project timeline GET answered a merge row without an id");
    }
    return [row.id];
  });
}

/** Watches the page's real live socket before navigation: no test injects a frame or replaces the
 * transport, so every assertion observes the server route the page actually uses. */
function watchDeliverySocket(page: Page): LiveSocket {
  const opened = Promise.withResolvers<void>();
  const frames: LiveFrame[] = [];
  const timelineSubs = new Set<string>();
  let connected = false;
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).pathname !== "/ws/live") return;
    if (!connected) {
      connected = true;
      opened.resolve();
    }
    socket.on("framesent", (event) => {
      const payload = typeof event.payload === "string" ? event.payload : event.payload.toString();
      const frame: unknown = JSON.parse(payload);
      if (
        isLiveRecord(frame) &&
        frame.type === "subscribe" &&
        typeof frame.sub === "string" &&
        isLiveRecord(frame.view) &&
        frame.view.kind === "project-timeline"
      ) {
        timelineSubs.add(frame.sub);
      }
    });
    socket.on("framereceived", (event) => {
      const payload = typeof event.payload === "string" ? event.payload : event.payload.toString();
      frames.push(parseLiveFrame(payload));
    });
  });
  return { frames, opened: opened.promise, timelineSubs };
}

/** Proxies the live route until a test cuts its connection, then rejects every reconnect so the
 * page remains observably reconnecting instead of immediately reopening after a 1012 restart. */
async function deliveryTransport(page: Page): Promise<{ disconnect: () => Promise<void> }> {
  const routes: WebSocketRoute[] = [];
  let disconnected = false;
  await page.routeWebSocket(isLiveSocketUrl, async (route) => {
    if (disconnected) {
      await route.close({ code: 1011, reason: "test network drop" });
      return;
    }
    route.connectToServer();
    routes.push(route);
  });
  return {
    disconnect: async () => {
      disconnected = true;
      await Promise.all(
        routes.splice(0).map((route) => route.close({ code: 1011, reason: "test network drop" }))
      );
    },
  };
}

async function waitForFrame(
  frames: readonly LiveFrame[],
  matches: (frame: LiveFrame) => boolean
): Promise<LiveFrame> {
  await expect.poll(() => frames.some(matches)).toBe(true);
  const frame = frames.find(matches);
  if (frame === undefined) throw new Error("a frame that Playwright just observed disappeared");
  return frame;
}

/** The merge timeline's first snapshot: the project-timeline view's, of the subscription the page
 *  sent for it, not one of the tab's evals views'. */
function timelineSnapshot(live: LiveSocket): Promise<LiveFrame> {
  return waitForFrame(
    live.frames,
    (frame) =>
      frame.type === "snapshot" && typeof frame.sub === "string" && live.timelineSubs.has(frame.sub)
  );
}

/** Opens ACME's Evals tab on its merge timeline's list, as the Delivery page opened on its list,
 *  watching its live socket from before the navigation, and waits for the timeline's first
 *  snapshot. */
async function openLiveDelivery(page: Page): Promise<LiveSocket & { snapshot: LiveFrame }> {
  const live = watchDeliverySocket(page);
  await openEvalsTimeline(page, "mode=list");
  await live.opened;
  return { ...live, snapshot: await timelineSnapshot(live) };
}

/** Whether one observed delta changes a named map key to the expected value. */
function deltaMapValue(frame: LiveFrame, map: string, key: string, value: string): boolean {
  return (
    frame.type === "delta" &&
    isLiveRecord(frame.maps) &&
    isLiveRecord(frame.maps[map]) &&
    frame.maps[map][key] === value
  );
}

/** The subscription a snapshot answered, so a test can tell its data frames from a freshness
 * frame, which every page receives without a subscription id. */
function snapshotSubscription(frame: LiveFrame): string {
  if (frame.type !== "snapshot" || typeof frame.sub !== "string") {
    throw new Error("Delivery socket sent a snapshot without its subscription id");
  }
  return frame.sub;
}

function insertMergedPR(
  number: number,
  title: string,
  issue: string | null = null
): Promise<string> {
  const issueValue = issue === null ? "null" : `'${issue}'`;
  return sql(
    `INSERT INTO delivery_pull_requests (
       repo, number, title, url, author, created_at, merged_at, additions, deletions, rework, issue_key, sessions, partial
     ) VALUES (
       'acme/widgets', ${number}, '${title}', 'https://github.com/acme/widgets/pull/${number}', 'octocat',
       now() - interval '1 minute', now(), 3, 1, false, ${issueValue}, ARRAY[]::text[], false
     )`
  );
}

/** Inserts a merged pull request and waits for the delta it sends, which marks every frame the
 *  view had already sent on `live`'s subscription. */
async function insertMarkerDelta(
  live: LiveSocket,
  number: number,
  title: string
): Promise<LiveFrame> {
  await insertMergedPR(number, title);
  return waitForFrame(live.frames, (frame) => deltaIncludesPR(frame, `acme/widgets#${number}`));
}

async function deliveryRequest(page: Page, path: string): Promise<unknown> {
  const response = await page.request.get(path, { headers: { Authorization: "Bearer e2e-token" } });
  expect(response.status()).toBe(200);
  return response.json();
}

// Off the pull-request lane, which keeps inside its budget
// (e2e/__tests__/pull-request-lane.test.ts): the resume row below keeps there a merge reaching
// the open page over the socket with no reload, and this row's own claim, that the tab sends no
// GET of a route its views mirror, runs at the merge queue and the nightly.
test("a merge appears without a reload, and the page issues no delivery GET", async ({
  browser,
}, testInfo) => {
  await seedDeliveryFixture();
  await sql(`UPDATE project_deploy_sources SET last_event_at = now(), last_reconcile_at = now()`);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const deliveryRequests: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "GET" && deliveryGet.test(new URL(request.url()).pathname)) {
      deliveryRequests.push(request.url());
    }
  });

  try {
    const live = await openLiveDelivery(page);
    await insertMergedPR(690, "feat: a merge that arrived live");

    await expect(page.getByText("feat: a merge that arrived live", { exact: true })).toBeVisible();
    await waitForFrame(live.frames, (frame) => deltaIncludesPR(frame, "acme/widgets#690"));
    expect(deliveryRequests).toEqual([]);
    await page.screenshot({
      path: screenshotPath(testInfo, "delivery-live-desktop.png"),
      fullPage: true,
    });
  } finally {
    await context.close();
  }
});

test("a production job's success shows the deploy before its run ends", async ({ browser }) => {
  await seedDeliveryFixture();
  await insertMergedPR(691, "feat: production job completes first");
  await sql(
    `INSERT INTO delivery_runs (
       repo, run_id, kind, head_sha, head_commit_at, started_at, completed_at, conclusion, url, head_branch, event
     ) VALUES (
       'acme/widgets', 691, 'deploy', '${commitSha("691")}', now(), now(), null, null,
       'https://github.com/acme/widgets/actions/runs/691', 'main', 'push'
     )`,
    `INSERT INTO delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion)
     VALUES ('acme/widgets', 691, 'widgets-release / widgets-release', now(), null, null)`
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await openLiveDelivery(page);
    await expect(page.getByText("waiting", { exact: true })).toBeVisible();
    await sql(
      `UPDATE delivery_run_jobs
       SET completed_at = now(), conclusion = 'success'
       WHERE repo = 'acme/widgets' AND run_id = 691 AND name = 'widgets-release / widgets-release'`
    );

    await expect(page.getByRole("button", { name: "Open deploy run #691" })).toBeVisible();
    expect(
      await sql(
        "SELECT completed_at IS NULL FROM delivery_runs WHERE repo = 'acme/widgets' AND run_id = 691"
      )
    ).toBe("t");
  } finally {
    await context.close();
  }
});

test("a reconcile-style re-write sends no frame", async ({ browser }) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    const { snapshot, ...live } = await openLiveDelivery(page);
    const sub = snapshotSubscription(snapshot);
    // The snapshot's own trailing frames land first; a short margin of real time keeps them out
    // of the window this row reads.
    await sleep(100);
    const before = live.frames.length;
    await sql(
      `UPDATE delivery_pull_requests SET updated_at = now() WHERE repo = 'acme/widgets' AND number = 1`
    );
    // A re-write that changes nothing sends no frame, and nothing marks a frame that never
    // comes. A later insert does: frames for one view arrive in order on one subscription, so
    // once the marker's delta is in, every frame the re-write could have caused is in too.
    const marker = await insertMarkerDelta(live, 697, "feat: the marker after the re-write");
    const data = live.frames
      .slice(before, live.frames.indexOf(marker))
      .filter(
        (frame) => (frame.type === "snapshot" || frame.type === "delta") && frame.sub === sub
      );
    expect(data).toEqual([]);
  } finally {
    await context.close();
  }
});

test("each delta carries only what changed", async ({ browser }) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    const { snapshot, ...live } = await openLiveDelivery(page);
    await insertMergedPR(692, "feat: one narrow delta");
    const delta = await waitForFrame(live.frames, (frame) =>
      deltaIncludesPR(frame, "acme/widgets#692")
    );
    if (
      !isLiveRecord(delta.items) ||
      !isLiveRecord(delta.items.items) ||
      !isLiveRecord(delta.maps)
    ) {
      throw new Error("Delivery delta omitted its item or map sections");
    }
    const upsert = delta.items.items.upsert;
    const remove = delta.items.items.remove;

    expect(upsert).toEqual([expect.objectContaining({ id: "acme/widgets#692" })]);
    expect(remove ?? []).toEqual([]);
    expect(Object.keys(delta.maps)).toEqual([]);
    for (const { family, facet, value, count } of deltaCounts(delta)) {
      expect(snapshotCount(snapshot, family, facet, value)).not.toBe(count);
    }
  } finally {
    await context.close();
  }
});

// @pr: Live delivery: a reconnect after every socket is dropped, which must leave the page equal to the GET answer.
test("after every socket is dropped, the page resumes and equals the GET answer @pr", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    // The page waits a draw from [0, RECONNECT_SPREAD_MS) (`web/src/api/live-socket.ts`) before
    // it reopens; its own clock spends it. The jump repeats because the 1012 close may not have
    // reached the page when the first one lands.
    await page.clock.install();
    await openLiveDelivery(page);
    await insertMergedPR(693, "feat: before the reconnect");
    await expect(page.getByText("feat: before the reconnect", { exact: true })).toBeVisible();

    const disconnected = await context.request.post("/api/v1/live/_test/disconnect", {
      headers: { Authorization: "Bearer e2e-token" },
    });
    expect(disconnected.status()).toBe(200);
    await insertMergedPR(694, "feat: while the socket reconnects");
    await expect
      .poll(
        async () => {
          await page.clock.fastForward(RECONNECT_SPREAD_MS);
          return page.getByText("feat: while the socket reconnects", { exact: true }).count();
        },
        { intervals: [50, 50, 100, 200, 500] }
      )
      .toBe(1);

    const body = await deliveryRequest(
      page,
      `/api/v1/projects/${DELIVERY_PROJECT}/timeline?limit=500&${windowQuery({
        from: new Date(Date.now() - 28 * DAY_MS).toISOString(),
        to: new Date().toISOString(),
      })}`
    );
    const rendered = await evalsSection(page, "timeline")
      .locator("tbody tr a[title]")
      .evaluateAll((links) => links.map((link) => link.getAttribute("title")));
    expect([...rendered].sort()).toEqual(timelineMergeIDs(body).sort());
  } finally {
    await context.close();
  }
});

test("an issue title change reaches the page", async ({ browser }) => {
  await seedDeliveryFixture();
  await sql(
    `INSERT INTO issues (key, project_key, number, title, status, priority, created_by, rank)
     VALUES ('ACME-690', 'ACME', 690, 'Initial live issue title', 'todo', 1, '{"kind":"system","id":"e2e"}', 'U690')`,
    `INSERT INTO delivery_pull_requests (
       repo, number, title, url, author, created_at, merged_at, additions, deletions, rework, issue_key, sessions, partial
     ) VALUES (
       'acme/widgets', 695, 'feat: an issue title follows live', 'https://github.com/acme/widgets/pull/695', 'octocat',
       now() - interval '1 minute', now(), 3, 1, false, 'ACME-690', ARRAY[]::text[], false
     )`
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    const live = await openLiveDelivery(page);
    await expect(page.getByText("ACME-690 · P1", { exact: true })).toBeVisible();
    const response = await context.request.patch("/api/v1/issues/ACME-690", {
      data: { title: "Renamed live issue title" },
      headers: { Origin: new URL(page.url()).origin },
    });
    expect(response.status()).toBe(200);
    await waitForFrame(live.frames, (frame) =>
      deltaMapValue(frame, "issue_titles", "ACME-690", "Renamed live issue title")
    );
  } finally {
    await context.close();
  }
});

test("the Pipeline page updates live", async ({ browser }) => {
  await seedPipelineFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    const live = watchDeliverySocket(page);
    // The Pipeline fixture's pinned day alone, as the tab's custom window (`deploysWindow`).
    await page.goto(evalsTabPath(deploysWindow()));
    await expectEvalsTab(page);
    await live.opened;
    const ci = await paintedSection(page, "ci");
    const production = ciFigure(ci, "production-deploy", "n");
    await expect(production).toHaveText("1");
    await sql(
      `INSERT INTO delivery_runs (
         repo, run_id, kind, head_sha, head_commit_at, started_at, completed_at, conclusion, url, head_branch, event
       ) VALUES (
         'acme/widgets', 6907, 'deploy', '${commitSha("6907")}', '2026-10-02T08:00:00Z', '2026-10-02T08:00:00Z', null, null,
         'https://github.com/acme/widgets/actions/runs/6907', 'main', 'push'
       )`,
      `INSERT INTO delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion)
       VALUES ('acme/widgets', 6907, 'widgets-release / widgets-release', '2026-10-02T08:00:00Z', '2026-10-02T09:00:00Z', 'success')`
    );
    await expect(production).toHaveText("2");
  } finally {
    await context.close();
  }
});

// @pr: Live delivery: the freshness row is how a reader knows the page is live, and it must say Reconnecting while it is not.
test("the freshness row says Live with the last change, and Reconnecting while dropped @pr", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  await seedDeliveryReconcileGithub();
  await sql(`UPDATE project_deploy_sources SET last_event_at = now(), last_reconcile_at = now()`);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    const transport = await deliveryTransport(page);
    await openLiveDelivery(page);
    const freshness = page.getByRole("region", { name: "Source freshness" });
    await expect(freshness.locator('[data-source="prs"]')).toContainText(/^PRs Live/);

    await transport.disconnect();
    await expect(freshness.locator('[data-source="prs"]')).toContainText("Reconnecting");
  } finally {
    await context.close();
  }
});

// The WebKit iPhone project owns this phone path and is the only project that runs the row:
// it selects the row by its title, and `chromium`, the one other project this file reaches,
// inverts the same fragment (`webkitPhoneDeliveryRow`, e2e/playwright.config.ts).
test("on a phone the delivery page shows a merge without a reload", async ({
  browser,
}, testInfo) => {
  await seedDeliveryFixture();
  await seedDeliveryReconcileGithub();
  await sql(`UPDATE project_deploy_sources SET last_event_at = now(), last_reconcile_at = now()`);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    // The tab is opened directly: this row never asserts arriving from the Inbox, and it reads
    // no socket frame, since Playwright's socket-inspection events are Chromium's alone.
    await openEvalsTimeline(page, "mode=list");
    const freshness = page
      .getByRole("region", { name: "Source freshness" })
      .locator('[data-source="prs"]');
    await expect(freshness).toContainText(/^PRs Live/);
    await insertMergedPR(696, "feat: a phone merge that arrived live");
    await expect(
      page.getByText("feat: a phone merge that arrived live", { exact: true })
    ).toBeVisible();
    await expect(freshness).toContainText(/^PRs Live/);
    await page.screenshot({
      path: screenshotPath(testInfo, "delivery-live-phone.png"),
      fullPage: true,
    });
  } finally {
    await context.close();
  }
});
