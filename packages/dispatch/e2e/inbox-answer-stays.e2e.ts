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
import { inboxRead } from "./pick-writes";
import { expect, test } from "./test";

for (const width of [390]) {
  for (const position of ["top", "partway"] as const) {
    // SLOW(>=2s): seed an ask, wait for its live reply, and send the answer.
    // If this test fails because it is brittle, delete it.
    test(`a new reply leaves Answer under the pointer ${width}px ${position}`, async ({ page }) => {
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
      const after = await answer.boundingBox();
      expect
        .soft(await focused.evaluate((element) => element === document.activeElement))
        .toBe(true);
      if (after === null) throw new Error("Answer has no box after the reply");
      const shift = after.y - before.y;
      await page.mouse.click(before.x + before.width / 2, before.y + before.height / 2);
      await expect.soft.poll(() => posts.length, { timeout: 3000 }).toBe(1);
      expect.soft(posts[0]?.selected).toEqual(["Ship"]);
      expect(Math.abs(shift)).toBeLessThanOrEqual(1);
    });
  }
}

// SLOW(>=2s): seed the folded thread and open its earlier replies.
// If this test fails because it is brittle, delete it.
test("opening earlier replies leaves the reader at the fold", async ({ page }) => {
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

for (const width of [1280]) {
  for (const method of ["keyboard", "menu"] as const) {
    // SLOW(>=2s): send a question back via b (with focus on the option) or the menu's Ask back,
    // If this test fails because it is brittle, delete it.
    test(`a question back via ${method} keeps Answer stable when the waiting line appears at ${width}px`, async ({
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
      expect(
        Math.abs(after - before),
        "Answer stays in place after the question back and the waiting line"
      ).toBeLessThanOrEqual(1);
    });
  }
}

// SLOW(>=2s): let Rewrite land, then show and hide the original wording.
// If this test fails because it is brittle, delete it.
test("rewriting and toggling the original wording leave the reader's place alone", async ({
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
// If this test fails because it is brittle, delete it.
for (let turn = 1; turn <= 60; turn += 1) {
test(`ZZ sampled ${turn}`, async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1000 });
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const longer = `${REWRITTEN} The audit reads the ledger before the move.`;
  await setModelRules([
    rewriteRule(await keptRewrite(seeded.askId, (question) => question.replace(QUESTION, longer))),
  ]);
  const hand = await openSurface(page, "reading pane", seeded);
  await hand.grab();
  await page.evaluate((askId) => {
    const kept: object[] = [];
    (window as unknown as { zz: object[] }).zz = kept;
    const focused = document.activeElement;
    const read = () => {
      const card = document.querySelector(`[data-testid="inbox-pane"] [data-ask-card="${askId}"]`);
      const answer = card?.querySelector("[data-ask-action]");
      const question = card?.querySelector("[data-ask-question]");
      kept.push({
        a: answer?.getBoundingClientRect().top ?? null,
        f: document.activeElement === focused,
        q: question?.getBoundingClientRect().height ?? null,
        r: card?.textContent?.includes("The release ledger is ready.") ?? false,
        t: performance.now(),
      });
      requestAnimationFrame(() => setTimeout(read, 0));
    };
    read();
  }, seeded.askId);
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
  const t0 = await page.evaluate(() => performance.now());
  const text = "The release ledger is ready.";
  await createComment(seeded.issueKey, { ask_id: seeded.askId, body: text }, asSession());
  await expect(pane.getByText(text, { exact: true })).toBeVisible();
  await frameAndTask(page);
  const after = await answer.evaluate((element) => element.getBoundingClientRect().top);
  const t1 = await page.evaluate(() => performance.now());
  await page.evaluate(() => new Promise((done) => setTimeout(done, 900)));
  const frames = await page.evaluate(
    () =>
      (window as unknown as { zz: { a: number; f: boolean; q: number; r: boolean; t: number }[] }).zz
  );
  const near = (t: number) => frames.reduce((x, y) => (Math.abs(y.t - t) < Math.abs(x.t - t) ? y : x));
  const start = near(t0);
  const later = frames.filter((each) => each.t >= start.t);
  const apart = later.map((each) => each.a - start.a - (each.q - start.q));
  const reply = later.findIndex((each) => each.r);
  const beforeReply = later[reply - 1];
  const afterReply = later[reply];
  const lastMove = later.reduce((t, each, n) => {
    const past = later[n - 1];
    return past !== undefined && Math.abs(each.a - past.a) > 0.05 ? each.t : t;
  }, start.t);
  console.log(
    `ZZ ${JSON.stringify({
      apartMost: Number(Math.max(...apart.map(Math.abs)).toFixed(2)),
      apartOver1: apart.filter((each) => Math.abs(each) > 1).length,
      atReply: beforeReply && afterReply ? Number((afterReply.a - beforeReply.a - (afterReply.q - beforeReply.q)).toFixed(2)) : null,
      endVsStart: Number(((later.at(-1)?.a ?? 0) - start.a).toFixed(2)),
      focusLost: frames.filter((each) => !each.f).length,
      frames: later.length,
      lastMoveMs: Math.round(lastMove - start.t),
      moved: Number((after - before).toFixed(2)),
      questionGrew: Number((near(t1).q - start.q).toFixed(2)),
      red: Math.abs(after - before) > 1,
      replyMs: reply < 0 ? null : Math.round((later[reply]?.t ?? 0) - start.t),
      wholeGrowth: Number((Math.max(...frames.map((each) => each.q ?? 0)) - (frames[0]?.q ?? 0)).toFixed(2)),
    })}`
  );
});
}

// SLOW(>=2s): hold stale reads while the asker changes the question, then receive a reply.
// If this test fails because it is brittle, delete it.
test("a reply preserves Answer after the question-changed warning appears", async ({ page }) => {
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
  await page.route("**/api/**", async (route) => {
    const url = new URL(route.request().url());
    if (
      holding &&
      route.request().method() === "GET" &&
      (inboxRead(url) || url.pathname.includes(ask.id))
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
    expect(
      Math.abs(after - before),
      "the reply leaves Answer in place after the warning"
    ).toBeLessThanOrEqual(1);
  } finally {
    holding = false;
    for (const release of held.splice(0)) release();
  }
});

const LONG_REPLY = "The mirror holds every ledger row, and the audit reads each one. ".repeat(8);

for (const width of [1280]) {
  // SLOW(>=2s): seed two read replies, then wait for the third, which folds the first.
  // If this test fails because it is brittle, delete it.
  test(`a reply that folds a longer one keeps Answer still at the column's top at ${width}px`, async ({
    page,
  }) => {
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
    expect(
      Math.abs(after - before),
      "the folding reply leaves Answer in place"
    ).toBeLessThanOrEqual(1);
  });
}
