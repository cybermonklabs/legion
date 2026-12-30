/** @stack real
 * Dispatch serves each writing box, and a real browser sizes it by its text: the height it starts
 * at, the line it adds for each line of the draft, and the limit from which it scrolls. */
import { highlightedRow, refPicker } from "./ref-picker";
import { expect, type Locator, test } from "./textarea-list-test";
import { type Box, openBox } from "./textarea-lists";
import { keyboardOnly, QUERY, SCROLL_QUERY, SCROLL_ROWS, seedWritingBoxes } from "./writing-boxes";

const QUERY_DOOR = "@";
const REFUSAL = "Somebody else answered this question while the note was being written.";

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

test.describe("in a window 900 px high, a box whose line has the frame", () => {
  test.use({ viewport: { height: 900, width: 1440 } });
  const PROSE_LINE = 22;
  const PADDING = 2;
  for (const box of ["message", "issue page composer"] as const) {
    // SLOW(>=2s): Seeds a world and opens the box on the issue page.
    test(`${box}: the box starts 24 px high, grows a line at a time and scrolls from 150 px`, async ({
      page,
    }) => {
      const { field } = await openBox(page, await seedWritingBoxes(), box);
      await field.fill("");
      expect(await drawn(field)).toEqual({ height: PADDING + PROSE_LINE, scrolls: false });
      await field.fill(SIX_LINES);
      expect(await drawn(field)).toEqual({ height: PADDING + 6 * PROSE_LINE, scrolls: false });
      await field.fill(FORTY_LINES);
      expect(await drawn(field)).toEqual({ height: 150, scrolls: true });
    });
  }
});

test.describe("in a window 280 px wide with the browser's text at twice its size", () => {
  test.use({ viewport: { height: 900, width: 280 } });
  for (const box of ["message", "issue page composer"] as const) {
    // SLOW(>=2s): Seeds a world and opens the box on the issue page.
    test(`${box}: two lines stand apart and none is cut`, async ({ page }) => {
      const { field } = await openBox(page, await seedWritingBoxes(), box);
      await page.addStyleTag({ content: "html { font-size: 32px }" });
      await field.fill("Ågjp\nÅgjp");
      const { glyphs, line } = await field.evaluate((element) => {
        const { font, lineHeight } = getComputedStyle(element);
        const context = document.createElement("canvas").getContext("2d");
        if (context === null) throw new Error("the browser gave no canvas to measure the text on");
        context.font = font;
        const text = context.measureText("Ågjp");
        return {
          glyphs: text.actualBoundingBoxAscent + text.actualBoundingBoxDescent,
          line: Number.parseFloat(lineHeight),
        };
      });
      expect(glyphs).toBeGreaterThan(24);
      expect(line).toBeGreaterThanOrEqual(glyphs);
      expect(await drawn(field)).toEqual({ height: 2 + 2 * line, scrolls: false });
    });
  }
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
    await expect(highlightedRow(refPicker(page))).toBeInViewport({ ratio: 1 });
    for (const button of await scope.getByRole("button").all()) {
      await expect(button).toBeInViewport({ ratio: 1 });
    }
  });

  // SLOW(>=2s): Seeds a world, opens the decline dialog from the ask's menu and has a send refused.
  test("decline note: a refusal and the dialog's buttons stand on the screen under a long note, Tab and Shift+Tab reach both buttons, and Escape closes", async ({
    page,
  }) => {
    const { field, scope } = await openBox(page, await seedWritingBoxes(), "decline note");
    await page.route("**/api/v1/asks/*/decline", (route) =>
      route.fulfill({ json: { code: "CONFLICT", error: REFUSAL }, status: 409 })
    );
    await field.fill(FORTY_LINES);
    const cancel = scope.getByRole("button", { name: "Cancel" });
    const decline = scope.getByRole("button", { name: "Decline to answer" });
    await decline.click();
    await expect(scope.getByRole("alert")).toHaveText(REFUSAL);
    await field.focus();
    for (const [key, reached] of [
      ["Tab", cancel],
      ["Tab", decline],
      ["Shift+Tab", cancel],
      ["Shift+Tab", field],
      ["Shift+Tab", decline],
    ] as const) {
      await page.keyboard.press(key);
      await expect(reached).toBeFocused();
      await expect(reached).toBeInViewport({ ratio: 1 });
      await expect(scope.getByRole("alert")).toBeInViewport({ ratio: 1 });
    }
    await page.keyboard.press("Escape");
    await expect(scope).toHaveCount(0);
  });
});

test.describe("in a window 430 px wide and 390 px high", () => {
  test.use({ viewport: { height: 390, width: 430 } });
  // SLOW(>=2s): Seeds a world, opens the decline dialog and walks twenty rows down its list of names.
  test("decline note: the name chosen in the list stays chosen and on the screen when the window gets narrower", async ({
    page,
  }) => {
    const { field } = await openBox(page, await seedWritingBoxes(), "decline note");
    await keyboardOnly(field);
    await field.fill(SCROLL_QUERY);
    const names = refPicker(page).getByRole("option");
    await expect(names).toHaveCount(SCROLL_ROWS);
    for (let step = 0; step < 20; step++) await field.press("ArrowDown");
    const chosen = names.nth(20).and(highlightedRow(refPicker(page)));
    await expect(chosen).toBeInViewport({ ratio: 1 });
    const width = await field.evaluate((element) => element.clientWidth);
    await page.setViewportSize({ height: 390, width: 320 });
    expect(await field.evaluate((element) => element.clientWidth)).toBeLessThan(width);
    await expect(chosen).toBeInViewport({ ratio: 1 });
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

for (const width of [844, 1440]) {
  test.describe(`by touch in a window ${width} px wide and 200 px high`, () => {
    test.use({ hasTouch: true, viewport: { height: 200, width } });
    // SLOW(>=2s): Seeds a world and opens the comment box of the old Conversation tab.
    test("comment: the box keeps 44 px, over its 20% limit", async ({ page }) => {
      const { field } = await openBox(page, await seedWritingBoxes(), "comment");
      expect(await drawn(field)).toEqual({ height: 44, scrolls: false });
      await field.fill(FORTY_LINES);
      expect(await drawn(field)).toEqual({ height: 44, scrolls: true });
    });
  });
}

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

  // SLOW(>=2s): Seeds a world and opens the message box of a thread on the issue page.
  test("message: the box starts 44 px high", async ({ page }) => {
    const { field } = await openBox(page, await seedWritingBoxes(), "message");
    expect(await drawn(field)).toEqual({ height: 44, scrolls: false });
  });

  // SLOW(>=2s): Seeds a world and opens the ask in the Inbox.
  test("ask answer: the box starts two lines high", async ({ page }) => {
    const { field } = await openBox(page, await seedWritingBoxes(), "ask answer");
    expect(await drawn(field)).toEqual({ height: 64, scrolls: false });
  });
});
