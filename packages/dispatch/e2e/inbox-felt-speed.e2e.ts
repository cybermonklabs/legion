/** @stack real Four whole builds on independent copies of one production-shaped Inbox. */
import { appendFileSync } from "node:fs";

import type { DatadogRum } from "@datadog/browser-rum-slim";
import { type BrowserContext, expect, type Locator, type Page, test } from "@playwright/test";
import type { Arm, Measure, SpeedSample } from "./acceptance/bootstrap";
import { devSignInPath } from "./api";
import { recordColdLoad } from "./inbox-cold-load-recorder";
import { replyRowId } from "./inbox-threads";

const settings = process.env.INBOX_FELT_SPEED;
const login = "inbox-reader@example.com";
const rowSelector = "#main-content [data-inbox-row]";
const windowMs = 8_000;

interface Run {
  origins: Record<Arm, string>;
  screens: number;
  opens: number;
  mention: { id: string; issue: string };
}

interface OpenMark {
  duration_ms?: number;
  over_bound_ms?: number;
  render_source?: string;
}

interface TimedOpen {
  fixture: string;
  ms: number;
}

declare global {
  interface Window {
    __inboxSpeedOpens?: OpenMark[];
  }
}

test.skip(
  settings === undefined,
  "Run e2e/acceptance/inbox-felt-speed.sh to supply the four built arms"
);

function orderedArms(origins: Run["origins"], sample: number): readonly Arm[] {
  const arms = Object.keys(origins) as Arm[];
  const offset = sample % arms.length;
  return [...arms.slice(offset), ...arms.slice(0, offset)];
}

function record(file: string, sample: SpeedSample): void {
  appendFileSync(file, `${JSON.stringify(sample)}\n`);
}

async function signIn(context: BrowserContext, origin: string): Promise<void> {
  const response = await context.request.get(new URL(devSignInPath(login), origin).href, {
    maxRedirects: 0,
  });
  expect(response.status(), `dev sign-in at ${origin}`).toBe(302);
}

async function startPage(context: BrowserContext, origin: string, cold: boolean): Promise<Page> {
  await signIn(context, origin);
  const page = await context.newPage();
  const cdp = await context.newCDPSession(page);
  await cdp.send("Network.enable");
  await cdp.send("Network.setCacheDisabled", { cacheDisabled: cold });
  await cdp.send("Network.emulateNetworkConditions", {
    offline: false,
    latency: 50,
    downloadThroughput: (20 * 1_000_000) / 8,
    uploadThroughput: (5 * 1_000_000) / 8,
  });
  return page;
}

async function gotoInbox(page: Page, origin: string, path: string): Promise<void> {
  const response = await page.goto(`${origin}${path}`, { waitUntil: "commit" });
  expect(response?.status(), `navigation to ${path}`).toBe(200);
  await expect(page.locator(rowSelector).first(), `nonempty signed-in Inbox at ${path}`).toBeVisible();
}

async function latestRowPaint(page: Page, origin: string): Promise<number> {
  await gotoInbox(page, origin, "/");
  // Match inbox-cold-loads' fixed observation window so a later redraw can move the end.
  await page.evaluate(async (end) => {
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, Math.max(0, end - performance.now()));
    await promise;
  }, windowMs);
  const paint = await page.evaluate((end) => {
    const records = window.__inboxColdLoad ?? [];
    let latest = 0;
    for (const row of records) {
      if (row.kind === "paint" && row.row !== null && row.len > 0 && row.rt <= end) {
        latest = Math.max(latest, row.rt);
      }
    }
    return latest;
  }, windowMs);
  expect(paint, `Element Timing must see an in-view row at ${origin}`).toBeGreaterThan(0);
  return paint;
}

async function observeOpenMarks(page: Page): Promise<void> {
  // Watch the original browser monitoring action, not a parallel clock or a network beacon's
  // batching time. Both production's event start and actual pane draw stay in the measured path.
  await page.waitForFunction(() => {
    const rum = (window as Window & { DD_RUM?: DatadogRum }).DD_RUM;
    return rum?.getInternalContext()?.view?.name === "/";
  });
  await page.evaluate(() => {
    const rum = (window as Window & { DD_RUM?: DatadogRum }).DD_RUM;
    if (rum === undefined) throw new Error("Dispatch did not start browser monitoring");
    const send = rum.addAction.bind(rum);
    window.__inboxSpeedOpens = [];
    rum.addAction = (name, context) => {
      if (name === "dispatch.inbox.open") window.__inboxSpeedOpens?.push(context as OpenMark);
      send(name, context);
    };
  });
}

function byKind(page: Page, kind: string): Locator {
  return page.locator(`${rowSelector}:has([data-inbox-kind="${kind}"])`);
}

async function rowId(row: Locator): Promise<string> {
  const id = await row.getAttribute("data-inbox-row");
  if (!id) throw new Error("the seeded Inbox row has no ID");
  return id;
}

async function openRow(page: Page, row: Locator, gesture: "click" | "tap" | "j"): Promise<TimedOpen> {
  const fixture = await rowId(row);
  await expect(row).not.toHaveAttribute("data-inbox-selected", "true");
  const before = await page.evaluate(() => window.__inboxSpeedOpens?.length ?? 0);
  switch (gesture) {
    case "tap":
      await row.tap();
      break;
    case "click":
      await row.click({ position: { x: 3, y: 10 } });
      break;
    case "j":
      await page.keyboard.press("j");
      break;
  }
  await expect(row).toHaveAttribute("data-inbox-selected", "true");
  await page.waitForFunction((index) => (window.__inboxSpeedOpens?.length ?? 0) > index, before, {
    timeout: 20_000,
  });
  const mark = await page.evaluate((index) => window.__inboxSpeedOpens?.[index], before);
  expect(mark?.over_bound_ms, `${gesture} ${fixture} must show its result`).toBeUndefined();
  expect(mark?.render_source, `${gesture} ${fixture} draw source`).toMatch(/^(element|frame_bound)$/);
  const ms = mark?.duration_ms;
  if (ms === undefined || !Number.isFinite(ms) || ms <= 0) {
    throw new Error(`no valid visible-result duration for ${gesture} ${fixture}`);
  }
  return { fixture, ms };
}

// SLOW(>=2s): The four builds each get a complete observation window per cold and warm navigation.
test("interleaved Inbox screens and thread opens", async ({ browser }, testInfo) => {
  const config = JSON.parse(settings ?? "{}") as Run;
  const file = testInfo.outputPath("samples.jsonl");
  test.setTimeout(0);
  for (let sample = 0; sample < config.screens; sample++) {
    for (const arm of orderedArms(config.origins, sample)) {
      const origin = config.origins[arm];
      const context = await browser.newContext({ viewport: { width: 1440, height: 950 } });
      try {
        await context.addInitScript(recordColdLoad, { clone: false });
        // No prior navigation to this arm in this context. Leave caching on so navigation two
        // can reuse the bytes the first populated.
        const page = await startPage(context, origin, false);
        const cold = await latestRowPaint(page, origin);
        record(file, { arm, sample, measure: "cold-screen", fixture: "/", ms: cold });
        const warm = await latestRowPaint(page, origin);
        record(file, { arm, sample, measure: "warm-screen", fixture: "/", ms: warm });
      } finally {
        await context.close();
      }
    }
  }
  const cases = ["warm-comment", "cold-mention", "cold-agent", "approval-j"] as const;
  for (const measure of cases) {
    for (let sample = 0; sample < config.opens; sample++) {
      for (const arm of orderedArms(config.origins, sample)) {
        const origin = config.origins[arm];
        const width = measure === "cold-mention" || measure === "cold-agent" ? 1024 : 1280;
        const context = await browser.newContext({ viewport: { width, height: 900 } });
        try {
          const page = await startPage(context, origin, measure !== "warm-comment");
          const kind =
            measure === "approval-j" ? "approval" : measure === "cold-agent" ? "agent" : "comment";
          const mentionQuery =
            measure === "cold-mention" ? `&q=${encodeURIComponent(config.mention.issue)}` : "";
          await gotoInbox(page, origin, `/?type=${kind}${mentionQuery}`);
          await observeOpenMarks(page);
          const rows = byKind(page, kind);
          let opened: TimedOpen;
          if (measure === "warm-comment") {
            const id = await rowId(rows.nth(1));
            const row = page.locator(`${rowSelector}[data-inbox-row="${id}"]`);
            await openRow(page, row, "click");
            await openRow(page, rows.nth(2), "click");
            opened = await openRow(page, row, "click");
          } else if (measure === "approval-j") {
            const first = rows.first();
            if ((await first.getAttribute("data-inbox-selected")) !== "true") {
              await openRow(page, first, "click");
            }
            await first.focus();
            opened = await openRow(page, rows.nth(1), "j");
          } else if (measure === "cold-mention") {
            const id = replyRowId(config.mention.id);
            opened = await openRow(
              page,
              page.locator(`${rowSelector}[data-inbox-row="${id}"]`),
              "click"
            );
          } else {
            opened = await openRow(page, rows.first(), "click");
          }
          record(file, { ...opened, arm, measure, sample });
        } finally {
          await context.close();
        }
      }
    }
  }
});

// SLOW(>=2s): Every question and approval tap starts with a fresh iPhone context, for all four arms.
test("interleaved cold ask opens on iPhone @phone-only", async ({ browser }, testInfo) => {
  const config = JSON.parse(settings ?? "{}") as Run;
  const { viewport, deviceScaleFactor, hasTouch, isMobile, userAgent } = testInfo.project.use;
  expect(testInfo.project.name).toBe("iphone");
  expect(hasTouch && isMobile).toBe(true);
  const file = testInfo.outputPath("samples.jsonl");
  const measure: Measure = "cold-ask";
  test.setTimeout(0);
  for (let sample = 0; sample < config.opens; sample++) {
    const kind = sample % 2 === 0 ? "question" : "approval";
    for (const arm of orderedArms(config.origins, sample)) {
      const origin = config.origins[arm];
      const context = await browser.newContext({
        deviceScaleFactor,
        hasTouch,
        isMobile,
        userAgent,
        viewport,
      });
      try {
        const page = await startPage(context, origin, true);
        await gotoInbox(page, origin, `/?type=${kind}`);
        await observeOpenMarks(page);
        const opened = await openRow(page, byKind(page, kind).first(), "tap");
        record(file, { ...opened, arm, measure, sample, fixture: `${kind}:${opened.fixture}` });
      } finally {
        await context.close();
      }
    }
  }
});
