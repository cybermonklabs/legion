/** @stack real every decline is a write the server takes and the surfaces re-read; the kind it
 *  refuses to decline is the server's; the note's bound is the route's */
import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools";
import { expect, type Locator, type Page, test } from "@playwright/test";

import { openAgents } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  getAsk,
  getIssueEvents,
  requestApproval,
  resolveAsk,
  withOpenedAsk,
} from "./api";
import { pressMenuItem } from "./ask-card";
import { paragraphsOf } from "./bodies";
import { documentEditor, indexedBlockAsk } from "./editor";
import { askCard, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import { pressOnceTheShellListens } from "./keyboard";
import { runClockUntil, watchWrites } from "./keyed-writes";
import { SPLIT_WIDTH } from "./reading-pane";
import { resetDatabase } from "./reset";
import { signIn } from "./users";

const session = {
  actor: {
    kind: "session" as const,
    id: "e2e-session",
    origin: { session_title: "e2e-session-title", tmux: "dispatch:1.2" },
  },
  as: "agent" as const,
};

const shipOrHold = [{ label: "Ship" }, { label: "Hold" }];

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

async function offersDecline(page: Page, card: Locator): Promise<boolean> {
  await expect(card).toBeVisible();
  const chevron = card.locator("[data-ask-menu-button]");
  if ((await chevron.count()) === 0) return false;
  await chevron.click();
  const menu = page.locator("[data-ask-menu]");
  await expect(menu).toBeVisible();
  const offered = (await menu.locator('[data-ask-menu-item="decline"]').count()) === 1;
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  return offered;
}

function declineDialog(page: Page): Locator {
  return page.getByRole("dialog", { name: "Decline to answer" });
}

async function decline(page: Page, card: Locator, note: string): Promise<void> {
  await pressMenuItem(card, "decline");
  const dialog = declineDialog(page);
  await expect(dialog).toBeVisible();
  if (note !== "") {
    await dialog.getByLabel("Note (optional)").fill(note);
  }
  await dialog.getByRole("button", { exact: true, name: "Decline to answer" }).click();
  await expect(dialog).toHaveCount(0);
}

async function conversationCard(page: Page, issueKey: string, askId: string): Promise<Locator> {
  await page.goto(`/issues/${issueKey}`);
  await page.getByRole("tab", { name: "Conversation" }).click();
  return page.getByRole("region", { name: "Conversation" }).getByTestId(`ask-${askId}`);
}

// SLOW(>=2s): two page loads - the Inbox and the issue page - with a decline written through
test("a question declined from the Inbox with a note leaves the list and reads declined on the issue page", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Rollout order" });
  const ask = await createAsk(
    issue.key,
    { options: shipOrHold, question: "Which service moves first?" },
    session
  );
  const note = "The release owner decides this one.";

  await page.goto("/");
  const card = await askCard(page, ask.id);
  await expect(card).toContainText("Which service moves first?");
  await decline(page, card, note);

  await expect(inboxRow(page, ask.id)).toHaveCount(0);
  await expect(page.getByText("Nothing needs you")).toBeVisible();
  await expect
    .poll(async () => (await getAsk(ask.id)).ask.resolution, {
      intervals: [50, 50, 100, 200, 500],
    })
    .toMatchObject({ kind: "declined", reason: note });

  const record = await conversationCard(page, issue.key, ask.id);
  await expect(record.getByTestId("ask-resolution-badge")).toHaveText("Declined");
  await expect(record).toContainText("alice declined to answer");
  await expect(record).toContainText(note);
  await expect(record).not.toContainText("Withdrawn");
  await expect(record).not.toContainText("Retracted by");
  await expect(record).not.toContainText("Resolved by");
  expect(await offersDecline(page, record)).toBe(false);
});

// SLOW(>=2s): the reading column drawn at its own width, a decline written in it, and the issue
test("the Inbox's reading pane declines a question with no note at all", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Retry budget" });
  const ask = await createAsk(
    issue.key,
    { options: shipOrHold, question: "Should the mirror keep retrying?" },
    session
  );

  await page.setViewportSize({ height: 900, width: SPLIT_WIDTH });
  await page.goto("/");
  await selectRow(page, ask.id);
  const pane = inboxPane(page);
  await expect(pane).toBeVisible();
  const card = pane.getByTestId(`ask-${ask.id}`);
  await expect(card).toContainText("Should the mirror keep retrying?");
  await decline(page, card, "");

  await expect(inboxRow(page, ask.id)).toHaveCount(0);
  await expect
    .poll(async () => (await getAsk(ask.id)).ask.resolution, {
      intervals: [50, 50, 100, 200, 500],
    })
    .toMatchObject({ kind: "declined", reason: "" });

  const record = await conversationCard(page, issue.key, ask.id);
  await expect(record.getByTestId("ask-resolution-badge")).toHaveText("Declined");
  await expect(record).toContainText("alice declined to answer");
  await expect(record).not.toContainText("declined to answer -");
});

test("an approval request beside a question in one Inbox draws no Decline to answer", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const questionIssue = await createIssue({ project: "CORE", title: "Rollout order" });
  const question = await createAsk(
    questionIssue.key,
    { options: shipOrHold, question: "Which service moves first?" },
    session
  );
  const approvalIssue = await createIssue({
    project: "CORE",
    spec: "# Ledger rollout\n\nThe ledger moves first, and the mirror follows it.\n",
    title: "Ledger rollout",
  });
  const approval = withOpenedAsk(
    await requestApproval(
      approvalIssue.primary_artifact_id,
      { summary: "The ledger-first rollout." },
      session
    )
  );

  await openAgents(page);
  await pressOnceTheShellListens(page, "i");
  const drawer = page.getByRole("dialog", { name: "Inbox" });
  await expect(drawer.locator("[data-inbox-row]")).toHaveCount(2);

  const questionCard = drawer.getByTestId(`ask-${question.id}`);
  expect(await offersDecline(page, questionCard)).toBe(true);

  const approvalCard = drawer.getByTestId(`ask-${approval.ask.id}`);
  await expect(approvalCard).toContainText("(version 1)?");
  const options = approvalCard.getByRole("group", { name: "Answer options" });
  await expect(options.getByRole("radio", { name: /^Approve/ })).toHaveCount(1);
  await expect(options.getByRole("radio", { name: /^Request changes/ })).toHaveCount(1);
  expect(await offersDecline(page, approvalCard)).toBe(false);
});

// SLOW(>=2s): the spec's live document room is drawn before its block hosts a card, and the
test("a document's decision block and the issue page both draw Decline to answer", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const block = "rollout-order";
  const issue = await createIssue({
    project: "CORE",
    spec: [
      "# Rollout order",
      "",
      "The ledger and the mirror each keep a clock of their own.",
      "",
      `:::ask{#${block} urgency="med" multiple="false" state="open"}`,
      "Which service moves first?",
      "",
      "- Ledger first",
      "- Mirror first",
      ":::",
      "",
    ].join("\n"),
    title: "Rollout order",
  });
  const blockAsk = await indexedBlockAsk(issue.key, block);

  await page.goto(`/issues/${issue.key}`);
  const hosted = documentEditor(page)
    .locator(`[data-dispatch-ask-block="${block}"]`)
    .locator("article[data-testid^=ask-]");
  await expect(hosted).toBeVisible();
  expect(await offersDecline(page, hosted)).toBe(true);

  const listed = await conversationCard(page, issue.key, blockAsk.id);
  expect(await offersDecline(page, listed)).toBe(true);
});

// SLOW(>=2s): a seeded reply waited for until the server has moved the turn, then the Inbox and
test("a question waiting on its agent is declined from the Inbox", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Cold start" });
  const ask = await createAsk(
    issue.key,
    { options: shipOrHold, question: "Does a cold start replay the whole ledger?" },
    session
  );
  await createComment(issue.key, { ask_id: ask.id, body: "Which ledger do you mean?" });
  await expect
    .poll(() => getAsk(ask.id), { intervals: [50, 50, 100, 200, 500] })
    .toMatchObject({ ask: { waiting_on: "agent" } });

  await page.goto("/");
  const card = await askCard(page, ask.id);
  await expect(card.getByText("Waiting on e2e-session-title")).toBeVisible();
  await decline(page, card, "The agent decides this one without me.");

  await expect(inboxRow(page, ask.id)).toHaveCount(0);
  const record = await conversationCard(page, issue.key, ask.id);
  await expect(record.getByTestId("ask-resolution-badge")).toHaveText("Declined");
});

// SLOW(>=2s): three anchored asks settled into the document's margin, with a decline written in
test("the margin folds a declined ask away with a retracted one and keeps the answered decision", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: [
      "# Mirror runbook",
      "",
      "The mirror replays the ledger on a cold start.",
      "",
      "The mirror keeps a retry budget of its own.",
      "",
      "The mirror hands the lease back when it stops.",
      "",
    ].join("\n"),
    title: "Mirror runbook",
  });
  const anchored = (quote: string, question: string) =>
    createAsk(
      issue.key,
      { anchor: { artifact: "spec", quote }, options: shipOrHold, question },
      session
    );
  const answered = await anchored("replays the ledger", "Does a cold start replay it all?");
  await answerAsk(answered.id, { expected_edited_at: null, selected: ["Ship"] });
  const retracted = await anchored("retry budget", "Should the budget be three attempts?");
  await resolveAsk(
    retracted.id,
    { kind: "retracted", reason: "A newer question supersedes this one." },
    session
  );
  const declined = await anchored("hands the lease back", "Who takes the lease back?");

  await page.goto("/");
  await decline(page, await askCard(page, declined.id), "The lease owner decides this one.");

  await page.goto(`/issues/${issue.key}`);
  await page.getByRole("tab", { name: "Spec" }).click();
  const margin = page.getByTestId("margin-sheet");

  await expect(margin.getByTestId(`ask-${answered.id}`)).toBeVisible();
  await expect(margin.getByTestId(`ask-${declined.id}`)).toHaveCount(0);
  await expect(margin.getByTestId(`ask-${retracted.id}`)).toHaveCount(0);

  await margin.getByRole("button", { exact: true, name: "Resolved (2)" }).click();
  await expect(margin.getByTestId(`ask-${declined.id}`)).toContainText("alice declined to answer");
  await expect(margin.getByTestId(`ask-${retracted.id}`)).toContainText("Retracted by");
  await expect(margin.getByTestId(`ask-${answered.id}`)).toBeVisible();
});

// SLOW(>=2s): three asks on one issue, a decline written in the Inbox, and the issue page's
test("an answered ask and a declined ask draw no Decline to answer, which an open one draws", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Lease handover" });
  const ask = (question: string) =>
    createAsk(issue.key, { options: shipOrHold, question }, session);
  const answered = await ask("Does the lease move with the ledger?");
  await answerAsk(answered.id, { expected_edited_at: null, selected: ["Ship"] });
  const declined = await ask("Does the lease move with the mirror?");
  const open = await ask("Does the lease move at all?");

  await page.goto("/");
  await decline(page, await askCard(page, declined.id), "The lease owner decides this one.");

  await page.goto(`/issues/${issue.key}`);
  await page.getByRole("tab", { name: "Conversation" }).click();
  const conversation = page.getByRole("region", { name: "Conversation" });
  await expect(conversation.getByTestId(`ask-${answered.id}`)).toBeVisible();
  expect(await offersDecline(page, conversation.getByTestId(`ask-${answered.id}`))).toBe(false);
  await expect(
    conversation.getByTestId(`ask-${declined.id}`).getByTestId("ask-resolution-badge")
  ).toHaveText("Declined");
  expect(await offersDecline(page, conversation.getByTestId(`ask-${declined.id}`))).toBe(false);
  expect(await offersDecline(page, conversation.getByTestId(`ask-${open.id}`))).toBe(true);
});

// SLOW(>=2s): a note of 32,000 characters filled into the dialog, written, and read back from
test("the decline dialog counts what is left of the note's bound and takes a note of exactly it", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay window" });
  const ask = await createAsk(
    issue.key,
    { options: shipOrHold, question: "Which window does the mirror replay?" },
    session
  );

  await page.goto("/");
  const card = await askCard(page, ask.id);
  await pressMenuItem(card, "decline");
  const dialog = declineDialog(page);
  const left = dialog.getByText(/^\d+ characters? left$/);

  await expect(left).toHaveText(`${DISPATCH_EVENT_BODY_MAX} characters left`);
  const note = dialog.getByLabel("Note (optional)");
  const opening = "Ask the release owner.";
  await note.fill(opening);
  await expect(left).toHaveText(`${DISPATCH_EVENT_BODY_MAX - opening.length} characters left`);

  const whole = `${paragraphsOf(DISPATCH_EVENT_BODY_MAX - 1)}x`;
  expect(whole.length).toBe(DISPATCH_EVENT_BODY_MAX);
  await note.fill(whole);
  await expect.poll(async () => (await note.inputValue()).length).toBe(DISPATCH_EVENT_BODY_MAX);
  await expect(left).toHaveText("0 characters left");

  await dialog.getByRole("button", { exact: true, name: "Decline to answer" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(inboxRow(page, ask.id)).toHaveCount(0);
  await expect
    .poll(async () => (await getAsk(ask.id)).ask.resolution?.reason.length, {
      intervals: [50, 50, 100, 200, 500],
    })
    .toBe(DISPATCH_EVENT_BODY_MAX);
});

for (const width of [1440, 390]) {
  for (const place of ["dialog", "card"] as const) {
    test(`trial: a decline with no answer is retried once under its key in the ${place} at ${width}`, async ({
      page,
    }) => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Rollout order" });
      const ask = await createAsk(
        issue.key,
        { options: shipOrHold, question: "Which service moves first?" },
        session
      );
      const path = `/api/v1/asks/${ask.id}/decline`;
      const posts = watchWrites(page, "POST", path);
      let lost = true;
      await page.route(`**${path}`, (route) => (lost ? route.abort("failed") : route.fallback()));
      await page.setViewportSize({ height: 900, width });
      await page.clock.install();
      await page.goto("/");
      const card = await askCard(page, ask.id);
      await pressMenuItem(card, "decline");
      const dialog = declineDialog(page);
      await dialog.getByLabel("Note (optional)").fill("The release owner decides.");
      await dialog.getByRole("button", { exact: true, name: "Decline to answer" }).click();
      const alert = dialog.getByRole("alert");
      await runClockUntil(page, expect(alert).toBeVisible({ timeout: 60_000 }));
      const doubt = "Dispatch has not confirmed your decline: it may have been made. Retry sends it again.";
      await expect(alert).toContainText(doubt);
      const boxes: Record<string, unknown> = { dialog: await dialog.boundingBox() };
      let retry = dialog.getByRole("button", { exact: true, name: "Retry" });
      if (place === "dialog") {
        await dialog.getByLabel("Note (optional)").fill("Another note.");
        await expect(retry).toHaveCount(0);
        boxes.changed = await alert.textContent();
        await dialog.getByLabel("Note (optional)").fill("The release owner decides.");
        await expect(retry).toBeVisible();
        boxes.alert = await alert.boundingBox();
      } else {
        await page.keyboard.press("Escape");
        await expect(dialog).toHaveCount(0);
        await expect(card.getByText(doubt)).toBeVisible();
        retry = card.getByRole("button", { exact: true, name: "Retry" });
        await expect(retry).toHaveCount(1);
        boxes.card = await card.boundingBox();
        boxes.note = await card.getByText(doubt).boundingBox();
      }
      boxes.retry = await retry.boundingBox();
      boxes.page = await page.evaluate(() => [
        document.documentElement.scrollWidth,
        document.documentElement.clientWidth,
      ]);
      const sent = posts.length;
      lost = false;
      await retry.click();
      await runClockUntil(page, expect(inboxRow(page, ask.id)).toHaveCount(0, { timeout: 30_000 }));
      await expect(dialog).toHaveCount(0);
      expect(posts.slice(sent)).toEqual([posts[0]]);
      expect((await getAsk(ask.id)).ask.resolution).toMatchObject({
        kind: "declined",
        reason: "The release owner decides.",
      });
      const events = await getIssueEvents(issue.key);
      expect(events.filter((event) => event.type === "ask.resolved")).toHaveLength(1);
      expect(JSON.stringify({ ...boxes, posts: posts.length }), "TRIAL prints on purpose").toBe("");
    });
  }
}
