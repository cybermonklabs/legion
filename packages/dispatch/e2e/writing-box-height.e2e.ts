/** @stack real
 * Dispatch serves each writing box, and a real browser sizes it by its text: the height it starts
 * at, the line it adds for each line of the draft, and the limit from which it scrolls. */
import { untilRoutesSeeRequests } from "./held-press";
import { highlightedRow, refPicker } from "./ref-picker";
import { expect, type Locator, type Page, test } from "./textarea-list-test";
import { type Box, openBox } from "./textarea-lists";
import { BEFORE_QUOTE, pressQuote, quoteBox, selectToQuote } from "./undo-boxes";
import {
  keyboardOnly,
  QUERY,
  SCROLL_QUERY,
  SCROLL_ROWS,
  seedArchitecture,
  seedWritingBoxes,
} from "./writing-boxes";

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

async function refuseDecline(page: Page): Promise<void> {
  await page.route("**/api/v1/asks/*/decline", (route) =>
    route.fulfill({ json: { code: "ASK_ANSWERED", error: REFUSAL }, status: 409 })
  );
  await untilRoutesSeeRequests(page);
}

async function expectDeclineButtonsInView(dialog: Locator): Promise<void> {
  for (const name of ["Cancel", "Decline to answer"]) {
    await expect(dialog.getByRole("button", { exact: true, name })).toBeInViewport({ ratio: 1 });
  }
}

const HEIGHTS: readonly { box: Box; limit: number; start: number }[] = [
  { box: "comment", limit: 180, start: 96 },
  { box: "reply", limit: 360, start: 44 },
  { box: "ask answer", limit: FRAME + 6 * LINE, start: 44 },
  { box: "decline note", limit: 180, start: 96 },
  { box: "reason", limit: 360, start: 96 },
  { box: "broadcast", limit: 180, start: 96 },
];

async function expectToGrow(field: Locator, start: number, limit: number): Promise<void> {
  await field.fill("");
  expect(await drawn(field)).toEqual({ height: start, scrolls: false });
  await field.fill(SIX_LINES);
  expect(await drawn(field)).toEqual({ height: FRAME + 6 * LINE, scrolls: false });
  await field.press("ControlOrMeta+End");
  await field.press("Shift+Enter");
  const seven = FRAME + 7 * LINE;
  expect(await drawn(field)).toEqual(
    seven > limit ? { height: limit, scrolls: true } : { height: seven, scrolls: false }
  );
  await field.fill(FORTY_LINES);
  expect(await drawn(field)).toEqual({ height: limit, scrolls: true });
}

test.describe("in a window 900 px high", () => {
  test.use({ viewport: { height: 900, width: 1440 } });
  for (const { box, limit, start } of HEIGHTS) {
    // SLOW(>=2s): Seeds a world and opens the real writing box on its own page.
    test(`${box}: the box starts ${start} px high, grows a line at a time and scrolls from ${limit} px`, async ({
      page,
    }) => {
      const { field } = await openBox(page, await seedWritingBoxes(), box);
      await expectToGrow(field, start, limit);
    });
  }

  // SLOW(>=2s): Seeds a world with an architecture and opens the reason on the project's page.
  test("architecture reason: the box starts 58 px high, grows a line at a time and scrolls from 360 px", async ({
    page,
  }) => {
    const { host } = await seedWritingBoxes();
    await seedArchitecture();
    await page.goto("/projects/CORE/architecture?view=unassigned");
    const unassigned = page.getByTestId("unassigned-list");
    await unassigned.getByRole("button", { name: "Not architectural…" }).first().click();
    const field = page.getByRole("textbox", { name: `Why ${host} is not architectural` });
    await expectToGrow(field, 58, 360);
  });
});

for (const pointer of ["a mouse", "touch"] as const) {
  test.describe(`with ${pointer} in a narrow and in a low window`, () => {
    test.use({ hasTouch: pointer === "touch" });
    // SLOW(>=2s): Seeds a world and selects an agent on the Agents page.
    test("broadcast: the box starts 64 px high, and scrolls from 128 px and from 64 px", async ({
      page,
    }) => {
      const { field } = await openBox(page, await seedWritingBoxes(), "broadcast");
      for (const { height, limit, width } of [
        { height: 900, limit: 128, width: 700 },
        { height: 450, limit: 64, width: 1440 },
      ]) {
        await page.setViewportSize({ height, width });
        await field.fill("");
        expect(await drawn(field)).toEqual({ height: 64, scrolls: false });
        await field.fill(FORTY_LINES);
        expect(await drawn(field)).toEqual({ height: limit, scrolls: true });
      }
    });
  });
}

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

test.describe("in a window 900 px high, after q quotes the selected words", () => {
  test.use({ viewport: { height: 900, width: 1440 } });
  const QUOTED_LINES = 5;
  for (const { box, frame, line } of [
    { box: "ask reply", frame: FRAME, line: LINE },
    { box: "ask answer", frame: FRAME, line: LINE },
    { box: "message reply", frame: FRAME, line: LINE },
  ] as const) {
    // SLOW(>=2s): Seeds a world, opens the box and quotes words of the page into it.
    test(`${box}: the box holds the quote, grows with the next line and shrinks with the text`, async ({
      page,
    }) => {
      const target = await quoteBox(page, box);
      const field = await target.open();
      const { height: start } = await drawn(field);
      await field.fill(BEFORE_QUOTE);
      await selectToQuote(page, target);
      await pressQuote(page, field, target.quoted);
      expect(await drawn(field)).toEqual({ height: frame + QUOTED_LINES * line, scrolls: false });
      await field.pressSequentially("one");
      await field.press("Shift+Enter");
      await field.pressSequentially("two");
      await expect(field).toHaveValue(`${target.quoted}one\ntwo`);
      expect(await drawn(field)).toEqual({
        height: frame + (QUOTED_LINES + 1) * line,
        scrolls: false,
      });
      await field.fill("x");
      expect(await drawn(field)).toEqual({ height: start, scrolls: false });
    });
  }
});

// SLOW(>=2s): Seeds a world and opens the comment box of the old Conversation tab.
test("comment: Tab on a last line that then takes two lines keeps the caret's line in the full box", async ({
  page,
}) => {
  const { field } = await openBox(page, await seedWritingBoxes(), "comment");
  const above = "- item\n".repeat(20);
  const last = await field.evaluate((element, before) => {
    const box = element as HTMLTextAreaElement;
    const own = box.value;
    const heightWith = (text: string) => {
      box.value = before + text;
      return box.scrollHeight;
    };
    let line = "- i";
    const one = heightWith(line);
    while (heightWith(`${line}i`) === one) line += "i";
    box.value = own;
    return line;
  }, above);
  await field.fill(above + last);
  await field.press("ControlOrMeta+End");
  const below = () =>
    field.evaluate((element) => element.scrollHeight - element.scrollTop - element.clientHeight);
  expect(await drawn(field)).toMatchObject({ scrolls: true });
  const atEnd = await below();
  expect(atEnd).toBeLessThan(LINE);
  const { scrollHeight } = await field.evaluate(({ scrollHeight }) => ({ scrollHeight }));
  await field.press("Tab");
  await expect(field).toHaveValue(`${above}  ${last}`);
  expect(await field.evaluate((element) => element.scrollHeight)).toBe(scrollHeight + LINE);
  expect(await below()).toBeLessThanOrEqual(atEnd);
});

test.describe("in a window 280 px wide with the browser's text at twice its size", () => {
  test.use({ viewport: { height: 900, width: 280 } });
  for (const box of ["message", "issue page composer"] as const) {
    // SLOW(>=2s): Seeds a world and opens the box on the issue page.
    test(`${box}: two lines stand apart and none is cut`, async ({ page }) => {
      const { field } = await openBox(page, await seedWritingBoxes(), box);
      await page.addStyleTag({ content: "html { font-size: 32px }" });
      await field.fill("Åg\nÅg");
      const { glyphs, line } = await field.evaluate((element) => {
        const { font, lineHeight } = getComputedStyle(element);
        const context = document.createElement("canvas").getContext("2d");
        if (context === null) throw new Error("the browser gave no canvas to measure the text on");
        context.font = font;
        const text = context.measureText("Åg");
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
    await expectDeclineButtonsInView(scope);
  });

  // SLOW(>=2s): Seeds a world, opens the decline dialog from the ask's menu and has a send refused.
  test("decline note: a refusal and the dialog's buttons stand on the screen under a long note, Tab and Shift+Tab reach both buttons, and Escape closes", async ({
    page,
  }) => {
    const { field, scope } = await openBox(page, await seedWritingBoxes(), "decline note");
    await refuseDecline(page);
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

test.describe("with a mouse in a window that gets 300 px high", () => {
  // SLOW(>=2s): Seeds a world, opens the decline dialog from the ask's menu and has a send refused.
  test("decline note: under a refusal of two lines the whole note box and both buttons can be seen", async ({
    page,
  }) => {
    const { field, scope } = await openBox(page, await seedWritingBoxes(), "decline note");
    await page.setViewportSize({ height: 300, width: 1440 });
    await refuseDecline(page);
    await field.fill(FORTY_LINES);
    await scope.getByRole("button", { name: "Decline to answer" }).click();
    await expect(scope.getByRole("alert")).toHaveText(REFUSAL);
    await field.evaluate((element) => element.scrollIntoView({ block: "nearest" }));
    await expect(field).toBeInViewport({ ratio: 1 });
    await expectDeclineButtonsInView(scope);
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

test.describe("on a phone whose keyboard leaves a window 390 px high", () => {
  test.use({ hasTouch: true, viewport: { height: 390, width: 390 } });
  // SLOW(>=2s): Seeds a world and opens the comment box of the old Conversation tab.
  test("comment: over a full list of names the whole box stays on the screen", async ({ page }) => {
    const { field } = await openBox(page, await seedWritingBoxes(), "comment");
    await field.fill("one\ntwo\nthree\n");
    await field.press("ControlOrMeta+End");
    await field.pressSequentially(SCROLL_QUERY);
    await expect(refPicker(page).getByRole("option")).toHaveCount(SCROLL_ROWS);
    expect((await drawn(field)).height).toBe(78);
    await expect(field).toBeInViewport({ ratio: 1 });
    await expect(highlightedRow(refPicker(page))).toBeInViewport({ ratio: 1 });
  });
});

test.describe("on a phone held sideways", () => {
  test.use({ hasTouch: true, viewport: { height: 390, width: 844 } });
  // SLOW(>=2s): Seeds a world and opens the decline dialog from the ask's menu.
  test("decline note: a long note leaves the dialog's buttons on the screen", async ({ page }) => {
    const { field, scope } = await openBox(page, await seedWritingBoxes(), "decline note");
    await field.fill(FORTY_LINES);
    expect(await drawn(field)).toEqual({ height: 78, scrolls: true });
    await expectDeclineButtonsInView(scope);
  });

  // SLOW(>=2s): Seeds a world and opens the message box of a thread on the issue page.
  test("message: the box starts 44 px high", async ({ page }) => {
    const { field } = await openBox(page, await seedWritingBoxes(), "message");
    expect(await drawn(field)).toEqual({ height: 44, scrolls: false });
  });

  // SLOW(>=2s): Seeds a world and opens the ask in the Inbox.
  test("ask answer: the box in the card's held foot starts one line high, 44 px", async ({
    page,
  }) => {
    const { field } = await openBox(page, await seedWritingBoxes(), "ask answer");
    expect(await drawn(field)).toEqual({ height: 44, scrolls: false });
  });
});
