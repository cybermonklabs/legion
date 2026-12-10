/** @stack real measures trusted view switches over the real issue's documents and API reads,
 *  on an explicitly selected single-worker Chromium runner with no retries. */
import { type Browser, devices, type Page, type TestInfo } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { ANSWER_LINES, PRESET_NAMES } from "../web/src/features/issue-page/page-words";
import { nextFrames } from "./frames";
import { seedWholeIssue, type WholeIssueSeed } from "./issue-layout-seed";
import { gotoIssue, presetChooser, presetMenuItem, presetToggle } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { TIMED_VIEWS, viewRows, watchViewAcknowledgment } from "./issue-page-view-ack";
import { expect, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

const TIMING_VARIANTS = [
  {
    title: "Desktop Chrome 1440x900 CPU2",
    device: "Desktop Chrome",
    size: { height: 900, width: 1440 },
    rate: 2,
    phone: false,
  },
  {
    title: "iPhone13 390x844 CPU4",
    device: "iPhone 13",
    size: { height: 844, width: 390 },
    rate: 4,
    phone: true,
  },
] as const;

type TimingVariant = (typeof TIMING_VARIANTS)[number];

async function withVariant(
  browser: Browser,
  variant: TimingVariant,
  body: (page: Page, seeded: WholeIssueSeed) => Promise<void>
): Promise<void> {
  const seeded = await seedWholeIssue();
  const context = await asUser(browser, "alice", {
    ...devices[variant.device],
    viewport: variant.size,
  });
  try {
    await withIssuePage(context, "alice");
    await body(await context.newPage(), seeded);
  } finally {
    await context.close();
  }
}

// The acknowledgment is the largest Event Timing `startTime + duration` of the trusted click's
// interaction, minus the click's `timeStamp`. Frame samples show that the selected control and
// the loading line stood in that frame before the destination was drawn.
async function checkViewSwitch(
  browser: Browser,
  variant: TimingVariant,
  testInfo: TestInfo
): Promise<void> {
  test.setTimeout(180_000);
  const { phone, size, rate } = variant;
  await withVariant(browser, variant, async (page, seeded) => {
    await page.setViewportSize(size);
    const cpu = await page.context().newCDPSession(page);
    await cpu.send("Emulation.setCPUThrottlingRate", { rate });
    try {
      for (const preset of TIMED_VIEWS) {
        const target = page.locator(`[data-${preset}-body]`);
        const rows = target.locator("[data-node-row]");
        const traffic = watchApiRequests(page);
        await gotoIssue(page, presetPath(seeded.key, preset));
        await expectLoadSettled(traffic);
        await expect.poll(() => rows.count()).toBeGreaterThan(0);
        // A phone choice returns the focus to its chooser. Read the initial view in that same
        // state, so rows that close their body on focus leaving are compared like for like.
        if (phone) {
          await presetChooser(page).click();
          await page.keyboard.press("Escape");
          await expect(presetChooser(page)).toBeFocused();
        }
        await nextFrames(page);
        const expected = await viewRows(page, preset);
        expect(expected.length, `${preset} has no real rows to compare`).toBeGreaterThan(0);
        expect(expected.filter((row) => row.stop === 0)).toHaveLength(1);

        const planTraffic = watchApiRequests(page);
        await gotoIssue(page, presetPath(seeded.key, "plan"));
        await expectLoadSettled(planTraffic);
        await expect(page.locator("[data-plan-body] [data-node-row]").first()).toBeVisible();
        await expect(page.locator('[data-plan-body] [data-node-row][tabindex="0"]')).toBeFocused();
        if (phone) await presetChooser(page).click();
        const control = phone ? presetMenuItem(page, preset) : presetToggle(page, preset);
        const probe = await watchViewAcknowledgment(page, preset);
        try {
          await control.click();
          await probe.evaluate((watch) => watch.acknowledged(200));
          await expect(page).toHaveURL(presetPath(seeded.key, preset));
          await expect.poll(() => viewRows(page, preset)).toEqual(expected);
          if (phone) await expect(presetChooser(page)).toBeFocused();
          else await expect(target.locator('[data-node-row][tabindex="0"]')).toBeFocused();
          // The watch's record is final: its paint, the URL, the rows and the focus all settled.
          const read = await probe.evaluate((watch) => watch.read());
          expect(read.click?.isTrusted, "the switch has no trusted click").toBe(true);
          if (typeof read.acknowledgment === "number") {
            expect(
              read.acknowledgment,
              `${preset} current control and loading place did not paint within 200 ms`
            ).toBeLessThanOrEqual(200);
          } else {
            expect(read.acknowledgment).toBe("below 16 ms");
          }
          expect(read.acknowledgmentFrame?.current).toBe(PRESET_NAMES[preset]);
          expect(read.acknowledgmentFrame?.loading).toBe(
            `${PRESET_NAMES[preset]} · ${ANSWER_LINES.loading_view}`
          );
          expect(
            read.acknowledgmentFrame?.targetDrawn,
            "the target was drawn in the acknowledgment frame"
          ).toBe(false);
          if (read.event !== null) {
            expect(
              read.event.interactionId,
              "the click is not a native interaction"
            ).toBeGreaterThan(0);
            expect(
              Math.abs(read.event.startTime - (read.click?.timeStamp ?? Number.POSITIVE_INFINITY))
            ).toBeLessThanOrEqual(1);
            expect(read.event.duration).toBeLessThanOrEqual(200);
          }
          expect(
            read.mounted ?? 0,
            "destination content committed before the acknowledgment frame"
          ).toBeGreaterThan(
            read.acknowledgmentAt ?? read.acknowledgmentFrame?.at ?? Number.POSITIVE_INFINITY
          );
        } finally {
          try {
            const reading = await probe.evaluate((watch) => watch.read());
            await testInfo.attach(`view-ack-${size.width}-cpu${rate}-${preset}.json`, {
              body: JSON.stringify({ rate, reading, size, expected }, null, 2),
              contentType: "application/json",
            });
          } finally {
            await probe.evaluate((watch) => watch.stop());
            await probe.dispose();
          }
        }

        // Actual browser history, not a second click on the same toggle.
        await page.goBack();
        await expect(page).toHaveURL(presetPath(seeded.key, "plan"));
        await expect(page.locator("[data-plan-body] [data-node-row]").first()).toBeVisible();
        await page.goForward();
        await expect(page).toHaveURL(presetPath(seeded.key, preset));
        await expect
          .poll(async () => (await viewRows(page, preset)).map((row) => row.id))
          .toEqual(expected.map((row) => row.id));
      }
    } finally {
      await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
      await cpu.detach();
    }
  });
}

for (const variant of TIMING_VARIANTS) {
  // SLOW(>=2s): one real issue, three view switches, exact final rows and Back/Forward at the
  // case's named viewport and CPU rate, with native click and acknowledgment-frame evidence.
  test(`view switches paint their current control and loading place before mounting the destination: ${variant.title}`, async ({
    browser,
  }, testInfo) => {
    await checkViewSwitch(browser, variant, testInfo);
  });
}
