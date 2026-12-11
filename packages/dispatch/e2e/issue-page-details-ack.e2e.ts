/** @stack real times a trusted press of Details' control over a whole seeded issue, with the
 *  reads Details' opening sends to the real server and the rows their answers draw, on an
 *  explicitly selected single-worker Chromium project with no retries. */
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { ANSWER_LINES } from "../web/src/features/issue-page/page-words";
import { seedWholeIssue } from "./issue-layout-seed";
import { gotoIssue, marginShell } from "./issue-page";
import {
  DETAILS_ACK_LIMIT_MS,
  type DetailsReading,
  judgeDetailsOpening,
  watchDetailsOpening,
} from "./issue-page-details-ack";
import { withIssuePage } from "./issue-page-option";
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
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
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
      // Every read of the page's load: a request to one of these paths after the press is a
      // refetch or a timer's, not a read the opening sends.
      const before = new Set(traffic.requests.map((request) => request.path));
      const probe = await watchDetailsOpening(page, ANSWER_LINES.loading_history);
      const run = `${variant.size.width}-cpu${variant.rate}-run${testInfo.repeatEachIndex + 1}`;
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
          const reported = { rate: variant.rate, reading, record, size: variant.size };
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
    await context.close();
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
