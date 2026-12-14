/** These rows take Chromium offline and reconnect it to the real Dispatch server. They check the
 * live regions, the page while it cannot read, and the writes Dispatch records on reconnect.
 * @stack real the server records each write the page kept offline once Chromium reconnects, and
 * its answers decide what Pending changes says */
import type { DispatchEvent } from "@legion/contracts";

import { RETRY_TEXT } from "../web/src/components/component-words";
import {
  ASK_ANSWER_LATE,
  ASK_ANSWER_OFFLINE,
  ASK_CLARIFICATION_OFFLINE,
  ASK_FORM_WORDS,
  ASK_HAND_ON_WORDS,
  ASK_RECORD_WORDS,
  HAND_ON_OFFLINE,
} from "../web/src/features/ask-body/ask-body-words";
import { COMPOSER_OFFLINE } from "../web/src/features/conversation/composer-words";
import { DECISION_CHANGE_OFFLINE } from "../web/src/features/decision-card/decision-card-words";
import {
  DOC_CONNECTION_LABELS,
  DOC_OFFLINE_EMPTY,
  REVIEW_LATE,
  REVIEW_OFFLINE,
  unconfirmedEditsText,
} from "../web/src/features/doc/doc-words";
import {
  APPROVE_LATE,
  APPROVE_OFFLINE,
  ASK_REPLY_OFFLINE,
  bulkSnoozeOffline,
  dismissOffline,
  RESTORE_ALL_OFFLINE,
  SNOOZE_OFFLINE,
} from "../web/src/features/inbox/inbox-words";
import {
  backOnlineNoticeText,
  offlineNoticeText,
  RECONNECTING_TEXT,
} from "../web/src/features/shell/shell-words";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import {
  notConfirmedRowText,
  notConfirmedText,
  notSentSendNote,
  notSentText,
  pendingOfflineText,
  pendingRefusedText,
  SEND_KIND_WORDS,
  STOP_TRYING_LABEL,
  STOPPED_SEND_WORDS,
  sameKeyRetryNote,
  UNKEYED_RETRY_NOTE,
} from "../web/src/features/writes/write-words";
import { agentRow, getSentMessages, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createIssue,
  createProject,
  disconnectLiveSockets,
  editArtifact,
  getArtifact,
  getArtifactText,
  getAsk,
  getInbox,
  getIssueEvents,
  listAgentMessages,
  listComments,
  listMyReplies,
  requestApproval,
  userHeaders,
  withOpenedAsk,
} from "./api";
import { pressMenuItem, sendAskBack } from "./ask-card";
import { blockId, connectedDot, documentEditor, documentTransport } from "./editor";
import { listTrigger, pickFromList } from "./filters";
import { askCard, askControls, inboxList, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import {
  agentRowId,
  asSession,
  holdReadMarks,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { chooseView } from "./inbox-view";
import {
  distinctKeys,
  keptAges,
  pendingWrites,
  replayed,
  runClockUntil,
  watchWrites,
} from "./keyed-writes";
import { READING_PANE_WIDTH } from "./reading-pane";
import { holdPosts, navigateInApp, refusePosts, WRITE_REFUSED } from "./sends";
import { expandedState } from "./settled";
import { expectRegion, region } from "./sr-contract";
import { expect, type Locator, type Page, type Route, test } from "./test";

const PROJECT = "OFFVIEW";
const SPEC = "Store each notice.\n";
const NEEDS_YOU_ASK = { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" };
const ASK_ANSWER = { expected_edited_at: null, selected: ["Ship"] };

async function issue(title: string) {
  return createIssue({ project: PROJECT, spec: SPEC, title });
}

function button(scope: Page | Locator, name: string): Locator {
  return scope.getByRole("button", { exact: true, name });
}

async function chooseShow(page: Page, view: "inbox" | "dismissed"): Promise<void> {
  await chooseView(page, "Show", view);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog", { name: "View" })).toHaveCount(0);
}

async function notice(
  scope: Page | Locator,
  id: string,
  words: string,
  role: "status" | "alert" = "status"
) {
  await expectRegion(scope, id, role, words);
}

async function expectLate(scope: Page | Locator, id: string, words: string) {
  await notice(scope, id, words);
  await expect(button(region(scope, id).locator(".."), STOP_TRYING_LABEL)).toBeVisible();
}

async function eventCount(key: string, type: DispatchEvent["type"]) {
  return (await getIssueEvents(key)).filter((event) => event.type === type).length;
}

test.use({ viewport: { height: 900, width: READING_PANE_WIDTH } });

test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "Offline view" });
});

// SLOW(>=2s): Load the issue and Inbox in one tab, then wait for two writes, a stopped pin and a live socket close.
test("[off-answer] [sr-shell-connection] [sr-shell-pending-writes] [sr-shell-pending-refused] [sr-ask-offline] Pending changes alerts on a refused review but not on a stopped pin", async ({
  page,
  context,
}) => {
  const asked = await issue("Offline answer");
  const ask = await createAsk(asked.key, NEEDS_YOU_ASK, asSession());
  const reviewed = await issue("Refused review");
  const artifact = await getArtifact(reviewed.primary_artifact_id);
  await requestApproval(artifact.id, {}, asSession());
  const reviewRoute = `/api/v1/artifacts/${artifact.id}/reviews`;
  const reviews = watchWrites(page, "POST", reviewRoute);
  // Answer the first attempt after reconnect. A transport error on an earlier attempt would
  // make the later 4xx inconclusive, since the earlier attempt might have reached Dispatch.
  const refuse = await refusePosts(page, `**${reviewRoute}`);
  await page.clock.install({ time: new Date("2026-12-04T09:45:00Z") });
  // The issue's approval chip is also on Conversation. Keep the document's automatic read mark
  // out of this row, so the tab has only the reader's two writes to count.
  const reviewPage = `/issues/${reviewed.key}/conversation`;
  await page.goto(reviewPage);
  const approve = button(page, "Approve");
  await expect(approve).toBeEnabled();
  await navigateInApp(page, "/");
  const card = await askCard(page, ask.id);
  await card.getByRole("radio", { name: "Ship" }).check();
  const time = await page.evaluate(() =>
    new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit" }).format(Date.now())
  );
  await context.setOffline(true);
  await notice(page, "sr-shell-connection", offlineNoticeText(time));
  await notice(card, "sr-ask-offline", ASK_ANSWER_OFFLINE);
  await button(card, "Answer").click();
  await notice(pendingWrites(page), "sr-shell-pending-writes", pendingOfflineText(1));
  // The list keeps the answered row in its place until Dispatch records the answer.
  await expect(inboxRow(page, ask.id)).toHaveCount(1);
  expect((await getAsk(ask.id)).ask.state).toBe("open");

  await navigateInApp(page, reviewPage);
  await approve.click();
  await notice(pendingWrites(page), "sr-shell-pending-writes", pendingOfflineText(2));
  await expect.poll(() => reviews.length).toBe(1);
  await context.setOffline(false);
  refuse();
  await notice(page, "sr-shell-connection", backOnlineNoticeText(1, 1, 0));
  await notice(
    pendingWrites(page),
    "sr-shell-pending-refused",
    pendingRefusedText(`Approval on ${artifact.name}`, WRITE_REFUSED.error),
    "alert"
  );
  await expect(page.getByRole("alert").filter({ hasText: WRITE_REFUSED.error })).toHaveCount(1);
  expect(reviews).toHaveLength(1);
  expect((await getAsk(ask.id)).ask).toMatchObject({
    state: "answered",
    answer: { selected: ["Ship"] },
  });
  expect(await eventCount(asked.key, "ask.answered")).toBe(1);

  // A key press clears the reconnect summary.
  await page.keyboard.press("Shift");
  await expect(region(page, "sr-shell-connection")).toHaveText("");

  await navigateInApp(page, reviewPage);
  const pin = button(page, "Pin issue");
  await expect(pin).toBeEnabled();
  const pinPath = `/api/v1/me/issues/${reviewed.key}/state`;
  await page.route(`**${pinPath}`, (route) =>
    route.request().method() === "PUT" ? route.abort("failed") : route.fallback()
  );
  await Promise.all([
    page.waitForEvent(
      "requestfailed",
      (request) => request.method() === "PUT" && request.url().endsWith(pinPath)
    ),
    pin.click(),
  ]);
  const pending = pendingWrites(page);
  await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
  await button(pending, STOP_TRYING_LABEL).click();
  const stopped = pending.getByText(
    `${notConfirmedRowText(`${reviewed.key} pinned`, "saved")} ${UNKEYED_RETRY_NOTE}`,
    { exact: true }
  );
  await expect(stopped).toBeVisible();
  const stoppedRow = stopped.locator("..");
  await expect(stoppedRow.getByRole("alert")).toHaveCount(0);
  await expect(region(stoppedRow, "sr-shell-pending-refused")).toHaveCount(0);
  const stoppedNote = `${notConfirmedText("the pin status", "saved")} ${UNKEYED_RETRY_NOTE}`;
  await expect(page.getByRole("alert").filter({ hasText: stoppedNote })).toHaveCount(1);
  await expect(button(stoppedRow, RETRY_TEXT)).toBeVisible();
  await expect(button(stoppedRow, "Discard")).toBeVisible();

  // Let the real socket close without spending its reconnect delay.
  await page.clock.pauseAt((await page.evaluate(() => Date.now())) + 1_000);
  await disconnectLiveSockets();
  await notice(page, "sr-shell-connection", RECONNECTING_TEXT);
});

// SLOW(>=2s): Dispatch records the first answer, then replays it after Stop trying and Retry.
test("[off-answer] [sr-ask-late] [sr-ask-offline] [sr-ask-answer-refused] a lost answer shows its unknown outcome and Retry saves no duplicate", async ({
  page,
  context,
}) => {
  const asked = await issue("Lost answer");
  const ask = await createAsk(asked.key, NEEDS_YOU_ASK, asSession());
  await page.clock.install();
  await page.goto("/");
  const card = await askCard(page, ask.id);
  await card.getByRole("radio", { name: "Ship" }).check();

  const askRoute = `**/api/v1/asks/${ask.id}`;
  const inboxRoute = /\/api\/v1\/inbox(?:\?|$)/u;
  const path = `/api/v1/asks/${ask.id}/answer`;
  const answerRoute = `**${path}`;
  const releaseReads = Promise.withResolvers<void>();
  const holdRead = async (route: Route) => {
    await releaseReads.promise;
    await route.fallback();
  };
  await page.route(askRoute, holdRead);
  await page.route(inboxRoute, holdRead);
  const first = Promise.withResolvers<number>();
  const later: Route[] = [];
  let attempts = 0;
  await page.route(answerRoute, async (route) => {
    if (attempts++ !== 0) {
      later.push(route);
      return;
    }
    const response = await route.fetch();
    await route.abort("failed");
    first.resolve(response.status());
  });

  await button(card, "Answer").click();
  expect(await first.promise).toBe(200);
  await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
  await expectLate(card, "sr-ask-late", ASK_ANSWER_LATE);
  await context.setOffline(true);
  await notice(card, "sr-ask-offline", ASK_ANSWER_OFFLINE);
  await expect(region(card, "sr-ask-late")).toHaveCount(0);
  await context.setOffline(false);
  await expectLate(card, "sr-ask-late", ASK_ANSWER_LATE);
  await button(card, STOP_TRYING_LABEL).click();
  await page.unroute(answerRoute);
  await Promise.all(later.map((route) => route.abort("failed")));
  const stopped = region(card, "sr-ask-answer-refused");
  await expect(stopped).toHaveAttribute("role", "alert");
  await expect(stopped).toContainText(
    `${notConfirmedText("your answer", "saved")} ${sameKeyRetryNote("saved")}`
  );
  await expect(stopped).not.toContainText("Not sent");
  const retry = button(stopped, RETRY_TEXT);
  await expect(retry).toBeVisible();
  // Keep reads held until Retry has sent the write. The event for the first attempt would
  // otherwise remove the form and its Retry before the press.
  const response = replayed(page, "POST", path);
  await retry.click();
  expect((await runClockUntil(page, response)).status()).toBe(200);
  releaseReads.resolve();
  await page.unroute(askRoute, holdRead);
  await page.unroute(inboxRoute, holdRead);
  // The saved answer leaves the Inbox. Read the record in the issue's conversation.
  await navigateInApp(page, `/issues/${asked.key}/conversation`);
  await expect(
    page.getByRole("region", { name: "Conversation" }).getByTestId(`ask-${ask.id}`)
  ).toContainText(ASK_RECORD_WORDS.answered_by);
  expect((await getAsk(ask.id)).ask).toMatchObject({
    state: "answered",
    answer: { selected: ["Ship"] },
  });
  expect(await eventCount(asked.key, "ask.answered")).toBe(1);
});

// SLOW(>=2s): The answer reaches Dispatch and its answer is lost; the page's clock passes the
// resume window, then the reload and the Retry.
test("[off-answer] an answer whose request reached Dispatch before a reload says it may have been saved, and its Retry under the first key leaves one answer", async ({
  page,
}) => {
  const asked = await issue("Answer through a reload");
  const ask = await createAsk(asked.key, NEEDS_YOU_ASK, asSession());
  const path = `/api/v1/asks/${ask.id}/answer`;
  const writes = watchWrites(page, "POST", path);
  // The first attempt reaches Dispatch and its answer is lost on the way back. Every later one
  // fails before it reaches Dispatch until the Retry, so Dispatch records only the first.
  const reached = Promise.withResolvers<number>();
  let attempts = 0;
  let retrying = false;
  await page.route(`**${path}`, async (route) => {
    if (route.request().method() !== "POST" || retrying) return route.fallback();
    if (attempts++ > 0) return route.abort("internetdisconnected");
    reached.resolve((await route.fetch()).status());
    return route.abort("failed");
  });
  page.on("dialog", (dialog) => void dialog.accept());
  await page.clock.install();
  await page.goto(`/issues/${asked.key}/conversation`);
  const card = page.getByRole("region", { name: "Conversation" }).getByTestId(`ask-${ask.id}`);
  await card.getByRole("radio", { name: "Ship" }).check();
  await button(card, "Answer").click();
  expect(await reached.promise).toBe(200);
  // Pressed longer ago than this, the answer is not made again by the page a reload loads.
  await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
  await expect.poll(() => attempts).toBeGreaterThan(1);
  const kept = await keptAges(page);
  expect(kept).toEqual([{ age: expect.any(Number), status: "late" }]);
  expect(kept[0]?.age).toBeGreaterThan(KEPT_SEND_RESUME_MS);

  await page.reload();
  // Dispatch recorded the answer, so the card shows its record, and its turn says of the answer
  // the tab kept that it may have been saved.
  const turn = page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li")
    .filter({ has: page.getByTestId(`ask-${ask.id}`) });
  const stopped = `${notConfirmedText("your answer", "saved")} ${ASK_FORM_WORDS.stopped.closed}`;
  await expect(card).toContainText(ASK_RECORD_WORDS.answered_by);
  await expect(turn.getByText(stopped, { exact: true })).toBeVisible();
  await expect(page.locator("body")).not.toContainText(notSentText("your answer"));
  const indicator = pendingWrites(page);
  await expect(indicator).toContainText(
    `${notConfirmedRowText(`Answer to “${NEEDS_YOU_ASK.question}”`, "saved")} ${sameKeyRetryNote("saved")}`
  );
  const sentBeforeRetry = writes.length;
  const landed = replayed(page, "POST", path);
  retrying = true;
  await button(indicator, RETRY_TEXT).click();
  expect((await landed).status()).toBe(200);
  await expect(indicator).toHaveCount(0);
  await expect(turn.getByText(stopped, { exact: true })).toHaveCount(0);
  // The reloaded page made no attempt of its own, and the Retry went under the first key.
  expect(writes).toHaveLength(sentBeforeRetry + 1);
  expect(distinctKeys(writes)).toHaveLength(1);
  expect((await getAsk(ask.id)).ask).toMatchObject({
    state: "answered",
    answer: { selected: ["Ship"] },
  });
  expect(await eventCount(asked.key, "ask.answered")).toBe(1);
});

// SLOW(>=2s): Load two Spec tabs and an Inbox review, then read their three reviews from Dispatch.
test("[off-approval] [sr-spec-approval-offline] [sr-spec-approval-late] [sr-inbox-approval-offline] [sr-inbox-approval-late] spec reviews and Inbox approval stay pending offline and past the deadline", async ({
  page,
  context,
}) => {
  const approved = await issue("Approve in the Spec tab");
  const changed = await issue("Request changes in the Spec tab");
  const inboxIssue = await issue("Approve in the Inbox");
  const [, , inboxRequest] = await Promise.all([
    requestApproval(approved.primary_artifact_id, {}, asSession()),
    requestApproval(changed.primary_artifact_id, {}, asSession()),
    requestApproval(inboxIssue.primary_artifact_id, {}, asSession()),
  ]);
  const requested = withOpenedAsk(inboxRequest);
  const changePage = await context.newPage();
  const inboxPage = await context.newPage();
  await Promise.all([page, changePage, inboxPage].map((tab) => tab.clock.install()));
  await Promise.all([
    page.goto(`/issues/${approved.key}/spec`),
    changePage.goto(`/issues/${changed.key}/spec`),
    inboxPage.goto("/"),
  ]);
  const approve = button(page, "Approve");
  await expect(approve).toBeEnabled();
  await button(changePage, "Request changes").click();
  const dialog = changePage.getByRole("dialog", { name: "Request changes" });
  const reason = "Name the rollback path.";
  await dialog.getByLabel("Reason").fill(reason);
  const head = await askControls(inboxPage, requested.ask.id);
  const inboxApprove = button(head, "Approve");
  await expect(inboxApprove).toBeEnabled();
  const release = await Promise.all([
    holdPosts(page, `**/api/v1/artifacts/${approved.primary_artifact_id}/reviews`),
    holdPosts(changePage, `**/api/v1/artifacts/${changed.primary_artifact_id}/reviews`),
    holdPosts(inboxPage, `**/api/v1/asks/${requested.ask.id}/answer`),
  ]);

  await context.setOffline(true);
  await approve.click();
  await notice(page, "sr-spec-approval-offline", REVIEW_OFFLINE);
  await expect(documentEditor(page)).toContainText(SPEC.trim());
  await button(dialog, "Request changes").click();
  await notice(dialog, "sr-spec-approval-offline", REVIEW_OFFLINE);
  await expect(dialog.getByLabel("Reason")).toHaveValue(reason);
  await inboxApprove.click();
  await notice(inboxPane(inboxPage), "sr-inbox-approval-offline", APPROVE_OFFLINE);
  await expect(inboxRow(inboxPage, requested.ask.id)).toHaveCount(1);
  expect((await getAsk(requested.ask.id)).ask.state).toBe("open");

  await context.setOffline(false);
  await Promise.all(
    [page, changePage, inboxPage].map((tab) => tab.clock.fastForward(SEND_DEADLINE_MS + 1_000))
  );
  await expectLate(page, "sr-spec-approval-late", REVIEW_LATE);
  await expectLate(dialog, "sr-spec-approval-late", REVIEW_LATE);
  await expectLate(inboxPane(inboxPage), "sr-inbox-approval-late", APPROVE_LATE);
  for (const held of release) held.release();
  await Promise.all([
    runClockUntil(page, expect(button(page, "Approved v1")).toBeVisible()),
    runClockUntil(changePage, expect(button(changePage, "Changes requested")).toBeVisible()),
    runClockUntil(
      inboxPage,
      expect.poll(() => getAsk(requested.ask.id)).toMatchObject({ ask: { state: "answered" } })
    ),
  ]);
  // Once Dispatch records the approval, the Inbox lets go of the row it held.
  await runClockUntil(inboxPage, expect(inboxRow(inboxPage, requested.ask.id)).toHaveCount(0));
  const targets = [
    [approved, "approved", "artifact.approved"],
    [changed, "changes_requested", "artifact.changes_requested"],
    [inboxIssue, "approved", "artifact.approved"],
  ] as const;
  const outcomes = await Promise.all(
    targets.map(async ([target, state, event]) => {
      const [artifact, count] = await Promise.all([
        getArtifact(target.primary_artifact_id),
        eventCount(target.key, event),
      ]);
      return { approval: artifact.approval, count, state };
    })
  );
  for (const { approval, count, state } of outcomes) {
    expect(approval).toMatchObject({ state });
    expect(count).toBe(1);
  }
});

// SLOW(>=2s): Dispatch records the first approval and its answer is lost; Stop trying and the
// Retry follow on the page's clock.
test("[off-approval] [sr-inbox-approval-late] [sr-inbox-approval-refused] the Inbox's stopped Approve says it may have been recorded, and Retry under its first key records one approval", async ({
  page,
}) => {
  const target = await issue("Stop an Inbox approval");
  const requested = withOpenedAsk(
    await requestApproval(target.primary_artifact_id, {}, asSession())
  );
  const askId = requested.ask.id;
  await page.clock.install();
  await page.goto("/");
  const approve = button(await askControls(page, askId), "Approve");
  await expect(approve).toBeEnabled();

  const path = `/api/v1/asks/${askId}/answer`;
  const writes = watchWrites(page, "POST", path);
  // Reads wait until the Retry is out: the event for the first attempt would otherwise take the
  // request out of the Inbox, and its Retry with it.
  const askRoute = `**/api/v1/asks/${askId}`;
  const inboxRoute = /\/api\/v1\/inbox(?:\?|$)/u;
  const releaseReads = Promise.withResolvers<void>();
  const holdRead = async (route: Route) => {
    await releaseReads.promise;
    await route.fallback();
  };
  await page.route(askRoute, holdRead);
  await page.route(inboxRoute, holdRead);
  const answerRoute = `**${path}`;
  const first = Promise.withResolvers<number>();
  const later: Route[] = [];
  let attempts = 0;
  await page.route(answerRoute, async (route) => {
    if (attempts++ !== 0) {
      later.push(route);
      return;
    }
    const response = await route.fetch();
    await route.abort("failed");
    first.resolve(response.status());
  });

  await approve.click();
  expect(await first.promise).toBe(200);
  await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
  const pane = inboxPane(page);
  await expectLate(pane, "sr-inbox-approval-late", APPROVE_LATE);
  await button(region(pane, "sr-inbox-approval-late").locator(".."), STOP_TRYING_LABEL).click();
  await page.unroute(answerRoute);
  await Promise.all(later.map((route) => route.abort("failed")));
  const stopped = region(pane, "sr-inbox-approval-refused");
  await expect(stopped).toHaveAttribute("role", "alert");
  await expect(stopped).toContainText(
    `${notConfirmedText("your approval", "recorded")} ${sameKeyRetryNote("recorded")}`
  );
  const response = replayed(page, "POST", path);
  await button(stopped, RETRY_TEXT).click();
  expect((await runClockUntil(page, response)).status()).toBe(200);
  releaseReads.resolve();
  await page.unroute(askRoute, holdRead);
  await page.unroute(inboxRoute, holdRead);
  expect(distinctKeys(writes)).toHaveLength(1);
  await runClockUntil(page, expect(inboxRow(page, askId)).toHaveCount(0));
  const [artifact, approvals] = await Promise.all([
    getArtifact(target.primary_artifact_id),
    eventCount(target.key, "artifact.approved"),
  ]);
  expect(artifact.approval).toMatchObject({ state: "approved" });
  expect(approvals).toBe(1);
});

// SLOW(>=2s): Load an Inbox thread, an ask thread and a decision, then read their four comments.
test("[off-comment] [sr-composer-offline] [sr-ask-reply-offline] [sr-ask-offline] [sr-spec-decision-change-offline] [sr-shell-pending-writes] comment, reply, Ask back and Change wait offline without posting", async ({
  page,
  context,
}) => {
  const target = await issue("Offline comments");
  const open = await createAsk(target.key, { question: "Which release?" }, asSession());
  const answered = await createAsk(target.key, NEEDS_YOU_ASK, asSession());
  await answerAsk(answered.id, ASK_ANSWER);
  const root = await seedCommentThread(target.key, "Keep this comment", "The last reply.");
  const quote = "Choose the simpler store.";
  const title = "Where to store notices";
  const spec = target.primary_artifact_id;
  const shaped = await blockId(spec, SPEC.trim());
  // A decision is a `decision` block in the spec's `## Decisions` part. The agent writes it, so it
  // waits for the reader's review.
  await editArtifact(
    spec,
    {
      ops: [
        {
          after: "end",
          markdown: `## Decisions\n\n:::decision{#d1 shaped="dispatch://${target.key}/spec#b-${shaped}"}\n### ${title}\n\n${quote}\n:::\n`,
          op: "insert",
        },
      ],
      summary: "decided",
    },
    asSession()
  );
  const asksPage = await context.newPage();
  const decisionPage = await context.newPage();
  await holdReadMarks(page);
  await Promise.all([
    page.goto("/"),
    asksPage.goto(`/issues/${target.key}/conversation`),
    decisionPage.goto(`/issues/${target.key}/decisions`),
  ]);
  await selectRow(page, replyRowId(root));
  const thread = inboxPane(page);
  await expect(thread.getByText("The last reply.", { exact: true })).toBeVisible();
  const openCard = asksPage
    .getByRole("region", { name: "Conversation" })
    .getByTestId(`ask-${open.id}`);
  const answeredTurn = asksPage
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li")
    .filter({ has: asksPage.getByTestId(`ask-${answered.id}`) });
  await button(answeredTurn, "Write a reply").click();
  const decision = decisionPage.getByRole("region", { name: "Waiting for your review" });
  await button(decision, "Change").click();
  const change = decisionPage.getByRole("form", { name: `Change ${title}` });
  await expect(change.getByTestId("decision-quote")).toContainText(quote);
  const anchorQuote = await change.getByTestId("decision-quote").innerText();
  const writes = watchWrites(decisionPage, "POST", `/api/v1/issues/${target.key}/comments`);

  const comment = "Widen the window.";
  const reply = "This confirms the earlier answer.";
  const clarification = "Name the release first.";
  const proposal = "Measure the file store first.";
  await thread.getByRole("textbox", { name: "Reply" }).fill(comment);
  await answeredTurn.getByRole("textbox", { name: "Reply" }).fill(reply);
  await openCard.getByLabel("Your answer").fill(clarification);
  await change.getByRole("textbox").fill(proposal);
  await context.setOffline(true);
  await button(thread, "Send").click();
  await notice(thread, "sr-composer-offline", COMPOSER_OFFLINE.comment);
  await button(answeredTurn, "Reply").click();
  await notice(answeredTurn, "sr-ask-reply-offline", ASK_REPLY_OFFLINE);
  await sendAskBack(openCard);
  await notice(openCard, "sr-ask-offline", ASK_CLARIFICATION_OFFLINE);
  await button(change, "Send change").click();
  await notice(change, "sr-spec-decision-change-offline", DECISION_CHANGE_OFFLINE);
  await notice(pendingWrites(decisionPage), "sr-shell-pending-writes", pendingOfflineText(1));
  const bodies = [comment, reply, clarification, proposal];
  expect((await listComments(target.key)).filter(({ body }) => bodies.includes(body))).toEqual([]);
  await expect(thread.getByText("The last reply.", { exact: true })).toBeVisible();
  await expect(change.getByTestId("decision-quote")).toContainText(quote);

  await context.setOffline(false);
  await expect
    .poll(async () =>
      (await listComments(target.key))
        .filter(({ body }) => bodies.includes(body))
        .map(({ body }) => body)
        .sort()
    )
    .toEqual([...bodies].sort());
  expect(writes.at(-1)?.input).toEqual({
    anchor: { artifact: spec, quote: anchorQuote },
    body: proposal,
  });
});

// SLOW(>=2s): Open the document room, write to IndexedDB offline and wait for the saved edit.
test("[off-document-edit] [sr-spec-connection-dot] the document keeps an edit in the browser and sends it on reconnect", async ({
  page,
  context,
}) => {
  const target = await issue("Offline document edit");
  const artifact = target.primary_artifact_id;
  const edit = "Offline text.";
  await page.goto(`/issues/${target.key}/spec`);
  const editor = documentEditor(page);
  const dot = region(page, "sr-spec-connection-dot");
  await expect(connectedDot(page)).toBeVisible();
  await expect(editor).toContainText(SPEC.trim());
  await context.setOffline(true);
  await expect(dot).toHaveAttribute("role", "status");
  await expect(dot).toContainText(DOC_OFFLINE_EMPTY);
  // One input inserts one edit, so the singular wording is observable without guessing a count.
  await editor.press("ControlOrMeta+End");
  await page.keyboard.insertText(` ${edit}`);
  await expect(editor).toContainText(edit);
  await expect(dot).toContainText(unconfirmedEditsText(1));
  expect((await getArtifactText(artifact)).markdown).not.toContain(edit);

  await context.setOffline(false);
  await expect.poll(async () => (await getArtifactText(artifact)).markdown).toContain(edit);
  await expect(dot).toHaveAccessibleName(DOC_CONNECTION_LABELS.connected);
});

// SLOW(>=2s): Open the document room, hold its acknowledgements past the send deadline on the
// page's clock, then type offline with them held again.
test("[off-document-edit] [sr-spec-connection-dot] connected, the dot names an unacknowledged edit only past the send deadline, and offline at once", async ({
  page,
  context,
}) => {
  const target = await issue("Unacknowledged document edit");
  const artifact = target.primary_artifact_id;
  const transport = await documentTransport(page);
  await page.clock.install();
  await page.goto(`/issues/${target.key}/spec`);
  const editor = documentEditor(page);
  const dot = region(page, "sr-spec-connection-dot");
  await expect(connectedDot(page)).toHaveText(DOC_CONNECTION_LABELS.connected);
  await expect(editor).toContainText(SPEC.trim());

  // The room applies the edit and its acknowledgement is held, so the edit stays this browser's.
  transport.holdServerFrames();
  const held = "Held edit.";
  await editor.press("ControlOrMeta+End");
  await page.keyboard.insertText(` ${held}`);
  await expect(editor).toContainText(held);
  await page.clock.fastForward(SEND_DEADLINE_MS - 5_000);
  await expect(dot).toHaveText(DOC_CONNECTION_LABELS.connected);
  await page.clock.fastForward(6_000);
  await expect(dot).toContainText(unconfirmedEditsText(1));
  await expect.poll(async () => (await getArtifactText(artifact)).markdown).toContain(held);
  await transport.releaseServerFrames();
  await expect(dot).toHaveText(DOC_CONNECTION_LABELS.connected);

  transport.holdServerFrames();
  await context.setOffline(true);
  const offline = "Offline edit.";
  await page.keyboard.insertText(` ${offline}`);
  // Waiting less than the send deadline, so only the offline rule can name the edit here.
  await expect(dot).toContainText(unconfirmedEditsText(1), { timeout: SEND_DEADLINE_MS / 2 });
  await context.setOffline(false);
  await transport.releaseServerFrames();
  await expect.poll(async () => (await getArtifactText(artifact)).markdown).toContain(offline);
  await expect(dot).toHaveText(DOC_CONNECTION_LABELS.connected);
});

// SLOW(>=2s): Read the existing agent thread, then check the pending and the stored reply.
test("[off-message] [sr-composer-offline] [sr-inbox-pending-send] a message is a pending turn until Dispatch records it once", async ({
  page,
  context,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  const root = await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] });
  const body = "Hold the mirror for an hour.";
  await holdReadMarks(page);
  const agents = agentRow(page, THREAD_SESSION.session_id);
  const toggle = button(agents, THREAD_SESSION.title);
  await page.goto("/agents");
  await toggle.click();
  await expect(agents.getByRole("textbox", { name: "Comment" })).toBeVisible();
  await navigateInApp(page, "/");
  await selectRow(page, agentRowId(root));
  const thread = inboxPane(page);
  await expect(thread.getByText("Green.", { exact: true })).toBeVisible();
  await thread.getByRole("textbox", { name: "Comment" }).fill(body);
  await context.setOffline(true);
  await notice(thread, "sr-composer-offline", COMPOSER_OFFLINE.message);
  await button(thread, "Send").click();
  // The Inbox composer keeps its own draft. The Agents row shows that same write as a pending
  // turn because it was sent from another composer in this tab.
  await expect(thread.getByRole("textbox", { name: "Comment" })).toHaveValue(body);
  await navigateInApp(page, "/agents");
  if ((await expandedState("the agent row", toggle)) === "shut") await toggle.click();
  const pending = agents.getByTestId("agent-send-held");
  await notice(pending, "sr-inbox-pending-send", COMPOSER_OFFLINE.message);
  await expect(pending).toContainText(body);
  const matchingReplies = async () =>
    (await listAgentMessages(THREAD_SESSION.session_id))
      .find(({ message }) => message.id === root)
      ?.replies?.filter((reply) => reply.body === body) ?? [];
  expect(await matchingReplies()).toHaveLength(0);

  await context.setOffline(false);
  await expect(pending).toHaveCount(0);
  await navigateInApp(page, "/");
  await selectRow(page, agentRowId(root));
  await expect(thread.getByText(body, { exact: true })).toBeVisible();
  await expect.poll(matchingReplies).toHaveLength(1);
});

// SLOW(>=2s): Two composers send to one session while its sends are held, the page's clock
// passes the resume window, then the reload and both Retries.
test("[off-message] [sr-spec-composer-send-refused] a message a reload ended while it waited behind another to its session says it was not sent, the one ahead says it may have been delivered, and each Retry delivers once", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  const root = await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] });
  const ahead = "Hold the mirror for an hour.";
  const behind = "Then open it to everyone.";
  // Every send to the session, with the message it carries and its key. Until `holding` ends
  // each is held unanswered, so nothing reaches the session before the reload.
  const wire: { body: unknown; key: string | undefined }[] = [];
  const held: Route[] = [];
  let holding = true;
  await page.route(`**/api/v1/agents/${THREAD_SESSION.session_id}/messages`, async (route) => {
    const request = route.request();
    if (request.method() !== "POST") return route.fallback();
    wire.push({ body: request.postDataJSON().body, key: request.headers()["idempotency-key"] });
    if (holding) held.push(route);
    else await route.fallback();
  });
  page.on("dialog", (dialog) => void dialog.accept());
  await holdReadMarks(page);
  await page.clock.install();
  const agents = agentRow(page, THREAD_SESSION.session_id);
  const toggle = button(agents, THREAD_SESSION.title);
  const rowField = agents.getByRole("textbox", { name: "Comment" });
  await page.goto("/agents");
  await toggle.click();
  await expect(rowField).toBeVisible();
  await navigateInApp(page, "/");
  await selectRow(page, agentRowId(root));
  const thread = inboxPane(page);
  await expect(thread.getByText("Green.", { exact: true })).toBeVisible();
  await thread.getByRole("textbox", { name: "Comment" }).fill(ahead);
  await button(thread, "Send").click();
  await expect.poll(() => held.length).toBe(1);
  // The session takes its messages in press order, so this one waits behind the one held.
  await navigateInApp(page, "/agents");
  if ((await expandedState("the agent row", toggle)) === "shut") await toggle.click();
  await rowField.fill(behind);
  await button(agents, "Send").click();
  await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
  await expect
    .poll(async () =>
      (await keptAges(page))
        .map(({ age, status }) => ({ pastResume: age > KEPT_SEND_RESUME_MS, status }))
        .sort((a, b) => a.status.localeCompare(b.status))
    )
    .toEqual([
      { pastResume: true, status: "late" },
      { pastResume: true, status: "queued" },
    ]);
  expect(wire.map(({ body }) => body)).toEqual(wire.map(() => ahead));

  await page.reload();
  if ((await expandedState("the agent row", toggle)) === "shut") await toggle.click();
  const aheadTurn = agents.getByTestId("agent-send-held").filter({ hasText: ahead });
  await expect(aheadTurn.getByTestId("agent-send-error")).toHaveText(
    `${STOPPED_SEND_WORDS.unconfirmed} ${sameKeyRetryNote(STOPPED_SEND_WORDS.made)}`
  );
  const behindNote = region(agents, "sr-spec-composer-send-refused");
  await expect(behindNote).toHaveAttribute("role", "alert");
  await expect(behindNote).toContainText(notSentSendNote(SEND_KIND_WORDS.message));
  await expect(rowField).toHaveValue(behind);

  holding = false;
  await Promise.all(held.map((route) => route.abort("failed").catch(() => {})));
  const sentBeforeRetries = wire.length;
  await button(aheadTurn, RETRY_TEXT).click();
  await button(behindNote, RETRY_TEXT).click();
  await expect(aheadTurn).toHaveCount(0);
  await expect(behindNote).toHaveCount(0);
  const retries = wire.slice(sentBeforeRetries);
  expect(retries.map(({ body }) => body).sort()).toEqual([ahead, behind].sort());
  // The one ahead is asked again under the key its first attempt carried.
  expect(retries.find(({ body }) => body === ahead)?.key).toBe(wire[0]?.key);
  await expect
    .poll(async () => {
      const sent = await getSentMessages();
      return [ahead, behind].map((body) => sent.filter(({ message }) => message === body).length);
    })
    .toEqual([1, 1]);
});

// SLOW(>=2s): Open a warm and a cold picker, then read the hand-on and the cold list on reconnect.
test("[off-hand-on] [sr-ask-hand-on-offline] a loaded picker can hand on an ask while a cold picker cannot load people", async ({
  page,
  context,
}) => {
  const target = await issue("Offline hand-on");
  const warm = await createAsk(target.key, { question: "Which mirror?" }, asSession());
  const cold = await createAsk(target.key, { question: "Which file store?" }, asSession());
  await userHeaders("bob");
  const coldPage = await context.newPage();
  await Promise.all([page.goto("/"), coldPage.goto("/")]);
  const warmCard = await askCard(page, warm.id);
  const coldCard = await askCard(coldPage, cold.id);
  const picker = (tab: Page) => tab.getByRole("dialog", { name: ASK_HAND_ON_WORDS.hand_to });
  const bob = (tab: Page) => picker(tab).locator('[data-ask-hand-on-person="bob"]');
  // The picker reads the people only once it opens, so this tab reads them before going offline.
  await pressMenuItem(warmCard, "hand-on");
  await expect(bob(page)).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(picker(page)).toHaveCount(0);
  await context.setOffline(true);
  await pressMenuItem(warmCard, "hand-on");
  await bob(page).click();
  await notice(warmCard, "sr-ask-hand-on-offline", HAND_ON_OFFLINE);
  // With another question open, the warm question's row draws its hand-on control and status.
  await selectRow(page, cold.id);
  const warmRow = inboxRow(page, warm.id);
  await notice(warmRow, "sr-ask-hand-on-offline", HAND_ON_OFFLINE);
  await expect(
    warmRow.getByText(`${ASK_HAND_ON_WORDS.asked_of} bob`, { exact: true })
  ).toBeVisible();
  expect((await getAsk(warm.id)).ask.asked_of).not.toBe("bob");

  await pressMenuItem(coldCard, "hand-on");
  await expect(picker(coldPage)).toBeVisible();
  await expect(bob(coldPage)).toHaveCount(0);
  await expect(region(coldPage, "sr-ask-hand-on-offline")).toHaveCount(0);
  await selectRow(page, warm.id);
  await notice(warmCard, "sr-ask-hand-on-offline", HAND_ON_OFFLINE);
  await context.setOffline(false);
  await expect(bob(coldPage)).toBeVisible();
  await expect.poll(() => getAsk(warm.id)).toMatchObject({ ask: { asked_of: "bob" } });
  await expect(region(page, "sr-ask-hand-on-offline")).toHaveCount(0);
});

// SLOW(>=2s): Read both Inbox views, snooze three asks, and check both thread moves on reconnect.
test("[off-snooze] [off-dismiss] [sr-inbox-snooze-offline] [sr-inbox-bulk-snooze-offline] [sr-inbox-dismiss-offline] [sr-shell-connection] snooze and dismiss update the lists offline and reconnect counts each write", async ({
  page,
  context,
}) => {
  const target = await issue("Offline Inbox controls");
  const asks = await Promise.all(
    ["Single snooze", "First bulk snooze", "Second bulk snooze"].map((question) =>
      createAsk(target.key, { question }, asSession())
    )
  );
  const dismiss = await seedCommentThread(
    target.key,
    "Dismiss this thread",
    "Read before dismiss."
  );
  const restore = await seedCommentThread(
    target.key,
    "Restore this thread",
    "Read before restore."
  );
  const dismissId = replyRowId(dismiss);
  const restoreId = replyRowId(restore);
  const move = (id: string) => page.locator(`[data-inbox-dismiss="${id}"]`).first();
  const listed = async (state: "inbox" | "dismissed") =>
    (await listMyReplies({ kind: ["reply"], state })).rows?.map((row) => row.thread_id) ?? [];
  await page.goto("/?group=none");
  // Warm the paged Dismissed view with a server-stored dismissal for a different thread.
  await move(restoreId).click();
  await expect.poll(() => listed("dismissed")).toEqual([restore]);
  await chooseShow(page, "dismissed");
  await expect(inboxRow(page, restoreId)).toBeVisible();
  await chooseShow(page, "inbox");
  const threadMoves = watchWrites(page, "POST", "/api/v1/me/inbox/dismiss");
  const [single, ...bulk] = asks;
  if (single === undefined) throw new Error("No ask seeded for the single snooze");
  const head = await askControls(page, single.id);
  const snooze = listTrigger(head, `Snooze ${target.key}: ${single.question}`);
  await expect(snooze).toBeVisible();

  await context.setOffline(true);
  await pickFromList(snooze, "Tomorrow");
  await notice(page, "sr-inbox-snooze-offline", SNOOZE_OFFLINE);
  await expect(region(head, "sr-inbox-snooze-pending")).toBeEmpty();
  await expect(inboxRow(page, single.id)).toHaveAttribute("data-inbox-group", "all");

  for (const ask of bulk) await inboxRow(page, ask.id).getByRole("checkbox").check();
  const bar = page.getByRole("toolbar", { name: "Selected rows" });
  await pickFromList(listTrigger(bar, "Snooze selected asks"), "Tomorrow");
  await page.mouse.move(0, 0);
  await notice(bar, "sr-inbox-bulk-snooze-offline", bulkSnoozeOffline(2));
  for (const ask of bulk) await expect(inboxRow(page, ask.id)).toBeVisible();

  await move(dismissId).click();
  await notice(page, "sr-inbox-dismiss-offline", dismissOffline(1));
  await expect(inboxRow(page, dismissId)).toHaveCount(0);
  await chooseShow(page, "dismissed");
  await inboxRow(page, restoreId).getByRole("checkbox").check();
  await button(bar, "Select all").click();
  await button(bar, "Move to Inbox selected threads").click();
  await notice(page, "sr-inbox-dismiss-offline", RESTORE_ALL_OFFLINE);
  await expect(inboxRow(page, restoreId)).toHaveCount(0);
  expect(await listed("dismissed")).toEqual([restore]);
  expect(
    (await getInbox()).filter((row) => asks.some((ask) => ask.id === row.id) && row.snoozed_until)
  ).toEqual([]);

  await context.setOffline(false);
  // One single snooze, two separate writes from the bulk pick, and two thread moves.
  await notice(page, "sr-shell-connection", backOnlineNoticeText(5, 0, 0));
  await expect
    .poll(async () =>
      (await getInbox())
        .filter((row) => asks.some((ask) => ask.id === row.id) && row.snoozed_until)
        .map(({ id }) => id)
        .sort()
    )
    .toEqual(asks.map(({ id }) => id).sort());
  await chooseShow(page, "inbox");
  await expect(button(inboxList(page), "Later (3)")).toBeVisible();
  for (const ask of asks) await expect(inboxRow(page, ask.id)).toHaveCount(0);
  await expect.poll(() => listed("dismissed")).toEqual([dismiss]);
  expect(await listed("inbox")).toEqual([restore]);
  const selectAll = threadMoves.at(-1)?.input;
  expect(selectAll).toMatchObject({ dismiss_through: expect.any(String), restore: true });
  expect(selectAll).not.toHaveProperty("threads");
});
