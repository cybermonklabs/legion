/** @stack real The stand-in holds a rewrite the server refuses; the issue page's two views draw
 *  the ask body inside `NoTooltips`. */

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
  rewriteRule,
  type Surface,
  seedProject,
  seedSurface,
} from "./ask-card";
import { setModelRules } from "./fake-model-helpers";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { isPhone } from "./reading-pane";
import { settledValue } from "./settled";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * Inside `NoTooltips` - the issue page's Dashboard tab and thread record - no title gives back
 * text an ellipsis cut, so the asker's name and the time are values that wrap inside their own
 * elements and are never cut (`web/src/AGENTS.md`, "Layout", point 2). The card sets its line
 * breaks as if the widest badge state were drawn before any badge shows, so a badge that comes,
 * changes or goes moves no element there, who asked and the time included.
 *
 * Each row seeds a question from a session that stamps a long title and acts for alice, so who
 * asked holds a long name, its "(for alice)" attribution and the live link, opens the view at
 * the 1440 px window, at an ask body exactly 32rem wide, and on the phone's own screen, and reads
 * who asked, the time, the top row and the question before Rewrite, in Rewriting… while the
 * stand-in holds a rewrite the server refuses, in Rewrite failed, and with the badge's wrapper
 * hidden. In every reading the name and the time are drawn whole, with no ellipsis, no line
 * clamp and nothing clipped, and every box is where it was before Rewrite.
 */

const HOLD_MS = 3_000;
const SLACK = 0.5;
const LONG_ASKER_TITLE = "Audit coordinator for the shared verification run";

/** Who asked, as `ask-card-badge.e2e.ts` reads it: the asker's own name. */
const NAME =
  "[data-ask-card-asked] [data-ask-asker-name], [data-ask-card-asked] > span:last-child > :first-child:not(:has([data-ask-asker-name]))";

interface Box {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

interface Reading {
  readonly boxes: Readonly<Record<string, Box>>;
  readonly cut: readonly string[];
}

/** Reads the parts in one pass, and which of the name and the time are drawn cut. */
function readHeader(hand: Hand): Promise<Reading> {
  return hand.frame.evaluate((frame, name) => {
    const origin = frame.getBoundingClientRect();
    const boxes: Record<string, Box> = {};
    const cut: string[] = [];
    const parts: Record<string, string> = {
      question: "[data-ask-question]",
      time: "[data-ask-card-end] time",
      "top row": "[data-ask-card-end]",
      "who asked": name,
    };
    for (const [part, selector] of Object.entries(parts)) {
      const all = frame.querySelectorAll(selector);
      const element = all.item(0);
      if (all.length !== 1 || element === null) {
        cut.push(`${all.length} elements match the ${part}`);
        continue;
      }
      const rect = element.getBoundingClientRect();
      boxes[part] = {
        height: rect.height,
        width: rect.width,
        x: rect.left - origin.left,
        y: rect.top - origin.top,
      };
      if (part !== "who asked" && part !== "time") continue;
      // Drawn whole: no line clamp, no ellipsis, and no text beyond its own box, in it or in
      // any element inside it.
      for (const each of [element, ...element.querySelectorAll("*")]) {
        if (!(each instanceof HTMLElement)) continue;
        const style = getComputedStyle(each);
        const clamp = style.getPropertyValue("-webkit-line-clamp");
        if (clamp !== "" && clamp !== "none") cut.push(`the ${part} is clamped to ${clamp}`);
        if (style.textOverflow === "ellipsis") cut.push(`the ${part} draws an ellipsis`);
        if (each.scrollWidth > each.clientWidth + 1 || each.scrollHeight > each.clientHeight + 1) {
          cut.push(
            `the ${part}'s text takes ${each.scrollWidth} × ${each.scrollHeight} in ${each.clientWidth} × ${each.clientHeight}`
          );
        }
      }
    }
    return { boxes, cut: [...new Set(cut)] };
  }, NAME);
}

/** The header once two readings a quarter second apart agree. */
function settled(hand: Hand): Promise<Reading> {
  return settledValue("the NoTooltips header's boxes and uncut text", () => readHeader(hand), {
    intervals: [250],
    timeout: 5_000,
  });
}

/** Each box of `now` that is not where it was in `before`, by more than `SLACK`. */
function moved(before: Reading, now: Reading): string[] {
  const out: string[] = [];
  for (const [part, was] of Object.entries(before.boxes)) {
    const box = now.boxes[part];
    if (box === undefined) {
      out.push(`the ${part} is not drawn`);
      continue;
    }
    for (const field of ["x", "y", "width", "height"] as const) {
      if (Math.abs(box[field] - was[field]) > SLACK) {
        out.push(
          `the ${part}'s ${field} moved from ${was[field].toFixed(1)} to ${box[field].toFixed(1)}`
        );
      }
    }
  }
  return out;
}

/** Sizes the card's ask body to `rem` of content, as `ask-card-badge.e2e.ts` does. */
async function sizeBody(hand: Hand, rem: number): Promise<void> {
  await hand.card.evaluate((card, rem) => {
    const body = card.matches("[data-ask-body]") ? card : card.querySelector("[data-ask-body]");
    if (!(body instanceof HTMLElement)) throw new Error("the card draws no ask body");
    const style = getComputedStyle(body);
    const frame =
      style.boxSizing === "border-box"
        ? Number.parseFloat(style.paddingLeft) +
          Number.parseFloat(style.paddingRight) +
          Number.parseFloat(style.borderLeftWidth) +
          Number.parseFloat(style.borderRightWidth)
        : 0;
    const content = rem * Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
    body.style.width = `${content + frame}px`;
    body.style.maxWidth = "none";
    body.style.minWidth = "0px";
    body.style.flex = "none";
  }, rem);
}

async function headerKept(page: Page, surface: Surface, bodyWidthRem?: number): Promise<void> {
  await page.route(PICTURE_URL, (route) =>
    route.fulfill({
      body: Buffer.from(ONE_PIXEL_PNG, "base64"),
      contentType: "image/png",
      status: 200,
    })
  );
  await seedProject();
  const token = await mintAgentToken(`notooltips ${surface} ${bodyWidthRem ?? "own"}`, "alice");
  const seeded = await seedSurface(surface, { askerTitle: LONG_ASKER_TITLE, askerToken: token });
  // The relative time keeps one label during the row; Date.now advances for the page's reads.
  const { created_at } = await askNow(seeded.askId);
  await page.clock.install({ time: new Date(Date.parse(created_at) + 42 * 60_000) });
  const phone = isPhone(page);
  const hand = await openSurface(page, surface, seeded, phone ? "phone" : "desktop");
  if (bodyWidthRem !== undefined) await sizeBody(hand, bodyWidthRem);
  await expect(hand.frame.locator(NAME)).toContainText(LONG_ASKER_TITLE);
  await expect(hand.frame.locator("[data-ask-card-asked]")).toContainText("(for alice)");
  await hand.grab();
  const before = await settled(hand);
  expect(before.cut, "before Rewrite: the name and the time are drawn whole").toEqual([]);

  const broken: { options: { label: string }[] } = JSON.parse(await keptRewrite(seeded.askId));
  broken.options[1].label = "Move it first";
  await setModelRules([rewriteRule(JSON.stringify(broken), { delayMs: HOLD_MS })]);
  if (phone) {
    await pressMenuItem(hand.card, "rewrite");
  } else {
    await page.keyboard.press("r");
  }
  const badge = badgeOf(hand.frame);
  await expect(badge).toHaveText("Rewriting…");
  const rewriting = await settled(hand);
  expect.soft(rewriting.cut, "in Rewriting…: the name and the time are drawn whole").toEqual([]);
  expect.soft(moved(before, rewriting), "in Rewriting…: nothing moved").toEqual([]);

  await expect(badge).toHaveText("Rewrite failed", { timeout: 20_000 });
  const failed = await settled(hand);
  expect.soft(failed.cut, "in Rewrite failed: the name and the time are drawn whole").toEqual([]);
  expect.soft(moved(before, failed), "in Rewrite failed: nothing moved").toEqual([]);

  const was = await badge.evaluate((element) => {
    const wrapper = element.parentElement;
    if (wrapper === null) throw new Error("the badge has no parent element");
    const display = wrapper.style.display;
    wrapper.style.display = "none";
    return display;
  });
  try {
    const gone = await settled(hand);
    expect.soft(moved(before, gone), "with the badge's wrapper hidden: nothing moved").toEqual([]);
  } finally {
    await badge.evaluate((element, display) => {
      if (element.parentElement !== null) element.parentElement.style.display = display;
    }, was);
  }
}

for (const surface of ISSUE_PAGE_SURFACES) {
  // It carries `@phone` because the phone's own screen draws the ask body narrower than 32rem,
  // where the `NoTooltips` header takes its narrow rows (`AskHeader.tsx`'s `LED`), which no
  // `chromium` row reads with a badge: this row's `chromium` run is at 1440 px, the next at 32rem.
  // SLOW(>=2s): a token, a seed, the issue page, and a rewrite the stand-in holds for 3 s.
  test(`inside NoTooltips the ${surface}'s long asker name and time are never cut, and the rewrite badge moves neither @phone`, async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice");
    try {
      await headerKept(await alice.newPage(), surface);
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): a token, a seed, the issue page, and a rewrite the stand-in holds for 3 s.
  test(`inside NoTooltips, at exactly 32rem of ask body, the ${surface}'s long asker name and time are never cut, and the rewrite badge moves neither`, async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice");
    try {
      await headerKept(await alice.newPage(), surface, 32);
    } finally {
      await alice.close();
    }
  });
}
