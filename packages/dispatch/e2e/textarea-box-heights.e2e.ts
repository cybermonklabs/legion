/** @stack real
 * Dispatch serves each seeded writing box, while a real browser draws it at rest: no box is
 * taller than at `d452b82d`, a commit of `main`. The row prints each box's height as
 * `BOX_HEIGHTS {json}`, so the same row served that commit's client gives the numbers
 * `D452B82D_HEIGHTS` holds. */
import { expect, test } from "./textarea-list-test";
import { type Box, boxes, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

interface Heights {
  /** The part of the page `openBox` scopes the box to, which holds any line drawn under it. */
  readonly box: number;
  readonly field: number;
}

/** Each box's heights at rest at `d452b82d`'s client, in CSS pixels at 1280 by 844, as this row
 *  printed them there. */
const D452B82D_HEIGHTS: Record<Box, Heights> = {
  "agent live composer": { box: 61, field: 44 },
  "ask answer": { box: 446.375, field: 96 },
  broadcast: { box: 286, field: 96 },
  comment: { box: 206, field: 96 },
  "decline note": { box: 312, field: 96 },
  "issue page composer": { box: 54, field: 26 },
  message: { box: 38, field: 26 },
  reason: { box: 518, field: 96 },
  reply: { box: 152, field: 44 },
};

// SLOW(>=2s): Opens each of the nine boxes at rest, one after another in the row's page, and measures it.
test("each box at rest is no taller than at d452b82d", async ({ page }) => {
  const world = await seedWritingBoxes();
  await page.setViewportSize({ height: 844, width: 1280 });
  const heights: [Box, Heights][] = [];
  // Every box in the row's own page, so its check of uncaught page errors covers each. A page
  // asks before it is left only while a write it shows waits for Dispatch's answer
  // (`beforeunload` in web/src/features/writes/write-storage.ts), and opening a box sends none,
  // so each box's page lets the next navigation go.
  for (const box of boxes) {
    const { field, scope } = await openBox(page, world, box);
    let headHeight = 0;
    if (box === "ask answer") {
      const head = scope.locator("[data-ask-card-head]");
      await expect(head).toBeVisible();
      headHeight = (await head.boundingBox())?.height ?? Number.NaN;
      expect(headHeight, "the shared header is drawn outside the writing box").toBeGreaterThan(0);
      // The card has its own head now, but a reader must still be able to write and send
      // without scrolling at this viewport. The separate phone tests bound the card head.
      await expect(field, "the answer field fits without scrolling").toBeInViewport({ ratio: 1 });
      await expect(
        scope.locator("[data-ask-action]"),
        "Answer fits without scrolling"
      ).toBeInViewport({ ratio: 1 });
    }
    heights.push([
      box,
      {
        box: ((await scope.boundingBox())?.height ?? Number.NaN) - headHeight,
        field: (await field.boundingBox())?.height ?? Number.NaN,
      },
    ]);
  }
  const printed = `BOX_HEIGHTS ${JSON.stringify(Object.fromEntries(heights))}`;
  console.log(printed);
  const taller = heights.flatMap(([box, at]) => {
    const baseline = D452B82D_HEIGHTS[box];
    return at.box <= baseline.box && at.field <= baseline.field
      ? []
      : [`${box}: ${JSON.stringify(at)} at the head, ${JSON.stringify(baseline)} at d452b82d`];
  });
  expect(taller, `the boxes taller than at d452b82d; ${printed}`).toEqual([]);
});
