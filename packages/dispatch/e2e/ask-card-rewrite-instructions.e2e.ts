/** @stack real The server rewrites in the background through the stand-in, following the
 *  instructions the page sends, and the page follows its quiet events over the live socket; the
 *  request's body, the run's state and the rule that stopped or kept a change are the server's. */

import { requestApproval } from "./api";
import {
  askNow,
  asTester,
  badgeOf,
  badgeTipOf,
  type Hand,
  instructed,
  keptRewrite,
  OPTIONS,
  openSurface,
  QUESTION,
  REWRITTEN,
  rewriteCalls,
  rewriteRule,
  type Seeded,
  type Surface,
  seedProject,
  seedSurface,
  withKept,
} from "./ask-card";
import { literal } from "./dashboard-support";
import type { FakeModelRule } from "./fake-model";
import { setModelRules } from "./fake-model-helpers";
import { drawer, peekTrigger } from "./inbox-drawer";
import { isPhone } from "./reading-pane";
import { safariPress } from "./safari-press";
import { expect, type Locator, type Page, type Request, test } from "./test";
import { asUser } from "./users";

const INSTRUCTION_SURFACES: readonly Surface[] = [
  "reading pane",
  "inbox row",
  "conversation",
  "decision block",
];

const DESKTOP_WIDTH = 1280;

const TYPED = "shorter, keep the term lease mirror";
const SHORTER = "Make it shorter.";
const RELABEL = "Rename the option Run it first to Go first.";
const LABEL_RULE = "A rewrite keeps each option's label.";
const BY_TYPED = "Audit the flip first, or move the ledger first and audit after?";
const BY_SHORTER = "Audit first, or move first?";
const BY_RELABEL = "Audit the ledger first?";

async function instructedRule(
  askId: string,
  instructions: string,
  from: string,
  to: string
): Promise<FakeModelRule> {
  return rewriteRule(withKept(await keptRewrite(askId, (question) => question.replace(from, to))), {
    contains: instructed(instructions),
    delayMs: 1_000,
  });
}

function openAtWidth(page: Page, surface: Surface, seeded: Seeded): Promise<Hand> {
  return openSurface(page, surface, seeded, isPhone(page) ? "phone" : "desktop", {
    width: DESKTOP_WIDTH,
  });
}

function rewritePath(askId: string, body: unknown): string {
  return `/api/v2/asks/${askId}/${body === null ? "rewrites" : "instructed-rewrites"}`;
}

function isRewriteOf(askId: string, request: Request): boolean {
  const path = new URL(request.url()).pathname;
  return (
    request.method() === "POST" &&
    (path === rewritePath(askId, null) || path === rewritePath(askId, {}))
  );
}

function rewritesSent(page: Page, askId: string): (string | null)[] {
  const sent: (string | null)[] = [];
  page.on("request", (request) => {
    if (isRewriteOf(askId, request)) sent.push(request.postData());
  });
  return sent;
}

function instructionsBox(hand: Hand): { box: Locator; field: Locator } {
  const box = hand.frame.locator("[data-rewrite-instructions]");
  return { box, field: box.locator("[data-rewrite-instructions-field]") };
}

async function expectOpenAboveQuestion(hand: Hand): Promise<void> {
  const { box, field } = instructionsBox(hand);
  await expect(field).toBeFocused();
  await expect
    .poll(
      async () => {
        const drawn = await box.boundingBox();
        const question = await hand.question.boundingBox();
        return drawn !== null && question !== null && drawn.y + drawn.height <= question.y + 1;
      },
      { message: "the box stands above the question" }
    )
    .toBe(true);
}

async function observeBadge(hand: Hand): Promise<() => Promise<string[]>> {
  const record = await hand.frame.evaluateHandle((frame) => {
    const words: string[] = [];
    const observer = new MutationObserver(() => {
      const text = frame.querySelector("[data-ask-rewrite]")?.textContent?.trim();
      if (text && text !== words.at(-1)) words.push(text);
    });
    observer.observe(frame, { characterData: true, childList: true, subtree: true });
    return { observer, words };
  });
  return async () => {
    const words = await record.evaluate(({ observer, words }) => {
      observer.disconnect();
      return words;
    });
    await record.dispose();
    return words;
  };
}

async function sendsRewrite(
  page: Page,
  hand: Hand,
  askId: string,
  press: () => Promise<void>,
  body: unknown,
  line: string
): Promise<void> {
  const answered = page.waitForResponse((response) => isRewriteOf(askId, response.request()));
  const readBadge = await observeBadge(hand);
  await press();
  const response = await answered;
  expect(response.status()).toBe(202);
  expect(new URL(response.url()).pathname).toBe(rewritePath(askId, body));
  const sent = response.request().postData();
  expect(sent === null ? null : JSON.parse(sent)).toEqual(body);
  await expect(instructionsBox(hand).box).toHaveCount(0);
  if (body !== null) await expect(rewriteControl(hand)).toBeFocused();
  const badge = badgeOf(hand.frame);
  await expect(badge).toHaveText("Rewritten", { timeout: 20_000 });
  const words = await readBadge();
  const running = words.indexOf("Rewriting…");
  expect(running, "the frame drew the pending badge").toBeGreaterThanOrEqual(0);
  expect(words.lastIndexOf("Rewritten")).toBeGreaterThan(running);
  await expect(hand.question).toContainText(line);
}

function rewriteControl(hand: Hand): Locator {
  return hand.card.locator("[data-ask-menu-button]");
}

const FRAMED_SURFACES: readonly Surface[] = ["inbox row", "reading pane"];

async function expectRuleLine(
  page: Page,
  hand: Hand,
  surface: Surface,
  rule: string
): Promise<void> {
  const line = hand.frame.locator("[data-ask-rewrite-rule]");
  const badge = badgeOf(hand.frame);
  if (FRAMED_SURFACES.includes(surface)) {
    await expect(line, "the framed card draws no rule row of its own").toHaveCount(0);
    await badge.click();
    await expect(page.locator("[data-ask-rewrite-reason]")).toHaveText(
      new RegExp(`^${literal(rule)}`)
    );
    await page.keyboard.press("Escape");
    await expect(badge).toHaveAttribute("aria-expanded", "false");
    return;
  }
  if (isPhone(page)) {
    await expect(line).toBeVisible();
    await expect(line).toHaveText(new RegExp(`^${literal(rule)}`));
    const gap = await hand.frame.evaluate((frame) => {
      const [badge, rule] = ["[data-ask-rewrite]", "[data-ask-rewrite-rule]"].map((part) =>
        frame.querySelector(part)?.getBoundingClientRect()
      );
      if (!badge?.height || !rule?.height) return null;
      return rule.top - badge.bottom;
    });
    expect(gap, "the rule stands under the badge").toBeGreaterThanOrEqual(-1);
  } else {
    await expect(line).toBeHidden();
  }
}

async function pressBadgeAction(page: Page, hand: Hand, surface: Surface): Promise<void> {
  await badgeOf(hand.frame).click();
  if (FRAMED_SURFACES.includes(surface)) await page.locator("[data-ask-rewrite-act]").click();
}

async function relabelRule(askId: string, from: string): Promise<FakeModelRule> {
  const reply = JSON.parse(
    await keptRewrite(askId, (question) => question.replace(from, BY_RELABEL))
  ) as { options: { label: string }[] };
  const [first, ...rest] = reply.options;
  return rewriteRule(
    withKept(JSON.stringify({ ...reply, options: [{ ...first, label: "Go first" }, ...rest] })),
    { contains: instructed(RELABEL), delayMs: 500 }
  );
}

async function instructionsOn(page: Page, surface: Surface): Promise<void> {
  await seedProject();
  const seeded = await seedSurface(surface);
  const hand = await openAtWidth(page, surface, seeded);
  const sent = rewritesSent(page, seeded.askId);
  const { box, field } = instructionsBox(hand);
  await expect(box).toHaveCount(0);

  await hand.grab();
  await page.keyboard.press("Shift+R");
  await expectOpenAboveQuestion(hand);
  await expect(
    page.getByText("Enter sends · Esc closes", { exact: true }),
    "the box draws no line of keys"
  ).toHaveCount(0);
  await field.fill("draft");
  await page.keyboard.press("Escape");
  await expect(box).toHaveCount(0);
  await expect(rewriteControl(hand)).toBeFocused();

  await hand.card.locator("[data-ask-menu-button]").click();
  const items = page.locator("[data-ask-menu] [data-ask-menu-item]");
  await expect(items.nth(0)).toHaveAttribute("data-ask-menu-item", "rewrite");
  const item = items.nth(1);
  await expect(item).toHaveAttribute("data-ask-menu-item", "rewrite-with-instructions");
  await expect(item).toContainText("Rewrite with instructions…");
  await expect(item.locator("kbd")).toHaveText("R");
  await expect(item.locator('kbd svg[data-icon="shift"]')).toHaveCount(1);
  await page.keyboard.press("Escape");
  await expect(page.locator("[data-ask-menu]"), "Escape closes the menu").toHaveCount(0);
  await hand.card.locator("[data-ask-menu-button]").click();
  await item.click();
  await expectOpenAboveQuestion(hand);
  await expect(field).toHaveValue("draft");
  await page.evaluate(() => fetch("/auth/whoami").then(({ status }) => status));
  expect(sent).toEqual([]);

  await setModelRules([await instructedRule(seeded.askId, TYPED, QUESTION, BY_TYPED)]);
  await field.fill(TYPED);
  await sendsRewrite(
    page,
    hand,
    seeded.askId,
    () => page.keyboard.press("Enter"),
    { instructions: TYPED },
    BY_TYPED
  );
  const editRecord = hand.card.locator("p", { hasText: /^Edited / });
  await expect(editRecord, "the first rewrite leaves no edit record").toHaveCount(0);

  await setModelRules([await instructedRule(seeded.askId, SHORTER, BY_TYPED, BY_SHORTER)]);
  await hand.grab();
  await page.keyboard.press("Shift+R");
  await expectOpenAboveQuestion(hand);
  await expect(field).toHaveValue("");
  await sendsRewrite(
    page,
    hand,
    seeded.askId,
    () => box.locator('[data-rewrite-instructions-choice="shorter"]').click(),
    { instructions: SHORTER },
    BY_SHORTER
  );

  await hand.grab();
  await page.keyboard.press("Shift+R");
  await expectOpenAboveQuestion(hand);
  await field.fill("a".repeat(2_001));
  await expect(box.locator("[data-rewrite-instructions-count]")).toHaveText("2,001 / 2,000");
  await page.keyboard.press("Enter");
  await expect(box.locator("[data-rewrite-instructions-refusal]")).toHaveText(
    "Instructions hold at most 2,000 characters"
  );
  await page.evaluate(() => fetch("/auth/whoami").then(({ status }) => status));
  expect(sent).toHaveLength(2);

  await setModelRules([await relabelRule(seeded.askId, BY_SHORTER)]);
  await field.fill(RELABEL);
  const answered = page.waitForResponse((response) =>
    isRewriteOf(seeded.askId, response.request())
  );
  await page.keyboard.press("Enter");
  expect(JSON.parse((await answered).request().postData() ?? "null")).toEqual({
    instructions: RELABEL,
  });
  const badge = badgeOf(hand.frame);
  await expect(badge).toHaveText("Rewrite failed", { timeout: 20_000 });
  await expect(badgeTipOf(hand.frame)).toHaveAttribute(
    "title",
    new RegExp(`^${literal(LABEL_RULE)} .* Change the instructions \\(Shift\\+R\\)$`)
  );
  await expectRuleLine(page, hand, surface, LABEL_RULE);
  await expect(hand.question).toContainText(BY_SHORTER);
  await expect(editRecord, "the failed run leaves the card's one edit record").toHaveCount(1);
  await pressBadgeAction(page, hand, surface);
  await expectOpenAboveQuestion(hand);
  await expect(field).toHaveValue(RELABEL);
  expect(
    await field.evaluate((node: HTMLTextAreaElement) => [node.selectionStart, node.selectionEnd])
  ).toEqual([0, RELABEL.length]);
  expect((await askNow(seeded.askId)).question).toContain(BY_SHORTER);
}

for (const surface of INSTRUCTION_SURFACES) {
  // SLOW(>=2s): a seed, a page, three rewrites the stand-in holds for a moment each, and a refused
  test(`Rewrite with instructions on the ${surface} opens its box above the question, sends what it holds, and offers back what the rules stopped @phone`, async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice");
    try {
      await instructionsOn(await alice.newPage(), surface);
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): a seed, a page and a rewrite the stand-in holds for a moment.
  test(`r on the ${surface} sends a Rewrite with no instructions @phone`, async ({ browser }) => {
    await seedProject();
    const seeded = await seedSurface(surface);
    await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { delayMs: 1_000 })]);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const hand = await openAtWidth(page, surface, seeded);
      await sendsRewrite(
        page,
        hand,
        seeded.askId,
        async () => {
          await hand.grab();
          await page.keyboard.press("r");
        },
        null,
        REWRITTEN
      );
      const calls = await rewriteCalls();
      expect(calls).toHaveLength(1);
      expect(calls[0]?.text).not.toContain("<reader_instructions>");
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): a seed, a page and a rewrite the stand-in holds for a moment.
test("a ready choice pressed as Safari presses it sends its instructions @webkit @phone", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setModelRules([await instructedRule(seeded.askId, SHORTER, QUESTION, BY_SHORTER)]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openAtWidth(page, "reading pane", seeded);
    await hand.grab();
    await page.keyboard.press("Shift+R");
    await expectOpenAboveQuestion(hand);
    const { box } = instructionsBox(hand);
    await sendsRewrite(
      page,
      hand,
      seeded.askId,
      () =>
        safariPress(box.locator('[data-rewrite-instructions-choice="shorter"]'), {
          honoursPage: true,
        }),
      { instructions: SHORTER },
      BY_SHORTER
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a seed, a page and a rewrite.
test("a ready choice pressed the Safari way, a move, a press and a release, still sends its words @webkit @phone", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setModelRules([await instructedRule(seeded.askId, SHORTER, QUESTION, BY_SHORTER)]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openAtWidth(page, "reading pane", seeded);
    const sent = rewritesSent(page, seeded.askId);
    await hand.grab();
    await page.keyboard.press("Shift+R");
    await expectOpenAboveQuestion(hand);
    await page.evaluate(() => {
      window.addEventListener("mousedown", (event) => {
        const target = event.target;
        if (!(target instanceof Element) || !target.closest("[data-rewrite-instructions-choice]")) {
          return;
        }
        if (event.defaultPrevented) return;
        event.preventDefault();
        const focused = document.activeElement;
        if (focused instanceof HTMLElement) focused.blur();
      });
    });
    const choice = instructionsBox(hand).box.locator(
      '[data-rewrite-instructions-choice="shorter"]'
    );
    const drawn = await choice.boundingBox();
    if (drawn === null) throw new Error("Shorter is not drawn");
    await page.mouse.move(drawn.x + drawn.width / 2, drawn.y + drawn.height / 2);
    await page.mouse.down();
    await page.mouse.up();
    await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
    expect(sent, "the press of Shorter sent its words").toEqual([
      JSON.stringify({ instructions: SHORTER }),
    ]);
    await expect(hand.question).toContainText(BY_SHORTER);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a seed, a page and a refused rewrite.
test("in a box a failed run reopens, the keys typed after a move of the caret go where it stands @phone", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setModelRules([await relabelRule(seeded.askId, QUESTION)]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openAtWidth(page, "reading pane", seeded);
    const { field } = instructionsBox(hand);
    await hand.grab();
    await page.keyboard.press("Shift+R");
    await expectOpenAboveQuestion(hand);
    await field.fill(RELABEL);
    await page.keyboard.press("Enter");
    const badge = badgeOf(hand.frame);
    await expect(badge).toHaveText("Rewrite failed", { timeout: 20_000 });
    await pressBadgeAction(page, hand, "reading pane");
    await expectOpenAboveQuestion(hand);
    await expect(field).toHaveValue(RELABEL);
    await page.keyboard.press("Control+Home");
    await page.keyboard.type("Please ");
    await expect(field).toHaveValue(`Please ${RELABEL}`);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a seed, an approval request, and the drawer.
test("an approval request's menu holds no Rewrite with instructions…, and Shift+R opens nothing @phone", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("conversation");
  const approval = await requestApproval(
    seeded.artifactId,
    { summary: "The flip audit plan." },
    asTester
  );
  const id = approval.ask?.id ?? "";
  expect(id).not.toBe("");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    if (!isPhone(page)) await page.setViewportSize({ height: 900, width: DESKTOP_WIDTH });
    const sent = rewritesSent(page, id);
    await page.goto("/agents");
    await peekTrigger(page).click();
    const card = drawer(page).locator(`[data-inbox-row="${id}"] [data-ask-card="${id}"]`);
    await expect(card).toBeVisible();
    await card.locator("[data-ask-menu-button]").click();
    const items = page.locator("[data-ask-menu] [data-ask-menu-item]");
    await expect(items.first()).toBeVisible();
    expect(
      await items.evaluateAll((all) => all.map((one) => one.getAttribute("data-ask-menu-item")))
    ).toEqual(["hand-on", "define"]);
    await page.keyboard.press("Escape");
    const option = card.locator("[data-ask-option]").first();
    await option.focus();
    await expect(option).toBeFocused();
    await page.keyboard.press("Shift+R");
    await page.evaluate(() => fetch("/auth/whoami").then(({ status }) => status));
    await expect(card.locator("[data-rewrite-instructions]")).toHaveCount(0);
    expect(sent).toEqual([]);
  } finally {
    await alice.close();
  }
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  // SLOW(>=2s): a seed, a page and the card's rewrite box opened.
  test("at 1280 px the ready choices that stand on two lines share no touch target", async ({
    page,
  }) => {
    await seedProject();
    const hand = await openAtWidth(page, "reading pane", await seedSurface("reading pane"));
    await hand.grab();
    await page.keyboard.press("Shift+R");
    const { box } = instructionsBox(hand);
    await expect(box).toBeVisible();
    const targets = await box.evaluate((node) => {
      node.style.cssText = "flex: none; width: 220px";
      return [...node.querySelectorAll("[data-rewrite-instructions-choice]")].map((choice) => {
        const face = choice.getBoundingClientRect();
        const height = Math.max(
          face.height,
          Number.parseFloat(getComputedStyle(choice, "::before").height)
        );
        const middle = face.top + face.height / 2;
        return { bottom: middle + height / 2, height, top: middle - height / 2 };
      });
    });
    for (const { height } of targets) expect(height).toBeGreaterThanOrEqual(44);
    const [first] = targets;
    const under = targets.filter(({ top }) => first !== undefined && top > first.top + 1);
    expect(under.length, "a choice stands on a second line").toBeGreaterThan(0);
    for (const { top } of under) expect(top).toBeGreaterThanOrEqual(first?.bottom ?? Infinity);
  });
});

const KEEP_LABELS = "Rename the option Ship it to Ship now.";

// SLOW(>=2s): a seed, a page and a rewrite the stand-in holds for a moment.
test("a run whose reply kept a label its instructions asked to change reads Rewritten, its tooltip naming the rule @phone", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setModelRules([
    rewriteRule(withKept(await keptRewrite(seeded.askId), ["option_labels"]), {
      contains: instructed(KEEP_LABELS),
      delayMs: 1_000,
    }),
  ]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openAtWidth(page, "reading pane", seeded);
    await hand.grab();
    await page.keyboard.press("Shift+R");
    await expectOpenAboveQuestion(hand);
    await instructionsBox(hand).field.fill(KEEP_LABELS);
    await sendsRewrite(
      page,
      hand,
      seeded.askId,
      () => page.keyboard.press("Enter"),
      { instructions: KEEP_LABELS },
      REWRITTEN
    );
    await expect(badgeTipOf(hand.frame)).toHaveAttribute(
      "title",
      `${LABEL_RULE} Show the original wording (w)`
    );
    await expectRuleLine(page, hand, "reading pane", LABEL_RULE);
    expect((await askNow(seeded.askId)).rewrite).toMatchObject({
      reason: LABEL_RULE,
      state: "rewritten",
    });
    await expect(hand.card.locator("fieldset")).toContainText(OPTIONS[0]?.label ?? "");
  } finally {
    await alice.close();
  }
});
