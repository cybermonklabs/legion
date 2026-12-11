/** @stack real times a trusted press of Details' control over a whole seeded issue, with the
 *  reads Details' opening sends to the real server and the rows their answers draw, on an
 *  explicitly selected single-worker Chromium project with no retries. */
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { installScheduledReadTracker } from "./act-read-attribution";
import { installActTiming } from "./act-timing";
import { seedWholeIssue } from "./issue-layout-seed";
import { gotoIssue, marginShell } from "./issue-page";
import {
  DETAILS_ACK_LIMIT_MS,
  type DetailsReading,
  judgeDetailsOpening,
  watchDetailsOpening,
} from "./issue-page-details-ack";
import {
  type DetailsAnswer,
  declareDetailsOpening,
  detailsBodyErrors,
} from "./issue-page-details-declarations";
import { withIssuePage } from "./issue-page-option";
import { type ProcessRestartReceipt, restartProcesses, restoreProcesses } from "./process-control";
import { type Browser, devices, expect, type TestInfo, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

/** The two sizes a press is timed at, each at its CPU rate. */
const TIMING_VARIANTS = [
  {
    device: "Desktop Chrome",
    rate: 2,
    size: { height: 900, width: 1440 },
    title: "Desktop Chrome 1440x900 CPU2",
  },
  {
    device: "iPhone 13",
    rate: 4,
    size: { height: 844, width: 390 },
    title: "iPhone13 390x844 CPU4",
  },
] as const;

type TimingVariant = (typeof TIMING_VARIANTS)[number];

/** How long the history may take to draw its entries after the press before the run fails. */
const HISTORY_DRAWN_MS = 30_000;

/** How long the row waits for the press's Event Timing entry, which the browser records for no
 *  interaction under 16 ms. */
const ACKNOWLEDGED_MS = 2_000;

/**
 * One run of a press of Details on the Plan view of a whole seeded issue, at `variant`'s size and
 * CPU rate: the page loads and goes quiet with Details shut, the watch is armed
 * (`watchDetailsOpening`), Details' control is clicked as a reader clicks it, and the run waits,
 * inside the page, for the history to draw its entries, then for every read of the opening to
 * answer and the page to go quiet. The reading (`judgeDetailsOpening`) and the record it was read
 * from are attached as JSON whatever the run found, and the run fails on any limit it passed.
 */
async function pressDetails(
  browser: Browser,
  variant: TimingVariant,
  testInfo: TestInfo
): Promise<void> {
  test.setTimeout(180_000);
  const seeded = await seedWholeIssue();
  const context = await asUser(browser, "alice", {
    ...devices[variant.device],
    viewport: variant.size,
  });
  const run = `${variant.size.width}-cpu${variant.rate}-run${testInfo.repeatEachIndex + 1}`;
  let restarts: readonly ProcessRestartReceipt[] = [];
  let prepressGitHub:
    | (DetailsAnswer & {
        readonly sentAt: number;
        readonly answeredAt: number;
        readonly rawBody: string;
      })
    | undefined;
  try {
    await withIssuePage(context, "alice");
    // Final setup is complete. No seed or fake write may follow this process replacement.
    try {
      restarts = await restartProcesses();
      const path = `/api/github/rest/repos/${seeded.repository}/pulls/11`;
      const sentAt = Date.now();
      const response = await context.request.get(path);
      const rawBody = await response.text();
      prepressGitHub = {
        path,
        sentAt,
        answeredAt: Date.now(),
        status: response.status(),
        rawBody,
        body: null,
      };
      prepressGitHub = { ...prepressGitHub, body: JSON.parse(rawBody) as unknown };
      expect(prepressGitHub.status, "fresh process's real Details repository route").toBe(503);
      expect(prepressGitHub.body).toMatchObject({ code: "GITHUB_TOKEN_UNAVAILABLE" });
    } finally {
      await testInfo.attach(`details-setup-${run}.json`, {
        body: JSON.stringify({ repository: seeded.repository, restarts, prepressGitHub }, null, 2),
        contentType: "application/json",
      });
    }
    const page = await context.newPage();
    // One script body guarantees timing captures native timers before attribution wraps them.
    await page.addInitScript({
      content: `(${installActTiming.toString()})();\n(${installScheduledReadTracker.toString()})();`,
    });
    const answers: Promise<DetailsAnswer>[] = [];
    page.on("requestfinished", (request) => {
      const url = new URL(request.url());
      if (request.method() !== "GET" || !url.pathname.startsWith("/api/")) return;
      answers.push(
        (async () => {
          const response = await request.response();
          const path = `${url.pathname}${url.search}`;
          if (response === null) return { path, status: 0, body: null, failure: "no response" };
          try {
            return { path, status: response.status(), body: (await response.json()) as unknown };
          } catch (error) {
            return { path, status: response.status(), body: null, failure: String(error) };
          }
        })()
      );
    });
    const cpu = await context.newCDPSession(page);
    await cpu.send("Emulation.setCPUThrottlingRate", { rate: variant.rate });
    try {
      const traffic = watchApiRequests(page);
      await gotoIssue(page, presetPath(seeded.key, "plan"));
      await expectLoadSettled(traffic);
      await expect(page.locator("[data-plan-body] [data-node-row]").first()).toBeVisible();
      await expect(marginShell(page), "Details is open before the press").toBeHidden();
      const control = page.getByTestId("issue-details-control");
      await expect(control).toHaveAttribute("aria-expanded", "false");
      const before = new Set(traffic.requests.map((request) => request.path));
      const initialAnswers = await Promise.all(answers);
      const initialResources = await page.evaluate(() =>
        performance.getEntriesByType("resource").map((entry) => {
          const resource = entry as PerformanceResourceTiming;
          const url = new URL(resource.name);
          return {
            initiator: resource.initiatorType,
            raw: resource.toJSON(),
            path: url.origin === location.origin ? `${url.pathname}${url.search}` : url.href,
            startTime: resource.startTime,
            responseEnd: resource.responseEnd,
          };
        })
      );
      const declaration = declareDetailsOpening(seeded, initialAnswers, initialResources);
      const answerStart = answers.length;
      const probe = await watchDetailsOpening(page, declaration);
      let reading: DetailsReading | undefined;
      try {
        await control.click();
        await probe.evaluate((watch, ms) => watch.acknowledged(ms), ACKNOWLEDGED_MS);
        const drawn = await probe.evaluate((watch, ms) => watch.drawn(ms), HISTORY_DRAWN_MS);
        expect(drawn, "Details drew no history entries after the press").toBe(true);
        // The reads chained on an answer are sent from that answer's rows, so every read of the
        // opening has been sent and answered once nothing has been in flight for the quiet window.
        await expectLoadSettled(traffic);
      } finally {
        try {
          // Read whatever the run reached, a run that failed on its way included.
          const record = await probe.evaluate((watch) => watch.read());
          reading = judgeDetailsOpening(record, before);
          const openingAnswers = await Promise.all(answers.slice(answerStart));
          const bodyErrors = detailsBodyErrors(seeded, openingAnswers);
          const ambiguityErrors = record.targets
            .filter(
              (target) =>
                target.id.startsWith("history:") &&
                target.matches.filter((match) => match.holdsWords).length > 1
            )
            .map((target) => `History target needs occurrence-specific declarations: ${target.id}`);
          reading = { ...reading, errors: [...reading.errors, ...bodyErrors, ...ambiguityErrors] };
          const reported = {
            restarts,
            prepressGitHub,
            rate: variant.rate,
            reading,
            record,
            size: variant.size,
            initialAnswers,
            initialResources,
            openingAnswers,
            fixture: {
              repository: seeded.repository,
              pinnedEvent: seeded.pinnedEvent,
              handoffs: seeded.handoffs,
            },
          };
          await testInfo.attach(`details-ack-${run}.json`, {
            body: JSON.stringify(reported, null, 2),
            contentType: "application/json",
          });
        } finally {
          await probe.evaluate((watch) => watch.stop());
          await probe.dispose();
        }
      }
      expect(
        reading?.errors,
        `a press of Details at ${variant.title} passed a ${DETAILS_ACK_LIMIT_MS} ms limit`
      ).toEqual([]);
    } finally {
      await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
      await cpu.detach();
    }
  } finally {
    try {
      await context.close();
    } finally {
      await restoreProcesses();
    }
  }
}

for (const variant of TIMING_VARIANTS) {
  // SLOW(>=2s): one whole seeded issue, its Plan view loaded and quiet at the variant's size and
  // CPU rate, then one trusted press of Details timed until every read of the opening answered.
  test(`a press of Details paints Details open with its history busy, sends each read and draws each answer within ${DETAILS_ACK_LIMIT_MS} ms: ${variant.title}`, async ({
    browser,
  }, testInfo) => {
    await pressDetails(browser, variant, testInfo);
  });
}
