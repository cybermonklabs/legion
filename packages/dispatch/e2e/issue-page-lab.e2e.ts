/*
 * Scratch, never committed: the Conversation rows of t-measure-lab's lab (branch
 * INFRA-5939/measure-lab at 1a8c84a3, e2e/issue-page-load.e2e.ts and e2e/page-reads.ts) on the seed
 * of INFRA-1196's workload, run at #12990's merge base and at its head. Rows 1, 3, 4 and 7 as the lab
 * writes them, for the Conversation view; and the plan's Conversation acts (t-conversation-pages,
 * "Row 4's older-page act and Row 7's anchoring case"): scrolled to the oldest drawn thread until
 * the older page draws, with its three limits of 200 ms, and the thread in view kept at its place.
 */
import { type Browser, expect, type Page, type TestInfo, test } from "@playwright/test";

import { baseUrl } from "./api";
import {
  type FirstLoadPlan,
  judgeReading,
  LOADS,
  PRESS_BOUND_MS,
  type PageReading,
  readFirstLoad,
} from "./page-reads";
import { SEED_READER, seedIssue1196Workload, seedProjectInfraShape } from "./page-reads-seed";
import { resetDatabase } from "./reset";
import { signIn } from "./users";

let workload: { key: string };
let shape: { project: string; issueKey: string };

test.beforeAll(async () => {
  test.setTimeout(1_800_000);
  const started = Date.now();
  await resetDatabase();
  shape = await seedProjectInfraShape();
  workload = await seedIssue1196Workload(shape.project);
  console.log(`LAB seeds written in ${Math.round((Date.now() - started) / 1000)} s`);
});

function cpuRateOf(testInfo: TestInfo): number {
  const { metadata } = testInfo.project;
  return typeof metadata === "object" &&
    metadata !== null &&
    "cpuRate" in metadata &&
    typeof metadata.cpuRate === "number"
    ? metadata.cpuRate
    : 1;
}

function widthOf(testInfo: TestInfo): number {
  return testInfo.project.use.viewport?.width ?? 1440;
}

function contextOf(browser: Browser, testInfo: TestInfo) {
  return async () => {
    const context = await browser.newContext(testInfo.project.use);
    await signIn(context, SEED_READER);
    return context;
  };
}

function report(reading: PageReading): void {
  const judged = judgeReading(reading, { held: true, timesAdvisory: false });
  console.log(judged.line);
  expect
    .soft(judged.fails, `${judged.line} broke ${judged.broken.join(", ") || "no bound"}`)
    .toBe(false);
}

function issueUrl(tab: "dashboard" | "conversation"): string {
  return new URL(`/issues/${workload.key}/${tab}`, baseUrl).toString();
}

function planOf(browser: Browser, testInfo: TestInfo): FirstLoadPlan {
  return {
    cpuRate: cpuRateOf(testInfo),
    kind: "issue",
    newContext: contextOf(browser, testInfo),
    placeholders: [
      [workload.key, "{key}"],
      [shape.project, "{project}"],
    ],
    url: issueUrl("conversation"),
    view: "conversation",
    width: widthOf(testInfo),
  };
}

async function pressConversation(page: Page): Promise<void> {
  await page.getByRole("tab", { exact: true, name: "Conversation" }).click();
}

function holding(held: RegExp, ms: number) {
  return async (page: Page) => {
    await page.route(
      (url) => held.test(url.pathname),
      async (route) => {
        const { promise, resolve } = Promise.withResolvers<void>();
        setTimeout(resolve, ms);
        await promise;
        await route.continue();
      }
    );
  };
}

test("Row 1, 3, 4 and 7 for Conversation: its first load and its press, bytes, first screen, press, shift and late answers", async ({
  browser,
}, testInfo) => {
  test.setTimeout(3_600_000);
  const plan = planOf(browser, testInfo);
  report(await readFirstLoad(plan, testInfo.outputDir));
  report(
    await readFirstLoad(
      { ...plan, press: pressConversation, url: issueUrl("dashboard"), view: "conversation-press" },
      testInfo.outputDir
    )
  );
  report(
    await readFirstLoad(
      {
        ...plan,
        prepare: holding(/\.(woff2?|ttf|otf)$/, 3_000),
        view: "conversation-font-late",
      },
      testInfo.outputDir
    )
  );
  report(
    await readFirstLoad(
      {
        ...plan,
        press: pressConversation,
        pressDuringLoad: true,
        url: issueUrl("dashboard"),
        view: "conversation-press-loading",
      },
      testInfo.outputDir
    )
  );
  report(
    await readFirstLoad(
      {
        ...plan,
        prepare: holding(
          /\/api\/v1\/(issues\/[^/]+\/(results|coverage|decisions|references|events|messages)|reference-targets)/,
          3_000
        ),
        view: "conversation-late-answer",
      },
      testInfo.outputDir
    )
  );
});

interface OlderPageRecord {
  edgeAt?: number;
  statusAt?: number;
  drawnAt?: number;
  readStart?: number;
  answerEnd?: number;
  anchorBefore?: number;
  anchorAfter?: number;
  before?: number;
  after?: number;
}

declare global {
  interface Window {
    __olderPage?: OlderPageRecord;
  }
}

function ranked(values: readonly (number | null)[], rank: number): number | null {
  const sorted = [...values].sort(
    (a, b) => (a ?? Number.POSITIVE_INFINITY) - (b ?? Number.POSITIVE_INFINITY)
  );
  return sorted[rank - 1] ?? null;
}

test("Row 4 and 7 for Conversation's older page: scrolled to the oldest drawn thread, the page shows it took the act, starts the read and draws the answer within 200 ms each, and the thread in view keeps its place", async ({
  browser,
}, testInfo) => {
  test.setTimeout(1_800_000);
  const loads: OlderPageRecord[] = [];
  for (let load = 0; load < LOADS; load += 1) {
    const context = await contextOf(browser, testInfo)();
    try {
      const page = await context.newPage();
      const cdp = await context.newCDPSession(page);
      await cdp.send("Emulation.setCPUThrottlingRate", { rate: cpuRateOf(testInfo) });
      await page.goto(issueUrl("conversation"));
      await expect(
        page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li").first()
      ).toBeVisible({ timeout: 30_000 });
      await page.waitForLoadState("networkidle");
      const edge = page.getByRole("button", { name: "Load older conversations" });
      if ((await edge.count()) === 0) {
        console.log(
          "LAB older-page: this build draws no older-page control: Conversation read every thread on its load"
        );
        return;
      }
      await page.evaluate(() => {
        const record: OlderPageRecord = {};
        window.__olderPage = record;
        const list = document.querySelector('ol[aria-label="Conversation turns"]');
        const button = Array.from(document.querySelectorAll("button")).find(
          (candidate) => candidate.textContent?.trim() === "Load older conversations"
        );
        const edgeBox = button?.parentElement;
        if (list === null || edgeBox === undefined || edgeBox === null) return;
        let anchor: Element | null = null;
        new IntersectionObserver((entries, observer) => {
          const seen = entries.find((entry) => entry.isIntersecting);
          if (seen === undefined || record.edgeAt !== undefined) return;
          record.edgeAt = seen.time;
          record.before = list.childElementCount;
          anchor = list.lastElementChild;
          record.anchorBefore = anchor?.getBoundingClientRect().top;
          observer.disconnect();
        }).observe(edgeBox);
        new MutationObserver(() => {
          if (record.edgeAt === undefined || record.statusAt !== undefined) return;
          if (edgeBox.querySelector('[role="status"]') !== null) {
            requestAnimationFrame((frame) => {
              record.statusAt ??= frame;
            });
          }
        }).observe(edgeBox, { childList: true, subtree: true });
        const listObserver = new MutationObserver(() => {
          if (record.before === undefined || list.childElementCount <= record.before) return;
          listObserver.disconnect();
          requestAnimationFrame((frame) => {
            record.drawnAt = frame;
            record.after = list.childElementCount;
            record.anchorAfter = anchor?.getBoundingClientRect().top;
          });
        });
        listObserver.observe(list, { childList: true });
      });
      const installedAt = await page.evaluate(() => performance.now());
      await edge.evaluate((button) => button.parentElement?.scrollIntoView({ block: "end" }));
      try {
        await page.waitForFunction(() => window.__olderPage?.drawnAt !== undefined, undefined, {
          polling: 100,
          timeout: 30_000,
        });
      } catch (error) {
        const stalled = await page.evaluate((installed) => {
          const list = document.querySelector('ol[aria-label="Conversation turns"]');
          const button = Array.from(document.querySelectorAll("button")).find(
            (candidate) => candidate.textContent?.trim() === "Load older conversations"
          );
          const box = button?.parentElement?.getBoundingClientRect();
          return {
            button: button === undefined ? "gone" : button.disabled ? "disabled" : "enabled",
            edge: box === undefined ? null : { bottom: box.bottom, top: box.top },
            installed,
            reads: performance
              .getEntriesByType("resource")
              .filter((entry) => entry.name.includes("before="))
              .map((entry) => ({
                end: Math.round((entry as PerformanceResourceTiming).responseEnd),
                kind: entry.name.includes("/asks?") ? "asks" : "comments",
                start: Math.round(entry.startTime),
              })),
            record: window.__olderPage,
            status: button?.parentElement?.querySelector('[role="status"], [role="alert"]')?.textContent ?? null,
            turns: list?.childElementCount ?? null,
            viewport: { height: window.innerHeight, scrollY: window.scrollY },
          };
        }, installedAt);
        console.log(`LAB older-page stalled load ${load + 1}: ${JSON.stringify(stalled)}`);
        throw error;
      }
      const record = await page.evaluate(() => {
        const result = { ...(window.__olderPage ?? {}) };
        const edgeAt = result.edgeAt ?? 0;
        const read = performance
          .getEntriesByType("resource")
          .filter((entry) => entry.name.includes("before=") && entry.startTime >= edgeAt - 1)
          .map((entry) => entry as PerformanceResourceTiming)
          .sort((a, b) => a.startTime - b.startTime)[0];
        result.readStart = read?.startTime;
        result.answerEnd = read?.responseEnd;
        return result;
      });
      loads.push(record);
      console.log(`LAB older-page load ${load + 1}: ${JSON.stringify(record)}`);
    } finally {
      await context.close();
    }
  }
  const of = (figure: (record: OlderPageRecord) => number | null) =>
    ranked(loads.map(figure), 4);
  const control = of((record) =>
    record.statusAt === undefined || record.edgeAt === undefined
      ? null
      : record.statusAt - record.edgeAt
  );
  const readStarts = of((record) =>
    record.readStart === undefined || record.edgeAt === undefined
      ? null
      : record.readStart - record.edgeAt
  );
  const drawn = of((record) =>
    record.drawnAt === undefined || record.answerEnd === undefined
      ? null
      : record.drawnAt - record.answerEnd
  );
  const moved = of((record) =>
    record.anchorAfter === undefined || record.anchorBefore === undefined
      ? null
      : Math.abs(record.anchorAfter - record.anchorBefore)
  );
  const shown = (value: number | null) => (value === null ? "none" : String(Math.round(value)));
  console.log(
    `page-reads view=conversation-older-page width=${widthOf(testInfo)} control_ms=${shown(control)} read_start_ms=${shown(readStarts)} drawn_after_answer_ms=${shown(drawn)} anchor_moved_px=${shown(moved)}`
  );
  expect.soft(control ?? Number.POSITIVE_INFINITY, "the control shows it took the act").toBeLessThanOrEqual(PRESS_BOUND_MS);
  expect.soft(readStarts ?? Number.POSITIVE_INFINITY, "the read starts").toBeLessThanOrEqual(PRESS_BOUND_MS);
  expect.soft(drawn ?? Number.POSITIVE_INFINITY, "the answer is drawn").toBeLessThanOrEqual(PRESS_BOUND_MS);
  expect.soft(moved ?? Number.POSITIVE_INFINITY, "the thread in view keeps its place").toBeLessThanOrEqual(1);
});
