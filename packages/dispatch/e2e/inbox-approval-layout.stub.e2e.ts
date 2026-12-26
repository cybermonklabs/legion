/** @stack stub
 *  Resizing the Inbox's opened approval on the layout stress seed must not raise a window error.
 *  The row runs against its recording
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"); re-record after a change to the
 *  stress layer or to what the page reads: `bun run e2e:stub:record -- inbox-approval-layout.stub`. */
import { expect, type Page } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";
import { expectPinnedFaces, pinFontFaces } from "./layout-check";
import type { LayoutSeed } from "./layout-routes";
import { seedLayoutStress } from "./layout-seed";
import { answerIssueReadMarks, routeLayoutSockets } from "./layout-sockets";
import { inboxApprovalDrawn } from "./review-routes";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    request: "GET //127.0.0.1/api/v1/artifacts/5117bf5a-c3f0-4635-ab8a-46268901138c/blocks",
    row: "a resize of an opened approval raises no window error, at 360 and 1440 px",
  },
  {
    project: "stub",
    request:
      "GET //127.0.0.1/api/v1/issues/CORE-1/asks?document=5117bf5a-c3f0-4635-ab8a-46268901138c&include_issue_open=1&state=all",
    row: "a resize of an opened approval raises no window error, at 360 and 1440 px",
  },
  {
    project: "stub",
    request:
      "GET //127.0.0.1/api/v1/reference-reads?read=%2Fapi%2Fv1%2Fissues%2FINFRA-5206%2Fsummary",
    row: "a resize of an opened approval raises no window error, at 360 and 1440 px",
  }
);

const test = stubbed(() => seedLayoutStress({ boundMs: expectTimeout }));

test.use({ abortsUnanswered });

test.use({ locale: "en-US", timezoneId: "UTC" });

async function openApproval(page: Page, scene: LayoutSeed, width: number): Promise<void> {
  await page.clock.setFixedTime(new Date(Date.parse(scene.seededAt) + 60_000));
  await page.setViewportSize({ height: 900, width });
  await pinFontFaces(page);
  await page.goto("/");
  await expectPinnedFaces(page);
  const row = page.locator(`[data-inbox-row="${scene.inboxApproval}"]`).first();
  await expect(row).toBeVisible();
  await page.evaluate(() => {
    window.addEventListener("error", (event) => {
      const root = document.documentElement;
      const seen = root.getAttribute("data-window-errors");
      root.setAttribute(
        "data-window-errors",
        `${seen === null ? "" : `${seen}\n`}${event.message}`
      );
    });
  });
  await row.locator("time").first().click();
  await expect(inboxApprovalDrawn(page).first()).toBeVisible();
}

async function framesDrawn(page: Page, count: number): Promise<void> {
  await page.evaluate((left) => {
    const { promise, resolve } = Promise.withResolvers<void>();
    let remaining = left;
    const step = () => {
      remaining -= 1;
      if (remaining <= 0) resolve();
      else requestAnimationFrame(step);
    };
    requestAnimationFrame(step);
    return promise;
  }, count);
}

const BOX = "[data-approval-held]";

async function heightsResized(
  page: Page,
  widths: readonly number[]
): Promise<{ column: number[]; window: number[] }> {
  const box = page.locator(BOX);
  const window = [await box.evaluate((held) => held.getBoundingClientRect().height)];
  for (const width of widths) {
    await page.setViewportSize({ height: 900, width });
    await framesDrawn(page, 10);
    window.push(await box.evaluate((held) => held.getBoundingClientRect().height));
  }
  const column = [window.at(-1) ?? 0];
  for (const narrowed of [true, false]) {
    await box.evaluate((held, narrow) => {
      const parent = held.parentElement;
      if (parent === null) throw new Error("the box has no column");
      parent.style.width = narrow ? `${parent.getBoundingClientRect().width * 0.7}px` : "";
    }, narrowed);
    await framesDrawn(page, 10);
    column.push(await box.evaluate((held) => held.getBoundingClientRect().height));
  }
  return { column, window };
}

const PHASES = [
  { open: 360, resized: [420, 360] },
  { open: 1440, resized: [1920, 1440] },
] as const;

test("a resize of an opened approval raises no window error, at 360 and 1440 px", async ({
  page,
  scene,
}, testInfo) => {
  const keep = await routeLayoutSockets(page, testInfo);
  await answerIssueReadMarks(page);
  try {
    const found: string[] = [];
    for (const { open, resized } of PHASES) {
      await openApproval(page, scene, open);

      const heights = await heightsResized(page, resized);
      const errors = await page.locator("html").getAttribute("data-window-errors");
      for (const [step, read] of Object.entries(heights)) {
        if (new Set(read.map(Math.round)).size === 1) {
          found.push(
            `at ${open} px, the ${step} step read nothing: the box drew ${Math.round(read[0] ?? 0)}px throughout it, so no floor was let go`
          );
        }
      }
      if (errors !== null) found.push(`at ${open} px, window error events: ${errors}`);
    }
    expect(found, "a resize changed no box height or raised a window error").toEqual([]);
  } finally {
    keep();
  }
});
