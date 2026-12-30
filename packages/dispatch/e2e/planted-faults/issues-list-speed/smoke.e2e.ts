/** @stack signed list, rank, and live event responses from the real server */
import { patchIssue } from "../../api";
import { isLiveSocketUrl } from "../../live-socket-watch";
import { expect } from "../../test";
import {
  appDuration,
  defaultListAddress,
  listPath,
  positionAtDepth,
  readDeliveryRankPage,
  readerContext,
  readListPage,
  seededSpeedTest as test,
  WIDTHS,
} from "../../issues-list-speed";
import { expectLiveEvents, installProbes, measureLoad, watchSpeedEvents } from "../../issues-list-speed-page";

const smoke = process.env.DISPATCH_E2E_SPEED_SMOKE;
test.skip(smoke !== "head" && smoke !== "held-feed", "explicit scale smoke only");


test("signed scale smoke reads the browser's cursor boundary and its rank response", async ({ browser }) => {
  const context = await readerContext(browser, WIDTHS[0]!);
  try {
    const page = await context.newPage();
    await installProbes(page);
    const firstResponse = page.waitForResponse((response) =>
      new URL(response.url()).pathname === "/api/v2/issues"
    );
    await page.goto("/issues", { waitUntil: "commit" });
    const first = await firstResponse;
    expect(new URL(first.url()).search).toBe(new URL(listPath(defaultListAddress), first.url()).search);
    expect(appDuration(await first.headerValue("server-timing"))).toBeGreaterThan(0);
    const load = await measureLoad(page, 10_000);
    expect(load.rowsDrawn, "the measured page drew a real issue row").toBe(true);
    expect(load.elementTimingMs, "first-row Element Timing from the real dashboard").toBeGreaterThan(0);
    const { total, items, next_cursor } = await first.json();
    expect(items).toHaveLength(100);
    expect(total).toBeGreaterThan(100);
    expect(total).toBeLessThan(200);
    const next = await positionAtDepth(context.request, defaultListAddress, 100, total);
    expect(next.boundaryKey).toBe(items[99].key);
    expect(next.position).toEqual({ offset: 100, cursor: next_cursor });
    const reader = await context.newPage();
    await reader.goto("/favicon.svg");
    const deep = await readListPage(reader, listPath(defaultListAddress, next.position));
    expect(deep.status).toBe(200);
    expect(deep.keys).toHaveLength(total - 100);
    expect(deep.keys).not.toContain(next.boundaryKey);
    expect(deep.nextCursor, "the terminal page returned no continuation").toBeNull();
    expect(appDuration(deep.serverTiming)).toBeGreaterThan(0);
    const rank = await readDeliveryRankPage(reader, deep.keys!);
    expect(rank.status).toBe(200);
    expect(appDuration(rank.serverTiming)).toBeGreaterThan(0);
    expect([...(rank.keys ?? [])].sort()).toEqual([...deep.keys!].sort());
  } finally {
    await context.close();
  }
});

test("signed scale smoke requires live events on the mounted tab", async ({ browser }) => {
  const context = await readerContext(browser, WIDTHS[0]!);
  try {
    const page = await context.newPage();
    const upstream: string[] = [];
    let key: string | null = null;
    if (smoke === "held-feed") {
      await page.routeWebSocket(isLiveSocketUrl, (route) => {
        route.connectToServer().onMessage((message) => {
          const frame = JSON.parse(String(message));
          if (frame.type !== "event") route.send(message);
          else if (frame.event.type === "issue.updated" && frame.event.issue_key === key) upstream.push(frame.id);
        });
      });
    }
    const watched = await watchSpeedEvents(page);
    await page.goto("/issues");
    const row = page.locator("[data-issue-row]").first();
    key = await row.getAttribute("data-issue-row");
    expect(key).toBeTruthy();
    await expect.poll(async () => (await watched()).started, { timeout: 10_000 }).toBe(true);
    const before = await watched();
    const title = `Live scale smoke changed the real issue (${smoke})`;
    const updated = await patchIssue(key!, { title });
    expect(updated.title, "the signed PATCH wrote the smoke arm's distinct title").toBe(title);
    if (smoke === "held-feed") {
      await expect.poll(() => upstream.length, { timeout: 10_000 }).toBeGreaterThan(0);
    } else {
      await expect.poll(async () => (await watched()).events, { timeout: 10_000 })
        .toBeGreaterThan(before.events);
      await expect(row.getByText(title, { exact: true })).toBeVisible();
    }
    expectLiveEvents(await watched(), before.events);
  } finally {
    await context.close();
  }
});
