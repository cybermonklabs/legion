/** The decision card's first line, read across the window's widths on each surface that draws an
 *  agent's decision: from 32rem of card the heading stands beside the end
 *  (the kind, the author where the surface draws one, and the time) only where it keeps 20rem,
 *  and otherwise takes the whole row with the end on the next line from its left edge; under
 *  32rem the heading stands on its own line and the end under it. One row reads which read the
 *  card takes its values from: the tree's Decisions view. These
 *  rows need the real server: the decision's tie to the statement it shapes is the server's to
 *  index (`awaitDecisions` waits for it), and Dashboard draws the decision only because the
 *  server reads it as waiting on the reader's review, as the Decisions tab and the comments margin
 *  draw it from the server's decisions read. */

// DOM contract:
//
// - The card's root is `[data-decision-card]`, the container its rule reads
//   (`@container/decision-card`). Its first child is the bullet column, 18 px and a gap of 8 px,
//   and its second holds the first line's row, whose first child is the heading, an `h3` that
//   holds the decision's heading, and whose next is the end, a `p` holding the kind span
//   (`DECISION_KIND_WORDS.agent`), the author span where the surface draws one (Dashboard's), and
//   the time, a `<time>`.
// - Dashboard: the item `dashboard-item-decision-<block id>` of the region "Waiting on you", in
//   `#issue-dashboard-panel` on today's page and in `[data-issue-page]` on the new one.
// - Today's Decisions tab: the `li[data-decision="<block id>"]` of `#issue-decisions-panel`.
// - Today's comments margin: the `article` named `Decision: <heading>` in
//   `[data-testid="margin-sheet"]`, one per statement the decision shapes. From 1280 px the
//   margin is a column whose separator, labelled "Resize margin", carries `aria-valuenow` and
//   `aria-valuemax`, and ArrowLeft on it widens the column by `MARGIN_WIDTH_STEP`; under 1280 px
//   it is a sheet at the foot of the screen, which the button named "Open review panel (...)"
//   opens.

import type { IssueTreeNode, IssueTreeRead } from "@legion/contracts";

import {
  DECISION_KIND_WORDS,
  DECISION_LINE_WORDS,
  DECISION_LINK_WORDS,
  DECISION_STATE_WORDS,
} from "../web/src/features/decision-card/decision-card-words";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { MARGIN_WIDTH_STEP } from "../web/src/features/margin/margin-width";
import {
  answerAsk,
  createAsk,
  createIssue,
  createProject,
  editArtifact,
  keepDecision,
} from "./api";
import { awaitDecisions, READER, writeDecision } from "./dashboard-seed";
import { itemOf, literal, mainOfThisRun, waitingOf } from "./dashboard-support";
import { COMPACT_VIEWPORT_WIDTH } from "./inbox-threads";
import { specBlockRef } from "./issue-layout-seed-text";
import { gotoIssue, issuePage, marginResizeHandle, viewportAt } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { settledState, settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { type ApiRequests, expectLoadSettled, watchApiRequests } from "./traffic";

const CARD = "[data-decision-card]";
const LOG = "decision-card-first-line";

/** The seeded decision, the same in every row. */
const PROJECT = "CARD";
const HEADING = "Three shapes for nine statuses, shared with the new issue page";
const DECISION_ID = "d-three-shapes";
const WHY =
  "The mark is the new issue page's StatusGlyph, moved to components/. It groups retro with the " +
  "statuses that have not started, so a reference and the new issue page agree.";
const STATEMENT = "The status mark draws the nine statuses in three shapes.";
const WRITER_TITLE = "♻️ REUSE: Reuse per-module check results on shared build service";
const WRITER = {
  actor: { id: "reuse-check-results", kind: "session", origin: { session_title: WRITER_TITLE } },
  as: "agent",
} as const;

/** The card width from which the rule reads the heading's room: 32rem at the root's 16 px. */
const WIDE_CARD = 512;
/** The least the heading keeps beside the end: 20rem. */
const HEADING_FLOOR = 320;
/** The bullet column left of the row: the 18 px bullet and the 8 px gap after it. */
const BULLET_COLUMN = 26;
/** The heading row at which the Decisions tab's heading and end must share one line. */
const SHARED_LINE_ROW = 640;
/** The iPhone 13 profile's width, which the phone projects open every page at. */
const PHONE_WIDTH = 390;

/** The window widths a sweep reads: 360 px, then every 64 px up to 1912, then 1920. */
const SWEEP: readonly number[] = [
  ...Array.from({ length: Math.floor((1912 - 360) / 64) + 1 }, (_, index) => 360 + index * 64),
  1920,
];

/** Which main this run's server is, read once per worker. */
const thisMain = mainOfThisRun();
test.use({ signedIn: READER });

interface Seeded {
  /** The words the end names the decision's author by, where the surface draws an author. */
  readonly author: string;
  /** The decision's block id, which Dashboard's item and the Decisions tab's entry carry. */
  readonly id: string;
  readonly key: string;
}

/** An issue of its own whose spec holds one requirement, and one agent decision that shapes it,
 *  written as the session `WRITER_TITLE` names, as the whole-words row of
 *  `ask-body-today.e2e.ts` writes its decision: tied to a statement, it waits for review, which
 *  is what puts it on Dashboard's "Waiting on you" list (`inReviewList`). The author the card
 *  draws is `seedDashboard`'s rule: the session where decisions are nodes, and "Author unknown"
 *  where the bare `decisions` member holds no author. */
async function seed(): Promise<Seeded> {
  const holds = thisMain();
  const nodes = holds.decisionsAreNodes;
  await createProject({ key: PROJECT, name: "Decision card first line" });
  const issue = await createIssue({
    project: PROJECT,
    spec: `:::requirement{#r1}\n${STATEMENT}\n:::\n`,
    title: "Three shapes for nine statuses",
  });
  const shaped = specBlockRef(issue.key, "r1");
  await writeDecision(
    issue.key,
    { spec: issue.primary_artifact_id ?? "" },
    holds,
    { heading: HEADING, id: DECISION_ID, shaped, words: `${WHY} Shapes ${shaped}.` },
    WRITER
  );
  const decisions = await awaitDecisions(
    issue.key,
    holds,
    "the seeded decision with its tie",
    (read) =>
      read.some((decision) =>
        nodes ? decision.id === DECISION_ID : decision.heading === HEADING && decision.waiting
      )
  );
  return {
    author: nodes ? WRITER_TITLE : DECISION_LINE_WORDS.author_unknown,
    id: nodes ? DECISION_ID : (decisions.find((one) => one.heading === HEADING)?.id ?? ""),
    key: issue.key,
  };
}

/** One surface a sweep reads the card on. */
interface Surface {
  /** The author the end names, where the surface draws one; undefined where it draws none. */
  readonly author: string | undefined;
  readonly card: Locator;
  /** The surface, as the log and every failure name it. */
  readonly name: string;
  /** What the surface needs at a window width before the card is read there. */
  readonly prepare?: (width: number) => Promise<void>;
  /** The row, as the log and every failure name it. */
  readonly row: string;
}

interface Box {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

/** A part of the end: its box, whether it stands inside the end, and its two widths, which say
 *  whether its words are cut. */
interface Part {
  readonly box: Box;
  readonly clientWidth: number;
  readonly inEnd: boolean;
  readonly scrollWidth: number;
}

interface FirstLine {
  readonly author: Part | null;
  readonly card: Box;
  readonly end: Box;
  readonly endText: string;
  readonly heading: Box;
  readonly headingText: string;
  readonly kind: Part | null;
  /** The root's font size, which 32rem and 20rem are read at. */
  readonly rem: number;
  readonly row: Box;
  readonly time: Part | null;
  /** The window's width, as the page reads it. */
  readonly viewport: number;
}

type Layout = "beside" | "narrow" | "under";

/** What one window width read, in the numbers the log and every failure name. */
interface Step {
  readonly card: number;
  readonly end: number;
  readonly heading: number;
  readonly layout: Layout;
  readonly row: number;
  readonly viewport: number;
  readonly window: number;
}

/** The card's first line, every box of it read in one layout, as `readFirstLine` of
 *  `ask-body-today.e2e.ts` reads an ask's: a box read in a later layout can disagree with the
 *  others about where the line is. The kind, the author and the time are found by their words
 *  and their element anywhere in the card, so that they stand inside the end is read, not
 *  assumed. */
function readFirstLine(
  card: Locator,
  author: string | undefined
): Promise<FirstLine | { readonly missing: string }> {
  return card.evaluate(
    (root, texts) => {
      const box = (node: Element) => {
        const rect = node.getBoundingClientRect();
        return { bottom: rect.bottom, left: rect.left, right: rect.right, top: rect.top };
      };
      const heading = root.querySelector(":scope > div > div > h3");
      const row = heading?.parentElement ?? null;
      const end = heading?.nextElementSibling ?? null;
      if (heading === null || row === null || end === null || end.tagName !== "P") {
        return { missing: "the card draws no first line of a heading h3 and an end p after it" };
      }
      const part = (node: HTMLElement | null | undefined) =>
        node === null || node === undefined
          ? null
          : {
              box: box(node),
              clientWidth: node.clientWidth,
              inEnd: end.contains(node),
              scrollWidth: node.scrollWidth,
            };
      const words = (node: Node) => (node.textContent ?? "").replace(/\s+/gu, " ").trim();
      const spans = [...root.querySelectorAll("span")];
      const spanOf = (text: string) => spans.find((span) => words(span) === text);
      return {
        author: texts.author === undefined ? null : part(spanOf(texts.author)),
        card: box(root),
        end: box(end),
        endText: words(end),
        heading: box(heading),
        headingText: words(heading),
        kind: part(spanOf(texts.kind)),
        rem: Number.parseFloat(getComputedStyle(document.documentElement).fontSize),
        row: box(row),
        time: part(root.querySelector("time")),
        viewport: window.innerWidth,
      };
    },
    { author, kind: DECISION_KIND_WORDS.agent }
  );
}

function widthOf(box: Box): number {
  return box.right - box.left;
}

function px(value: number): number {
  return Math.round(value * 10) / 10;
}

/** Whether two boxes share more than 0.5 px each way. */
function overlaps(one: Box, two: Box): boolean {
  return (
    Math.min(one.right, two.right) - Math.max(one.left, two.left) > 0.5 &&
    Math.min(one.bottom, two.bottom) - Math.max(one.top, two.top) > 0.5
  );
}

function drawnPart(part: Part | null, what: string, said: string): Part {
  if (part === null) throw new Error(`${said}: the card draws no ${what}`);
  return part;
}

/** Holds one read of the first line to the rule at its window width, and answers what it read.
 *  The step is logged before it is judged, so the Job's log holds the step that failed. */
function judge(surface: Surface, window: number, read: FirstLine | { readonly missing: string }) {
  const at = `${surface.row} ${surface.name} window=${window}`;
  if ("missing" in read) throw new Error(`${at}: ${read.missing}`);
  const card = widthOf(read.card);
  const row = widthOf(read.row);
  const heading = widthOf(read.heading);
  const end = widthOf(read.end);
  // Beside or under by the boxes themselves: the row aligns its items to the top, so an end beside
  // the heading starts on its first line and an end under it starts below its last.
  const layout: Layout =
    card < WIDE_CARD ? "narrow" : read.end.top < read.heading.bottom - 1 ? "beside" : "under";
  const step: Step = { card, end, heading, layout, row, viewport: read.viewport, window };
  const numbers = `card=${px(card)} row=${px(row)} heading=${px(heading)} end=${px(end)} case=${layout}`;
  console.log(`${LOG} ${at} ${numbers} end-text=${JSON.stringify(read.endText)}`);
  const said = `${at} (${numbers})`;

  // What decides the step's scope: the seeded decision's card, its first line as the contract
  // above draws it, and the root's font, at which the rule's 32rem and 20rem are 512 and 320 px.
  expect(read.rem, `${said}: the root's font is not 16 px, so 32rem is not 512 px`).toBe(16);
  expect(read.headingText, `${said}: the first line's heading is not the seeded one`).toBe(HEADING);
  const kind = drawnPart(read.kind, `kind "${DECISION_KIND_WORDS.agent}"`, said);
  const time = drawnPart(read.time, "time", said);
  const author =
    surface.author === undefined
      ? undefined
      : drawnPart(read.author, `author "${surface.author}"`, said);
  expect(kind.inEnd, `${said}: the kind stands outside the end`).toBe(true);
  expect(time.inEnd, `${said}: the time stands outside the end`).toBe(true);
  expect(author?.inEnd ?? true, `${said}: the author stands outside the end`).toBe(true);
  expect(
    Math.abs(row - (card - BULLET_COLUMN)),
    `${said}: the row is not the card less its ${BULLET_COLUMN} px bullet column`
  ).toBeLessThanOrEqual(1);

  if (layout === "beside") {
    expect(
      heading,
      `${said}: beside the end the heading keeps less than 20rem`
    ).toBeGreaterThanOrEqual(HEADING_FLOOR - 0.5);
    expect(
      Math.abs(read.end.top - read.heading.top),
      `${said}: beside the heading the end does not stand on its first line`
    ).toBeLessThanOrEqual(1);
    expect(
      read.end.left,
      `${said}: the end starts left of the heading's right edge`
    ).toBeGreaterThanOrEqual(read.heading.right - 1);
  } else {
    // Under the heading from 32rem of card, and under 32rem: the same three facts.
    expect(
      Math.abs(heading - row),
      `${said}: the heading does not take the whole row`
    ).toBeLessThanOrEqual(1);
    expect(
      read.end.top,
      `${said}: the end does not stand under the heading`
    ).toBeGreaterThanOrEqual(read.heading.bottom - 1);
    expect(
      Math.abs(read.end.left - read.heading.left),
      `${said}: the end does not start at the heading's left edge`
    ).toBeLessThanOrEqual(1);
  }
  if (layout === "under") {
    expect(read.end.right, `${said}: the end runs past the row's right edge`).toBeLessThanOrEqual(
      read.row.right + 1
    );
  }

  const parts: [string, Box][] = [
    ["heading", read.heading],
    ["kind", kind.box],
    ...(author === undefined ? [] : [["author", author.box] as [string, Box]]),
    ["time", time.box],
  ];
  const overlapping = parts.flatMap(([name, box], index) =>
    parts
      .slice(index + 1)
      .filter(([, other]) => overlaps(box, other))
      .map(([other]) => `${name} and ${other}`)
  );
  expect(overlapping, `${said}: parts of the first line stand over each other`).toEqual([]);
  for (const [name, part] of [
    ["kind", kind],
    ["time", time],
  ] as const) {
    expect(
      widthOf(part.box) > 0 && part.box.bottom - part.box.top > 0,
      `${said}: the ${name} has no box`
    ).toBe(true);
    expect(
      part.scrollWidth,
      `${said}: the ${name}'s words are cut (client width ${part.clientWidth})`
    ).toBeLessThanOrEqual(part.clientWidth + 1);
    expect(
      part.box.left >= read.row.left - 1 && part.box.right <= read.row.right + 1,
      `${said}: the ${name} (${px(part.box.left)} to ${px(part.box.right)}) runs out of the row`
    ).toBe(true);
    expect(
      part.box.left >= -1 && part.box.right <= read.viewport + 1,
      `${said}: the ${name} (${px(part.box.left)} to ${px(part.box.right)}) runs out of the window`
    ).toBe(true);
  }
  return step;
}

/** The card's first line at the window's width now, read once the page has settled on it: a
 *  resize reaches React's effects - the margin's switch between its column and its sheet, a
 *  measure the page takes again - a frame or more after the window changed, so two reads a poll
 *  apart must agree. */
async function measure(surface: Surface, window: number): Promise<Step> {
  const at = `${surface.row} ${surface.name} window=${window}`;
  await expect(surface.card, `${at}: the card is not drawn`).toBeVisible();
  const read = await settledValue(`${at}: the card's first line`, () =>
    readFirstLine(surface.card, surface.author)
  );
  return judge(surface, window, read);
}

/** The window at `width`, the surface made ready there, and its card read. The page is not
 *  loaded again: a resize is what the card's own box answers. */
async function stepAt(page: Page, surface: Surface, width: number): Promise<Step> {
  await page.setViewportSize(viewportAt(width));
  await surface.prepare?.(width);
  return measure(surface, width);
}

/** Every width of `SWEEP`, in order, and the widths at which the card was 512 px or wider, which
 *  the row records and must hold one of: a sweep that never reached a wide card read nothing of
 *  the rule. */
async function sweep(page: Page, surface: Surface): Promise<readonly Step[]> {
  const steps: Step[] = [];
  for (const width of SWEEP) steps.push(await stepAt(page, surface, width));
  const wide = steps.filter((step) => step.layout !== "narrow").map((step) => step.window);
  test.info().annotations.push({ type: "card-512-or-wider", description: wide.join(",") });
  console.log(`${LOG} ${surface.row} ${surface.name} card-512-or-wider=${wide.join(",")}`);
  expect(
    wide,
    `${surface.row} ${surface.name}: no window width gave the card ${WIDE_CARD} px or more, ` +
      `so the sweep read nothing of the rule; window:card ${steps.map((step) => `${step.window}:${px(step.card)}`).join(", ")}`
  ).not.toEqual([]);
  return steps;
}

/** The step whose heading row is `target` px (±1). The row is a function of the window, so it is
 *  found between two swept widths whose rows stand either side of `target`, by halving the
 *  window widths between them. */
async function stepAtRow(
  page: Page,
  surface: Surface,
  swept: readonly Step[],
  target: number
): Promise<Step> {
  const seen = swept.map((step) => `${step.window}:${px(step.row)}`);
  const near = (step: Step) => Math.abs(step.row - target) <= 1;
  const side = (step: Step) => Math.sign(step.row - target);
  const hit = swept.find(near);
  if (hit !== undefined) return hit;
  expect(
    Math.max(...swept.map((step) => step.row)),
    `${surface.row} ${surface.name}: no swept row reaches ${target} px; window:row ${seen.join(", ")}`
  ).toBeGreaterThanOrEqual(target);
  for (let index = 1; index < swept.length; index += 1) {
    let low = swept[index - 1];
    let high = swept[index];
    if (side(low) === side(high)) continue;
    while (high.window - low.window > 1) {
      const middle = await stepAt(page, surface, Math.floor((low.window + high.window) / 2));
      seen.push(`${middle.window}:${px(middle.row)}`);
      if (near(middle)) return middle;
      if (side(middle) === side(low)) low = middle;
      else high = middle;
    }
  }
  throw new Error(
    `${surface.row} ${surface.name}: no window width between two swept widths whose rows stand ` +
      `either side of ${target} px gives a row of ${target} px (±1); window:row ${seen.join(", ")}`
  );
}

/** Today's Dashboard of the seeded issue, and the decision's card in its list of what waits. */
async function dashboardToday(page: Page, seeded: Seeded): Promise<Locator> {
  await page.goto(`/issues/${seeded.key}/dashboard`);
  const panel = page.locator("#issue-dashboard-panel");
  await expect(panel, "today's page draws no Dashboard panel").toBeVisible();
  await expect(page.locator("[data-issue-page]"), "the page is not today's").toHaveCount(0);
  return decisionOnDashboard(panel, seeded);
}

async function decisionOnDashboard(root: Locator, seeded: Seeded): Promise<Locator> {
  const card = itemOf(waitingOf(root), { id: seeded.id, kind: "decision" }).locator(CARD);
  const end = card.locator("h3 + p");
  await expect(
    end,
    `the decision card's end does not name the kind "${DECISION_KIND_WORDS.agent}"`
  ).toContainText(DECISION_KIND_WORDS.agent);
  await expect(
    end,
    `the decision card's end does not name the seed's author "${seeded.author}"`
  ).toContainText(seeded.author);
  return card;
}

/** The margin reads its widest in its own render, which a resize of the window does not cause,
 *  so a first press renders it again at the window's width before `aria-valuenow` and
 *  `aria-valuemax` are read. */
async function widenMargin(page: Page, at: string): Promise<void> {
  const handle = marginResizeHandle(page);
  await expect(handle, `${at}: the margin draws no Resize margin separator`).toBeVisible();
  await handle.press("ArrowLeft");
  const { max, now } = await settledValue(`${at}: the margin's width`, () =>
    handle.evaluate((separator) => ({
      max: Number(separator.getAttribute("aria-valuemax")),
      now: Number(separator.getAttribute("aria-valuenow")),
    }))
  );
  const presses = Math.ceil((max - now) / MARGIN_WIDTH_STEP);
  let width = now;
  for (let press = 0; press < presses; press += 1) {
    await handle.press("ArrowLeft");
    width = Math.min(width + MARGIN_WIDTH_STEP, max);
    await expect(
      handle,
      `${at}: ArrowLeft left the margin short of ${width} px on its way to ${max} px`
    ).toHaveAttribute("aria-valuenow", String(width));
  }
  await expect(handle, `${at}: the margin's widest moved while it widened`).toHaveAttribute(
    "aria-valuemax",
    String(max)
  );
}

/** Opens the comments margin's sheet, under 1280 px, unless it is open: the page has settled on
 *  one of the two before the branch. */
async function openReviewPanel(page: Page, at: string): Promise<void> {
  const sheet = page.getByTestId("margin-sheet");
  const toggle = sheet.getByRole("button", { name: /Open review panel/ });
  const state = await settledState(`${at}: the review panel`, [
    ["open", sheet.and(page.locator('[data-expanded="true"]'))],
    ["shut", toggle],
  ]);
  if (state === "open") return;
  await toggle.click();
  await expect(sheet, `${at}: the review panel did not open`).toHaveAttribute(
    "data-expanded",
    "true"
  );
}

// Each width must give the heading 20rem beside the end, or the whole row with the end under it,
// on today's Dashboard and on the new page's.
// SLOW(>=2s): seed a decision the server indexes, then read Dashboard at 26 widths on two pages.
test("on Dashboard the decision card's heading keeps 20rem beside its end, or takes the row", async ({
  page,
}) => {
  const seeded = await seed();
  await test.step("today's page", async () => {
    await page.setViewportSize(viewportAt(SWEEP[0]));
    const card = await dashboardToday(page, seeded);
    await sweep(page, { author: seeded.author, card, name: "dashboard-today", row: "dashboard" });
  });
  await test.step("the new issue page", async () => {
    await withIssuePage(page.context(), READER);
    await page.setViewportSize(viewportAt(SWEEP[0]));
    await gotoIssue(page, presetPath(seeded.key, "dashboard"));
    const root = issuePage(page);
    await expect(waitingOf(root), "the new page draws no Dashboard").toBeVisible();
    const card = await decisionOnDashboard(root, seeded);
    await sweep(page, { author: seeded.author, card, name: "dashboard-new", row: "dashboard" });
  });
});

// The Decisions tab draws no author, so its end is the kind and the time alone: at a 640 px row
// the heading keeps 20rem beside it, and the end must not wrap there. The tab's column is not
// capped: it is the window less the shell's padding under 1280 px, and what the sidebar and the
// margin leave from there, so some window width gives a 640 px row.
// SLOW(>=2s): seed a decision the server indexes, then read the tab at 26 widths and halve to 640.
test("on today's Decisions tab the decision card's heading and end share one line at a 640 px row", async ({
  page,
}) => {
  const seeded = await seed();
  await page.setViewportSize(viewportAt(SWEEP[0]));
  await page.goto(`/issues/${seeded.key}/decisions`);
  const panel = page.locator("#issue-decisions-panel");
  await expect(panel, "today's page draws no Decisions panel").toBeVisible();
  const surface: Surface = {
    author: undefined,
    card: panel.locator(`[data-decision="${seeded.id}"]`).locator(CARD),
    name: "decisions-tab",
    row: "decisions-tab",
  };
  const steps = await sweep(page, surface);
  const shared = await stepAtRow(page, surface, steps, SHARED_LINE_ROW);
  expect(
    shared.layout,
    `${surface.row} ${surface.name} window=${shared.window} (card=${px(shared.card)} row=${px(shared.row)} heading=${px(shared.heading)} end=${px(shared.end)} case=${shared.layout}): the heading and the end do not share one line at a ${SHARED_LINE_ROW} px row`
  ).toBe("beside");
});

// The comments margin is the card's narrowest surface at its default 384 px; widened to its
// widest, 60 % of the window, it gives the card more than 512 px from 1280 px up, and its sheet
// under 1280 px gives the card the window less its padding.
// SLOW(>=2s): seed a decision the server indexes, then widen the margin and read it at 26 widths.
test("in today's comments margin the decision card's heading keeps 20rem beside its end, or takes the row", async ({
  page,
}) => {
  const seeded = await seed();
  await page.setViewportSize(viewportAt(SWEEP[0]));
  await page.goto(`/issues/${seeded.key}/spec`);
  const margin = page.getByTestId("margin-sheet");
  const row = "margin";
  const name = "comments-margin";
  await sweep(page, {
    author: undefined,
    // A decision is drawn beside each statement it shapes; this one shapes one.
    card: margin
      .getByRole("article", { exact: true, name: `Decision: ${HEADING}` })
      .first()
      .locator(CARD),
    name,
    prepare: (width) =>
      width >= COMPACT_VIEWPORT_WIDTH
        ? widenMargin(page, `${row} ${name} window=${width}`)
        : openReviewPanel(page, `${row} ${name} window=${width}`),
    row,
  });
});

// A phone's card is under 32rem, where the heading stands on a line of its own and
// the end under it from its left edge, each part of the end whole. WebKit, the engine iOS Safari
// lays the card out in, runs it too (`webkit-iphone`).
// SLOW(>=2s): seed a decision the server indexes, then load Dashboard, which waits on every read.
test("on a phone the decision card on Dashboard keeps the heading on its own line and the end under it @phone @phone-only", async ({
  page,
}) => {
  const seeded = await seed();
  expect(page.viewportSize()?.width, "the phone row runs at its project's own width").toBe(
    PHONE_WIDTH
  );
  const card = await dashboardToday(page, seeded);
  const step = await measure(
    { author: seeded.author, card, name: "dashboard-phone", row: "phone" },
    PHONE_WIDTH
  );
  expect(step.viewport, "the page reads a window that is not the phone's").toBe(PHONE_WIDTH);
  expect(
    step.layout,
    `phone dashboard-phone window=${PHONE_WIDTH} (card=${px(step.card)}): the card is not under ${WIDE_CARD} px`
  ).toBe("narrow");
});

// =============================================================================================
// Which read the card takes its values from
// =============================================================================================

/** The decision the reader keeps, which settles the question she answered (`from_ask`), and the
 *  decision that waits for her review: each a `decision` block of the spec, written as `WRITER`
 *  and tied to the one statement. */
const TREE_KEPT = {
  heading: "Read every decision from the tree",
  id: "d-tree-kept",
  words: "Chosen so each card reads one query of the issue's tree.",
} as const;
const TREE_WAITING = {
  heading: "Name who decided on each card",
  id: "d-tree-waiting",
  words: "Chosen so a reader sees whose decision waits on them.",
} as const;

/** The question the kept decision settles, and the answer the store holds for it. */
const TREE_QUESTION = "Which read does a decision card take its values from?";
const STORED_ANSWER = "The answer as the store holds it.";

/** What the row's answer of the tree's Decisions view holds in place of the store's: who decided
 *  both decisions, a session no write of the row names; each decision's level of uncertainty and
 *  its reason, of which the store holds none; who kept the kept one; and the person's answer. No
 *  other read of the issue holds any of them. */
const FROM_TREE = {
  answer: "The answer as the tree's Decisions view gives it.",
  decider: { id: "tree-view-decider", title: "Decider named by the tree's Decisions view" },
  keeper: "tree-view-keeper",
  kept: {
    reason: "The kept decision's reason, as the tree's Decisions view gives it.",
    uncertainty: "high",
  },
  waiting: {
    reason: "The waiting decision's reason, as the tree's Decisions view gives it.",
    uncertainty: "medium",
  },
} as const;

interface TreeSeeded {
  /** The question the kept decision settles, which the reader answered. */
  readonly ask: string;
  readonly key: string;
}

/** An issue of its own whose spec holds the one statement: a question `WRITER` asks and the
 *  reader answers, `TREE_KEPT`, which settles it and which the reader keeps, and `TREE_WAITING`,
 *  which waits for her review and so stands on Dashboard. The seed waits until the server reads
 *  both decisions with their ties and the kept one as kept. */
async function seedTreeDecisions(): Promise<TreeSeeded> {
  const holds = thisMain();
  await createProject({ key: PROJECT, name: "Decision card first line" });
  const issue = await createIssue({
    project: PROJECT,
    spec: `:::requirement{#r1}\n${STATEMENT}\n:::\n`,
    title: "The card reads the tree's Decisions view",
  });
  const spec = issue.primary_artifact_id ?? "";
  const shaped = specBlockRef(issue.key, "r1");
  const ask = await createAsk(issue.key, { question: TREE_QUESTION }, WRITER);
  await answerAsk(ask.id, { expected_edited_at: null, selected: [], text: STORED_ANSWER });
  await editArtifact(
    spec,
    {
      ops: [
        {
          after: "end",
          markdown: [
            `:::decision{#${TREE_KEPT.id} shaped="${shaped}" from_ask="dispatch://${issue.key}/ask/${ask.id}"}`,
            `### ${TREE_KEPT.heading}`,
            "",
            `${TREE_KEPT.words} Shapes ${shaped}.`,
            ":::",
          ].join("\n"),
          op: "insert",
        },
      ],
    },
    WRITER
  );
  await writeDecision(
    issue.key,
    { spec },
    holds,
    { ...TREE_WAITING, shaped, words: `${TREE_WAITING.words} Shapes ${shaped}.` },
    WRITER
  );
  const written = await awaitDecisions(issue.key, holds, "both decisions with their ties", (read) =>
    [TREE_KEPT.id, TREE_WAITING.id].every((id) => read.some((decision) => decision.id === id))
  );
  const kept = written.find((decision) => decision.id === TREE_KEPT.id);
  await keepDecision(spec, TREE_KEPT.id, kept?.textSha256 ?? "");
  await awaitDecisions(issue.key, holds, "the first decision kept", (read) =>
    read.some((decision) => decision.id === TREE_KEPT.id && decision.kept && !decision.waiting)
  );
  return { ask: ask.id, key: issue.key };
}

/** The session `FROM_TREE` names as the decider, as a tree read answers a context node. */
const TREE_DECIDER: IssueTreeNode = {
  attributes: {},
  author: [],
  id: FROM_TREE.decider.id,
  kind: "session",
  made_at: null,
  parent: null,
  rank: null,
  role: "context",
  state: "live",
  supertag: "session",
  text: "",
  title: FROM_TREE.decider.title,
  visibility: "project",
};

/** `read`, the server's answer of the tree's Decisions view, with `FROM_TREE`'s values in place of
 *  the store's: the two decisions decided by `TREE_DECIDER` through their `decided_by` tuples, each
 *  one's level and reason, the kept one's keeper, and the answer of the question `ask`, without
 *  the server's reading of the stored answer, so the card draws the words given here. */
function withTreeValues(read: IssueTreeRead, ask: string): IssueTreeRead {
  const ours = new Set<string | undefined>([TREE_KEPT.id, TREE_WAITING.id]);
  const given = read.nodes ?? [];
  const decisions = given.filter((node) => node.decision !== undefined && ours.has(node.block_id));
  const decided = new Set(decisions.map((node) => `${node.kind}:${node.id}`));
  const nodes = given.map((node): IssueTreeNode => {
    if (node.kind === "ask" && node.id === ask && node.ask !== undefined) {
      const { answer_tree: _, ...asked } = node.ask;
      return { ...node, ask: { ...asked, answer: FROM_TREE.answer } };
    }
    if (node.decision === undefined || !ours.has(node.block_id)) return node;
    const own = node.block_id === TREE_KEPT.id ? FROM_TREE.kept : FROM_TREE.waiting;
    const kept = node.decision.kept;
    return {
      ...node,
      decision: {
        ...node.decision,
        kept: kept === null ? null : { ...kept, kept_by: FROM_TREE.keeper },
        uncertainty: own.uncertainty,
        uncertainty_reason: own.reason,
      },
    };
  });
  const tuples = [
    ...(read.tuples ?? []).filter(
      (tuple) => tuple.kind !== "decided_by" || !decided.has(`${tuple.from.kind}:${tuple.from.id}`)
    ),
    ...decisions.map((node) => ({
      from: { id: node.id, kind: node.kind },
      kind: "decided_by",
      to: { id: TREE_DECIDER.id, kind: TREE_DECIDER.kind },
    })),
  ];
  return { ...read, nodes: [...nodes, TREE_DECIDER], tuples };
}

/** Answers every read of the tree's Decisions view of `seeded`'s issue with `withTreeValues` of
 *  the server's own answer. The read goes to the server with no validator, so the server answers
 *  it whole, and the answer comes back with none and without the transport headers of the body
 *  the server compressed (`strip-trees.ts`), so the browser keeps no copy to ask after. */
async function answerTreeDecisions(page: Page, seeded: TreeSeeded): Promise<void> {
  await page.route(
    (url) =>
      url.pathname === `/api/v1/issues/${seeded.key}/tree` &&
      url.searchParams.get("view") === "decisions",
    async (route) => {
      const sent = { ...(await route.request().allHeaders()) };
      delete sent["if-none-match"];
      delete sent["if-modified-since"];
      const response = await route.fetch({ headers: sent });
      const read: IssueTreeRead = await response.json();
      const headers: Record<string, string> = {
        ...response.headers(),
        "cache-control": "no-store",
      };
      for (const name of ["content-encoding", "content-length", "etag", "last-modified"]) {
        delete headers[name];
      }
      await route.fulfill({
        body: JSON.stringify(withTreeValues(read, seeded.ask)),
        headers,
        status: response.status(),
      });
    }
  );
}

/** The reads of the issue's decisions among the GETs `traffic` holds: the old Decisions read, and
 *  the tree's Decisions view, each by the address it was sent to. */
function decisionReads(
  traffic: ApiRequests,
  key: string
): { readonly old: readonly string[]; readonly tree: readonly string[] } {
  const sent = traffic.requests
    .filter(({ method }) => method === "GET")
    .map(({ path }) => ({ path, url: new URL(path, "http://decision-card.test") }));
  const tree = `/api/v1/issues/${key}/tree`;
  return {
    old: sent
      .filter(({ url }) => url.pathname === `/api/v1/issues/${key}/decisions`)
      .map(({ path }) => path),
    tree: sent
      .filter(({ url }) => url.pathname === tree && url.searchParams.get("view") === "decisions")
      .map(({ path }) => path),
  };
}

// The card takes its values from the tree's Decisions view, `GET /api/v1/issues/{key}/tree?view=
// decisions` (R8 of dispatch://INFRA-1253's spec), and the old Decisions read supplies none: the
// row answers that view with the server's own answer holding values no other read of the issue
// holds (`FROM_TREE`), and reads each of them on the card that draws it. Today's Decisions tab
// draws the kept decision and the question it settles under "Your decisions", with its author
// line off: the keeper, "Unsure" for a high level, the reason, and the person's answer. Dashboard
// draws the author line, on the decision of the same decider that waits for the reader's review:
// the decider and the level as the read holds it, beside the reason.
// SLOW(>=2s): seed two decisions the server indexes, an answer and a Keep, then load today's
// Decisions tab and Dashboard, each until the page is quiet.
test("the decision card reads the tree's Decisions view", async ({ page }) => {
  const seeded = await seedTreeDecisions();
  const traffic = watchApiRequests(page);
  await answerTreeDecisions(page, seeded);
  await page.setViewportSize(viewportAt(1440));

  await page.goto(`/issues/${seeded.key}/decisions`);
  const panel = page.locator("#issue-decisions-panel");
  await expect(panel, "today's page draws no Decisions panel").toBeVisible();
  const kept = panel.locator(`[data-decision="${TREE_KEPT.id}"]`).locator(CARD);
  await expect(
    kept.locator("[data-decision-state]"),
    "the kept decision's card names no keeper the tree's Decisions view gives"
  ).toHaveText(`${DECISION_STATE_WORDS.kept_by} ${FROM_TREE.keeper}`);
  await expect(
    kept.locator("[data-decision-level] > span"),
    "the kept decision's card draws no level and reason the tree's Decisions view gives"
  ).toHaveText([DECISION_LINE_WORDS.unsure, FROM_TREE.kept.reason]);
  await expect(
    kept.getByRole("link", { exact: true, name: DECISION_LINK_WORDS.the_ask }),
    "the kept decision's card links no question it settles"
  ).toHaveAttribute("href", new RegExp(literal(seeded.ask)));
  const answered = panel.locator(`[data-decision="${seeded.ask}"]`).locator(CARD);
  await expect(
    answered.locator("[data-decision-text]"),
    "the answered question's card draws no answer the tree's Decisions view gives"
  ).toContainText(FROM_TREE.answer);
  await expect(answered.locator("[data-decision-text]")).not.toContainText(STORED_ANSWER);
  await expectLoadSettled(traffic);
  const tab = decisionReads(traffic, seeded.key);
  expect(tab.old, "today's Decisions tab read the old Decisions read").toEqual([]);
  expect(tab.tree, "today's Decisions tab never read the tree's Decisions view").not.toEqual([]);

  traffic.reset();
  await page.goto(`/issues/${seeded.key}/dashboard`);
  const waiting = itemOf(waitingOf(page.locator("#issue-dashboard-panel")), {
    id: TREE_WAITING.id,
    kind: "decision",
  }).locator(CARD);
  await expect(
    waiting.locator("h3 + p"),
    "the waiting decision's card on Dashboard names no decider the tree's Decisions view gives"
  ).toContainText(FROM_TREE.decider.title);
  await expect(
    waiting.locator("[data-decision-level] > span"),
    "the waiting decision's card on Dashboard draws no level and reason the tree's Decisions view gives"
  ).toHaveText([FROM_TREE.waiting.uncertainty, FROM_TREE.waiting.reason]);
  await expectLoadSettled(traffic);
  const dashboard = decisionReads(traffic, seeded.key);
  expect(dashboard.old, "Dashboard read the old Decisions read").toEqual([]);
  expect(dashboard.tree, "Dashboard never read the tree's Decisions view").not.toEqual([]);
});
