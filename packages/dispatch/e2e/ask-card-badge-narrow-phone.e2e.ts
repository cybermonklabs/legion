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

const SLACK = 0.5;
const LONG_ASKER_TITLE = "Audit coordinator for the shared verification run";

const SCREENS: readonly { readonly font: number; readonly width?: number }[] = [
  { font: LARGE_FONT },
  { font: 16, width: 360 },
  { font: 16, width: 320 },
];

interface Reading {
  readonly outside: readonly string[];
  readonly pageOverflow: number;
  readonly questionTop: number;
  readonly rowHeight: number;
}

function readRow(hand: Hand): Promise<Reading> {
  return hand.frame.evaluate((frame) => {
    const origin = frame.getBoundingClientRect();
    const row = frame.querySelector("[data-ask-card-end]");
    if (row === null) throw new Error("the card draws no top row");
    const box = row.getBoundingClientRect();
    const card = row.closest("[data-ask-card]") ?? row.closest("[data-ask-body]");
    if (card === null) throw new Error("the top row stands in no card");
    const { left, right } = card.getBoundingClientRect();
    const outside: string[] = [];
    for (const element of [row, ...row.querySelectorAll("*")]) {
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
    const question =
      frame.querySelector(":scope > [data-proof-block-content]") ??
      frame.querySelector("[data-ask-question]");
    return {
      outside,
      pageOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
      questionTop:
        question === null ? Number.NaN : question.getBoundingClientRect().top - origin.top,
      rowHeight: box.height,
    };
  });
}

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
        const { created_at } = await askNow(seeded.askId);
        await page.clock.install({ time: new Date(Date.parse(created_at) + 42 * 60_000) });
        const hand = await openSurface(page, surface, seeded, "phone");
        await expect(hand.frame.locator("[data-ask-card-asked]")).toContainText("(for alice)");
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
