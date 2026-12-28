/**
 * The Inbox page's two layouts under the reader's hand: an item the reader opened stays open as
 * the window crosses the split width, a sideways swipe on an item opened in the phone layout
 * opens the item beside it, and `j` and `k` step through the items at every width (spec R7, R10).
 * What the two layouts measure is `inbox-layout-widths.stub.e2e.ts`'s.
 * @stack real the rows drive touch through the browser's own input and the full Chromium's back
 * gesture, and read the read marks and the address the server's answers move
 */
import { chromium } from "@playwright/test";

import { setLiveSessions } from "./agents";
import {
  createArtifactAsk,
  createAsk,
  createIssue,
  createProject,
  createProjectDocument,
} from "./api";
import { designFindings } from "./design-audits";
import { nextFrames, settledScrollTop } from "./frames";
import { boxOf, HEIGHT, openInbox, seedQuestions } from "./inbox-layout-widths";
import {
  backToList,
  inboxList,
  inboxPane,
  inboxRow,
  paneScroller,
  readingView,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import { asSession, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { openInbox as openKeyboardInbox, seedInbox } from "./keyboard-inbox";
import { PHONE_LAYOUT_WIDTH, SPLIT_WIDTH } from "./reading-pane";
import { expect, type Page, test } from "./test";
import { centerOf, touchDrag } from "./touch";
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
      const wide = 1440;
      await page.setViewportSize({ height: HEIGHT, width: wide });
      await page.goto("/?priority=P0,P1,P2,P3,none&type=question,decision,approval,reply");
      const box = page.getByRole("searchbox", { name: "Search asks" });
      await expect(page.getByRole("button", { exact: true, name: "Filter · 9" })).toBeVisible();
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
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(wide);
      const trailing = await page.getByRole("button", { name: "New message" }).boundingBox();
      if (trailing === null) throw new Error("The Inbox did not draw its New message button");
      expect(trailing.x + trailing.width).toBeLessThanOrEqual(wide);
    });
  } finally {
    await alice.close();
  }
});

for (const [start, end] of [[1279, 1280], [1280, 1279]] as const) {
  // SLOW(>=2s): seed a real Inbox, then type across the change in the navigation layout.
  test(`Search keeps its input and selection from ${start} to ${end}`, async ({ page }) => {
    await seedQuestions(2, (index) => `Mirror replay window ${index + 1}?`);
    await openInbox(page, start, 2);
    const search = page.getByRole("searchbox", { name: "Search asks" });
    await search.fill("Mirror replay");
    const query = () => new URL(page.url()).searchParams.get("q");
    await expect.poll(query).toBe("Mirror replay");
    await search.press("End");
    await search.press("Shift+ArrowLeft");
    const input = await search.elementHandle();
    await page.setViewportSize({ width: end, height: HEIGHT });
    await nextFrames(page);
    await expect(search).toBeVisible();
    expect(await input.evaluate((node) => node.isConnected)).toBe(true);
    await expect(search).toBeFocused();
    await expect(search).toHaveValue("Mirror replay");
    expect(await search.evaluate((node: HTMLInputElement) => [node.selectionStart, node.selectionEnd]))
      .toEqual([12, 13]);
    await page.keyboard.type("s");
    await expect(search).toHaveValue("Mirror replas");
    await expect.poll(query).toBe("Mirror replas");
  });
}

// SLOW(>=2s): seed the Inbox and cross the breakpoint once for each visible focus destination.
test("resizing from Search hands focus to the visible reading or selection view", async ({ page }) => {
  const { asks } = await seedQuestions(3, (index) => `Mirror replay window ${index + 1}?`);
  const item = asks[2];
  if (item === undefined) throw new Error("the Inbox needs three seeded questions");

  for (const marked of [false, true]) {
    await test.step(marked ? "the selection bar replaces Search" : "the open item replaces Search", async () => {
      await openInbox(page, SPLIT_WIDTH, 3);
      await expect(inboxPane(page)).toBeVisible();
      if (marked) {
        await page.locator('[data-inbox-row][data-inbox-selected="true"]').getByRole("checkbox").check();
      } else {
        await selectRow(page, item);
      }
      const search = page.getByRole("searchbox", { name: "Search asks" });
      await search.fill("Mirror replay");
      await expect(search).toBeFocused();
      const query = () => new URL(page.url()).searchParams.get("q");
      await expect.poll(query).toBe("Mirror replay");
      await page.setViewportSize({ height: HEIGHT, width: PHONE_LAYOUT_WIDTH });

      if (marked) {
        const selection = page.getByRole("toolbar", { name: "Selected rows" });
        await expect(selection).toBeFocused();
        await expect(selection).toContainText("1 selected");
        await selection.getByRole("button", { name: "Clear selection" }).click();
      } else {
        await expectOpen(page, item, "the item remains open below the split");
        await expect(paneScroller(page)).toBeFocused();
        await page.keyboard.press("Escape");
      }
      await expect.poll(query).toBe("Mirror replay");
      await page.keyboard.press("f");
      await expect(search).toBeFocused();
      await expect(search).toHaveValue("Mirror replay");
      await search.press("End");
      await search.pressSequentially(" window");
      await expect.poll(query).toBe("Mirror replay window");
      await expect(search).toBeFocused();
    });
  }
});

// SLOW(>=2s): serve a real question and type through the split in both directions.
test("resizing across the split preserves the draft, focus and selected answer text", async ({
  page,
}) => {
  const { asks: [item] } = await seedQuestions(1);
  if (item === undefined) throw new Error("the Inbox needs a seeded question");
  await page.setViewportSize({ height: 768, width: SPLIT_WIDTH - 1 });
  await page.goto(`/?item=${item}`);
  const answer = paneScroller(page).getByRole("textbox", { name: "Your answer", exact: true });
  await answer.fill("Keep the ledger open.");
  await answer.press("Home");
  await answer.press("ArrowRight");
  await answer.press("Shift+ArrowRight");

  for (const width of [SPLIT_WIDTH, 1279, 1280, 1279, SPLIT_WIDTH, SPLIT_WIDTH - 1]) {
    await page.setViewportSize({ height: 768, width });
    await nextFrames(page);
    await expectOpen(page, item, "the question being answered");
    await expect(answer).toBeFocused();
    await expect(answer).toHaveValue("Keep the ledger open.");
    expect(await answer.evaluate((box: HTMLTextAreaElement) => [box.selectionStart, box.selectionEnd]))
      .toEqual([1, 2]);
    await page.keyboard.type("a");
    await expect(answer).toHaveValue("Kaep the ledger open.");
    await page.keyboard.press("Shift+ArrowLeft");
    await page.keyboard.type("e");
    await page.keyboard.press("Shift+ArrowLeft");
  }
});

// SLOW(>=2s): start on a plain Inbox, without explicitly choosing an item.
test("a draft started in the automatic first pane stays open when the phone folds", async ({ page }) => {
  const { asks: [id] } = await seedQuestions(1);
  if (id === undefined) throw new Error("the Inbox needs a seeded question");
  await page.setViewportSize({ height: 768, width: SPLIT_WIDTH });
  await page.goto("/");
  await expectOpen(page, id, "the automatic first item");
  await page.setViewportSize({ height: 768, width: SPLIT_WIDTH - 1 });
  await expect(readingView(page)).toHaveCount(0);
  await expect(page.locator(`[data-inbox-row="${id}"]`)).toBeVisible();
  await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBeNull();
  await page.setViewportSize({ height: 768, width: SPLIT_WIDTH });
  await expectOpen(page, id, "the automatic first item after widening");
  const answer = paneScroller(page).getByRole("textbox", { name: "Your answer", exact: true });
  await answer.click();
  await page.keyboard.type("Keep this");
  await expect(answer).toHaveValue("Keep this");
  await page.keyboard.press("Shift+ArrowLeft");
  await page.setViewportSize({ height: 768, width: SPLIT_WIDTH - 1 });
  await expectOpen(page, id, "the automatic item being answered");
  await expect(answer).toBeFocused();
  await page.keyboard.type("n");
  await expect(answer).toHaveValue("Keep thin");
});

// SLOW(>=2s): seed the real list, then drag the divider from both sides in a touch viewport.
test("touch drags the split divider outside its visible line @phone @phone-only", async ({ page }) => {
  const { asks } = await seedQuestions(3);
  const item = asks[0];
  if (item === undefined) throw new Error("the Inbox needs a seeded question");
  await openInbox(page, SPLIT_WIDTH, 3);
  await selectRow(page, item);
  const divider = page.getByRole("separator", { name: "Resize the list" });
  const dragSide = async (side: -1 | 1) => {
    const center = await centerOf(divider);
    const start = { x: center.x + side * 20, y: center.y };
    const hits = await divider.evaluate((node, point) =>
      document.elementFromPoint(point.x, point.y) === node, start);
    expect(hits, `touch ${side * 20} px from the visible divider`).toBe(true);
    await touchDrag(page, start, { x: start.x + side * 320, y: start.y }, 0);
  };
  await dragSide(-1);
  await expect(divider).toHaveAttribute("aria-valuenow", "320");
  await expectOpen(page, item, "the item stays open while the list shrinks");
  await dragSide(1);
  const pane = await boxOf(inboxPane(page), "pane after a rightward drag");
  expect(pane.width).toBeGreaterThanOrEqual(480);
  expect(pane.width).toBeLessThanOrEqual(482);
  await expectOpen(page, item, "the item stays open while the list grows");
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

// The headless Chromium shell cannot exercise the browser's own overscroll back gesture.
const SWIPE_WINDOWS = [
  { height: 844, width: 390 },
  { height: 768, width: 1022 },
  { height: 768, width: SPLIT_WIDTH - 1 },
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
// SLOW(>=2s): five questions and two threads seeded, then three windows, each swiped through four
// times, stepped with Previous and Next, scrolled with a thumb and panned inside two blocks.
test("a swipe opens the next or the previous item @phone", async ({ baseURL }) => {
  test.slow();
  const names = ["eastern", "northern", "western", "southern", "coastal"];
  const { asks, firstIssue } = await seedQuestions(names.length, (index) =>
    wideQuestion(names[index] ?? "")
  );
  const replyIds: string[] = [];
  for (const [index, root] of [
    "The mirror's window moved an hour later last night, and nobody said why.",
    "The replica waited three hours after the drain, against the two the cap allows.",
  ].entries()) {
    const thread = await seedCommentThread(
      firstIssue,
      `${root} (${index + 1})`,
      "The window moves back tonight."
    );
    replyIds.push(replyRowId(thread));
  }
  const wide = asks[2] ?? "";
  for (const size of SWIPE_WINDOWS) {
    const named = `${size.width}x${size.height}`;
    const own = await chromium.launch({ channel: "chromium" });
    const context = await own.newContext({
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
      const moveTo = async (move: () => Promise<void>, what: string, id: string) => {
        const addresses: string[] = [];
        const record = (frame: { url: () => string }) => {
          if (frame === page.mainFrame()) addresses.push(frame.url());
        };
        page.on("framenavigated", record);
        try {
          await move();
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
      const swipeTo = (way: "left" | "right", what: string, id: string) =>
        moveTo(() => swipeItem(page, way), what, id);

      await page.goto(`/?item=${third}`);
      await opened("the third item is open", third);
      await swipeTo("left", "a swipe to the left opens the next item", fourth);
      await swipeTo("left", "a second swipe to the left opens the item after it", fifth);
      await swipeTo("right", "a swipe to the right opens the previous item", fourth);
      await swipeTo("right", "a second swipe to the right opens the third item again", third);

      const strip = view.locator("[data-inbox-reading-bar]");
      await strip.getByRole("button", { exact: true, name: "Next item" }).click();
      await opened("Next opens the item a swipe to the left opens", fourth);
      await strip.getByRole("button", { exact: true, name: "Previous item" }).click();
      await opened("Previous opens the item a swipe to the right opens", third);

      await page.goto("/");
      await expect(page.locator("[data-inbox-row]")).toHaveCount(7);
      const order = await drawnIds(page);
      const [firstReply, secondReply] = order.filter((id) => replyIds.includes(id));
      if (firstReply === undefined || secondReply === undefined) {
        throw new Error(`${named}: the default list did not draw both seeded replies`);
      }
      expect(order.indexOf(secondReply), `${named}: the seeded replies are adjacent`).toBe(
        order.indexOf(firstReply) + 1
      );
      const openReply = async (id: string) => {
        await page.goto(`/?${new URLSearchParams({ item: id })}`);
        await opened("the seeded reply is open", id);
      };
      await openReply(firstReply);
      const firstAddress = page.url();
      const agentsAddress = new URL("/agents", firstAddress).href;
      const openSecondAfterAgents = async () => {
        await page.goto(agentsAddress);
        await expect(page).toHaveURL(agentsAddress);
        await openReply(secondReply);
      };
      await test.step(`${named}: native Back returns to Agents`, async () => {
        await openSecondAfterAgents();
        await page.goBack();
        await expect(page).toHaveURL(agentsAddress);
        await expect(view).toHaveCount(0);
      });
      await test.step(`${named}: right swipe returns to the first seeded reply`, async () => {
        await openSecondAfterAgents();
        await swipeTo("right", "one right swipe returns to the first seeded reply", firstReply);
        await expect(page).toHaveURL(firstAddress);
      });
      await test.step(`${named}: Previous returns to the first seeded reply`, async () => {
        await openSecondAfterAgents();
        await moveTo(
          () => strip.getByRole("button", { exact: true, name: "Previous item" }).click(),
          "one Previous press returns to the first seeded reply",
          firstReply
        );
        await expect(page).toHaveURL(firstAddress);
      });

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
      await own.close();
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

test.describe("the middle-width Inbox", () => {
  test.use({ hasTouch: true });

  // SLOW(>=2s): native touch on a grouped Inbox in the three reported windows.
  test("the card starts within 128px and the grouped list within 176px, with 44px toolbar targets", async ({
    page,
  }) => {
    const { asks } = await seedQuestions(3);
    expect(asks).toHaveLength(3);
    expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(true);
    for (const size of [
      { height: 768, width: 1023 },
      { height: 768, width: 1024 },
      { height: 820, width: 1180 },
    ]) {
      await page.setViewportSize(size);
      await page.goto("/?group=type");
      const list = page.getByTestId("inbox-list");
      const rows = list.locator("[data-inbox-row]");
      await expect(rows).toHaveCount(asks.length);
      const first = rows.first();
      const id = await first.getAttribute("data-inbox-row");
      if (id === null) throw new Error("The first Inbox row has no address");
      const source = list.locator(`[data-inbox-row="${id}"]`);
      const fold = list.getByRole("button", { exact: true, name: "Questions (3)" });
      await expect(fold).toBeVisible();
      const firstTop = (await boxOf(first, "first row")).y;
      expect(firstTop, `${size.width}px: first row under its group heading`).toBeLessThanOrEqual(176);
      await fold.tap();
      await expect(source).toHaveCount(0);
      await fold.tap();
      await expect(source).toBeVisible();
      const toolbar = size.width < SPLIT_WIDTH ? "[data-inbox-phone-bar]" : "[data-inbox-head]";
      expect(await designFindings(page, toolbar, "presses"), `${size.width}px toolbar`).toEqual([]);
      await first.locator("time").first().tap();
      const scroller = paneScroller(page);
      const card = scroller
        .locator(":is([data-ask-card], [data-ask-record], [data-inbox-approval-question])")
        .filter({ visible: true })
        .first();
      await expect(card).toBeVisible();
      expect((await boxOf(card, "open item")).y, `${size.width}px: card top`).toBeLessThanOrEqual(128);
      if (size.width >= SPLIT_WIDTH) {
        await expect(list).toBeVisible();
        const listBox = await boxOf(list, "list");
        const paneBox = await boxOf(inboxPane(page), "reader");
        expect(listBox.x + listBox.width).toBeLessThanOrEqual(paneBox.x);
      } else {
        const strip = readingView(page).locator("[data-inbox-reading-bar]");
        expect((await boxOf(strip, "reading bar")).height).toBe(44);
        await expect(strip.getByRole("button", { name: "Next item", exact: true })).toBeEnabled();
        await strip.getByRole("button", { name: "Back to the Inbox list", exact: true }).tap();
        await expect(source).toBeFocused();
      }
    }
  });

  // SLOW(>=2s): seed a real Inbox, exercise the compressed toolbar and minimum divider at both widths.
  test("Search, active filters and compose fit the split list at its minimum width", async ({
    page,
  }, info) => {
    const { asks } = await seedQuestions(3);
    const [item] = asks;
    if (item === undefined) throw new Error("the Inbox needs a seeded question");
    for (const size of [{ height: 768, width: 1024 }, { height: 820, width: 1180 }]) {
      await page.setViewportSize(size);
      await page.goto(`/?item=${item}&priority=P0,P1,P2,P3,none&type=question,decision,approval,reply`);
      await expectOpen(page, item, "the filtered item");
      const divider = page.getByRole("separator", { name: "Resize the list" });
      await divider.dblclick();
      const head = page.locator("[data-inbox-head]");
      const search = head.getByRole("searchbox", { exact: true, name: "Search asks" });
      const filter = head.getByRole("button", { exact: true, name: "Filter · 9" });
      const compose = head.getByRole("button", { exact: true, name: "New message" });
      const more = head.getByRole("button", { exact: true, name: "More" });

      const taps = await page.evaluateHandle(() => {
        const events: string[] = [];
        for (const type of ["pointerdown", "pointerup", "pointercancel", "touchend", "click"]) {
          document.addEventListener(type, (event) => {
            const target = event.target;
            if (!(target instanceof Element)) return;
            const control = target.closest("button, hr");
            if (control === null) return;
            events.push(`${event.isTrusted ? "native" : "synthetic"} ${event.type} ${control.getAttribute("aria-label")}`);
          }, { capture: true, passive: true });
        }
        return events;
      });
      for (const narrow of [false, true]) {
        if (narrow) {
          const start = await centerOf(divider);
          await touchDrag(page, start, { x: start.x - 320, y: start.y }, 0);
          await expect(divider).toHaveAttribute("aria-valuenow", "320");
        }
        await expect(search).toBeVisible();
        const placeholderRoom = await search.evaluate((input: HTMLInputElement) => {
          const style = getComputedStyle(input);
          const canvas = document.createElement("canvas").getContext("2d");
          if (canvas === null) throw new Error("Cannot measure the Search placeholder");
          canvas.font = style.font;
          const padding = Number.parseFloat(style.paddingLeft) + Number.parseFloat(style.paddingRight);
          return input.clientWidth - padding - canvas.measureText(input.placeholder).width;
        });
        expect(placeholderRoom, `${size.width}px viewport, ${narrow ? "320 px list" : "default list"}`)
          .toBeGreaterThanOrEqual(0);
        const trailing = await boxOf(compose, "New message");
        const dividing = await boxOf(divider, "list divider");
        expect(dividing.x - trailing.x - trailing.width).toBeGreaterThanOrEqual(12);
        expect(await designFindings(page, "[data-inbox-head]", "presses")).toEqual([]);
        await nextFrames(page);
        await page.screenshot({
          animations: "disabled",
          path: info.outputPath(`${size.width}-${narrow ? "minimum" : "default"}-filters.png`),
        });

        await filter.tap();
        const events = await taps.evaluate((seen) => seen.splice(0));
        await info.attach(`${size.width}-${narrow ? "minimum" : "default"}-touch`, {
          body: JSON.stringify(events),
          contentType: "application/json",
        });
        expect(events).toContain("native pointerup Filter · 9");
        expect(events).toContain("native click Filter · 9");
        await expect(filter).toHaveAttribute("aria-expanded", "true");
        const panel = page.getByRole("dialog", { exact: true, name: "Filter" });
        await expect(panel.getByText("9 filters applied", { exact: true })).toBeVisible();
        await expect(panel.getByRole("group", { name: "Inbox section" })).toBeVisible();
        for (const [field, count] of [
          ["Priority", 5],
          ["Type", 4],
        ] as const) {
          await panel
            .getByRole("button", { exact: true, name: `Filter by ${field.toLowerCase()}` })
            .tap();
          const options = page.getByRole("listbox", { exact: true, name: `${field} options` });
          await expect(options.getByRole("option", { selected: true })).toHaveCount(count);
          await page.keyboard.press("Escape");
          await expect(options).toHaveCount(0);
        }
        await page.keyboard.press("Escape");
        await expect(panel).toHaveCount(0);
        await more.tap();
        await expect(page.getByRole("menuitemcheckbox", { name: "Done" })).toBeVisible();
        await page.keyboard.press("Escape");
        if (narrow) {
          await compose.tap();
          const message = page.getByRole("dialog", { exact: true, name: "New message" });
          await expect(message).toBeVisible();
          await page.keyboard.press("Escape");
          await expect(message).toHaveCount(0);
        }
      }
      await taps.dispose();
      await search.fill("The mirror replays the ledger");
      await expect(search).toBeFocused();
      await expect(search).toHaveValue("The mirror replays the ledger");
    }
  });
});

async function expectCompactRows(page: Page, width: number, height: number): Promise<void> {
  const ids =
    await test.step("set up an ungrouped list with one question and one reply", async () => {
      await setLiveSessions([THREAD_SESSION]);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Mirror retries" });
      const ask = await createAsk(
        issue.key,
        {
          question:
            "The mirror has drifted from the ledger twice this month. A replay would cost the eastern region a whole day of its writes. Do we replay it now, or wait for the next freeze?",
        },
        asSession()
      );
      const audit = await createIssue({ project: "CORE", title: "Audit clock" });
      const reply = await seedCommentThread(
        audit.key,
        "Please fix the flaky clock test before the freeze.",
        "Done: the clock test is green, and it now waits for the mirror's clock before it reads."
      );
      const expected = [ask.id, replyRowId(reply)].sort();

      await page.setViewportSize({ width, height });
      await page.goto("/?group=none");
      await expect.poll(async () => (await drawnIds(inboxList(page))).sort()).toEqual(expected);
      for (const id of expected) await expect(inboxRow(page, id)).toBeVisible();
      if (width === 1440) await expect(inboxPane(page)).toBeVisible();
      else await expect(readingView(page)).toHaveCount(0);
      return expected;
    });

  await nextFrames(page);
  const boxes = await inboxList(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) =>
      rows.map((row) => {
        const { top, bottom, height } = row.getBoundingClientRect();
        return { id: row.getAttribute("data-inbox-row"), top, bottom, height };
      })
    );
  expect(boxes.map(({ id }) => id).sort()).toEqual(ids);
  for (const box of boxes) {
    expect.soft(box.height, `${width} px: rendered height of row ${box.id}`).toBe(56);
  }
  const [first, second] = boxes;
  if (first === undefined || second === undefined) throw new Error("Expected two measured rows");
  expect(
    Math.abs(second.top - first.bottom),
    `${width} px: gap between the rows`
  ).toBeLessThanOrEqual(0.5);
}

// SLOW(>=2s): seed a question and a reply, then measure the real list beside its reading pane.
test("Inbox rows are 56 px tall at 1440 px", async ({ page }) => {
  await expectCompactRows(page, 1440, 900);
});

// SLOW(>=2s): seed a question and a reply, then measure the real phone list.
test("Inbox rows are 56 px tall at 390 px @phone @phone-only", async ({ page }) => {
  await expectCompactRows(page, 390, 844);
});

// SLOW(>=2s): seed a document question and read the actual text box in the phone Inbox.
test("a long document reference ellipsizes inside its phone Inbox row @phone @phone-only", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const name = "Runbook for restoring the delayed regional ledger";
  const question = "Keep the runbook in the repository?";
  const asker = asSession();
  const runbook = await createProjectDocument("CORE", { content: "# Runbook\n", name }, asker);
  const ask = await createArtifactAsk(runbook.artifact.id, { question }, asker);

  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/?group=none");
  await page.evaluate(() => document.fonts.ready.then(() => {}));
  expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(true);
  const label = `CORE · ${name}`;
  const reference = inboxRow(page, ask.id).getByRole("link", { name: label, exact: true });
  const text = reference.getByText(label, { exact: true });
  await expect(text).toBeVisible();

  const geometry = await text.evaluate((node) => {
    const link = node.closest("a");
    const slot = node.closest('[data-row-part="key"]');
    if (link === null || slot === null) throw new Error("missing document reference or row slot");
    const css = getComputedStyle(node);
    return {
      linkRight: link.getBoundingClientRect().right,
      slotRight: slot.getBoundingClientRect().right,
      textRight: node.getBoundingClientRect().right,
      clientWidth: node.clientWidth,
      scrollWidth: node.scrollWidth,
      textOverflow: css.textOverflow,
      overflow: css.overflowX,
      whiteSpace: css.whiteSpace,
    };
  });
  expect(
    geometry.linkRight,
    "the phone document link stays within its ellipsis slot"
  ).toBeLessThanOrEqual(geometry.slotRight + 0.5);
  expect(geometry.textRight).toBeLessThanOrEqual(geometry.slotRight + 0.5);
  expect(geometry.clientWidth).toBeGreaterThan(0);
  expect(geometry.scrollWidth, "the seeded link needs to ellipsize").toBeGreaterThan(
    geometry.clientWidth
  );
  expect(geometry).toMatchObject({
    textOverflow: "ellipsis",
    overflow: "hidden",
    whiteSpace: "nowrap",
  });
});

// SLOW(>=2s): seed a blocking question, then measure the rendered row at seven widths.
test("the compact Inbox fits its whole Blocking badge and timestamp without overlap", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror retries" });
  const ask = await createAsk(
    issue.key,
    { question: "Should the freeze block the mirror?", urgency: "blocking" },
    asSession()
  );
  await page.goto("/?group=none");
  await page.evaluate(() => document.fonts.ready.then(() => {}));
  const row = inboxRow(page, ask.id);
  const badge = row.getByText("Blocking", { exact: true }).and(row.locator("[data-inbox-urgency]"));
  const time = row.locator("time");
  await expect(badge).toBeVisible();
  await expect(time).toBeVisible();

  for (const width of [390, 768, 1023, 1024, 1279, 1280, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    await nextFrames(page);
    const [pill, stamp, slot, frame] = await Promise.all([
      badge.boundingBox(),
      time.boundingBox(),
      row.locator('[data-row-part="urgency"]').boundingBox(),
      row.boundingBox(),
    ]);
    if (!pill || !stamp || !slot || !frame) throw new Error(`${width} px: missing compact row box`);
    const fits = (inner: typeof pill, outer: typeof frame) =>
      inner.x >= outer.x &&
      inner.x + inner.width <= outer.x + outer.width &&
      inner.y >= outer.y &&
      inner.y + inner.height <= outer.y + outer.height;
    const overlaps =
      pill.x < stamp.x + stamp.width &&
      stamp.x < pill.x + pill.width &&
      pill.y < stamp.y + stamp.height &&
      stamp.y < pill.y + pill.height;
    expect.soft(fits(pill, slot), `${width} px: Blocking fits its slot`).toBe(true);
    expect.soft(fits(pill, frame), `${width} px: Blocking stays inside the row`).toBe(true);
    expect.soft(fits(stamp, frame), `${width} px: time stays inside the row`).toBe(true);
    expect.soft(overlaps, `${width} px: Blocking overlaps the time`).toBe(false);
  }
});

async function expectItemAddress(page: Page, id: string | null): Promise<void> {
  await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(id);
}

// SLOW(>=2s): seed three questions, open and step through them, then resize across both layouts.
test("Inbox row focus and the open item survive keyboard steps and resizing", async ({ page }) => {
  await seedInbox();
  await page.setViewportSize({ width: 390, height: 844 });
  await openKeyboardInbox(page);
  const [first, second, third] = await drawnIds(inboxList(page));
  if (!first || !second || !third) throw new Error("Expected three seeded questions");
  const firstRow = inboxRow(page, first);
  const secondRow = inboxRow(page, second);

  await firstRow.focus();
  const phoneScroll = await page.evaluate(() => window.scrollY);
  await expect(firstRow).toBeFocused();
  await page.keyboard.press("j");
  await expect(secondRow).toBeFocused();
  await page.keyboard.press("k");
  await expect(firstRow).toBeFocused();
  await expect(readingView(page)).toHaveCount(0);
  await expectItemAddress(page, null);
  expect(await page.evaluate(() => window.scrollY)).toBe(phoneScroll);

  await selectRow(page, second);
  await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", second);
  await expectItemAddress(page, second);
  await paneScroller(page).focus();
  await expect(paneScroller(page)).toBeFocused();
  await page.keyboard.press("j");
  await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", third);
  await expectItemAddress(page, third);
  await page.keyboard.press("k");
  await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", second);
  await expectItemAddress(page, second);

  await page.setViewportSize({ width: 1440, height: 900 });
  await expect(inboxPane(page)).toBeVisible();
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", second);
  await expect(selectedRow(page)).toBeVisible();
  await expectItemAddress(page, second);
  await secondRow.focus();
  const listScroll = await inboxList(page).evaluate((list) => list.scrollTop);
  await page.keyboard.press("j");
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", third);
  await expect(selectedRow(page)).toBeFocused();
  await expectItemAddress(page, third);
  await page.keyboard.press("k");
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", second);
  await expect(selectedRow(page)).toBeFocused();
  await expectItemAddress(page, second);
  expect(await inboxList(page).evaluate((list) => list.scrollTop)).toBe(listScroll);

  await page.setViewportSize({ width: 390, height: 844 });
  await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", second);
  await expectItemAddress(page, second);
  await backToList(page);
  await expect(secondRow).toBeVisible();
});
