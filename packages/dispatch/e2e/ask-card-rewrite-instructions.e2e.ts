/** @stack real The server rewrites in the background through the stand-in, following the
 *  instructions the page sends, and the page follows its quiet events over the live socket; the
 *  request's body, the run's state and the rule that stopped or kept a change are the server's. */

import { requestApproval } from "./api";
import {
  askNow,
  asTester,
  badgeOf,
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

/**
 * Rewrite with instructions (check c-card of dispatch://INFRA-8756), in the Inbox's reading
 * column and drawer, an issue's Conversation tab and a document's decision block, each at 1280 px
 * here and at 390 px in `iphone` (`@phone`): Shift+R, and the chevron's Rewrite with
 * instructions…, open a box above the question with the focus in its field; Escape closes it and
 * sends nothing; Enter and the ready choice Shorter each send the instructions as the request's
 * body, close the box, and the badge reads Rewriting… and then Rewritten; Escape and a send give
 * the focus back to the card's Rewrite control; the box refuses 2,001 characters; a run whose
 * stand-in reply changes an option's label reads Rewrite failed with the rule's sentence in its
 * tooltip, and below 1280 px on a line under the badge, and a press on that badge opens the box
 * with the instructions selected. `r` sends a Rewrite with no body, and an approval request's menu
 * has no such item. A run whose reply kept a label its instructions asked to change reads
 * Rewritten, its tooltip naming the rule first. The two rows of a ready choice pressed as Safari
 * presses run in WebKit too, at 1280 px (`webkit`) and 390 px (`webkit-iphone`).
 *
 * At the commit before the change (S2a, e6d4034e) every row of this file fails but the `r` rows
 * and the approval rows: its menu has no Rewrite with instructions…, and Shift+R opens nothing.
 */

const INSTRUCTION_SURFACES: readonly Surface[] = [
  "reading pane",
  "inbox row",
  "conversation",
  "decision block",
];

/** The width of the desktop half of each row; `iphone`'s own screen is the phone's half. */
const DESKTOP_WIDTH = 1280;

/** What the person types, the instructions the ready choice Shorter sends (the box's words,
 *  `REWRITE_INSTRUCTIONS_WORDS`), and an instruction that asks a rewrite to change an option's
 *  label, which no rewrite does. */
const TYPED = "shorter, keep the term lease mirror";
const SHORTER = "Make it shorter.";
const RELABEL = "Rename the option Run it first to Go first.";
/** The sentence of the rule of what a rewrite keeps that a changed label breaks
 *  (`reviewer.KeepOptionLabels.Sentence()`). */
const LABEL_RULE = "A rewrite keeps each option's label.";
/** The question's own line after each run of a row: Enter's, Shorter's, and the run whose reply
 *  changes a label, which is not applied. */
const BY_TYPED = "Audit the flip first, or move the ledger first and audit after?";
const BY_SHORTER = "Audit first, or move first?";
const BY_RELABEL = "Audit the ledger first?";

/** The stand-in's rewrite of the ask `askId` whose question's line `from` reads `to`, for the run
 *  of `instructions`. */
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

/** Opens `surface` on `seeded` at the row's width: 1280 px, or the phone's own screen. */
function openAtWidth(page: Page, surface: Surface, seeded: Seeded): Promise<Hand> {
  return openSurface(page, surface, seeded, isPhone(page) ? "phone" : "desktop", {
    width: DESKTOP_WIDTH,
  });
}

/** The path of the ask's Rewrite route: a Rewrite's with no `body`, and with one the route of a
 *  Rewrite with instructions, which a build that does not serve it answers 404. */
function rewritePath(askId: string, body: unknown): string {
  return `/api/v1/asks/${askId}/${body === null ? "rewrites" : "instructed-rewrites"}`;
}

/** Whether `request` is a POST of either of the ask's Rewrite routes. */
function isRewriteOf(askId: string, request: Request): boolean {
  const path = new URL(request.url()).pathname;
  return (
    request.method() === "POST" &&
    (path === rewritePath(askId, null) || path === rewritePath(askId, {}))
  );
}

/** Every POST of the ask's Rewrite routes the page sends from now on, by its body: the JSON it
 *  carries, or null where it carries none. */
function rewritesSent(page: Page, askId: string): (string | null)[] {
  const sent: (string | null)[] = [];
  page.on("request", (request) => {
    if (isRewriteOf(askId, request)) sent.push(request.postData());
  });
  return sent;
}

/** The box a Rewrite's instructions are typed in, on what draws the card in hand (`Hand.frame`):
 *  the card itself, or a decision block's frame, whose header holds the box above the document's
 *  question; and its field. */
function instructionsBox(hand: Hand): { box: Locator; field: Locator } {
  const box = hand.frame.locator("[data-rewrite-instructions]");
  return { box, field: box.locator("[data-rewrite-instructions-field]") };
}

/** The box stands between the card's header and the question, above the question, with the focus
 *  in its field. */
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

/** Makes `press`, which sends a Rewrite of the ask, and checks the request's route and body - the
 *  JSON `body` to the route of instructions, or none to Rewrite's where it is null - its `202`, the
 *  box closed, the focus back on the card's Rewrite control after a send from the box, and the
 *  badge reading Rewriting… and then Rewritten over the question's new line `line`. */
async function sendsRewrite(
  page: Page,
  hand: Hand,
  askId: string,
  press: () => Promise<void>,
  body: unknown,
  line: string
): Promise<void> {
  const answered = page.waitForResponse((response) => isRewriteOf(askId, response.request()));
  await press();
  const response = await answered;
  expect(response.status()).toBe(202);
  expect(new URL(response.url()).pathname).toBe(rewritePath(askId, body));
  const sent = response.request().postData();
  expect(sent === null ? null : JSON.parse(sent)).toEqual(body);
  await expect(instructionsBox(hand).box).toHaveCount(0);
  if (body !== null) await expect(rewriteControl(hand)).toBeFocused();
  const badge = badgeOf(hand.frame);
  await expect(badge).toHaveText("Rewriting…");
  await expect(badge).toHaveText("Rewritten", { timeout: 20_000 });
  await expect(hand.question).toContainText(line);
}

/** The card's Rewrite control: the button of the menu that holds Rewrite and Rewrite with
 *  instructions…, which takes the focus back from the box after Escape and after a send. */
function rewriteControl(hand: Hand): Locator {
  return hand.card.locator("[data-ask-menu-button]");
}

/** The line under the badge that says the rule which stopped or kept a run of instructions: drawn
 *  below 1280 px, where a touch screen draws no tooltip, and hidden at 1280 px. */
async function expectRuleLine(page: Page, hand: Hand, rule: string): Promise<void> {
  const line = hand.frame.locator("[data-ask-rewrite-rule]");
  if (isPhone(page)) {
    await expect(line).toBeVisible();
    await expect(line).toHaveText(new RegExp(`^${literal(rule)}`));
    const drawn = await line.boundingBox();
    const badge = await badgeOf(hand.frame).boundingBox();
    expect(drawn !== null && badge !== null && drawn.y >= badge.y + badge.height - 1).toBe(true);
  } else {
    await expect(line).toBeHidden();
  }
}

/** The stand-in's reply to the run of `RELABEL`: the question's line `from` rewritten, and the
 *  first option's label changed, which no rewrite may do. */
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

/** Rewrite with instructions on one surface: Shift+R and Escape, the chevron's item, Enter,
 *  Shorter, 2,001 characters refused, and a run the rules stop, offered back from its badge. */
async function instructionsOn(page: Page, surface: Surface): Promise<void> {
  await seedProject();
  const seeded = await seedSurface(surface);
  const hand = await openAtWidth(page, surface, seeded);
  const sent = rewritesSent(page, seeded.askId);
  const { box, field } = instructionsBox(hand);
  await expect(box).toHaveCount(0);

  // Shift+R opens the box above the question with the focus in its field; Escape closes it, keeps
  // what it holds, and sends nothing.
  await hand.grab();
  await page.keyboard.press("Shift+R");
  await expectOpenAboveQuestion(hand);
  await field.fill("draft");
  await page.keyboard.press("Escape");
  await expect(box).toHaveCount(0);
  await expect(rewriteControl(hand)).toBeFocused();

  // The chevron's Rewrite with instructions…, right after Rewrite under its key, does the same.
  await hand.card.locator("[data-ask-menu-button]").click();
  const items = page.locator("[data-ask-menu] [data-ask-menu-item]");
  await expect(items.nth(0)).toHaveAttribute("data-ask-menu-item", "rewrite");
  const item = items.nth(1);
  await expect(item).toHaveAttribute("data-ask-menu-item", "rewrite-with-instructions");
  await expect(item).toContainText("Rewrite with instructions…");
  await expect(item.locator("kbd")).toHaveText("⇧R");
  await item.click();
  await expectOpenAboveQuestion(hand);
  await expect(field).toHaveValue("draft");
  // The barrier: a write let through by either opening had left before this read is answered.
  await page.evaluate(() => fetch("/auth/whoami").then(({ status }) => status));
  expect(sent).toEqual([]);

  // Enter sends what the box holds.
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

  // A ready choice sends its own instructions at once.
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

  // The box refuses more than 2,000 characters, and sends nothing.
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

  // A reply that changes an option's label is not applied: the badge names the rule, and a press
  // on it opens the box with the instructions selected.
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
  await expect(badge).toHaveAttribute(
    "title",
    new RegExp(`^${literal(LABEL_RULE)} .* Change the instructions \\(Shift\\+R\\)$`)
  );
  await expectRuleLine(page, hand, LABEL_RULE);
  await expect(hand.question).toContainText(BY_SHORTER);
  await badge.click();
  await expectOpenAboveQuestion(hand);
  await expect(field).toHaveValue(RELABEL);
  expect(
    await field.evaluate((node: HTMLTextAreaElement) => [node.selectionStart, node.selectionEnd])
  ).toEqual([0, RELABEL.length]);
  expect((await askNow(seeded.askId)).question).toContain(BY_SHORTER);
}

for (const surface of INSTRUCTION_SURFACES) {
  // SLOW(>=2s): a seed, a page, three rewrites the stand-in holds for a moment each, and a refused
  // one.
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

// Safari focuses no button a pointer press lands on: a press on a ready choice walks the focus
// out of the box unless the box keeps it, and a box that closes then loses the choice's click.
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

// The same press as Safari makes it, in three steps: the pointer moves onto Shorter, goes down and
// comes up. Safari, and Firefox on macOS, give a button no focus on the press: its default action
// blurs the field to the page, and the button takes the click at the release. The page's own
// handlers run first; a press of a ready choice that none of them prevented blurs the field here.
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
    // The box stands open above the question with the focus in its field (checked above), and
    // nothing moves it until the press: one instant's box is where the pointer goes.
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

// The box a failed run reopens holds its instructions selected; a person who moves the caret
// first, then types, puts every key where the caret stands.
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
    await badge.click();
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
    // The drawer draws every row as its own card, an approval request's too.
    await page.goto("/agents");
    await peekTrigger(page).click();
    const card = drawer(page).locator(`[data-inbox-row="${id}"] [data-ask-card="${id}"]`);
    await expect(card).toBeVisible();
    await card.locator("[data-ask-menu-button]").click();
    const items = page.locator("[data-ask-menu] [data-ask-menu-item]");
    // The menu is drawn, with its items, before its absence of one is read.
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

/** Instructions that ask for a change a rewrite does not make, and the stand-in's reply to them,
 *  which keeps the labels and names the rule that kept them (`kept`). */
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
    const badge = badgeOf(hand.frame);
    await expect(badge).toHaveAttribute("title", `${LABEL_RULE} Show the original wording (w)`);
    await expectRuleLine(page, hand, LABEL_RULE);
    expect((await askNow(seeded.askId)).rewrite).toMatchObject({
      reason: LABEL_RULE,
      state: "rewritten",
    });
    await expect(hand.card.locator("fieldset")).toContainText(OPTIONS[0]?.label ?? "");
  } finally {
    await alice.close();
  }
});
