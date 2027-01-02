/**
 * The Inbox page's two layouts by the window's width, as measured: from one split width the list
 * and the reading pane stand side by side, and below it the phone layout draws the list under its
 * one bar and an opened item under its one strip. Side by side, no vertical band of the Inbox is
 * left empty, the divider keeps the list and the pane readable, the head above them is one row,
 * and the opened question's card takes the pane's whole width (spec R7, R8, R2). The keys and the
 * swipe are `inbox-layout-widths.e2e.ts`'s.
 * @stack stub each row resizes the window over one fixed Inbox and reads the boxes the page draws,
 * so a recording of the Inbox's reads answers it
 */

import { setDefaultFont } from "./default-font";
import { designFindings, expectDesignAudits } from "./design-audits";
import { expectTimeout } from "./expect-timeout";
import { nextFrames } from "./frames";
import {
  boxOf,
  HEIGHT,
  LAYOUT_ITEMS,
  type LayoutItems,
  openInbox,
  recordNumbers,
  seedLayouts,
} from "./inbox-layout-widths";
import {
  dragDividerTo,
  inboxPane,
  inboxRow,
  readingView,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import { COMPACT_VIEWPORT_WIDTH, holdReadMarks } from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { NAVIGATION } from "./page-column";
import { PHONE_LAYOUT_WIDTH, SPLIT_WIDTH } from "./reading-pane";
import { settledValue, settlesWithin } from "./settled";
import { stubbed } from "./stub/stub-test";
import { expect, type Locator, type Page, type TestInfo } from "./test";

/** Every layout row's seed: the twelve items c-two-layouts and c-no-empty-band read, then a
 *  question three sentences long and one naming CORE-1 by its reference (`seedLayouts`). */
const test = stubbed(seedLayouts);

/** R7: the widest window the phone layout may still draw, and the smallest list and pane. */
const SPLIT_AT_MOST = 1100;
const LIST_AT_LEAST = 320;
const PANE_AT_LEAST = 480;
/** R7: the widest vertical band of the Inbox that may hold no text, control or picture. */
const BAND_AT_MOST = 64;

/**
 * The layout the Inbox draws at the window's width now, once two reads agree: `side` where the
 * list and the reading pane are both shown and neither covers the other, `phone` where the phone
 * layout's bar stands over the list and the opened item is its phone reading view under its one
 * strip. Anything else is named as found, for the failure. Each read waits two frames of its own,
 * so the reads follow one another with no gap.
 */
async function layoutNow(page: Page): Promise<string> {
  const what = `the layout at ${page.viewportSize()?.width}x${HEIGHT}`;
  const reads = await settlesWithin(
    page.evaluate(async (timeout) => {
      const twoFrames = () => {
        const frames = Promise.withResolvers<void>();
        requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
        return frames.promise;
      };
      const shown = (element: Element | null) =>
        element?.checkVisibility() === true && element.getBoundingClientRect().width > 0;
      const read = (): string => {
        const list = document.querySelector('[data-testid="inbox-list"]');
        const pane = document.querySelector('[data-testid="inbox-pane"]');
        const view = document.querySelector('[data-testid="inbox-reading-view"]');
        const bar = document.querySelector("[data-inbox-phone-bar]");
        if (view !== null) {
          if (view.querySelector("[data-inbox-reading-bar]") === null) {
            return "main's ReadingView (a reading view with no strip) in place of the list";
          }
          if (bar === null || list === null)
            return "a phone reading view with no phone bar over a list";
          if ((bar.compareDocumentPosition(list) & Node.DOCUMENT_POSITION_FOLLOWING) === 0) {
            return "a phone reading view whose phone bar does not stand over the list";
          }
          if (shown(list)) return "a phone reading view beside a shown list";
          return shown(view) ? "phone" : "a phone reading view that is not shown";
        }
        if (shown(list) && shown(pane) && list !== null && pane !== null) {
          if (bar !== null) return "the list and the pane under the phone bar";
          const left = list.getBoundingClientRect();
          const right = pane.getBoundingClientRect();
          if (left.right > right.left + 0.5) {
            return `the list (${Math.round(left.left)}..${Math.round(left.right)} px) over the pane (${Math.round(right.left)}..${Math.round(right.right)} px)`;
          }
          return "side";
        }
        return `neither layout: the list ${shown(list) ? "shown" : "hidden"}, the pane ${pane === null ? "absent" : shown(pane) ? "shown" : "hidden"} and no reading view`;
      };
      const end = performance.now() + timeout;
      await twoFrames();
      let now = read();
      let last: string;
      do {
        last = now;
        await twoFrames();
        if (performance.now() > end) return { agreed: false, layout: last };
        now = read();
      } while (now !== last);
      return { agreed: true, layout: now };
    }, expectTimeout),
    expectTimeout
  );
  if (reads.state === "failed") throw reads.error;
  if (reads.state === "timed-out" || !reads.value.agreed) {
    const last = reads.state === "timed-out" ? "" : `; the last read ${reads.value.layout}`;
    throw new Error(
      `${what}: two reads two frames apart never agreed within ${expectTimeout} ms${last}`
    );
  }
  return reads.value.layout;
}

/**
 * The sidebar on a fresh load of the Inbox at `width`, against R1's last sentence: below 1280 px
 * a drawer, whose navigation stays hidden until the Menu button opens it, and at 1280 px docked
 * beside the Inbox with no Menu button. The page is loaded with no item in its address, so below
 * the split width the list and its bar are drawn and the bar's Menu with them.
 */
async function expectSidebar(page: Page, width: number): Promise<void> {
  await openInbox(page, width, LAYOUT_ITEMS);
  const at = `at ${width}x${HEIGHT}`;
  const navigation = page.locator(NAVIGATION);
  const menu = page.getByRole("button", { name: "Open navigation" });
  if (width >= COMPACT_VIEWPORT_WIDTH) {
    await expect
      .soft(navigation.and(page.locator(':not([role="dialog"])')), `${at} the sidebar is docked`)
      .toBeVisible();
    await expect.soft(menu, `${at} the sidebar draws no Menu button`).toHaveCount(0);
    return;
  }
  await expect
    .soft(navigation, `${at} the sidebar is a drawer, its navigation hidden until Menu opens it`)
    .toBeHidden();
  // The Menu is what the click below presses, so a sidebar that draws none ends the row here.
  await expect(menu, `${at} the sidebar's drawer has its Menu button`).toBeVisible();
  await menu.click();
  await expect
    .soft(page.getByRole("dialog", { name: "Navigation" }), `${at} Menu opens the sidebar's drawer`)
    .toBeVisible();
}

/** The widths of the list's column and the pane's box, once two reads agree. The list's column
 *  is its grid track: the list's box reaches 20 px past it into the page's inset (its negative
 *  left margin), room for a row checkbox's press square. */
function columnWidths(page: Page, what: string): Promise<{ list: number; pane: number }> {
  return settledValue(what, () =>
    page.evaluate(() => {
      const list = document.querySelector('[data-testid="inbox-list"]');
      const pane = document.querySelector('[data-testid="inbox-pane"]');
      if (list === null || pane === null) return { list: 0, pane: 0 };
      const reach = Number.parseFloat(getComputedStyle(list).marginLeft);
      return {
        list: Math.round(list.getBoundingClientRect().width + reach),
        pane: Math.round(pane.getBoundingClientRect().width),
      };
    })
  );
}

const SWEEP_PAGES = 3;

async function layoutsAcross(
  pages: readonly Page[],
  widths: readonly number[]
): Promise<Map<number, string>> {
  const span = Math.ceil((widths.length - 1) / pages.length);
  const read = new Map<number, string>();
  const sweeps = await Promise.allSettled(
    pages.map(async (sweeper, index) => {
      for (const width of widths.slice(index * span, (index + 1) * span + 1)) {
        await sweeper.setViewportSize({ height: HEIGHT, width });
        const layout = await layoutNow(sweeper);
        const before = read.get(width);
        read.set(
          width,
          before === undefined || before === layout
            ? layout
            : `${before} in one page and ${layout} in the next`
        );
      }
    })
  );
  const failed = sweeps.find(
    (sweep): sweep is PromiseRejectedResult => sweep.status === "rejected"
  );
  if (failed !== undefined) throw failed.reason;
  return new Map(widths.map((width) => [width, read.get(width) ?? "not read"]));
}

// R7: one split width W of at most 1100 px: side by side at every width from W up, the phone
// layout below it, read every 2 px from 768 px to 1440 px, 1146x900 - a third of an ultrawide -
// among them. At W - 2 px, W, 1146, 1278 and 1280 px the sidebar is a drawer below 1280 px and
// docked at 1280 px. At W and at 1280 px the divider keeps the list 320 px and the pane 480 px
// wide at its default place and at both ends of a drag.
// SLOW(>=2s): the layout read at 337 widths, five loads read for the sidebar, and six divider
// places.
async function twoLayouts(
  page: Page,
  stubPage: () => Promise<Page>,
  testInfo: TestInfo
): Promise<void> {
  const numbers: Record<string, number> = {};
  try {
    const extra = await Promise.all(Array.from({ length: SWEEP_PAGES - 1 }, () => stubPage()));
    const opened = async (sweeper: Page, third?: string) => {
      await openInbox(sweeper, 1440, LAYOUT_ITEMS);
      const picked = third ?? (await drawnIds(sweeper))[2] ?? "";
      await selectRow(sweeper, picked);
      return picked;
    };
    const third = await opened(page);
    for (const sweeper of extra) await opened(sweeper, third);

    const widths = Array.from({ length: 337 }, (_, index) => 768 + 2 * index);
    const layouts = await layoutsAcross([page, ...extra], widths);
    for (const sweeper of extra) await sweeper.close();
    await page.setViewportSize({ height: HEIGHT, width: 1146 });
    layouts.set(1146, await layoutNow(page));
    // The owner's own width, a third of an ultrawide, is named on its own: the list below names
    // only the first widths that read neither layout. The layout checks are soft, so a row whose
    // layouts fail still reads the sidebar and the divider and names what it finds there.
    expect
      .soft(layouts.get(1146), `the layout at 1146x${HEIGHT}, a third of an ultrawide`)
      .toBe("side");
    const others = [...layouts].filter(([, layout]) => layout !== "side" && layout !== "phone");
    expect
      .soft(
        others.slice(0, 5).map(([width, layout]) => `at ${width}x${HEIGHT}: ${layout}`),
        "every width reads one of the two layouts"
      )
      .toEqual([]);
    const split = widths.find((width) => layouts.get(width) === "side");
    if (split === undefined) throw new Error("no width from 768 px to 1440 px reads side by side");
    numbers.splitWidth = split;
    console.log(`split width: ${split} px`);
    const misplaced = widths
      .filter((width) => (layouts.get(width) === "side") !== width >= split)
      .map((width) => `at ${width}x${HEIGHT}: ${layouts.get(width)}`);
    expect
      .soft(misplaced, `side by side from ${split} px up and the phone layout below it`)
      .toEqual([]);
    expect.soft(split, "the split width").toBeLessThanOrEqual(SPLIT_AT_MOST);
    expect
      .soft(split, "the split width the other rows of this suite read at (`SPLIT_WIDTH`)")
      .toBe(SPLIT_WIDTH);

    const sidebarWidths = [
      split - 2,
      split,
      1146,
      COMPACT_VIEWPORT_WIDTH - 2,
      COMPACT_VIEWPORT_WIDTH,
    ];
    for (const width of sidebarWidths) await expectSidebar(page, width);

    for (const width of [split, COMPACT_VIEWPORT_WIDTH]) {
      await page.setViewportSize({ height: HEIGHT, width });
      expect(await layoutNow(page), `the layout at ${width}x${HEIGHT}`).toBe("side");
      const divider = page.getByTestId("inbox-pane-divider");
      await divider.dblclick();
      const places: [string, () => Promise<void>][] = [
        ["at its default place", async () => {}],
        ["dragged to the window's left edge", () => dragDividerTo(page, 0)],
        ["dragged to the window's right edge", () => dragDividerTo(page, width - 1)],
      ];
      for (const [place, move] of places) {
        await move();
        const { list, pane } = await columnWidths(page, `the columns at ${width} px ${place}`);
        numbers[`list ${width} ${place}`] = list;
        numbers[`pane ${width} ${place}`] = pane;
        expect
          .soft(list, `at ${width}x${HEIGHT} with the divider ${place}, the list's width in px`)
          .toBeGreaterThanOrEqual(LIST_AT_LEAST);
        expect
          .soft(pane, `at ${width}x${HEIGHT} with the divider ${place}, the pane's width in px`)
          .toBeGreaterThanOrEqual(PANE_AT_LEAST);
      }
    }
  } finally {
    await recordNumbers(testInfo, numbers);
  }
}

// The divider's limits where the columns and the divider mount in one commit: an item opened
// below the split width, then the window widened past it. The divider's largest value is the
// widest list that leaves the pane its minimum, and its value is the list's drawn width, also
// after ArrowRight asks for a wider list than the grid can draw.
async function dividerLimitsAfterWidening(page: Page, scene: LayoutItems): Promise<void> {
  const ask = scene.asks[0];
  await openInbox(page, PHONE_LAYOUT_WIDTH, LAYOUT_ITEMS);
  await selectRow(page, ask);
  await page.setViewportSize({ height: HEIGHT, width: COMPACT_VIEWPORT_WIDTH });
  const at = `${COMPACT_VIEWPORT_WIDTH} px`;
  const divider = page.getByTestId("inbox-pane-divider");
  await expect(divider, `the divider at ${at}`).toBeVisible();
  await divider.focus();
  await page.keyboard.press("ArrowRight");
  const { list } = await columnWidths(page, `the columns at ${at} after ArrowRight`);
  const aria = await settledValue(`the divider's values at ${at}`, () =>
    divider.evaluate((line) => ({
      max: line.getAttribute("aria-valuemax"),
      now: line.getAttribute("aria-valuenow"),
    }))
  );
  expect
    .soft(
      Math.abs(Number(aria.max) - list),
      `the divider's largest value (${aria.max}) against the list's drawn width, ${list} px`
    )
    .toBeLessThanOrEqual(1);
  expect
    .soft(
      Math.abs(Number(aria.now) - list),
      `the divider's value (${aria.now}) against the list's drawn width, ${list} px`
    )
    .toBeLessThanOrEqual(1);
}

async function restoreDraggedListWidth(page: Page): Promise<void> {
  await openInbox(page, COMPACT_VIEWPORT_WIDTH, LAYOUT_ITEMS);
  await dragDividerTo(page, COMPACT_VIEWPORT_WIDTH - 1);
  const { list } = await columnWidths(page, "the list after dragging the divider to the right");
  await openInbox(page, 1440, LAYOUT_ITEMS);
  const reloaded = await columnWidths(page, "the list after reopening the Inbox at 1440 px");
  expect(reloaded.list, "the saved list width after reopening the Inbox").toBe(list);
}

/**
 * The widest vertical band of the Inbox that no text, picture or painted control crosses, from the
 * top of the list to the bottom of the window and between the sidebar's right edge (the window's
 * left edge where no sidebar stands) and the window's right edge. A text counts by the boxes of
 * its lines and a picture (`img`, `svg`, `canvas`) by its box. A control counts by its border box
 * only where its computed style paints that box: a background colour that is not transparent, a
 * background image, a border wider than 0 px whose colour is not transparent, or an outline wider
 * than 0 px. A control that paints none counts only by the text and pictures inside it, as a
 * reader sees it: the box of a row's issue link, which grows to fill its row, fills no band. Only
 * what is drawn counts: a box is cut to every scroller around it, and an element hidden or cut to
 * nothing counts for nothing. The failure names the boxes on each side of the band.
 */
function widestEmptyBand(
  page: Page
): Promise<{ after: string; before: string; left: number; width: number }> {
  return page.evaluate(() => {
    const describe = (element: Element | null): string => {
      if (element === null) return "the window's edge";
      const marks = [...element.attributes]
        .filter(({ name }) => name.startsWith("data-") || name === "aria-label")
        .map(({ name, value }) => (value === "" ? name : `${name}="${value.slice(0, 60)}"`));
      const words = (element.textContent ?? "").trim().slice(0, 40);
      return `<${element.tagName.toLowerCase()}${marks.length === 0 ? "" : ` ${marks.join(" ")}`}>${words === "" ? "" : ` "${words}"`}`;
    };
    // The page cannot lay itself out again inside this one synchronous read, so each element's
    // two answers - whether it or an ancestor hides it, and the box its scrollers cut it to - are
    // read once and kept for this read alone.
    const hidden = new Map<Element, boolean>();
    const unseen = (element: Element | null): boolean => {
      if (element === null) return false;
      const known = hidden.get(element);
      if (known !== undefined) return known;
      const style = getComputedStyle(element);
      const answer =
        style.display === "none" ||
        style.visibility !== "visible" ||
        style.opacity === "0" ||
        style.clip === "rect(0px, 0px, 0px, 0px)" ||
        style.clipPath === "inset(50%)" ||
        unseen(element.parentElement);
      hidden.set(element, answer);
      return answer;
    };
    const painted = (color: string) => color !== "transparent" && !/,\s*0\)$/.test(color);
    const paintsBox = (element: Element): boolean => {
      const style = getComputedStyle(element);
      if (painted(style.backgroundColor) || style.backgroundImage !== "none") return true;
      if (style.outlineStyle !== "none" && Number.parseFloat(style.outlineWidth) > 0) return true;
      return (["Top", "Right", "Bottom", "Left"] as const).some(
        (side) =>
          Number.parseFloat(style[`border${side}Width`]) > 0 &&
          style[`border${side}Style`] !== "none" &&
          painted(style[`border${side}Color`])
      );
    };

    const main = document.querySelector("#main-content");
    const list = document.querySelector('[data-testid="inbox-list"]');
    if (main === null || list === null) throw new Error("the Inbox's list is not drawn");
    const sidebar = document.querySelector('aside[aria-label="Navigation"]');
    const sidebarBox = sidebar?.getBoundingClientRect();
    const left = sidebarBox === undefined || sidebarBox.width === 0 ? 0 : sidebarBox.right;
    const right = window.innerWidth;
    const top = list.getBoundingClientRect().top;
    const bottom = window.innerHeight;

    const spans: { element: Element; from: number; to: number }[] = [];
    type Cut = { bottom: number; left: number; right: number; top: number };
    const cuts = new Map<Element, Cut>();
    /** The box the scrollers around `element` cut it to: each ancestor whose overflow is not
     *  visible either way cuts it to that ancestor's box. */
    const cutAround = (element: Element): Cut => {
      const known = cuts.get(element);
      if (known !== undefined) return known;
      const parent = element.parentElement;
      let cut: Cut = {
        bottom: Number.POSITIVE_INFINITY,
        left: Number.NEGATIVE_INFINITY,
        right: Number.POSITIVE_INFINITY,
        top: Number.NEGATIVE_INFINITY,
      };
      if (parent !== null) {
        cut = cutAround(parent);
        const style = getComputedStyle(parent);
        if (style.overflowX !== "visible" || style.overflowY !== "visible") {
          const box = parent.getBoundingClientRect();
          cut = {
            bottom: Math.min(cut.bottom, box.bottom),
            left: Math.max(cut.left, box.left),
            right: Math.min(cut.right, box.right),
            top: Math.max(cut.top, box.top),
          };
        }
      }
      cuts.set(element, cut);
      return cut;
    };
    const add = (element: Element, box: DOMRect) => {
      const cut = cutAround(element);
      const from = Math.max(box.left, cut.left, left);
      const to = Math.min(box.right, cut.right, right);
      const high = Math.max(box.top, cut.top);
      const low = Math.min(box.bottom, cut.bottom);
      if (to > from && Math.min(low, bottom) > Math.max(high, top))
        spans.push({ element, from, to });
    };
    const walker = document.createTreeWalker(main, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const parent = node.parentElement;
      if (parent === null || (node.textContent ?? "").trim() === "" || unseen(parent)) continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      for (const box of range.getClientRects()) add(parent, box);
    }
    const roles = [
      "button",
      "checkbox",
      "combobox",
      "link",
      "listbox",
      "menuitem",
      "menuitemcheckbox",
      "menuitemradio",
      "option",
      "radio",
      "scrollbar",
      "searchbox",
      "slider",
      "spinbutton",
      "switch",
      "tab",
      "textbox",
      "treeitem",
    ];
    const controls = `button, a, input, select, textarea, ${roles.map((role) => `[role="${role}"]`).join(", ")}`;
    for (const element of main.querySelectorAll(`img, svg, canvas, ${controls}`)) {
      if (unseen(element)) continue;
      if (!element.matches("img, svg, canvas") && !paintsBox(element)) {
        continue;
      }
      add(element, element.getBoundingClientRect());
    }

    spans.sort((one, other) => one.from - other.from);
    let reach = left;
    let reached: Element | null = null;
    let widest = { after: null as Element | null, before: null as Element | null, left, width: 0 };
    for (const span of spans) {
      if (span.from - reach > widest.width) {
        widest = { after: span.element, before: reached, left: reach, width: span.from - reach };
      }
      if (span.to > reach) [reach, reached] = [span.to, span.element];
    }
    if (right - reach > widest.width) {
      widest = { after: null, before: reached, left: reach, width: right - reach };
    }
    return {
      after: describe(widest.after),
      before: describe(widest.before),
      left: Math.round(widest.left),
      width: Math.round(widest.width),
    };
  });
}

// R7: from the split width to 2560 px, with a short ask, a reply and a long document open in
// turn, no vertical band of the Inbox wider than 64 px holds no text, control or picture.
async function noEmptyBand(page: Page, scene: LayoutItems, testInfo: TestInfo): Promise<void> {
  const numbers: Record<string, number> = {};
  const opened: [string, string, string][] = [
    ["a short ask", scene.short, "Ship it today?"],
    ["a reply", scene.reply, "the clock test is green"],
    ["a long document", scene.doc, "Paragraph 1:"],
  ];
  try {
    for (const [width, height] of [
      [SPLIT_WIDTH, HEIGHT],
      [1440, 900],
      [1920, 1080],
      [2560, 1440],
    ] as const) {
      await page.setViewportSize({ height, width });
      for (const [item, id, words] of opened) {
        // The item opens by its address, which every build of the Inbox reads the same way, and
        // the pointer rests off the list, so no row draws the controls a hover shows.
        await page.goto(`/?item=${id}`);
        await expect(page.locator("[data-inbox-row]")).toHaveCount(LAYOUT_ITEMS);
        await page.mouse.move(0, 0);
        // The words the column shows, not a hidden name that holds them too: a shared list's
        // trigger carries its own name in a `hidden` span (Snooze, the issue key and its title),
        // which `getByText` matches and no reader sees.
        await expect(
          inboxPane(page).getByText(words).filter({ visible: true }).first()
        ).toBeVisible();
        const band = await settledValue(`the bands at ${width}x${height} with ${item} open`, () =>
          widestEmptyBand(page)
        );
        numbers[`${width}x${height} ${item}`] = band.width;
        expect
          .soft(
            band.width,
            `at ${width}x${height} with ${item} open, an empty band ${band.width} px wide at x = ${band.left} px, between ${band.before} and ${band.after}`
          )
          .toBeLessThanOrEqual(BAND_AT_MOST);
      }
    }
  } finally {
    await recordNumbers(testInfo, numbers);
  }
}

/** The windows row 27 reads the head in: the split width at a laptop's 768 px height, and
 *  1180x820, each with touch on. */
const HEAD_WINDOWS = [
  { height: 768, width: SPLIT_WIDTH },
  { height: 820, width: 1180 },
] as const;

const FIRST_ROW_AT_MOST = 176;

/** The smallest press target of a control under a finger. */
const TOUCH_TARGET = 44;

const HEADING_HEIGHT = { mouse: 36, touch: TOUCH_TARGET } as const;

/** Where row 9 reads group headings: the Inbox's band headings, and a grouped table's heading
 *  lines (`ListGroupRow`'s `table` form, which carries `data-hand-off-container`). */
const HEADINGS = {
  inbox: {
    lines: '[data-testid="inbox-list"] li:has(> h2)',
    named: "heading",
    type: "12px 16px 600 normal none",
  },
  table: {
    lines: "tr[data-hand-off-container]",
    named: "table heading",
    type: "14px 20px 600 normal none",
  },
} as const;

async function expectCompactHeadings(
  page: Page,
  named: string,
  numbers: Record<string, number>,
  where: keyof typeof HEADINGS,
  touch: boolean
): Promise<void> {
  const { lines, named: kind, type } = HEADINGS[where];
  const headings = page.locator(lines);
  await expect(headings.first(), `${named}: a ${kind}`).toBeVisible();
  const heights = await headings.evaluateAll((all) =>
    all.map((each) => Math.round(each.getBoundingClientRect().height))
  );
  numbers[`${kind} ${named}`] = Math.max(...heights);
  expect
    .soft(
      [...new Set(heights)],
      `${named}: the height of each ${kind}, of ${heights.join(", ")} px`
    )
    .toEqual([touch ? HEADING_HEIGHT.touch : HEADING_HEIGHT.mouse]);
  const types = await headings.locator("button[aria-expanded]").evaluateAll((all) =>
    all.map((toggle) => {
      const style = getComputedStyle(toggle);
      return [
        style.fontSize,
        style.lineHeight,
        style.fontWeight,
        style.letterSpacing,
        style.textTransform,
      ].join(" ");
    })
  );
  expect
    .soft(
      [...new Set(types)],
      `${named}: size, line, weight, letter spacing and capitals of each ${kind}`
    )
    .toEqual([type]);
  if (!touch) return;
  const presses = await headings.locator("button[aria-expanded]").evaluateAll((all) =>
    all.map((button) => {
      const box = button.getBoundingClientRect();
      const before = getComputedStyle(button, "::before");
      const drawn = (value: string) => (value.endsWith("px") ? Number.parseFloat(value) : 0);
      return Math.round(
        Math.min(
          Math.max(box.width, drawn(before.width)),
          Math.max(box.height, drawn(before.height))
        )
      );
    })
  );
  const least = Math.min(...presses);
  expect(presses.length, `${named}: every measured ${kind} has a fold toggle`).toBe(heights.length);
  numbers[`${kind} press ${named}`] = least;
  expect
    .soft(least, `${named}: the ${kind}'s toggle takes a press of ${least} px under a finger`)
    .toBeGreaterThanOrEqual(TOUCH_TARGET);
}

/** Each control of the page's head as it is drawn: its name, its box, the line it is centred on,
 *  and its press square - the larger of its box and the box its `::after` draws, which a design
 *  control lays over itself under a finger (`styles.css`'s `--bar-control-target`). Hidden
 *  controls and the bar's closed popovers are not read. */
function headControls(page: Page) {
  return page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>("[data-inbox-head] :is(button, a, input)")]
      .filter((element) => element.getClientRects().length > 0 && element.checkVisibility())
      .map((element) => {
        const box = element.getBoundingClientRect();
        const after = getComputedStyle(element, "::after");
        const drawn = (value: string) => (value.endsWith("px") ? Number.parseFloat(value) : 0);
        const pressed = after.content === "none" || after.content === "" ? null : after;
        return {
          bottom: Math.round(box.bottom),
          centre: Math.round(box.top + box.height / 2),
          height: Math.round(box.height),
          name:
            element.getAttribute("aria-label") ??
            element.getAttribute("placeholder") ??
            (element.textContent ?? "").trim().slice(0, 40),
          pressHeight: Math.round(Math.max(box.height, drawn(pressed?.height ?? ""))),
          pressWidth: Math.round(Math.max(box.width, drawn(pressed?.width ?? ""))),
          width: Math.round(box.width),
        };
      })
  );
}

// c-fixes row 27 (spec R2), the part this task changes: from the split width the page draws no
// title a reader sees, the search box and the Inbox's controls stand on one row with the Blocked
// line a control in it, each control takes a press of at least 44 by 44 px under a finger, and
// the list's first row starts within 176 px of the window's top, under the first band's heading
// (`FIRST_ROW_AT_MOST`). Row 8 measures the opened card separately.
// SLOW(>=2s): two windows, each with an item open and every control of the head read. A step of
// the merged row with touch below.
async function row27(page: Page, scene: LayoutItems, testInfo: TestInfo): Promise<void> {
  const open = scene.asks[0];
  const numbers: Record<string, number> = {};
  try {
    await eachHeadWindow();
  } finally {
    await recordNumbers(testInfo, numbers);
  }
  async function eachHeadWindow(): Promise<void> {
    for (const size of HEAD_WINDOWS) {
      const named = `${size.width}x${size.height}`;
      await page.setViewportSize(size);
      await page.goto(`/?item=${open}`);
      const card = page.locator(`[data-ask-card="${open}"]`).filter({ visible: true }).first();
      await expect(card, `${named}: the opened item's card`).toBeVisible();
      await nextFrames(page);

      const controls = await settledValue(`${named}: the head's controls`, () =>
        headControls(page)
      );
      const drawn = controls
        .map(
          (control) =>
            `${control.name} ${control.width}x${control.height} centred on ${control.centre}`
        )
        .join(", ");
      const firstRow = Math.round(
        (
          await boxOf(
            page.locator("[data-inbox-row]").filter({ visible: true }).first(),
            `${named}: the list's first row`
          )
        ).y
      );
      numbers[`first row top ${named}`] = firstRow;
      expect
        .soft(firstRow, `${named}: the list's first row starts ${firstRow} px down, under ${drawn}`)
        .toBeLessThanOrEqual(FIRST_ROW_AT_MOST);

      // The page's title is there for a screen reader alone: the shell's bar or sidebar already
      // names the page, and no reader sees a title in the head.
      const title = page.getByRole("heading", { level: 1, name: "Inbox" });
      expect
        .soft(
          await title.evaluate((heading) => heading.getBoundingClientRect().width),
          `${named}: the head draws no page title a reader sees`
        )
        .toBeLessThanOrEqual(1);

      expect
        .soft(
          controls.some((control) => control.name.includes("Search asks")),
          `${named}: the search box stands in the head's one row, which holds ${drawn}`
        )
        .toBe(true);
      expect
        .soft(
          controls.some((control) => control.name.includes("Asks waiting on you")),
          `${named}: the Blocked line is a control of that row, which holds ${drawn}`
        )
        .toBe(true);
      // One row, read on the line the controls are centred on rather than their top edges: the
      // bar centres controls of its own heights on one line.
      expect
        .soft(
          new Set(controls.map((control) => control.centre)).size,
          `${named}: the head's controls stand on one row: ${drawn}`
        )
        .toBe(1);
      expect
        .soft(
          controls
            .filter(
              (control) => control.pressWidth < TOUCH_TARGET || control.pressHeight < TOUCH_TARGET
            )
            .map(
              (control) =>
                `${control.name} drawn ${control.width}x${control.height}, pressed ${control.pressWidth}x${control.pressHeight}`
            ),
          `${named}: every control of the head takes a press at least ${TOUCH_TARGET} by ${TOUCH_TARGET} px under a finger`
        )
        .toEqual([]);
    }
  }
}

/** Row 8's windows beside the column: the split width at a laptop's 768 px height, and 1180x820.
 *  `main` draws its middle view in both, which hides the list once an item opens. */
const SIDE_WINDOWS = [
  { height: 768, width: SPLIT_WIDTH },
  { height: 820, width: 1180 },
] as const;

/** Row 8's windows of the phone layout, read with touch: the split width less 2 px at 768 px, and
 *  820x1000, a tri-fold phone open. `main` draws its middle view in both, with no Previous or
 *  Next. */
const PHONE_WINDOWS = [
  { height: 768, width: PHONE_LAYOUT_WIDTH },
  { height: 1000, width: 820 },
] as const;

/** The most of the window's top that may stand above the opened item's card. */
const CARD_AT_MOST = 128;

const ITEM_CARD = ":is(article[data-ask-card], [data-ask-record], article[data-inbox-thread-card])";

/** How the reader presses a row: the mouse clicks it and a finger taps it. */
type Press = "click" | "tap";

/**
 * Loads the Inbox in `size` and presses its third row's age, the part of a row that is neither
 * its owner link nor a control, as a reader opens it. From the split width the column picks a
 * row by itself once the list has drawn, and a press before that pick can land on the pane it
 * opens (`selectRow`), so from the split width the press waits for that pick where a column is
 * drawn. `main` draws no column in these windows: the wait there ends with no column, and the
 * press reads its middle view. Returns the pressed row's id.
 */
async function openThird(
  page: Page,
  size: { readonly height: number; readonly width: number },
  press: Press
): Promise<string> {
  await page.setViewportSize(size);
  await page.goto("/");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(LAYOUT_ITEMS);
  const third = (await drawnIds(page))[2] ?? "";
  const column =
    size.width >= SPLIT_WIDTH &&
    (await inboxPane(page)
      .waitFor({ state: "visible", timeout: 5_000 })
      .then(
        () => true,
        () => false
      ));
  if (column) await expect(selectedRow(page)).toHaveCount(1);
  const age = inboxRow(page, third).locator("time").first();
  await (press === "tap" ? age.tap() : age.click());
  return third;
}

/** The top of the opened item's card inside `within`, in px from the window's top. */
async function cardTop(within: Locator, named: string): Promise<number> {
  const card = within.locator(ITEM_CARD).filter({ visible: true }).first();
  await expect(card, `${named}: the opened item's card`).toBeVisible();
  return Math.round((await boxOf(card, `${named}: the opened item's card`)).y);
}

async function sideBySideInEachWindow(
  page: Page,
  press: Press,
  numbers: Record<string, number>
): Promise<void> {
  for (const size of SIDE_WINDOWS) {
    const named = `${size.width}x${size.height} by ${press}`;
    const third = await openThird(page, size, press);
    expect
      .soft(await layoutNow(page), `${named}: the list and the opened item stand side by side`)
      .toBe("side");
    await expect
      .soft(inboxRow(page, third), `${named}: the opened item's row is selected`)
      .toHaveAttribute("data-inbox-selected", "true");
    await expect
      .soft(
        inboxRow(page, third).filter({ visible: true }),
        `${named}: the opened item's row is shown in the list beside the pane`
      )
      .toHaveCount(1);
    const top = await cardTop(inboxPane(page), named);
    numbers[`card top ${named}`] = top;
    expect.soft(top, `${named}: the opened item's card top`).toBeLessThanOrEqual(CARD_AT_MOST);
  }
}

// Plan row 8, "the middle width layout is fixed": the owner asked on the roadmap to fix the
// middle width (dispatch://INFRA-9221/comment/aa4248e5-fb62-43b6-a63f-0a945b112e58), where
// `main`'s middle view draws a header a third of the page tall, none of the phone's arrows and no
// swipe (dispatch://INFRA-1196/ask/d6cd01ca-590f-431a-8d63-6c0fec00af08). On row 1's twelve items,
// with the third opened: at 1024x768 and 1180x820 the list and the item stand side by side, with
// a mouse and with touch; at 1023x768 and 820x1000 with touch the item opens in the phone reading
// view, its card within 128 px of the window's top, its strip's Previous and Next drawn. Rows 5
// and 6 keep the swipe and `j` and `k`.
async function row8WithMouse(page: Page, testInfo: TestInfo): Promise<void> {
  const numbers: Record<string, number> = {};
  try {
    await sideBySideInEachWindow(page, "click", numbers);
  } finally {
    await recordNumbers(testInfo, numbers);
  }
}

// A step of the merged row with touch below.
async function row8WithTouch(page: Page, testInfo: TestInfo): Promise<void> {
  const numbers: Record<string, number> = {};
  try {
    await sideBySideInEachWindow(page, "tap", numbers);
    for (const size of PHONE_WINDOWS) {
      const named = `${size.width}x${size.height} by tap`;
      await openThird(page, size, "tap");
      const view = readingView(page);
      await expect.soft(view, `${named}: the opened item's reading view`).toBeVisible();
      expect
        .soft(
          await layoutNow(page),
          `${named}: the item opens in the phone reading view, in the list's place`
        )
        .toBe("phone");
      expect
        .soft(
          await page.evaluate(
            () =>
              [...document.querySelectorAll('[data-testid="inbox-pane"]')].filter(
                (pane) =>
                  pane.closest('[data-testid="inbox-reading-view"]') === null &&
                  pane.checkVisibility()
              ).length
          ),
          `${named}: no reading column stands outside the phone reading view`
        )
        .toBe(0);
      const strip = view.locator("[data-inbox-reading-bar]");
      for (const name of ["Previous item", "Next item"]) {
        await expect
          .soft(strip.getByRole("button", { exact: true, name }), `${named}: the strip's ${name}`)
          .toBeEnabled();
      }
      const top = await cardTop(view, named);
      numbers[`card top ${named}`] = top;
      expect
        .soft(top, `${named}: the opened item's card starts ${top} px below the window's top`)
        .toBeLessThanOrEqual(CARD_AT_MOST);
    }
  } finally {
    await recordNumbers(testInfo, numbers);
  }
}

/** Row 9's windows: the split width at a laptop's 768 px height, 1180x820 and 1440x900. */
const HEADING_WINDOWS = [
  { height: 768, width: SPLIT_WIDTH },
  { height: 820, width: 1180 },
  { height: 900, width: 1440 },
] as const;

/** Row 9 in each of its windows: the Inbox's twelve items in their bands, then the project's
 *  Issues table grouped by status, each group heading read, under a finger where `touch`. */
async function headingsInEachWindow(
  page: Page,
  numbers: Record<string, number>,
  touch: boolean
): Promise<void> {
  for (const size of HEADING_WINDOWS) {
    const named = `${size.width}x${size.height}`;
    await page.setViewportSize(size);
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(LAYOUT_ITEMS);
    await expectCompactHeadings(page, named, numbers, "inbox", touch);
    await page.goto("/projects/CORE/issues?group=status");
    await expect(page.locator("[data-issue-row]").first()).toBeVisible();
    await expectCompactHeadings(page, named, numbers, "table", touch);
  }
}

async function row9HeadingWithMouse(page: Page, testInfo: TestInfo): Promise<void> {
  const numbers: Record<string, number> = {};
  try {
    await headingsInEachWindow(page, numbers, false);
  } finally {
    await recordNumbers(testInfo, numbers);
  }
}

// A step of the merged row with touch below.
async function row9HeadingWithTouch(page: Page, testInfo: TestInfo): Promise<void> {
  const numbers: Record<string, number> = {};
  try {
    await headingsInEachWindow(page, numbers, true);
  } finally {
    await recordNumbers(testInfo, numbers);
  }
}

/** The widths the card rows read the opened item at: a phone, either side of the split width, a
 *  third of an ultrawide, and three desktop windows. */
const CARD_WIDTHS = [390, PHONE_LAYOUT_WIDTH, SPLIT_WIDTH, 1146, 1440, 1920, 2560] as const;

/** The opened question's card as drawn: its box, its question's top and width, the foot of its
 *  asker's line, and the content box of the pane it stands in, its box less its padding. */
interface CardParts {
  readonly askerBottom: number | null;
  readonly card: { readonly left: number; readonly right: number; readonly width: number };
  readonly content: { readonly left: number; readonly right: number };
  readonly question: { readonly top: number; readonly width: number } | null;
}

function cardParts(page: Page, askId: string): Promise<CardParts | null> {
  return page.evaluate((id): CardParts | null => {
    const card = [...document.querySelectorAll(`article[data-ask-card="${id}"]`)].find(
      (element) => element.getClientRects().length > 0
    );
    const content = card?.closest('[data-testid="inbox-pane"]');
    if (card === undefined || content === null || content === undefined) return null;
    const style = getComputedStyle(content);
    const box = content.getBoundingClientRect();
    const question = card.querySelector("[data-ask-question]")?.getBoundingClientRect();
    const asker = card
      .querySelector("[data-ask-byline] [data-byline-name]")
      ?.getBoundingClientRect();
    const cardBox = card.getBoundingClientRect();
    return {
      askerBottom: asker === undefined ? null : Math.round(asker.bottom),
      card: { left: cardBox.left, right: cardBox.right, width: cardBox.width },
      content: {
        left: box.left + Number.parseFloat(style.paddingLeft),
        right: box.right - Number.parseFloat(style.paddingRight),
      },
      question:
        question === undefined ? null : { top: Math.round(question.top), width: question.width },
    };
  }, askId);
}

type CardAt = readonly [at: string, parts: CardParts];

async function cardAtEachWidth(page: Page, ask: string): Promise<CardAt[]> {
  const cards: CardAt[] = [];
  for (const width of CARD_WIDTHS) {
    if (test.info().project.name === "stub-phone" && width !== 390) continue;
    await page.setViewportSize({ height: HEIGHT, width });
    await page.goto(`/?item=${ask}`);
    await expect(
      page.locator(`[data-ask-card="${ask}"]`).filter({ visible: true }).first()
    ).toBeVisible();
    const at = `at ${width} px`;
    const parts = await settledValue(`the card ${at}`, () => cardParts(page, ask));
    if (parts === null) throw new Error(`${at}: the card or its pane is not drawn`);
    cards.push([at, parts]);
  }
  return cards;
}

// c-fixes row 9: at each Inbox width the opened question keeps at least half the card's width,
// and the asker's line stands above it.
// A step of the merged card row below.
function row9Card(cards: readonly CardAt[]): void {
  for (const [at, parts] of cards) {
    expect
      .soft(parts.question?.width ?? 0, `${at}: the question's width against half the card's`)
      .toBeGreaterThanOrEqual(parts.card.width / 2);
    expect
      .soft(
        parts.askerBottom !== null &&
          parts.question !== null &&
          parts.askerBottom <= parts.question.top,
        `${at}: the asker's line stands above the question`
      )
      .toBe(true);
  }
}

// c-fixes row 10: at each Inbox width, and at 1440 px with the divider dragged to each end, the
// opened question's card takes the whole width of the pane it stands in: its edges stand within
// 1 px of the pane's content box.
// A step of the merged card row below.
async function row10Card(page: Page, scene: LayoutItems, cards: readonly CardAt[]): Promise<void> {
  const ask = scene.asks[0];
  const edges = (at: string, parts: CardParts) => {
    expect
      .soft(
        Math.abs(parts.card.left - parts.content.left),
        `${at}: the card's left edge against the pane's content box`
      )
      .toBeLessThanOrEqual(1);
    expect
      .soft(
        Math.abs(parts.card.right - parts.content.right),
        `${at}: the card's right edge against the pane's content box`
      )
      .toBeLessThanOrEqual(1);
  };
  expect(cards.length, "the card was read at each width before row 10").toBeGreaterThan(0);
  for (const [at, parts] of cards) edges(at, parts);
  if (test.info().project.name === "stub-phone") return;
  await page.setViewportSize({ height: HEIGHT, width: 1440 });
  await page.goto(`/?item=${ask}`);
  for (const [place, x] of [
    ["the window's left edge", 0],
    ["the window's right edge", 1439],
  ] as const) {
    await dragDividerTo(page, x);
    const at = `at 1440 px with the divider dragged to ${place}`;
    const parts = await settledValue(`the card ${at}`, () => cardParts(page, ask));
    if (parts === null) throw new Error(`${at}: the card or its pane is not drawn`);
    edges(at, parts);
  }
}

/** Row 30's widths: the phone layout's own and the column's, up to the last below 1280 px. */
const ROW_30_WIDTHS = [820, PHONE_LAYOUT_WIDTH, SPLIT_WIDTH, 1180, 1279] as const;

/** The least width any part of a hover card may be drawn at (c-fixes row 30). */
const CARD_PART_FLOOR = 160;

/** The open hover card's content box and each part it lays out in it, by the words that part
 *  opens with. The card wraps its content in one link to the target where the target has a page
 *  (`refs/RefPreview.tsx`), so the parts are that link's children, or the card's own. */
interface HoverCardLayout {
  readonly content: number;
  readonly left: number;
  readonly parts: readonly {
    readonly left: number;
    readonly name: string;
    readonly width: number;
  }[];
}

function hoverCardLayout(page: Page): Promise<HoverCardLayout> {
  return page.getByRole("tooltip").evaluate((node): HoverCardLayout => {
    const style = getComputedStyle(node);
    const box = node.getBoundingClientRect();
    const children = [...node.children];
    const holder = children.length === 1 && children[0] !== undefined ? children[0] : node;
    const inset = (side: "Left" | "Right") =>
      Number.parseFloat(style[`padding${side}`]) + Number.parseFloat(style[`border${side}Width`]);
    return {
      content: box.width - inset("Left") - inset("Right"),
      left: box.left + inset("Left"),
      parts: (holder.children.length > 0 ? [...holder.children] : [holder]).map((part) => {
        const partBox = part.getBoundingClientRect();
        return {
          left: partBox.left,
          name: `${part.tagName.toLowerCase()} "${(part.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40)}"`,
          width: partBox.width,
        };
      }),
    };
  });
}

/** Hovers the reference to CORE-1 that the opened question draws, at each of row 30's widths, and
 *  reads that its hover card draws its parts in one column, none narrower than 160 px, and its
 *  title across the card's whole content box. */
async function hoverCardsHoldOneColumn(page: Page, ask: string, pointer: string): Promise<void> {
  for (const width of ROW_30_WIDTHS) {
    const named = `${width} px ${pointer}`;
    await page.setViewportSize({ height: HEIGHT, width });
    await page.goto(`/?item=${ask}`);
    const reference = page
      .locator(`[data-ask-card="${ask}"] [data-dispatch-ref="dispatch://CORE-1"]`)
      .filter({ visible: true })
      .first();
    await expect(reference, `${named}: the question's reference`).toBeVisible();
    await reference.hover();
    const card = page.getByRole("tooltip");
    await expect(card, `${named}: the hover card opens`).toBeVisible();
    await nextFrames(page);
    const layout = await hoverCardLayout(page);
    const drawn = layout.parts
      .map(
        (part) => `${part.name} at ${Math.round(part.left)} px, ${Math.round(part.width)} px wide`
      )
      .join("; ");
    expect
      .soft(
        layout.parts.filter((part) => part.left > layout.left + 2).map((part) => part.name),
        `${named}: the card draws its parts in one column, in a content box ${Math.round(layout.content)} px wide; it drew ${drawn}`
      )
      .toEqual([]);
    expect
      .soft(
        layout.parts.filter((part) => part.width < CARD_PART_FLOOR).map((part) => part.name),
        `${named}: no part of the card is narrower than ${CARD_PART_FLOOR} px; it drew ${drawn}`
      )
      .toEqual([]);
    expect
      .soft(
        Math.round(layout.parts[0]?.width ?? 0),
        `${named}: the card's title spans its whole content box; it drew ${drawn}`
      )
      .toBeGreaterThanOrEqual(Math.floor(layout.content) - 1);
    await page.keyboard.press("Escape");
    await expect(card, `${named}: the card closes`).toHaveCount(0);
  }
}

// c-fixes row 30: the hover card at the Inbox's middle widths draws its title whole, with a mouse
// and with touch on: below 1280 px a coarse pointer's 44 px floor made every link
// `inline-flex`, which laid the card's one link's heading, pills and body out side by side.
// A step of each merged row below, with a mouse and with touch on.

const HEAD_AND_LAYOUTS = [
  "[data-inbox-head]",
  '[data-testid="inbox-pane-divider"]',
  "[data-inbox-phone-bar]",
].join(", ");

// Row 7: with an unread reply, the head's Mark all read action lives under More. Wait for its
// icon before measuring the head and divider: the head itself renders before the reply list.
async function auditsAt(page: Page, scene: LayoutItems, width: number): Promise<void> {
  await page.setViewportSize({ height: HEIGHT, width });
  await page.goto(`/?item=${scene.asks[0]}`);
  const head = page.locator("[data-inbox-head]");
  const more = head.getByRole("button", { exact: true, name: "More" });
  await expect(more.locator("svg")).toBeVisible();
  await expect(page.getByTestId("inbox-pane-divider")).toBeVisible();
  await nextFrames(page);
  if (width === 1440) {
    const fault = await more.evaluateHandle((button) => {
      const style = document.createElement("style");
      style.textContent =
        '[data-inbox-head] button[aria-label="More"] { height: 40px !important; }';
      button.ownerDocument.head.append(style);
      return style;
    });
    try {
      expect(await designFindings(page, HEAD_AND_LAYOUTS, "controls")).toEqual([
        expect.stringContaining("40 px, not 28 px"),
      ]);
    } finally {
      await fault.evaluate((style) => style.remove());
      await fault.dispose();
    }
    await nextFrames(page);
  }
  await expectDesignAudits(page, HEAD_AND_LAYOUTS, "the Inbox's head and layouts");
}

// Row 7 on a phone, with a finger: the phone layout's bar over the list, each control on its
// 44 px press square.
// A step of the merged phone row below.
async function auditsOnPhone(page: Page): Promise<void> {
  await page.goto("/");
  await expect(page.locator("[data-inbox-phone-bar]")).toBeVisible();
  await nextFrames(page);
  await expectDesignAudits(page, HEAD_AND_LAYOUTS, "the Inbox's phone bar");
}

// The bar's controls grow with the browser's text size: at 32 px none is lower than its line of text.
// A last step of a recorded row below, on the page that row left open.
async function barHoldsLargeText(page: Page, widths: readonly number[]): Promise<void> {
  const controls = page
    .locator('[data-search-frame], [data-control="control-row"] :is(button, a[href])')
    .filter({ visible: true });
  const low = () =>
    controls.evaluateAll((drawn) =>
      drawn
        .map((control) => ({
          high: Math.round(control.getBoundingClientRect().height),
          line: Math.round(
            Number.parseFloat(
              getComputedStyle(control.querySelector("input") ?? control).lineHeight
            )
          ),
          name: control.getAttribute("aria-label") ?? control.textContent,
        }))
        .filter(({ high, line }) => !(high >= line))
    );
  await setDefaultFont(page, 32);
  for (const width of widths) {
    await page.setViewportSize({ height: HEIGHT, width });
    await expect(controls.first(), `the bar at ${width} px`).toBeVisible();
    await expect
      .poll(low, { message: `bar controls lower than their text at ${width} px` })
      .toEqual([]);
  }
}

// SLOW(>=2s): the layout at 337 widths, five sidebar loads, divider drags at the split and docked
// widths, and a selected item widened from the phone layout.
test("with a mouse: the Inbox switches layouts once and keeps both columns usable @pr", async ({
  page,
  scene,
  stubPage,
}, testInfo) => {
  await test.step("c-two-layouts: side by side from one split width of at most 1100 px, the phone layout below it, the sidebar a drawer below 1280 px, the divider keeping the list 320 px and the pane 480 px", () =>
    twoLayouts(page, stubPage, testInfo));
  await test.step("an item opened below the split width keeps the divider's limits once the window widens past it", () =>
    dividerLimitsAfterWidening(page, scene));
});

// SLOW(>=2s): two audited page loads and three items opened at each of four sizes.
test("with a mouse: the Inbox passes design audits and leaves no empty band @pr", async ({
  page,
  scene,
}, testInfo) => {
  await holdReadMarks(page);
  for (const width of [1440, SPLIT_WIDTH] as const) {
    await test.step(`row 7: the Inbox head and layouts pass the design audits at ${width} px`, () =>
      auditsAt(page, scene, width));
  }
  await restoreDraggedListWidth(page);
  await test.step("c-no-empty-band: no empty band wider than 64 px from the split width to 2560 px, whichever item is open", () =>
    noEmptyBand(page, scene, testInfo));
  await test.step("with 32 px text each control of the Inbox's bar is as high as its line of text, beside the pane", () =>
    barHoldsLargeText(page, [1440, SPLIT_WIDTH]));
});

// SLOW(>=2s): two middle-width windows, six heading loads, the question card at seven widths and
// two divider places, and five hovered widths.
test("with a mouse: Inbox headings and cards stay readable across widths @pr", async ({
  page,
  scene,
}, testInfo) => {
  await holdReadMarks(page);
  await restoreDraggedListWidth(page);
  await test.step("row 8: the middle width layout is fixed: side by side at 1024x768 and 1180x820", () =>
    row8WithMouse(page, testInfo));
  await test.step("row 9: a group's heading is one line at most 36 px tall in the Inbox and a grouped table", () =>
    row9HeadingWithMouse(page, testInfo));
  let cards: CardAt[] = [];
  await test.step("c-fixes row 9: at each Inbox width the question keeps at least half the card's width", async () => {
    cards = await cardAtEachWidth(page, scene.asks[0]);
    row9Card(cards);
  });
  await test.step("c-fixes row 10: the card takes the whole width of the column it stands in", () =>
    row10Card(page, scene, cards));
  await test.step("c-fixes row 30: the hover card at the middle width draws its title whole", () =>
    hoverCardsHoldOneColumn(page, scene.asks[1], "with a mouse"));
});

test.describe("with touch", () => {
  test.use({ hasTouch: true });
  // SLOW(>=2s): four windows of row 8, each with an item opened, six pages of row 9, two windows of
  // row 27 with every head control read, and five hovered widths.
  test("with touch: row 8 with the phone reading view's Previous and Next, row 9's group heading and its 44 px press, row 27's one-row head, and row 30's hover card @pr", async ({
    page,
    scene,
  }, testInfo) => {
    test.setTimeout(300_000);
    await holdReadMarks(page);
    await test.step("row 8: side by side at 1024x768 and 1180x820, the phone reading view with Previous and Next at 1023x768 and 820x1000", () =>
      row8WithTouch(page, testInfo));
    await test.step("row 9: a group's heading is one 44 px line in the Inbox and a grouped table, its toggle a 44 px press", () =>
      row9HeadingWithTouch(page, testInfo));
    await test.step("row 27: from the split width to 1279 px the Inbox's head is one row", () =>
      row27(page, scene, testInfo));
    await test.step("c-fixes row 30: the hover card at the middle width draws its title whole", () =>
      hoverCardsHoldOneColumn(page, scene.asks[1], "with touch on"));
  });
});

// SLOW(>=2s): the card read once at 390 px for both card rows, and one audited load of the list.
test("on a phone: card widths and design audits at 390 px @phone @phone-only @pr", async ({
  page,
  scene,
}) => {
  test.setTimeout(180_000);
  let cards: CardAt[] = [];
  await test.step("c-fixes row 9: at each Inbox width the question keeps at least half the card's width", async () => {
    cards = await cardAtEachWidth(page, scene.asks[0]);
    row9Card(cards);
  });
  await test.step("c-fixes row 10: the card takes the whole width of the column it stands in", () =>
    row10Card(page, scene, cards));
  await test.step("row 7: the Inbox head and layouts pass the design audits with a finger at 390 px", () =>
    auditsOnPhone(page));
  await test.step("with 32 px text each control of the Inbox's bar is as high as its line of text, on the phone", () =>
    barHoldsLargeText(page, [390]));
});
