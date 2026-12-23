/** @stack stub
 *  The Inbox's reading of an open approval on the layout layer's stress seed
 *  (`e2e/layout-seed.ts`), read for one fact the layout rule's own rows
 *  (`e2e/layout-rule.stub.e2e.ts`) do not read: from the moment the reader opens the approval
 *  until its document's text is drawn, the pane's content never grows shorter, so nothing
 *  above a reader's place in it moves (point 6 of "Layout" in `web/src/AGENTS.md`). The row
 *  reads what the page draws from its answers, so it runs against its recording
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"); re-record after a change to the
 *  stress layer or to what the page reads: `bun run e2e:stub:record -- inbox-approval-layout.stub`. */
import { expect, type Page } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";
import { expectPinnedFaces, pinFontFaces } from "./layout-check";
import type { LayoutSeed } from "./layout-routes";
import { seedLayoutStress } from "./layout-seed";
import { answerIssueReadMarks, routeLayoutSockets } from "./layout-sockets";
import { inboxApprovalDrawn } from "./review-routes";
import { stubbed } from "./stub/stub-test";

const test = stubbed(() => seedLayoutStress({ boundMs: expectTimeout }));

test.use({ locale: "en-US", timezoneId: "UTC" });

interface Frame {
  readonly content: number;
  readonly drawn: boolean;
  readonly question: number;
}

const FRAMES_AFTER_DRAWN = 30;

async function framesOfOpening(page: Page, scene: LayoutSeed, width: number): Promise<Frame[]> {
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
  const opening = page.evaluate((after) => {
    const { promise, resolve } = Promise.withResolvers<Frame[]>();
    const frames: Frame[] = [];
    let drawnFrames = 0;
    const read = () => {
      const question = document.querySelector('[data-testid="pane-approval-question"]');
      const content = question
        ?.closest('[data-testid="inbox-pane-scroller"]')
        ?.firstElementChild?.getBoundingClientRect().height;
      if (question !== null && content !== undefined) {
        const text = question
          .closest('[data-testid="inbox-pane"]')
          ?.querySelector('article[aria-label="Document"]')?.textContent;
        const drawn = (text ?? "").trim() !== "";
        frames.push({ content, drawn, question: question.getBoundingClientRect().height });
        if (drawn) drawnFrames += 1;
      }
      if (drawnFrames < after) requestAnimationFrame(read);
      else resolve(frames);
    };
    requestAnimationFrame(read);
    return promise;
  }, FRAMES_AFTER_DRAWN);
  await row.locator("time").first().click();
  await expect(inboxApprovalDrawn(page).first()).toBeVisible();
  return opening;
}

function drops(frames: readonly Frame[]): string[] {
  let tallest = 0;
  return frames.flatMap((frame, at) => {
    const dropped = frame.content < tallest - 0.5;
    tallest = Math.max(tallest, frame.content);
    return dropped
      ? [`frame ${at}: ${Math.round(frame.content)}px after ${Math.round(tallest)}px`]
      : [];
  });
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

test("an opened approval's pane never grows shorter from its skeleton to its document's text, and a resize of it raises no window error, at 360 and 1440 px", async ({
  page,
  scene,
}, testInfo) => {
  const keep = await routeLayoutSockets(page, testInfo);
  await answerIssueReadMarks(page);
  try {
    const found: string[] = [];
    for (const { open, resized } of PHASES) {
      const opening = await framesOfOpening(page, scene, open);
      const first = opening[0];
      const last = opening.at(-1);
      const least = Math.min(...opening.map((frame) => frame.content));
      console.log(
        `LAYOUT inbox approval at ${open}: ${opening.length} frames, first ${Math.round(first?.content ?? 0)}px, least ${Math.round(least)}px, drawn ${Math.round(last?.content ?? 0)}px, question ${[...new Set(opening.map((frame) => Math.round(frame.question)))].join("/")}px`
      );
      found.push(...drops(opening).map((drop) => `at ${open} px, ${drop}`));
      const moved = new Set(opening.map((frame) => Math.round(frame.question))).size > 1;
      if (moved) found.push(`at ${open} px, the question's height changed`);

      const heights = await heightsResized(page, resized);
      // Read before the next phase opens a new document, which takes the record with it.
      const errors = await page.locator("html").getAttribute("data-window-errors");
      console.log(
        `LAYOUT inbox approval at ${open} resized to ${resized.join(", ")}: box ${heights.window.map(Math.round).join("/")}px, its column narrowed and let go ${heights.column.map(Math.round).join("/")}px, window errors ${JSON.stringify(errors)}`
      );
      for (const [step, read] of Object.entries(heights)) {
        if (new Set(read.map(Math.round)).size === 1) {
          found.push(
            `at ${open} px, the ${step} step read nothing: the box drew ${Math.round(read[0] ?? 0)}px throughout it, so no floor was let go`
          );
        }
      }
      if (errors !== null) found.push(`at ${open} px, window error events: ${errors}`);
    }
    expect(
      found,
      "the pane's content grew shorter, the question moved, a resize read nothing, or a resize raised a window error"
    ).toEqual([]);
  } finally {
    keep();
  }
});
