/**
 * The Inbox page's two layouts under the reader's hand: an item the reader opened stays open as
 * the window crosses the split width, a sideways swipe on an item opened in the phone layout
 * opens the item beside it, and `j` and `k` step through the items at every width (spec R7, R10).
 * What the two layouts measure is `inbox-layout-widths.stub.e2e.ts`'s.
 * @stack real the rows drive touch through the browser's own input and the full Chromium's back
 * gesture, and read the read marks and the address the server's answers move
 */
import { chromium } from "@playwright/test";

import { nextFrames, settledScrollTop } from "./frames";
import { boxOf, HEIGHT, openInbox, seedQuestions } from "./inbox-layout-widths";
import { inboxPane, paneScroller, readingView, selectRow } from "./inbox-pane";
import { seedCommentThread } from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { PHONE_LAYOUT_WIDTH, SPLIT_WIDTH } from "./reading-pane";
import { expect, type Page, test } from "./test";
import { touchDrag } from "./touch";
import { asUser, signIn } from "./users";

/** Where the Inbox has `id` open: the reading view's row below the split width, the selected
 *  row beside the column from it, and the address's `item` at both. Beside the column the row
 *  stands shown in the list: `main`'s middle view, which hid the list under the item from 768 to
 *  1279 px, fails here. */
async function expectOpen(page: Page, id: string, what: string): Promise<void> {
  const width = page.viewportSize()?.width ?? 0;
  if (width < SPLIT_WIDTH) {
    await expect(readingView(page), what).toHaveAttribute("data-inbox-reading-row", id);
  } else {
    await expect(inboxPane(page), `${what}: the pane`).toBeVisible();
    const selected = page.locator('[data-inbox-row][data-inbox-selected="true"]');
    await expect(selected, `${what}: the selected row`).toHaveAttribute("data-inbox-row", id);
    await expect(
      selected,
      `${what}: the selected row, shown in the list beside the pane`
    ).toBeVisible();
  }
  await expect
    .poll(() => new URL(page.url()).searchParams.get("item"), { message: `${what}: the address` })
    .toBe(id);
}

// Review Focus 3: an item the reader opened stays open when the window crosses the split width
// either way - in the column beside the list from the split width, and in the phone layout's
// reading view below it - and the address keeps it.
// SLOW(>=2s): five questions seeded, then two items opened and the window moved across the split
// width four times.
test("crossing the split width keeps the open item", async ({ browser }) => {
  await seedQuestions(5);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openInbox(page, 1440, 5);
    // The list has drawn its five rows, which `openInbox` waited for, so this reads them all.
    const [, , third, fourth] = await drawnIds(page);
    if (third === undefined || fourth === undefined)
      throw new Error("the list holds no fourth row");

    await selectRow(page, third);
    await expectOpen(page, third, "the third item picked beside the column at 1440 px");
    await page.setViewportSize({ height: HEIGHT, width: PHONE_LAYOUT_WIDTH });
    await expectOpen(page, third, "the third item after the window narrows below the split width");
    await page.setViewportSize({ height: HEIGHT, width: SPLIT_WIDTH });
    await expectOpen(page, third, "the third item after the window widens to the split width");

    await page.setViewportSize({ height: HEIGHT, width: PHONE_LAYOUT_WIDTH });
    await readingView(page)
      .getByRole("button", { exact: true, name: "Back to the Inbox list" })
      .click();
    await selectRow(page, fourth);
    await expectOpen(page, fourth, "the fourth item opened below the split width");
    await page.setViewportSize({ height: HEIGHT, width: 1440 });
    await expectOpen(page, fourth, "the fourth item after the window widens to 1440 px");
    await page.setViewportSize({ height: HEIGHT, width: PHONE_LAYOUT_WIDTH });
    await expectOpen(page, fourth, "the fourth item after the window narrows again");

    await test.step("the desktop search fits its query without pushing controls offscreen", async () => {
      await page.setViewportSize({ height: HEIGHT, width: SPLIT_WIDTH });
      await page.goto("/?priority=P0,P1,P2,P3,none&type=question,decision,approval,reply");
      const box = page.getByRole("searchbox", { name: "Search asks" });
      const chips = page.locator("[data-inbox-head] [data-chip-strip] > *");
      const more = page.getByRole("button", { name: /\d+ more filters/ });
      await expect(chips.first().or(more).first()).toBeVisible();
      const query = "The mirror replays the ledger";
      await box.fill(query);
      await expect(box).toBeFocused();
      await expect(box).toHaveValue(query);
      await expect
        .poll(() => box.evaluate((input: HTMLInputElement) => {
          const canvas = document.createElement("canvas").getContext("2d");
          if (canvas === null) throw new Error("Cannot measure the query's font");
          const style = getComputedStyle(input);
          canvas.font = style.font;
          const padding = Number.parseFloat(style.paddingLeft) + Number.parseFloat(style.paddingRight);
          return input.clientWidth - padding - canvas.measureText(input.value).width;
        }))
        .toBeGreaterThanOrEqual(0);
      const longQuery = "W".repeat(100);
      await box.fill(longQuery);
      await expect(box).toBeFocused();
      await expect(box).toHaveValue(longQuery);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(SPLIT_WIDTH);
      const trailing = await page.getByRole("button", { name: "New message" }).boundingBox();
      if (trailing === null) throw new Error("The Inbox did not draw its New message button");
      expect(trailing.x + trailing.width).toBeLessThanOrEqual(SPLIT_WIDTH);
    });
  } finally {
    await alice.close();
  }
});

/** A question that holds a code block and a table wider than any phone, under enough paragraphs
 *  that the item runs below the screen: the swipe row pans inside each block. */
function wideQuestion(name: string): string {
  return [
    `Do we hold the ${name} ledger's cost under its monthly cap?`,
    ...Array.from(
      { length: 12 },
      (_, index) =>
        `Paragraph ${index + 1}: the ${name} mirror replays the ledger's writes each night, and the replay's cost rises with the window it reads.`
    ),
    "```",
    `replay --region ${name} --window 2h --from ledger --to mirror --verify-twice --hold-cap ${"x".repeat(160)}`,
    "```",
    // One table, its rows on consecutive lines, its cells long words that no column can wrap:
    // the table holds more across than any phone shows.
    [
      `| ${["window", "opened", "closed", "drift", "cap", "replay"].join(" | ")} |`,
      `| ${Array.from({ length: 6 }, () => "---").join(" | ")} |`,
      ...[1, 2, 3].map(
        (reading) =>
          `| ${["window", "opened", "closed", "drift", "cap", "replay"].map((column) => `${name}_${column}_${reading}_${"0123456789".repeat(5)}`).join(" | ")} |`
      ),
    ].join("\n"),
  ].join("\n\n");
}

/** The windows the swipe row reads: a phone's screen, and the phone layout at its widest, 2 px
 *  below the split width, with touch on. `gesture` is the window whose swipes the browser itself
 *  answered with its overscroll back gesture: it runs in the full Chromium, since the headless
 *  shell makes no such gesture and would read a page that still had the fault as a pass. */
const SWIPE_WINDOWS = [
  { gesture: false, height: 844, width: 390 },
  { gesture: true, height: 768, width: PHONE_LAYOUT_WIDTH },
] as const;

/** Swipes one finger `way` across the middle of the opened item, from one side to the other. */
async function swipeItem(page: Page, way: "left" | "right"): Promise<void> {
  const box = await boxOf(paneScroller(page), "the opened item");
  const down = box.y + box.height / 2;
  const near = box.x + 40;
  const far = box.x + box.width - 40;
  const [from, to] = way === "left" ? [far, near] : [near, far];
  await touchDrag(page, { x: from, y: down }, { x: to, y: down }, 0);
}

// R10 (c-swipe): in the phone layout a horizontal swipe on an opened item opens the item beside
// it - a swipe to the left the next, to the right the previous - as the strip's Previous and
// Next do; one swipe is one navigation, to that item, and never the browser's own back gesture;
// a scroll down opens no other item; and a pan inside a code block or a table scrolls that block.
// SLOW(>=2s): five questions and two threads seeded, then two windows, each swiped through four
// times, stepped with Previous and Next, scrolled with a thumb and panned inside two blocks.
test("a swipe opens the next or the previous item @phone", async ({ baseURL, browser }) => {
  test.slow();
  const names = ["eastern", "northern", "western", "southern", "coastal"];
  const { asks, firstIssue } = await seedQuestions(names.length, (index) =>
    wideQuestion(names[index] ?? "")
  );
  for (const [index, root] of [
    "The mirror's window moved an hour later last night, and nobody said why.",
    "The replica waited three hours after the drain, against the two the cap allows.",
  ].entries()) {
    await seedCommentThread(firstIssue, `${root} (${index + 1})`, "The window moves back tonight.");
  }
  const wide = asks[2] ?? "";
  for (const size of SWIPE_WINDOWS) {
    const named = `${size.width}x${size.height}`;
    const own = size.gesture ? await chromium.launch({ channel: "chromium" }) : undefined;
    const context = await (own ?? browser).newContext({
      baseURL,
      hasTouch: true,
      viewport: { height: size.height, width: size.width },
    });
    await signIn(context, "alice");
    const page = await context.newPage();
    try {
      await page.goto("/");
      await expect(
        page.locator("[data-inbox-row]"),
        `${named}: the seven seeded items`
      ).toHaveCount(7);
      // The list has drawn its seven rows, which the line above waited for, so this reads them.
      const [, , third, fourth, fifth] = await drawnIds(page);
      if (third === undefined || fourth === undefined || fifth === undefined) {
        throw new Error(`${named}: the list holds no fifth row`);
      }
      const view = readingView(page);
      const opened = async (what: string, id: string) => {
        await expect(view, `${named}: ${what}`).toHaveAttribute("data-inbox-reading-row", id);
        expect(new URL(page.url()).searchParams.get("item"), `${named}: ${what}: the address`).toBe(
          id
        );
      };
      /** Swipes `way` and reads every navigation of the main frame it made: one, to `id`. */
      const swipeTo = async (way: "left" | "right", what: string, id: string) => {
        const addresses: string[] = [];
        const record = (frame: { url: () => string }) => {
          if (frame === page.mainFrame()) addresses.push(frame.url());
        };
        page.on("framenavigated", record);
        try {
          await swipeItem(page, way);
          await page.waitForLoadState("domcontentloaded");
          await nextFrames(page);
          await opened(what, id);
          await nextFrames(page);
        } finally {
          page.off("framenavigated", record);
        }
        expect(
          addresses.map((address) => new URL(address).searchParams.get("item")),
          `${named}: ${what}, in one navigation and no other: ${JSON.stringify(addresses)}`
        ).toEqual([id]);
      };

      await page.goto(`/?item=${third}`);
      await opened("the third item is open", third);
      expect(
        await paneScroller(page).evaluate((scroller) => {
          const style = getComputedStyle(scroller);
          return { overscroll: style.overscrollBehaviorX, touch: style.touchAction };
        }),
        `${named}: the item's scroller leaves no sideways pan or overscroll to the browser`
      ).toEqual({ overscroll: "none", touch: "pan-y pinch-zoom" });
      await swipeTo("left", "a swipe to the left opens the next item", fourth);
      await swipeTo("left", "a second swipe to the left opens the item after it", fifth);
      await swipeTo("right", "a swipe to the right opens the previous item", fourth);
      await swipeTo("right", "a second swipe to the right opens the third item again", third);

      const strip = view.locator("[data-inbox-reading-bar]");
      await strip.getByRole("button", { exact: true, name: "Next item" }).click();
      await opened("Next opens the item a swipe to the left opens", fourth);
      await strip.getByRole("button", { exact: true, name: "Previous item" }).click();
      await opened("Previous opens the item a swipe to the right opens", third);

      // A thumb's scroll down - 320 px up the screen with the 60 px across its arc carries - moves
      // the item and opens nothing.
      await page.goto(`/?item=${wide}`);
      await opened("the item that holds the wide blocks is open", wide);
      const box = await boxOf(paneScroller(page), "the opened item");
      const across = box.x + box.width / 2;
      const down = box.y + box.height * 0.8;
      await touchDrag(page, { x: across, y: down }, { x: across - 60, y: down - 320 }, 0);
      await nextFrames(page);
      await opened("a scroll down opens no other item", wide);
      expect(
        await settledScrollTop(paneScroller(page)),
        `${named}: the thumb scrolled the item down`
      ).toBeGreaterThan(0);

      // A pan inside a block that holds more across than its box shows moves that block and opens
      // no other item (`swipe-between-items.ts`'s `pansSideways`).
      const card = page.locator(`[data-ask-card="${wide}"]`).filter({ visible: true }).first();
      for (const [what, block] of [
        ["the code block", card.locator("pre").first()],
        ["the table", card.locator("table").first()],
      ] as const) {
        await block.scrollIntoViewIfNeeded();
        expect(
          await block.evaluate((node) => node.scrollWidth - node.clientWidth),
          `${named}: ${what} holds more across than its box shows`
        ).toBeGreaterThan(0);
        const went: string[] = [];
        const record = (frame: { url: () => string }) => {
          if (frame === page.mainFrame()) went.push(frame.url());
        };
        page.on("framenavigated", record);
        try {
          const blockBox = await boxOf(block, what);
          const middle = blockBox.y + blockBox.height / 2;
          await touchDrag(
            page,
            { x: blockBox.x + blockBox.width - 8, y: middle },
            { x: blockBox.x + 8, y: middle },
            0
          );
          await nextFrames(page);
          await opened(`a pan inside ${what} opens no other item`, wide);
        } finally {
          page.off("framenavigated", record);
        }
        expect(went, `${named}: a pan inside ${what} makes no navigation`).toEqual([]);
        expect(
          await block.evaluate((node) => node.scrollLeft),
          `${named}: the pan scrolled ${what}`
        ).toBeGreaterThan(0);
      }
    } finally {
      await context.close();
      await own?.close();
    }
  }
});

/** The widths row 29 presses `j` and `k` at: a phone, the phone layout's own widths, the split
 *  width and the column's widths. */
const KEY_WIDTHS = [390, 820, PHONE_LAYOUT_WIDTH, SPLIT_WIDTH, 1180, 1440] as const;

/** The scroll of the list and of the pane, which `j` and `k` leave where they were. */
function scrolls(page: Page): Promise<{ list: number; pane: number }> {
  return page.evaluate(() => ({
    list: document.querySelector('[data-testid="inbox-list"]')?.scrollTop ?? 0,
    pane: document.querySelector('[data-testid="inbox-pane-scroller"]')?.scrollTop ?? 0,
  }));
}

// c-fixes row 29: `j` and `k` open the next and the previous item where an item is open - from
// the split width in the reading column, below it in the reading view, also with the focus in
// the item's scroller - and move the focus to the adjacent row where the list shows with no item
// open, with no scroll of the list or the pane.
// SLOW(>=2s): five questions seeded, then six widths read in two states each.
test("row 29: j and k do in the Inbox what they do on main @phone", async ({ browser }) => {
  test.slow();
  await seedQuestions(5);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const width of KEY_WIDTHS) {
      if (test.info().project.name === "iphone" && width !== 390) continue;
      const at = `at ${width} px`;
      await page.setViewportSize({ height: HEIGHT, width });
      await page.goto("/");
      await expect(page.locator("[data-inbox-row]")).toHaveCount(5);
      // The list has drawn its five rows, which the line above waited for, so this reads them.
      const [, second, third, fourth] = await drawnIds(page);
      if (second === undefined || third === undefined || fourth === undefined) {
        throw new Error(`${at}: the list holds no fourth row`);
      }

      for (const inScroller of [false, true]) {
        const how = inScroller ? " with the focus in the item's scroller" : "";
        await page.goto(`/?item=${third}`);
        await expectOpen(page, third, `${at}: the third item open`);
        if (inScroller) await paneScroller(page).focus();
        const before = await scrolls(page);
        await page.keyboard.press("j");
        await expectOpen(page, fourth, `${at}: j${how} opens the next item`);
        await page.keyboard.press("k");
        await expectOpen(page, third, `${at}: k${how} opens the previous item`);
        if (width >= SPLIT_WIDTH) {
          expect(
            (await scrolls(page)).list,
            `${at}: j and k${how} leave the list where it was`
          ).toBe(before.list);
        }
      }

      // With the list showing and no item open, which only the phone layout draws, the keys move
      // the focus between the rows and open nothing.
      if (width < SPLIT_WIDTH) {
        await page.goto("/");
        await page.locator(`[data-inbox-row="${third}"]`).focus();
        const before = await scrolls(page);
        await page.keyboard.press("j");
        await expect(
          page.locator(`[data-inbox-row="${fourth}"]`),
          `${at}: j moves the focus to the next row`
        ).toBeFocused();
        await page.keyboard.press("k");
        await page.keyboard.press("k");
        await expect(
          page.locator(`[data-inbox-row="${second}"]`),
          `${at}: k moves the focus to the previous row`
        ).toBeFocused();
        await expect(readingView(page), `${at}: the keys open no item`).toHaveCount(0);
        expect(await scrolls(page), `${at}: the keys scroll neither the list nor a pane`).toEqual(
          before
        );
      }
    }
  } finally {
    await alice.close();
  }
});
