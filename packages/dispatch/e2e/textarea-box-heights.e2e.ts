/** @stack real
 * Dispatch serves each seeded writing box, while a real browser draws it at rest: no box is
 * taller than at `main`. The row prints each box's height as `BOX_HEIGHTS {json}`, so the same
 * row served `main`'s client gives the numbers `MAIN_HEIGHTS` holds. */
import { expect, test } from "./textarea-list-test";
import { type Box, boxes, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

interface Heights {
  /** The part of the page `openBox` scopes the box to, which holds any line drawn under it. */
  readonly box: number;
  readonly field: number;
}

/** Each box's heights at rest at `main`'s client (`d452b82d`), in CSS pixels at 1280 by 844, as
 *  this row printed them there. */
const MAIN_HEIGHTS: Partial<Record<Box, Heights>> = {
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

// SLOW(>=2s): Opens each of the nine boxes at rest in a page of its own and measures it.
test("each box at rest is no taller than at main", async ({ page }) => {
  const world = await seedWritingBoxes();
  const heights: Partial<Record<Box, Heights>> = {};
  // A page of its own for each box, as a draft left in one box would hold the next navigation.
  // The Message box and the new issue page's line set the new issue page for the context, so they
  // come after the boxes of the default issue page.
  for (const box of [...boxes, "issue page composer"] as const) {
    const tab = box === "comment" ? page : await page.context().newPage();
    await tab.setViewportSize({ height: 844, width: 1280 });
    const { field, scope } = await openBox(tab, world, box);
    heights[box] = {
      box: (await scope.boundingBox())?.height ?? Number.NaN,
      field: (await field.boundingBox())?.height ?? Number.NaN,
    };
    if (tab !== page) await tab.close();
  }
  console.log(`BOX_HEIGHTS ${JSON.stringify(heights)}`);
  const taller = Object.entries(heights).flatMap(([box, at]) => {
    const main = MAIN_HEIGHTS[box as Box];
    if (main === undefined) return [`${box}: no height at main`];
    return at.box <= main.box && at.field <= main.field
      ? []
      : [`${box}: ${JSON.stringify(at)} at the head, ${JSON.stringify(main)} at main`];
  });
  expect(taller, `the boxes taller than at main; BOX_HEIGHTS ${JSON.stringify(heights)}`).toEqual(
    []
  );
});
