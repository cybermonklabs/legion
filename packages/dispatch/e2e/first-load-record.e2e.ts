/** @stack real The `dispatch.first-load` record (`web/src/lib/first-load.ts`) as a real Chromium
 *  writes it, with RUM off: each of today's eleven tabs, with data and with none, records a first
 *  screen drawn before the 15 s cap; a press starts its load at the press; a tab's document address
 *  records its tab; the Board records a press and a load; the List and the new issue page record
 *  none. The cases are the acceptance review of cybermonklabs/legion#10119's D2, D3, D5 and D6. */
import type { Page } from "@playwright/test";

import { createIssue, getIssue, putStep } from "./api";
import { withIssuePage } from "./issue-page-option";
import { openRail } from "./rail";
import { seedReviewRoutes } from "./review-seed";
import { expect, test } from "./test";
import { asUser } from "./users";

const TABS = [
  "dashboard",
  "spec",
  "verification",
  "plan",
  "steps",
  "conversation",
  "children",
  "artifacts",
  "activity",
  "decisions",
  "collaborators",
] as const;

type Record = {
  view: "issue" | "board";
  tab?: string;
  lanes?: boolean;
  issue_key?: string;
  project?: string;
  trigger: "navigation" | "press" | "push";
  ended: "settled" | "cap" | "left";
  total_bytes: number;
  json_bytes: number;
  socket_bytes: number;
  first_screen_ms: number | null;
  first_screen_missing: boolean;
  first_screen_readable: boolean;
  settled_ms: number;
};

/** The page's `index`th first-load record, waiting up to 20 s for it, and its start in page time. */
async function recordAt(page: Page, index: number): Promise<{ detail: Record; start: number }> {
  await expect
    .poll(() => page.evaluate(() => performance.getEntriesByName("dispatch.first-load").length), {
      timeout: 20_000,
    })
    .toBeGreaterThan(index);
  return page.evaluate((at) => {
    const mark = performance.getEntriesByName("dispatch.first-load")[at] as PerformanceMark;
    const detail = mark.detail as Record;
    return { detail, start: mark.startTime - detail.settled_ms };
  }, index);
}

function recordCount(page: Page): Promise<number> {
  return page.evaluate(() => performance.getEntriesByName("dispatch.first-load").length);
}

async function seedIssueWithSteps(): Promise<{ issue: string; empty: string; project: string }> {
  const seed = await seedReviewRoutes({ boundMs: 15_000 });
  await putStep(seed.issue, crypto.randomUUID(), {
    agent: `legion-core-${seed.issue.toLowerCase()}-implementer`,
    ended_at: "2026-11-16T09:40:00Z",
    generation: 1,
    kind: "step",
    model: "anthropic/claude-opus-5",
    result: "passed",
    role: "implementer",
    started_at: "2026-11-16T09:00:00Z",
    step: 2,
    task: "default",
    type: "implementation",
  });
  const empty = await createIssue({ project: seed.project, title: "A load with nothing in it" });
  return { empty: empty.key, issue: seed.issue, project: seed.project };
}

/** Records the page's latest trusted press, as the record does, on the page's own clock. */
async function watchPresses(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const w = window as unknown as { __press?: number };
    window.addEventListener(
      "click",
      (event) => {
        if (event.isTrusted) w.__press = event.timeStamp;
      },
      true
    );
  });
}

test("each of today's eleven tabs, with data and with none, records a first screen drawn before the cap", async ({
  browser,
  browserName,
}) => {
  test.skip(browserName !== "chromium", "Element Timing is Chromium's");
  test.setTimeout(20 * 60_000);
  const seeded = await seedIssueWithSteps();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.addInitScript(() => {
    const entries: unknown[] = [];
    Object.assign(window, { observedElements: entries });
    new PerformanceObserver((list) => {
      entries.push(...list.getEntries().map((entry) => entry.toJSON()));
    }).observe({ buffered: true, type: "element" });
  });
  for (const [state, key] of [
    ["data", seeded.issue],
    ["none", seeded.empty],
  ] as const) {
    for (const tab of TABS) {
      await page.goto(`/issues/${key}/${tab}`);
      const { detail } = await recordAt(page, 0);
      const label = `${state} ${tab}`;
      if (label === "data conversation" && detail.first_screen_missing) {
        const evidence = await page.evaluate(() => {
          return {
            entries: (window as Window & { observedElements?: unknown[] }).observedElements,
            turns: [...document.querySelectorAll("[data-turn]")].slice(0, 4).map((turn) => ({
              turn: turn.getAttribute("data-turn"),
              top: turn.getBoundingClientRect().top,
            })),
            markers: [...document.querySelectorAll("[elementtiming]")].map((marker) => ({
              tag: marker.tagName,
              mark: marker.getAttribute("elementtiming"),
              rect: marker.getBoundingClientRect().toJSON(),
              display: getComputedStyle(marker).display,
              opacity: getComputedStyle(marker).opacity,
              length: marker.textContent?.length,
              turn: marker.closest("[data-turn]")?.getAttribute("data-turn"),
            })),
          };
        });
        console.log(`CONVERSATION-FIRST-SCREEN ${JSON.stringify(evidence)}`);
      }
      expect.soft(detail, label).toMatchObject({
        ended: "settled",
        first_screen_missing: false,
        first_screen_readable: true,
        issue_key: key,
        tab,
        trigger: "navigation",
        view: "issue",
      });
      expect.soft(detail.first_screen_ms, `${label}: first screen`).not.toBeNull();
      expect
        .soft(detail.total_bytes, `${label}: total`)
        .toBe(detail.json_bytes + detail.socket_bytes);
    }
  }
  await context.close();
});

test("with RUM off, presses start their loads, a document address records its tab, and the List and the new issue page record none", async ({
  browser,
  browserName,
}) => {
  test.skip(browserName !== "chromium", "Element Timing is Chromium's");
  test.setTimeout(15 * 60_000);
  const seeded = await seedIssueWithSteps();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await watchPresses(page);
  await page.setViewportSize({ height: 900, width: 1440 });

  // A press on a tab, on a page that read no RUM config.
  await page.goto(`/issues/${seeded.issue}/dashboard`);
  expect((await recordAt(page, 0)).detail).toMatchObject({
    tab: "dashboard",
    trigger: "navigation",
  });
  await page.locator("#issue-spec-tab").click();
  const pressed = await recordAt(page, 1);
  const press = await page.evaluate(() => (window as unknown as { __press?: number }).__press);
  expect(pressed.detail).toMatchObject({
    first_screen_missing: false,
    tab: "spec",
    trigger: "press",
  });
  expect(Math.abs(pressed.start - (press ?? Number.NaN))).toBeLessThanOrEqual(1);

  // The spec's own document address draws the Spec tab, and records it.
  const issue = await getIssue(seeded.issue);
  const spec = (issue.artifacts ?? []).find((artifact) => artifact.primary === true);
  expect(spec).toBeDefined();
  await page.goto(`/issues/${seeded.issue}/artifacts/${spec?.slug}`);
  await expect(page.locator("#issue-spec-tab")).toHaveAttribute("aria-selected", "true");
  expect((await recordAt(page, 0)).detail).toMatchObject({
    first_screen_missing: false,
    tab: "spec",
  });

  // A press on a List row opens its issue. The List records nothing, so the issue's record is the
  // page's first, and it starts at the press, not at the navigation that drew the List.
  await page.goto(`/projects/${seeded.project}`);
  await page.locator(`a[data-issue-link][href="/issues/${seeded.issue}"]`).click();
  const opened = await recordAt(page, 0);
  const rowPress = await page.evaluate(() => (window as unknown as { __press?: number }).__press);
  expect(opened.detail).toMatchObject({ issue_key: seeded.issue, trigger: "press", view: "issue" });
  expect(Math.abs(opened.start - (rowPress ?? Number.NaN))).toBeLessThanOrEqual(1);

  // The List records nothing; the Board records a press, and a load on reload. A record ends as
  // left the moment its view goes, so the press on Board, which takes the List down, would write
  // a record the List had started before the Board's own.
  await page.goto(`/projects/${seeded.project}`);
  await page.getByRole("button", { exact: true, name: "Board" }).click();
  expect((await recordAt(page, 0)).detail).toMatchObject({
    first_screen_missing: false,
    project: seeded.project,
    trigger: "press",
    view: "board",
  });
  expect(await recordCount(page)).toBe(1);
  await page.reload();
  expect((await recordAt(page, 0)).detail).toMatchObject({ trigger: "navigation", view: "board" });
  await context.close();

  // The new issue page draws no tab panel, so it records no tab's load. Leaving it for Settings
  // ends any record it had started as left, so one would be written by the time Settings draws.
  // The page leaves once the issue has answered and drawn, so a record that starts then is seen
  // too: its title names the issue only from that render.
  const outline = await asUser(browser, "alice");
  await withIssuePage(outline, "alice");
  const outlinePage = await outline.newPage();
  await outlinePage.setViewportSize({ height: 900, width: 1440 });
  await outlinePage.goto(`/issues/${seeded.issue}`);
  await expect(outlinePage.locator("[data-issue-page]")).toBeVisible();
  await expect(outlinePage).toHaveTitle(`${seeded.issue} · ${issue.title} · Dispatch`);
  await openRail(outlinePage);
  await outlinePage
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { exact: true, name: "Settings" })
    .click();
  await expect(outlinePage.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
  expect(await recordCount(outlinePage)).toBe(0);
  await outline.close();
});
