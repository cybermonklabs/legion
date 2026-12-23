/** @stack real The stand-in holds a rewrite the server refuses; the page reads on a phone's
 *  narrow screens, at the browser's own default font and at a reader's own larger one. */

import { mintAgentToken } from "./api";
import {
  askNow,
  badgeOf,
  type Hand,
  ISSUE_PAGE_SURFACES,
  keptRewrite,
  openSurface,
  PICTURE_URL,
  pressMenuItem,
  releaseHeldRewrite,
  rewriteRule,
  SURFACES,
  type Surface,
  seedProject,
  seedSurface,
} from "./ask-card";
import { LARGE_FONT, setDefaultFont } from "./default-font";
import { setModelRules } from "./fake-model-helpers";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { settledValue } from "./settled";
import { expect, test } from "./test";
import { asUser } from "./users";

/**
 * The rewrite badge on a phone's narrow screens: the iPhone project's own 390 px screen with
 * every `rem` 20 px (`LARGE_FONT`, a reader's own larger default font), a 360 px screen, the
 * narrowest `bun run e2e:layout` reads, and a 320 px one, both at the browser's own 16 px. The
 * question is from a session that stamps a long title and acts for alice, so who asked holds
 * the session's state mark, its control, its "(for alice)" attribution and its live link, each
 * at the touch floor's least.
 *
 * In every state the badge draws - Rewriting… while the stand-in holds a rewrite the server
 * refuses, then Rewrite failed - the badge and every other part of the card's top row stand
 * inside the card's box, and the page does not scroll sideways (`web/src/AGENTS.md`,
 * "Layout", point 4: nothing scrolls sideways, and nothing is cut off sideways without an
 * ellipsis); and the top row keeps its height and the question its top, as the badge moves
 * nothing on any card (`ask-card-badge.e2e.ts`).
 */

const SLACK = 0.5;
const LONG_ASKER_TITLE = "Audit coordinator for the shared verification run";

/** The phone screens the rows read: a width in px, or the iPhone project's own, and a default
 *  font size in px. */
const SCREENS: readonly { readonly font: number; readonly width?: number }[] = [
  { font: LARGE_FONT },
  { font: 16, width: 360 },
  { font: 16, width: 320 },
];

interface Reading {
  /** Each drawn part of the top row that stands outside the card's box, named. */
  readonly outside: readonly string[];
  /** How far the page scrolls sideways, in px. */
  readonly pageOverflow: number;
  readonly questionTop: number;
  readonly rowHeight: number;
}

/** Reads the card's top row and question in one pass. */
function readRow(hand: Hand): Promise<Reading> {
  return hand.frame.evaluate((frame) => {
    const origin = frame.getBoundingClientRect();
    // The shared card draws provenance and Rewrite in its byline. Hosts not yet migrated
    // still draw them at the end of the old header.
    const row =
      frame.querySelector("[data-ask-byline]") ?? frame.querySelector("[data-ask-card-end]");
    if (row === null) throw new Error("the card draws no top row");
    const box = row.getBoundingClientRect();
    // The decision shell owns its portaled header. The card's article is in the footer slot.
    const card = frame.matches('[data-proof-block-type="ask"]')
      ? frame
      : (row.closest("[data-ask-card]") ?? row.closest("[data-ask-body]"));
    if (card === null) throw new Error("the top row stands in no card");
    const { left, right } = card.getBoundingClientRect();
    const outside: string[] = [];
    const head = frame.querySelector("[data-ask-card-head]");
    const headBox = head?.getBoundingClientRect();
    const rows = head === null ? [row] : [head, row];
    for (const element of rows.flatMap((part) => [part, ...part.querySelectorAll("*")])) {
      // The parts a reader sees: none that is hidden, or inside what is hidden from every reader.
      const own = getComputedStyle(element);
      if (own.visibility === "hidden" || own.display === "none") continue;
      if (element.closest("[aria-hidden='true']") !== null) continue;
      const rect = element.getBoundingClientRect();
      if (rect.width === 0 || rect.height === 0) continue;
      if (rect.left < left - 0.5 || rect.right > right + 0.5) {
        const what = element.hasAttribute("data-ask-rewrite")
          ? "the badge"
          : `${element.tagName.toLowerCase()} "${(element.textContent ?? "").slice(0, 32)}"`;
        outside.push(
          `${what} spans ${rect.left.toFixed(1)} to ${rect.right.toFixed(1)}, the card ${left.toFixed(1)} to ${right.toFixed(1)}`
        );
      }
    }
    // A decision block's question is the block's own text above its card; every other card's
    // is its own.
    const question =
      frame.querySelector(":scope > [data-proof-block-content]") ??
      frame.querySelector("[data-ask-question]");
    return {
      outside,
      pageOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
      questionTop:
        question === null ? Number.NaN : question.getBoundingClientRect().top - origin.top,
      rowHeight: headBox === undefined ? box.height : box.bottom - headBox.top,
    };
  });
}

/** The row once two readings a quarter second apart agree. */
function settled(hand: Hand): Promise<Reading> {
  return settledValue("the phone card's top row and question measurements", () => readRow(hand), {
    intervals: [250],
    timeout: 5_000,
  });
}

function expectInside(what: string, before: Reading, now: Reading): void {
  expect.soft(now.outside, `${what}: every part of the top row stands inside the card`).toEqual([]);
  expect
    .soft(now.pageOverflow, `${what}: the page does not scroll sideways`)
    .toBeLessThanOrEqual(0);
  expect
    .soft(Math.abs(now.rowHeight - before.rowHeight), `${what}: the top row keeps its height`)
    .toBeLessThanOrEqual(SLACK);
  expect
    .soft(Math.abs(now.questionTop - before.questionTop), `${what}: the question keeps its top`)
    .toBeLessThanOrEqual(SLACK);
}

for (const { font, width } of SCREENS) {
  const screen = width === undefined ? "the iPhone's own screen" : `a ${width} px screen`;
  for (const surface of [...SURFACES, ...ISSUE_PAGE_SURFACES] as readonly Surface[]) {
    // SLOW(>=2s): seed the phone view and measure the badge before, during and after Rewrite.
    test(`on ${screen} at a ${font} px default font the ${surface}'s rewrite badge stands inside the card's top row in every state @phone @phone-only`, async ({
      browser,
    }) => {
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        await page.route(PICTURE_URL, (route) =>
          route.fulfill({
            body: Buffer.from(ONE_PIXEL_PNG, "base64"),
            contentType: "image/png",
            status: 200,
          })
        );
        if (width !== undefined) await page.setViewportSize({ height: 740, width });
        await setDefaultFont(page, font);
        await seedProject();
        const token = await mintAgentToken(`phone badge ${font} ${surface}`, "alice");
        const seeded = await seedSurface(surface, {
          askerTitle: LONG_ASKER_TITLE,
          askerToken: token,
        });
        // The relative time keeps one label during the row; Date.now advances for the page's
        // reads.
        const { created_at } = await askNow(seeded.askId);
        await page.clock.install({ time: new Date(Date.parse(created_at) + 42 * 60_000) });
        const hand = await openSurface(page, surface, seeded, "phone");
        await expect(
          hand.frame.locator("[data-byline-provenance], [data-ask-card-asked]")
        ).toContainText("(for alice)");
        await hand.grab();
        const before = await settled(hand);
        expect(
          before.outside,
          "before Rewrite: every part of the top row stands inside the card"
        ).toEqual([]);

        const broken: { options: { label: string }[] } = JSON.parse(
          await keptRewrite(seeded.askId)
        );
        broken.options[1].label = "Move it first";
        await setModelRules([rewriteRule(JSON.stringify(broken), { held: true })]);
        await pressMenuItem(hand.card, "rewrite");
        const badge = badgeOf(hand.frame);
        await expect(badge).toHaveText("Rewriting…");
        expectInside("in Rewriting…", before, await settled(hand));
        await releaseHeldRewrite();
        await expect(badge).toHaveText("Rewrite failed", { timeout: 20_000 });
        expectInside("in Rewrite failed", before, await settled(hand));
      } finally {
        await alice.close();
      }
    });
  }
}
