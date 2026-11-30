/**
 * The Inbox page's two layouts by the window's width: from one split width the list and the
 * reading pane stand side by side, and below it the phone layout draws the list under its one
 * bar and an opened item under its one strip. Side by side, no vertical band of the
 * Inbox is left empty, and the divider keeps the list and the pane readable; on the phone layout
 * a row holds only who wrote, where, when, its marks and two lines of its text.
 */
import { setLiveSessions } from "./agents";
import {
  createArtifactAsk,
  createAsk,
  createIssue,
  createProject,
  createProjectDocument,
  getInbox,
  listMyReplies,
  requestApproval,
} from "./api";
import { inboxPane, selectRow } from "./inbox-pane";
import {
  agentRowId,
  asSession,
  COMPACT_VIEWPORT_WIDTH,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { PHONE_LAYOUT_WIDTH, SPLIT_WIDTH } from "./reading-pane";
import { settledValue } from "./settled";
import { expect, type Page, type TestInfo, test } from "./test";
import { asUser } from "./users";

/** R1: the widest window the phone layout may still draw, and the smallest list and pane. */
const SPLIT_AT_MOST = 1100;
const LIST_AT_LEAST = 320;
const PANE_AT_LEAST = 480;
/** R2: the widest vertical band of the Inbox that may hold no text, control or picture. */
const BAND_AT_MOST = 64;
/** The window height the two layouts are read at, a laptop's. */
const HEIGHT = 900;

/** Who wrote every seeded item: the thread session, live under its title (`setLiveSessions`). */
const AUTHOR = THREAD_SESSION.title;

/** The issue page's words for a document's approval state (`ApprovalState` on the issue page),
 *  which an approval mark on a row reads in too. */
const APPROVAL_WORDS =
  /^(Approved v\d+( · changed since)?|Awaiting approval|Changes requested|Not requested)$/;

/** Nine questions as a person reads them in an Inbox: whole sentences, each on its own issue,
 *  40 to 54 characters, about 280 to 370 px on a row's first line. A band in the list column
 *  depends on how long its rows' words are: these fill a list column of 440 px, and leave more
 *  than 64 px empty in one that takes 40 % of a window of 1920 px. */
const QUESTIONS = [
  ["Mirror retries", "Should the mirror retry a failed replay three times?"],
  ["Ledger rollout", "Do we roll the ledger out to the eastern region first?"],
  ["Clock drift", "Is a drift of four seconds an hour too much?"],
  ["Lease handover", "Can the lease move before the old write ends?"],
  ["Retry budget", "Which team owns the retry budget next quarter?"],
  ["Window size", "Should the replay window grow to two hours?"],
  ["Audit export", "Do we export the audit trail once a day?"],
  ["Build cache", "May the build cache keep artefacts for a month?"],
  ["Pager rota", "Who takes the pager while the team is away?"],
] as const;

/** Forty paragraphs, so the document runs far below the reading pane. */
const LONG_SPEC = [
  "# Replay window",
  ...Array.from(
    { length: 40 },
    (_, index) =>
      `Paragraph ${index + 1}: the replay reads the ledger, then the mirror, and each keeps a clock of its own that drifts by a few seconds an hour, so the window is read twice before it is trusted.`
  ),
].join("\n\n");

/** The twelve items the side-by-side rows read: a short ask, a reply and a long document among
 *  nine questions written as sentences. */
async function seedTwelve(): Promise<{ doc: string; reply: string; short: string }> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const shortIssue = await createIssue({ project: "CORE", title: "Release day" });
  const short = await createAsk(shortIssue.key, { question: "Ship it today?" }, asSession());
  for (const [title, question] of QUESTIONS) {
    const issue = await createIssue({ project: "CORE", title });
    await createAsk(issue.key, { question }, asSession());
  }
  const docIssue = await createIssue({ project: "CORE", spec: LONG_SPEC, title: "Replay window" });
  const approval = await requestApproval(
    docIssue.primary_artifact_id,
    { summary: "The replay draft." },
    asSession()
  );
  if (approval.ask === null) throw new Error("the approval request recorded no ask");
  const replyIssue = await createIssue({ project: "CORE", title: "Audit clock" });
  const reply = replyRowId(
    await seedCommentThread(
      replyIssue.key,
      "Please fix the flaky clock test before the freeze.",
      "Done: the clock test is green, and it now waits for the mirror's clock before it reads."
    )
  );
  return { doc: approval.ask.id, reply, short: short.id };
}

/** The page of alice's Inbox at `width`, once its list draws `rows` rows. */
async function openInbox(page: Page, width: number, rows: number): Promise<void> {
  await page.setViewportSize({ height: HEIGHT, width });
  await page.goto("/");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(rows);
}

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
  return settledValue(`the layout at ${width}x${HEIGHT}`, () => drawnLayout(page), [0]);
}

/**
 * The sidebar on a fresh load of the Inbox at `width`, against R1's last sentence: below 1280 px
 * a drawer, whose navigation stays hidden until the Menu button opens it, and at 1280 px docked
 * beside the Inbox with no Menu button. The page is loaded with no item in its address, so below
 * the split width the list and its bar are drawn and the bar's Menu with them.
 */
async function expectSidebar(page: Page, width: number): Promise<void> {
  await openInbox(page, width, 12);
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

/** Drags the divider between the list and the pane to `x`, the way a pointer does. */
async function dragDividerTo(page: Page, x: number): Promise<void> {
  const divider = page.getByTestId("inbox-pane-divider");
  await expect(divider, "the divider between the list and the pane").toBeVisible();
  // The divider is visible, as the line above waited for, so its box is drawn by now.
  const box = await divider.boundingBox();
  if (box === null) throw new Error("the divider between the list and the pane is not drawn");
  const y = box.y + box.height / 2;
  await page.mouse.move(box.x + box.width / 2, y);
  await page.mouse.down();
  await page.mouse.move(x, y, { steps: 8 });
  await page.mouse.up();
}

/** Writes a row's measured numbers into its results and its log, also when a limit fails. */
async function recordNumbers(testInfo: TestInfo, numbers: Record<string, number>): Promise<void> {
  const body = JSON.stringify(numbers);
  console.log(`layout numbers: ${testInfo.title}: ${body}`);
  await testInfo.attach("layout-numbers", { body, contentType: "application/json" });
}

// R1: one split width W of at most 1100 px: side by side at every width from W up, the phone
// layout below it, read every 2 px from 768 px to 1440 px, 1146x900 - a third of an ultrawide -
// among them. At W - 2 px, W, 1146, 1278 and 1280 px the sidebar is a drawer below 1280 px and
// docked at 1280 px. At W and at 1280 px the divider keeps the list 320 px and the pane 480 px
// wide at its default place and at both ends of a drag.
// SLOW(>=2s): twelve items seeded, then the layout read at 337 widths, five loads read for the
// sidebar, and six divider places.
test("the Inbox has two layouts: side by side from one split width of at most 1100 px, the phone layout below it, the sidebar a drawer below 1280 px, and the divider keeps the list 320 px and the pane 480 px wide", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  await seedTwelve();
  const alice = await asUser(browser, "alice");
  const numbers: Record<string, number> = {};
  try {
    const page = await alice.newPage();
    await openInbox(page, 1440, 12);
    const third = (await drawnIds(page))[2] ?? "";
    await selectRow(page, third);

    const widths = Array.from({ length: 337 }, (_, index) => 768 + 2 * index);
    const layouts = new Map<number, string>();
    for (const width of widths) {
      await page.setViewportSize({ height: HEIGHT, width });
      layouts.set(width, await layoutNow(page));
    }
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
    await alice.close();
  }
});

// The divider's limits where the columns and the divider mount in one commit: an item opened
// below the split width, then the window widened past it. The divider's largest value is the
// widest list that leaves the pane its minimum, and its value is the list's drawn width, also
// after ArrowRight asks for a wider list than the grid can draw.
// SLOW(>=2s): one ask seeded, opened on the phone layout, and the window widened.
test("an item opened below the split width keeps the divider's limits once the window widens past it", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Release day" });
  const ask = await createAsk(issue.key, { question: "Ship it today?" }, asSession());
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openInbox(page, PHONE_LAYOUT_WIDTH, 1);
    await selectRow(page, ask.id);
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
  } finally {
    await alice.close();
  }
});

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
    const unseen = (element: Element | null): boolean => {
      for (let at = element; at !== null; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (style.display === "none" || style.visibility !== "visible" || style.opacity === "0") {
          return true;
        }
        if (style.clip === "rect(0px, 0px, 0px, 0px)" || style.clipPath === "inset(50%)")
          return true;
      }
      return false;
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
    const add = (element: Element, box: DOMRect) => {
      let [from, to, high, low] = [box.left, box.right, box.top, box.bottom];
      for (let at = element.parentElement; at !== null; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (style.overflowX === "visible" && style.overflowY === "visible") continue;
        const cut = at.getBoundingClientRect();
        [from, to, high, low] = [
          Math.max(from, cut.left),
          Math.min(to, cut.right),
          Math.max(high, cut.top),
          Math.min(low, cut.bottom),
        ];
      }
      [from, to] = [Math.max(from, left), Math.min(to, right)];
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

// R2: from the split width to 2560 px, with a short ask, a reply and a long document open in
// turn, no vertical band of the Inbox wider than 64 px holds no text, control or picture.
// SLOW(>=2s): twelve items seeded, then three items opened at each of four sizes.
test("from the split width to 2560 px the Inbox leaves no empty band wider than 64 px, whichever item is open", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const seed = await seedTwelve();
  const alice = await asUser(browser, "alice");
  const numbers: Record<string, number> = {};
  const opened: [string, string, string][] = [
    ["a short ask", seed.short, "Ship it today?"],
    ["a reply", seed.reply, "the clock test is green"],
    ["a long document", seed.doc, "Paragraph 1:"],
  ];
  try {
    const page = await alice.newPage();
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
        await expect(page.locator("[data-inbox-row]")).toHaveCount(12);
        await page.mouse.move(0, 0);
        await expect(inboxPane(page).getByText(words).first()).toBeVisible();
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
    await alice.close();
  }
});

/** What one phone row must hold, by the item it lists. */
interface PhoneRowWant {
  /** Who wrote what the row shows, as the row names them. */
  readonly author: string;
  /** The issue's key, the project document's name, or nothing for an item with neither. */
  readonly key: string | undefined;
  readonly kind: string;
  /** The item's own text, whitespace folded: the question, or the newest reply's first line. */
  readonly text: string;
  /** The urgency mark's words where the item is urgent. */
  readonly urgency: string | undefined;
}

/**
 * What a phone row draws against what it must hold: every visible text and picture of the row in
 * reading order, each named as the part it belongs to, and the first rule the row breaks, or
 * undefined. The parts are known by what they say - who wrote by their name, the key by its
 * words, the age by its `time`, the urgency mark by its word, the approval mark by the issue page's
 * words, the text by the item's own words - so a part the row draws that is none of them is a
 * part the row must not hold.
 */
function phoneRowBreak(page: Page, id: string, want: PhoneRowWant): Promise<string | undefined> {
  return page.locator(`[data-inbox-row="${id}"]`).evaluate(
    (row, { approvalWords, want }) => {
      const approval = new RegExp(approvalWords);
      const fold = (words: string) => words.replace(/\s+/g, " ").trim();
      const unseen = (element: Element | null): boolean => {
        for (let at = element; at !== null && at !== row.parentElement; at = at.parentElement) {
          const style = getComputedStyle(at);
          if (style.display === "none" || style.visibility !== "visible" || style.opacity === "0") {
            return true;
          }
          if (style.clip === "rect(0px, 0px, 0px, 0px)" || style.clipPath === "inset(50%)") {
            return true;
          }
        }
        return false;
      };
      /** The part of `box` the row's scrollers and cuts leave drawn, or null. A text's own element
       *  cuts it too (`ownCut`): a row's text clamped to two lines draws no third. */
      const drawn = (element: Element, box: DOMRect, ownCut = false) => {
        let [from, to, high, low] = [box.left, box.right, box.top, box.bottom];
        for (let at: Element | null = element; at !== null; at = at.parentElement) {
          const style = getComputedStyle(at);
          const visible = style.overflowX === "visible" && style.overflowY === "visible";
          if ((at === element && !ownCut) || visible) {
            continue;
          }
          const cut = at.getBoundingClientRect();
          [from, to, high, low] = [
            Math.max(from, cut.left),
            Math.min(to, cut.right),
            Math.max(high, cut.top),
            Math.min(low, cut.bottom),
          ];
        }
        return to - from > 0.5 && low - high > 0.5 ? { from, high, low } : null;
      };

      const buttons = row.querySelectorAll('button, [role="button"]');
      if (buttons.length > 0) {
        const button = buttons[0] as Element;
        return `the ${want.kind} row holds a button: "${button.getAttribute("aria-label") ?? fold(button.textContent ?? "")}"`;
      }
      const boxes = row.querySelectorAll('input[type="checkbox"]');
      if (boxes.length !== 1) return `the ${want.kind} row holds ${boxes.length} checkboxes, not 1`;
      const check = boxes[0] as HTMLInputElement;
      if (unseen(check) || !(check.getAttribute("aria-label") ?? "").startsWith("Select ")) {
        return `the ${want.kind} row's checkbox is not the drawn "Select …" box of main`;
      }

      type Part = "approval" | "age" | "author" | "checkbox" | "key" | "text" | "urgency";
      const order: readonly Part[] = [
        "checkbox",
        "author",
        "key",
        "age",
        "urgency",
        "approval",
        "text",
      ];
      /** Each drawn line of each part, for the order, and each part's words, once per text. */
      const pieces: { from: number; high: number; low: number; part: Part; words: string }[] = [];
      const spoken: { part: Part; words: string }[] = [];
      const checkBox = drawn(check, check.getBoundingClientRect());
      if (checkBox !== null) pieces.push({ ...checkBox, part: "checkbox", words: "checkbox" });
      const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
      const textLines = new Set<number>();
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const parent = node.parentElement;
        const words = fold(node.textContent ?? "");
        if (parent === null || words === "" || unseen(parent)) continue;
        const range = document.createRange();
        range.selectNodeContents(node);
        const lines = [...range.getClientRects()].flatMap((box) => drawn(parent, box, true) ?? []);
        if (lines.length === 0) continue;
        const owner = parent.closest("[data-agent-name]");
        let part: Part | undefined;
        if ((owner !== null && row.contains(owner)) || words === want.author) part = "author";
        else if (parent.closest("time") !== null) part = "age";
        else if (/^(Blocking|High|Medium|Low)$/.test(words)) part = "urgency";
        else if (approval.test(words)) part = "approval";
        else if (want.key !== undefined && words === want.key) part = "key";
        else if (want.text.includes(words)) part = "text";
        if (part === undefined)
          return `the ${want.kind} row holds a part a phone row has none of: "${words}"`;
        if (part === "text") for (const line of lines) textLines.add(Math.round(line.high / 4));
        for (const line of lines) pieces.push({ ...line, part, words });
        spoken.push({ part, words });
      }
      for (const picture of row.querySelectorAll('svg, img, canvas, [role="img"]')) {
        if (unseen(picture)) continue;
        const box = drawn(picture, picture.getBoundingClientRect());
        const owner = picture.closest("[data-agent-name]");
        if (box === null || (owner !== null && row.contains(owner))) continue;
        return `the ${want.kind} row holds a picture a phone row has none of: ${picture.getAttribute("aria-label") ?? picture.tagName.toLowerCase()}`;
      }

      // Reading order: a piece on a higher line first, then from the left along one line.
      pieces.sort((one, other) =>
        one.low <= other.high + 2 ? -1 : other.low <= one.high + 2 ? 1 : one.from - other.from
      );
      const named = (part: Part) =>
        ({
          age: "age",
          approval: "approval mark",
          author: "who wrote",
          checkbox: "checkbox",
          key: "key",
          text: "text",
          urgency: "urgency mark",
        })[part];
      for (let index = 1; index < pieces.length; index += 1) {
        const [before, after] = [pieces[index - 1], pieces[index]];
        if (before === undefined || after === undefined) continue;
        if (order.indexOf(after.part) < order.indexOf(before.part)) {
          return `on the ${want.kind} row the ${named(before.part)} "${before.words}" stands before the ${named(after.part)} "${after.words}", which comes first`;
        }
      }
      const words = (part: Part) =>
        fold(
          spoken
            .filter((piece) => piece.part === part)
            .map((piece) => piece.words)
            .join(" ")
        );
      if (words("author") !== want.author) {
        return `the ${want.kind} row names "${words("author")}" as who wrote, not "${want.author}"`;
      }
      if (words("key") !== (want.key ?? "")) {
        return `the ${want.kind} row's key reads "${words("key")}", not "${want.key ?? ""}"`;
      }
      if (words("age") === "") return `the ${want.kind} row draws no age`;
      if (words("urgency") !== (want.urgency ?? "")) {
        return `the ${want.kind} row's urgency mark reads "${words("urgency")}", not "${want.urgency ?? ""}"`;
      }
      const opening = want.text.slice(0, 24);
      if (!words("text").startsWith(opening)) {
        return `the ${want.kind} row's text reads "${words("text").slice(0, 60)}", not the item's own "${opening}"`;
      }
      if (textLines.size > 2)
        return `the ${want.kind} row draws its text on ${textLines.size} lines, not 2`;
      return undefined;
    },
    { approvalWords: APPROVAL_WORDS.source, want }
  );
}

// R3: below the split width, at a phone's 390x844 and at the split width less 2 px, each row of
// the list holds only who wrote, the key, the age, the urgency mark and the approval mark where
// the item has them, urgency first, and its text on at most two lines: no button and no other
// chip or badge, and the checkbox `main` draws there.
// SLOW(>=2s): seven items seeded, one of each kind, then the list read at two widths.
test("a phone row holds who wrote, the key, the age, the item's marks and two lines of its text, and nothing else @phone", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const long = (subject: string) =>
    `${subject}: the mirror replays the ledger twice before it is trusted, the clocks of the two drift by a few seconds an hour, and the audit reads both before it signs the window off.`;
  const question = await createIssue({
    project: "CORE",
    title: "Lease handover for the eastern mirror region before the audit window closes",
  });
  await createAsk(question.key, { question: long("Can the lease move now") }, asSession());
  await createIssue({
    project: "CORE",
    spec: [
      "# Rollout order",
      "",
      ':::ask{#rollout-order urgency="med" multiple="false" state="open"}',
      long("Which service moves first"),
      "",
      "- Ledger first",
      "- Mirror first",
      ":::",
      "",
    ].join("\n"),
    title: "Rollout order for the ledger and the mirror across the three regions this quarter",
  });
  const gated = await createIssue({
    project: "CORE",
    spec: "# Replay window\n\nThe mirror replays the last hour.\n",
    title: "Replay window for the mirror while the backlog clears after the regional move",
  });
  await requestApproval(
    gated.primary_artifact_id,
    { summary: long("The replay window draft") },
    asSession()
  );
  await createAsk(
    gated.key,
    { question: long("May the replay start before the window is approved"), urgency: "high" },
    asSession()
  );
  const runbook = await createProjectDocument("CORE", {
    content: "# Runbook\n\nRestart, reseed, reopen.\n",
    name: "Runbook",
  });
  await createArtifactAsk(
    runbook.artifact.id,
    { question: long("Does the runbook keep the old restart order") },
    asSession()
  );
  const replied = await createIssue({
    project: "CORE",
    title: "Audit clock for the nightly replay of the ledger and the mirror in every region",
  });
  await seedCommentThread(
    replied.key,
    "Please fix the flaky clock test before the freeze.",
    long("Done, the clock test is green")
  );
  await seedAgentThread({ body: "What is the rollout status?", replies: [long("Green")] });

  // A decision block reaches the Inbox once the server has indexed the spec that holds it.
  await expect
    .poll(async () => (await getInbox()).some((ask) => ask.block_id === "rollout-order"))
    .toBe(true);
  const fold = (words: string) => words.replace(/\s+/g, " ").trim();
  /** Who wrote, as a row names them: the seeded session by its title, a person by their login. */
  const writer = (actor: { id: string; kind: string }) =>
    actor.kind === "session" ? AUTHOR : actor.id;
  const wants = new Map<string, PhoneRowWant>();
  for (const ask of await getInbox()) {
    const kind = ask.kind === "approval" ? "approval" : ask.block_id ? "decision" : "question";
    wants.set(ask.id, {
      author: writer(ask.author),
      key: ask.issue?.key ?? ask.issue_key ?? ask.document?.name ?? undefined,
      kind: ask.document === undefined ? kind : `${kind} on a document`,
      text: fold(ask.question),
      urgency:
        ask.urgency === "high" ? "High" : ask.urgency === "blocking" ? "Blocking" : undefined,
    });
  }
  for (const thread of (await listMyReplies({ kind: ["reply", "agent"], state: "inbox" })).rows ??
    []) {
    const agent = thread.kind === "agent";
    wants.set(agent ? agentRowId(thread.thread_id) : replyRowId(thread.thread_id), {
      author: writer(thread.reply.author),
      key: agent ? undefined : thread.issue?.key,
      kind: agent ? "agent" : "reply",
      text: fold(thread.reply.first_line),
      urgency: undefined,
    });
  }
  expect([...wants.values()].map(({ kind }) => kind).sort()).toEqual([
    "agent",
    "approval",
    "decision",
    "question",
    "question",
    "question on a document",
    "reply",
  ]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const size of [
      { height: 844, width: 390 },
      { height: HEIGHT, width: PHONE_LAYOUT_WIDTH },
    ]) {
      await page.setViewportSize(size);
      await page.goto("/");
      await expect(page.locator("[data-inbox-row]")).toHaveCount(wants.size);
      await expect(page.locator("[data-inbox-phone-bar]")).toBeVisible();
      for (const [id, want] of wants) {
        expect
          .soft(await phoneRowBreak(page, id, want), `at ${size.width}x${size.height}`)
          .toBeUndefined();
      }
    }
  } finally {
    await alice.close();
  }
});
