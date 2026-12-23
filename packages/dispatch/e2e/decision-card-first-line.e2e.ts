/** @stack real
 *  The decision card's first line, read across the window's widths on each surface that draws an
 *  agent's decision: from 32rem of card the heading stands beside the end
 *  (the kind, the author where the surface draws one, and the time) only where it keeps 20rem,
 *  and otherwise takes the whole row with the end on the next line from its left edge; under
 *  32rem the heading stands on its own line and the end under it. These
 *  rows need the real server: the decision's tie to the statement it shapes is the server's to
 *  index (`awaitDecisions` waits for it), and Dashboard draws the decision only because the
 *  server reads it as waiting on the reader's review, as the Decisions tab and the comments margin
 *  draw it from the server's decisions read. */

import {
  DECISION_KIND_WORDS,
  DECISION_LINE_WORDS,
} from "../web/src/features/decision-card/decision-card-words";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { MARGIN_WIDTH_STEP } from "../web/src/features/margin/margin-width";
import { createIssue, createProject } from "./api";
import { awaitDecisions, READER, writeDecision } from "./dashboard-seed";
import { itemOf, mainOfThisRun, waitingOf } from "./dashboard-support";
import { COMPACT_VIEWPORT_WIDTH } from "./inbox-threads";
import { specBlockRef } from "./issue-layout-seed-text";
import { gotoIssue, issuePage, marginResizeHandle, viewportAt } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { settledState, settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";

const CARD = "[data-decision-card]";
const LOG = "decision-card-first-line";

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

const WIDE_CARD = 512;
const HEADING_FLOOR = 320;
const BULLET_COLUMN = 26;
const SHARED_LINE_ROW = 640;
const PHONE_WIDTH = 390;

const SWEEP: readonly number[] = [
  ...Array.from({ length: Math.floor((1912 - 360) / 64) + 1 }, (_, index) => 360 + index * 64),
  1920,
];

const thisMain = mainOfThisRun();
test.use({ signedIn: READER });

interface Seeded {
  readonly author: string;
  readonly id: string;
  readonly key: string;
}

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

interface Surface {
  readonly author: string | undefined;
  readonly card: Locator;
  readonly name: string;
  readonly prepare?: (width: number) => Promise<void>;
  readonly row: string;
}

interface Box {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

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
  readonly rem: number;
  readonly row: Box;
  readonly time: Part | null;
  readonly viewport: number;
}

type Layout = "beside" | "narrow" | "under";

interface Step {
  readonly card: number;
  readonly end: number;
  readonly heading: number;
  readonly layout: Layout;
  readonly row: number;
  readonly viewport: number;
  readonly window: number;
}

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

function judge(surface: Surface, window: number, read: FirstLine | { readonly missing: string }) {
  const at = `${surface.row} ${surface.name} window=${window}`;
  if ("missing" in read) throw new Error(`${at}: ${read.missing}`);
  const card = widthOf(read.card);
  const row = widthOf(read.row);
  const heading = widthOf(read.heading);
  const end = widthOf(read.end);
  const layout: Layout =
    card < WIDE_CARD ? "narrow" : read.end.top < read.heading.bottom - 1 ? "beside" : "under";
  const step: Step = { card, end, heading, layout, row, viewport: read.viewport, window };
  const numbers = `card=${px(card)} row=${px(row)} heading=${px(heading)} end=${px(end)} case=${layout}`;
  console.log(`${LOG} ${at} ${numbers} end-text=${JSON.stringify(read.endText)}`);
  const said = `${at} (${numbers})`;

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

async function measure(surface: Surface, window: number): Promise<Step> {
  const at = `${surface.row} ${surface.name} window=${window}`;
  await expect(surface.card, `${at}: the card is not drawn`).toBeVisible();
  const read = await settledValue(`${at}: the card's first line`, () =>
    readFirstLine(surface.card, surface.author)
  );
  return judge(surface, window, read);
}

async function stepAt(page: Page, surface: Surface, width: number): Promise<Step> {
  await page.setViewportSize(viewportAt(width));
  await surface.prepare?.(width);
  return measure(surface, width);
}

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
