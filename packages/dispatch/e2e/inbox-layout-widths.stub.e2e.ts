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

import { expectDesignAudits } from "./design-audits";
import { nextFrames } from "./frames";
import {
  type CompactRow,
  compactRowBoxes,
  LIST_URL,
  LONG_DOCUMENT_NAME,
  PHONE_BLOCK,
  ROW,
  ROW_HEIGHT,
  rowFaults,
  seedCompactRows,
  WIDE_BLOCK,
} from "./inbox-compact-rows";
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
  backToList,
  dragDividerTo,
  inboxPane,
  inboxRow,
  readingView,
  readingViewOf,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import { COMPACT_VIEWPORT_WIDTH } from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { countParses, readParseCounts, rewrittenParseCallSites } from "./parse-counting";
import { PHONE_LAYOUT_WIDTH, SPLIT_WIDTH } from "./reading-pane";
import { settledState, settledValue } from "./settled";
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
 * The layout the Inbox draws at one instant, after two frames: `side` where the list and the
 * reading pane are both shown and neither covers the other, `phone` where the phone layout's bar
 * stands over the list and the opened item is its phone reading view under its one strip.
 * Anything else is named as found, for the failure.
 */
function drawnLayout(page: Page): Promise<string> {
  return page.evaluate(async () => {
    const frames = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
    await frames.promise;
    const shown = (element: Element | null) =>
      element?.checkVisibility() === true && element.getBoundingClientRect().width > 0;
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
  });
}

/** The layout the Inbox draws at the window's width now, once two reads agree. Each read waits
 *  two frames of its own, so the reads follow one another with no gap of the poll's. */
function layoutNow(page: Page): Promise<string> {
  const width = page.viewportSize()?.width;
  return settledValue(`the layout at ${width}x${HEIGHT}`, () => drawnLayout(page), {
    intervals: [0],
  });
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
  const navigation = page.locator('aside[aria-label="Navigation"]');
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

// R7: one split width W of at most 1100 px: side by side at every width from W up, the phone
// layout below it, read every 2 px from 768 px to 1440 px, 1146x900 - a third of an ultrawide -
// among them. At W - 2 px, W, 1146, 1278 and 1280 px the sidebar is a drawer below 1280 px and
// docked at 1280 px. At W and at 1280 px the divider keeps the list 320 px and the pane 480 px
// wide at its default place and at both ends of a drag.
// SLOW(>=2s): the layout read at 337 widths, five loads read for the sidebar, and six divider
// places. A step of the merged row below.
async function twoLayouts(page: Page, testInfo: TestInfo): Promise<void> {
  const numbers: Record<string, number> = {};
  try {
    await openInbox(page, 1440, LAYOUT_ITEMS);
    const third = (await drawnIds(page))[2] ?? "";
    await selectRow(page, third);

    const widths = Array.from({ length: 337 }, (_, index) => 768 + 2 * index);
    const layouts = new Map<number, string>();
    for (const width of widths) {
      await page.setViewportSize({ height: HEIGHT, width });
      layouts.set(width, await layoutNow(page));
    }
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
// A step of the merged row below.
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
// A step of the merged row below: three items opened at each of four sizes.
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

/** The most of the window's top that may stand above the list's first row beside the column:
 *  the shell's bar, the head's one row and the first band's heading, which spec R4 keeps there
 *  with its count and its fold control. 169 px was measured at 1024x768 and 1180x820 under the
 *  52 px heading, and 7 px more allows for rounding; under the 36 px heading
 *  (`HEADING_AT_MOST`) the row starts at 153 px. A head that wraps to a second row, as `main`'s
 *  two-row head did, stands the row past it. On `main`'s head the card started at 309 px of a
 *  1024x768 window. */
const FIRST_ROW_AT_MOST = 176;

/** The smallest press target of a control under a finger. */
const TOUCH_TARGET = 44;

/** The tallest a band's heading may draw: one line of 36 px, as Linear's group header is
 *  (dispatch://INFRA-8370/artifact/study-trackers-md, section 1). `main`'s drew 52 px - its
 *  toggle's 44 px floor under 8 px of padding - with 12 px more before the row under it. */
const HEADING_AT_MOST = 36;

/** Where row 9 reads group headings: the Inbox's band headings, and a grouped table's heading
 *  lines (`ListGroupRow`'s `table` form, which carries `data-hand-off-container`). */
const HEADINGS = {
  inbox: { lines: '[data-testid="inbox-list"] li:has(> h2)', named: "heading" },
  table: { lines: "tr[data-hand-off-container]", named: "table heading" },
} as const;

/** Reads each group heading `where` draws, records the tallest as `<named> <window>`, and holds
 *  it to `HEADING_AT_MOST`. Under a finger (`touch`, the row's own context) it also holds each
 *  heading's fold toggle to a press of `TOUCH_TARGET` both ways - the larger of its box and the
 *  square its `::after` draws past the line - and records the least as `<named> press <window>`. */
async function expectCompactHeadings(
  page: Page,
  named: string,
  numbers: Record<string, number>,
  where: keyof typeof HEADINGS,
  touch: boolean
): Promise<void> {
  const { lines, named: kind } = HEADINGS[where];
  const headings = page.locator(lines);
  await expect(headings.first(), `${named}: a ${kind}`).toBeVisible();
  const heights = await headings.evaluateAll((all) =>
    all.map((each) => Math.round(each.getBoundingClientRect().height))
  );
  const tallest = Math.max(...heights);
  numbers[`${kind} ${named}`] = tallest;
  expect
    .soft(tallest, `${named}: the tallest ${kind}, of ${heights.join(", ")} px`)
    .toBeLessThanOrEqual(HEADING_AT_MOST);
  if (!touch) return;
  const presses = await headings.locator("button[aria-expanded]").evaluateAll((all) =>
    all.map((button) => {
      const box = button.getBoundingClientRect();
      const after = getComputedStyle(button, "::after");
      const drawn = (value: string) => (value.endsWith("px") ? Number.parseFloat(value) : 0);
      return Math.round(
        Math.min(Math.max(box.width, drawn(after.width)), Math.max(box.height, drawn(after.height)))
      );
    })
  );
  const least = Math.min(...presses);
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
// (`FIRST_ROW_AT_MOST`). The opened item's card starts under the reading pane's own head strip,
// which `t-card-head` takes away, so the card's 128 px bound is that task's row (the plan's
// hardening ledger).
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
          controls.some((control) => control.name.includes("Blocked on you")),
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

/** The opened item's card, whatever its kind: a question's card or record, an approval's
 *  question, or a thread. */
const ITEM_CARD =
  ":is([data-ask-card], [data-ask-record], [data-inbox-approval-question], [data-inbox-thread])";

/** How the reader presses a row: the mouse clicks it and a finger taps it. */
type Press = "click" | "tap";

/**
 * Loads the Inbox in `size` and presses its third row's age, the part of a row that is neither
 * its owner link nor a control, as a reader opens it. From the split width the column picks a
 * row by itself once the list has drawn, and a press before that pick can land on the pane it
 * opens (`selectRow`), so the press waits for that pick where a column is drawn. `main` draws no
 * column in these windows: the wait there ends with no column, and the press reads its middle
 * view. Returns the pressed row's id.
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
  const column = await inboxPane(page)
    .waitFor({ state: "visible", timeout: 5_000 })
    .then(
      () => true,
      () => false
    );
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

/**
 * Row 8 beside the column: in each window the reader opens the third item, and the list and the
 * item stand side by side, the item in the pane and its row still shown and selected. The card's
 * top is recorded here and not held: the reading pane's own head strip (`ReadingPane.tsx`) stands
 * over the card until `t-card-head` takes it away, so its 128 px bound is that task's (the plan's
 * row 8 and its hardening ledger).
 */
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
    numbers[`card top ${named}`] = await cardTop(inboxPane(page), named);
  }
}

// Plan row 8, "the middle width layout is fixed": the owner asked on the roadmap to fix the
// middle width (dispatch://INFRA-9221/comment/aa4248e5-fb62-43b6-a63f-0a945b112e58), where
// `main`'s middle view draws a header a third of the page tall, none of the phone's arrows and no
// swipe (dispatch://INFRA-1196/ask/d6cd01ca-590f-431a-8d63-6c0fec00af08). On row 1's twelve items,
// with the third opened: at 1024x768 and 1180x820 the list and the item stand side by side, with
// a mouse and with touch; at 1022x768 and 820x1000 with touch the item opens in the phone reading
// view, its card within 128 px of the window's top, its strip's Previous and Next drawn. Rows 5
// and 6 keep the swipe and `j` and `k`.
// A step of the merged row below.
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

// Plan row 9, the group heading is one compact line: the owner found a band's heading took far
// more room than it needs (dispatch://INFRA-6758/comment/354fe760-31b8-4ee2-a279-e1ffbc6dc01d).
// `main`'s Inbox heading box is 52 px by its classes - 8 px of padding over a toggle held to
// 44 px - and the first row under it starts 64 px below its top. Every group heading, the
// Inbox's bands and a grouped table's lines alike, is one line at most 36 px tall at 1024x768,
// 1180x820 and 1440x900, with a mouse and with touch, and under a finger its fold toggle takes a
// press of at least 44 by 44 px that reaches past the line.
// A step of the merged row below.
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

/** The card of `askId` and the pane it stands in (`CardParts`), or null where neither is drawn. */
function cardParts(page: Page, askId: string): Promise<CardParts | null> {
  return page.evaluate((id): CardParts | null => {
    const card = [...document.querySelectorAll(`[data-ask-card="${id}"]`)].find(
      (element) => element.getClientRects().length > 0
    );
    const content = card?.closest("[data-inbox-pane-content]");
    if (card === undefined || content === null || content === undefined) return null;
    const style = getComputedStyle(content);
    const box = content.getBoundingClientRect();
    const question = card.querySelector("[data-ask-question]")?.getBoundingClientRect();
    const asker = card.querySelector("[data-ask-asker-name]")?.getBoundingClientRect();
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

/** Opens `ask` at each of `CARD_WIDTHS` in turn and hands `read` the card's parts there. */
async function readCardAtEachWidth(
  page: Page,
  ask: string,
  read: (at: string, parts: CardParts) => void
): Promise<void> {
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
    read(at, parts);
  }
}

// c-fixes row 9: at each Inbox width the opened question keeps at least half the card's width,
// and the asker's line stands above it.
// A step of the merged card row below.
async function row9Card(page: Page, scene: LayoutItems): Promise<void> {
  await readCardAtEachWidth(page, scene.asks[0], (at, parts) => {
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
  });
}

// c-fixes row 10: at each Inbox width, and at 1440 px with the divider dragged to each end, the
// opened question's card takes the whole width of the pane it stands in: its edges stand within
// 1 px of the pane's content box.
// A step of the merged card row below.
async function row10Card(page: Page, scene: LayoutItems): Promise<void> {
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
  await readCardAtEachWidth(page, ask, edges);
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
      .locator(`[data-ask-card="${ask}"] [data-dispatch-ref]`)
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

/** What row 7 audits: the surfaces this task draws - beside the column its one-row head and the
 *  divider between the columns, and in the phone layout its one bar. The opened item's strip is
 *  `PhoneReadingView`'s, whose owner audits it, and the rows and the card inside are the rows'
 *  and the card's own audits. */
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
  await expect(
    head.getByRole("button", { exact: true, name: "More" }).locator("svg")
  ).toBeVisible();
  await expect(page.getByTestId("inbox-pane-divider")).toBeVisible();
  await nextFrames(page);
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

// The three rows run each layout check over a shared seed, one row per pointer. A step that fails
// ends its row, and the step's name identifies the plan row it checks.

// SLOW(>=2s): the layout read at 337 widths, three items opened at four sizes, an item opened and
// widened, two audited loads, two windows of row 8, six pages of row 9, the card read at seven
// widths twice and at two divider places, and five hovered widths.
test("with a mouse: c-two-layouts, c-no-empty-band, the divider's limits, row 7 at 1440 and 1024 px, row 8, row 9's group heading, c-fixes rows 9 and 10 of the card, and row 30's hover card @pr", async ({
  page,
  scene,
}, testInfo) => {
  test.setTimeout(720_000);
  // The no-empty-band step opens the seeded reply. Once its read mark lands, More has no item
  // left and correctly disappears. Audit both widths before opening that reply.
  for (const width of [1440, SPLIT_WIDTH] as const) {
    await test.step(`row 7: the Inbox head and layouts pass the design audits at ${width} px`, () =>
      auditsAt(page, scene, width));
  }
  await test.step("c-two-layouts: side by side from one split width of at most 1100 px, the phone layout below it, the sidebar a drawer below 1280 px, the divider keeping the list 320 px and the pane 480 px", () =>
    twoLayouts(page, testInfo));
  await test.step("c-no-empty-band: no empty band wider than 64 px from the split width to 2560 px, whichever item is open", () =>
    noEmptyBand(page, scene, testInfo));
  await test.step("an item opened below the split width keeps the divider's limits once the window widens past it", () =>
    dividerLimitsAfterWidening(page, scene));
  await test.step("row 8: the middle width layout is fixed: side by side at 1024x768 and 1180x820", () =>
    row8WithMouse(page, testInfo));
  await test.step("row 9: a group's heading is one line at most 36 px tall in the Inbox and a grouped table", () =>
    row9HeadingWithMouse(page, testInfo));
  await test.step("c-fixes row 9: at each Inbox width the question keeps at least half the card's width", () =>
    row9Card(page, scene));
  await test.step("c-fixes row 10: the card takes the whole width of the column it stands in", () =>
    row10Card(page, scene));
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
    await test.step("row 8: side by side at 1024x768 and 1180x820, the phone reading view with Previous and Next at 1022x768 and 820x1000", () =>
      row8WithTouch(page, testInfo));
    await test.step("row 9: a group's heading is one 36 px line in the Inbox and a grouped table, its toggle a 44 px press", () =>
      row9HeadingWithTouch(page, testInfo));
    await test.step("row 27: from the split width to 1279 px the Inbox's head is one row", () =>
      row27(page, scene, testInfo));
    await test.step("c-fixes row 30: the hover card at the middle width draws its title whole", () =>
      hoverCardsHoldOneColumn(page, scene.asks[1], "with touch on"));
  });
});

// SLOW(>=2s): the card read at seven widths twice, and one audited load of the list.
test("on a phone: c-fixes rows 9 and 10 of the card, and row 7 with a finger at 390 px @phone @phone-only @pr", async ({
  page,
  scene,
}) => {
  test.setTimeout(180_000);
  await test.step("c-fixes row 9: at each Inbox width the question keeps at least half the card's width", () =>
    row9Card(page, scene));
  await test.step("c-fixes row 10: the card takes the whole width of the column it stands in", () =>
    row10Card(page, scene));
  await test.step("row 7: the Inbox head and layouts pass the design audits with a finger at 390 px", () =>
    auditsOnPhone(page));
});

const compact = stubbed(() => seedCompactRows("short"));
const longDocument = stubbed(() => seedCompactRows("long"));
const picture = stubbed(() => seedCompactRows("picture"));
const row31 = stubbed(() => seedCompactRows("baseline"));

// SLOW(>=2s): record and render a real Reply row under the instrumented web build.
row31(
  "the Inbox renders the reply's first line without a browser Markdown parse @phone @phone-only @pr",
  async ({ context, page, scene }) => {
    const reply = scene.rows.find((item) => item.kind === "reply");
    if (reply === undefined) throw new Error("the fixture needs a reply thread");
    await countParses(context);
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`${LIST_URL}&type=comment`);
    const line = inboxRow(page, reply.id).locator(`${PHONE_BLOCK} [data-inbox-row-text]`);
    await expect(line).toHaveText(`${reply.text.slice(0, 159)}…`);
    await expect(line).not.toContainText("This second line");
    await nextFrames(page);
    expect(
      rewrittenParseCallSites(context),
      "the browser received instrumented parse call sites"
    ).toBeGreaterThan(0);
    expect(
      await readParseCounts(page),
      "the reply's first line uses the server's display tree"
    ).toEqual({
      display: 0,
      editor: 0,
      workerRequests: 0,
    });
  }
);

// SLOW(>=2s): the same seeded priority is drawn with and without priority bands at two widths.
row31(
  "an Inbox priority band names the priority instead of repeating it in the row @pr",
  async ({ page, scene }) => {
    const first = scene.rows.find((row) => row.kind === "question" && row.priority === "P0");
    const second = scene.rows.find((row) => row.kind === "approval" && row.priority === "P1");
    if (!first || !second) throw new Error("the fixture needs a P0 question and a P1 approval");
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      const item = width === 390 ? second : first;
      const priority = width === 390 ? "P1" : "P0";
      const row = inboxRow(page, item.id);
      await page.goto(LIST_URL);
      await expect(
        row.locator("[data-inbox-priority]"),
        `${width}px: ungrouped row priority`
      ).toHaveText(priority);
      await page.goto("/?group=priority");
      await expect(row, `${width}px: the item is in the grouped list`).toBeVisible();
      await expect(
        page.getByTestId("inbox-list").getByRole("heading", {
          name: `${priority} (2)`,
        })
      ).toBeVisible();
      if (width === 390) {
        await expect(inboxRow(page, first.id).locator("[data-inbox-priority]")).toHaveText("P0");
      }
      await expect(
        row.locator("[data-inbox-priority]"),
        `${width}px: the band names the priority once`
      ).toHaveCount(0);
    }
  }
);

const PHONE_ROW_SIZES = [
  { width: 390, height: 844 },
  { width: 768, height: 1024 },
  { width: PHONE_LAYOUT_WIDTH, height: 900 },
] as const;
const LIST_ROW_SIZES = [
  { width: 1440, height: 900 },
  { width: 1146, height: 768 },
] as const;
const PICTURE_FIT: Readonly<Record<string, number>> = {
  "390x844": 14,
  "768x1024": 17,
  "1440x900": 14,
  "1146x768": 12,
};
const ROW31_WIDTHS = [820, PHONE_LAYOUT_WIDTH, SPLIT_WIDTH, 1180] as const;
// Measured on trunk at 78952305fa53e362428d52dd6c10fb45f64dd262.
const ROW31_BASE: Readonly<Record<string, number>> = {
  "820 question": 58,
  "820 document": 55,
  "820 approval": 58,
  "820 reply": 66,
  "820 agent": 66,
  "820 decision": 58,
  "1022 question": 58,
  "1022 document": 55,
  "1022 approval": 58,
  "1022 reply": 66,
  "1022 agent": 66,
  "1022 decision": 58,
  "1024 question": 58,
  "1024 document": 55,
  "1024 approval": 58,
  "1024 reply": 66,
  "1024 agent": 66,
  "1024 decision": 58,
  "1180 question": 58,
  "1180 document": 55,
  "1180 approval": 58,
  "1180 reply": 66,
  "1180 agent": 66,
  "1180 decision": 58,
};

async function compactList(page: Page, size: { width: number; height: number }, count: number) {
  await page.setViewportSize(size);
  await page.goto(LIST_URL);
  await expect(
    page.getByTestId("inbox-list").locator(ROW),
    "every seeded Inbox item is listed"
  ).toHaveCount(count);
  await nextFrames(page);
}

async function expectCompactRows(
  page: Page,
  rows: readonly CompactRow[],
  at: string,
  phone: boolean,
  touch: boolean,
  numbers: Record<string, number>
) {
  // Compare all row positions and widths from the same rendered list.
  const drawn = await compactRowBoxes(page, phone);
  expect(drawn.rows.map((row) => row.id).sort(), `${at}: the listed row ids`).toEqual(
    rows.map((row) => row.id).sort()
  );
  expect(
    drawn.rows.map((row) => row.box.height),
    `${at}: every Inbox row is 56 px`
  ).toEqual(rows.map(() => ROW_HEIGHT));
  const faults: string[] = [];
  for (const [index, row] of drawn.rows.entries()) {
    const want = rows.find((item) => item.id === row.id);
    if (want === undefined) throw new Error(`${at}: no fixture for the drawn row ${row.id}`);
    const above = drawn.rows[index - 1];
    if (above !== undefined && Math.abs(row.box.top - above.box.bottom) > 0.5) {
      faults.push(`${want.kind} ${want.id}: a gap of ${row.box.top - above.box.bottom} px`);
    }
    faults.push(
      ...rowFaults(row, want, phone, touch).map((fault) => `${want.kind} ${want.id}: ${fault}`)
    );
    if (want.kind === "document") {
      const name = row.measured.find((each) => each.name === "key");
      expect(name, `${at}: the project-document name is drawn`).toBeDefined();
      if (name === undefined) continue;
      numbers[`${at} document name box`] = name.right - name.left;
      numbers[`${at} document name room`] = name.room;
      numbers[`${at} document name text width`] = name.ink;
      numbers[`${at} document name ellipsis`] = Number(name.ellipsis);
      if (want.key !== LONG_DOCUMENT_NAME)
        expect.soft(name.ink, `${at}: Runbook fits`).toBeLessThanOrEqual(name.room);
    }
  }
  expect.soft(faults, `${at}: each row's parts`).toEqual([]);
  for (const [index, part] of ["priority", "urgency"].entries()) {
    const xs = drawn.rows.map((row) => row.columns[index]);
    expect
      .soft(
        xs.every((x) => typeof x === "number" && Math.abs(x - Number(xs[0])) <= 0.5),
        `${at}: the ${part} column starts at the same x on every row: ${xs.join(", ")}`
      )
      .toBe(true);
  }
  numbers[`${at} rows drawn whole`] = drawn.whole;
  numbers[`${at} rows that fit`] = drawn.capacity;
  const size = page.viewportSize();
  if (size !== null) {
    const pictureFit = PICTURE_FIT[`${size.width}x${size.height}`];
    if (pictureFit !== undefined) numbers[`${at} rows in the design picture`] = pictureFit;
  }
  expect
    .soft(drawn.whole, `${at}: number of rows drawn whole`)
    .toBe(Math.min(rows.length, drawn.capacity));
}

async function expectDocumentHead(
  page: Page,
  rows: readonly CompactRow[],
  at: string,
  wide: boolean
) {
  const document = rows.find((row) => row.kind === "document");
  if (document?.key === undefined) throw new Error("the fixture has no named project document");
  await expect(
    inboxRow(page, document.id),
    `${at}: the row's accessible name`
  ).toHaveAccessibleName(new RegExp(document.key));
  await selectRow(page, document.id);
  const heads = inboxPane(page)
    .locator(`header, [data-ask-card="${document.id}"] [data-ask-card-head]`)
    .or(readingView(page).locator("[data-inbox-reading-title]"));
  const ownerLabel = `CORE · ${document.key}`;
  const link = heads
    .getByRole("link", { name: ownerLabel, exact: true })
    .filter({ visible: true })
    .first();
  await expect(link, `${at}: the opened head's visible link to the project document`).toBeVisible();
  await expect(link).toHaveText(ownerLabel, { useInnerText: true });
  await expect(link).toHaveAttribute(
    "href",
    new RegExp(`/projects/CORE/documents/[^?]+\\?ask=${document.id}`)
  );
  const reading = await link.evaluate((element) => {
    const cut = [element, ...element.querySelectorAll("*")].filter(
      (part) =>
        part.clientWidth > 0 &&
        part.scrollWidth > part.clientWidth &&
        getComputedStyle(part).overflowX !== "visible"
    );
    return {
      cut: cut.length > 0,
      ellipsis: cut.some((part) => getComputedStyle(part).textOverflow === "ellipsis"),
    };
  });
  expect
    .soft(reading.ellipsis, `${at}: any clipped head name ends in an ellipsis`)
    .toBe(reading.cut);
  if (wide) expect.soft(reading.cut, `${at}: the card head draws the entire name`).toBe(false);
  if (!wide && page.viewportSize()?.width === 390) {
    const more = readingView(page).getByRole("button", { name: "More", exact: true });
    await more.tap();
    await expect(
      readingView(page).locator("[data-inbox-more-menu] [data-copy-ref] button"),
      `${at}: the reading strip's More holds Copy reference`
    ).toBeVisible();
    await more.tap();
    await link.tap();
    await expect(page).toHaveURL(/\/projects\/CORE\/documents\//);
  }
}

// SLOW(>=2s): the 20-item fixture is measured in three phone layouts.
compact(
  "phone row: two lines, 56 px, all Inbox kinds and marks @phone @phone-only @pr",
  async ({ page, scene }, info) => {
    compact.setTimeout(180_000);
    const numbers: Record<string, number> = {};
    try {
      for (const size of PHONE_ROW_SIZES) {
        await compactList(page, size, scene.rows.length);
        await expectCompactRows(
          page,
          scene.rows,
          `${size.width}x${size.height} touch`,
          true,
          true,
          numbers
        );
      }
    } finally {
      await recordNumbers(info, numbers, "compact-phone-rows");
    }
  }
);

// SLOW(>=2s): three list and reading-view loads, plus navigation to the document.
longDocument(
  "phone row: a long project document name shortens without crowding its neighbours @phone @phone-only @pr",
  async ({ page, scene }, info) => {
    longDocument.setTimeout(180_000);
    const numbers: Record<string, number> = {};
    try {
      for (const size of PHONE_ROW_SIZES) {
        const at = `${size.width}x${size.height} touch`;
        await compactList(page, size, scene.rows.length);
        await expectCompactRows(page, scene.rows, at, true, true, numbers);
        await expectDocumentHead(page, scene.rows, at, false);
      }
      expect(
        Object.entries(numbers).some(([name, value]) => name.endsWith("ellipsis") && value === 1),
        "the long document name exercises clipping at a phone width"
      ).toBe(true);
    } finally {
      await recordNumbers(info, numbers, "compact-phone-document");
    }
  }
);

// SLOW(>=2s): two phone loads and an 18-item fixture.
picture(
  "phone row: the picture's 18 items fit 14 or 17 whole rows @phone @phone-only @pr",
  async ({ page, scene }) => {
    for (const size of PHONE_ROW_SIZES.slice(0, 2)) {
      await compactList(page, size, scene.rows.length);
      const { whole } = await compactRowBoxes(page, true);
      expect(whole, `${size.width}x${size.height}: whole rows in the design picture`).toBe(
        PICTURE_FIT[`${size.width}x${size.height}`]
      );
    }
  }
);

async function readWideRows(
  page: Page,
  rows: readonly CompactRow[],
  touch: boolean,
  info: TestInfo,
  document = false
) {
  const numbers: Record<string, number> = {};
  const pointer = touch ? "touch" : "mouse";
  try {
    for (const [size, narrow] of [
      ...LIST_ROW_SIZES.map((size) => [size, false] as const),
      [LIST_ROW_SIZES[0], true] as const,
    ]) {
      const at = `${size.width}x${size.height} ${pointer}${narrow ? ", 320 px column" : ""}`;
      await compactList(page, size, rows.length);
      if (narrow) {
        await dragDividerTo(page, 0);
        expect((await columnWidths(page, at)).list, `${at}: the divider reached its minimum`).toBe(
          320
        );
      }
      await page.mouse.move(0, 0);
      await expectCompactRows(page, rows, at, false, touch, numbers);
      if (document) await expectDocumentHead(page, rows, at, size.width === 1440 && !narrow);
    }
    if (document) {
      expect(
        Object.entries(numbers).some(([name, value]) => name.endsWith("ellipsis") && value === 1),
        `${pointer}: the long document name exercises clipping in the wide layout`
      ).toBe(true);
    }
  } finally {
    await recordNumbers(info, numbers, "compact-list-rows");
  }
}

async function expectFineCheckboxes(page: Page) {
  const rows = page.getByTestId("inbox-list").locator(ROW);
  const shown = () =>
    rows.evaluateAll((items) =>
      items.flatMap((row) => {
        const check = row.querySelector("[data-inbox-row-check]");
        return check !== null && Number(getComputedStyle(check).opacity) === 1
          ? [row.getAttribute("data-inbox-row")]
          : [];
      })
    );
  const hovered = rows.nth(1);
  const focused = rows.nth(2);
  await expect
    .poll(shown, { message: "no fine-pointer checkbox before hover, focus or selection" })
    .toEqual([]);
  await hovered.locator("[data-inbox-row-age]").hover();
  const hoveredId = await hovered.getAttribute("data-inbox-row");
  await expect
    .poll(shown, { message: "hover shows only that row's checkbox" })
    .toEqual([hoveredId]);
  await page.mouse.move(0, 0);
  await focused.focus();
  const focusedId = await focused.getAttribute("data-inbox-row");
  await expect
    .poll(shown, { message: "focus shows only that row's checkbox" })
    .toEqual([focusedId]);
  await focused.getByRole("checkbox").check();
  await page.mouse.move(0, 0);
  const count = await rows.count();
  await expect
    .poll(async () => (await shown()).length, { message: "a marked row reveals all checkboxes" })
    .toBe(count);
  await focused.getByRole("checkbox").uncheck();
}

async function expectWideActions(
  page: Page,
  rows: readonly CompactRow[],
  done: string,
  answered: string
) {
  for (const kind of ["question", "approval", "reply"] as const) {
    const row = rows.find((item) => item.kind === kind);
    if (row === undefined) throw new Error(`the fixture has no ${kind}`);
    await selectRow(page, row.id);
    await expect
      .soft(inboxPane(page).locator("[data-inbox-dismiss]"), `${kind}: the head's Dismiss`)
      .toHaveCount(kind === "reply" ? 1 : 0);
    // The stacked card-head change puts Copy reference in the head's menu; the layout base
    // already owns a visible copy control in the head itself.
    const head = inboxPane(page);
    const direct = head.locator("header [data-copy-ref] button").filter({ visible: true }).first();
    const more = head.getByRole("button", { name: /^(More|More actions)$/ }).first();
    const copy = await settledState(`${kind}: the opened head's copy control`, [
      ["direct", direct],
      ["menu", more],
    ]);
    if (copy === "direct") {
      await expect(direct, `${kind}: the opened head offers Copy reference`).toBeVisible();
    } else {
      await more.click();
      await expect(
        page.getByRole("menu").getByRole("menuitem", { name: /^Copy reference/ }),
        `${kind}: the opened head's menu offers Copy reference`
      ).toBeVisible();
    }
    await page.keyboard.press("Escape");
  }

  // Verify the two unopened-row actions submit the intended threads. Do not write through a
  // HAR and then mistake a replayed GET for proof of persistence: Done is seeded separately.
  const replies = rows.filter((row) => row.kind === "reply");
  const [first, second] = replies;
  if (first === undefined || second === undefined)
    throw new Error("the fixture needs two waiting replies");
  const dismissPath = "/api/v1/me/inbox/dismiss";
  await page.route(`**${dismissPath}`, async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    await route.fulfill({
      status: 422,
      json: { code: "INVALID_DISMISS", error: "Dismissal held by this browser check." },
    });
  });
  const dismissal = () =>
    page.waitForRequest(
      (request) => request.method() === "POST" && new URL(request.url()).pathname === dismissPath
    );
  await compactList(page, LIST_ROW_SIZES[0], rows.length);
  const question = rows.find((row) => row.kind === "question");
  if (question === undefined) throw new Error("the fixture needs a question to keep open");
  await selectRow(page, question.id);
  await inboxRow(page, first.id).focus();
  await expect(inboxRow(page, first.id)).not.toHaveAttribute("data-inbox-selected", "true");
  const keyWrite = dismissal();
  await page.keyboard.press("e");
  expect(
    (await keyWrite).postDataJSON(),
    "`e` dismisses the focused, unopened thread"
  ).toMatchObject({ threads: [first.id] });
  await inboxRow(page, second.id).focus();
  await inboxRow(page, second.id).getByRole("checkbox").check();
  const barWrite = dismissal();
  await page.getByRole("button", { name: "Dismiss selected threads" }).click();
  expect(
    (await barWrite).postDataJSON(),
    "the selection bar dismisses the marked thread"
  ).toMatchObject({ threads: [second.id] });
  await page.goto(`${LIST_URL}&show=done`);
  const doneRow = inboxRow(page, done);
  await expect(doneRow.locator(WIDE_BLOCK), "Done uses the same two-line block").toBeVisible();
  const answeredBlock = inboxRow(page, answered).locator(WIDE_BLOCK);
  await expect(answeredBlock, "an answered ask in Done uses the compact block").toBeVisible();
  await expect(
    answeredBlock.locator("[data-inbox-avatar], [data-avatar]"),
    "a Done row without a writer leaves no empty avatar tile"
  ).toHaveCount(0);
  await doneRow.locator("[data-inbox-row-age]").hover();
  await expect(doneRow.getByRole("button", { name: /^Move to Inbox/ })).toBeVisible();
  await selectRow(page, done);
  await expect(inboxPane(page).getByRole("button", { name: /^Move to Inbox/ })).toBeVisible();
}

// SLOW(>=2s): three list geometries, focus and selection changes, and opened heads and Done.
compact(
  "list row: fine pointer, narrow column, checkbox and moved controls @pr",
  async ({ page, scene }, info) => {
    compact.setTimeout(240_000);
    await readWideRows(page, scene.rows, false, info);
    await compactList(page, LIST_ROW_SIZES[0], scene.rows.length);
    await expectFineCheckboxes(page);
    if (scene.done === undefined || scene.answered === undefined)
      throw new Error("the fixture needs a dismissed reply and an answered ask in Done");
    await expectWideActions(page, scene.rows, scene.done, scene.answered);
  }
);

async function expectTouchLinks(page: Page, rows: readonly CompactRow[], cited: string) {
  const ask = rows.find((row) => row.kind === "question" && row.urgency === "Blocking");
  const reply = rows.find((row) => row.kind === "reply");
  if (ask?.key === undefined || reply === undefined)
    throw new Error("the fixture needs a question and reply");
  const key = inboxRow(page, ask.id).getByRole("link", { name: ask.key, exact: true });
  for (const size of LIST_ROW_SIZES) {
    await compactList(page, size, rows.length);
    // The narrow-column trial has finished. Here its title must be present to test a tap on it.
    await dragDividerTo(page, size.width - PANE_AT_LEAST);
    for (const [id, from, link] of [
      [ask.id, reply.id, key],
      [
        reply.id,
        ask.id,
        inboxRow(page, reply.id).locator("[data-inbox-row-title] a[data-inbox-owner]"),
      ],
      [
        ask.id,
        reply.id,
        inboxRow(page, ask.id).locator(
          `[data-inbox-row-text] a[data-dispatch-ref="dispatch://${cited}"]`
        ),
      ],
    ] as const) {
      await selectRow(page, from);
      const href = await link.getAttribute("href");
      await link.tap();
      await expect
        .poll(
          () => {
            const url = new URL(page.url());
            return { path: url.pathname, item: url.searchParams.get("item") };
          },
          { message: `${size.width}: a tap on ${href} opens its own row, not the link` }
        )
        .toEqual({ path: "/", item: id });
      await expect(inboxRow(page, id)).toHaveAttribute("data-inbox-selected", "true");
    }
  }
  const issueUrl = new RegExp(`/issues/${ask.key}(?:/|\\?|$)`);
  await page.keyboard.press("o");
  await expect(page).toHaveURL(issueUrl);
  await compactList(page, LIST_ROW_SIZES[0], rows.length);
  await selectRow(page, ask.id);
  await inboxPane(page).locator(`a[href^="/issues/${ask.key}"]`).first().click();
  await expect(page).toHaveURL(issueUrl);
  await compactList(page, LIST_ROW_SIZES[0], rows.length);
  await key.click();
  await expect(page, "the same device's mouse follows the key link").toHaveURL(issueUrl);
}

compact.describe("compact list with touch", () => {
  compact.use({ hasTouch: true });
  // SLOW(>=2s): three list geometries and six taps followed by keyboard and owner navigation.
  compact(
    "list row: touch checkbox, narrow column and links that open the row @pr",
    async ({ page, scene }, info) => {
      compact.setTimeout(240_000);
      await readWideRows(page, scene.rows, true, info);
      if (scene.cited === undefined) throw new Error("the fixture has no inline issue reference");
      await expectTouchLinks(page, scene.rows, scene.cited);
    }
  );
});

// SLOW(>=2s): three widths, opening the document ask at each one.
longDocument(
  "list row: long project document name with a mouse @pr",
  async ({ page, scene }, info) => {
    longDocument.setTimeout(240_000);
    await readWideRows(page, scene.rows, false, info, true);
  }
);
longDocument.describe("long document with touch", () => {
  longDocument.use({ hasTouch: true });
  // SLOW(>=2s): three widths, opening the document ask at each one.
  longDocument(
    "list row: long project document name with touch @pr",
    async ({ page, scene }, info) => {
      longDocument.setTimeout(240_000);
      await readWideRows(page, scene.rows, true, info, true);
    }
  );
});

// SLOW(>=2s): six kinds measured at four viewport widths.
row31(
  "row 31: each Inbox kind is no taller than at the merge base @pr",
  async ({ page, scene }, info) => {
    const numbers: Record<string, number> = {};
    for (const width of ROW31_WIDTHS) {
      await compactList(page, { width, height: 900 }, scene.rows.length);
      for (const { id, kind } of scene.rows) {
        const { height } = await boxOf(inboxRow(page, id), `${kind} at ${width} px`);
        expect(height, `${kind} is drawn at ${width} px`).toBeGreaterThan(0);
        numbers[`${width} ${kind}`] = height;
      }
    }
    await recordNumbers(info, numbers, "inbox-row-31");
    if (process.env.DISPATCH_MEASURE_INBOX_ROWS_BASE === "1") return;
    for (const [key, height] of Object.entries(numbers)) {
      expect(height, `${key}: height of the compact row`).toBe(ROW_HEIGHT);
      const base = ROW31_BASE[key];
      if (base === undefined) throw new Error(`${key}: no measurement from the merge base`);
      // A project document's row can gain only the pixel it needs to match the other rows.
      const limit = base === 55 && key.endsWith(" document") ? base + 1 : base;
      expect(
        height,
        `${key}: the merge base drew ${base} px; the limit is ${limit} px`
      ).toBeLessThanOrEqual(limit);
    }
  }
);

// SLOW(>=2s): every visible row goes through the design audits at two widths.
compact("wide compact rows pass the design audits @pr", async ({ page, scene }, info) => {
  for (const width of [1440, SPLIT_WIDTH]) {
    await compactList(page, { width, height: 900 }, scene.rows.length);
    await expect(page.locator(WIDE_BLOCK)).toHaveCount(scene.rows.length);
    await expectDesignAudits(page, WIDE_BLOCK, "compact Inbox list rows");
    await page.screenshot({ path: info.outputPath(`rows-${width}.png`) });
    if (scene.done === undefined || scene.answered === undefined)
      throw new Error("the fixture needs two kinds of Done rows");
    await page.goto(`${LIST_URL}&show=done`);
    for (const id of [scene.done, scene.answered])
      await expect(inboxRow(page, id).locator(WIDE_BLOCK)).toBeVisible();
    await nextFrames(page);
    await expectDesignAudits(page, WIDE_BLOCK, "compact Done list rows");
    await page.screenshot({ path: info.outputPath(`done-rows-${width}.png`) });
  }
});

// SLOW(>=2s): the full mixed Inbox goes through the design audits with touch.
compact(
  "phone compact rows pass the design audits @phone @phone-only @pr",
  async ({ page, scene }, info) => {
    await compactList(page, PHONE_ROW_SIZES[0], scene.rows.length);
    await expect(page.locator(PHONE_BLOCK)).toHaveCount(scene.rows.length);
    await expectDesignAudits(page, PHONE_BLOCK, "compact Inbox phone rows");
    await page.screenshot({ path: info.outputPath("rows-390.png") });
    if (scene.done === undefined || scene.answered === undefined)
      throw new Error("the fixture needs two kinds of Done rows");
    await page.goto(`${LIST_URL}&show=done`);
    for (const id of [scene.done, scene.answered])
      await expect(inboxRow(page, id).locator(PHONE_BLOCK)).toBeVisible();
    await nextFrames(page);
    let sharedPresses = 0;
    await expectDesignAudits(page, PHONE_BLOCK, "compact Done phone rows", {
      verifyPhoneAgePress: async ({ row, x, y }) => {
        const hit = await page.evaluate(
          ({ x, y }) =>
            document
              .elementFromPoint(x, y)
              ?.closest("[data-inbox-row-age]")
              ?.closest("[data-inbox-phone-row]")
              ?.closest("[data-inbox-row]")
              ?.getAttribute("data-inbox-row"),
          { x, y }
        );
        expect(hit, "the audit point still hits the expected row's age").toBe(row);
        await expect(readingView(page)).toHaveCount(0);
        await page.touchscreen.tap(x, y);
        await expect(readingViewOf(page, row)).toBeVisible();
        expect(new URL(page.url()).pathname).toBe("/");
        await backToList(page);
        sharedPresses++;
      },
    });
    expect(
      sharedPresses,
      "the Done fixture exercises the shared key and age hit area"
    ).toBeGreaterThan(0);
    await page.screenshot({ path: info.outputPath("done-rows-390.png") });
  }
);
