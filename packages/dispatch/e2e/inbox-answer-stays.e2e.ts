/** @stack real a session's reply arrives while the reader is about to answer. */
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  editAsk,
  markThreadRead,
} from "./api";
import {
  badgeOf,
  keptRewrite,
  openSurface,
  PICTURE_URL,
  QUESTION,
  REWRITTEN,
  rewriteRule,
  seedProject,
  seedSurface,
} from "./ask-card";
import { setModelRules } from "./fake-model-helpers";
import { frameAndTask } from "./focus";
import { inboxPane, paneScroller } from "./inbox-pane";
import { asSession } from "./inbox-threads";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { expect, test } from "./test";

// The rewrite fixtures contain an image; keep its load independent of external DNS.
test.beforeEach(async ({ page }) => {
  await page.route(PICTURE_URL, (route) =>
    route.fulfill({
      body: Buffer.from(ONE_PIXEL_PNG, "base64"),
      contentType: "image/png",
      status: 200,
    })
  );
});

for (const width of [1280, 390]) {
  for (const position of ["top", "partway"] as const) {
    // SLOW(>=2s): seed an ask, wait for its live reply, and send the answer.
    test(`a new reply leaves Answer under the pointer ${width}px ${position} @firefox @webkit`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: position === "top" ? 900 : 550 });
      await createProject({ key: "STAY", name: "Stay" });
      const issue = await createIssue({ project: "STAY", title: "Release" });
      const ask = await createAsk(
        issue.key,
        { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the release?" },
        asSession()
      );
      await createComment(issue.key, { ask_id: ask.id, body: "The mirror is ready." }, asSession());
      await page.goto(`/?item=${encodeURIComponent(ask.id)}&assignee=everyone`);
      const pane = inboxPane(page);
      const card = pane.locator(`[data-ask-card="${ask.id}"]`);
      await expect(card).toBeVisible();
      await card.getByRole("radio", { name: "Ship" }).check();
      const scroller = paneScroller(page);
      await scroller.evaluate((element, atTop) => {
        element.scrollTop = atTop
          ? 0
          : Math.max(1, element.scrollHeight - element.clientHeight - 10);
      }, position === "top");
      const scrollTop = await scroller.evaluate((element) => element.scrollTop);
      if (position === "top") expect(scrollTop).toBe(0);
      else expect(scrollTop).toBeGreaterThan(0);
      const answer = pane.getByRole("button", { name: "Answer", exact: true });
      await expect(answer).toBeInViewport();
      const strip = page.locator("[data-inbox-reading-bar]");
      if (width === 390 && position === "top") {
        await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
      }
      const focused = await page.evaluateHandle(() => document.activeElement);
      // The visible Answer must retain a box for the original pointer position.
      const before = await answer.boundingBox();
      if (before === null) throw new Error("Answer has no box before the reply");
      const posts: { selected?: string[] }[] = [];
      page.on("request", (request) => {
        if (
          request.method() === "POST" &&
          new URL(request.url()).pathname === `/api/v1/asks/${ask.id}/answer`
        ) {
          posts.push(request.postDataJSON() as { selected?: string[] });
        }
      });
      const reply = "The ledger is ready too.";
      await createComment(issue.key, { ask_id: ask.id, body: reply }, asSession());
      await expect(pane.getByText(reply)).toBeVisible();
      if (width === 390 && position === "top") {
        await frameAndTask(page);
        await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
      }
      // The reply is drawn, so Answer's box now is the one the reader's press meets.
      const after = await answer.boundingBox();
      expect
        .soft(await focused.evaluate((element) => element === document.activeElement))
        .toBe(true);
      if (after === null) throw new Error("Answer has no box after the reply");
      const shift = after.y - before.y;
      console.log(
        `answer-shift width=${width} position=${position} before=${before.y} after=${after.y} shift=${shift}`
      );
      await page.mouse.click(before.x + before.width / 2, before.y + before.height / 2);
      await expect.soft.poll(() => posts.length, { timeout: 3000 }).toBe(1);
      expect.soft(posts[0]?.selected).toEqual(["Ship"]);
      expect(Math.abs(shift)).toBeLessThanOrEqual(1);
    });
  }
}

// SLOW(>=2s): seed the folded thread and open its earlier replies.
test("opening earlier replies leaves the reader at the fold @firefox @webkit", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await createProject({ key: "FOLD", name: "Fold" });
  const issue = await createIssue({ project: "FOLD", title: "Release" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the release?" },
    asSession()
  );
  for (const body of [
    "First note.",
    "Second note.",
    "Third note.",
    "Fourth note.",
    "Fifth note.",
  ]) {
    await createComment(issue.key, { ask_id: ask.id, body }, asSession());
  }
  await page.goto(`/?item=${encodeURIComponent(ask.id)}&assignee=everyone`);
  const pane = inboxPane(page);
  const fold = pane.getByRole("button", { name: /earlier repl/ });
  await expect(fold).toBeVisible();
  const scroller = paneScroller(page);
  const before = await scroller.evaluate((element) => element.scrollTop);
  await fold.click();
  const first = pane.getByText("First note.");
  await expect(first).toBeVisible();
  await frameAndTask(page);
  const after = await scroller.evaluate((element) => element.scrollTop);
  const firstTop = await first.evaluate((element) => element.getBoundingClientRect().top);
  const portTop = await scroller.evaluate((element) => element.getBoundingClientRect().top);
  expect(
    Math.abs(after - before),
    "opening the fold does not scroll the column"
  ).toBeLessThanOrEqual(1);
  expect(firstTop, "the first earlier reply stays inside the column").toBeGreaterThanOrEqual(
    portTop
  );
});

for (const width of [1280, 390]) {
  for (const method of ["keyboard", "menu"] as const) {
    // SLOW(>=2s): send a question back via b (with focus on the option) or the menu's Ask back,
    // then verify the question-back reply and the waiting line do not shift Answer.
    test(`a question back via ${method} keeps Answer stable when the waiting line appears at ${width}px @firefox @webkit`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 900 });
      await createProject({ key: "BACK", name: "Back" });
      const issue = await createIssue({ project: "BACK", title: "Release" });
      const ask = await createAsk(
        issue.key,
        { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the release?" },
        asSession()
      );
      await createComment(issue.key, { ask_id: ask.id, body: "The mirror is ready." }, asSession());
      await page.goto(`/?item=${encodeURIComponent(ask.id)}&assignee=everyone`);
      const pane = inboxPane(page);
      const card = pane.locator(`[data-ask-card="${ask.id}"]`);
      await expect(card).toBeVisible();
      const option = card.getByRole("radio", { name: "Ship" });
      await option.check();
      const box = card.locator("[data-ask-answer]");
      await box.fill("Which ledger goes first?");
      const answer = card.getByRole("button", { name: "Answer", exact: true });
      await expect(answer).toBeInViewport();
      const before = await answer.evaluate((element) => element.getBoundingClientRect().top);
      if (method === "keyboard") {
        // b is a card key; focus the option so the press reaches the card, not the textarea.
        await option.focus();
        await page.keyboard.press("b");
      } else {
        await card.locator("[data-ask-menu-button]").click();
        await page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]').click();
      }
      await expect(pane.getByText("Which ledger goes first?", { exact: true })).toBeVisible();
      const turn = card.getByTestId(`turn-${ask.id}`);
      await expect(turn).toBeVisible();
      await frameAndTask(page);
      const after = await answer.evaluate((element) => element.getBoundingClientRect().top);
      console.log(`question-back-place method=${method} width=${width} answer=${before}->${after}`);
      expect(
        Math.abs(after - before),
        "Answer stays in place after the question back and the waiting line"
      ).toBeLessThanOrEqual(1);
    });
  }
}

// SLOW(>=2s): type the box's first letter and clear it again at 390 px, where the send hint
// stands on its own line under the box, and verify neither moves Answer: the hint keeps its line
// while the box holds words and hides only its words.
test("typing the first letter and clearing the box keep Answer stable at 390px @firefox @webkit", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 900 });
  await createProject({ key: "TYPE", name: "Type" });
  const issue = await createIssue({ project: "TYPE", title: "Release" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the release?" },
    asSession()
  );
  await createComment(issue.key, { ask_id: ask.id, body: "The mirror is ready." }, asSession());
  await page.goto(`/?item=${encodeURIComponent(ask.id)}&assignee=everyone`);
  const pane = inboxPane(page);
  const card = pane.locator(`[data-ask-card="${ask.id}"]`);
  await expect(card).toBeVisible();
  await card.getByRole("radio", { name: "Ship" }).check();
  const box = card.locator("[data-ask-answer]");
  const hint = card.locator("[data-send-hint]");
  const answer = card.getByRole("button", { name: "Answer", exact: true });
  await expect(answer).toBeInViewport();
  // The focus is in the box before the first reading, so only the typing moves what follows.
  await box.focus();
  await expect(hint, "the send hint shows under the empty box").toBeVisible();
  await frameAndTask(page);
  const before = await answer.evaluate((element) => element.getBoundingClientRect().top);
  await page.keyboard.type("W");
  await expect(box).toHaveValue("W");
  await expect(hint, "the send hint's words hide while the box holds words").toBeHidden();
  await frameAndTask(page);
  const typed = await answer.evaluate((element) => element.getBoundingClientRect().top);
  await page.keyboard.press("Backspace");
  await expect(box).toHaveValue("");
  await expect(hint, "the send hint shows again once the box is empty").toBeVisible();
  await frameAndTask(page);
  const cleared = await answer.evaluate((element) => element.getBoundingClientRect().top);
  console.log(`typing-place width=390 answer=${before}->${typed}->${cleared}`);
  expect
    .soft(Math.abs(typed - before), "Answer stays in place as the first letter is typed")
    .toBeLessThanOrEqual(1);
  expect(
    Math.abs(cleared - before),
    "Answer stays in place as the box is cleared"
  ).toBeLessThanOrEqual(1);
});

// SLOW(>=2s): let Rewrite land, then show and hide the original wording.
test("rewriting and toggling the original wording leave the reader's place alone @firefox @webkit", async ({
  page,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const longer = `${REWRITTEN} ${"The audit reads every ledger row before the move starts. ".repeat(6)}`;
  await setModelRules([
    rewriteRule(await keptRewrite(seeded.askId, (question) => question.replace(QUESTION, longer))),
  ]);
  const hand = await openSurface(page, "reading pane", seeded);
  const picture = hand.question.getByRole("img", { name: "Flip rate" });
  await expect(picture).toHaveJSProperty("naturalWidth", 1);
  const badge = badgeOf(hand.frame);
  await hand.grab();
  const questionBefore = await hand.question.evaluate(
    (element) => element.getBoundingClientRect().top
  );
  await page.keyboard.press("r");
  await expect(badge).toHaveText("Rewritten", { timeout: 20_000 });
  await expect(picture).toHaveJSProperty("naturalWidth", 1);
  await frameAndTask(page);
  const questionAfter = await hand.question.evaluate(
    (element) => element.getBoundingClientRect().top
  );
  const badgeBefore = await badge.evaluate((element) => element.getBoundingClientRect().top);
  await badge.click();
  await expect(badge).toHaveText("Original");
  await frameAndTask(page);
  const badgeOriginal = await badge.evaluate((element) => element.getBoundingClientRect().top);
  await badge.click();
  await expect(badge).toHaveText("Rewritten");
  await frameAndTask(page);
  const badgeBack = await badge.evaluate((element) => element.getBoundingClientRect().top);
  await hand.grab();
  await page.keyboard.press("w");
  await expect(badge).toHaveText("Original");
  await frameAndTask(page);
  const badgeKeyboard = await badge.evaluate((element) => element.getBoundingClientRect().top);
  console.log(
    `rewrite-place question=${questionBefore}->${questionAfter} badge=${badgeBefore}->${badgeOriginal}->${badgeBack}`
  );
  expect
    .soft(Math.abs(questionAfter - questionBefore), "the question stays at the reader's place")
    .toBeLessThanOrEqual(1);
  expect
    .soft(
      Math.abs(badgeOriginal - badgeBefore),
      "the badge stays under the pointer on the first press"
    )
    .toBeLessThanOrEqual(1);
  expect(
    Math.abs(badgeBack - badgeOriginal),
    "the badge stays under the pointer on the second press"
  ).toBeLessThanOrEqual(1);
  expect(
    Math.abs(badgeKeyboard - badgeBack),
    "the badge stays at the reader's place when w is pressed in the list"
  ).toBeLessThanOrEqual(1);
});

// SLOW(>=2s): rewrite a question, then wait for a session's thread reply.
test("a later reply preserves Answer after a rewrite @firefox @webkit", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1000 });
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const longer = `${REWRITTEN} The audit reads the ledger before the move.`;
  await setModelRules([
    rewriteRule(await keptRewrite(seeded.askId, (question) => question.replace(QUESTION, longer))),
  ]);
  const hand = await openSurface(page, "reading pane", seeded);
  await hand.grab();
  await page.keyboard.press("r");
  await expect(badgeOf(hand.frame)).toHaveText("Rewritten", { timeout: 20_000 });
  await expect(hand.question).toContainText(longer);
  await expect(hand.question.getByRole("img", { name: "Flip rate" })).toHaveJSProperty(
    "naturalWidth",
    1
  );
  await frameAndTask(page);
  const pane = inboxPane(page);
  const answer = pane.locator(`[data-ask-card="${seeded.askId}"] [data-ask-action]`);
  await expect(answer).toBeInViewport();
  const before = await answer.evaluate((element) => element.getBoundingClientRect().top);
  const text = "The release ledger is ready.";
  await createComment(seeded.issueKey, { ask_id: seeded.askId, body: text }, asSession());
  await expect(pane.getByText(text, { exact: true })).toBeVisible();
  await frameAndTask(page);
  const after = await answer.evaluate((element) => element.getBoundingClientRect().top);
  console.log(`reply-after-rewrite-place answer=${before}->${after}`);
  expect(Math.abs(after - before), "the later reply leaves Answer in place").toBeLessThanOrEqual(1);
});

// SLOW(>=2s): hold stale reads while the asker changes the question, then receive a reply.
test("a reply preserves Answer after the question-changed warning appears @firefox @webkit", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 1000 });
  await createProject({ key: "EDIT", name: "Edit" });
  const issue = await createIssue({ project: "EDIT", title: "Release" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the release?" },
    asSession()
  );
  await createComment(issue.key, { ask_id: ask.id, body: "The mirror is ready." }, asSession());
  await page.goto(`/?item=${encodeURIComponent(ask.id)}&assignee=everyone`);
  const pane = inboxPane(page);
  const card = pane.locator(`[data-ask-card="${ask.id}"]`);
  await expect(card).toBeVisible();
  await card.getByRole("radio", { name: "Ship" }).check();
  let holding = true;
  const held: (() => void)[] = [];
  await page.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url());
    if (
      holding &&
      route.request().method() === "GET" &&
      (url.pathname.startsWith("/api/v1/inbox") || url.pathname.includes(ask.id))
    ) {
      const release = Promise.withResolvers<void>();
      held.push(release.resolve);
      await release.promise;
    }
    await route.continue();
  });
  try {
    await editAsk(ask.id, { question: "Ship the release tonight?" }, asSession());
    const refused = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/asks/${ask.id}/answer`
    );
    const answer = card.getByRole("button", { name: "Answer", exact: true });
    await answer.click();
    expect((await refused).status()).toBe(409);
    holding = false;
    for (const release of held.splice(0)) release();
    await expect(
      card.getByText("This question changed while you were answering", { exact: false })
    ).toBeVisible();
    await card.getByRole("radio", { name: "Ship" }).check();
    await frameAndTask(page);
    const before = await answer.evaluate((element) => element.getBoundingClientRect().top);
    const text = "The release ledger is ready.";
    await createComment(issue.key, { ask_id: ask.id, body: text }, asSession());
    await expect(
      card.locator("[data-ask-answer-thread]").getByText(text, { exact: true })
    ).toBeVisible();
    await frameAndTask(page);
    const after = await answer.evaluate((element) => element.getBoundingClientRect().top);
    console.log(`warning-reply-place answer=${before}->${after} shift=${after - before}`);
    expect(
      Math.abs(after - before),
      "the reply leaves Answer in place after the warning"
    ).toBeLessThanOrEqual(1);
  } finally {
    holding = false;
    for (const release of held.splice(0)) release();
  }
});

/** A reply that the thread folds when a newer one arrives: long enough that the fold takes back
 *  more height than the newer reply adds. */
const LONG_REPLY = "The mirror holds every ledger row, and the audit reads each one. ".repeat(8);

for (const width of [1280, 390]) {
  // SLOW(>=2s): seed two read replies, then wait for the third, which folds the first.
  test(`a reply that folds a longer one keeps Answer still at the column's top at ${width}px @firefox @webkit`, async ({
    page,
  }) => {
    // Tall enough that Answer is on screen at the column's top under the long reply.
    await page.setViewportSize({ width, height: 1500 });
    await createProject({ key: "SHRINK", name: "Shrink" });
    const issue = await createIssue({ project: "SHRINK", title: "Release" });
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the release?" },
      asSession()
    );
    await createComment(issue.key, { ask_id: ask.id, body: LONG_REPLY }, asSession());
    const second = await createComment(
      issue.key,
      { ask_id: ask.id, body: "The mirror is ready." },
      asSession()
    );
    await markThreadRead(ask.id, second.created_at);
    await page.goto(`/?item=${encodeURIComponent(ask.id)}&assignee=everyone`);
    const pane = inboxPane(page);
    const card = pane.locator(`[data-ask-card="${ask.id}"]`);
    await expect(card).toBeVisible();
    await card.getByRole("radio", { name: "Ship" }).check();
    await expect.poll(() => paneScroller(page).evaluate((element) => element.scrollTop)).toBe(0);
    const answer = card.getByRole("button", { name: "Answer", exact: true });
    await expect(answer).toBeInViewport();
    const before = await answer.evaluate((element) => element.getBoundingClientRect().top);
    await createComment(
      issue.key,
      { ask_id: ask.id, body: "The ledger is ready too." },
      asSession()
    );
    await expect(card.getByRole("button", { name: "Show 1 earlier reply" })).toBeVisible();
    await frameAndTask(page);
    const after = await answer.evaluate((element) => element.getBoundingClientRect().top);
    console.log(`fold-place width=${width} answer=${before}->${after}`);
    expect(
      Math.abs(after - before),
      "the folding reply leaves Answer in place"
    ).toBeLessThanOrEqual(1);
  });
}
