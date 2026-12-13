/** @stack real Ask back in one press: each row's question back is a comment the server records on
 *  the ask, which stays open. */

import { getAsk, requestApproval, withOpenedAsk } from "./api";
import { asTester, type Seeded, type Surface, seedProject, seedSurface } from "./ask-card";
import { drawer, openDrawerRow, peekTrigger } from "./inbox-drawer";
import { inboxPane } from "./inbox-pane";
import { COMPACT_VIEWPORT_WIDTH } from "./inbox-threads";
import { watchWrites } from "./keyed-writes";
import { settledState } from "./settled";
import { expect, type Locator, type Page, type Route, test } from "./test";
import { asUser } from "./users";

/** The surfaces of the check, as `ask-card.ts` names them. */
const CHECKED: readonly Surface[] = ["reading pane", "inbox row", "conversation", "margin"];

/** The surfaces of the check that draw an approval request's card. */
const APPROVAL_CHECKED: readonly Surface[] = ["inbox row", "conversation", "margin"];

/** The widths of the check. */
const WIDTHS = [1280, 390] as const;

/** Opens the margin's sheet, which stands at the foot of the screen under 1280 px and draws its
 *  cards once its toggle opens it, unless the page opened it already. */
async function openReviewPanel(page: Page): Promise<void> {
  const sheet = page.getByTestId("margin-sheet");
  const toggle = sheet.getByRole("button", { name: /^Open review panel/ });
  const state = await settledState("the review panel", [
    ["open", sheet.and(page.locator('[data-expanded="true"]'))],
    ["shut", toggle],
  ]);
  if (state === "open") return;
  await toggle.click();
  await expect(sheet).toHaveAttribute("data-expanded", "true");
}

/** Opens `surface` at `width` and answers the card of `askId` it draws. Below 1280 px the Inbox
 *  page draws the card in its reading view, the one place it draws there, and a document's margin
 *  draws it in the sheet its toggle opens. */
async function openCard(
  page: Page,
  surface: Surface,
  seeded: Pick<Seeded, "issueKey">,
  askId: string,
  width: number
): Promise<Locator> {
  await page.setViewportSize({ height: 900, width });
  const selector = `[data-ask-card="${askId}"]`;
  switch (surface) {
    case "reading pane":
      await page.goto(`/?item=${askId}`);
      break;
    case "inbox row": {
      await page.goto("/agents");
      await peekTrigger(page).click();
      await openDrawerRow(page, askId);
      const card = drawer(page).locator(`[data-inbox-row="${askId}"] ${selector}`);
      await expect(card).toBeVisible();
      return card;
    }
    case "conversation":
      await page.goto(`/issues/${seeded.issueKey}/conversation`);
      break;
    default: {
      await page.goto(`/issues/${seeded.issueKey}/spec`);
      if (width < COMPACT_VIEWPORT_WIDTH) await openReviewPanel(page);
      const card = page.locator(`[data-margin-item="${askId}"] ${selector}`);
      await expect(card).toBeVisible();
      return card;
    }
  }
  const card = page.locator(`${selector} >> visible=true`).first();
  await expect(card).toBeVisible();
  return card;
}

/** Waits until the ask `askId` holds `question` as its `count`th reply, the last one, and stays
 *  open and waiting on the agent: what a question back leaves on it. */
async function expectAskedBack(askId: string, question: string, count = 1): Promise<void> {
  await expect
    .poll(async () => {
      const read = await getAsk(askId);
      const bodies = (read.replies ?? []).map((reply) => reply.body);
      return {
        last: bodies.at(-1),
        replies: bodies.length,
        state: read.ask.state,
        waiting: read.ask.waiting_on,
      };
    })
    .toEqual({ last: question, replies: count, state: "open", waiting: "agent" });
}

/** One press of Ask back on `card`: its action reads Ask back with nothing picked, refuses an
 *  empty box, holds no Ask back in its menu, and sends `question` as a reply on the ask, which
 *  stays open and waits on the agent; then picking `option` makes the action Answer, where the
 *  menu's Ask back and `b` send the box as a question back in one press of their own. */
async function askBackInOnePress(
  page: Page,
  card: Locator,
  askId: string,
  question: string,
  option: RegExp
): Promise<void> {
  const action = card.locator("[data-ask-action]");
  await expect(action).toHaveText("Ask back");
  await expect(action).toBeDisabled();
  const item = page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]');
  await card.locator("[data-ask-menu-button]").click();
  await expect(page.locator("[data-ask-menu]")).toBeVisible();
  await expect(item).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(page.locator("[data-ask-menu]")).toHaveCount(0);

  await card.locator("[data-ask-answer]").fill(question);
  await expect(action).toBeEnabled();
  await action.click();
  await expectAskedBack(askId, question);
  await expect(card.locator("[data-ask-answer]")).toHaveValue("");

  await card.getByRole("radio", { name: option }).check();
  await expect(action).toHaveText("Answer");
  // Once an option is picked the menu offers Ask back, which sends the box at once and leaves
  // the action Answer. (`b` is the card's key, which the reading column's row below presses:
  // where the card is in hand differs by surface.)
  await card.locator("[data-ask-answer]").fill("And the one after it?");
  await card.locator("[data-ask-menu-button]").click();
  await item.click();
  await expectAskedBack(askId, "And the one after it?", 2);
  await expect(action).toHaveText("Answer");
}

for (const width of WIDTHS) {
  for (const surface of CHECKED) {
    test(`on the ${surface} at ${width} px a question with options asks back in one press until an option is picked`, async ({
      browser,
    }) => {
      await seedProject();
      const seeded = await seedSurface(surface);
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const card = await openCard(page, surface, seeded, seeded.askId, width);
        await askBackInOnePress(
          page,
          card,
          seeded.askId,
          "Which ledger moves first?",
          /^Run it first/
        );
      } finally {
        await alice.close();
      }
    });
  }

  // On another ask of each surface, `b` over a picked option sends what the box holds as a
  // question back in one press, and the action stays Answer. The pick leaves the focus on the
  // picked option, inside the card, where the card's keys take `b`.
  for (const surface of CHECKED) {
    test(`on the ${surface} at ${width} px b over a picked option asks back in one press`, async ({
      browser,
    }) => {
      await seedProject();
      const seeded = await seedSurface(surface);
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const card = await openCard(page, surface, seeded, seeded.askId, width);
        const action = card.locator("[data-ask-action]");
        const option = card.getByRole("radio", { name: /^Run it first/ });
        await card.locator("[data-ask-answer]").fill("Which ledger moves first?");
        await option.check();
        await expect(action).toHaveText("Answer");
        await option.focus();
        await page.keyboard.press("b");
        await expectAskedBack(seeded.askId, "Which ledger moves first?");
        await expect(action).toHaveText("Answer");
        await expect(option).toBeChecked();
        await expect(card.locator("[data-ask-answer]")).toHaveValue("");
      } finally {
        await alice.close();
      }
    });
  }

  for (const surface of APPROVAL_CHECKED) {
    test(`on the ${surface} at ${width} px an approval request's menu asks back in one press without answering`, async ({
      browser,
    }) => {
      await seedProject();
      const seeded = await seedSurface("conversation");
      const request = withOpenedAsk(await requestApproval(seeded.artifactId, {}, asTester));
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const comments = watchWrites(page, "POST", `/api/v1/issues/${seeded.issueKey}/comments`);
        const answers = watchWrites(page, "POST", `/api/v1/asks/${request.ask.id}/answer`);
        const card = await openCard(page, surface, seeded, request.ask.id, width);
        const note = card.locator("[data-ask-answer]");
        await expect(note).toHaveCount(1);
        await expect(card.getByRole("button", { exact: true, name: "Approve" })).toHaveCount(1);
        await expect(
          card.getByRole("button", { exact: true, name: "Request changes" })
        ).toHaveCount(1);
        const item = page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]');
        await card.locator("[data-ask-menu-button]").click();
        await expect(item).toBeVisible();
        await expect(item).toHaveAttribute("aria-disabled", "true");
        await page.keyboard.press("Escape");
        await expect(page.locator("[data-ask-menu]")).toHaveCount(0);

        await note.fill("Which section changed?");
        await card.locator("[data-ask-menu-button]").click();
        await expect(item).toBeEnabled();
        await item.click();
        await expect
          .poll(() => comments.map((write) => write.input))
          .toEqual([{ ask_id: request.ask.id, body: "Which section changed?" }]);
        await expectAskedBack(request.ask.id, "Which section changed?");
        await expect(note).toHaveValue("");
        expect(answers).toHaveLength(0);
      } finally {
        await alice.close();
      }
    });
  }

  test(`in the Inbox's reading column at ${width} px an approval request's Reply asks back in one press`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedSurface("conversation");
    const request = withOpenedAsk(await requestApproval(seeded.artifactId, {}, asTester));
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const comments = watchWrites(page, "POST", `/api/v1/issues/${seeded.issueKey}/comments`);
      const answers = watchWrites(page, "POST", `/api/v1/asks/${request.ask.id}/answer`);
      await page.setViewportSize({ height: 900, width });
      await page.goto(`/?item=${request.ask.id}`);
      const card = inboxPane(page).locator(`[data-ask-card="${request.ask.id}"]`);
      await expect(card).toHaveCount(1);
      await expect(card).toBeVisible();
      const note = card.locator("[data-ask-answer]");
      await expect(note).toHaveCount(1);
      const send = card.getByRole("button", { exact: true, name: "Reply" });
      await expect(send).toHaveCount(1);
      await expect(send).toBeDisabled();
      await note.fill("Which section changed?");
      await expect(send).toBeEnabled();
      await send.click();
      await expect
        .poll(() => comments.map((write) => write.input))
        .toEqual([{ ask_id: request.ask.id, body: "Which section changed?" }]);
      await expectAskedBack(request.ask.id, "Which section changed?");
      expect(answers).toHaveLength(0);
    } finally {
      await alice.close();
    }
  });

  test(`in the Inbox's reading column at ${width} px a question with no options keeps Answer, and b and the menu's Ask back send the box at once`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedSurface("reading pane", { options: [] });
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const card = await openCard(page, "reading pane", seeded, seeded.askId, width);
      const action = card.locator("[data-ask-action]");
      await expect(action).toHaveText("Answer");
      const item = page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]');
      // With an empty box the menu's Ask back refuses, and sends nothing.
      await card.locator("[data-ask-menu-button]").click();
      await expect(item).toBeVisible();
      await expect(item).toHaveAttribute("aria-disabled", "true");
      await page.keyboard.press("Escape");

      // The menu's Ask back sends what the box holds at once, and the action stays Answer.
      await card.locator("[data-ask-answer]").fill("Which ledger moves first?");
      await card.locator("[data-ask-menu-button]").click();
      await item.click();
      await expectAskedBack(seeded.askId, "Which ledger moves first?");
      await expect(action).toHaveText("Answer");
      await expect(card.locator("[data-ask-answer]")).toHaveValue("");

      // `b` with the card in hand sends the next one, with no step between.
      await card.locator("[data-ask-answer]").fill("And the ledger after it?");
      await card.locator("[data-ask-menu-button]").focus();
      await page.keyboard.press("b");
      await expectAskedBack(seeded.askId, "And the ledger after it?", 2);
      await expect(action).toHaveText("Answer");
    } finally {
      await alice.close();
    }
  });

  test(`in the Inbox's reading column at ${width} px a stopped question back stays held across reload`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await seedProject();
    const seeded = await seedSurface("reading pane");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      let card = await openCard(page, "reading pane", seeded, seeded.askId, width);
      const route = `**/api/v1/issues/${seeded.issueKey}/comments`;
      await page.route(route, (request) => request.abort("failed"));
      await card.getByRole("radio", { name: /^Run it first/ }).check();
      await card.locator("[data-ask-answer]").fill("Which region?");
      await card.getByRole("radio", { name: /^Run it first/ }).focus();
      await page.keyboard.press("b");
      const stop = page.getByRole("button", { name: "Stop trying" }).first();
      await expect(stop).toBeVisible({ timeout: 55_000 });
      await stop.click();
      await expect(card.getByRole("alert")).toContainText(
        "Dispatch has not confirmed your clarification"
      );
      await page.reload();
      card = page.locator(`[data-ask-card="${seeded.askId}"] >> visible=true`).first();
      await expect(card).toBeVisible();
      const action = card.locator("[data-ask-action]");
      const box = card.locator("[data-ask-answer]");
      await expect(box).toHaveValue("Which region?");
      await expect(action).toHaveText("Answer");
      await expect(action).toHaveAttribute("aria-disabled", "true");
      await expect(action).toHaveAccessibleDescription(
        "Your question back may not have been sent. Ask back to send it again, or change the words to send them as your answer."
      );
      await expect(page.getByRole("button", { name: "Retry" })).toHaveCount(0);
      let answers = 0;
      page.on("request", (request) => {
        if (
          request.method() === "POST" &&
          new URL(request.url()).pathname === `/api/v1/asks/${seeded.askId}/answer`
        )
          answers += 1;
      });
      await action.click({ force: true });
      await box.press("ControlOrMeta+Enter");
      await expect.poll(async () => (await getAsk(seeded.askId)).ask.state).toBe("open");
      expect(answers).toBe(0);
      await page.unroute(route);
      await card.getByRole("radio", { name: /^Run it first/ }).focus();
      await page.keyboard.press("b");
      await expectAskedBack(seeded.askId, "Which region?");
      await expect(box).toHaveValue("");
      await expect(card.getByRole("radio", { name: /^Run it first/ })).toBeChecked();
      await expect(action).toBeEnabled();
    } finally {
      await alice.close();
    }
  });
  // A kept answer is the reader's answer, its pick as well as its words. Its request is cut off in
  // the browser, so it never reaches Dispatch, and the page is reloaded: the page sends it again,
  // Dispatch refuses that send with a refusal that keeps the ask open, and Pending changes' Retry
  // meets the same refusal. The card still draws the pick beside the words, so its action is
  // Answer and its box the answer's, and one press records the answer, never a question back.
  test(`in the Inbox's reading column at ${width} px a kept answer whose new send Dispatch refuses keeps its pick, and its action answers`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedSurface("reading pane");
    const note = "Run the ledger first; the rest can wait.";
    const answerRoute = `**/api/v1/asks/${seeded.askId}/answer`;
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      let card = await openCard(page, "reading pane", seeded, seeded.askId, width);
      const held: Route[] = [];
      await page.route(answerRoute, (route) => {
        held.push(route);
      });
      await card.getByRole("radio", { name: /^Run it first/ }).check();
      await card.locator("[data-ask-answer]").fill(note);
      await card.locator("[data-ask-action]").click();
      await expect.poll(() => held.length).toBe(1);
      let refused = 0;
      await page.route(answerRoute, (route) => {
        refused += 1;
        return route.fulfill({
          body: JSON.stringify({
            code: "ASK_REVISION_REQUIRED",
            error: "expected_edited_at is required",
          }),
          contentType: "application/json",
          status: 400,
        });
      });
      await page.reload();
      for (const route of held) await route.abort("failed").catch(() => {});
      card = page.locator(`[data-ask-card="${seeded.askId}"] >> visible=true`).first();
      await expect.poll(() => refused).toBe(1);
      const keepsThePick = async () => {
        await expect(card.getByRole("radio", { name: /^Run it first/ })).toBeChecked();
        await expect(card.locator("[data-ask-action]")).toHaveText("Answer");
        await expect(card.locator("[data-ask-answer]")).toHaveAttribute(
          "aria-label",
          "Your answer"
        );
        await expect(card.locator("[data-ask-answer]")).toHaveValue(note);
      };
      await keepsThePick();
      await page.getByTestId("pending-writes").getByRole("button", { name: "Retry" }).click();
      await expect.poll(() => refused).toBe(2);
      await keepsThePick();

      await page.unroute(answerRoute);
      const sent = page.waitForRequest(
        (request) =>
          request.method() === "POST" &&
          new URL(request.url()).pathname === `/api/v1/asks/${seeded.askId}/answer`
      );
      await card.locator("[data-ask-action]").click();
      expect((await sent).postDataJSON()).toEqual(
        expect.objectContaining({ selected: [expect.stringMatching(/^Run it first/)], text: note })
      );
      await expect
        .poll(async () => {
          const read = await getAsk(seeded.askId);
          return { replies: (read.replies ?? []).length, state: read.ask.state };
        })
        .toEqual({ replies: 0, state: "answered" });
    } finally {
      await alice.close();
    }
  });
}

test("b on Ask back instead keeps focus through the send and hands it to the ancestor", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("conversation", { options: [] });
  const alice = await asUser(browser, "alice");
  const release = Promise.withResolvers<void>();
  try {
    const page = await alice.newPage();
    const card = await openCard(page, "conversation", seeded, seeded.askId, 1280);
    const ancestor = card.locator("xpath=..").locator("xpath=ancestor-or-self::*[@tabindex][1]");
    await expect(ancestor).toHaveCount(1);
    await page.route(`**/api/v1/issues/${seeded.issueKey}/comments`, async (route) => {
      if (route.request().method() === "POST") await release.promise;
      await route.continue();
    });
    await card.locator("[data-ask-answer]").fill("How does this fit the release plan?");
    await card.getByRole("button", { name: "Answer", exact: true }).click();
    const choice = card.getByRole("group", { name: "Your answer reads as a question" });
    const instead = choice.locator("button").first();
    await expect(instead).toHaveText("Ask back instead");
    await expect(instead).toBeFocused();
    await page.keyboard.press("b");
    await expect(instead).toHaveText("Sending…");
    await expect(instead).toBeFocused();
    release.resolve();
    await expectAskedBack(seeded.askId, "How does this fit the release plan?");
    await expect(instead).toHaveCount(0);
    await expect(ancestor).toBeFocused();
  } finally {
    release.resolve();
    await alice.close();
  }
});
