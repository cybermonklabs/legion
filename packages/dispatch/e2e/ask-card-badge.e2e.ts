/** @stack real The stand-in holds its answer while the badge is read; the server refuses a
 *  rewrite that changes an option's label and applies one that keeps it. The page follows the
 *  rewrite's quiet events over the live socket; a decision block's card is drawn inside the
 *  live document, and the thread record is the new issue page's. */

import { mintAgentToken } from "./api";
import {
  askNow,
  badgeOf,
  type Hand,
  ISSUE_PAGE_SURFACES,
  keptRewrite,
  OPTIONS,
  openSurface,
  PICTURE_URL,
  pressMenuItem,
  QUESTION,
  REWRITTEN,
  rewriteRule,
  SURFACES,
  type Surface,
  type SurfaceScreen,
  seedProject,
  seedSurface,
} from "./ask-card";
import { setDefaultFont } from "./default-font";
import { setModelRules } from "./fake-model-helpers";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { isPhone } from "./reading-pane";
import { expect, type Page, type TestInfo, test } from "./test";
import { asUser } from "./users";

/**
 * The rewrite badge follows the time in the shared byline, above the question on every surface,
 * including a decision block's hosted byline. Read before rewriting, while rewriting, after
 * failure, with the badge wrapper hidden and restored, on retry, rewritten, original and back.
 * Every reading retains the question, body text, options, answer box, Answer, kind/state and
 * the header menu that holds Copy reference. The block supplies its own kind and frame header.
 *
 * Keep every geometry comparison within 0.5 px: the byline's height, the question's top and all
 * recorded boxes, including the whole NoTooltips name and time. The badge stays inside the
 * byline's height, after the time and around its vertical middle. The reading-pane fixture at
 * exactly 32rem keeps its fitting byline on one line; the shared frame's kind/state/menu are
 * read separately above it, not forced into that byline.
 */

/** How long the stand-in holds each answer, so the badge is read while it says Rewriting…. */
const HOLD_MS = 3_000;

/** How far two readings of one box may differ, in px. */
const SLACK = 0.5;

/** The words of the question's body the rows read, under its first line: the words before the
 *  run's link on the line `fixtureQuestion` writes for it, which are text on every surface
 *  whether or not the link is drawn as one. */
const BODY_WORDS = "The run that found it:";

/** Each shared byline/body part, required once in every frame, including a hosted block. */
const PARTS = {
  "Answer button": "[data-ask-action]",
  "answer box": "textarea[data-ask-answer]",
  "relative time": "[data-ask-byline] time",
  "top row": "[data-ask-byline]",
  "who asked": "[data-ask-byline] [data-ask-asker-name]",
} as const;

/** The shared head supplies kind, urgency/state and the menu holding Copy reference.
 * A hosted block supplies its state and menu from its own header; it draws no card-kind label.
 * Absence is recorded and checked against that exact surface contract before every sequence. */
const OPTIONAL_PARTS = {
  "header menu": "[data-ask-more]",
  kind: "[data-ask-card-head] [data-ask-kind]",
  "state label":
    "[data-ask-card-head] [data-ask-urgency], [data-ask-card-head] [data-ask-state], [data-ask-header] [data-ask-state-label]",
} as const;

/** A box as the page draws it, in px from the frame's top-left corner: a scroll of what holds
 *  the card - the page, the drawer, the reading view, the margin's sheet - moves the frame and
 *  every part in it together, and so changes no box. */
interface Box {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

/** The numbers of a box a comparison leaves out, by part. */
type Exempt = Readonly<Record<string, readonly (keyof Box)[]>>;

/** The numbers a comparison of Rewriting… or Rewrite failed with the card before Rewrite leaves
 *  out, outside `NoTooltips`, where the badge is wider than the room free on its line before
 *  Rewrite: the asker's name may give up width to the badge, and the time moves left with it.
 *  Who asked keeps its left edge, its top and its height; the time its top and its size. */
const ROOMLESS_BADGE_EXEMPT: Exempt = { "relative time": ["x"], "who asked": ["width"] };

/** One reading of a card: the badge's state (`data-ask-rewrite`), box and the width it takes on
 *  its line (its layout wrapper's, margins included), null where no badge is drawn; each drawn
 *  part's box by its name; the optional parts not drawn; the ask body's width, and whether it is
 *  narrower than 32rem at the page's root font size, which the header's own container rule
 *  reads; the room free on the metadata line after the time (`readCard`); and each part a
 *  selector did not find once. */
interface Reading {
  readonly absent: readonly string[];
  readonly badge: {
    readonly box: Box;
    readonly need: number;
    readonly state: string | null;
  } | null;
  readonly body: { readonly narrow: boolean; readonly width: number };
  readonly faults: readonly string[];
  readonly parts: Readonly<Record<string, Box>>;
  readonly room: number;
}

/** The question's own element in the frame: a decision block's text, except while the card
 *  draws the original wording in place of it, and the card's question everywhere else. */
function questionSelector(surface: Surface, original: boolean): string {
  return surface === "decision block" && !original
    ? ":scope > [data-proof-block-content]"
    : "[data-ask-question]";
}

/** Reads every part of `hand`'s card in one pass of the page, so no frame is drawn between two
 *  of its boxes. */
function readCard(hand: Hand, question: string, pictureExpected: boolean): Promise<Reading> {
  return hand.frame.evaluate(
    (frame, { body, optional, options, parts, picture, pictureExpected, question, slack }) => {
      const origin = frame.getBoundingClientRect();
      const boxOf = (rect: DOMRect): Box => ({
        height: rect.height,
        width: rect.width,
        x: rect.left - origin.left,
        y: rect.top - origin.top,
      });
      const drawn = (element: Element) => {
        const rect = element.getBoundingClientRect();
        return (
          rect.width > 0 && rect.height > 0 && getComputedStyle(element).visibility !== "hidden"
        );
      };
      const found: Record<string, Box> = {};
      const faults: string[] = [];
      const one = (name: string, selector: string) => {
        const all = frame.querySelectorAll(selector);
        const element = all.item(0);
        if (all.length !== 1 || element === null) {
          faults.push(`${all.length} elements match the ${name}'s ${selector}`);
          return undefined;
        }
        if (!drawn(element)) {
          faults.push(`the ${name} (${selector}) is not visible`);
          return undefined;
        }
        found[name] = boxOf(element.getBoundingClientRect());
        return element;
      };
      const elements: Record<string, Element> = {};
      for (const [name, selector] of Object.entries(parts)) {
        const element = one(name, selector);
        if (element !== undefined) elements[name] = element;
      }
      // The room free on the metadata line after the time: up to the top row's content edge,
      // or to a box standing beside the line on its right - the float that reserves the label
      // and copy room from 32rem where the kind leads (`AskHeader`'s `LED`), less its own
      // margin, or the label and copy group in the top row's own flow where nothing leads
      // (`UNLED`), less the row's column gap. The label drawn over the reserved room is
      // positioned, the kind floats at the line's left, and under 32rem the label stands on the
      // row above, so none of them bounds the line.
      const end = elements["top row"];
      const time = elements["relative time"];
      let room = Number.NaN;
      if (end !== undefined && time !== undefined) {
        const line = time.getBoundingClientRect();
        const after = line.right;
        const endStyle = getComputedStyle(end);
        let edge =
          end.getBoundingClientRect().right -
          Number.parseFloat(endStyle.paddingRight) -
          Number.parseFloat(endStyle.borderRightWidth);
        for (const element of end.querySelectorAll("*")) {
          const box = element.getBoundingClientRect();
          const beside =
            box.left >= after - slack &&
            box.top < line.bottom - slack &&
            line.top < box.bottom - slack;
          if (!beside) continue;
          const style = getComputedStyle(element);
          if (style.float !== "none") {
            edge = Math.min(edge, box.left - Number.parseFloat(style.marginLeft));
          } else if (
            element.parentElement === end &&
            style.position !== "absolute" &&
            style.position !== "fixed"
          ) {
            edge = Math.min(edge, box.left - (Number.parseFloat(endStyle.columnGap) || 0));
          }
        }
        room = edge - after;
      }
      const absent: string[] = [];
      for (const [name, selector] of Object.entries(optional)) {
        const all = frame.querySelectorAll(selector);
        const element = all.item(0);
        if (all.length > 1) {
          faults.push(`${all.length} elements match the ${name}'s ${selector}`);
        } else if (element === null || !drawn(element)) {
          absent.push(name);
        } else {
          found[name] = boxOf(element.getBoundingClientRect());
        }
      }
      // The ask body the header's container rule reads (`@container/ask-body`): the frame
      // itself on the issue page's two views, else the one inside it. Its content box's width
      // against 32rem at the page's own root font size.
      const bodies = frame.matches("[data-ask-body]")
        ? [frame]
        : [...frame.querySelectorAll("[data-ask-body]")];
      const [askBody] = bodies;
      let width = Number.NaN;
      if (bodies.length !== 1 || askBody === undefined) {
        faults.push(`${bodies.length} ask bodies ([data-ask-body]) stand in the frame`);
      } else {
        const style = getComputedStyle(askBody);
        width =
          askBody.getBoundingClientRect().width -
          Number.parseFloat(style.paddingLeft) -
          Number.parseFloat(style.paddingRight) -
          Number.parseFloat(style.borderLeftWidth) -
          Number.parseFloat(style.borderRightWidth);
      }
      const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
      const shown = one("question", question);
      if (shown !== undefined) {
        // Every source image must have loaded pixels before geometry is compared. The editor's
        // source-less separator is not a picture. A block's Original is its ask row's plain
        // text, unlike the document's question, so it draws no fixture picture.
        const images = [...shown.querySelectorAll<HTMLImageElement>("img[src], img[srcset]")];
        const pictures = images.filter((image) => image.getAttribute("src") === picture);
        if (pictures.length !== (pictureExpected ? 1 : 0)) {
          faults.push(
            `${pictures.length} fixture images are drawn, expected ${pictureExpected ? 1 : 0}`
          );
        }
        for (const image of images) {
          if (!image.complete || image.naturalWidth === 0) {
            faults.push(
              `the question's image ${image.currentSrc || image.src} has not loaded successfully`
            );
          }
        }
        // The words' own box, read from the text that holds them: the first text node under the
        // question whose words include them.
        const walker = document.createTreeWalker(shown, NodeFilter.SHOW_TEXT);
        let words: DOMRect | undefined;
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const at = node.textContent?.indexOf(body) ?? -1;
          if (at < 0) continue;
          const range = document.createRange();
          range.setStart(node, at);
          range.setEnd(node, at + body.length);
          words = range.getBoundingClientRect();
          break;
        }
        if (words === undefined || words.width === 0) {
          faults.push(`no text of the question draws "${body}"`);
        } else {
          found["question's body"] = boxOf(words);
        }
      }
      const choices = [...frame.querySelectorAll("[data-ask-option]")];
      if (choices.length !== options || !choices.every(drawn)) {
        faults.push(`${choices.filter(drawn).length} of the ${options} options are drawn`);
      }
      for (const [index, choice] of choices.entries()) {
        found[`option ${index + 1}`] = boxOf(choice.getBoundingClientRect());
      }
      const badges = [...frame.querySelectorAll("[data-ask-rewrite]")];
      if (badges.length > 1) faults.push(`${badges.length} badges are drawn`);
      const [badge] = badges;
      // The width the badge takes on its line: its layout wrapper's, margins included.
      const holder = badge?.parentElement ?? badge;
      const holderStyle = holder === undefined ? undefined : getComputedStyle(holder);
      return {
        absent,
        badge:
          badge === undefined || holder === undefined || holderStyle === undefined || !drawn(badge)
            ? null
            : {
                box: boxOf(badge.getBoundingClientRect()),
                need:
                  holder.getBoundingClientRect().width +
                  Number.parseFloat(holderStyle.marginLeft) +
                  Number.parseFloat(holderStyle.marginRight),
                state: badge.getAttribute("data-ask-rewrite"),
              },
        body: { narrow: width < 32 * rem, width },
        faults,
        parts: found,
        room,
      };
    },
    {
      body: BODY_WORDS,
      optional: OPTIONAL_PARTS,
      options: OPTIONS.length,
      parts: PARTS,
      picture: PICTURE_URL,
      pictureExpected,
      question,
      slack: SLACK,
    }
  );
}

/** How far `one` lies from `other`: the most any of its sides' coordinates and its size differ,
 *  leaving out the numbers `exempt` names. */
function offset(one: Box, other: Box, exempt: readonly (keyof Box)[] = []): number {
  const fields = (["x", "y", "width", "height"] as const).filter(
    (field) => !exempt.includes(field)
  );
  return Math.max(...fields.map((field) => Math.abs(one[field] - other[field])));
}

function shownBox(box: Box | undefined): string {
  if (box === undefined) return "not drawn";
  const px = (value: number) => value.toFixed(1);
  return `x ${px(box.x)}, y ${px(box.y)}, ${px(box.width)} × ${px(box.height)}`;
}

/** Whether two readings draw the same badge and the same parts, each box within `SLACK`. */
function sameReading(one: Reading, other: Reading): boolean {
  const names = Object.keys(one.parts);
  return (
    one.badge?.state === other.badge?.state &&
    (one.badge === null || other.badge === null
      ? one.badge === other.badge
      : offset(one.badge.box, other.badge.box) <= SLACK &&
        Math.abs(one.badge.need - other.badge.need) <= SLACK) &&
    Math.abs(one.room - other.room) <= SLACK &&
    names.length === Object.keys(other.parts).length &&
    names.every((name) => {
      const box = other.parts[name];
      const was = one.parts[name];
      return box !== undefined && was !== undefined && offset(was, box) <= SLACK;
    })
  );
}

/** The card once it stands still: two readings a quarter second apart that agree, with every
 *  part drawn once and the badge in `state` (null where none is drawn, a hidden one included).
 *  The state is read in the same pass as the boxes, so the boxes are the state's. */
async function settledReading(
  hand: Hand,
  question: string,
  state: string | null,
  what: string,
  pictureExpected = true
): Promise<Reading> {
  let last: Reading | undefined;
  let settled: Reading | undefined;
  await expect(async () => {
    const now = await readCard(hand, question, pictureExpected);
    const before = last;
    last = now;
    expect(now.faults, `${what}: every part is drawn, once`).toEqual([]);
    expect(now.badge?.state ?? null, `${what}: the badge's state`).toBe(state);
    expect(
      before !== undefined && sameReading(before, now),
      `${what}: two readings a quarter second apart agree`
    ).toBe(true);
    settled = now;
  }).toPass({ intervals: [250], timeout: 5_000 });
  if (settled === undefined) throw new Error(`${what}: no reading settled`);
  return settled;
}

/** Holds the top row to its height before Rewrite, and the question to its top then unless
 *  `questionTop` is false. */
function expectTopRowKept(
  what: string,
  before: Reading,
  now: Reading,
  { questionTop = true }: { questionTop?: boolean } = {}
): void {
  const row = now.parts["top row"];
  const rowBefore = before.parts["top row"];
  expect
    .soft(
      Math.abs((row?.height ?? Number.NaN) - (rowBefore?.height ?? Number.NaN)),
      `${what}: the top row keeps its height (before Rewrite ${shownBox(rowBefore)}, now ${shownBox(row)})`
    )
    .toBeLessThanOrEqual(SLACK);
  if (!questionTop) return;
  const question = now.parts.question;
  const questionBefore = before.parts.question;
  expect
    .soft(
      Math.abs((question?.y ?? Number.NaN) - (questionBefore?.y ?? Number.NaN)),
      `${what}: the question's top stays where it was (before Rewrite ${shownBox(questionBefore)}, now ${shownBox(question)})`
    )
    .toBeLessThanOrEqual(SLACK);
}

/** Holds the badge to the top row in `now`: inside the row's height, after the time, and around
 *  the time's vertical middle, so on the time's line; the row as tall as `before`, and the
 *  question's top where it was. Where the card draws the original wording in place of a
 *  decision block's text, `withoutBadge` is the same state read with the badge hidden, and the
 *  card's question stands under the top row instead, at the top it has there. */
function expectBadgeInTopRow(
  what: string,
  before: Reading,
  now: Reading,
  { withoutBadge }: { withoutBadge?: Reading } = {}
): void {
  const badge = now.badge?.box;
  const row = now.parts["top row"];
  const time = now.parts["relative time"];
  const boxes = `badge ${shownBox(badge)}; top row ${shownBox(row)}; relative time ${shownBox(time)}`;
  expect
    .soft(
      badge !== undefined &&
        row !== undefined &&
        badge.y >= row.y - SLACK &&
        badge.y + badge.height <= row.y + row.height + SLACK,
      `${what}: the badge lies inside the top row's height (${boxes})`
    )
    .toBe(true);
  expect
    .soft(
      badge !== undefined && time !== undefined && badge.x >= time.x + time.width - SLACK,
      `${what}: the badge starts after the relative time ends (${boxes})`
    )
    .toBe(true);
  const middle = time === undefined ? Number.NaN : time.y + time.height / 2;
  expect
    .soft(
      badge !== undefined && middle >= badge.y - SLACK && middle <= badge.y + badge.height + SLACK,
      `${what}: the relative time's vertical middle lies inside the badge's height (${boxes})`
    )
    .toBe(true);
  expectTopRowKept(what, before, now, { questionTop: withoutBadge === undefined });
  if (withoutBadge === undefined) return;
  // The block's text hides, and the card draws the original wording under its own top row.
  const question = now.parts.question;
  const unbadged = withoutBadge.parts.question;
  expect
    .soft(
      question !== undefined && row !== undefined && question.y >= row.y + row.height - SLACK,
      `${what}: the card's question stands under its top row (question ${shownBox(question)}, top row ${shownBox(row)})`
    )
    .toBe(true);
  expect
    .soft(
      Math.abs((question?.y ?? Number.NaN) - (unbadged?.y ?? Number.NaN)),
      `${what}: the card's question's top is the one it has with the badge hidden (badge drawn ${shownBox(question)}, badge hidden ${shownBox(unbadged)})`
    )
    .toBeLessThanOrEqual(SLACK);
}

/** On an ask body narrower than 32rem, holds who asked to the line of its own it stands on
 *  under the rest of the top row: its top at or under the kind's bottom where a kind leads,
 *  else the state label's. Nothing on a wider body. */
function expectAskerUnderFirstLine(what: string, reading: Reading): void {
  if (!reading.body.narrow) return;
  const asker = reading.parts["who asked"];
  const [above, over] =
    reading.parts.kind === undefined
      ? (["state label", reading.parts["state label"]] as const)
      : (["kind", reading.parts.kind] as const);
  expect
    .soft(
      asker !== undefined && over !== undefined && asker.y >= over.y + over.height - SLACK,
      `${what}: on an ask body ${reading.body.width.toFixed(1)} px wide, narrower than 32rem, who asked stands under the ${above} (who asked ${shownBox(asker)}, ${above} ${shownBox(over)})`
    )
    .toBe(true);
}

/** At 32rem the fitting byline is one menu-control line tall. The shared frame's kind, state
 * and menu share their own line above it; they are not provenance fields. */
function expectOneHeaderLine(what: string, reading: Reading): void {
  const byline: [string, Box | undefined][] = [
    ["who asked", reading.parts["who asked"]],
    ["relative time", reading.parts["relative time"]],
  ];
  if (reading.badge !== null) byline.push(["badge", reading.badge.box]);
  const overlap = (parts: readonly [string, Box | undefined][]) =>
    Math.min(...parts.map(([, box]) => (box === undefined ? Number.NaN : box.y + box.height))) -
    Math.max(...parts.map(([, box]) => box?.y ?? Number.NaN));
  expect
    .soft(overlap(byline), `${what}: the fitting provenance shares one line`)
    .toBeGreaterThan(SLACK);
  expect
    .soft(
      overlap([
        ["kind", reading.parts.kind],
        ["state label", reading.parts["state label"]],
        ["header menu", reading.parts["header menu"]],
      ]),
      `${what}: kind, state and menu share the frame head's line`
    )
    .toBeGreaterThan(SLACK);
  const row = reading.parts["top row"];
  const menu = reading.parts["header menu"];
  expect
    .soft(
      (row?.height ?? Number.NaN) - (menu?.height ?? Number.NaN),
      `${what}: the fitting byline is one menu-control line tall`
    )
    .toBeLessThanOrEqual(SLACK);
}

/** Holds every part `was` read, and its badge where it drew one, to its box in `now`, leaving
 *  out the numbers `exempt` names of a part. */
function expectEveryBoxKept(
  what: string,
  was: Reading,
  now: Reading,
  than: string,
  exempt: Exempt = {}
): void {
  for (const [name, box] of Object.entries(was.parts)) {
    const is = now.parts[name];
    const left = exempt[name] ?? [];
    const out =
      left.length === 0 ? "" : `; its ${left.join(" and ")} left out, the line lacking room`;
    expect
      .soft(
        is === undefined ? Number.POSITIVE_INFINITY : offset(box, is, left),
        `${what}: the ${name} stands where it stood ${than}, at its size (then ${shownBox(box)}, now ${shownBox(is)}${out})`
      )
      .toBeLessThanOrEqual(SLACK);
  }
  if (was.badge === null) return;
  expect
    .soft(
      now.badge === null ? Number.POSITIVE_INFINITY : offset(was.badge.box, now.badge.box),
      `${what}: the badge stands where it stood ${than}, at its size (then ${shownBox(was.badge.box)}, now ${shownBox(now.badge?.box)})`
    )
    .toBeLessThanOrEqual(SLACK);
}

/** Starts Rewrite on the card and waits for the route's answer, which comes while the
 *  stand-in still holds the rewrite: on the desktop's screen `r` on the card in hand, and on
 *  the phone's the card's menu item, as a phone's reader has no keys to press (and on the
 *  margin's sheet `r` does not reach the card). */
async function pressRewrite(
  page: Page,
  hand: Hand,
  askId: string,
  screen: SurfaceScreen
): Promise<void> {
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/asks/${askId}/rewrites`
  );
  if (screen === "phone") {
    await pressMenuItem(hand.card, "rewrite");
  } else {
    await hand.grab();
    await page.keyboard.press("r");
  }
  const response = await answered;
  expect(response.status()).toBe(202);
  const answer: unknown = await response.json();
  expect(answer).toMatchObject({ rewrite: { state: "rewriting" } });
}

/** Optional inputs for one badge sequence: the tester's stamped title, its token owner's
 *  attribution, the ask body's content width, and whether this fixture must keep one header
 *  line. A touch fixture also sets the viewport and browser default font after the surface
 *  opens, before any reading. */
interface BadgeFixture {
  readonly actingFor?: { readonly login: string; readonly token: string };
  readonly askerTitle?: string;
  readonly bodyWidthRem?: number;
  readonly oneLine?: boolean;
  readonly touchScreen?: {
    readonly height: number;
    readonly rootFontPx: number;
    readonly width: number;
  };
}

/** Takes the badge on `surface` through every state it draws and holds it to the top row. */
async function badgeOn(
  page: Page,
  surface: Surface,
  testInfo: TestInfo,
  { actingFor, askerTitle, bodyWidthRem, oneLine = false, touchScreen }: BadgeFixture = {}
): Promise<void> {
  await page.route(PICTURE_URL, (route) =>
    route.fulfill({
      body: Buffer.from(ONE_PIXEL_PNG, "base64"),
      contentType: "image/png",
      status: 200,
    })
  );
  await seedProject();
  const seeded = await seedSurface(surface, { askerTitle, askerToken: actingFor?.token });
  // Start exactly 42 minutes after this ask, so its relative label keeps the same width during
  // the row. Let Date.now advance: query refresh schedules later reads against that clock.
  const { created_at } = await askNow(seeded.askId);
  await page.clock.install({ time: new Date(Date.parse(created_at) + 42 * 60_000) });
  const screen: SurfaceScreen = isPhone(page) ? "phone" : "desktop";
  const hand = await openSurface(page, surface, seeded, screen);
  if (touchScreen !== undefined) {
    // A compact default font moves every rem-based text width and container switch, while the
    // coarse pointer's 44 px floors stay fixed. The viewport stays a phone's.
    await page.setViewportSize({ height: touchScreen.height, width: touchScreen.width });
    await setDefaultFont(page, touchScreen.rootFontPx);
    expect(isPhone(page), "the viewport keeps the Inbox's phone layout").toBe(true);
    expect(
      await hand.frame.locator("[data-ask-byline]").evaluate((byline) => ({
        bylineBox: getComputedStyle(byline).getPropertyValue("--byline-box").trim(),
        coarse: matchMedia("(any-pointer: coarse)").matches,
        touchFloor: matchMedia("(width < 80rem) and (any-pointer: coarse)").matches,
        width: window.innerWidth,
      })),
      "the page's touch regime"
    ).toEqual({
      bylineBox: "44px",
      coarse: true,
      touchFloor: true,
      width: touchScreen.width,
    });
  }
  // Size the body as ask-header-reader does, without a host's max-width or flex sizing
  // overriding it: the card's own ask body, or the card itself where it is one (the issue
  // page's views). The normal readings below assert its content width, not this assignment.
  let expectedBodyWidth: number | undefined;
  if (bodyWidthRem !== undefined) {
    // This evaluate writes the width it returns, so its one answer is the width it set and
    // waits on no state of the page; the settled readings below assert the width drawn.
    expectedBodyWidth = await hand.card.evaluate((card, rem) => {
      const bodies = card.matches("[data-ask-body]")
        ? [card]
        : [...card.querySelectorAll("[data-ask-body]")];
      const [body] = bodies;
      if (bodies.length !== 1 || !(body instanceof HTMLElement)) {
        throw new Error(`${bodies.length} ask bodies ([data-ask-body]) stand in the card`);
      }
      const style = getComputedStyle(body);
      const content = rem * Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
      const frame =
        style.boxSizing === "border-box"
          ? Number.parseFloat(style.paddingLeft) +
            Number.parseFloat(style.paddingRight) +
            Number.parseFloat(style.borderLeftWidth) +
            Number.parseFloat(style.borderRightWidth)
          : 0;
      body.style.width = `${content + frame}px`;
      body.style.maxWidth = "none";
      body.style.minWidth = "0px";
      body.style.flex = "none";
      return content;
    }, bodyWidthRem);
  }
  if (askerTitle !== undefined) {
    // The stamped title, whole, in who asked as every reading selects it.
    await expect(hand.frame.locator(PARTS["who asked"])).toContainText(askerTitle);
  }
  if (actingFor !== undefined) {
    await expect(hand.frame.locator(PARTS["who asked"])).toContainText(`(for ${actingFor.login})`);
  }
  if (touchScreen !== undefined) {
    // The live name's press square keeps its 44 px floor out of the text's layout.
    const live = hand.frame.locator(
      "[data-ask-byline] [data-byline-name] [data-agent-name] a.dispatch-inline-link"
    );
    await expect(live).toHaveCount(1);
    await expect(live).toBeVisible();
    const square = await live.evaluate((link) => {
      const after = getComputedStyle(link, "::after");
      return {
        content: after.content,
        height: Number.parseFloat(after.height),
        position: after.position,
        width: Number.parseFloat(after.width),
      };
    });
    expect(square.content, "the live link's press square is drawn").not.toBe("none");
    expect(square.position, "the live link's press square is positioned").toBe("absolute");
    expect(square.width, "the live link's press square width").toBeGreaterThanOrEqual(44);
    expect(square.height, "the live link's press square height").toBeGreaterThanOrEqual(44);
    // The container rule reads exactly 32rem as wide, so the timestamp says its long form.
    const time = hand.frame.locator("[data-ask-byline] time");
    await expect(time.locator('[data-time-form="long"]')).toBeVisible();
    await expect(time.locator('[data-time-form="long"]')).toHaveText("42 minutes ago");
    await expect(time.locator('[data-time-form="short"]')).toBeHidden();
  }
  const at = (state: string) => `the ${surface} in ${testInfo.project.name}, ${state}`;
  const badge = badgeOf(hand.frame);
  const question = questionSelector(surface, false);
  // Shows the other wording: on the desktop's screen `w` on the card in hand, and on the
  // phone's a press of the badge itself, as `ask-card-rewrite.e2e.ts` presses it, since a
  // phone's reader has no `w`.
  const toggleWording = async () => {
    if (screen === "phone") {
      await badge.click();
      return;
    }
    await hand.grab();
    await page.keyboard.press("w");
  };
  await expect(hand.question).toContainText(QUESTION);
  // In hand before the first reading, as in every one after it: taking the card moves the focus
  // into it, which may scroll what holds it and draws its focus.
  await hand.grab();
  await expect(badge, at("before Rewrite")).toHaveCount(0);
  const before = await settledReading(hand, question, null, at("before Rewrite"));
  if (expectedBodyWidth !== undefined) {
    expect(before.body.width, "the ask body's measured content width reaches the boundary").toBe(
      expectedBodyWidth
    );
  }
  expect(
    before.absent,
    `${at("before Rewrite")}: the surface's expected absent header parts`
  ).toEqual(surface === "decision block" ? ["kind"] : []);
  expectAskerUnderFirstLine(at("before Rewrite"), before);
  if (oneLine) expectOneHeaderLine(at("before Rewrite"), before);
  // Every later reading: who asked on its line as before Rewrite, and each optional part drawn
  // or absent as it was then.
  const read = async (state: string | null, what: string, shown = question) => {
    const reading = await settledReading(
      hand,
      shown,
      state,
      what,
      surface !== "decision block" || shown === question
    );
    if (expectedBodyWidth !== undefined) {
      expect(reading.body.width, `${what}: the ask body stays at the boundary`).toBe(
        expectedBodyWidth
      );
    }
    expectAskerUnderFirstLine(what, reading);
    if (oneLine) expectOneHeaderLine(what, reading);
    expect
      .soft(reading.absent, `${what}: the optional parts not drawn are those before Rewrite`)
      .toEqual(before.absent);
    return reading;
  };
  // Outside NoTooltips only, who asked's width and the time's left edge may change where this
  // state's badge, with its margin, is wider than the room free after the time before Rewrite.
  // Inside it every box stays fixed. The room and badge width are both in the message.
  const expectKeptBesideBadge = (what: string, now: Reading) => {
    const need = now.badge?.need ?? 0;
    expectEveryBoxKept(
      `${what} (${before.room.toFixed(1)} px free after the time before Rewrite, the badge takes ${need.toFixed(1)} px)`,
      before,
      now,
      "before Rewrite",
      !ISSUE_PAGE_SURFACES.some((one) => one === surface) && before.room + SLACK < need
        ? ROOMLESS_BADGE_EXEMPT
        : {}
    );
  };

  // keptRewrite reads a decision block's question from its document too. Change only the second
  // option's label, which the server must keep, so it refuses the rewrite without changing words.
  const broken: { options: { label: string }[] } = JSON.parse(await keptRewrite(seeded.askId));
  broken.options[1].label = "Move it first";
  await setModelRules([rewriteRule(JSON.stringify(broken), { delayMs: HOLD_MS })]);
  await pressRewrite(page, hand, seeded.askId, screen);
  await expect(badge).toHaveText("Rewriting…");
  const rewriting = await read("rewriting", at("Rewriting…"));
  await hand.frame.screenshot({ path: testInfo.outputPath(`${surface}-rewriting.png`) });
  expectBadgeInTopRow(at("Rewriting…"), before, rewriting);
  expectKeptBesideBadge(at("Rewriting…"), rewriting);
  await expect(badge).toHaveText("Rewrite failed", { timeout: 20_000 });
  const failed = await read("failed", at("Rewrite failed"));
  expectBadgeInTopRow(at("Rewrite failed"), before, failed);
  expectKeptBesideBadge(at("Rewrite failed"), failed);

  // The badge taken out of the layout with the wording, the options and the rest of the card as
  // they are: its whole layout wrapper, the badge's parent element at every build, hidden from
  // the test page, then shown again before Rewrite runs again.
  const hidden = at("Rewrite failed, the badge's wrapper hidden");
  const wrapperDisplay = await badge.evaluate((element) => {
    const wrapper = element.parentElement;
    if (wrapper === null) throw new Error("the badge has no parent element");
    const was = wrapper.style.display;
    wrapper.style.display = "none";
    return was;
  });
  try {
    const gone = await read(null, hidden);
    expectTopRowKept(hidden, before, gone);
    expectEveryBoxKept(hidden, before, gone, "before Rewrite");
  } finally {
    await badge.evaluate((element, was) => {
      if (element.parentElement !== null) element.parentElement.style.display = was;
    }, wrapperDisplay);
  }
  const restored = at("Rewrite failed, the badge's wrapper shown again");
  const failedAgain = await read("failed", restored);
  expectEveryBoxKept(
    restored,
    failed,
    failedAgain,
    "in Rewrite failed before its wrapper was hidden"
  );

  // Rewrite again, the retry, which the stand-in now answers with a rewrite.
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { delayMs: HOLD_MS })]);
  await pressRewrite(page, hand, seeded.askId, screen);
  await expect(badge).toHaveText("Rewriting…");
  const retrying = await read("rewriting", at("Rewriting… again"));
  expectBadgeInTopRow(at("Rewriting… again"), before, retrying);
  expectKeptBesideBadge(at("Rewriting… again"), retrying);
  await expect(badge).toHaveText("Rewritten", { timeout: 20_000 });
  await expect(hand.question).toContainText(REWRITTEN);
  const rewritten = await read("rewritten", at("Rewritten"));
  await hand.frame.screenshot({ path: testInfo.outputPath(`${surface}-rewritten.png`) });
  expectBadgeInTopRow(at("Rewritten"), before, rewritten);

  await toggleWording();
  await expect(badge).toHaveText("Original");
  const block = surface === "decision block";
  await expect(block ? hand.card.locator("[data-ask-question]") : hand.question).toContainText(
    QUESTION
  );
  const original = await read("original", at("Original"), questionSelector(surface, true));
  if (block) {
    // The same state read again with the badge out of the layout, then drawn again before the
    // wording is toggled back.
    const display = await badge.evaluate((element) => {
      const was = element.style.display;
      element.style.display = "none";
      return was;
    });
    try {
      const withoutBadge = await read(
        null,
        at("Original, the badge hidden"),
        questionSelector(surface, true)
      );
      expectBadgeInTopRow(at("Original"), before, original, { withoutBadge });
    } finally {
      await badge.evaluate((element, was) => {
        element.style.display = was;
      }, display);
    }
  } else {
    expectBadgeInTopRow(at("Original"), before, original);
  }

  await toggleWording();
  await expect(badge).toHaveText("Rewritten");
  await expect(hand.question).toContainText(REWRITTEN);
  const again = await read("rewritten", at("Rewritten again"));
  expectBadgeInTopRow(at("Rewritten again"), before, again);
  expectEveryBoxKept(at("Rewritten again"), rewritten, again, "before Original");
}

for (const surface of [...SURFACES, ...ISSUE_PAGE_SURFACES]) {
  // SLOW(>=2s): a seed, a page, and two rewrites the stand-in holds for 3 s each, the first
  // refused, the card read in each of the badge's states.
  test(`on the ${surface} the rewrite badge stands in the card's top row after who asked and when, and moves nothing in any of its states @phone`, async ({
    browser,
  }, testInfo) => {
    const alice = await asUser(browser, "alice");
    try {
      await badgeOn(await alice.newPage(), surface, testInfo);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): the reading-pane sequence includes two rewrites held for 3 s each and every badge state.
test("at exactly 32rem of reading-pane ask body the rewrite badge moves nothing in any of its states", async ({
  browser,
}, testInfo) => {
  const alice = await asUser(browser, "alice");
  try {
    await badgeOn(await alice.newPage(), "reading pane", testInfo, {
      bodyWidthRem: 32,
      oneLine: true,
    });
  } finally {
    await alice.close();
  }
});

/** A title the tester's session stamps on its question, long enough that inside `NoTooltips`,
 *  where who asked and when are values that wrap, it takes most of a 32rem body's first line. */
const LONG_ASKER_TITLE = "Audit coordinator for the shared verification run";

// SLOW(>=2s): the Dashboard sequence includes two rewrites held for 3 s each and every badge state.
test("at exactly 32rem of Dashboard ask body a long stamped asker title and the rewrite badge move nothing in any of its states", async ({
  browser,
}, testInfo) => {
  const alice = await asUser(browser, "alice");
  try {
    await badgeOn(await alice.newPage(), "dashboard tab", testInfo, {
      askerTitle: LONG_ASKER_TITLE,
      bodyWidthRem: 32,
    });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a token, a seed and the full reading-pane sequence with two held rewrites.
test("on a touch screen with a 12 px default font, at exactly 32rem of reading-pane ask body, an attributed session's provenance and the rewrite badge move nothing in any of its states @phone @phone-only", async ({
  browser,
}, testInfo) => {
  const alice = await asUser(browser, "alice");
  try {
    const token = await mintAgentToken("ask-card-badge touch boundary", "alice");
    await badgeOn(await alice.newPage(), "reading pane", testInfo, {
      actingFor: { login: "alice", token },
      askerTitle: LONG_ASKER_TITLE,
      bodyWidthRem: 32,
      touchScreen: { height: 900, rootFontPx: 12, width: 700 },
    });
  } finally {
    await alice.close();
  }
});

/** Repeat the touch sequence at 16 px and 20 px defaults. The 44 px floors stay fixed while
 * 32rem grows with the font. The whole byline fits on one line or wraps at its text indent,
 * with time and badge kept together in every state. */
for (const rootFontPx of [16, 20]) {
  // SLOW(>=2s): a token, a seed and the full reading-pane sequence with two held rewrites.
  test(`on a touch screen with a ${rootFontPx} px default font, at exactly 32rem of reading-pane ask body, an attributed session's provenance and the rewrite badge move nothing in any of its states @phone @phone-only`, async ({
    browser,
  }, testInfo) => {
    const alice = await asUser(browser, "alice");
    try {
      const token = await mintAgentToken(`ask-card-badge touch boundary ${rootFontPx}px`, "alice");
      await badgeOn(await alice.newPage(), "reading pane", testInfo, {
        actingFor: { login: "alice", token },
        askerTitle: LONG_ASKER_TITLE,
        bodyWidthRem: 32,
        touchScreen: { height: 900, rootFontPx, width: 700 },
      });
    } finally {
      await alice.close();
    }
  });
}
