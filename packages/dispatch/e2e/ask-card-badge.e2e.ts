/** @stack real The stand-in holds its answer while the badge is read; the server refuses a
 *  rewrite that changes an option's label and applies one that keeps it. The page follows the
 *  rewrite's quiet events over the live socket; a decision block's card is drawn inside the
 *  live document, and the thread record is the new issue page's. */

import {
  badgeOf,
  type Hand,
  ISSUE_PAGE_SURFACES,
  keptRewrite,
  OPTIONS,
  openSurface,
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
import { setModelRules } from "./fake-model-helpers";
import { isPhone } from "./reading-pane";
import { expect, type Page, type TestInfo, test } from "./test";
import { asUser } from "./users";

/**
 * The rewrite badge in the card's top row: on every surface that draws an ask's card, and on the
 * desktop's 1440 px window and a phone's own screen, the badge stands in the top row
 * (`[data-ask-card-end]`), after who asked and the relative time, and moves nothing. Each row
 * reads the card before Rewrite, then in each badge state in turn: Rewriting… while the stand-in
 * holds a rewrite that breaks a kept part (an option's label), Rewrite failed once the server
 * refuses it, Rewriting… again while the stand-in holds a kept rewrite, Rewritten, Original
 * after `w`, and Rewritten after a second `w`. On the phone's screen Rewrite is the
 * card's menu item and the badge's own press stands for `w`, as a phone's reader has no keys.
 * Each row writes a picture of the card in Rewriting… and in Rewritten under its output
 * directory.
 *
 * In every state the badge's box lies inside the top row's height and starts after the time's
 * box ends, and the top row's height and the question's top are what they were before Rewrite -
 * but on a decision block in Original, where the block's text hides and the card draws the
 * original wording under its own top row, that question stands under the top row instead, and
 * where it stands in a second reading of the state with the badge hidden (`display: none`).
 * While the wording is the one before Rewrite (Rewriting… and Rewrite failed) every part read
 * stands where it stood, at its size; Rewritten after the second `w` is Rewritten before the
 * first, part for part, the badge too. The parts are the top row, who asked, the time, the
 * question, a line of its body, each option, the answer box and the Answer button.
 *
 * At the commit before the change this file fails: the badge stands in a row of its own under
 * the top row, so in Rewriting… its box lies under the top row and the question's top, and
 * every part under it, moves down by that row. A decision block's card stands under the
 * document's text, so there the options, the answer box and Answer move, and the text does not.
 */

/** How long the stand-in holds each answer, so the badge is read while it says Rewriting…. */
const HOLD_MS = 3_000;

/** How far two readings of one box may differ, in px. */
const SLACK = 0.5;

/** The words of the question's body the rows read, under its first line: the words before the
 *  run's link on the line `fixtureQuestion` writes for it, which are text on every surface
 *  whether or not the link is drawn as one. */
const BODY_WORDS = "The run that found it:";

/**
 * The parts of the card each reading takes, inside the frame the badge is drawn in, by a
 * selector that must match one element there. Who asked is the asker's own element, the first
 * child of the span that holds it and the time, which is the last child of the part that holds
 * who asked and when (`data-ask-card-asked`), after the dot where something leads
 * (`CardAskHeader`'s `named`). Every surface draws it, whatever names the asker: `AgentName`,
 * which marks its root `data-agent-name`, or `AskAgent` where the host names agents from the
 * cache, as the Dashboard tab and the thread record do (`DashboardAskBody`), and draws no
 * such mark. The name's own mark (`data-ask-asker-name`) is drawn only outside `NoTooltips`,
 * and the part that holds who asked and when holds the time as well and, inside `NoTooltips`,
 * spans the room its line leaves, so its box says where that room ends rather than where the
 * name stands.
 */
const PARTS = {
  "Answer button": "[data-ask-action]",
  "answer box": "textarea[data-ask-answer]",
  "relative time": "[data-ask-card-end] time",
  "top row": "[data-ask-card-end]",
  "who asked": "[data-ask-card-asked] > span:last-child > :first-child",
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

/** One reading of a card: the badge's state (`data-ask-rewrite`) and box, null where no badge
 *  is drawn; each part's box by its name; and each part a selector did not find once. */
interface Reading {
  readonly badge: { readonly box: Box; readonly state: string | null } | null;
  readonly faults: readonly string[];
  readonly parts: Readonly<Record<string, Box>>;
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
function readCard(hand: Hand, question: string): Promise<Reading> {
  return hand.frame.evaluate(
    (frame, { body, options, parts, question }) => {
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
      for (const [name, selector] of Object.entries(parts)) one(name, selector);
      const shown = one("question", question);
      if (shown !== undefined) {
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
      return {
        badge:
          badge === undefined || !drawn(badge)
            ? null
            : {
                box: boxOf(badge.getBoundingClientRect()),
                state: badge.getAttribute("data-ask-rewrite"),
              },
        faults,
        parts: found,
      };
    },
    { body: BODY_WORDS, options: OPTIONS.length, parts: PARTS, question }
  );
}

/** How far `one` lies from `other`: the most any of its sides' coordinates and its size differ. */
function offset(one: Box, other: Box): number {
  return Math.max(
    Math.abs(one.x - other.x),
    Math.abs(one.y - other.y),
    Math.abs(one.width - other.width),
    Math.abs(one.height - other.height)
  );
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
      : offset(one.badge.box, other.badge.box) <= SLACK) &&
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
  what: string
): Promise<Reading> {
  let last: Reading | undefined;
  let settled: Reading | undefined;
  await expect(async () => {
    const now = await readCard(hand, question);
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

/** Holds the badge to the top row in `now`: inside the row's height and after the time, the
 *  row as tall as `before`, and the question's top where it was. Where the card draws the
 *  original wording in place of a decision block's text, `withoutBadge` is the same state read
 *  with the badge hidden, and the card's question stands under the top row instead, at the top
 *  it has there. */
function expectBadgeInTopRow(
  what: string,
  before: Reading,
  now: Reading,
  { withoutBadge }: { withoutBadge?: Reading } = {}
): void {
  const badge = now.badge?.box;
  const row = now.parts["top row"];
  const time = now.parts["relative time"];
  const rowBefore = before.parts["top row"];
  const question = now.parts.question;
  const questionBefore = before.parts.question;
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
  expect
    .soft(
      Math.abs((row?.height ?? Number.NaN) - (rowBefore?.height ?? Number.NaN)),
      `${what}: the top row keeps its height (before Rewrite ${shownBox(rowBefore)}, now ${shownBox(row)})`
    )
    .toBeLessThanOrEqual(SLACK);
  if (withoutBadge !== undefined) {
    // The block's text hides, and the card draws the original wording under its own top row.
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
    return;
  }
  expect
    .soft(
      Math.abs((question?.y ?? Number.NaN) - (questionBefore?.y ?? Number.NaN)),
      `${what}: the question's top stays where it was (before Rewrite ${shownBox(questionBefore)}, now ${shownBox(question)})`
    )
    .toBeLessThanOrEqual(SLACK);
}

/** Holds every part `was` read, and its badge where it drew one, to its box in `now`. */
function expectEveryBoxKept(what: string, was: Reading, now: Reading, than: string): void {
  for (const [name, box] of Object.entries(was.parts)) {
    const is = now.parts[name];
    expect
      .soft(
        is === undefined ? Number.POSITIVE_INFINITY : offset(box, is),
        `${what}: the ${name} stands where it stood ${than}, at its size (then ${shownBox(box)}, now ${shownBox(is)})`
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

/** Takes the badge on `surface` through every state it draws and holds it to the top row. */
async function badgeOn(page: Page, surface: Surface, testInfo: TestInfo): Promise<void> {
  await seedProject();
  const seeded = await seedSurface(surface);
  // The clock stands still from here, after the seed, so the relative time keeps its words, and
  // their width, through the row; the stand-in's holds are the server's, on its own clock.
  await page.clock.setFixedTime(Date.now());
  const screen: SurfaceScreen = isPhone(page) ? "phone" : "desktop";
  const hand = await openSurface(page, surface, seeded, screen);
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

  // keptRewrite reads a decision block's question from its document too. Change only the second
  // option's label, which the server must keep, so it refuses the rewrite without changing words.
  const broken: { options: { label: string }[] } = JSON.parse(await keptRewrite(seeded.askId));
  broken.options[1].label = "Move it first";
  await setModelRules([rewriteRule(JSON.stringify(broken), { delayMs: HOLD_MS })]);
  await pressRewrite(page, hand, seeded.askId, screen);
  await expect(badge).toHaveText("Rewriting…");
  const rewriting = await settledReading(hand, question, "rewriting", at("Rewriting…"));
  await hand.frame.screenshot({ path: testInfo.outputPath(`${surface}-rewriting.png`) });
  expectBadgeInTopRow(at("Rewriting…"), before, rewriting);
  expectEveryBoxKept(at("Rewriting…"), before, rewriting, "before Rewrite");
  await expect(badge).toHaveText("Rewrite failed", { timeout: 20_000 });
  const failed = await settledReading(hand, question, "failed", at("Rewrite failed"));
  expectBadgeInTopRow(at("Rewrite failed"), before, failed);
  expectEveryBoxKept(at("Rewrite failed"), before, failed, "before Rewrite");

  // Rewrite again, the retry, which the stand-in now answers with a rewrite.
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { delayMs: HOLD_MS })]);
  await pressRewrite(page, hand, seeded.askId, screen);
  await expect(badge).toHaveText("Rewriting…");
  const retrying = await settledReading(hand, question, "rewriting", at("Rewriting… again"));
  expectBadgeInTopRow(at("Rewriting… again"), before, retrying);
  expectEveryBoxKept(at("Rewriting… again"), before, retrying, "before Rewrite");
  await expect(badge).toHaveText("Rewritten", { timeout: 20_000 });
  await expect(hand.question).toContainText(REWRITTEN);
  const rewritten = await settledReading(hand, question, "rewritten", at("Rewritten"));
  await hand.frame.screenshot({ path: testInfo.outputPath(`${surface}-rewritten.png`) });
  expectBadgeInTopRow(at("Rewritten"), before, rewritten);

  await toggleWording();
  await expect(badge).toHaveText("Original");
  const block = surface === "decision block";
  await expect(block ? hand.card.locator("[data-ask-question]") : hand.question).toContainText(
    QUESTION
  );
  const original = await settledReading(
    hand,
    questionSelector(surface, true),
    "original",
    at("Original")
  );
  if (block) {
    // The same state read again with the badge out of the layout, then drawn again before the
    // wording is toggled back.
    const display = await badge.evaluate((element) => {
      const was = element.style.display;
      element.style.display = "none";
      return was;
    });
    try {
      const withoutBadge = await settledReading(
        hand,
        questionSelector(surface, true),
        null,
        at("Original, the badge hidden")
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
  const again = await settledReading(hand, question, "rewritten", at("Rewritten again"));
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
