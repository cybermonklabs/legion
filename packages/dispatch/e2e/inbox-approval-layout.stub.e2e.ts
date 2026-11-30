/** The Inbox's reading of an open approval on the layout layer's stress seed (`e2e/layout-seed.ts`),
 *  read for one fact the layout rule's own rows (`e2e/layout-rule.stub.e2e.ts`) do not read: from
 *  the moment the reader opens the approval until its document's text is drawn, the pane's content
 *  never grows shorter, so nothing above a reader's place in it moves (point 6 of "Layout" in
 *  `web/src/AGENTS.md`). The row reads what the page draws from its answers, so it runs against its
 *  recording (packages/dispatch/README.md, "The stubbed layer"); re-record after a change to the
 *  stress layer or to what the page reads: `bun run e2e:stub:record -- inbox-approval-layout.stub`. */
import { expect, type Page } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";
import { pinFontFaces } from "./layout-check";
import type { LayoutSeed } from "./layout-routes";
import { seedLayoutStress } from "./layout-seed";
import { answerIssueReadMarks, routeLayoutSockets } from "./layout-sockets";
import { inboxApprovalDrawn } from "./review-routes";
import { stubbed } from "./stub/stub-test";

const test = stubbed(() => seedLayoutStress({ boundMs: expectTimeout }));

// The row measures text, so it draws it as the layout rows do: in the pinned faces
// (`e2e/layout-check.ts`), in `en-US` and UTC, so a run on any machine reads the heights CI reads.
test.use({ locale: "en-US", timezoneId: "UTC" });

/** One frame of the opened approval: how tall the pane's content and the request's question are,
 *  and whether the document's text is drawn yet. */
interface Frame {
  readonly content: number;
  readonly drawn: boolean;
  readonly question: number;
}

/** How many frames are read once the document's text is drawn: what the text brings after its
 *  first frame (a change mark, a picture) is still part of the opening. */
const FRAMES_AFTER_DRAWN = 30;

/** Opens the stress layer's approval at `width`, a minute after the seed as the layout rows hold
 *  the clock, and answers every frame of its pane from the first one that draws the request's
 *  question until `FRAMES_AFTER_DRAWN` frames after its document's text is drawn. The frames are
 *  read in the page from before the press, by one evaluation that answers once they are all read. */
async function framesOfOpening(page: Page, scene: LayoutSeed, width: number): Promise<Frame[]> {
  await page.clock.setFixedTime(new Date(Date.parse(scene.seededAt) + 60_000));
  await page.setViewportSize({ height: 900, width });
  await page.goto("/");
  await pinFontFaces(page);
  const row = page.locator(`[data-inbox-row="${scene.inboxApproval}"]`).first();
  await expect(row).toBeVisible();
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

/** Each frame whose content is shorter than the tallest before it, by more than a rounding. */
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

test("an opened approval's pane never grows shorter from its skeleton to its document's text, at 360 and 1440 px @pr", async ({
  page,
  scene,
}, testInfo) => {
  const keep = await routeLayoutSockets(page, testInfo);
  await answerIssueReadMarks(page);
  try {
    const found: string[] = [];
    for (const width of [360, 1440]) {
      const frames = await framesOfOpening(page, scene, width);
      const first = frames[0];
      const last = frames.at(-1);
      const least = Math.min(...frames.map((frame) => frame.content));
      console.log(
        `LAYOUT inbox approval at ${width}: ${frames.length} frames, first ${Math.round(first?.content ?? 0)}px, least ${Math.round(least)}px, drawn ${Math.round(last?.content ?? 0)}px, question ${[...new Set(frames.map((frame) => Math.round(frame.question)))].join("/")}px`
      );
      found.push(...drops(frames).map((drop) => `at ${width} px, ${drop}`));
      const moved = new Set(frames.map((frame) => Math.round(frame.question))).size > 1;
      if (moved) found.push(`at ${width} px, the question's height changed`);
    }
    expect(
      found,
      "the pane's content grew shorter, or the question moved, while it opened"
    ).toEqual([]);
  } finally {
    keep();
  }
});
