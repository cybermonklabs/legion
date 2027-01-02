/** @stack real Each key of the card writes or reads the server: a rewrite through the stand-in, an ask back,
 *  a hand-on, a decline, a definition, and the Reaches list the server and the fake Envoy
 *  answer. */

import { setInterests, setLiveSessions } from "./agents";
import { createComment, getAsk, getIssue, listAskFollowers, requestApproval } from "./api";
import {
  askNow,
  asTester,
  badgeOf,
  defineRule,
  type Hand,
  ISSUE_PAGE_SURFACES,
  keptRewrite,
  openCardRecipients,
  openSurface,
  rewriteRule,
  type Seeded,
  SURFACES,
  type Surface,
  seedProject,
  seedSurface,
  selectWords,
  TESTER,
} from "./ask-card";
import { setModelRules } from "./fake-model-helpers";
import { blankPlaces, withFontlessPage } from "./fontless";
import { handOnPerson } from "./hand-on";
import { drawer, peekTrigger } from "./inbox-drawer";
import { inboxPane, inboxRow, paneScroller, readingViewOf } from "./inbox-pane";
import { expectClearPresses } from "./press-areas";
import { expect, type Locator, type Page, test } from "./test";
import { assertNoSidewaysScroll } from "./unclipped";
import { asUser } from "./users";

const GROUPS = [
  [
    ["rewrite", "Rewrite", "r"],
    ["rewrite-with-instructions", "Rewrite with instructions…", "⇧R"],
    ["hand-on", "Hand this question to…", "a"],
  ],
  [["decline", "Decline to answer", "n"]],
  [["define", "Define selected words", "d"]],
] as const;

type MenuItem = readonly [string, string, string];

function menu(page: Page): Locator {
  return page.locator("[data-ask-menu]");
}

const ALL_SURFACES: readonly Surface[] = [...SURFACES, ...ISSUE_PAGE_SURFACES];

const INBOX_SURFACES: readonly Surface[] = ["inbox row", "reading pane", "reply thread"];

async function expectOneSplitButton(
  card: Locator,
  framed: boolean,
  footDecline = framed
): Promise<void> {
  await expect(card.locator('[data-control="split-button"]')).toHaveCount(1);
  await expect(card.locator("[data-ask-action]")).toHaveCount(1);
  await expect(card.locator("[data-ask-menu-button]")).toHaveCount(1);
  await expect(card.locator('[aria-haspopup="menu"]')).toHaveCount(framed ? 2 : 1);
  await expect(card.locator('[data-ask-card-head] [aria-haspopup="menu"]')).toHaveCount(
    framed ? 1 : 0
  );
  await expect(
    card.locator('[data-ask-card-head] [data-ask-more][aria-haspopup="menu"]')
  ).toHaveCount(framed ? 1 : 0);
  await expect(card.locator("[data-ask-card-head] [data-ask-menu-button]")).toHaveCount(0);
  await expect(card.getByRole("button", { name: /Decline/ })).toHaveCount(footDecline ? 1 : 0);
  if (footDecline) {
    await expect(card.locator("[data-ask-box-controls] [data-ask-decline]")).toHaveAccessibleName(
      "Decline to answer"
    );
  }
  await expect(card).not.toContainText("Asked of");
}

async function expectMenu(
  page: Page,
  card: Locator,
  groups: readonly (readonly MenuItem[])[],
  defineRefused = true
): Promise<void> {
  await card.locator("[data-ask-menu-button]").click();
  await expect(menu(page)).toBeVisible();
  const drawn = await menu(page)
    .locator(":scope > [role=group]")
    .evaluateAll((all) =>
      all.map((group) =>
        [...group.querySelectorAll("[data-ask-menu-item]")].map((item) =>
          item.getAttribute("data-ask-menu-item")
        )
      )
    );
  expect(drawn).toEqual(groups.map((group) => group.map(([id]) => id)));
  for (const [id, label, key] of groups.flat()) {
    const item = menu(page).locator(`[data-ask-menu-item="${id}"]`);
    await expect(item).toContainText(label);
    const shifted = key.startsWith("⇧");
    await expect(item.locator("kbd")).toHaveText(shifted ? key.slice(1) : key);
    await expect(item.locator('kbd svg[data-icon="shift"]')).toHaveCount(shifted ? 1 : 0);
  }
  const define = menu(page).locator('[data-ask-menu-item="define"]');
  if (defineRefused) await expect(define).toBeDisabled();
  else await expect(define).toBeEnabled();
  await page.keyboard.press("Escape");
  await expect(menu(page)).toHaveCount(0);
}

async function clearSelection(page: Page): Promise<void> {
  await page.evaluate(() => window.getSelection()?.removeAllRanges());
}

async function menuOn(page: Page, surface: Surface): Promise<void> {
  await seedProject();
  const seeded = await seedSurface(surface);
  await setModelRules([rewriteRule(await keptRewrite(seeded.askId), { delayMs: 1_000 })]);
  const hand = await openSurface(page, surface, seeded);
  const { card } = hand;
  await expectOneSplitButton(card, INBOX_SURFACES.includes(surface));
  await expect(card.locator("[data-ask-action]")).toBeDisabled();
  await hand.grab();
  await expectMenu(page, card, GROUPS);

  await selectWords(
    surface === "decision block" ? card.locator("fieldset") : hand.question,
    surface === "decision block" ? "Run it first" : "flip audit"
  );
  await expectMenu(page, card, GROUPS, false);
  await clearSelection(page);

  if (surface === "decision block") {
    await expect(hand.frame).toContainText("High");
  } else if (ISSUE_PAGE_SURFACES.includes(surface)) {
    await expect(card.getByText("High", { exact: true })).toHaveCount(1);
  } else if (surface === "margin") {
    const high = card.getByText("High", { exact: true });
    await expect(high).toHaveCount(1);
    await expect(high).toBeVisible();
    await expect(card).toHaveAttribute("aria-label", "Urgency: High");
  } else if (INBOX_SURFACES.includes(surface)) {
    const word = card.locator("[data-ask-card-head] [data-ask-head-urgency]");
    await expect(word).toHaveAttribute("data-ask-urgency", "high");
    await expect(word).toHaveText("High");
    await expect(word).toHaveAccessibleName("Urgency: High");
    await expect(card.getByText("High", { exact: true })).toHaveCount(1);
    await expect(card).toHaveAttribute("aria-label", "Urgency: High");
  } else {
    await expect(card.getByText("High", { exact: true })).toHaveCount(0);
    await expect(card).toHaveAttribute("aria-label", "Urgency: High");
  }
  if (surface === "reply thread") {
    await expect(card.getByTestId(`turn-${seeded.askId}`)).toContainText("Waiting on bob");
  } else {
    await expect(card.getByTestId(`turn-${seeded.askId}`)).toHaveCount(0);
  }

  const options = card.locator("[data-ask-option]");
  await expect(options).toHaveCount(2);
  await hand.grab();
  await page.keyboard.press("1");
  await expect(options.first()).toBeChecked();
  await expect(card.locator("[data-ask-action]")).toBeEnabled();
  await page.keyboard.press("2");
  await expect(options.nth(1)).toBeChecked();
  await expect(options.first()).not.toBeChecked();

  await hand.grab();
  await page.keyboard.press("b");
  await expect(card.getByText("Write something first.")).toBeVisible();
  await expect(card.locator("[data-ask-action]")).toHaveText("Answer");

  await hand.grab();
  await page.keyboard.press("n");
  const decline = page.getByRole("dialog", { name: "Decline to answer" });
  await expect(decline.getByRole("textbox")).toBeFocused();
  await expect(card.getByRole("radio"), "a screen reader reaches the dialog alone").toHaveCount(0);
  await decline.getByRole("heading").click();
  await expect(decline, "a press on the dialog's title keeps the focus in it").toBeFocused();
  await page.keyboard.press("Tab");
  await expect(decline.getByRole("textbox")).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(decline).toHaveCount(0);
  await expect(card.getByRole("radio")).not.toHaveCount(0);
  await hand.grab();
  await page.keyboard.press("a");
  const picker = page.getByRole("dialog", { name: "Hand this question to" });
  await expect(picker).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(picker).toHaveCount(0);

  await hand.grab();
  await page.keyboard.press("r");
  await expect(badgeOf(hand.frame)).toHaveText(/Rewriting…|Rewritten/);
  await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
  expect((await askNow(seeded.askId)).state).toBe("open");
}

for (const surface of ALL_SURFACES) {
  // SLOW(>=2s): a seed, a page, the menu read twice and five keys, each opening something and
  test(`on the ${surface} the card's one split button holds every action, and its keys act`, async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice");
    try {
      await menuOn(await alice.newPage(), surface);
    } finally {
      await alice.close();
    }
  });
}

for (const surface of ALL_SURFACES) {
  // SLOW(>=2s): a seed and a page, for one key.
  test(`with the card in hand on the ${surface}, Enter puts the cursor in the answer box`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedSurface(surface);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const hand = await openSurface(page, surface, seeded);
      const box = hand.card.locator("[data-ask-answer]");
      await expect(box).not.toBeFocused();
      await holdCard(page, surface, hand, seeded);
      await page.keyboard.press("Enter");
      await expect(box).toBeFocused();
      expect((await askNow(seeded.askId)).state).toBe("open");
    } finally {
      await alice.close();
    }
  });
}

async function holdCard(page: Page, surface: Surface, hand: Hand, seeded: Seeded): Promise<void> {
  if (surface === "inbox row") {
    const row = drawer(page).locator(`[data-inbox-row="${seeded.askId}"]`);
    await row.focus();
    await expect(row).toBeFocused();
    return;
  }
  if (surface === "reading pane") {
    await hand.grab();
    return;
  }
  if (surface === "decision block") {
    await hand.card.focus();
  } else {
    await hand.question.click({ position: { x: 2, y: 2 } });
  }
  if (surface === "reply thread") {
    const scroller = hand.card.locator("[data-inbox-pane-scroller]");
    await expect(scroller).toHaveCount(1);
    await expect(scroller).toBeFocused();
    return;
  }
  await expect(hand.card).toBeFocused();
}

async function paneSeed(
  browser: Parameters<typeof asUser>[0],
  seed: Parameters<typeof seedSurface>[1] = {}
) {
  await seedProject();
  const seeded = await seedSurface("reading pane", seed);
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const hand = await openSurface(page, "reading pane", seeded);
  return { alice, hand, page, seeded };
}

// SLOW(>=2s): a page, and nine keys each read on the options.
test("in the Inbox 1 to 8 pick each option of a question with eight, and 9 picks Other", async ({
  browser,
}) => {
  const labels = ["One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight"];
  const { alice, hand, page } = await paneSeed(browser, {
    options: labels.map((label) => ({ label })),
  });
  try {
    const options = hand.card.locator("[data-ask-option]");
    await expect(options).toHaveCount(labels.length);
    for (const [index] of labels.entries()) {
      await hand.grab();
      await page.keyboard.press(String(index + 1));
      await expect(options.nth(index), labels[index]).toBeChecked();
    }
    await hand.grab();
    await page.keyboard.press("9");
    await expect(hand.card.getByRole("radio", { exact: true, name: "Other" })).toBeChecked();
    await expect(hand.card.locator("[data-ask-option]:checked")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two questions asked back, each a write the thread reads back.
test("b sends the box as a comment at once, and the action's own send takes either modified Enter", async ({
  browser,
}) => {
  const { alice, hand, page, seeded } = await paneSeed(browser);
  try {
    const box = hand.card.locator("[data-ask-answer]");
    await box.fill("Which mirror do you mean?");
    await hand.grab();
    await page.keyboard.press("b");
    await expect(box).toHaveValue("");
    await expect
      .poll(async () => ((await getAsk(seeded.askId)).replies ?? []).map((reply) => reply.body))
      .toEqual(["Which mirror do you mean?"]);
    expect((await askNow(seeded.askId)).state).toBe("open");
    await expect(hand.card.getByTestId(`turn-${seeded.askId}`)).toContainText("Waiting on");

    await expect(hand.card.locator("[data-ask-action]")).toHaveText("Ask back");
    await box.fill("And which ledger?");
    await page.keyboard.press("Meta+Enter");
    await expect.poll(async () => ((await getAsk(seeded.askId)).replies ?? []).length).toBe(2);
    expect((await askNow(seeded.askId)).state).toBe("open");

    await hand.grab();
    await page.keyboard.press("b");
    await expect(hand.card.getByText("Write something first.")).toBeVisible();
    await expect.poll(async () => ((await getAsk(seeded.askId)).replies ?? []).length).toBe(2);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a definition, then two Escapes read one at a time.
test("with a definition open, Escape closes the definition, then goes back to the row", async ({
  browser,
}) => {
  const { alice, hand, page, seeded } = await paneSeed(browser);
  try {
    await setModelRules([defineRule("flip audit", "The check of the ledger's mirror.", [])]);
    await hand.grab();
    await selectWords(hand.question, "flip audit");
    await page.keyboard.press("d");
    const definition = page.locator("[data-define-popover]");
    await expect(definition).toContainText("The check of the ledger's mirror.");

    await page.keyboard.press("Escape");
    await expect(definition).toHaveCount(0);
    await hand.card.locator("[data-ask-answer]").focus();
    await page.keyboard.press("Escape");
    await expect(inboxRow(page, seeded.askId)).toBeFocused();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a page, and every key of the card typed into its box.
test("inside the answer box the card's keys type text", async ({ browser }) => {
  const { alice, hand, page } = await paneSeed(browser);
  try {
    const box = hand.card.locator("[data-ask-answer]");
    await box.focus();
    await page.keyboard.type("rbnad1w");
    await expect(box).toHaveValue("rbnad1w");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await expect(menu(page)).toHaveCount(0);
    await expect(badgeOf(hand.card)).toHaveCount(0);
    await expect(hand.card.locator("[data-ask-option]").first()).not.toBeChecked();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a seed and an issue page with its document, then one dialog.
test("a dialog over a document leaves the card of a decision there as it was drawn", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("decision block");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const { card } = await openSurface(page, "decision block", seeded);
    await card.evaluate((drawn) => drawn.setAttribute("data-drawn-first", ""));
    await page.getByRole("button", { name: "Name version" }).click();
    const dialog = page.getByRole("dialog", { name: "Name this version" });
    await expect(dialog.getByRole("textbox")).toBeFocused();
    await expect(card.getByRole("radio"), "a screen reader reaches the dialog alone").toHaveCount(
      0
    );
    await expect(card).toHaveAttribute("data-drawn-first", "");
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(card.getByRole("radio")).not.toHaveCount(0);
    await expect(card).toHaveAttribute("data-drawn-first", "");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an issue page, and two presses of one key, the second a priority write.
test("on an issue page 2 picks the card's second option with the card in hand, and sets the priority without it", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("conversation");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const patches: string[] = [];
    page.on("request", (request) => {
      if (
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${seeded.issueKey}`
      ) {
        patches.push(request.postData() ?? "");
      }
    });
    const hand = await openSurface(page, "conversation", seeded);
    await hand.grab();
    await page.keyboard.press("2");
    await expect(hand.card.locator("[data-ask-option]").nth(1)).toBeChecked();
    await page.evaluate(() => fetch("/auth/whoami").then(({ status }) => status));
    expect(patches).toHaveLength(0);
    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
    await page.keyboard.press("2");
    await expect.poll(() => getIssue(seeded.issueKey)).toMatchObject({ priority: 2 });
    expect(patches).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

const CARD_KEYS = [
  "Pick an option",
  "Put the cursor in the answer box",
  "Rewrite",
  "Ask back",
  "Hand this question to…",
  "Decline to answer",
  "Define selected words",
  "Show or hide the original wording",
  "Send the answer, or the question back",
  "Close a definition",
];

// SLOW(>=2s): a rewrite, so `w` acts, then the help and the command bar each opened once.
test("the shortcut help lists the card's keys under one heading, and the command bar lists them for the card in hand", async ({
  browser,
}) => {
  const { alice, hand, page, seeded } = await paneSeed(browser);
  try {
    await setModelRules([rewriteRule(await keptRewrite(seeded.askId))]);
    await hand.grab();
    await page.keyboard.press("r");
    await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });

    await hand.grab();
    await page.keyboard.press("Shift+Slash");
    const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(help).toBeVisible();
    await expect(help.getByRole("heading", { exact: true, name: "Ask card" })).toHaveCount(1);
    const section = help.getByRole("region", { name: "Ask card" });
    for (const label of CARD_KEYS) {
      await expect(section.getByText(label, { exact: true }).first()).toBeVisible();
    }
    await expect(section.locator("li", { hasText: "Close a definition" }).first()).toContainText(
      "Esc"
    );
    await page.keyboard.press("Escape");
    await expect(help).toHaveCount(0);

    await hand.grab();
    await selectWords(hand.question, "flip audit");
    await page.keyboard.press("Control+k");
    const actions = page
      .getByRole("dialog", { name: "Search" })
      .getByRole("group", { name: "Actions" });
    await expect(actions).toBeVisible();
    for (const label of [
      "Pick option 1",
      "Pick option 2",
      "Put the cursor in the answer box",
      "Rewrite",
      "Ask back",
      "Decline to answer",
      "Hand this question to…",
      "Define selected words",
      "Show or hide the original wording",
    ]) {
      await expect(actions.getByRole("option", { name: label }).first(), label).toBeVisible();
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an approval request, its menu, a key that must do nothing, New message and a
test("an approval request's chevron opens Hand this question to and Define, and no Ask back; r does nothing, n opens New message, and d defines", async ({
  browser,
}) => {
  await seedProject();
  const seeded: Seeded = await seedSurface("conversation");
  const approval = await requestApproval(
    seeded.artifactId,
    { summary: "The flip audit plan." },
    asTester
  );
  const id = approval.ask?.id ?? "";
  expect(id).not.toBe("");
  await setModelRules([defineRule("Approve", "Say whether the plan may go ahead.", [])]);
  const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await alice.newPage();
    const rewrites: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "PUT" && request.url().endsWith(`/api/v2/asks/${id}/rewrite`))
        rewrites.push(request.url());
    });
    await page.goto("/agents");
    await peekTrigger(page).click();
    const card = drawer(page).locator(`[data-inbox-row="${id}"] [data-ask-card="${id}"]`);
    await expect(card).toBeVisible();
    await expectOneSplitButton(card, true, false);
    const grab = async () => {
      const option = card.locator("[data-ask-option]").first();
      await option.focus();
      await expect(option).toBeFocused();
    };
    await grab();
    await expectMenu(page, card, [
      [["hand-on", "Hand this question to…", "a"]],
      [["define", "Define selected words", "d"]],
    ]);

    await grab();
    await page.keyboard.press("r");
    await page.keyboard.press("n");
    await page.evaluate(() => fetch("/auth/whoami").then(({ status }) => status));
    expect(rewrites).toHaveLength(0);
    await expect(page.getByRole("dialog", { name: "Decline to answer" })).toHaveCount(0);
    await expect(badgeOf(card)).toHaveCount(0);
    const compose = page.getByRole("dialog", { name: "New message" });
    await expect(compose, "the n key").toBeVisible();
    await page.keyboard.press("Escape");
    await expect(compose).toHaveCount(0);
    await expect(card.locator("[data-ask-option]").first()).toBeFocused();

    await selectWords(card.locator("[data-ask-question]"), "Approve");
    await page.keyboard.press("d");
    await expect(page.locator("[data-define-popover]")).toContainText(
      "Say whether the plan may go ahead."
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a hand-on written and read back on the card.
test("a question handed on names who handed it on and when, and whose turn it is", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("conversation");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "conversation", seeded);
    await expect(hand.card.locator("[data-ask-handed-on]")).toHaveCount(0);
    await hand.grab();
    await page.keyboard.press("a");
    const picker = page.getByRole("dialog", { name: "Hand this question to" });
    await handOnPerson(picker, "bob").click();
    const handedOn = hand.card.locator("[data-ask-handed-on]");
    await expect(handedOn).toContainText("handed on by alice");
    await expect(hand.card.getByTestId(`turn-${seeded.askId}`)).toContainText("Waiting on bob");
    await expect.poll(async () => (await askNow(seeded.askId)).asked_of_by).toBe("alice");
    const at = (await askNow(seeded.askId)).asked_of_at ?? "";
    expect(at).not.toBe("");
    const drawn = await handedOn.locator("time").getAttribute("datetime");
    expect(Date.parse(drawn ?? "")).toBe(Date.parse(at));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two removals confirmed and read back, from the Reaches list the card's foot opens.
test("the held foot's Reaches opens the Reaches list, whose Unfollow takes a session off and whose Unsubscribe marks one", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const replier = { id: "legion-demo-demo-1-reviewer", kind: "session" as const };
  const watcher = "legion-demo-watcher";
  await createComment(
    seeded.issueKey,
    { ask_id: seeded.askId, body: "The mirror run is green on my side." },
    { actor: replier, as: "agent" }
  );
  await setLiveSessions([
    TESTER,
    { session_id: replier.id, title: "DEMO-1 reviewer" },
    { session_id: watcher, title: "Watcher" },
  ]);
  await setInterests([
    { session_id: watcher, topics: [`notifications.dispatch.issue.${seeded.issueKey}.>`] },
  ]);
  const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await alice.newPage();
    const hand: Hand = await openSurface(page, "reading pane", seeded);
    const shut = hand.card.locator("[data-held-foot]").getByRole("region", { name: "Recipients" });
    await expect(shut.locator("[data-ask-reaches]")).toHaveAttribute("aria-expanded", "false");
    await expect(shut.getByRole("list")).toHaveCount(0);
    const recipients = await openCardRecipients(hand.card);
    await expect(recipients).toContainText("Reaches 3");
    const followers = recipients.getByRole("list", { name: "Followers" });
    await expect(followers.locator(`[title='${TESTER.session_id}']`)).toHaveCount(1);
    await followers
      .getByRole("listitem")
      .filter({ has: page.locator(`[title='${replier.id}']`) })
      .getByRole("button", { name: "Unfollow" })
      .click();
    await page
      .getByRole("dialog", { name: "Unfollow" })
      .getByRole("button", { name: "Confirm" })
      .click();
    await expect
      .poll(async () =>
        ((await listAskFollowers(seeded.askId)).followers ?? []).map((row) => row.session_id)
      )
      .toEqual([TESTER.session_id]);
    await expect(recipients.locator(`[title='${replier.id}']`)).toHaveCount(0);

    const viaIssue = recipients.getByRole("list", { name: "Via issue subscription" });
    await viaIssue.getByRole("button", { name: "Unsubscribe" }).click();
    await page
      .getByRole("dialog", { name: "Unsubscribe" })
      .getByRole("button", { name: "Confirm" })
      .click();
    await expect(viaIssue.getByText("Unsubscribe requested", { exact: true })).toBeVisible();
    await expect(viaIssue.getByRole("button", { name: "Unsubscribe" })).toHaveCount(0);
    await expect(recipients).toContainText("Reaches 2");
  } finally {
    await alice.close();
  }
});

const REACHES_ESCAPE_PLACES = [
  ["in the reading pane at 1440 px", "reading pane", "desktop"],
  ["in the Inbox drawer", "inbox row", "desktop"],
  ["on a phone", "reading pane", "phone"],
] as const;

for (const [place, surface, screen] of REACHES_ESCAPE_PLACES) {
  // SLOW(>=2s): one question and a session's reply seeded through the server, then the card's Reaches list opened and shut from the keyboard.
  test(`${place} Escape closes the card's open Reaches list first and puts the focus on Reaches, and the next Escape is the page's${screen === "phone" ? " @phone-only" : ""}`, async ({
    page,
  }) => {
    await seedProject();
    const seeded = await seedSurface(surface);
    const replier = { id: "legion-demo-demo-1-reviewer", kind: "session" as const };
    await createComment(
      seeded.issueKey,
      { ask_id: seeded.askId, body: "The mirror run is green on my side." },
      { actor: replier, as: "agent" }
    );
    await setLiveSessions([TESTER, { session_id: replier.id, title: "DEMO-1 reviewer" }]);
    const { card } = await openSurface(page, surface, seeded, screen);
    const reaches = card.locator("[data-ask-reaches]");
    const recipients = card.getByRole("region", { name: "Recipients" });
    const stays = async (after: string) => {
      if (surface === "inbox row") {
        await expect(drawer(page), `${after}, the drawer stays open`).toBeVisible();
      } else if (screen === "phone") {
        await expect(
          readingViewOf(page, seeded.askId),
          `${after}, the reading view stays open`
        ).toBeVisible();
      } else {
        await expect(inboxRow(page, seeded.askId), `${after}, the item stays open`).toHaveAttribute(
          "data-inbox-selected",
          "true"
        );
        await expect(inboxPane(page).locator(`[data-ask-card="${seeded.askId}"]`)).toBeVisible();
      }
    };

    await expect(reaches, "the card's Reaches").toHaveText(/^Reaches \d/);
    await reaches.focus();
    await page.keyboard.press("Enter");
    await expect(reaches, "Enter opens the list").toHaveAttribute("aria-expanded", "true");
    const unfollow = recipients
      .getByRole("list", { name: "Followers" })
      .getByRole("button", { name: "Unfollow" })
      .first();
    await unfollow.focus();
    await expect(unfollow, "the focus inside the open list").toBeFocused();
    await page.keyboard.press("Escape");
    await expect(reaches, "Escape inside the list closes it").toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await expect(recipients.getByRole("list", { name: "Followers" })).toHaveCount(0);
    await expect(reaches, "Escape inside the list puts the focus on Reaches").toBeFocused();
    await stays("Escape inside the list");

    await page.keyboard.press("Enter");
    await expect(reaches, "Enter opens the list again").toHaveAttribute("aria-expanded", "true");
    await page.keyboard.press("Escape");
    await expect(reaches, "Escape on Reaches closes the list").toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await expect(reaches, "Escape on Reaches keeps the focus there").toBeFocused();
    await stays("Escape on Reaches");

    await page.keyboard.press("Escape");
    if (surface === "inbox row") {
      await expect(
        drawer(page).locator(`[data-inbox-row="${seeded.askId}"]`),
        "the next Escape puts the focus on the card's row"
      ).toBeFocused();
    } else if (screen === "phone") {
      await expect(
        paneScroller(page),
        "the next Escape puts the focus on the reading view's body"
      ).toBeFocused();
    } else {
      await expect(
        inboxRow(page, seeded.askId),
        "the next Escape puts the focus back on the item's row"
      ).toBeFocused();
    }
    await expect(reaches).toHaveAttribute("aria-expanded", "false");
    await stays("the next Escape");
  });
}

// SLOW(>=2s): one question seeded through the server, in a second Chromium launched with no font.
test("the Shift key hint in a card's menu draws in a browser that has no font installed", async ({
  baseURL,
  browserName,
  channel,
  headless,
  launchOptions,
  playwright,
}, testInfo) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const launch = { baseURL, browserName, channel, headless, launchOptions, playwright };
  await withFontlessPage(launch, testInfo, { height: 900, width: 1440 }, async (page) => {
    const { card } = await openSurface(page, "reading pane", seeded);
    await card.locator("[data-ask-menu-button]").click();
    await expect(menu(page)).toBeVisible();
    expect(
      await blankPlaces([
        [
          "the Shift hint of Rewrite with instructions",
          menu(page).locator('[data-ask-menu-item="rewrite-with-instructions"] kbd'),
        ],
      ]),
      "the controls whose sign draws nothing without a system font"
    ).toEqual([]);
  });
});

// SLOW(>=2s): one seeded question, then its split button opened at five sizes by touch.
// If this test fails because it is brittle, delete it.
test("by touch each half of the split button has a press area of its own, and the menu hangs from the whole button inside the window", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("conversation");
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    for (const { font, height, width } of [
      { font: 16, height: 900, width: 1440 },
      { font: 16, height: 768, width: 1024 },
      { font: 16, height: 1180, width: 820 },
      { font: 16, height: 844, width: 390 },
      { font: 32, height: 844, width: 280 },
    ]) {
      await test.step(`${width} px, ${font} px font`, async () => {
        await page.setViewportSize({ height, width });
        const { card } = await openSurface(page, "conversation", seeded, "phone");
        await page.addStyleTag({ content: `html { font-size: ${font}px !important; }` });
        const split = card.locator('[data-control="split-button"]');
        await split.evaluate((button) => button.scrollIntoView({ block: "center" }));
        await expect.soft(split, "the split button is cut").toBeInViewport({ ratio: 1 });
        if (font === 16) await expectClearPresses(split.locator("button"), `at ${width} px`);
        await card.locator("[data-ask-menu-button]").tap();
        await expect(menu(page)).toBeVisible();
        await expect(menu(page).locator("[data-ask-menu-item]:focus")).toHaveCount(1);
        await assertNoSidewaysScroll(menu(page), "the menu");
        const button = await split.boundingBox();
        const list = await menu(page).boundingBox();
        if (button === null || list === null) throw new Error("the button or its menu has no box");
        expect
          .soft(list.x, "the menu runs out of the window at its start")
          .toBeGreaterThanOrEqual(0);
        expect
          .soft(list.x + list.width, "the menu runs out of the window at its end")
          .toBeLessThanOrEqual(width);
        expect
          .soft(
            list.y >= button.y + button.height || list.y + list.height <= button.y,
            "the menu lies over its button"
          )
          .toBe(true);
        const pushedIn = list.x + list.width > width - 8;
        if (!pushedIn) {
          expect
            .soft(Math.abs(list.x - button.x), "the menu starts away from the whole button's start")
            .toBeLessThanOrEqual(1);
        }
        await page.keyboard.press("Escape");
        await expect(menu(page)).toHaveCount(0);
        await expect(card.locator("[data-ask-menu-button]")).toBeFocused();
        if (width !== 1440) return;
        const { y } = (await split.boundingBox()) ?? { y: 0 };
        await page.setViewportSize({ height: Math.floor(y) - 8, width });
        await expect(split, "UNKNOWN: the button stands in the low window").not.toBeInViewport();
        await page.keyboard.press("Enter");
        await expect(menu(page).locator("[data-ask-menu-item]:focus")).toHaveCount(1);
        await expect.soft(menu(page), "the menu leaves the window").toBeInViewport({ ratio: 1 });
      });
    }
  } finally {
    await context.close();
  }
});
