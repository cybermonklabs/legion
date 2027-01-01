/** @stack real the Conversation outline on a phone 390 px wide, touched with a finger: at the end
 *  of the page, where only the visual viewport shrinks as on an iPhone, the blank line, the last
 *  question's answer field and the next line Enter opens stand with their caret above the keyboard
 *  before their first key, by room at the foot that goes with the keyboard; a browser bar with a
 *  hardware keyboard moves nothing, a finger's scroll before the keyboard stands, a pan of the
 *  visual viewport after the fit brings the caret back into the room by the smallest scroll, and
 *  two fingers that magnify the page with no keyboard scroll nothing and add no room */

import { expect, type Page, test } from "./test";
import {
  ask,
  caret,
  fingerScroll,
  inSightAtTheFoot,
  KEYBOARD_TOP,
  type Kind,
  keyboard,
  keyboardGone,
  newIssue,
  openLow,
  PHONE,
  pan,
  pinchOpen,
  posts,
  readyThePhone,
  rowOf,
  scrollStays,
  talk,
  WAYS,
} from "./tree-keyboard";

const BAR = 50;

const PANNED = 330;

const NARROW = 300;

interface End {
  readonly last: string;
  readonly question: string | undefined;
}

test.use(PHONE);

test.beforeEach(readyThePhone);

async function theEnd(page: Page, title: string, question: boolean): Promise<End> {
  const key = await newIssue(title);
  const ids = await posts(key, 0, 32);
  const last = ids.at(-1);
  if (last === undefined) throw new Error("no post seeded");
  const asked = question ? await ask(key, `dispatch://${key}/comment/${last}`) : undefined;
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, `comment/${last}`)).toBeVisible();
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  return { last, question: asked };
}

async function openAtTheEnd(page: Page, end: End) {
  const target =
    end.question === undefined
      ? page.locator("[data-tree-blank]")
      : rowOf(page, `ask/${end.question}`).locator("[data-ask-answer]");
  await expect(target).toBeVisible();
  await target.tap();
  await expect(page.locator("[data-conversation-tree] textarea:focus")).toHaveCount(1);
  const before = await caret(page);
  expect(before.bottom, "the keyboard would cover the caret").toBeGreaterThan(KEYBOARD_TOP);
  return before;
}

function scrollY(page: Page): Promise<number> {
  return page.evaluate(() => window.scrollY);
}

async function caretStands(page: Page, top: number, why: string): Promise<void> {
  await expect
    .poll(async () => Math.abs((await caret(page)).top - top), { message: why, timeout: 1000 })
    .toBeLessThanOrEqual(1);
}

for (const question of [false, true]) {
  const what = question ? "the last question's answer field" : "the blank line at the end";
  const name = question ? "answer" : "blank";
  // SLOW(>=2s): thirty-three rows seeded, one page load, one field opened by touch at the end and the keyboard raised.
  test(`tree-keyboard-end-${name}: at the end of the page, ${what} stands with its caret above a keyboard that shrinks only the visual viewport, before the first key`, async ({
    page,
  }) => {
    const before = await openAtTheEnd(page, await theEnd(page, `The end: ${what}`, question));
    await keyboard(page, "visual viewport", KEYBOARD_TOP);
    await inSightAtTheFoot(page, before);
  });
}

// SLOW(>=2s): thirty-two rows seeded, one page load, the keyboard raised at the end, a button tapped and the keyboard gone.
test("tree-keyboard-end-gone: a tap on a button above the keyboard hits it while the room stands, and once the keyboard goes no room stays and the page goes back only as far as its end asks", async ({
  page,
}) => {
  const end = await theEnd(page, "The room at the foot goes", false);
  const before = await openAtTheEnd(page, end);
  await keyboard(page, "visual viewport", KEYBOARD_TOP);
  await inSightAtTheFoot(page, before);
  const bullet = rowOf(page, `comment/${end.last}`).locator("[data-tree-bullet]");
  const box = await bullet.boundingBox();
  expect(box, "the last post's bullet is drawn").not.toBeNull();
  expect((box?.y ?? 0) + (box?.height ?? 0), "the bullet stands above the keyboard").toBeLessThan(
    KEYBOARD_TOP
  );
  await bullet.tap();
  await expect(page.getByRole("menuitem", { name: "Write under it" })).toBeVisible();
  const held = await scrollY(page);
  await keyboardGone(page, "visual viewport");
  await expect
    .poll(() =>
      page.evaluate(() => {
        const tab = document.querySelector("[data-conversation-tree]");
        return tab === null ? "no tree" : getComputedStyle(tab).paddingBottom;
      })
    )
    .toBe("0px");
  const after = await page.evaluate(() => ({
    end: document.documentElement.scrollHeight - document.documentElement.clientHeight,
    y: window.scrollY,
  }));
  expect(after.y, "the page goes back only as far as its end asks").toBe(Math.min(held, after.end));
});

for (const kind of ["window", "visual viewport"] as const satisfies readonly Kind[]) {
  // SLOW(>=2s): thirty-four rows seeded, one page load, one field opened by touch and a browser bar shown.
  test(`tree-keyboard-bar: a browser bar ${BAR} px high that shrinks the ${kind} with a hardware keyboard moves nothing`, async ({
    page,
  }) => {
    const talked = await talk(page, `A browser bar over the ${kind}`);
    const way = WAYS.find((each) => each.name === "own");
    if (way === undefined) throw new Error("no way by an own post");
    const opened = await openLow(page, way, talked);
    await page.evaluate(
      (by) => window.scrollBy(0, by),
      opened.bottom - (PHONE.viewport.height - BAR / 2)
    );
    const low = await caret(page);
    expect(low.bottom, "the bar would cover the caret").toBeGreaterThan(
      PHONE.viewport.height - BAR
    );
    const at = await scrollY(page);
    await keyboard(page, kind, PHONE.viewport.height - BAR);
    await scrollStays(page, at, "a browser bar is no keyboard");
  });
}

// SLOW(>=2s): thirty-four rows seeded, one page load, one field opened by touch and a bar and a keyboard raised at once.
test("tree-keyboard-bar-and-keyboard: a browser bar and a keyboard that come at once bring the caret above both before the first key", async ({
  page,
}) => {
  const talked = await talk(page, "A bar and a keyboard at once");
  const way = WAYS.find((each) => each.name === "own");
  if (way === undefined) throw new Error("no way by an own post");
  const before = await openLow(page, way, talked);
  await keyboard(page, "visual viewport", KEYBOARD_TOP - BAR);
  await inSightAtTheFoot(page, before);
});

// SLOW(>=2s): thirty-four rows seeded, one page load, one field opened by touch, a finger's scroll and the keyboard raised.
test("tree-keyboard-finger-first: a finger's scroll after the field took the focus and before the keyboard came is the reader's, and the keyboard does not pull the page back", async ({
  page,
}) => {
  const talked = await talk(page, "A finger before the keyboard");
  const way = WAYS.find((each) => each.name === "own");
  if (way === undefined) throw new Error("no way by an own post");
  await openLow(page, way, talked);
  const at = await fingerScroll(page);
  await expect(page.locator("[data-conversation-tree] textarea:focus")).toHaveCount(1);
  await keyboard(page, "visual viewport", KEYBOARD_TOP);
  await scrollStays(page, at, "the reader's own place stands when the keyboard comes");
});

// SLOW(>=2s): thirty-four rows seeded, one page load, one field opened by touch, the keyboard raised and the visual viewport panned.
test("tree-keyboard-pan-after: in the middle of the page, a pan of the visual viewport after the fit brings the caret back into the room by the smallest scroll", async ({
  page,
}) => {
  const talked = await talk(page, "A pan after the fit");
  const way = WAYS.find((each) => each.name === "own");
  if (way === undefined) throw new Error("no way by an own post");
  await openLow(page, way, talked);
  await keyboard(page, "visual viewport", NARROW);
  await expect.poll(async () => (await caret(page)).bottom).toBeLessThanOrEqual(NARROW + 0.5);
  await pan(page, PANNED);
  await caretStands(page, PANNED, "the caret stands at the top of the panned visual viewport");
});

// SLOW(>=2s): thirty-two rows seeded, one page load, the blank line opened at the end, the keyboard raised and the visual viewport panned.
test("tree-keyboard-end-pan-after: at the end of the page, the fit stands above the keyboard, and a pan of the visual viewport after it brings the caret back into the room by the smallest scroll", async ({
  page,
}) => {
  await openAtTheEnd(page, await theEnd(page, "A pan after the fit at the end", false));
  await keyboard(page, "visual viewport", NARROW);
  await expect
    .poll(async () => (await caret(page)).bottom, { timeout: 1000 })
    .toBeLessThanOrEqual(NARROW + 0.5);
  await pan(page, PANNED);
  await caretStands(page, PANNED, "the caret stands at the top of the panned visual viewport");
});

// SLOW(>=2s): thirty-two rows seeded, one page load, the blank line opened at the end and a keyboard raised over a panned visual viewport.
test("tree-keyboard-end-pan-before: at the end of the page, a visual viewport the browser panned to the caret as the keyboard came is not scrolled again", async ({
  page,
}) => {
  const before = await openAtTheEnd(page, await theEnd(page, "A pan before the fit", false));
  const at = await scrollY(page);
  await keyboard(page, "visual viewport", KEYBOARD_TOP, Math.ceil(before.bottom - KEYBOARD_TOP));
  await scrollStays(page, at, "the browser's pan and a scroll do not add up");
  const now = await caret(page);
  expect(now.bottom, "the caret stands in the panned visual viewport").toBeLessThanOrEqual(
    now.keyboard + 0.5
  );
});

// SLOW(>=2s): thirty-two rows seeded, one page load, the blank line opened at the end, the keyboard raised, a word and Enter typed.
test("tree-keyboard-end-next: with the keyboard up at the end of the page, Enter after a word opens the next line, and its caret stands above the keyboard before its first key", async ({
  page,
}) => {
  const before = await openAtTheEnd(
    page,
    await theEnd(page, "The next line under the keyboard", false)
  );
  await keyboard(page, "visual viewport", KEYBOARD_TOP);
  await inSightAtTheFoot(page, before);
  await page.keyboard.type("A word");
  await page.keyboard.press("Enter");
  await expect
    .poll(async () => (await caret(page)).value, { message: "the next line holds the focus" })
    .toBe("");
  await expect
    .poll(
      async () => {
        const now = await caret(page);
        return now.top >= 0 && now.bottom <= now.keyboard + 0.5;
      },
      { message: "the next line's caret stands above the keyboard", timeout: 1000 }
    )
    .toBe(true);
  await page.waitForTimeout(600);
  const settled = await caret(page);
  expect(
    settled.bottom,
    "the caret stays above the keyboard once the rows settle"
  ).toBeLessThanOrEqual(settled.keyboard + 0.5);
  expect(settled.value, "no key was typed in the next line").toBe("");
});

for (const where of ["in the middle", "at the end"] as const) {
  // SLOW(>=2s): a seeded conversation, one page load, a field opened, two fingers that magnify the page, and 600 ms of rest.
  test(`tree-keyboard-pinch: ${where} of the page, two fingers that magnify the page while a field has the focus and no keyboard is up scroll nothing and add no room`, async ({
    page,
  }) => {
    if (where === "at the end") {
      await openAtTheEnd(page, await theEnd(page, "A magnified end", false));
    } else {
      const [way] = WAYS.filter((one) => one.name === "again");
      if (way === undefined) throw new Error("no second tap among the ways");
      await openLow(page, way, await talk(page, "A magnified middle"));
    }
    const at = await scrollY(page);
    const high = await page.evaluate(() => document.documentElement.scrollHeight);
    expect(await pinchOpen(page, 1.6), "the page is magnified").toBeGreaterThan(1.4);
    await scrollStays(page, at, "a magnified page is no keyboard");
    expect(
      await page.evaluate(() => document.documentElement.scrollHeight),
      "no room is added at the foot"
    ).toBe(high);
  });
}
