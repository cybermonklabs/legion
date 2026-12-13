/**
 * The Inbox page's two layouts by the window's width: from one split width the list and the
 * reading pane stand side by side, and below it the phone layout draws the list under its one
 * bar and an opened item under its one strip. Side by side, no vertical band of the
 * Inbox is left empty, and the divider keeps the list and the pane readable; on the phone layout
 * a row holds only who wrote, where, when, its marks and one line of its text (spec R9).
 * @stack real each row seeds questions, approval requests and threads through the server, and the
 * Inbox draws the items the server lists for the reader
 */
import type { InboxRow } from "@legion/contracts";
import { statusLabel } from "../web/src/features/project/board-model";
import { contrastRatio, type Oklch } from "../web/src/theme/contrast";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  createArtifactAsk,
  createAsk,
  createIssue,
  createProject,
  createProjectDocument,
  getInbox,
  getIssue,
  listMyReplies,
  patchIssue,
  requestApproval,
  setGatedSteps,
} from "./api";
import { chooseShow } from "./filters";
import { dragDividerTo, inboxList, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import {
  agentRowId,
  asSession,
  COMPACT_VIEWPORT_WIDTH,
  OTHER_SESSION,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { PHONE_LAYOUT_WIDTH, SPLIT_WIDTH } from "./reading-pane";
import { sessionIds } from "./session-ids";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, type TestInfo, test } from "./test";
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

/** The copy control an item's "⋯" menu holds (`COPY_REF_SELECTOR` in `refs/CopyRefButton.tsx`). */
const COPY_REF_SELECTOR = "[data-copy-ref] button";

/** Nine questions as a person reads them in an Inbox: whole sentences, each on its own issue,
 *  40 to 54 characters, about 280 to 370 px on a row's first line. A band in the list column
 *  depends on how long its rows' words are: these fill a list column of 520 px, and leave more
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
    await alice.close();
  }
});

/** The height of every compact row, phone and list alike (spec R9, R15; the panels design, 18.2). */
const ROW_HEIGHT = 56;

/** The room under which the list row's title and its line two's text are left out (the panels
 *  design, 18.3). */
const SHORTEST_ROOM = 40;

/** The width a project document's name in the key's place shortens to and no less (spec R9,
 *  R15), so the columns after it stay inside the row. */
const DOCUMENT_NAME_AT_LEAST = 64;

/** The project document's name of the second seed of c-phone-row and c-list-row: a real name,
 *  70 characters, that no compact row's line one holds whole at its narrowest widths. */
const LONG_DOCUMENT_NAME = "Incident response runbook for the eastern mirror nightly replay window";

/** The phone widths c-phone-row reads: 390x844, 768x1024 and the split width less 2 px. */
const PHONE_SIZES = [
  { height: 844, width: 390 },
  { height: 1024, width: 768 },
  { height: HEIGHT, width: PHONE_LAYOUT_WIDTH },
] as const;

/** The rows each compact picture counts whole in its list (the panels design, 18.4):
 *  `compact-390-png` v2, `compact-768-png` v2, `compact-1440-png` v2 and `compact-1146-png` v2. */
const PICTURE_FIT: Readonly<Record<string, number>> = {
  "1146x768": 12,
  "1440x900": 14,
  "390x844": 14,
  "768x1024": 17,
};

/** Each urgency's word, as every row draws it. */
const URGENCY_WORDS: Readonly<Record<string, string>> = {
  blocking: "Blocking",
  high: "High",
  low: "Low",
  med: "Medium",
};

/** A long text, so every row has to cut it. */
const longText = (subject: string) =>
  `${subject}: the mirror replays the ledger twice before it is trusted, the clocks of the two drift by a few seconds an hour, and the audit reads both before it signs the window off.`;

/** What one compact row must hold, by the item it lists. */
interface CompactWant {
  /** The approval words expected from the seed's writes, including a step prefix on a multi-step
   *  gate, or null for an item on no issue: a project-document ask or an Agent row. */
  readonly approval: string | null;
  /** Who wrote what the row shows, as the phone row names them. */
  readonly author: string;
  /** The issue's key, or the project document's name in its place; undefined for an Agent row. */
  readonly key: string | undefined;
  readonly kind: string;
  /** The priority's label, "P1", or undefined for an item with none. */
  readonly priority: string | undefined;
  /** The status's words, the status mark's accessible name, or undefined for an item on no issue. */
  readonly status: string | undefined;
  /** The item's own text, whitespace folded: the question, or the newest reply's first line. */
  readonly text: string;
  /** The urgency's word, or undefined for a thread. */
  readonly urgency: string | undefined;
}

/** The words each row is read for, by its id. */
type CompactWants = ReadonlyMap<string, CompactWant>;

/** Whether the row lists an ask on a project document, which names the document in the key's
 *  place (`compactWants`'s kind). */
function onDocument(want: CompactWant): boolean {
  return want.kind.endsWith("on a document");
}

/** The seed's one ask on a project document: its row's id and what the row must hold. */
function documentRow(wants: CompactWants): readonly [string, CompactWant] {
  const found = [...wants].find(([, want]) => onDocument(want));
  if (found === undefined) throw new Error("the seed lists no ask on a project document");
  return found;
}

/** What the list's rows hold, read back from the server - `inbox`, the asks the seed's last read
 *  of the Inbox answered, and the reader's thread rows - with approval words derived separately
 *  from the seed's writes (`approvals`, by issue key), never from the response's gate. */
async function compactWants(
  inbox: readonly InboxRow[],
  approvals: ReadonlyMap<string, string>
): Promise<CompactWants> {
  const fold = (words: string) => words.replace(/\s+/g, " ").trim();
  const writer = (actor: { id: string; kind: string }) =>
    actor.kind === "session" ? AUTHOR : actor.id;
  const wants = new Map<string, CompactWant>();
  const approvalFor = (key: string | undefined): string | null => {
    if (key === undefined) return null;
    const words = approvals.get(key);
    if (words === undefined) throw new Error(`the seed has no approval expectation for ${key}`);
    return words;
  };
  for (const ask of inbox) {
    const kind = ask.kind === "approval" ? "approval" : ask.block_id ? "decision" : "question";
    const level = ask.resolved_priority ?? ask.priority;
    const key = ask.issue?.key ?? ask.issue_key ?? undefined;
    wants.set(ask.id, {
      approval: approvalFor(key),
      author: writer(ask.author),
      key: key ?? ask.document?.name ?? undefined,
      kind: ask.document === undefined ? kind : `${kind} on a document`,
      priority: level === null || level === undefined ? undefined : `P${level}`,
      status:
        ask.issue?.status === undefined || ask.issue.status === ""
          ? undefined
          : statusLabel(ask.issue.status as never),
      text: fold(ask.question),
      urgency: URGENCY_WORDS[ask.urgency ?? ""],
    });
  }
  for (const thread of (await listMyReplies({ kind: ["reply", "agent"], state: "inbox" })).rows ??
    []) {
    const agent = thread.kind === "agent";
    const level = agent ? null : (thread.resolved_priority ?? thread.priority);
    const key = agent ? undefined : thread.issue?.key;
    wants.set(agent ? agentRowId(thread.thread_id) : replyRowId(thread.thread_id), {
      approval: approvalFor(key),
      author: writer(thread.reply.author),
      key,
      kind: agent ? "agent" : "reply",
      priority: level === null || level === undefined ? undefined : `P${level}`,
      status:
        agent || thread.issue?.status === undefined || thread.issue.status === ""
          ? undefined
          : statusLabel(thread.issue.status as never),
      text: fold(thread.reply.first_line),
      urgency: undefined,
    });
  }
  return wants;
}

/** An issue of `project` with `title`, at `status` and `priority` (none where undefined). */
async function issueAt(
  project: string,
  title: string,
  status: string,
  priority: number | undefined,
  spec?: string
): Promise<string> {
  const issue = await createIssue({ project, title, ...(spec === undefined ? {} : { spec }) });
  await patchIssue(issue.key, {
    ...(status === "triage" ? {} : { status: status as never }),
    ...(priority === undefined ? {} : { priority }),
  });
  return issue.key;
}

/** A spec holding one decision block of `urgency`, which the Inbox lists once it is indexed. */
function decisionSpec(id: string, urgency: string, question: string): string {
  return [
    `# ${id}`,
    "",
    `:::ask{#${id} urgency="${urgency}" multiple="false" state="open"}`,
    question,
    "",
    "- Ledger first",
    "- Mirror first",
    ":::",
    "",
  ].join("\n");
}

/**
 * The seed of c-phone-row and c-list-row: 20 items of every kind the Inbox lists, each with a long
 * title and a long text, over the priorities P0 to P3 and none, the urgencies blocking, high, med
 * and low, and four issue statuses; one ask on a project document; and in the project GATE, which
 * gates its spec and verification, an urgent question on an issue whose spec waits for approval,
 * and a question on an issue whose spec nobody has put to a person. CORE gates no step, so its
 * issues show their primary document's state with no step name.
 * `documentName` names the project document; the checks' second seed names it
 * `LONG_DOCUMENT_NAME` and changes nothing else.
 */
async function seedCompactRows(documentName = "Runbook"): Promise<CompactWants> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "GATE", name: "Gated" });
  await setGatedSteps("GATE", ["spec", "criteria"]);
  const approvals = new Map<string, string>();
  // Long titles of words no two share much of: the server refuses an issue whose title is close
  // to another's (409 with its near copies).
  const titles: Readonly<Record<string, string>> = {
    "Audit clock": "Audit clock flakiness in nightly integration suites since the toolchain bump",
    "Clock drift": "Clock drift alarms fire twice an hour on hosts running the older kernel build",
    "Decision audit-scope":
      "Audit scope agreement with compliance about archived snapshot retention",
    "Decision replay-cut":
      "Replay cutoff choice when consumers lag behind producer offsets overnight",
    "Decision rollout-order":
      "Rollout sequence decision for payments, search and notification services",
    "Gated audit": "Gated checklist covering access reviews, key rotation and quarterly log export",
    "Gated replay": "Gated proposal for throttling bulk exports from analytical warehouses at peak",
    "Lease handover":
      "Lease handover moves the primary lock once the previous writer drains its queue",
    "Ledger gap":
      "Ledger gap investigation for missing entries between consecutive batch boundaries",
    "Ledger rollout":
      "Ledger rollout ordering across regions, starting with the smallest tenant group",
    "Mirror cutover": "Mirror cutover runbook describing traffic shift steps and rollback triggers",
    "Mirror lag":
      "Mirror lag dashboard missing percentile panels after the metrics backend migration",
    "Pager rota": "Pager rota coverage during the holiday fortnight for every on-call engineer",
    "Replay window": "Replay window specification draft waiting on stakeholder sign-off this month",
    "Retry budget": "Retry budget ownership after the platform reorganisation finishes in spring",
    "Window size": "Window size for replays when the backlog exceeds two hours of buffered traffic",
  };
  const title = (subject: string) => titles[subject] ?? subject;
  const questions: [string, string, number | undefined, string][] = [
    ["Lease handover", "in_progress", 0, "blocking"],
    ["Ledger rollout", "todo", 1, "high"],
    ["Clock drift", "backlog", 2, "med"],
    ["Retry budget", "triage", 3, "low"],
    ["Window size", "todo", undefined, "med"],
    ["Pager rota", "in_progress", 0, "low"],
  ];
  for (const [subject, status, priority, urgency] of questions) {
    const key = await issueAt("CORE", title(subject), status, priority);
    approvals.set(key, "Not requested");
    await createAsk(
      key,
      {
        question: longText(`Can the ${subject.toLowerCase()} move now`),
        urgency: urgency as never,
      },
      asSession()
    );
  }
  const runbook = await createProjectDocument("CORE", {
    content: "# Runbook\n\nRestart, reseed, reopen.\n",
    name: documentName,
  });
  await createArtifactAsk(
    runbook.artifact.id,
    { question: longText("Does the runbook keep the old restart order"), urgency: "low" },
    asSession()
  );
  const decisions: [string, string, number | undefined, string][] = [
    ["rollout-order", "backlog", 2, "med"],
    ["replay-cut", "in_progress", 0, "blocking"],
    ["audit-scope", "triage", undefined, "low"],
  ];
  for (const [id, status, priority, urgency] of decisions) {
    const key = await issueAt(
      "CORE",
      title(`Decision ${id}`),
      status,
      priority,
      decisionSpec(id, urgency, longText(`Which service moves first for ${id}`))
    );
    approvals.set(key, "Not requested");
  }
  for (const [subject, priority] of [
    ["Replay window", 1],
    ["Mirror cutover", 3],
  ] as const) {
    const key = await issueAt("CORE", title(subject), "todo", priority, `# ${subject}\n\nDraft.\n`);
    const issue = await getIssue(key);
    await requestApproval(
      issue.primary_artifact_id,
      { summary: longText(`The ${subject.toLowerCase()} draft`) },
      asSession()
    );
    approvals.set(key, "Awaiting approval");
  }
  // GATE's first of two steps is its spec, so its marks keep the step prefix. One spec waits
  // for approval; the other has no version put to a person.
  const awaiting = await issueAt("GATE", title("Gated replay"), "todo", 1, "# Gated\n\nDraft.\n");
  await requestApproval(
    (await getIssue(awaiting)).primary_artifact_id,
    { summary: longText("The gated replay draft") },
    asSession()
  );
  approvals.set(awaiting, "Spec · Awaiting approval");
  await createAsk(
    awaiting,
    { question: longText("May the replay start before the window is approved"), urgency: "high" },
    asSession()
  );
  const unrequested = await issueAt(
    "GATE",
    title("Gated audit"),
    "backlog",
    2,
    "# Audit\n\nDraft.\n"
  );
  await createAsk(
    unrequested,
    { question: longText("Should the audit wait for the spec"), urgency: "med" },
    asSession()
  );
  approvals.set(unrequested, "Spec · Not requested");
  for (const [subject, status, priority] of [
    ["Audit clock", "in_progress", 1],
    ["Mirror lag", "backlog", 3],
    ["Ledger gap", "todo", undefined],
  ] as const) {
    const key = await issueAt("CORE", title(subject), status, priority);
    approvals.set(key, "Not requested");
    await seedCommentThread(
      key,
      `Please look at the ${subject.toLowerCase()} before the freeze.`,
      longText(`Done, the ${subject.toLowerCase()} is green`)
    );
  }
  for (const subject of ["rollout status", "replay status"]) {
    await seedAgentThread({ body: `What is the ${subject}?`, replies: [longText("Green")] });
  }
  // A decision block reaches the Inbox once the server has indexed the spec that holds it. The
  // list the poll read last is the one the rows are read against: nothing is written after it.
  let inbox: readonly InboxRow[] = [];
  await expect
    .poll(async () => {
      inbox = await getInbox();
      return inbox.filter((ask) => ask.block_id).length;
    })
    .toBe(decisions.length);
  const wants = await compactWants(inbox, approvals);
  expect(wants.size, "the seed lists 20 items").toBe(20);
  return wants;
}

/**
 * The 18 items of the compact pictures (the panels design, 18.4): 6 questions, 3 approval
 * requests, 3 decisions, 4 replies and 2 Agent messages, for the count of rows a list shows whole.
 */
async function seedPictureRows(): Promise<number> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  for (const [index, urgency] of ["blocking", "high", "med", "low", "med", "high"].entries()) {
    const key = await issueAt("CORE", `Question ${index + 1}`, "todo", index % 4);
    await createAsk(
      key,
      { question: longText(`Question ${index + 1}`), urgency: urgency as never },
      asSession()
    );
  }
  for (const index of [1, 2, 3]) {
    const key = await issueAt("CORE", `Request ${index}`, "todo", undefined, "# Draft\n\nDraft.\n");
    await requestApproval(
      (await getIssue(key)).primary_artifact_id,
      { summary: longText(`Request ${index}`) },
      asSession()
    );
  }
  for (const index of [1, 2, 3]) {
    await issueAt(
      "CORE",
      `Decision ${index}`,
      "todo",
      2,
      decisionSpec(`pick-${index}`, "med", longText(`Pick ${index}`))
    );
  }
  for (const index of [1, 2, 3, 4]) {
    const key = await issueAt("CORE", `Reply ${index}`, "in_progress", 1);
    await seedCommentThread(key, `Reply root ${index}.`, longText(`Reply ${index}`));
  }
  for (const index of [1, 2]) {
    await seedAgentThread({
      body: `Agent question ${index}?`,
      replies: [longText(`Agent ${index}`)],
    });
  }
  await expect.poll(async () => (await getInbox()).filter((ask) => ask.block_id).length).toBe(3);
  return 18;
}

/** One part of a compact row as drawn: which part, its words or its image's name, its box,
 *  whether its own box cuts it, the room its words have and their whole width, whether a box
 *  shortens them and with an ellipsis, and the opacity it is drawn at. */
interface DrawnPart {
  readonly bottom: number;
  readonly cut: boolean;
  /** Whether the box that cuts its words ends them in an ellipsis. */
  readonly ellipsis: boolean;
  readonly label: string;
  readonly left: number;
  readonly opacity: number;
  readonly part: string;
  readonly right: number;
  /** The width the box that holds its words gives them (its `clientWidth`). */
  readonly room: number;
  /** Whether the words exceed the measured room (`wordsWidth` more than `room`). */
  readonly shortened: boolean;
  readonly top: number;
  readonly words: string;
  /** The whole width of its words in that box (its `scrollWidth`). */
  readonly wordsWidth: number;
}

/** One compact row as drawn. */
interface DrawnRow {
  readonly bottom: number;
  readonly buttons: readonly string[];
  readonly checkboxes: readonly string[];
  /** Painted boxes that hold words: a chip, a pill or a badge. */
  readonly chips: readonly string[];
  /** The room to the row drawn right above it, or null where none is. */
  readonly gap: number | null;
  readonly id: string;
  readonly left: number;
  readonly parts: readonly DrawnPart[];
  readonly right: number;
  /** The list row's parts that shorten (`ShortensAway`): their room and whether they are shown. */
  readonly shortens: readonly { line: string; room: number; shown: boolean }[];
  /** Whether the row's text ends in an ellipsis on one line. */
  readonly textCut: boolean;
  readonly top: number;
}

/** Every row of the list as drawn at one instant, and how many of them the list shows whole
 *  against how many its visible height holds at 56 px. `compactRows` reads it settled. */
function compactRowsNow(page: Page): Promise<{ holds: number; rows: DrawnRow[]; whole: number }> {
  return page.evaluate((height) => {
    const fold = (words: string) => words.replace(/\s+/g, " ").trim();
    // The words a part draws: an icon's `<title>` names the image to assistive technology and
    // as its tooltip, and draws no word beside it (`StatusGlyph`'s sets).
    const drawnWords = (element: Element) => {
      const copy = element.cloneNode(true) as Element;
      for (const title of copy.querySelectorAll("svg title")) title.remove();
      return fold(copy.textContent ?? "");
    };
    const painted = (color: string) => color !== "transparent" && !/,\s*0\)$/.test(color);
    // Whether a box is cut to nothing by its own or an ancestor's computed `clip` or `clip-path`,
    // as Tailwind's `sr-only` cuts what assistive technology alone reads (`screenNumbers` in
    // `inbox-phone.e2e.ts` reads it the same way), such as a phone row's Unread image: it stays
    // in the accessibility tree but paints no part of the row.
    const clippedAway = (element: Element): boolean => {
      for (let at: Element | null = element; at !== null; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (style.clip === "rect(0px, 0px, 0px, 0px)" || style.clipPath === "inset(50%)") {
          return true;
        }
      }
      return false;
    };
    const list = document.querySelector('[data-testid="inbox-list"]');
    if (list === null) throw new Error("the Inbox's list is not drawn");
    const markers: [string, string][] = [
      ["checkbox", 'input[type="checkbox"]'],
      ["avatar", "[data-inbox-avatar]"],
      ["unread", '[aria-label="Unread"]'],
      ["author", "[data-inbox-author]"],
      ["status", "[data-inbox-status]"],
      ["key", "[data-inbox-key]"],
      ["title", "[data-inbox-row-title]"],
      ["priority", "[data-inbox-priority]"],
      ["urgency", "[data-inbox-urgency]"],
      ["priority column", "[data-inbox-priority-column]"],
      ["urgency column", "[data-inbox-urgency-column]"],
      ["approval", "[data-inbox-approval]"],
      ["text", "[data-inbox-row-text]"],
      ["age", "time"],
    ];
    const rows = [...list.querySelectorAll<HTMLElement>("[data-inbox-row]")].map((row) => {
      const box = row.getBoundingClientRect();
      const above = row.previousElementSibling;
      const parts: DrawnPart[] = [];
      for (const [part, selector] of markers) {
        for (const element of row.querySelectorAll<HTMLElement>(selector)) {
          const drawn = element.getBoundingClientRect();
          if (drawn.width === 0 && drawn.height === 0) continue;
          if (clippedAway(element)) continue;
          // ShortensAway leaves a part out by wrapping it below its clipped first line when
          // less than 40 px remains. Its DOM box still exists there, but none of it is drawn:
          // do not mistake that hidden title for another part of line two.
          const clip = element.closest("[data-inbox-shortens]")?.getBoundingClientRect();
          if (
            clip !== undefined &&
            (drawn.top >= clip.bottom - 0.5 || drawn.bottom <= clip.top + 0.5)
          ) {
            continue;
          }
          let opacity = 1;
          for (let at: Element | null = element; at !== null && at !== row; at = at.parentElement) {
            opacity *= Number(getComputedStyle(at).opacity);
          }
          const image = element.matches('[role="img"]')
            ? element
            : element.querySelector('[role="img"]');
          // The box that holds the part's words and may cut them: of the part and the boxes inside
          // it that clip what overflows them, the one whose words run furthest past its width - a
          // link that is a flex container under a finger cuts inside its words' own box
          // (`TruncatedText`) - else the part itself.
          const clippers = [element, ...element.querySelectorAll("*")].filter(
            (each) => each.clientWidth > 0 && getComputedStyle(each).overflowX !== "visible"
          );
          const overflow = (each: Element) => each.scrollWidth - each.clientWidth;
          const holder = clippers.reduce<Element>(
            (most, each) => (overflow(each) > overflow(most) ? each : most),
            clippers[0] ?? element
          );
          const shortened = holder.scrollWidth > holder.clientWidth;
          const holderStyle = getComputedStyle(holder);
          parts.push({
            bottom: drawn.bottom,
            cut: element.scrollWidth > element.clientWidth + 1,
            ellipsis:
              shortened &&
              holderStyle.overflowX !== "visible" &&
              holderStyle.textOverflow === "ellipsis",
            label: image?.getAttribute("aria-label") ?? element.getAttribute("aria-label") ?? "",
            left: drawn.left,
            opacity,
            part,
            right: drawn.right,
            room: holder.clientWidth,
            shortened,
            top: drawn.top,
            words: drawnWords(element),
            wordsWidth: holder.scrollWidth,
          });
        }
      }
      const chips: string[] = [];
      for (const element of row.querySelectorAll("*")) {
        if (element.closest("input, svg, [data-inbox-avatar]") !== null) continue;
        const words = [...element.childNodes].some(
          (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
        );
        if (!words) continue;
        const style = getComputedStyle(element);
        const border = (["Top", "Right", "Bottom", "Left"] as const).some(
          (side) =>
            Number.parseFloat(style[`border${side}Width`]) > 0 &&
            style[`border${side}Style`] !== "none" &&
            painted(style[`border${side}Color`])
        );
        if (painted(style.backgroundColor) || border) chips.push(fold(element.textContent ?? ""));
      }
      const text = row.querySelector<HTMLElement>("[data-inbox-row-text]");
      const textStyle = text === null ? null : getComputedStyle(text);
      return {
        bottom: box.bottom,
        buttons: [...row.querySelectorAll('button, [role="button"]')].map(
          (button) => button.getAttribute("aria-label") ?? fold(button.textContent ?? "")
        ),
        checkboxes: [...row.querySelectorAll('input[type="checkbox"]')].map(
          (check) => check.getAttribute("aria-label") ?? ""
        ),
        chips,
        gap:
          above?.matches("[data-inbox-row]") === true
            ? box.top - above.getBoundingClientRect().bottom
            : null,
        id: row.getAttribute("data-inbox-row") ?? "",
        left: box.left,
        parts,
        right: box.right,
        shortens: [...row.querySelectorAll("[data-inbox-shortens]")].map((shortens) => {
          const room = shortens.getBoundingClientRect();
          const inner = shortens.firstElementChild?.getBoundingClientRect();
          return {
            line: shortens.getAttribute("data-inbox-shortens") ?? "",
            room: room.width,
            shown: inner !== undefined && inner.width > 0 && inner.top < room.bottom - 1,
          };
        }),
        textCut:
          text !== null &&
          textStyle !== null &&
          (textStyle.textOverflow === "ellipsis" ||
            text.querySelector<HTMLElement>("*") === null ||
            [...text.querySelectorAll("*")].some(
              (inside) => getComputedStyle(inside).textOverflow === "ellipsis"
            )) &&
          text.getBoundingClientRect().height <= 20.5,
        top: box.top,
      };
    });
    // The list's visible height: from its first row to the window's foot or the list's own end.
    const first = rows[0];
    const end = Math.min(list.getBoundingClientRect().bottom, window.innerHeight);
    const start = first === undefined ? end : Math.max(first.top, 0);
    const headings = [...list.querySelectorAll("li:not([data-inbox-row])")]
      .map((item) => item.getBoundingClientRect())
      .filter((item) => item.top >= start && item.bottom <= end)
      .reduce((sum, item) => sum + item.height, 0);
    return {
      holds: Math.floor((end - start - headings) / height),
      rows,
      whole: rows.filter((row) => row.top >= start - 0.5 && row.bottom <= end + 0.5).length,
    };
  }, ROW_HEIGHT);
}

/** The list's rows as drawn (`compactRowsNow`), once two reads agree: a list still placing its
 *  rows, or fading a row's checkbox, answers differently from one read to the next. */
function compactRows(page: Page): Promise<{ holds: number; rows: DrawnRow[]; whole: number }> {
  return settledValue("the list's rows as drawn", () => compactRowsNow(page));
}

/** The parts of `row` on its line one and on its line two, each in reading order, left out the
 *  parts `leave` names. */
function rowLines(
  row: DrawnRow,
  leave: readonly string[] = []
): { one: DrawnPart[]; two: DrawnPart[] } {
  const parts = row.parts
    .filter((part) => !leave.includes(part.part) && !part.part.endsWith(" column"))
    .sort((one, other) => one.left - other.left);
  const middle = row.top + ROW_HEIGHT / 2;
  return {
    one: parts.filter((part) => (part.top + part.bottom) / 2 < middle),
    two: parts.filter((part) => (part.top + part.bottom) / 2 >= middle),
  };
}

/** The first part of `parts` that stands out of `order`, named for a failure, or undefined. */
function outOfOrder(parts: readonly DrawnPart[], order: readonly string[]): string | undefined {
  const known = parts.filter((part) => order.includes(part.part));
  for (let index = 1; index < known.length; index += 1) {
    const [before, after] = [known[index - 1], known[index]];
    if (before === undefined || after === undefined) continue;
    if (order.indexOf(after.part) < order.indexOf(before.part)) {
      return `the ${before.part} "${before.words || before.label}" stands before the ${after.part} "${after.words || after.label}"`;
    }
  }
  const strays = parts.filter((part) => !order.includes(part.part));
  return strays.length === 0
    ? undefined
    : `it holds ${strays.map((part) => `a ${part.part}`).join(", ")} the line has none of`;
}

/** The words of `part` on `row`, joined, or "" where it draws none. */
function partWords(row: DrawnRow, part: string): string {
  return row.parts
    .filter((each) => each.part === part)
    .map((each) => each.words)
    .join(" ");
}

/** What `row` breaks of the rules both compact rows keep alike (spec R9, R15): its height,
 *  its gap, every part inside its box, an issue's key whole, a project document's name in its
 *  place in a box of no less than 64 px that ends its words in an ellipsis where they are wider
 *  than its room and draws them whole where they fit, its status mark, priority and urgency, its
 *  approval mark, its text on one cut line, its age, and no Dismiss or Copy reference. The
 *  approval mark's rules are returned apart (`approval`): they pass only once #6927 sends the
 *  gate. */
function sharedBreaks(row: DrawnRow, want: CompactWant): { approval: string[]; rest: string[] } {
  const rest: string[] = [];
  const approval: string[] = [];
  const height = row.bottom - row.top;
  if (Math.abs(height - ROW_HEIGHT) > 0.5) rest.push(`the row is ${height} px tall, not 56`);
  if (row.gap !== null && Math.abs(row.gap) > 0.5) {
    rest.push(`the row stands ${row.gap} px below the row above it, not 0`);
  }
  const key = row.parts.find((part) => part.part === "key");
  if ((key?.words ?? undefined) !== want.key) {
    rest.push(`the key reads "${key?.words ?? ""}", not "${want.key ?? ""}"`);
  }
  if (onDocument(want)) {
    if (key !== undefined && key.right - key.left < DOCUMENT_NAME_AT_LEAST - 0.5) {
      rest.push(
        `the document's name is ${key.right - key.left} px wide, under ${DOCUMENT_NAME_AT_LEAST}`
      );
    }
    if (key?.shortened === true && !key.ellipsis) {
      rest.push(
        `the document's name, ${key.wordsWidth} px of words in ${key.room} px, has no ellipsis`
      );
    }
  } else if (key?.cut === true || key?.shortened === true) {
    rest.push(`the key "${key.words}" is cut`);
  }
  // Every part stands inside the row's box: a part that does not fit shortens or is left out, and
  // never pushes the next one out of the row (R15; `web/src/AGENTS.md`'s layout, point 2).
  for (const part of row.parts) {
    if (part.right > row.right + 0.5) {
      rest.push(`the ${part.part} reaches ${part.right - row.right} px past the row's right edge`);
    }
    if (part.left < row.left - 0.5) {
      rest.push(`the ${part.part} starts ${row.left - part.left} px before the row's left edge`);
    }
  }
  const status = row.parts.find((part) => part.part === "status");
  if ((status?.label || undefined) !== want.status) {
    rest.push(`the status mark is named "${status?.label ?? ""}", not "${want.status ?? ""}"`);
  }
  if (status !== undefined && status.words !== "") {
    rest.push(`the status mark draws the word "${status.words}" beside it`);
  }
  if ((partWords(row, "priority") || undefined) !== want.priority) {
    rest.push(`the priority reads "${partWords(row, "priority")}", not "${want.priority ?? ""}"`);
  }
  if ((partWords(row, "urgency") || undefined) !== want.urgency) {
    rest.push(`the urgency reads "${partWords(row, "urgency")}", not "${want.urgency ?? ""}"`);
  }
  for (const part of row.parts) {
    if (["status", "priority", "urgency", "approval", "age"].includes(part.part) && part.cut) {
      rest.push(`the ${part.part} "${part.words}" is cut`);
    }
  }
  // The item's own words, after the writer's name on a list row's thread ("writer: first line").
  // The compact list row leaves the text out where less than 40 px is left for it (18.3).
  const textLeftOut = row.shortens.some(
    (part) => part.line === "two" && part.room < SHORTEST_ROOM && !part.shown
  );
  if (!textLeftOut && !partWords(row, "text").includes(want.text.slice(0, 24))) {
    rest.push(`the text reads "${partWords(row, "text").slice(0, 40)}", not the item's own`);
  }
  if (!textLeftOut && !row.textCut) rest.push("the text is not one line that ends in an ellipsis");
  if (partWords(row, "age") === "") rest.push("the row draws no age");
  for (const name of row.buttons) {
    if (/^(Dismiss|Copy reference|Move to Inbox)/.test(name)) {
      rest.push(`the row holds the control "${name}"`);
    }
  }
  const mark = partWords(row, "approval");
  if (want.approval === null) {
    if (mark !== "") approval.push(`the row draws the approval mark "${mark}" for no gate`);
  } else if (!APPROVAL_STEP_WORDS.test(mark) || mark !== want.approval) {
    approval.push(`the approval mark reads "${mark}", not "${want.approval}"`);
  } else {
    const line = rowLines(row, ["checkbox", "avatar"]).two;
    if (line[0]?.part !== "approval") {
      approval.push(`the approval mark stands after the ${line[0]?.part ?? "nothing"} on line two`);
    }
  }
  return { approval, rest };
}

/** The approval mark's words, the step's word first where the project gates more than one step. */
const APPROVAL_STEP_WORDS = new RegExp(
  `^((Spec|Decisions|Verification) · )?(${APPROVAL_WORDS.source.slice(1, -1)})$`
);

/** What a phone row breaks of R9 beyond the shared rules: line one's order, who wrote and a
 *  project document's name the only parts of it that shorten, line two's order, its checkbox
 *  `main`'s, and no button, chip, pill or badge. */
function phoneBreaks(row: DrawnRow, want: CompactWant): string[] {
  const found: string[] = [];
  const { one, two } = rowLines(row);
  const first = outOfOrder(one, ["checkbox", "author", "status", "key", "priority", "urgency"]);
  if (first !== undefined) found.push(`on line one ${first}`);
  const second = outOfOrder(two, ["approval", "text", "age"]);
  if (second !== undefined) found.push(`on line two ${second}`);
  if (partWords(row, "author") !== want.author) {
    found.push(`who wrote reads "${partWords(row, "author")}", not "${want.author}"`);
  }
  for (const part of one) {
    const shortens = part.part === "author" || (part.part === "key" && onDocument(want));
    if (!shortens && part.cut) found.push(`the ${part.part} on line one is cut`);
  }
  const last = one.at(-1);
  if (last !== undefined && last.right > row.right + 0.5) {
    found.push(`line one's ${last.part} draws past the row's right edge`);
  }
  if (row.checkboxes.length !== 1 || !(row.checkboxes[0] ?? "").startsWith("Select ")) {
    found.push(`the row holds ${row.checkboxes.length} checkboxes, not main's one "Select …" box`);
  }
  if (row.buttons.length > 0) found.push(`the row holds a button: "${row.buttons[0]}"`);
  if (row.chips.length > 0) found.push(`the row holds a chip, pill or badge: "${row.chips[0]}"`);
  return found;
}

/** Records each width's count of rows the list shows whole beside its picture's. */
function recordFit(
  numbers: Record<string, number>,
  size: string,
  fit: { holds: number; whole: number }
): void {
  numbers[`${size} rows shown whole`] = fit.whole;
  numbers[`${size} rows its height holds at 56 px`] = fit.holds;
  numbers[`${size} rows the picture counts`] = PICTURE_FIT[size] ?? Number.NaN;
}

// R9 (c-phone-row): below the split width, at 390x844, at 768x1024 and at the split width less
// 2 px, each row is one compact row of 56 px with no gap: line one holds the checkbox `main`
// draws, who wrote - the one part that shortens - the status mark with no word, the key whole,
// the priority and the urgency word for every urgency; line two the approval mark where the item
// has one, one line of its text ending in an ellipsis, and its age; and the row holds no button
// and no chip, pill or badge. The approval mark's rules are their own soft checks: they pass
// only at a head that holds cybermonklabs/legion#6927, which sends the gate.
// SLOW(>=2s): twenty items seeded, then the list read at three widths.
test("a phone row holds its checkbox, who wrote, the status, the key, the priority and the urgency, then the approval mark, one line of text and the age, and nothing else @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const wants = await seedCompactRows();
  const alice = await asUser(browser, "alice");
  const numbers: Record<string, number> = {};
  try {
    const page = await alice.newPage();
    for (const size of PHONE_SIZES) {
      const at = `at ${size.width}x${size.height}`;
      await page.setViewportSize(size);
      // Grouped by nothing, so every row wears its own priority.
      await page.goto("/?group=none");
      await expect(page.locator("[data-inbox-row]")).toHaveCount(wants.size);
      await expect(page.locator("[data-inbox-phone-bar]")).toBeVisible();
      if (size.width === 390) {
        for (const [id, want] of wants) {
          if (want.kind !== "reply" && want.kind !== "agent") continue;
          await expect(
            inboxList(page)
              .locator(`[data-inbox-row="${id}"]`)
              .getByRole("img", { name: "Unread", exact: true }),
            `${at} the ${want.kind} row exposes its unread state`
          ).toHaveCount(1);
        }
      }
      const drawn = await compactRows(page);
      // Keep the typography beside the width reading: 18.2 gives the urgency 12 px and weight
      // 600; plan v65 widens its fixed column from 56 to 64 px, without changing its font.
      const urgencyType = await page
        .locator('[data-inbox-urgency="blocking"]')
        .first()
        .evaluate((word) => {
          const style = getComputedStyle(word);
          const range = document.createRange();
          range.selectNodeContents(word);
          return {
            boxWidth: word.getBoundingClientRect().width,
            columnWidth: word.parentElement?.getBoundingClientRect().width,
            fontFamily: style.fontFamily,
            fontSize: style.fontSize,
            fontWeight: style.fontWeight,
            letterSpacing: style.letterSpacing,
            lineHeight: style.lineHeight,
            padding: style.padding,
            textWidth: range.getBoundingClientRect().width,
          };
        });
      console.log(`compact Blocking typography ${at}: ${JSON.stringify(urgencyType)}`);
      await testInfo.attach(`urgency-type-${size.width}`, {
        body: JSON.stringify(urgencyType),
        contentType: "application/json",
      });
      recordFit(numbers, `${size.width}x${size.height}`, drawn);
      expect.soft(drawn.whole, `${at} the rows the list shows whole`).toBe(drawn.holds);
      for (const row of drawn.rows) {
        const want = wants.get(row.id);
        if (want === undefined) continue;
        const named = `${at} the ${want.kind} row`;
        const { approval, rest } = sharedBreaks(row, want);
        expect.soft([...rest, ...phoneBreaks(row, want)], named).toEqual([]);
        expect
          .soft(approval, `${named}: its approval mark (passes once #6927 sends the gate)`)
          .toEqual([]);
        if (onDocument(want)) {
          const name = recordDocumentName(numbers, at, row);
          expect
            .soft(
              name?.shortened,
              `${named}: the first seed's document name fits and is drawn whole, with no ellipsis`
            )
            .toBe(false);
        }
      }
    }
  } finally {
    await recordNumbers(testInfo, numbers);
    await alice.close();
  }
});

/** The project document's name on `row` as `at` draws it, recorded beside the run's numbers
 *  (c-phone-row, c-list-row): its box's width, the room its words have and their whole width
 *  (`clientWidth` and `scrollWidth`), and whether an ellipsis ends them. */
function recordDocumentName(
  numbers: Record<string, number>,
  at: string,
  row: DrawnRow
): DrawnPart | undefined {
  const name = row.parts.find((part) => part.part === "key");
  if (name === undefined) return undefined;
  numbers[`${at} document name box`] = name.right - name.left;
  numbers[`${at} document name room (clientWidth)`] = name.room;
  numbers[`${at} document name words (scrollWidth)`] = name.wordsWidth;
  numbers[`${at} document name ellipsis drawn`] = name.ellipsis ? 1 : 0;
  return name;
}

/** How a head of the open item draws a name (`headNameReading`). */
interface HeadName {
  /** Whether a box from the innermost element holding the whole name up to the head cuts it. */
  readonly cut: boolean;
  /** Whether the head is the reading view's strip. */
  readonly strip: boolean;
  /** Whether a title on that element, around it or inside it gives the whole name back. */
  readonly titled: boolean;
}

/** How `head` draws `name`, read in the page. */
function headNameReading(link: Element, name: string): HeadName & { readonly unmarked: boolean } {
  const holds = (element: Element) =>
    element.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true }) &&
    (element.textContent ?? "").replace(/\s+/g, " ").includes(name);
  const head = link.closest("[data-inbox-reading-title], [data-ask-card-head]");
  let holder: Element = link;
  let inner = [...holder.children].find(holds);
  while (inner !== undefined) {
    holder = inner;
    inner = [...holder.children].find(holds);
  }
  let cut = false;
  let unmarked = false;
  for (let at: Element | null = holder; at !== null; at = at.parentElement) {
    const style = getComputedStyle(at);
    const overflow = at.clientWidth > 0 && at.scrollWidth > at.clientWidth + 1;
    const clipped = overflow && style.overflowX !== "visible";
    // text-overflow on a flex container does not draw an ellipsis for its own text.
    unmarked ||=
      overflow &&
      (!clipped ||
        style.textOverflow !== "ellipsis" ||
        style.display === "flex" ||
        style.display === "inline-flex");
    const verticalCut =
      at.clientHeight > 0 && at.scrollHeight > at.clientHeight + 1 && style.overflowY !== "visible";
    cut ||= clipped || verticalCut;
    unmarked ||= verticalCut;
    if (at === head) break;
  }
  const titles = [holder.closest("[title]"), ...holder.querySelectorAll("[title]")];
  return {
    cut,
    strip: head?.matches("[data-inbox-reading-title]") === true,
    titled: titles.some((each) => (each?.getAttribute("title") ?? "").includes(name)),
    unmarked,
  };
}

/** The long name belongs to the visible document link, never an action's hidden label.
 *  The card draws it whole at 1440x900; narrower boxes may cut it only with an ellipsis. */
async function expectWholeName(page: Page, id: string, named: string): Promise<void> {
  const row = inboxList(page).locator(`[data-inbox-row="${id}"]`);
  expect
    .soft(await row.ariaSnapshot(), `${named}: the row's accessible name holds the whole name`)
    .toContain(LONG_DOCUMENT_NAME);
  const ask = (await getInbox()).find((each) => each.id === id);
  expect(ask?.issue_key, `${named}: no issue owns the document ask`).toBeNull();
  const document = ask?.document;
  if (document === undefined) throw new Error(`${named}: the ask has no project document`);
  expect(document.name, `${named}: the document has the long name`).toBe(LONG_DOCUMENT_NAME);
  await selectRow(page, id);
  const owner = "a[data-dispatch-ref]:not([data-ask-head-controls] *)";
  const heads = page.locator(
    `[data-inbox-reading-title], [data-ask-card="${id}"] [data-ask-card-head]`
  );
  const links = heads.locator(owner).filter({ visible: true });
  await expect(links.first(), `${named}: the head's visible document link`).toBeVisible();
  const viewport = page.viewportSize();
  const wholeCard = viewport?.width === 1440 && viewport.height === 900;
  if (wholeCard) {
    await expect(
      page.locator(`[data-ask-card="${id}"] [data-ask-card-head]`).locator(owner).filter({
        visible: true,
      }),
      `${named}: the card head itself links the document`
    ).toHaveCount(1);
  }
  const count = await settledValue(`${named}: the visible document links`, () => links.count());
  for (let index = 0; index < count; index += 1) {
    const link = links.nth(index);
    await expect(link, `${named}: the link's visible text holds the whole name`).toContainText(
      LONG_DOCUMENT_NAME,
      { useInnerText: true }
    );
    await expect(
      link,
      `${named}: the link's accessible name holds the whole name`
    ).toHaveAccessibleName(new RegExp(LONG_DOCUMENT_NAME));
    await expect(link, `${named}: the link's document reference`).toHaveAttribute(
      "data-dispatch-ref",
      `dispatch://${document.project}/artifact/${document.slug}`
    );
    await expect(link, `${named}: the link opens this ask in its document`).toHaveAttribute(
      "href",
      `/projects/${document.project}/documents/${document.slug}?ask=${id}`
    );
    const { cut, strip, titled, unmarked } = await settledValue(`${named}: the link's name`, () =>
      link.evaluate(headNameReading, LONG_DOCUMENT_NAME)
    );
    expect.soft(unmarked, `${named}: an overflowing name must end in an ellipsis`).toBe(false);
    if (!strip && wholeCard) {
      expect
        .soft(cut, `${named}: the card head draws the whole name without an ellipsis`)
        .toBe(false);
    }
    if (strip && cut) {
      expect.soft(titled, `${named}: the strip's cut name has its whole title`).toBe(true);
    }
  }
}

// R9 (c-phone-row), its second seed: the same twenty items, the project document named by 70
// characters. At 390x844, 768x1024 and the split width less 2 px the document's row keeps the
// phone row's rules: its name stands in a box of no less than 64 px, ends in an ellipsis where its
// words are wider than its room and is drawn whole where they fit, every other part stays whole
// and inside the row, and the whole name stays in the row's accessible name and in the open item's
// head. The run records, at each width, the name's box, its room and its words' width, and whether
// the ellipsis is drawn; a run in which the name fits at every width tests no clipping, and fails.
// The row carries no gate, so its approval rule passes before #6927.
// SLOW(>=2s): twenty items seeded, then the document's row read and opened at three widths.
test("a phone row shortens a long project document's name to no less than 64 px, every part inside the row, its whole name in the row's accessible name and the open head @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const wants = await seedCompactRows(LONG_DOCUMENT_NAME);
  const [id, want] = documentRow(wants);
  const alice = await asUser(browser, "alice");
  const numbers: Record<string, number> = {};
  const clipped: string[] = [];
  try {
    const page = await alice.newPage();
    for (const size of PHONE_SIZES) {
      const at = `at ${size.width}x${size.height}`;
      await page.setViewportSize(size);
      await page.goto("/?group=none");
      await expect(page.locator("[data-inbox-row]")).toHaveCount(wants.size);
      const row = (await compactRows(page)).rows.find((each) => each.id === id);
      if (row === undefined) throw new Error(`${at} the document's row is not drawn`);
      const named = `${at} the long-named ${want.kind} row`;
      const { approval, rest } = sharedBreaks(row, want);
      expect.soft([...rest, ...approval, ...phoneBreaks(row, want)], named).toEqual([]);
      if (recordDocumentName(numbers, at, row)?.ellipsis === true) clipped.push(at);
      await expectWholeName(page, id, named);
    }
    expect(
      clipped,
      "the long name ends in an ellipsis at one width or more, or the run tests no clipping"
    ).not.toEqual([]);
  } finally {
    await recordNumbers(testInfo, numbers);
    await alice.close();
  }
});

// R9 (c-phone-row): on the 18 items of the compact pictures the phone list shows whole as many
// rows as each picture counts: 14 at 390x844 (`compact-390-png` v2) and 17 at 768x1024
// (`compact-768-png` v2).
// SLOW(>=2s): eighteen items seeded, then the list read at two widths.
test("the phone row's list shows whole the rows the pictures count on their 18 items @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const count = await seedPictureRows();
  const alice = await asUser(browser, "alice");
  const numbers: Record<string, number> = {};
  try {
    const page = await alice.newPage();
    for (const size of [
      { height: 844, width: 390 },
      { height: 1024, width: 768 },
    ]) {
      const named = `${size.width}x${size.height}`;
      await page.setViewportSize(size);
      await page.goto("/?group=none");
      await expect(page.locator("[data-inbox-row]")).toHaveCount(count);
      const drawn = await compactRows(page);
      recordFit(numbers, named, drawn);
      expect
        .soft(drawn.whole, `at ${named} the rows shown whole, against the picture's`)
        .toBe(PICTURE_FIT[named]);
    }
  } finally {
    await recordNumbers(testInfo, numbers);
    await alice.close();
  }
});

/** What a list row breaks of R15 beyond the shared rules, under `pointer`: the lead - the
 *  checkbox before the avatar under a coarse pointer - the avatar and its kind's badge, line
 *  one's order with the priority and urgency at its end, line two's order, and its parts left
 *  whole at any width but the title and the text, which are left out under 40 px. */
function listBreaks(row: DrawnRow, pointer: "coarse" | "fine"): string[] {
  const found: string[] = [];
  const avatar = row.parts.find((part) => part.part === "avatar");
  if (avatar === undefined) {
    found.push("the row draws no avatar");
  } else if (avatar.label === "") {
    found.push("the avatar carries no badge of the row's kind");
  }
  const check = row.parts.find((part) => part.part === "checkbox");
  if (pointer === "coarse") {
    if (check === undefined || check.opacity < 1) found.push("the checkbox is not shown");
    else if (avatar !== undefined && check.right > avatar.left + 0.5) {
      found.push("the checkbox does not stand before the avatar");
    }
  }
  // The lead stands apart from the two lines: under a fine pointer the checkbox stands over the
  // avatar, so the two are read above, not in the lines' order.
  const { one, two } = rowLines(row, ["checkbox", "avatar"]);
  const first = outOfOrder(one, ["unread", "status", "key", "title", "priority", "urgency"]);
  if (first !== undefined) found.push(`on line one ${first}`);
  const second = outOfOrder(two, ["approval", "text", "age"]);
  if (second !== undefined) found.push(`on line two ${second}`);
  for (const shortens of row.shortens) {
    if (shortens.room < SHORTEST_ROOM && shortens.shown) {
      found.push(`line ${shortens.line}'s part shows in ${Math.round(shortens.room)} px`);
    }
    if (shortens.room >= SHORTEST_ROOM + 1 && !shortens.shown) {
      found.push(`line ${shortens.line}'s part is left out with ${Math.round(shortens.room)} px`);
    }
  }
  if (row.chips.length > 0) found.push(`the row holds a chip, pill or badge: "${row.chips[0]}"`);
  return found;
}

/** The x of each row's priority and urgency columns, which must be one x down the list. */
function columnsAtOneX(rows: readonly DrawnRow[]): string[] {
  const found: string[] = [];
  for (const column of ["priority column", "urgency column"]) {
    const xs = new Set(
      rows.flatMap((row) =>
        row.parts.filter((part) => part.part === column).map((part) => Math.round(part.left))
      )
    );
    if (xs.size > 1) found.push(`the ${column} stands at ${[...xs].join(", ")} px`);
  }
  return found;
}

// R15 (c-list-row): from the split width, at 1440x900 and 1146x768 under a fine and a coarse
// pointer, and at 1440x900 with the divider at R7's narrowest list of 320 px, each row is one
// compact row of 56 px with no gap: the writer's avatar with the row's kind as its badge; the
// checkbox in the avatar's place on hover, on focus and while any row is marked under a fine
// pointer, and before the avatar on every row under a coarse one; line one holds the unread
// mark, the status mark, the key and the title, then the priority and the urgency at one x;
// line two the approval mark, the text and the age; only the title and the text shorten, left
// out under 40 px. No row holds Copy reference or Dismiss: the open item's head holds them, and
// `e` and the selection bar take a thread row out. The approval mark's rules, and the view of
// handled items' Move to Inbox, require the approval-mark and handled-items changes.
// SLOW(>=2s): twenty items seeded, then the list read at five places under two pointers.
test("a list row holds the avatar, the checkbox by pointer, the status, the key, the title, the priority and the urgency, then the approval mark, the text and the age, and no Dismiss or Copy reference", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  const wants = await seedCompactRows();
  const numbers: Record<string, number> = {};
  const readList = async (page: Page, at: string, pointer: "coarse" | "fine") => {
    const drawn = await compactRows(page);
    for (const row of drawn.rows) {
      const want = wants.get(row.id);
      if (want === undefined) continue;
      const named = `${at} under a ${pointer} pointer, the ${want.kind} row`;
      const { approval, rest } = sharedBreaks(row, want);
      expect.soft([...rest, ...listBreaks(row, pointer)], named).toEqual([]);
      expect
        .soft(approval, `${named}: its approval mark (passes once #6927 sends the gate)`)
        .toEqual([]);
      if (onDocument(want)) {
        const name = recordDocumentName(numbers, `${at} under a ${pointer} pointer`, row);
        expect
          .soft(
            name?.shortened,
            `${named}: the first seed's document name fits and is drawn whole, with no ellipsis`
          )
          .toBe(false);
      }
    }
    expect.soft(columnsAtOneX(drawn.rows), `${at} under a ${pointer} pointer`).toEqual([]);
    return drawn;
  };
  // The coarse pointer is read first: the fine pass ends with the dismissals, which take two of
  // the seed's threads out of the list.
  for (const pointer of ["coarse", "fine"] as const) {
    const alice = await asUser(browser, "alice", pointer === "coarse" ? { hasTouch: true } : {});
    try {
      const page = await alice.newPage();
      for (const size of [
        { height: 900, width: 1440 },
        { height: 768, width: 1146 },
      ]) {
        const at = `at ${size.width}x${size.height}`;
        await page.setViewportSize(size);
        await page.goto("/?group=none");
        await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(wants.size);
        await page.mouse.move(0, 0);
        await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
        const drawn = await readList(page, at, pointer);
        const named = `${size.width}x${size.height}`;
        if (pointer === "fine") recordFit(numbers, named, drawn);
        expect
          .soft(drawn.whole, `${at} under a ${pointer} pointer, the rows shown whole`)
          .toBe(drawn.holds);
        if (pointer === "fine") await checkboxByHand(page, at);
      }
      if (pointer === "fine") {
        // R7's narrowest list: the divider dragged to the window's left edge.
        await page.setViewportSize({ height: 900, width: 1440 });
        await page.goto("/?group=none");
        await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(wants.size);
        await dragDividerTo(page, 0);
        await page.mouse.move(0, 0);
        const { list } = await columnWidths(page, "the columns with the divider at the left edge");
        numbers["narrowest list"] = list;
        await readList(page, `at a ${list} px list`, pointer);
        await page.getByTestId("inbox-pane-divider").dblclick();
        await headsAndDismissals(page, wants);
      }
    } finally {
      await alice.close();
    }
  }
  await recordNumbers(testInfo, numbers);
});

/** The page's address as the Inbox reads it: its path, and the row its `?item=` names. */
function inboxAddress(page: Page): { item: string | null; path: string } {
  const url = new URL(page.url());
  return { item: url.searchParams.get("item"), path: url.pathname };
}

/** A link in one of the two lines of a list row, and the row a tap on it opens. */
interface RowLink {
  /** Another row, picked first with the pointer (`selectRow`), so the tap is read on a row the
   *  reading pane is not showing yet. */
  readonly from: string;
  /** The row the link stands in. */
  readonly id: string;
  readonly link: Locator;
  readonly what: string;
}

/**
 * A finger's tap on `link` opens its own row (spec R15), as a press anywhere else in that row
 * does: the row is the one the reading pane shows, and the address is still the Inbox's, naming
 * that row, rather than the page the link names. `at` names the place, for the failure.
 */
async function tapOpensItsRow(
  page: Page,
  { from, id, link, what }: RowLink,
  at: string
): Promise<void> {
  await selectRow(page, from);
  await expect(link, `${at}, ${what} is drawn`).toBeVisible();
  await link.tap();
  await expect
    .poll(() => inboxAddress(page), {
      message: `${at}, a finger's tap on ${what} opens its own row on the Inbox's address`,
    })
    .toEqual({ item: id, path: "/" });
  await expect(
    inboxRow(page, id),
    `${at}, the row of ${what} is the one the reading pane shows`
  ).toHaveAttribute("data-inbox-selected", "true");
}

// R15 (c-list-row), its links: from the split width a list row is 56 px tall, and the links in
// its two lines - a question's key, a thread's subject, a reference in an item's text - keep their
// words' height under a coarse pointer, since the row is their target (styles.css). So a finger's
// plain tap on any of them opens its own row, as the phone row's key opens its row below the split
// width (R9), while the mouse of the same device, one with a touch screen, still follows the link.
// Each kind of link is tapped once at 1440x900 and 1146x768, and the key and the reference again
// at R7's narrowest list of 320 px, which leaves a title under 40 px out; the mouse's click comes
// right after the last tap. The long texts of c-list-row's seed hold no link, so this case seeds a
// question whose text cites another issue; the layout is c-list-row's to read, above.
// SLOW(>=2s): three issues, a question and a thread seeded, then eight taps and one click at
// three places.
test("a finger's tap on a list row's key, a thread's subject or a reference in its text opens that row, and the same device's mouse follows the link", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const cited = await createIssue({ project: "CORE", title: "Mirror cutover" });
  const asked = await createIssue({ project: "CORE", title: "Ledger rollout" });
  const ask = await createAsk(
    asked.key,
    { question: `dispatch://${cited.key} first: may the ledger roll out before it lands?` },
    asSession()
  );
  const replied = await createIssue({ project: "CORE", title: "Audit clock" });
  const reply = replyRowId(
    await seedCommentThread(
      replied.key,
      "Please fix the flaky clock test before the freeze.",
      "Done: the clock test is green."
    )
  );
  // A device with a touch screen and a mouse: Playwright's `tap` is its finger, and its `click`
  // the mouse, a fine pointer.
  const alice = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await alice.newPage();
    const key: RowLink = {
      from: reply,
      id: ask.id,
      link: inboxRow(page, ask.id).locator('[data-inbox-row-line="one"] a[data-inbox-key][href]'),
      what: "the question's key",
    };
    const subject: RowLink = {
      from: ask.id,
      id: reply,
      link: inboxRow(page, reply).locator("[data-inbox-row-title] a[data-inbox-owner][href]"),
      what: "the thread's subject",
    };
    const reference: RowLink = {
      from: reply,
      id: ask.id,
      link: inboxRow(page, ask.id).locator("[data-inbox-row-text] a[data-dispatch-ref][href]"),
      what: "the reference in the question",
    };
    for (const { links, narrowest, size } of [
      { links: [key, subject, reference], narrowest: false, size: { height: 900, width: 1440 } },
      { links: [key, subject, reference], narrowest: false, size: { height: 768, width: 1146 } },
      // R7's narrowest list leaves the thread's title out, under 40 px (c-list-row).
      { links: [key, reference], narrowest: true, size: { height: 900, width: 1440 } },
    ]) {
      await page.setViewportSize(size);
      await page.goto("/?group=none");
      await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(2);
      if (narrowest) await dragDividerTo(page, 0);
      const { list } = await columnWidths(page, "the columns the taps are read in");
      const at = `at ${size.width}x${size.height} with a ${list} px list`;
      // The reference is live: it names the issue it cites, and links to it.
      await expect(reference.link, `${at}, the reference in the question`).toHaveAttribute(
        "data-dispatch-ref",
        `dispatch://${cited.key}`
      );
      for (const link of links) await tapOpensItsRow(page, link, at);
    }
    // The same device's mouse, right after its finger: a fine pointer's click on the key follows
    // the link, to the question in its issue.
    await key.link.click();
    await expect
      .poll(() => inboxAddress(page).path, {
        message: "the mouse's click on the question's key follows it to the question in its issue",
      })
      .toMatch(new RegExp(`^/issues/${asked.key}(/|$)`));
  } finally {
    await alice.close();
  }
});

// R15 (c-list-row), its second seed: the same twenty items, the project document named by 70
// characters. At 1440x900 and 1146x768, and at 1440x900 with the divider at R7's narrowest list
// of 320 px, each under a coarse and a fine pointer, the document's row keeps the list row's
// rules: its name stands in a box of no less than 64 px, ends in an ellipsis where its words are
// wider than its room and is drawn whole where they fit, is never left out as the title and the
// text are under 40 px, every other part stays whole and inside the row, and the whole name stays
// in the row's accessible name and in the open item's head. The run records, at each place, the
// name's box, its room and its words' width, and whether the ellipsis is drawn; a run in which the
// name fits everywhere tests no clipping, and fails. The row carries no gate, so its approval rule
// passes before #6927.
// SLOW(>=2s): twenty items seeded, then the document's row read and opened at three places under
// two pointers.
test("a list row shortens a long project document's name to no less than 64 px, every part inside the row, its whole name in the row's accessible name and the open head", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  const wants = await seedCompactRows(LONG_DOCUMENT_NAME);
  const [id, want] = documentRow(wants);
  const numbers: Record<string, number> = {};
  const clipped: string[] = [];
  try {
    for (const pointer of ["coarse", "fine"] as const) {
      const alice = await asUser(browser, "alice", pointer === "coarse" ? { hasTouch: true } : {});
      try {
        const page = await alice.newPage();
        for (const { narrowest, size } of [
          { narrowest: false, size: { height: 900, width: 1440 } },
          { narrowest: false, size: { height: 768, width: 1146 } },
          { narrowest: true, size: { height: 900, width: 1440 } },
        ]) {
          await page.setViewportSize(size);
          await page.goto("/?group=none");
          await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(wants.size);
          if (narrowest) await dragDividerTo(page, 0);
          await page.mouse.move(0, 0);
          await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
          const { list } = await columnWidths(page, "the columns the long name is read in");
          const place = `at ${size.width}x${size.height} with a ${list} px list`;
          const reading = `${place} under a ${pointer} pointer`;
          const row = (await compactRows(page)).rows.find((each) => each.id === id);
          if (row === undefined) throw new Error(`${reading} the document's row is not drawn`);
          const named = `${reading}, the long-named ${want.kind} row`;
          const { approval, rest } = sharedBreaks(row, want);
          expect.soft([...rest, ...approval, ...listBreaks(row, pointer)], named).toEqual([]);
          if (recordDocumentName(numbers, reading, row)?.ellipsis === true) clipped.push(reading);
          await expectWholeName(page, id, named);
        }
      } finally {
        await alice.close();
      }
    }
    expect(
      clipped,
      "the long name ends in an ellipsis at one place or more, or the run tests no clipping"
    ).not.toEqual([]);
  } finally {
    await recordNumbers(testInfo, numbers);
  }
});

/** The tightest room a list row's title keeps on line one (`ShortensAway`), and its row's key. */
function tightestTitle(page: Page): Promise<{ key: string; room: number }> {
  return page.evaluate(() => {
    let tightest = { key: "", room: Number.POSITIVE_INFINITY };
    const titles = document.querySelectorAll<HTMLElement>(
      '[data-testid="inbox-list"] [data-inbox-row] [data-inbox-shortens="one"]'
    );
    for (const title of titles) {
      const room = title.getBoundingClientRect().width;
      if (room >= tightest.room) continue;
      const row = title.closest("[data-inbox-row]");
      const key = row?.querySelector("[data-inbox-key]")?.textContent?.trim() ?? "";
      tightest = { key, room };
    }
    return tightest;
  });
}

// R15 and the panels design's 18.3: the title keeps at least 40 px on every row of the list
// down to one list width, measured here under each pointer with the urgency's 64 px column of
// plan v65 (the design's mocks measured 329 px with a mouse and 353 px under a finger at 56 px).
// The divider is dragged to the narrowest list width at which every title still has 40 px, and
// to 1 px narrower, and at both the rows keep the rule c-list-row reads at 320 px: a title with
// less than 40 px is left out, one with more is shown, and nothing else gives way.
// SLOW(>=2s): twenty items seeded, then the divider dragged about ten times under two pointers.
test("a list row's title keeps 40 px down to the narrowest list measured under each pointer, and is left out below it", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  const wants = await seedCompactRows();
  const numbers: Record<string, number> = {};
  for (const pointer of ["fine", "coarse"] as const) {
    const alice = await asUser(browser, "alice", pointer === "coarse" ? { hasTouch: true } : {});
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: HEIGHT, width: 1440 });
      await page.goto("/?group=none");
      await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(wants.size);
      // Where the divider must be dragged for a list of a width: its centre stands a fixed
      // distance from the list's width, read at its default place, where neither limit holds
      // the list, once the columns and the divider have come to rest there.
      const atDefault = await columnWidths(page, "the columns at the divider's default place");
      const divider = await settledValue("the divider at its default place", () =>
        page.getByTestId("inbox-pane-divider").boundingBox()
      );
      if (divider === null)
        throw new Error("the divider between the list and the pane is not drawn");
      const offset = divider.x + divider.width / 2 - atDefault.list;
      const listAt = async (width: number) => {
        await dragDividerTo(page, width + offset);
        await page.mouse.move(0, 0);
        const { list } = await columnWidths(page, `the columns with a ${width} px list`);
        return { list, ...(await tightestTitle(page)) };
      };
      let wide = await listAt(480);
      expect(wide.room, `a ${wide.list} px list under a ${pointer} pointer`).toBeGreaterThanOrEqual(
        SHORTEST_ROOM
      );
      let narrow = await listAt(LIST_AT_LEAST);
      while (narrow.room < SHORTEST_ROOM && wide.list - narrow.list > 1) {
        const middle = await listAt(Math.floor((wide.list + narrow.list) / 2));
        // A drag that lands on a width already read would read it again forever.
        expect(
          middle.list > narrow.list && middle.list < wide.list,
          `a drag between a ${narrow.list} and a ${wide.list} px list lands between them, not at ${middle.list} px`
        ).toBe(true);
        if (middle.room >= SHORTEST_ROOM) wide = middle;
        else narrow = middle;
      }
      const threshold = narrow.room >= SHORTEST_ROOM ? narrow : wide;
      numbers[`${pointer}: narrowest list whose every title has 40 px`] = threshold.list;
      numbers[`${pointer}: the tightest title's room there`] = threshold.room;
      console.log(
        `title threshold: ${pointer}: ${threshold.list} px list, tightest title on ${threshold.key} with ${threshold.room} px; ${narrow.list} px list, ${narrow.room} px`
      );
      for (const reading of threshold === narrow ? [narrow] : [wide, narrow]) {
        await listAt(reading.list);
        const at = `at a ${reading.list} px list under a ${pointer} pointer`;
        const drawn = await compactRows(page);
        for (const row of drawn.rows) {
          const want = wants.get(row.id);
          if (want === undefined) continue;
          expect.soft(listBreaks(row, pointer), `${at}, the ${want.kind} row`).toEqual([]);
          const title = row.shortens.find((part) => part.line === "one");
          if (title !== undefined) {
            expect
              .soft(title.shown, `${at}, ${want.key}: the title in ${title.room} px`)
              .toBe(title.room >= SHORTEST_ROOM);
          }
        }
        expect.soft(columnsAtOneX(drawn.rows), at).toEqual([]);
      }
      if (threshold !== narrow) {
        numbers[`${pointer}: 1 px narrower, the tightest title's room`] = narrow.room;
      }
    } finally {
      await alice.close();
    }
  }
  await recordNumbers(testInfo, numbers);
});

/** Under a fine pointer, the checkbox is hidden until the pointer is over its row, the row holds
 *  the focus, or any row is marked (spec R15). */
async function checkboxByHand(page: Page, at: string): Promise<void> {
  const opacities = () =>
    page.evaluate(() =>
      [...document.querySelectorAll<HTMLElement>("[data-inbox-row]")].map((row) => {
        const check = row.querySelector("[data-inbox-row-check]");
        return {
          id: row.getAttribute("data-inbox-row") ?? "",
          shown: check !== null && getComputedStyle(check).opacity === "1",
        };
      })
    );
  const shownRows = async () => (await opacities()).filter((row) => row.shown).map((row) => row.id);
  expect
    .soft(await shownRows(), `${at} with the pointer off the list, the checkboxes shown`)
    .toEqual([]);
  const ids = await drawnIds(inboxList(page));
  const [hovered, focused] = [ids[1] ?? "", ids[2] ?? ""];
  await page.locator(`[data-inbox-row="${hovered}"] time`).first().hover();
  await expect
    .poll(shownRows, { message: `${at} the checkbox under the pointer` })
    .toEqual([hovered]);
  await page.mouse.move(0, 0);
  await page.locator(`[data-inbox-row="${focused}"]`).focus();
  await expect
    .poll(shownRows, { message: `${at} the checkbox of the focused row` })
    .toEqual([focused]);
  await page.locator(`[data-inbox-row="${hovered}"]`).getByRole("checkbox").check();
  await page.mouse.move(0, 0);
  await expect
    .poll(async () => (await shownRows()).length, {
      message: `${at} the checkboxes while a row is marked`,
    })
    .toBe(ids.length);
  await page.locator(`[data-inbox-row="${hovered}"]`).getByRole("checkbox").uncheck();
}

/** The open item's head holds Copy reference in its menu, a thread's head holds Dismiss, and an
 *  ask's or an approval request's holds none; `e` and the selection bar's Dismiss take a thread
 *  row out; and in the view of handled items a dismissed thread's row and its head keep Move to
 *  Inbox (this reading requires that view). */
async function headsAndDismissals(page: Page, wants: CompactWants): Promise<void> {
  const byKind = (kind: string) =>
    [...wants].filter(([, want]) => want.kind === kind).map(([id]) => id);
  const [thread, other, third] = byKind("reply");
  const [question] = byKind("question");
  const [approval] = byKind("approval");
  if (thread === undefined || other === undefined || third === undefined) {
    throw new Error("the seed holds three Reply rows");
  }
  for (const [id, dismiss] of [
    [thread, 1],
    [question, 0],
    [approval, 0],
  ] as const) {
    if (id === undefined) continue;
    await selectRow(page, id);
    const kind = wants.get(id)?.kind ?? id;
    await expect
      .soft(inboxPane(page).locator("[data-inbox-dismiss]"), `the open ${kind}'s head: Dismiss`)
      .toHaveCount(dismiss);
    await expect
      .soft(inboxPane(page).locator(COPY_REF_SELECTOR), `the open ${kind}'s head: Copy reference`)
      .not.toHaveCount(0);
    await expect
      .soft(
        inboxList(page).locator(`${COPY_REF_SELECTOR}, [data-inbox-dismiss]`),
        "the rows' own controls"
      )
      .toHaveCount(0);
  }
  // The selection bar's Dismiss, on a thread row that is not open.
  await selectRow(page, question ?? thread);
  await page.locator(`[data-inbox-row="${other}"]`).getByRole("checkbox").check();
  await page.getByRole("button", { name: "Dismiss selected threads" }).click();
  await expect
    .soft(page.locator(`[data-inbox-row="${other}"]`), "the bar's Dismiss")
    .toHaveCount(0);
  // `e`, on the thread row the keyboard moves to.
  await selectRow(page, third);
  await page.mouse.move(0, 0);
  await page.keyboard.press("e");
  await expect.soft(page.locator(`[data-inbox-row="${third}"]`), "`e`").toHaveCount(0);
  // The view of handled items: a dismissed thread's row and its head keep Move to Inbox.
  await page.goto("/?show=done&group=none");
  const done = page.locator(`[data-inbox-row="${other}"]`);
  await expect.soft(done, "the view of handled items lists the dismissed thread").toBeVisible();
  await done.locator("time").first().hover();
  await expect
    .soft(
      done.getByRole("button", { name: /^Move to Inbox/ }),
      "the handled row's Move to Inbox (INFRA-8121)"
    )
    .toBeVisible();
  await selectRow(page, other);
  await expect
    .soft(
      inboxPane(page).getByRole("button", { name: /^Move to Inbox/ }),
      "the handled head's Move to Inbox (INFRA-8121)"
    )
    .toBeVisible();
}

// R15 (c-list-row), Move to Inbox in `main`'s Dismissed view, which the page's own Dismissed
// opens: on the header line at 1440x900, and on the head's one row at 1146x768. A thread is
// dismissed as `headsAndDismissals` dismisses one, by `e` on its selected row. The view then lists
// it, its list row offers Move to Inbox under the pointer and its open head offers it too, and a
// press - the row's at 1440x900, the head's at 1146x768 - takes the row out of the view and puts
// it back in the Inbox list, which the page's Dismissed, pressed again, brings back.
// SLOW(>=2s): two issues and two threads seeded, then one thread dismissed and moved back to the
// Inbox at two sizes.
test("in the Dismissed view a dismissed thread's list row and its open head offer Move to Inbox, and a press puts the row back in the Inbox list", async ({
  browser,
}) => {
  const wants = await seedAvatarWriters();
  const [thread] = [...wants.keys()];
  if (thread === undefined) throw new Error("the seed holds no Reply row");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const row = inboxList(page).locator(`[data-inbox-row="${thread}"]`);
    const rowMove = row.getByRole("button", { name: /^Move to Inbox:/ });
    const headMove = inboxPane(page).getByRole("button", { name: /^Move to Inbox:/ });
    for (const [size, press] of [
      [{ height: 900, width: 1440 }, "row"],
      [{ height: 768, width: 1146 }, "head"],
    ] as const) {
      const at = `at ${size.width}x${size.height}`;
      await page.setViewportSize(size);
      await page.goto("/?group=none");
      await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(wants.size);
      await selectRow(page, thread);
      await page.mouse.move(0, 0);
      await page.keyboard.press("e");
      await expect(row, `${at}: \`e\` takes the thread out of the Inbox`).toHaveCount(0);
      await chooseShow(page, "Dismissed");
      await expect(page).toHaveURL(/[?&]show=dismissed/);
      await expect(row, `${at}: the Dismissed view lists the dismissed thread`).toBeVisible();
      await row.locator("time").first().hover();
      await expect(rowMove, `${at}: the dismissed thread's row offers Move to Inbox`).toBeVisible();
      await selectRow(page, thread);
      await expect(headMove, `${at}: its open head offers Move to Inbox`).toBeVisible();
      await (press === "row" ? rowMove : headMove).click();
      await expect(
        row,
        `${at}: the ${press}'s Move to Inbox takes the row out of the Dismissed view`
      ).toHaveCount(0);
      await chooseShow(page, "Inbox");
      await expect(page).not.toHaveURL(/[?&]show=dismissed/);
      await expect(row, `${at}: the moved thread stands in the Inbox list again`).toBeVisible();
    }
  } finally {
    await alice.close();
  }
});

// R15 (c-list-row): on the 18 items of the compact pictures the list beside the reading pane shows
// whole as many rows as its visible height holds at 56 px, recorded beside the 14 at 1440x900
// (`compact-1440-png` v2) and the 12 at 1146x768 (`compact-1146-png` v2) that the pictures count:
// the list starts where this page draws it, under its own header line.
// SLOW(>=2s): eighteen items seeded, then the list read at two sizes.
test("the list row's list shows whole the rows its height holds, recorded beside the pictures' count on their 18 items", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const count = await seedPictureRows();
  const alice = await asUser(browser, "alice");
  const numbers: Record<string, number> = {};
  try {
    const page = await alice.newPage();
    for (const size of [
      { height: 900, width: 1440 },
      { height: 768, width: 1146 },
    ]) {
      const named = `${size.width}x${size.height}`;
      await page.setViewportSize(size);
      await page.goto("/?group=none");
      await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(count);
      const drawn = await compactRows(page);
      recordFit(numbers, named, drawn);
      expect
        .soft(
          drawn.whole,
          `at ${named} the rows shown whole (the picture counts ${PICTURE_FIT[named]})`
        )
        .toBe(drawn.holds);
    }
  } finally {
    await recordNumbers(testInfo, numbers);
    await alice.close();
  }
});

/** The width the Inbox's list opens at beside its reading pane, `DEFAULT_LIST_WIDTH` in
 *  `web/src/features/inbox/PaneDivider.tsx`, which this file does not import: the component
 *  pulls in React and the theme, which Playwright's Node does not load for a test. */
const LIST_OPENS_AT = 520;

/** The room a default row keeps for its title at 1440x900, beside its status, key, priority and
 *  urgency. */
const TITLE_ROOM_AT_LEAST = 180;

/** The one-pixel tolerance for fractional text metrics meeting the run's edge. */
const NAME_FIT_ROUNDING = 1;

/** One writer the compact-writer row seeds: a session a Legion role's claim named with the issue
 *  key its work is on, and the issue its reply is about. */
interface KeyNamedWriter {
  /** The role's words, the part of the name a narrow row cuts. */
  readonly lead: string;
  /** The title of the issue the row's thread is on. */
  readonly subject: string;
  /** The issue key the title ends in, with the dot that leads it. */
  readonly tail: string;
}

/** Three writers with keyed titles: two longer names and a short CI label for a narrow run. */
const KEY_NAMED_WRITERS: readonly (KeyNamedWriter & { readonly session: FakeSession })[] = [
  {
    lead: "Legion implementer for the eastern mirror replay window",
    session: THREAD_SESSION,
    subject: "Mirror replay ordering across the two eastern ledger regions this quarter",
    tail: " · ACME-6758",
  },
  {
    lead: "Release bot",
    session: OTHER_SESSION,
    subject: "Release notes gathered for the quarterly audit export fortnight",
    tail: " · CORE-7",
  },
  {
    lead: "CI",
    session: { ...THREAD_SESSION, session_id: sessionIds.tester },
    subject: "Build checks for the release candidate",
    tail: " · CORE-9",
  },
];

/** Three Comment rows, each written by a session whose title ends in an issue key, by row id. */
async function seedKeyNamedWriters(): Promise<ReadonlyMap<string, KeyNamedWriter>> {
  const writers = KEY_NAMED_WRITERS.map((writer) => ({
    ...writer,
    session: {
      ...writer.session,
      title: `${writer.lead}${writer.tail}`,
    },
  }));
  await setLiveSessions(writers.map((writer) => writer.session));
  await createProject({ key: "CORE", name: "Core" });
  const wants = new Map<string, KeyNamedWriter>();
  for (const writer of writers) {
    const key = await issueAt("CORE", writer.subject, "todo", undefined);
    const thread = await seedCommentThread(
      key,
      `Please read the ${writer.subject.toLowerCase()} before the freeze.`,
      longText(`Done, the ${writer.subject.toLowerCase()} is green`),
      writer.session
    );
    wants.set(replyRowId(thread), writer);
  }
  return wants;
}

/** A compact row's writer name: its full text's measured width, the lead's text geometry,
 *  whether the lead's start and the key are hit across their text boxes, and its tooltip. */
interface DrawnWriter {
  readonly id: string;
  readonly keyShown: "absent" | "partial" | "whole";
  readonly keyWords: string;
  /** Where the lead's own glyphs run, read as a text Range and not as a box: a box says nothing
   *  about the letters inside it, and a run cut to nothing still has one. */
  readonly leadLeft: number;
  readonly leadRight: number;
  readonly leadStartShown: boolean;
  readonly runLeft: number;
  readonly runRight: number;
  readonly runWords: string;
  readonly title: string;
  readonly wholeWidth: number;
}

/** Every row's writer name as drawn, once two reads agree. */
function writerNames(page: Page): Promise<DrawnWriter[]> {
  return settledValue("the rows' writer names as drawn", () =>
    page.evaluate(() => {
      const metrics = document.createElement("canvas").getContext("2d");
      if (metrics === null) throw new Error("the browser cannot measure the writer's whole name");
      // Probe the text's pixels, not just its box or center: an overflow or clip can leave
      // only part of a key drawn. Visibility also accounts for opacity and hidden ancestors.
      const shownText = (element: Element, range: Range): DrawnWriter["keyShown"] => {
        let pixels = 0;
        let hits = 0;
        if (!element.checkVisibility({ opacityProperty: true, visibilityProperty: true })) {
          return "absent";
        }
        for (const rect of range.getClientRects()) {
          for (let x = Math.ceil(rect.left); x < Math.floor(rect.right); x += 1) {
            for (let y = Math.ceil(rect.top); y < Math.floor(rect.bottom); y += 1) {
              pixels += 1;
              if (element.contains(document.elementFromPoint(x, y))) hits += 1;
            }
          }
        }
        if (hits === 0) return "absent";
        return hits === pixels ? "whole" : "partial";
      };
      const drawn: DrawnWriter[] = [];
      const rows = [
        ...document.querySelectorAll<HTMLElement>('[data-testid="inbox-list"] [data-inbox-row]'),
      ];
      for (const row of rows) {
        const run = row.querySelector<HTMLElement>("[data-agent-name] [data-name-cut]");
        const key = row.querySelector<HTMLElement>("[data-agent-name] [data-name-key]");
        if (run === null || key === null) continue;
        const walker = document.createTreeWalker(run, NodeFilter.SHOW_TEXT, {
          acceptNode: (node) =>
            key.contains(node) || (node.textContent ?? "").trim() === ""
              ? NodeFilter.FILTER_REJECT
              : NodeFilter.FILTER_ACCEPT,
        });
        const lead = walker.nextNode();
        if (lead === null) {
          throw new Error(
            `the writer on row ${row.getAttribute("data-inbox-row")} has no lead text`
          );
        }
        const range = document.createRange();
        range.selectNodeContents(lead);
        const glyphs = range.getBoundingClientRect();
        const runBox = run.getBoundingClientRect();
        range.setEnd(lead, (lead.textContent ?? "").split(" ")[0]?.length ?? 0);
        const leadStartShown = shownText(run, range) === "whole";
        range.selectNodeContents(key);
        const keyShown = shownText(key, range);
        const font = getComputedStyle(run);
        metrics.font = `${font.fontStyle} ${font.fontWeight} ${font.fontSize} ${font.fontFamily}`;
        drawn.push({
          id: row.getAttribute("data-inbox-row") ?? "",
          keyShown,
          keyWords: key.textContent ?? "",
          leadLeft: glyphs.left,
          leadRight: glyphs.right,
          leadStartShown,
          runLeft: runBox.left,
          runRight: runBox.right,
          runWords: run.textContent ?? "",
          title: run.getAttribute("title") ?? "",
          wholeWidth: metrics.measureText(run.textContent ?? "").width,
        });
      }
      return drawn;
    })
  );
}

// In a compact row's narrow writer slot, a session title's issue key must not take the whole
// run and leave a leading dot or half a key instead of the name's start.
// At 390x844 and at 1440x900 each writer's first word is drawn at its run's own left edge; a key
// that does not fit whole beside it is dropped whole, never half drawn, and remains in the
// accessible text and the run's tooltip; a key that fits is drawn. The row reads both outcomes,
// so an implementation that always drops the key fails it as surely as one that never does.
// SLOW(>=2s): three issues and three threads seeded, then the list read at two widths.
test("a compact row's writer keeps the start of its name and drops its key whole where the name does not fit @phone", async ({
  browser,
}) => {
  const wants = await seedKeyNamedWriters();
  const alice = await asUser(browser, "alice");
  const keyDrawn: string[] = [];
  const keyDropped: string[] = [];
  try {
    const page = await alice.newPage();
    for (const size of [
      { height: 844, width: 390 },
      { height: 900, width: 1440 },
    ]) {
      const at = `at ${size.width}x${size.height}`;
      await page.setViewportSize(size);
      await page.goto("/?group=none");
      await expect(page.locator("[data-inbox-row]")).toHaveCount(wants.size);
      // Each name as the registry titles it: a row read before that read lands is named by the
      // session's own address, which ends in no key and draws no key run at all.
      await expect(page.locator("[data-inbox-row] [data-name-key]")).toHaveCount(wants.size);
      // The pointer off the rows: a list row draws its checkbox over the avatar under the hand,
      // and the reading the row makes is of a row nobody is touching.
      await page.mouse.move(0, 0);
      const drawn = await writerNames(page);
      expect(drawn.length, `${at} every row draws its writer's name`).toBe(wants.size);
      for (const writer of drawn) {
        const want = wants.get(writer.id);
        expect(want, `${at}: writer ${writer.id} belongs to the seed`).toBeDefined();
        if (want === undefined) continue;
        const whole = `${want.lead}${want.tail}`;
        const named = `${at} the row written by "${whole}"`;
        console.log(
          `compact writer ${at}: ${JSON.stringify({
            label: whole,
            wholeWidth: writer.wholeWidth,
            availableWidth: writer.runRight - writer.runLeft,
            keyShown: writer.keyShown,
          })}`
        );
        const fits = writer.wholeWidth <= writer.runRight - writer.runLeft + NAME_FIT_ROUNDING;
        (fits ? keyDrawn : keyDropped).push(`${at}: ${whole}`);
        expect
          .soft(writer.runWords, `${named}: the whole name stays in the row's own words`)
          .toBe(whole);
        expect.soft(writer.title, `${named}: the whole name is the run's tooltip`).toBe(whole);
        expect
          .soft(
            await inboxList(page).locator(`[data-inbox-row="${writer.id}"]`).ariaSnapshot(),
            `${named}: a screen reader gets the whole name, including a dropped key`
          )
          .toContain(whole);
        // What the reader sees of the lead: the part of its glyphs that stands inside the run,
        // which a run collapsed to nothing has none of, however long its text node is.
        const shownLead =
          Math.min(writer.leadRight, writer.runRight) - Math.max(writer.leadLeft, writer.runLeft);
        expect
          .soft(
            Math.abs(writer.leadLeft - writer.runLeft) <= NAME_FIT_ROUNDING &&
              shownLead > 0 &&
              writer.leadStartShown,
            `${named}: its first word is drawn at the run's own left edge (its glyphs run from ${writer.leadLeft} to ${writer.leadRight}, the run from ${writer.runLeft} to ${writer.runRight})`
          )
          .toBe(true);
        expect
          .soft(
            writer.keyShown,
            `${named}: its key ${fits ? "fits beside the lead, so it is drawn whole" : "does not fit beside the lead, so it is entirely absent"} (the whole name needs ${writer.wholeWidth} px, the run has ${writer.runRight - writer.runLeft} px)`
          )
          .toBe(fits ? "whole" : "absent");
        if (fits) {
          expect.soft(writer.keyWords, `${named}: the key it draws`).toBe(want.tail);
        }
      }
    }
    expect(
      keyDropped,
      "no row dropped its key at either width, so the run tests no dropped key"
    ).not.toEqual([]);
    expect(
      keyDrawn,
      "no row drew its key whole at either width, so a row that always drops it would pass"
    ).not.toEqual([]);
  } finally {
    await alice.close();
  }
});

/** Three asks on issues with a status, a priority and an urgency: every mark a default row wears
 *  beside its title. */
async function seedTitleRoomRows(): Promise<number> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const asks = [
    {
      priority: 0,
      status: "in_progress",
      subject: "lease handover",
      title: "Lease handover moves the primary lock once the previous writer drains its queue",
      urgency: "blocking",
    },
    {
      priority: 1,
      status: "todo",
      subject: "ledger rollout",
      title: "Ledger rollout ordering across regions, starting with the smallest tenant group",
      urgency: "high",
    },
    {
      priority: 2,
      status: "backlog",
      subject: "clock drift",
      title: "Clock drift alarms fire twice an hour on hosts running the older kernel build",
      urgency: "med",
    },
  ];
  for (const ask of asks) {
    const key = await issueAt("CORE", ask.title, ask.status, ask.priority);
    await createAsk(
      key,
      { question: longText(`Can the ${ask.subject} move now`), urgency: ask.urgency as never },
      asSession()
    );
  }
  return asks.length;
}

// Beside a list of 440 px, a row's title has about 120 px left after its marks, which cuts it to a
// dozen characters while the reading pane holds 900 px. The list opens at `LIST_OPENS_AT` instead:
// at 1440x900 every row's title keeps at least 180 px, and at the split width the list gives way
// so the reading pane keeps the 480 px R1 holds it to.
// SLOW(>=2s): three issues and three asks seeded, then the columns read at two widths.
test("the Inbox opens its list 520 px wide, leaving a row's title 180 px at 1440 px and the pane 480 px at the split width", async ({
  browser,
}, testInfo) => {
  const rows = await seedTitleRoomRows();
  const alice = await asUser(browser, "alice");
  const numbers: Record<string, number> = {};
  try {
    const page = await alice.newPage();
    // A row open at each width: the reading pane stands beside the list once an item is read, as
    // R1's row reads the two columns.
    await openInbox(page, 1440, rows);
    await selectRow(page, (await drawnIds(page))[0] ?? "");
    const wide = await columnWidths(page, "the columns at 1440x900");
    numbers["list at 1440"] = wide.list;
    numbers["pane at 1440"] = wide.pane;
    expect(wide.list, `the list opens ${wide.list} px wide, not ${LIST_OPENS_AT}`).toBe(
      LIST_OPENS_AT
    );
    expect(wide.pane, `the reading pane takes ${wide.pane} px beside it`).toBeGreaterThanOrEqual(
      PANE_AT_LEAST
    );
    const title = await tightestTitle(page);
    numbers["tightest title at 1440"] = Math.round(title.room);
    expect(
      Math.round(title.room),
      `the tightest title, on the row of ${title.key}, has ${Math.round(title.room)} px`
    ).toBeGreaterThanOrEqual(TITLE_ROOM_AT_LEAST);

    // At the split width the list gives way before the pane goes under its own minimum.
    await openInbox(page, SPLIT_WIDTH, rows);
    await selectRow(page, (await drawnIds(page))[0] ?? "");
    const split = await columnWidths(page, `the columns at ${SPLIT_WIDTH}x${HEIGHT}`);
    numbers[`list at ${SPLIT_WIDTH}`] = split.list;
    numbers[`pane at ${SPLIT_WIDTH}`] = split.pane;
    expect(
      split.pane,
      `the reading pane takes ${split.pane} px beside a ${split.list} px list`
    ).toBeGreaterThanOrEqual(PANE_AT_LEAST);
    expect(split.list, `the list keeps ${split.list} px`).toBeGreaterThanOrEqual(LIST_AT_LEAST);
  } finally {
    await recordNumbers(testInfo, numbers);
    await alice.close();
  }
});

/** A box a row reads, in the window's own pixels. */
interface DrawnBox {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

/** What two boxes share, in pixels: a measure that is 0 or less in either direction is two boxes
 *  that do not touch. */
function sharedRoom(one: DrawnBox, other: DrawnBox): { height: number; width: number } {
  return {
    height: Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top),
    width: Math.min(one.right, other.right) - Math.max(one.left, other.left),
  };
}

/** Whether `inner` stands inside `outer`, to half a pixel. */
function standsInside(inner: DrawnBox, outer: DrawnBox): boolean {
  return (
    inner.left >= outer.left - 0.5 &&
    inner.right <= outer.right + 0.5 &&
    inner.top >= outer.top - 0.5 &&
    inner.bottom <= outer.bottom + 0.5
  );
}

/** One row's avatar as drawn: the kind badge's box with the name it carries, the initials' own
 *  glyphs as a text Range - never the tile's box, which says nothing about the letters inside it -
 *  and the lead both stand in. */
interface DrawnAvatar {
  readonly badge: DrawnBox;
  readonly badgeName: string;
  readonly glyphs: DrawnBox;
  readonly id: string;
  readonly initials: string;
  readonly lead: DrawnBox;
}

/** Every row's avatar as drawn, once two reads agree. */
function drawnAvatars(page: Page): Promise<DrawnAvatar[]> {
  return settledValue("the rows' avatars as drawn", () =>
    page.evaluate(() => {
      const box = (read: DOMRect): DrawnBox => ({
        bottom: read.bottom,
        left: read.left,
        right: read.right,
        top: read.top,
      });
      const drawn: DrawnAvatar[] = [];
      const rows = [
        ...document.querySelectorAll<HTMLElement>('[data-testid="inbox-list"] [data-inbox-row]'),
      ];
      for (const row of rows) {
        const lead = row.querySelector<HTMLElement>("[data-inbox-row-lead]");
        const tile = row.querySelector<HTMLElement>("[data-inbox-avatar] [data-avatar]");
        const badge = row.querySelector<HTMLElement>("[data-inbox-avatar] [data-inbox-kind]");
        const letters = tile?.firstChild ?? null;
        if (lead === null || tile === null || badge === null || letters === null) continue;
        const range = document.createRange();
        range.selectNodeContents(letters);
        drawn.push({
          badge: box(badge.getBoundingClientRect()),
          badgeName: badge.getAttribute("aria-label") ?? "",
          glyphs: box(range.getBoundingClientRect()),
          id: row.getAttribute("data-inbox-row") ?? "",
          initials: (tile.textContent ?? "").trim(),
          lead: box(lead.getBoundingClientRect()),
        });
      }
      return drawn;
    })
  );
}

/** The two writers the avatar row seeds: one named by two words, whose initials are two letters,
 *  and one named by a single word, whose initial is one. */
const AVATAR_WRITERS: readonly { initials: string; subject: string; title: string }[] = [
  {
    initials: "RB",
    subject: "Audit clock flakiness in nightly integration suites since the toolchain bump",
    title: "Release bot",
  },
  {
    initials: "M",
    subject: "Mirror lag dashboard missing percentile panels after the metrics migration",
    title: "Mirror",
  },
];

/** A Comment row for each of those writers, by row id. */
async function seedAvatarWriters(): Promise<ReadonlyMap<string, (typeof AVATAR_WRITERS)[number]>> {
  const sessions = [THREAD_SESSION, OTHER_SESSION];
  const writers = AVATAR_WRITERS.map((writer, index) => ({
    ...writer,
    session: { ...(sessions[index] ?? THREAD_SESSION), title: writer.title },
  }));
  await setLiveSessions(writers.map((writer) => writer.session));
  await createProject({ key: "CORE", name: "Core" });
  const wants = new Map<string, (typeof AVATAR_WRITERS)[number]>();
  for (const writer of writers) {
    const key = await issueAt("CORE", writer.subject, "todo", undefined);
    const thread = await seedCommentThread(
      key,
      `Please read the ${writer.subject.toLowerCase()} before the freeze.`,
      longText(`Done, the ${writer.subject.toLowerCase()} is green`),
      writer.session
    );
    wants.set(replyRowId(thread), writer);
  }
  return wants;
}

// The row's kind badge must not cover its writer's initials. At 1440x900 the badge's box and the
// initials' own glyph box share no room, with one-letter and two-letter avatars, and both stand
// inside the row's lead; the badge still names the row's kind, and the row is still 56 px tall.
// SLOW(>=2s): two issues and two threads seeded, then the list read.
test("a row's kind badge shares no room with its avatar's initials, with one letter and with two", async ({
  browser,
}) => {
  const wants = await seedAvatarWriters();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/?group=none");
    await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(wants.size);
    // The initials each name gives it, once the registry's read has landed: before it, a session
    // is named by its own address and its tile draws that name's initials instead.
    await expect
      .poll(
        async () =>
          [
            ...(await inboxList(page)
              .locator("[data-inbox-avatar] [data-avatar]")
              .allTextContents()),
          ].sort(),
        { message: "both avatars draw the initials their names give them" }
      )
      .toEqual(AVATAR_WRITERS.map((writer) => writer.initials).sort());
    // The avatar gives way to the checkbox while the pointer is over a row or the focus is in it.
    await page.mouse.move(0, 0);
    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
    const drawn = await drawnAvatars(page);
    expect(drawn.length, "every row draws its writer's avatar").toBe(wants.size);
    const read: string[] = [];
    for (const avatar of drawn) {
      const want = wants.get(avatar.id);
      if (want === undefined) continue;
      read.push(avatar.initials);
      const named = `the avatar of "${want.title}"`;
      expect.soft(avatar.initials, `${named}: the initials its name gives it`).toBe(want.initials);
      expect.soft(avatar.badgeName, `${named}: its badge names the row's kind`).toBe("Comment");
      const shared = sharedRoom(avatar.badge, avatar.glyphs);
      expect
        .soft(
          shared.height <= 0 || shared.width <= 0,
          `${named}: its badge covers ${shared.width} x ${shared.height} px of the initials`
        )
        .toBe(true);
      expect
        .soft(standsInside(avatar.badge, avatar.lead), `${named}: its badge stands inside the lead`)
        .toBe(true);
      expect
        .soft(
          standsInside(avatar.glyphs, avatar.lead),
          `${named}: its initials stand inside the lead`
        )
        .toBe(true);
      const height = avatar.lead.bottom - avatar.lead.top;
      expect
        .soft(height <= ROW_HEIGHT + 0.5, `${named}: its lead is ${height} px tall, over the row`)
        .toBe(true);
    }
    expect([...read].sort(), "the rows read a one-letter avatar and a two-letter one").toEqual(
      AVATAR_WRITERS.map((writer) => writer.initials).sort()
    );
  } finally {
    await alice.close();
  }
});

/** WCAG 2's AA contrast for text under 18 px (success criterion 1.4.3), which a row's 14 px key
 *  and its 12 px urgency word are. */
const TEXT_CONTRAST = 4.5;

/** Two asks on issues with a status and a priority, one Medium and one Low: the urgencies whose
 *  word a row draws in its muted grey. Each row's id and its issue's key, by its urgency. */
async function seedQuietUrgencyRows(): Promise<ReadonlyMap<string, { id: string; key: string }>> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const asks = [
    {
      priority: 2,
      status: "backlog",
      subject: "clock drift",
      title: "Clock drift alarms fire twice an hour on hosts running the older kernel build",
      urgency: "med",
    },
    {
      priority: 3,
      status: "triage",
      subject: "retry budget",
      title: "Retry budget ownership after the platform reorganisation finishes in spring",
      urgency: "low",
    },
  ] as const;
  const rows = new Map<string, { id: string; key: string }>();
  for (const ask of asks) {
    const key = await issueAt("CORE", ask.title, ask.status, ask.priority);
    const { id } = await createAsk(
      key,
      { question: longText(`Can the ${ask.subject} move now`), urgency: ask.urgency },
      asSession()
    );
    rows.set(ask.urgency, { id, key });
  }
  return rows;
}

/** One text of a row as drawn: its words, its computed colour, and the computed background of
 *  the first box from the text outwards that paints one, with whether that box is the row. */
interface DrawnInk {
  readonly background: string;
  readonly colour: string;
  readonly onRow: boolean;
  readonly words: string;
}

/** The key (`[data-inbox-key]`) and the urgency word (`[data-inbox-urgency]`) of the row `id`
 *  as drawn, once two reads agree: a link eases its colour for 150 ms after the scheme changes
 *  (styles.css). */
function drawnInk(page: Page, id: string): Promise<{ key: DrawnInk; urgency: DrawnInk }> {
  return settledValue(`the key and the urgency word of ${id}`, () =>
    inboxRow(page, id).evaluate((row) => {
      const ink = (selector: string): DrawnInk => {
        const text = row.querySelector(selector);
        if (text === null) throw new Error(`the row draws no ${selector}`);
        // A box that paints no background computes it as transparent black.
        let ground: Element | null = text;
        for (; ground !== null; ground = ground.parentElement) {
          if (getComputedStyle(ground).backgroundColor !== "rgba(0, 0, 0, 0)") break;
        }
        return {
          background: ground === null ? "none" : getComputedStyle(ground).backgroundColor,
          colour: getComputedStyle(text).color,
          onRow: ground === row,
          words: text.textContent?.trim() ?? "",
        };
      };
      return { key: ink("[data-inbox-key]"), urgency: ink("[data-inbox-urgency]") };
    })
  );
}

/** A computed opaque `oklch()` colour, which is how Chromium gives back each colour the row's
 *  key, its urgency word and its background draw: the stylesheet declares Tailwind's palette in
 *  OKLCH, and the browser answers in the space a colour was declared in. */
const OKLCH_COLOUR = /^oklch\(([\d.]+) ([\d.]+) ([\d.]+)\)$/;

/** `colour`, as the browser computed it, in the OKLCH the theme's contrast math reads
 *  (`contrastRatio`, the one `palette.test.ts` holds every registered pair to). */
function computedOklch(colour: string): Oklch {
  const match = OKLCH_COLOUR.exec(colour);
  if (match === null) throw new Error(`the browser drew ${colour}, no opaque oklch() colour`);
  const [, l, c, h] = match;
  return { c: Number(c), h: Number(h), l: Number(l) };
}

// WCAG 2's 1.4.3 on the list row the reading column shows: while it is selected its background
// is the muted surface (`InboxRowShell`), and its key and its Medium or Low urgency word, the
// row's muted words, keep 4.5:1 against it at 1440x900, in light and in dark. Each text is read
// against the first box behind it that paints, which must be the selected row itself.
// SLOW(>=2s): two issues and two asks seeded, then two rows selected and read in two schemes.
test("a selected list row draws its key and its Medium or Low urgency word at 4.5:1 on the row's own background, in light and in dark", async ({
  browser,
}) => {
  const rows = await seedQuietUrgencyRows();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openInbox(page, 1440, rows.size);
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      for (const [urgency, { id, key }] of rows) {
        await selectRow(page, id);
        const drawn = await drawnInk(page, id);
        const word = URGENCY_WORDS[urgency];
        const named = `in ${colorScheme}, the selected ${word} row`;
        expect(drawn.key.words, `${named}: its key`).toBe(key);
        expect(drawn.urgency.words, `${named}: its urgency word`).toBe(word);
        for (const [part, ink] of [
          ["key", drawn.key],
          ["urgency word", drawn.urgency],
        ] as const) {
          const where = `${named}: its ${part}, ${ink.colour} on ${ink.background}`;
          expect(ink.onRow, `${where}, stands on the row's own background`).toBe(true);
          const ratio = contrastRatio(computedOklch(ink.colour), computedOklch(ink.background));
          const reads = `${where}, at ${ratio.toFixed(2)}:1`;
          expect.soft(ratio, reads).toBeGreaterThanOrEqual(TEXT_CONTRAST);
        }
      }
    }
  } finally {
    await alice.close();
  }
});
