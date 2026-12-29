/** @stack real
 * Dispatch serves each writing box, and a real browser sizes it by its text: the height it starts
 * at, the line it adds for each line of the draft, and the limit from which it scrolls. */
import { refPicker } from "./ref-picker";
import { expect, type Locator, test } from "./textarea-list-test";
import { type Box, openBox } from "./textarea-lists";
import { QUERY, seedWritingBoxes } from "./writing-boxes";

const QUERY_DOOR = "@";

const LINE = 20;
const FRAME = 18;
const SIX_LINES = "one\ntwo\nthree\nfour\nfive\nsix";
const FORTY_LINES = Array.from({ length: 40 }, (_, index) => `line ${index + 1}`).join("\n");

function drawn(field: Locator) {
  return field.evaluate((element) => ({
    height: Math.round(element.getBoundingClientRect().height),
    scrolls: element.scrollHeight > element.clientHeight,
  }));
}

const HEIGHTS: readonly { box: Box; limit: number; start: number }[] = [
  { box: "comment", limit: 180, start: 96 },
  { box: "reply", limit: 360, start: 44 },
  { box: "ask answer", limit: 360, start: 96 },
  { box: "decline note", limit: 180, start: 96 },
  { box: "reason", limit: 360, start: 96 },
  { box: "broadcast", limit: 180, start: 96 },
];

test.describe("in a window 900 px high", () => {
  test.use({ viewport: { height: 900, width: 1440 } });
  for (const { box, limit, start } of HEIGHTS) {
    // SLOW(>=2s): Seeds a world and opens the real writing box on its own page.
    test(`${box}: the box starts ${start} px high, grows a line at a time and scrolls from ${limit} px`, async ({
      page,
    }) => {
      const { field } = await openBox(page, await seedWritingBoxes(), box);
      await field.fill("");
      expect(await drawn(field)).toEqual({ height: start, scrolls: false });
      await field.fill(SIX_LINES);
      expect(await drawn(field)).toEqual({ height: FRAME + 6 * LINE, scrolls: false });
      await field.press("ControlOrMeta+End");
      await field.press("Shift+Enter");
      expect(await drawn(field)).toEqual({ height: FRAME + 7 * LINE, scrolls: false });
      await field.fill(FORTY_LINES);
      expect(await drawn(field)).toEqual({ height: limit, scrolls: true });
    });
  }
});

test.describe("in a window 900 px high, the thread's message box", () => {
  test.use({ viewport: { height: 900, width: 1440 } });
  const BOX_LINE = 24;
  const BOX_FRAME = 2;
  // SLOW(>=2s): Seeds a world and opens the message box of a thread on the issue page.
  test("message: the box starts 26 px high, grows a line at a time and scrolls from 150 px", async ({
    page,
  }) => {
    const { field } = await openBox(page, await seedWritingBoxes(), "message");
    await field.fill("");
    expect(await drawn(field)).toEqual({ height: BOX_FRAME + BOX_LINE, scrolls: false });
    await field.fill(SIX_LINES);
    expect(await drawn(field)).toEqual({ height: BOX_FRAME + 6 * BOX_LINE, scrolls: false });
    await field.fill(FORTY_LINES);
    expect(await drawn(field)).toEqual({ height: 150, scrolls: true });
  });
});

test.describe("with a mouse in a window 390 px high", () => {
  test.use({ viewport: { height: 390, width: 1440 } });
  // SLOW(>=2s): Seeds a world and opens the decline dialog from the ask's menu.
  test("decline note: the box starts no taller than its 20% limit, and the dialog's buttons stay on the screen with the list of names open", async ({
    page,
  }) => {
    const { field, scope } = await openBox(page, await seedWritingBoxes(), "decline note");
    expect(await drawn(field)).toEqual({ height: 78, scrolls: false });
    await field.fill(FORTY_LINES);
    expect(await drawn(field)).toEqual({ height: 78, scrolls: true });
    await field.fill(`${QUERY_DOOR}${QUERY}`);
    await expect(refPicker(page).getByRole("option").first()).toBeVisible();
    for (const button of await scope.getByRole("button").all()) {
      await expect(button).toBeInViewport({ ratio: 1 });
    }
  });
});

test.describe("with a mouse in a window 200 px high", () => {
  test.use({ viewport: { height: 200, width: 1440 } });
  // SLOW(>=2s): Seeds a world and opens the comment box of the old Conversation tab.
  test("comment: the box starts no taller than its 20% limit", async ({ page }) => {
    const { field } = await openBox(page, await seedWritingBoxes(), "comment");
    expect(await drawn(field)).toEqual({ height: 40, scrolls: false });
  });
});

test.describe("on a phone held sideways", () => {
  test.use({ hasTouch: true, viewport: { height: 390, width: 844 } });
  // SLOW(>=2s): Seeds a world and opens the decline dialog from the ask's menu.
  test("decline note: a long note leaves the dialog's buttons on the screen", async ({ page }) => {
    const { field, scope } = await openBox(page, await seedWritingBoxes(), "decline note");
    await field.fill(FORTY_LINES);
    expect(await drawn(field)).toEqual({ height: 78, scrolls: true });
    for (const button of await scope.getByRole("button").all()) {
      await expect(button).toBeInViewport({ ratio: 1 });
    }
  });

  // SLOW(>=2s): Seeds a world and opens the ask in the Inbox.
  test("ask answer: the box starts two lines high", async ({ page }) => {
    const { field } = await openBox(page, await seedWritingBoxes(), "ask answer");
    expect(await drawn(field)).toEqual({ height: 64, scrolls: false });
  });
});
