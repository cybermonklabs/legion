/** @stack real Reply in one press: each row's reply is a comment the server records on the ask,
 *  which stays open with no answer. */

import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { getAsk, requestApproval, withOpenedAsk } from "./api";
import { asTester, type Seeded, type Surface, seedProject, seedSurface } from "./ask-card";
import { nextFrames } from "./frames";
import { drawer, peekTrigger } from "./inbox-drawer";
import { inboxPane } from "./inbox-pane";
import { COMPACT_VIEWPORT_WIDTH } from "./inbox-threads";
import { settledState } from "./settled";
import { expect, type Locator, type Page, type Route, test } from "./test";
import { asUser } from "./users";

const CHECKED: readonly Surface[] = ["reading pane", "inbox row", "conversation", "margin"];

const APPROVAL_CHECKED: readonly Surface[] = ["inbox row", "conversation", "margin"];

const WIDTHS = [1280, 390] as const;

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
      const card = drawer(page).locator(selector);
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

async function expectReplied(askId: string, words: string, count = 1): Promise<void> {
  await expect
    .poll(async () => {
      const read = await getAsk(askId);
      const bodies = (read.replies ?? []).map((reply) => reply.body);
      return {
        answers: (read.answers ?? []).length,
        last: bodies.at(-1),
        replies: bodies.length,
        state: read.ask.state,
        waiting: read.ask.waiting_on,
      };
    })
    .toEqual({ answers: 0, last: words, replies: count, state: "open", waiting: "agent" });
}

async function replyInOnePress(
  page: Page,
  card: Locator,
  askId: string,
  words: string,
  option: RegExp
): Promise<void> {
  const reply = card.locator("[data-ask-reply]");
  const action = card.locator("[data-ask-action]");
  await expect(reply).toHaveText("Reply");
  await expect(reply).toBeDisabled();
  await expect(action).toHaveText("Answer");
  await expect(action).toHaveAccessibleDescription("Pick an option first.");
  await card.locator("[data-ask-menu-button]").click();
  await expect(page.locator("[data-ask-menu]")).toBeVisible();
  await expect(page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]')).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(page.locator("[data-ask-menu]")).toHaveCount(0);

  await card.locator("[data-ask-answer]").fill(words);
  await expect(reply).toBeEnabled();
  await reply.click();
  await expectReplied(askId, words);
  await expect(card.locator("[data-ask-answer]")).toHaveValue("");

  await card.getByRole("radio", { name: option }).check();
  await expect(action).toHaveText("Answer");
  await card.locator("[data-ask-answer]").fill("And the one after it?");
  await reply.click();
  await expectReplied(askId, "And the one after it?", 2);
  await expect(action).toHaveText("Answer");
  await expect(card.getByRole("radio", { name: option })).toBeChecked();
}

for (const width of WIDTHS) {
  for (const surface of CHECKED) {
    test(`on the ${surface} at ${width} px a question with options replies in one press before and after an option is picked`, async ({
      browser,
    }) => {
      await seedProject();
      const seeded = await seedSurface(surface);
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const card = await openCard(page, surface, seeded, seeded.askId, width);
        await replyInOnePress(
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

  for (const surface of CHECKED) {
    test(`on the ${surface} at ${width} px b over a picked option replies in one press`, async ({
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
        await expectReplied(seeded.askId, "Which ledger moves first?");
        await expect(action).toHaveText("Answer");
        await expect(option).toBeChecked();
        await expect(card.locator("[data-ask-answer]")).toHaveValue("");
      } finally {
        await alice.close();
      }
    });
  }

  for (const surface of APPROVAL_CHECKED) {
    test(`on the ${surface} at ${width} px an approval request replies in one press before and after Approve is picked`, async ({
      browser,
    }) => {
      await seedProject();
      const seeded = await seedSurface("conversation");
      const request = withOpenedAsk(await requestApproval(seeded.artifactId, {}, asTester));
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const card = await openCard(page, surface, seeded, request.ask.id, width);
        await replyInOnePress(page, card, request.ask.id, "Which section changed?", /^Approve/);
      } finally {
        await alice.close();
      }
    });
  }

  test(`in the Inbox's reading column at ${width} px an approval request's Reply sends in one press`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedSurface("conversation");
    const request = withOpenedAsk(await requestApproval(seeded.artifactId, {}, asTester));
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width });
      await page.goto(`/?item=${request.ask.id}`);
      const foot = inboxPane(page).locator("[data-held-foot]");
      const send = foot.getByRole("button", { exact: true, name: "Reply" });
      await expect(send).toBeDisabled();
      await foot.getByRole("textbox", { name: "Note (optional)" }).fill("Which section changed?");
      await expect(send).toBeEnabled();
      await send.click();
      await expectReplied(request.ask.id, "Which section changed?");
    } finally {
      await alice.close();
    }
  });

  test(`in the Inbox's reading column at ${width} px a question with no options keeps Answer, and b and Reply send the box at once`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedSurface("reading pane", { options: [] });
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const card = await openCard(page, "reading pane", seeded, seeded.askId, width);
      const action = card.locator("[data-ask-action]");
      const reply = card.locator("[data-ask-reply]");
      await expect(action).toHaveText("Answer");
      await expect(reply).toHaveText("Reply");
      await expect(reply).toBeDisabled();
      await card.locator("[data-ask-menu-button]").click();
      await expect(page.locator("[data-ask-menu]")).toBeVisible();
      await expect(page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]')).toHaveCount(0);
      await page.keyboard.press("Escape");

      await card.locator("[data-ask-answer]").fill("Which ledger moves first?");
      await reply.click();
      await expectReplied(seeded.askId, "Which ledger moves first?");
      await expect(action).toHaveText("Answer");
      await expect(card.locator("[data-ask-answer]")).toHaveValue("");

      await card.locator("[data-ask-answer]").fill("And the ledger after it?");
      await card.locator("[data-ask-menu-button]").focus();
      await page.keyboard.press("b");
      await expectReplied(seeded.askId, "And the ledger after it?", 2);
      await expect(action).toHaveText("Answer");
    } finally {
      await alice.close();
    }
  });

  test(`in the Inbox's reading column at ${width} px a stopped reply stays held across reload`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedSurface("reading pane");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.clock.install();
      let card = await openCard(page, "reading pane", seeded, seeded.askId, width);
      const route = `**/api/v1/issues/${seeded.issueKey}/comments`;
      let tried = 0;
      await page.route(route, (request) => {
        tried += 1;
        return request.abort("failed");
      });
      await card.getByRole("radio", { name: /^Run it first/ }).check();
      await card.locator("[data-ask-answer]").fill("Which region?");
      await card.getByRole("radio", { name: /^Run it first/ }).focus();
      await page.keyboard.press("b");
      await expect.poll(() => tried, { message: "the store tried the reply" }).toBeGreaterThan(0);
      await page.clock.fastForward(SEND_DEADLINE_MS + 1);
      const stop = page.getByRole("button", { name: "Stop trying" }).first();
      await expect(stop).toBeVisible();
      await stop.click();
      await expect(card.getByRole("alert")).toContainText("Dispatch has not confirmed your reply");
      await page.reload();
      card = page.locator(`[data-ask-card="${seeded.askId}"] >> visible=true`).first();
      await expect(card).toBeVisible();
      const action = card.locator("[data-ask-action]");
      const box = card.locator("[data-ask-answer]");
      await expect(box).toHaveValue("Which region?");
      await expect(action).toHaveText("Answer");
      await expect(action).toHaveAttribute("aria-disabled", "true");
      await expect(action).toHaveAccessibleDescription(
        "Your reply may not have been sent. Press Reply to send it again, or change the words to send them as your answer."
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
      await box.press("ControlOrMeta+Shift+Enter");
      await expect.poll(async () => (await getAsk(seeded.askId)).ask.state).toBe("open");
      expect(answers).toBe(0);
      await page.unroute(route);
      await card.getByRole("radio", { name: /^Run it first/ }).focus();
      await page.keyboard.press("b");
      await expectReplied(seeded.askId, "Which region?");
      await expect(box).toHaveValue("");
      await expect(card.getByRole("radio", { name: /^Run it first/ })).toBeChecked();
      await expect(action).toBeEnabled();
    } finally {
      await alice.close();
    }
  });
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
          "Reply or answer"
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

test("b on Reply instead keeps focus through the send and hands it to the ancestor", async ({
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
    await expect(instead).toHaveText("Reply instead");
    await expect(instead).toBeFocused();
    await page.keyboard.press("b");
    await expect(instead).toHaveText("Sending…");
    await expect(instead).toBeFocused();
    release.resolve();
    await expectReplied(seeded.askId, "How does this fit the release plan?");
    await expect(instead).toHaveCount(0);
    await expect(ancestor).toBeFocused();
  } finally {
    release.resolve();
    await alice.close();
  }
});

test("a on Reply instead opens no list of people, and keeps the focus, so Enter replies and hands the question to no one", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("conversation", { options: [] });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const handedOn: string[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname.endsWith("/asked-of"))
        handedOn.push(request.postData() ?? "");
    });
    const card = await openCard(page, "conversation", seeded, seeded.askId, 1280);
    await card.locator("[data-ask-answer]").fill("How does this work?");
    await card.getByRole("button", { name: "Answer", exact: true }).click();
    const instead = card
      .getByRole("group", { name: "Your answer reads as a question" })
      .locator("button")
      .first();
    await expect(instead).toHaveText("Reply instead");
    await expect(instead).toBeFocused();
    await page.keyboard.press("a");
    await nextFrames(page);
    await expect(page.getByRole("combobox", { name: "Search people" })).toHaveCount(0);
    await expect(instead).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await expect(instead).toBeFocused();
    await page.keyboard.press("Enter");
    await expectReplied(seeded.askId, "How does this work?");
    expect(handedOn).toEqual([]);
  } finally {
    await alice.close();
  }
});
