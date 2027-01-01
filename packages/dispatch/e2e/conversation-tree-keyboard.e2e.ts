/** @stack real the Conversation outline on a phone 390 px wide, touched with a finger, when the
 *  keyboard comes up over the lower half of the window: a field opened by a tap on the blank line,
 *  a second tap on a row, the bullet's Write beside it and Write under it, a question's answer
 *  field, a proposal's Edit and a tap on an own post's words stands with its caret in the room
 *  above the keyboard before the first key, by the smallest scroll, whether the window itself
 *  grows shorter or, as on an iPhone, only the visual viewport does; a caret already in sight, a
 *  scroll of the reader's own finger and a keyboard that goes away move nothing */

import { expect, test } from "./test";
import { pressFinger } from "./touch";
import {
  caret,
  inSightAtTheFoot,
  KEYBOARD_TOP,
  keyboard,
  keyboardGone,
  LOW,
  openLow,
  PHONE,
  place,
  readyThePhone,
  scrollStays,
  talk,
  WAYS,
} from "./tree-keyboard";

test.use(PHONE);

test.beforeEach(readyThePhone);

for (const kind of ["window", "visual viewport"] as const) {
  test.describe(`with the keyboard shrinking the ${kind}`, () => {
    for (const way of WAYS) {
      if (kind === "visual viewport" && way.name === "blank") continue;
      // SLOW(>=2s): thirty-four rows seeded, one page load, one field opened by touch and the keyboard raised.
      test(`tree-keyboard-${way.name}: after ${way.opens} the keyboard shrinks the ${kind}, and the field stands with its caret above the keyboard before the first key, by the smallest scroll`, async ({
        page,
      }) => {
        const talked = await talk(page, `A field opened by ${way.opens}`);
        const before = await openLow(page, way, talked);
        await keyboard(page, kind, KEYBOARD_TOP);
        await inSightAtTheFoot(page, before);
      });
    }
  });
}

// SLOW(>=2s): thirty-four rows seeded, one page load, a field opened in sight, the keyboard raised and put away.
test("tree-keyboard-in-sight: a field whose caret stands above the keyboard already is not moved when the keyboard comes, nor when it goes", async ({
  page,
}) => {
  const talked = await talk(page, "A field in sight");
  const way = WAYS.find((each) => each.name === "own");
  if (way === undefined) throw new Error("no way by an own post");
  const target = way.target(page, talked);
  await place(target, 150);
  await way.open(page, target, talked);
  await expect.poll(async () => (await caret(page)).bottom).toBeLessThan(KEYBOARD_TOP);
  const at = await page.evaluate(() => window.scrollY);
  await keyboard(page, "window", KEYBOARD_TOP);
  await scrollStays(page, at, "a caret in sight is not moved");
  await keyboardGone(page, "window");
  await scrollStays(page, at, "a keyboard that goes away moves nothing");
});

// SLOW(>=2s): thirty-four rows seeded, one page load, a field opened low, the keyboard raised twice and a finger's scroll between.
test("tree-keyboard-finger: once the reader scrolls with a finger after the keyboard came, a keyboard that grows taller moves nothing, nor one that goes", async ({
  page,
}) => {
  const talked = await talk(page, "A field and the reader's own scroll");
  const way = WAYS.find((each) => each.name === "under");
  if (way === undefined) throw new Error("no way by the menu");
  await openLow(page, way, talked);
  await keyboard(page, "window", LOW);
  await expect.poll(async () => (await caret(page)).bottom).toBeLessThanOrEqual(LOW + 0.5);
  const finger = await pressFinger(page, { x: 300, y: 80 });
  await finger.moveTo({ x: 300, y: 280 });
  await finger.lift();
  await page.waitForTimeout(300);
  const at = await page.evaluate(() => window.scrollY);
  await keyboard(page, "window", KEYBOARD_TOP);
  await scrollStays(page, at, "the reader's own place stands when the keyboard grows");
  await keyboardGone(page, "window");
  await scrollStays(page, at, "the reader's own place stands when the keyboard goes");
});
