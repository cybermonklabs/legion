/** @stack real the answer is a write; approval is the server's computation; the withdrawal is the
 *  server's */
import {
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifact,
  getAsk,
  getInbox,
  getIssue,
  patchIssue,
  requestApproval,
  resolveAsk,
  reviewArtifact,
  snoozeAsk,
  unsnoozeAsk,
  withOpenedAsk,
} from "./api";
import { documentEditor, holdFirstRequest } from "./editor";
import { listTrigger, pickFromList } from "./filters";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { handTo } from "./hand-on";
import {
  headControls,
  inboxList,
  inboxPane,
  inboxRow,
  openPageControl,
  openPageLink,
  paneApprovalCard,
  paneCardOf,
  paneScroller,
  readingView,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import {
  ADDED_WORD,
  ANCHORED_QUESTION,
  CHANGE_CLASSES,
  CHANGED_BLOCKS,
  DECISION_BLOCK,
  DECISION_QUESTION,
  expectTwoColumns,
  INBOX,
  inboxAt,
  OPEN_BEFORE_HEADING,
  OPEN_PROJECT,
  OPEN_RUNBOOK_HEADING,
  OPEN_SPEC_HEADING,
  OPEN_TALK_DECISION,
  OPEN_TALK_HEADING,
  paneOffsets,
  REMOVED_WORD,
  RETIRED_BLOCK,
  SCOPE_ANCHOR,
  seedInbox,
  seedOpenPage,
  session,
  WINDOW_ANCHOR,
} from "./inbox-reading-pane";
import { onBody } from "./keyboard-issue";
import { answerTo, pendingWrites, watchWrites } from "./keyed-writes";
import {
  expectReadWhileHeld,
  holdIssuePatches,
  inboxRead,
  logReads,
  savesEnded,
  watchShown,
} from "./pick-writes";
import { hasReadingPane, PHONE_LAYOUT_WIDTH } from "./reading-pane";
import {
  expectBoxIsNamedStop,
  expectNoUnnamedScrollStop,
  expectRunsPast,
  walkTabStops,
} from "./scroll-box-stops";
import { navigateInApp } from "./sends";
import { type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

/**
 * The Inbox's reading column (INFRA-575), in the rows whose claim reaches the server: an answer
 * and an approval written and read back, the two withdrawals the server makes while the page
 * watches, the refusal that reads the Inbox back after it, and the row that reads a decision
 * block out of the live document editor. What the column draws over one fixed list - its two
 * shapes of card, its keys and its address, and the widths that take it away - is in
 * `inbox-reading-pane.stub.e2e.ts`; the seed both files read is in `inbox-reading-pane.ts`.
 */
// SLOW(>=2s): six Inbox rows seeded, the column read at two widths, then an answer read back.
test("the Inbox shows a decision block in the reading pane and answers it in two taps", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const list = inboxList(page);
    const pane = inboxPane(page);
    const block = pane.locator(`[data-dispatch-ask-block="${DECISION_BLOCK}"]`);

    // The column shows from the split width, so both widths draw the same two columns, select
    // the same first row, and place the same section heading at the top of the right column.
    for (const width of [1440, 1280]) {
      await page.setViewportSize({ height: 900, width });
      await page.goto(INBOX);
      await expectTwoColumns(page);
      await expect(list.locator("[data-inbox-row]").first()).toHaveAttribute(
        "data-inbox-selected",
        "true"
      );
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.decisionAskId);
      await expect(block).toContainText(DECISION_QUESTION);
      await expect(pane.getByTestId("pane-section-bar")).toBeVisible();
      // The column places the section's heading at its top, with the question below it. The
      // editor draws its blocks after the socket syncs, so the placement is polled for.
      await expect
        .poll(async () => {
          const offsets = await paneOffsets(page, DECISION_BLOCK);
          return offsets.heading - offsets.columnTop;
        })
        .toBeLessThanOrEqual(8);
      const placed = await paneOffsets(page, DECISION_BLOCK);
      expect(placed.heading - placed.columnTop).toBeGreaterThanOrEqual(0);
      expect(placed.block).toBeGreaterThan(placed.heading);
      // 36 lines stand between the heading and the question, so the answer is off the column.
      expect(placed.block).toBeGreaterThan(placed.columnBottom);
    }

    // "Skip to the answer" brings the decision block into the column it heads.
    await pane.getByRole("button", { name: "Skip to the answer" }).click();
    await expect
      .poll(async () => {
        const offsets = await paneOffsets(page, DECISION_BLOCK);
        return offsets.block >= offsets.columnTop - 1 && offsets.block < offsets.columnBottom;
      })
      .toBe(true);

    // Two taps answer it: the option, then Answer. The answer box stands in place and keeps
    // nothing the reader did not type - a reader who picks an option is done - and nothing else
    // is pressed. The card stands around the document the block is in, and the block itself
    // draws no second card (c-fixes row 11).
    const card = pane.locator(`[data-ask-card="${seed.decisionAskId}"]`).first();
    const answerBox = card.locator("[data-ask-answer]");
    await expect(answerBox).toHaveValue("");
    await card.getByRole("radio", { exact: true, name: "Ledger first" }).click();
    await expect(answerBox).toHaveValue("");
    await card.getByRole("button", { exact: true, name: "Answer" }).click();

    // The answered row leaves the list and the Inbox read behind it, and the next row is shown.
    await expect(list.locator(`[data-inbox-row="${seed.decisionAskId}"]`)).toHaveCount(0);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.approvalAskId);
    await expect
      .poll(async () => (await getInbox()).some((row) => row.id === seed.decisionAskId))
      .toBe(false);
  } finally {
    await alice.close();
  }
});
// SLOW(>=2s): six Inbox rows seeded, a version's changes read and approved, then another opened.
test("the reading pane approves a version and marks what changed since the last approval", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const pane = inboxPane(page);
    await page.goto(inboxAt(seed.approvalAskId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.approvalAskId);

    // The column shows the version Approve approves, with Approve in the card under the thread
    // (c-fixes row 12). The request is a fresh one at version 4, so the chip is "Awaiting
    // approval" and its action is plain Approve.
    const approve = pane
      .locator(`[data-ask-card="${seed.approvalAskId}"]`)
      .getByRole("button", { exact: true, name: "Approve" });
    await expect(approve).toBeVisible();
    await expect(pane.getByRole("region", { name: "Document version 4" })).toBeVisible();

    // Every block changed since the approved version 3 carries the changed-block class.
    const changed = pane.locator(".dispatch-change-block");
    await expect(changed).toHaveCount(CHANGED_BLOCKS);

    // Inside one changed paragraph the word marks cover the words that changed, and nothing else.
    const words = pane.locator(".dispatch-change-block", { hasText: "The retry budget is" });
    await expect(words).toHaveCount(1);
    await expect(words.locator(".dispatch-change-added")).toHaveText([ADDED_WORD]);
    await expect(words.locator(".dispatch-change-removed-words")).toHaveText([REMOVED_WORD]);

    // The removed block is drawn struck through between the two blocks it sat between.
    const removed = pane.locator(".dispatch-change-removed");
    await expect(removed).toHaveText([RETIRED_BLOCK]);
    const placement = await removed.evaluate((node) => ({
      after: node.nextElementSibling?.textContent ?? null,
      before: node.previousElementSibling?.textContent ?? null,
      struck: window.getComputedStyle(node).textDecorationLine,
    }));
    expect(placement.before).toBe(SCOPE_ANCHOR);
    expect(placement.after).toBe(WINDOW_ANCHOR);
    expect(placement.struck).toContain("line-through");

    // A paragraph both versions hold carries no mark at all.
    const unchanged = pane.locator("p", { hasText: SCOPE_ANCHOR });
    await expect(unchanged).toHaveCount(1);
    await expect(unchanged).not.toHaveClass(/dispatch-change-block/);
    await expect(
      unchanged.locator(".dispatch-change-added, .dispatch-change-removed-words")
    ).toHaveCount(0);

    // One tap approves the version the column is showing.
    await approve.click();
    await expect
      .poll(async () => (await getArtifact(seed.approvalArtifactId, { login: "alice" })).approval)
      .toMatchObject({ state: "approved", version: 4 });
    await expect(inboxList(page).locator(`[data-inbox-row="${seed.approvalAskId}"]`)).toHaveCount(
      0
    );

    // A first request has no approval to compare against, so the column marks nothing.
    // The reader moves to it in the list, as a tap does: this row proves what the column marks,
    // not what a cold load of its address draws.
    await navigateInApp(page, inboxAt(seed.firstApprovalAskId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.firstApprovalAskId);
    await expect(pane.getByRole("region", { name: "Document version 1" })).toBeVisible();
    for (const mark of CHANGE_CLASSES) {
      await expect(pane.locator(`.${mark}`)).toHaveCount(0);
    }
  } finally {
    await alice.close();
  }
});

/**
 * Whether the reading column holds `text` where a reader can read and copy it: as drawn text, or
 * as the value of a box it keeps. The column may keep a reader's unsent answer either way, so the
 * row reads the behaviour rather than one markup.
 */
function paneHoldsText(page: Page, text: string): Promise<boolean> {
  return page.evaluate((wanted) => {
    const pane = document.querySelector<HTMLElement>('[data-testid="inbox-pane"]');
    if (pane === null) return false;
    if ((pane.textContent ?? "").includes(wanted)) return true;
    return [
      ...pane.querySelectorAll<HTMLTextAreaElement | HTMLInputElement>("textarea, input"),
    ].some((field) => field.value.includes(wanted));
  }, text);
}

async function openQuestionInColumns(context: BrowserContext, askId: string) {
  const page = await context.newPage();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(inboxAt(askId));
  const card = inboxPane(page).getByTestId(`ask-${askId}`);
  const row = inboxList(page).locator(`[data-inbox-row="${askId}"]`);
  return { card, page, row };
}

function omitsAsk(body: unknown, askId: string): boolean {
  return Array.isArray(body) && !body.some((ask: { id: string }) => ask.id === askId);
}

function retractQuestion(askId: string, reason = "No longer needed.") {
  return resolveAsk(askId, { kind: "retracted", reason }, session);
}
// SLOW(>=2s): seed the Inbox, withdraw its selected question live, and read the next pane.
test("a question the server withdraws leaves the list at once and the next row is selected", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const list = inboxList(page);
    const pane = inboxPane(page);
    await page.goto(INBOX);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.decisionAskId);

    // The server takes the selected question away. The reader has typed nothing into it: the
    // Inbox selected its row for them when the page opened.
    await retractQuestion(seed.decisionAskId, "A newer question supersedes this one.");

    // It leaves at once, with no reload and no second look: a withdrawn question with a live
    // answer form invites an answer the server refuses. The next visible row in list order is
    // selected, as after an answer in the column, and the address follows it.
    await expect(list.locator(`[data-inbox-row="${seed.decisionAskId}"]`)).toHaveCount(0);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.approvalAskId);
    await expect(page).toHaveURL(inboxAt(seed.approvalAskId));
    await expect(
      pane
        .locator(`[data-ask-card="${seed.approvalAskId}"]`)
        .getByRole("button", { exact: true, name: "Approve" })
    ).toBeVisible();
    await expect(pane.getByTestId(`ask-${seed.decisionAskId}`)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// The same withdrawal with the reader's focus in the selected question's answer box, nothing typed
// there, and no press or key of theirs live when it lands. The column drawn next shows another
// question, so the loss is no act of the reader's: the focus stays on the page's body and nothing
// scrolls, as `components/focus-place.ts` answers every such loss, and the Inbox's keys answer from
// there. The row the selection moves to is the list's last, so the key is `k`.
// SLOW(>=2s): seed the Inbox, receive a withdrawal through its live feed, then step from the body.
test("a question the server withdraws under the focus in its answer box with no press of the reader's leaves the focus on the body, scrolls nothing, and k then selects the row above", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const pane = inboxPane(page);
    await page.goto(inboxAt(seed.anchoredAskId));
    const card = pane.getByTestId(`ask-${seed.anchoredAskId}`);
    await expect(card).toContainText(ANCHORED_QUESTION);
    // Focused by the page's own call, not by a press: no press of the reader's is armed.
    const answer = card.locator("[data-ask-answer]");
    await answer.focus();
    await expect(answer).toBeFocused();
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await resolveAsk(
      seed.anchoredAskId,
      { kind: "retracted", reason: "Answered on another issue." },
      session
    );
    await expect(inboxList(page).locator(`[data-inbox-row="${seed.anchoredAskId}"]`)).toHaveCount(
      0
    );
    await expect(pane.getByTestId(`ask-${seed.anchoredAskId}`)).toHaveCount(0);
    const next = await selectedRow(page).getAttribute("data-inbox-row");
    expect(next, "the Inbox selected the next row").not.toBeNull();
    await expectStillOnBody(page, offsets, before, "the column was drawn for the next question");

    await page.keyboard.press("k");
    await expect(selectedRow(page)).not.toHaveAttribute("data-inbox-row", next ?? "");
  } finally {
    await alice.close();
  }
});

// The same withdrawal below the split width, where the reading view stands in the list's place:
// gives way to the list, which says the item left, and the focus stays on the page's body with
// nothing scrolled (`components/focus-place.ts`'s doc has the rule). `@webkit` for the focus
// fixup that takes the answer box away with no `focusout`, which the `webkit` project lists.
// SLOW(>=2s): seed the Inbox, open a question in the reading view, then receive its withdrawal.
test("below the split width a question the server withdraws under the focus in its reading view, with no press of the reader's, leaves the focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 800, width: PHONE_LAYOUT_WIDTH });
    await page.goto(inboxAt(seed.anchoredAskId));
    const view = readingView(page);
    await expect(view).toHaveAttribute("data-inbox-reading-row", seed.anchoredAskId);
    const card = inboxPane(page).getByTestId(`ask-${seed.anchoredAskId}`);
    await expect(card).toContainText(ANCHORED_QUESTION);
    // Focused by the page's own call, not by a press: no press of the reader's is armed.
    const answer = card.locator("[data-ask-answer]");
    await answer.focus();
    await expect(answer).toBeFocused();
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await resolveAsk(
      seed.anchoredAskId,
      { kind: "retracted", reason: "Answered on another issue." },
      session
    );
    await expect(view).toHaveCount(0);
    await expect(inboxList(page)).toBeVisible();
    await expect(page.getByText("This item left your Inbox.")).toBeVisible();
    await expectStillOnBody(
      page,
      offsets,
      before,
      "the list came back after the open question left on its own"
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seed an anchored question, retain its draft through withdrawal, then step away.
test("a withdrawn question the reader was answering keeps its text in the column, closed", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  const typed = "Only on a cold start, and only back to the last lease.";
  try {
    const { card, page, row } = await openQuestionInColumns(alice, seed.anchoredAskId);
    await expect(card).toContainText(ANCHORED_QUESTION);

    // The reader is writing an answer to this question when the server takes it away.
    await card.locator("[data-ask-answer]").fill(typed);
    await retractQuestion(seed.anchoredAskId, "Answered on another issue.");

    // The one exception to the rule above: the column keeps the question, shows its closed state
    // in place of the answer form, and keeps what the reader typed where they can copy it.
    // The card's head names the state once; the record under it draws no badge.
    await expect(
      inboxPane(page).locator(`[data-ask-card="${seed.anchoredAskId}"] [data-ask-state]`)
    ).toBeVisible();
    await expect(card.getByRole("button", { exact: true, name: "Answer" })).toHaveCount(0);
    await expect(card.locator("[data-ask-answer]")).toHaveCount(0);
    await expect.poll(() => paneHoldsText(page, typed)).toBe(true);

    // Until the reader selects another row, which shows that row's question and nothing of this
    // one: the question is gone from the Inbox and its row with it.
    await page.keyboard.press("j");
    await expect(selectedRow(page)).not.toHaveAttribute("data-inbox-row", seed.anchoredAskId);
    await expect(card).toHaveCount(0);
    await expect(row).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
// SLOW(>=2s): seed an anchored question, await its withdrawn Inbox read, then release row focus.
test("j releases a withdrawn Inbox row that still has keyboard focus", async ({ browser }) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const { card, page, row } = await openQuestionInColumns(alice, seed.anchoredAskId);
    await card.locator("[data-ask-answer]").fill("Keep the last lease.");
    await row.focus();
    await expect(row).toBeFocused();

    const inboxAfterRetraction = page.waitForResponse(async (response) => {
      if (!inboxRead(new URL(response.url())) || !response.ok()) return false;
      return omitsAsk(await response.json(), seed.anchoredAskId);
    });
    await retractQuestion(seed.anchoredAskId);
    await inboxAfterRetraction;
    await expect(
      inboxPane(page).locator(`[data-ask-card="${seed.anchoredAskId}"] [data-ask-state]`)
    ).toBeVisible();
    await expect(row).toBeFocused();

    await page.keyboard.press("j");
    await expect(row).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
// SLOW(>=2s): hold the withdrawn Inbox response across a step, then deliver and remove its row.
test("j releases a withdrawn Inbox row whose removal arrives after the step", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  const inboxHeld = Promise.withResolvers<void>();
  const releaseInbox = Promise.withResolvers<void>();
  try {
    const { card, page, row } = await openQuestionInColumns(alice, seed.anchoredAskId);
    await card.locator("[data-ask-answer]").fill("Keep the last lease.");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.anchoredAskId);

    await page.route(inboxRead, async (route) => {
      const response = await route.fetch();
      if (response.ok() && omitsAsk(await response.json(), seed.anchoredAskId)) {
        inboxHeld.resolve();
        await releaseInbox.promise;
      }
      await route.fulfill({ response });
    });
    await retractQuestion(seed.anchoredAskId);
    await inboxHeld.promise;
    await row.focus();
    await page.keyboard.press("j");
    await expect(selectedRow(page)).not.toHaveAttribute("data-inbox-row", seed.anchoredAskId);

    releaseInbox.resolve();
    await expect(row).toHaveCount(0);
  } finally {
    releaseInbox.resolve();
    await alice.close();
  }
});
// SLOW(>=2s): six Inbox rows seeded, an answer refused by a route, and the Inbox read back.
test("an options-only answer the server refuses keeps its question in the column, with a Retry", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const list = inboxList(page);
    const pane = inboxPane(page);
    await page.goto(INBOX);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.decisionAskId);

    // The server refuses this one answer, in the words of its own route, and refuses it for a
    // reason the same answer may get past: the card offers Retry rather than closing its form.
    await page.route(`**/api/v1/asks/${seed.decisionAskId}/answer`, (route) =>
      route.fulfill({
        body: JSON.stringify({
          code: "ASK_REVISION_REQUIRED",
          error: "expected_edited_at is required",
        }),
        contentType: "application/json",
        status: 400,
      })
    );

    // The two taps of the row above, and nothing typed: with no draft to keep the question
    // here, the answer itself is what holds it.
    const block = pane.locator(`[data-dispatch-ask-block="${DECISION_BLOCK}"]`);
    await expect(block).toContainText(DECISION_QUESTION);
    await pane.getByRole("button", { name: "Skip to the answer" }).click();
    const card = pane.locator(`[data-ask-card="${seed.decisionAskId}"]`).first();
    await card.getByRole("radio", { exact: true, name: "Ledger first" }).click();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();

    // The refusal is in the card that wrote it, on the question it was written to, and the
    // reader can send the same answer again from there. The selection never moved on, and the
    // row the optimistic removal took is listed again - the server still has the question open.
    await expect(card.getByRole("alert")).toContainText("Could not save your answer.");
    await expect(card.getByRole("alert").getByRole("button", { name: "Retry" })).toBeVisible();
    await expect(block).toContainText(DECISION_QUESTION);
    await expect(page).toHaveURL(inboxAt(seed.decisionAskId));
    await expect(list.locator(`[data-inbox-row="${seed.decisionAskId}"]`)).toHaveCount(1);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.decisionAskId);
    await expect
      .poll(async () => (await getInbox()).some((row) => row.id === seed.decisionAskId))
      .toBe(true);
  } finally {
    await alice.close();
  }
});
// SLOW(>=2s): six Inbox rows seeded and the decision block's live document drawn before Enter.
test("Enter puts the focus in the selected decision block's answer field", async ({ browser }) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const pane = inboxPane(page);
    await page.goto(INBOX);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.decisionAskId);
    const card = pane.locator(`[data-ask-card="${seed.decisionAskId}"]`).first();
    const answerBox = card.locator("[data-ask-answer]");
    await expect(answerBox).toBeVisible();
    await expect(answerBox).not.toBeFocused();

    // One Enter, the key the Inbox offers for answering the selected question: the reader is in
    // the answer field, which stands in place. A field without the focus leaves every later
    // keystroke to the Inbox's own keys - `j` walks the list while the reader believes they are
    // writing an answer.
    await page.keyboard.press("Enter");
    await expect(answerBox).toBeFocused();

    // What the reader types then reaches the answer, and the selection stays where it was.
    await page.keyboard.type("Ledger first, for the lease.");
    await expect(card.locator("[data-ask-answer]")).toHaveValue("Ledger first, for the lease.");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.decisionAskId);
  } finally {
    await alice.close();
  }
});

// The row on the Inbox: at 1100 px, beside the list, the reading column's
// head carries the question's priority picker, and while
// a pick there is live - held by Playwright's route control at least `PICK_HOLD_MS`
// (`holdIssuePatches`) - the head shows it over every answer of the Inbox's read, which a rename
// of the issue starts (`api/event-refresh.ts`: an Inbox row shows its issue's title). The row
// records every value its picker shows, at every animation frame (`watchShown`), from the pick
// until the save ends.
// SLOW(>=2s): a save held three seconds while the Inbox reads the issue's rows again.
test("picker keeps a pick on screen: the priority on an Inbox row, over a read that answers while its save is out", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Priority under a held save" });
  await patchIssue(issue.key, { priority: 3 });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Ship it behind a flag?" },
    session
  );
  const renamed = "Priority under a held save, renamed while it is out";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 800, width: 1100 });
    const shown = await watchShown(page, `Priority of ${issue.key}`);
    const held = await holdIssuePatches(page, issue.key);
    const reads = logReads(page, inboxRead);
    await page.goto(INBOX);
    await selectRow(page, ask.id);
    const picker = listTrigger(page, `Priority of ${issue.key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P3`);

    await pickFromList(picker, "P1");
    await expect.poll(() => shown.values.at(-1)).toBe("P1");
    const fromPick = shown.values.length - 1;
    await expect.poll(() => held.sent.length).toBe(1);
    // A rename of the issue, straight to the server: its live event has the Inbox read the
    // issue's rows again, and the answer, carrying P3, lands while the pick's save is held.
    const renamedAt = Date.now();
    await patchIssue(issue.key, { title: renamed });
    // The head of the open row shows the new title.
    await expect(inboxPane(page).getByText(renamed).first()).toBeVisible();
    held.release();
    await savesEnded(page, held);

    expectReadWhileHeld(reads, held, renamedAt);

    expect(shown.values.slice(fromPick), "every value the row showed from the pick on").toEqual([
      "P1",
    ]);
    expect(await getIssue(issue.key)).toMatchObject({ priority: 1 });
    await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P1`);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two questions seeded, a held refusal delivered after a selection change, and a retry read back.
test("a priority pick from the column head that Dispatch refuses after the reader selects the next row still shows its refusal", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const nextQuestion = "Should the flag default to off?";
  const nextIssue = await createIssue({ project: "CORE", title: "Flag default" });
  const nextAsk = await createAsk(nextIssue.key, { question: nextQuestion }, session);
  const issue = await createIssue({ project: "CORE", title: "Flag rollout" });
  await patchIssue(issue.key, { priority: 3 });
  // The newer question comes first, irrespective of the priority the reader picks.
  const ask = await createAsk(issue.key, { question: "Should we roll out the flag?" }, session);
  const reason = "The rollout priority could not be saved.";
  const release = Promise.withResolvers<void>();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const path = `/api/v1/issues/${issue.key}`;
    let firstPatch: unknown;
    await page.route(`**${path}`, async (route) => {
      const request = route.request();
      if (request.method() !== "PATCH" || firstPatch !== undefined) return route.fallback();
      firstPatch = request.postDataJSON();
      await release.promise;
      await route.fulfill({ json: { code: "ISSUE_INPUT", error: reason }, status: 422 });
    });

    await page.goto(`${INBOX}&group=none&sort=newest`);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", ask.id);
    const head = await headControls(page);
    const picker = listTrigger(head, `Priority of ${issue.key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P3`);
    await pickFromList(picker, "P1");
    await page.mouse.move(0, 0);
    await expect.poll(() => firstPatch).toMatchObject({ priority: 1 });

    // The pick leaves the focus on the list's trigger, where a typed `j` searches the list. The
    // focus goes back to the row still selected, which a click on it would also select again, and
    // `j` moves the selection.
    await selectedRow(page).focus();
    await page.keyboard.press("j");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", nextAsk.id);
    await expect(listTrigger(head, `Priority of ${nextIssue.key}`)).toBeVisible();
    await expect(inboxPane(page).getByText(nextQuestion, { exact: true })).toBeVisible();
    await expect(picker).toHaveCount(0);

    const refusal = answerTo(page, "PATCH", path);
    release.resolve();
    expect((await refusal).status()).toBe(422);

    // The refusal belongs to the pick that went out, not to the question now in the column.
    await expect(page.getByText(reason)).toBeVisible();
    const failed = pendingWrites(page).getByRole("listitem").filter({ hasText: reason });
    await expect(failed).toContainText(`${issue.key} set to P1`);
    await failed.getByRole("button", { exact: true, name: "Retry" }).click();
    await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(1);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", nextAsk.id);
  } finally {
    release.resolve();
    await alice.close();
  }
});

// The same pick, refused while its question is still in the column: the head shows the refusal,
// and the reader then selects the next row. The control goes with its question, so the refusal
// must stay where the reader can see it after the control closes, as it does for a refusal that
// lands after the selection moved.
// SLOW(>=2s): two questions seeded, a refusal shown in the head, a selection change and a retry read back.
test("a priority pick from the column head that Dispatch refuses before the reader selects the next row still shows its refusal after the selection moves", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const nextIssue = await createIssue({ project: "CORE", title: "Flag default" });
  const nextAsk = await createAsk(
    nextIssue.key,
    { question: "Should the flag default to off?" },
    session
  );
  const issue = await createIssue({ project: "CORE", title: "Flag rollout" });
  await patchIssue(issue.key, { priority: 3 });
  // The newer question comes first, irrespective of the priority the reader picks.
  const ask = await createAsk(issue.key, { question: "Should we roll out the flag?" }, session);
  const reason = "The rollout priority could not be saved.";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const path = `/api/v1/issues/${issue.key}`;
    let refused = false;
    await page.route(`**${path}`, (route) => {
      if (route.request().method() !== "PATCH" || refused) return route.fallback();
      refused = true;
      return route.fulfill({ json: { code: "ISSUE_INPUT", error: reason }, status: 422 });
    });

    await page.goto(`${INBOX}&group=none&sort=newest`);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", ask.id);
    const head = await headControls(page);
    const refusal = answerTo(page, "PATCH", path);
    await pickFromList(listTrigger(head, `Priority of ${issue.key}`), "P1");
    await page.mouse.move(0, 0);
    expect((await refusal).status()).toBe(422);
    await expect(head.getByText(`Could not update the priority of ${issue.key}.`)).toBeVisible();

    // Back on the selected row, as above: the trigger keeps the focus after the pick.
    await selectedRow(page).focus();
    await page.keyboard.press("j");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", nextAsk.id);
    await expect(listTrigger(head, `Priority of ${issue.key}`)).toHaveCount(0);
    expect((await getIssue(issue.key)).priority).toBe(3);

    // The refused pick is still on the page once its control has left the head.
    const failed = pendingWrites(page).getByRole("listitem").filter({ hasText: reason });
    await expect(failed).toContainText(`${issue.key} set to P1`);
    await failed.getByRole("button", { exact: true, name: "Retry" }).click();
    await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(1);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", nextAsk.id);
  } finally {
    await alice.close();
  }
});

// The head's Open page opens the document a question is about, at the section the column is
// opened at: a decision block's document at the heading above the block, or at the block where no
// heading stands above it; an approval request's document at its top; the quoted document at the
// quote's block; the issue for a question in no document; a project document's question opens that
// document at its section.
// The Reply thread of a decision block opens its document at the section once the column shows
// that document, and `o` follows it there.
// SLOW(>=2s): three documents and eight questions seeded, then four pages opened from the column
// and walked back.
test("Open page opens the document of the question, at its section, for each kind of question and for the Reply thread of a decision block", async ({
  browser,
}) => {
  // The eight `href` reads are soft, so on a tree without this change each one that fails there
  // waits out the whole expect timeout (15 s, `e2e/expect-timeout.ts`) and the row still reaches
  // item 8: six of them outlast a row's default limit.
  test.setTimeout(180_000);
  const seed = await seedOpenPage();

  // 1. What decides the row's scope, before the Inbox opens. Question 1 has the shape the server
  // sends for a decision block in an issue's second document, and its Inbox row names no project
  // document; items 1 to 7 each wait on alice, question 6 because it was handed to her. The seed
  // waits until item 8 is her Reply thread.
  const first = (await getAsk(seed.talkDecision)).ask;
  expect(
    {
      anchor: first.anchor,
      artifact_id: first.artifact_id,
      block_artifact: {
        primary: first.block_artifact?.primary,
        slug: first.block_artifact?.slug,
      },
      block_id: first.block_id,
      kind: first.kind,
    },
    "question 1 is a decision block in the issue's second document"
  ).toEqual({
    anchor: null,
    artifact_id: null,
    block_artifact: { primary: false, slug: "talk-md" },
    block_id: OPEN_TALK_DECISION,
    kind: "question",
  });
  const questions = [
    seed.talkDecision,
    seed.specDecision,
    seed.approval,
    seed.quoted,
    seed.plain,
    seed.runbookDecision,
    seed.beforeHeading,
  ];
  const inbox = await getInbox();
  expect(
    inbox.find((row) => row.id === seed.talkDecision),
    "question 1's Inbox row names no project document"
  ).not.toHaveProperty("document");
  expect(
    questions.map((id) => {
      const row = inbox.find((listed) => listed.id === id);
      return { id, waiting_on: row?.waiting_on, waiting_on_person: row?.waiting_on_person };
    }),
    "items 1 to 7 each wait on alice"
  ).toEqual(questions.map((id) => ({ id, waiting_on: "human", waiting_on_person: "alice" })));
  expect((await getAsk(seed.runbookDecision)).ask.asked_of, "question 6 is handed to alice").toBe(
    "alice"
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const pane = inboxPane(page);
    const openPage = () => openPageLink(page);
    const showsTalk = () => expect(pane).toContainText(OPEN_TALK_HEADING);
    const issue = `/issues/${seed.issueKey}`;
    const talk = `${issue}/artifacts/${seed.talkSlug}`;
    const talkSection = `#b-${seed.headings.talk}`;
    const talkDecision = { fragment: talkSection, path: talk, row: seed.talkDecision };
    const specDecision = {
      fragment: `#b-${seed.headings.spec}`,
      path: `${issue}/spec`,
      row: seed.specDecision,
    };
    const approval = { fragment: "", path: talk, row: seed.approval };
    const thread = { fragment: talkSection, path: talk, row: seed.answeredThread };
    const items = [
      { ...talkDecision, shows: showsTalk },
      { ...specDecision, shows: () => expect(pane).toContainText(OPEN_SPEC_HEADING) },
      {
        ...approval,
        shows: () =>
          expect(
            pane.getByRole("region", { name: `Document version ${seed.approvalVersion}` })
          ).toContainText(OPEN_TALK_HEADING),
      },
      {
        fragment: `#b-${seed.quotedBlockId}`,
        path: talk,
        row: seed.quoted,
        shows: () => expect(pane.getByTestId(`ask-${seed.quoted}`)).toBeVisible(),
      },
      {
        fragment: "",
        path: issue,
        row: seed.plain,
        shows: () => expect(pane.getByTestId(`ask-${seed.plain}`)).toBeVisible(),
      },
      {
        fragment: `#b-${seed.headings.runbook}`,
        path: `/projects/${OPEN_PROJECT}/documents/${seed.runbookSlug}`,
        row: seed.runbookDecision,
        shows: () => expect(pane).toContainText(OPEN_RUNBOOK_HEADING),
      },
      // No heading stands above this block, so the page opens at the block itself.
      // `blockFragment` leaves letters, digits and `-` bare, so its id is its own fragment.
      {
        fragment: `#b-${OPEN_BEFORE_HEADING}`,
        path: talk,
        row: seed.beforeHeading,
        shows: showsTalk,
      },
      { ...thread, shows: showsTalk },
    ];

    // 2. Each item as the column draws it: the row selected, the column showing the question's
    // document or card, and Open page at that document's section. The read retries until the
    // editor has drawn the block and the address moves from the block to its heading.
    for (const [index, item] of items.entries()) {
      if (index === 0) {
        await page.goto(inboxAt(item.row));
      } else {
        await navigateInApp(page, inboxAt(item.row));
      }
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", item.row);
      await item.shows();
      // Open page stands in the "⋯" menu of the card's frame head, which replaces the column's
      // own head line, for a question and for a thread alike (the
      // reviewed design's Part 2, 9.4, and 10.3 row 1).
      await expect
        .soft(await openPage(), `item ${index + 1}'s Open page`)
        .toHaveAttribute("href", `${item.path}${item.fragment}`);
    }

    // 3. Four of them opened from the column: the link lands on that address, and the page there
    // is the question's document.
    for (const [item, holds, lacks] of [
      [talkDecision, OPEN_TALK_HEADING, OPEN_SPEC_HEADING],
      [specDecision, OPEN_SPEC_HEADING, OPEN_TALK_HEADING],
      [approval, OPEN_TALK_HEADING, OPEN_SPEC_HEADING],
      [thread, OPEN_TALK_HEADING, OPEN_SPEC_HEADING],
    ] as const) {
      const address = `${item.path}${item.fragment}`;
      await navigateInApp(page, inboxAt(item.row));
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", item.row);
      const link = await openPageControl(page);
      await expect(link).toHaveAttribute("href", address);
      await link.click();
      await expect(page).toHaveURL(address);
      await expect(documentEditor(page)).toContainText(holds);
      await expect(documentEditor(page)).not.toContainText(lacks);
      await page.goBack();
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", item.row);
    }

    // 4. `o` follows a thread row's Open page, so on item 8 it opens the same address.
    await selectRow(page, thread.row);
    await page.mouse.move(0, 0);
    await expect(await openPage()).toHaveAttribute("href", `${thread.path}${thread.fragment}`);
    await page.locator("body").focus();
    await page.keyboard.press("o");
    await expect(page).toHaveURL(`${thread.path}${thread.fragment}`);
  } finally {
    await alice.close();
  }
});

// Below the split width the Inbox lists short rows and reads the row a reader opens in place of
// the list, in the column's own pane: what the column offers beside the list, the view offers at
// a phone's width. This row presses the controls of the old narrow card no other phone row does.
// SLOW(>=2s): six questions seeded, then a decision block answered, an approval stepped through
// and approved, another's changes requested and a question handed on, each read back from the
// server.
test("on a phone the reading view answers a decision block, steps and approves an approval, requests changes on another and hands a question on @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pane = inboxPane(page);
    await page.goto(INBOX);
    await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(6);
    await expect(pane).toHaveCount(0);
    await assertPageFits(page);

    // A decision block opens as its document; Skip to the answer, in the document's own head,
    // brings the block into the view, and two taps answer it.
    await selectRow(page, seed.decisionAskId);
    const block = pane.locator(`[data-dispatch-ask-block="${DECISION_BLOCK}"]`);
    await expect(block).toContainText(DECISION_QUESTION);
    // The way back to the block stands in the document's own head, inside the card (the design's
    // Part 2, 9.6 row 3; step 9's review, fix 5); the view draws no More.
    await pane.getByRole("button", { exact: true, name: "Skip to the answer" }).click();
    await expect(block).toBeInViewport();
    // The card stands around the document the block is in, and answers it (c-fixes row 11).
    const card = pane.locator(`[data-ask-card="${seed.decisionAskId}"]`).first();
    await card.getByRole("radio", { exact: true, name: "Ledger first" }).click();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(async () => (await getInbox()).some((row) => row.id === seed.decisionAskId))
      .toBe(false);

    // The view reads the next row, the request to approve version 4: Next change steps to its
    // first changed block, and Approve approves the version it shows. Next change stands in the
    // document's own head, inside the card (the design's Part 2, 9.6 row 3; step 9's review,
    // fix 5).
    await expect(page.locator(`[data-inbox-reading-row="${seed.approvalAskId}"]`)).toBeVisible();
    await expect(pane.getByRole("region", { name: "Document version 4" })).toBeVisible();
    await expect(pane.locator(".dispatch-change-block")).toHaveCount(CHANGED_BLOCKS);
    await pane
      .locator("[data-approval-marking]")
      .getByRole("button", { exact: true, name: "Next change" })
      .click();
    await expect(pane.locator(".dispatch-change-block").first()).toBeInViewport();
    await assertPageFits(page);
    // Approve stands in the card, under its thread, not in the head (c-fixes row 12).
    await pane
      .locator(`[data-ask-card="${seed.approvalAskId}"]`)
      .getByRole("button", { exact: true, name: "Approve" })
      .click();
    await expect
      .poll(async () => (await getArtifact(seed.approvalArtifactId, { login: "alice" })).approval)
      .toMatchObject({ state: "approved", version: 4 });

    // Request changes on the first request asks for a reason in the card's own box, and sends
    // it with the press that is left (the design's Part 2, 9.2 row 10d).
    await selectRow(page, seed.firstApprovalAskId);
    const first = pane.locator(`[data-ask-card="${seed.firstApprovalAskId}"]`);
    await first.getByRole("button", { exact: true, name: "Request changes" }).click();
    await first.getByLabel("Reason (required)").fill("Name the rollback path.");
    await first.getByRole("button", { exact: true, name: "Send request for changes" }).click();
    await expect
      .poll(
        async () =>
          (await getArtifact(seed.firstApprovalArtifactId, { login: "alice" })).approval?.state
      )
      .toBe("changes_requested");

    // A question's card in the view hands it on, as the card in its row did: Hand this question
    // to… in its split button's menu, and the person in the picker it opens.
    await selectRow(page, seed.plainAskId);
    await handTo(pane.getByTestId(`ask-${seed.plainAskId}`), "bob");
    await expect
      .poll(async () => (await getAsk(seed.plainAskId, { login: "alice" })).ask.waiting_on_person)
      .toBe("bob");
    await assertPageFits(page);
  } finally {
    await alice.close();
  }
});
// @firefox: the engine makes a box that scrolls a Tab stop of its own,
// holding controls or not.
// SLOW(>=2s): seeding fourteen asks so the Inbox list overflows beside the reading column and
// walking every Tab stop on the page.
test("the Inbox list beside the reading column is a Tab stop with a name @firefox", async ({
  browser,
  browserName,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Scrolling inbox list" });
  await Promise.all(
    Array.from({ length: 14 }, (_unused, index) =>
      createAsk(issue.key, { question: `Inbox scroll question ${index + 1}?` }, session)
    )
  );
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    await page.setViewportSize({ height: 720, width: 1440 });
    await page.goto(INBOX);
    await expectTwoColumns(page);
    const list = inboxList(page);
    await expect(list, "the Inbox list is not drawn").toBeVisible();
    await expect(list.locator("[data-inbox-row]")).toHaveCount(14);
    await expect(
      list.getByRole("checkbox").first(),
      "the Inbox list holds no row checkbox"
    ).toBeVisible();
    await expectRunsPast(list, "the Inbox list beside the reading column", { axis: "y" });

    const stops = await walkTabStops(page, { bound: 400 });
    // Chromium makes no Tab stop of a box that holds a focusable control, so claim the stop
    // itself only in Firefox; every engine asserts the role, name and no unnamed scroll stop.
    if (browserName === "firefox") {
      await expectBoxIsNamedStop(stops, list, "the Inbox list");
    }
    expectNoUnnamedScrollStop({ "Inbox columns at 1440": stops });
    await expect(list).toHaveRole("region");
    await expect(list).toHaveAccessibleName("Inbox list");
  } finally {
    await alice.close();
  }
});

// The view's strip slides away from a scroll the reader asked for, Skip to the answer's among
// them, so it does not cover what that scroll brought into view.
// SLOW(>=2s): six questions seeded, then the decision block's document drawn and placed.
test("on a phone Skip to the answer slides the strip away @phone @phone-only", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pane = inboxPane(page);
    await page.goto(INBOX);
    await selectRow(page, seed.decisionAskId);
    const block = pane.locator(`[data-dispatch-ask-block="${DECISION_BLOCK}"]`);
    await expect(block).toContainText(DECISION_QUESTION);
    const strip = readingView(page).locator("[data-inbox-reading-bar]");
    await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
    const scroller = paneScroller(page);
    const start = await scroller.evaluate((element) => element.scrollTop);
    // Skip to the answer stands in the document's own head, inside the card, not in the card's
    // frame head.
    await pane.getByRole("button", { name: "Skip to the answer" }).click();
    await expect
      .poll(() => scroller.evaluate((element) => element.scrollTop))
      .toBeGreaterThan(start);
    await expect(strip).toHaveAttribute("data-inbox-strip-hidden", "");
  } finally {
    await alice.close();
  }
});

// A spec and Verification request whose named versions move independently.
const PAIR_PROJECT = "PAIR";
const PAIR_SPEC = "# Paired spec\n\nThe spec text.\n";
const PAIR_VERIFICATION = "# Verification\n\nOne check.\n";

interface PairedRequest {
  readonly askId: string;
  readonly spec: string;
  readonly verification: string;
}

async function newVersion(artifactId: string, find: string, replacement: string): Promise<void> {
  await editArtifact(
    artifactId,
    { ops: [{ find, op: "replace", with: replacement }], summary: `${find} changed` },
    session
  );
}

/** The request names v2 of the changed document and v1 of the other document. */
async function seedPairedRequest(changed: "spec" | "verification"): Promise<PairedRequest> {
  await createProject({ key: PAIR_PROJECT, name: "Paired approval" });
  const issue = await createIssue({
    project: PAIR_PROJECT,
    spec: PAIR_SPEC,
    title: "Two documents under one request",
  });
  const spec = issue.primary_artifact_id;
  const verification = (
    await createIssueArtifact(issue.key, { content: PAIR_VERIFICATION, name: "verification.md" })
  ).artifact.id;
  if (changed === "verification") {
    await reviewArtifact(spec, { state: "approved" }, { login: "alice" });
  }
  const opened = withOpenedAsk(
    await requestApproval(spec, { include_verification: true }, session)
  );
  if (changed === "verification") {
    await newVersion(verification, "One check.", "One check, and a second.");
  } else {
    await newVersion(spec, "The spec text.", "The spec text, changed.");
  }
  const moved = changed === "spec" ? spec : verification;
  await expect
    .poll(async () =>
      (await getAsk(opened.ask.id, { login: "alice" })).ask.approval?.documents?.map(
        (document) => `${document.artifact_id === moved ? "moved" : "kept"} v${document.version}`
      )
    )
    .toEqual(changed === "spec" ? ["moved v2", "kept v1"] : ["kept v1", "moved v2"]);
  return { askId: opened.ask.id, spec, verification };
}

// Below 1280 px a key's pick of an option opens the row's reading view and presses the option
// once the view has drawn it. The question's card draws its options before its document (the
// design's Part 2, 9.6 row 3), so the pick lands on the card's option as the view opens, while the
// decision block's document is still being read and the view draws a skeleton in the block's
// place. A pick checks the option and sends nothing: only Answer sends it. A focus on the page's
// body as the block draws says only that a control went, not who took it. Here the document's
// read is held while the reader moves to Un-snooze in the view's head, and the reader's other
// session ends the snooze in Dispatch: the page reads the Inbox again through its live feed and
// Un-snooze goes, so the focus falls to the body, where the block drawing leaves it, with the
// option still checked, no answer sent and nothing scrolled. A pick that waited for the document
// would leave the option unchecked as the view opened. The body is read again two frames later,
// so a late press of a control fails the row too.
// SLOW(>=2s): six questions seeded, then a decision block's document held open across a snooze
// ended in another session, which the page reads through its live feed.
test("an option key's pick checks the card's option as the reading view opens, and its decision block drawing after a live update took away the control the reader moved to presses nothing and leaves the focus on the body", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const documentId = (await getIssue(seed.decisionIssueKey)).primary_artifact_id;
  // The question waits in the reader's Later, so the head of its view offers Un-snooze.
  await snoozeAsk(seed.decisionAskId, new Date(Date.now() + 3 * 60 * 60 * 1000).toISOString());
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 800, width: PHONE_LAYOUT_WIDTH });
    await page.goto(INBOX);
    await expect(inboxList(page)).toBeVisible();
    await page.getByRole("button", { name: /^Later \(1\)/ }).click();
    const row = inboxRow(page, seed.decisionAskId);
    await expect(row).toBeVisible();
    // The block's document is held, as a slow server would hold it, and its text is waited for,
    // so the view reads nothing more in while the reader moves.
    const documentRead = await holdFirstRequest(
      page,
      new RegExp(`/api/v1/artifacts/${documentId}(\\?|$)`),
      { method: "GET" }
    );
    const textRead = page.waitForResponse((response) =>
      new RegExp(`/api/v1/artifacts/${documentId}/text(\\?|$)`).test(response.url())
    );
    // Every answer the page sends from the pick on: a pick sends none, and nothing after it does.
    const sent = watchWrites(page, "POST", `/api/v1/asks/${seed.decisionAskId}/answer`);
    await row.focus();
    await page.keyboard.press("1");
    const view = readingView(page);
    await expect(view).toHaveAttribute("data-inbox-reading-row", seed.decisionAskId);
    // The card draws the option before the document is read, so the pick has checked it before
    // the reader moves.
    const option = view.getByRole("radio", { exact: true, name: "Ledger first" });
    await expect(
      option,
      "the pick did not check the card's option as the view opened"
    ).toBeChecked();
    expect(sent, "the pick sent an answer").toHaveLength(0);
    const held = await documentRead.held;
    await textRead;
    const block = inboxPane(page).locator(`[data-dispatch-ask-block="${DECISION_BLOCK}"]`);
    await expect(block, "the block drew before its document was read").toHaveCount(0);

    // While the document is out the reader moves to Un-snooze, and their other session ends the
    // snooze in Dispatch.
    const unsnooze = view.getByRole("button", { name: /^Un-snooze / });
    await unsnooze.focus();
    await expect(unsnooze).toBeFocused();
    await unsnoozeAsk(seed.decisionAskId);
    await expect(unsnooze).toHaveCount(0);
    await expect
      .poll(() => onBody(page), "Un-snooze went and the focus did not fall to the page's body")
      .toBe(true);
    expect(sent, "an answer was sent while the document was out").toHaveLength(0);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await held.continue();
    await expect(block).toContainText(DECISION_QUESTION);
    await expectStillOnBody(page, offsets, before, "the block drew");
    await expect(option, "the card's option is not checked once the block drew").toBeChecked();
    expect(sent, "an answer was sent once the block drew").toHaveLength(0);
  } finally {
    await alice.close();
  }
});

/** Reads drawn text, excluding text hidden whole. Only the strip may ellipsize a label. */
function readDrawnText(
  element: Element,
  { allowEllipsis, width }: { allowEllipsis: boolean; width: number }
): { text: string; cutText: string | null; right: number } {
  const edge = element.getBoundingClientRect().right;
  const drawn: string[] = [];
  let canvas: CanvasRenderingContext2D | null = null;
  const range = document.createRange();
  const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    const text = node.textContent?.trim() ?? "";
    const holder = node.parentElement;
    if (text === "" || holder === null || holder.closest(".sr-only") !== null) continue;
    const holderStyle = getComputedStyle(holder);
    if (holderStyle.visibility !== "visible") continue;
    const holderBounds = holder.getBoundingClientRect();

    let left = 0;
    let right = width;
    let top = Number.NEGATIVE_INFINITY;
    let bottom = Number.POSITIVE_INFINITY;
    for (let box = holder.parentElement; box !== null; box = box.parentElement) {
      const { overflowX, overflowY } = getComputedStyle(box);
      if (overflowX !== "visible" || overflowY !== "visible") {
        const bounds = box.getBoundingClientRect();
        if (overflowX !== "visible") {
          left = Math.max(left, bounds.left);
          right = Math.min(right, bounds.right);
        }
        if (overflowY !== "visible") {
          top = Math.max(top, bounds.top);
          bottom = Math.min(bottom, bounds.bottom);
        }
      }
    }

    // A line outside the clipping box draws nothing even if its holder has room horizontally.
    range.selectNodeContents(node);
    const clipsX = holderStyle.overflowX !== "visible";
    const clipsY = holderStyle.overflowY !== "visible";
    const rects = [...range.getClientRects()].map((rect) => ({
      left: clipsX ? Math.max(rect.left, holderBounds.left) : rect.left,
      right: clipsX ? Math.min(rect.right, holderBounds.right) : rect.right,
      top: clipsY ? Math.max(rect.top, holderBounds.top) : rect.top,
      bottom: clipsY ? Math.min(rect.bottom, holderBounds.bottom) : rect.bottom,
    }));
    const visible = rects.filter(
      (rect) =>
        Math.min(rect.right, right) - Math.max(rect.left, left) > 0.5 &&
        Math.min(rect.bottom, bottom) - Math.max(rect.top, top) > 0.5
    );
    if (visible.length === 0) continue;

    const cut = { text: drawn.join(" "), cutText: text, right: edge };
    if (
      visible.length !== rects.length ||
      visible.some(
        (rect) =>
          rect.left < left - 0.5 ||
          rect.right > right + 0.5 ||
          rect.top < top - 0.5 ||
          rect.bottom > bottom + 0.5
      ) ||
      (clipsY && holder.scrollHeight > holder.clientHeight + 0.5)
    ) {
      return cut;
    }
    if (clipsX && holder.scrollWidth > holder.clientWidth + 0.5) {
      if (!allowEllipsis || holderStyle.textOverflow !== "ellipsis") return cut;
      canvas ??= document.createElement("canvas").getContext("2d");
      if (canvas === null) throw new Error("could not measure the strip's text");
      canvas.font = holderStyle.font;
      const [firstLetter] = text;
      if (holder.clientWidth < canvas.measureText(`${firstLetter}…`).width) return cut;
    } else {
      drawn.push(text);
    }
  }
  return { text: drawn.join(" "), cutText: null, right: edge };
}

/** The card of the request's row: the column's at 1440 px, the reading view's on a phone. The
 *  request's state, the documents it covers and the controls that answer it stand in the card
 *  now, not in the head over it (c-fixes rows 12 and 13). */
async function pairedCard(page: Page, askId: string): Promise<Locator> {
  if (hasReadingPane(page)) {
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(inboxAt(askId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", askId);
    return paneCardOf(page, askId);
  }
  await page.goto(INBOX);
  return paneApprovalCard(page, askId);
}

/** The documents the card lists for the request, each as its line reads. */
function requestDocuments(card: Locator): Locator {
  return card.getByRole("list", { name: "Documents of this request" }).getByRole("listitem");
}

/** The request's own state in the card, beside the documents it covers
 *  (`inbox/ApprovalRequestReview.tsx`'s `ApprovalState`): while a document of the request waits
 *  on the reader, which one, or how many (`RequestAwaits`). Each line of the list under it says
 *  its own document's state. */
function requestState(card: Locator): Locator {
  return card.locator("[data-approval-state] [data-request-state]");
}

/** The chip of the request's first document, its spec, on the issue's approval line over the
 *  request's state (`inbox/ReadingPane.tsx`'s `ApprovalLines`): it says that document's own
 *  approval, and opens its Reviews. */
function specChip(card: Locator): Locator {
  return card.locator('[data-inbox-approval-lines] button[aria-haspopup="dialog"]');
}

/** Checks what the card says of a request a document of which waits on the reader: its state
 *  names what waits (`awaits`) and reads nothing as approved, and the spec's chip says the
 *  spec's own approval (`spec`). */
async function expectRequestAwaits(card: Locator, awaits: string, spec: string): Promise<void> {
  const state = requestState(card);
  await expect(
    state.locator("[data-request-awaits]"),
    "the card does not name what awaits the reader"
  ).toHaveText(awaits);
  await expect(state, "the card reads the request as approved").not.toContainText("Approved");
  await expect(specChip(card), "the spec's chip does not say its own approval").toHaveText(spec);
}

// SLOW(>=2s): a request of two documents seeded through five writes, then read and approved.
test("an approval whose Verification changed since its request is approved from the Inbox @phone", async ({
  browser,
}) => {
  const seed = await seedPairedRequest("verification");
  // The state the fault needs, read from the server before the page: the request open, its spec
  // approved, and its Verification document alone waiting, at its new version.
  const before = (await getAsk(seed.askId, { login: "alice" })).ask;
  expect(before.state).toBe("open");
  expect((await getArtifact(seed.spec, { login: "alice" })).approval).toMatchObject({
    state: "approved",
    version: 1,
  });
  expect((await getArtifact(seed.verification, { login: "alice" })).approval).toMatchObject({
    latest_version: 2,
    state: "awaiting",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const sent = watchWrites(page, "POST", `/api/v1/asks/${seed.askId}/answer`);
    const card = await pairedCard(page, seed.askId);
    // Approve first: the head that read the spec alone drew none for this request.
    const approve = card.getByRole("button", { exact: true, name: "Approve" });
    await expect(approve).toBeVisible();
    // Each line names its document, version and own state (design Part 2, 9.6 row 2).
    // The request's state names the waiting Verification document, not the spec's "Approved v1".
    await expect(requestDocuments(card)).toHaveText([
      "spec.md v1 · Approved",
      "verification.md v2 · Awaiting approval",
    ]);
    await expectRequestAwaits(card, "Verification v2 awaits you", "Approved v1");
    if (!hasReadingPane(page)) {
      await expect(
        requestState(card).locator("[data-request-awaits]"),
        "the waiting state has the wrong title"
      ).toHaveAttribute("title", "Verification v2 awaits you");
      const width = page.viewportSize()?.width;
      if (width === undefined) throw new Error("the phone row has no preset viewport width");
      const stateRight = await card
        .locator("[data-approval-state]")
        .first()
        .evaluate((box) => box.getBoundingClientRect().right);
      expect(stateRight, "the card's approval state ends past the screen").toBeLessThanOrEqual(
        width + 0.5
      );
      // A phone's strip carries no approval mark: the card says the request's state (the card
      // the owner accepted at `d49eae81` draws the approval's column with no head,
      // `ReadingPane.tsx`'s `head={null}`).
      const strip = readingView(page).locator("[data-inbox-reading-bar]");
      await expect(
        strip.locator("[data-request-awaits]"),
        "the strip shows a waiting document"
      ).toHaveCount(0);
      await expect(
        strip.locator('button[aria-haspopup="dialog"]'),
        "the strip holds an approval chip"
      ).toHaveCount(0);
      await expect(strip, "the strip reads the request as approved").not.toContainText("Approved");
      await specChip(card).click();
      const reviews = page.getByRole("dialog", { name: "Reviews" });
      await expect(reviews, "the spec's chip does not open the Reviews dialog").toBeVisible();
      await reviews.getByRole("button", { exact: true, name: "Close" }).click();
      await expect(reviews, "the Reviews dialog stays open after Close").toHaveCount(0);
      // The strip's one rule, at every width and with every key: no part of a letter is drawn
      // cut, and a label the strip shortens ends in an ellipsis (Verification v17).
      const label = await strip.evaluate(readDrawnText, { allowEllipsis: true, width });
      expect(label.cutText, `the strip draws a cut letter: ${label.cutText}`).toBeNull();
    }
    await approve.click();
    await expect
      .poll(async () => (await getAsk(seed.askId, { login: "alice" })).ask.state)
      .toBe("answered");
    // One answer, at the revision the head drew, and a review of each document at the version
    // the head showed.
    expect(sent.map(({ input }) => input)).toEqual([
      { expected_edited_at: before.edited_at, selected: ["Approve"] },
    ]);
    expect((await getArtifact(seed.spec, { login: "alice" })).approval).toMatchObject({
      ask_id: seed.askId,
      state: "approved",
      version: 1,
    });
    expect((await getArtifact(seed.verification, { login: "alice" })).approval).toMatchObject({
      ask_id: seed.askId,
      state: "approved",
      version: 2,
    });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a request of two documents seeded through four writes, then read and approved.
test("an approval whose spec changed since its request is approved from the Inbox @phone", async ({
  browser,
}) => {
  const seed = await seedPairedRequest("spec");
  const before = (await getAsk(seed.askId, { login: "alice" })).ask;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const sent = watchWrites(page, "POST", `/api/v1/asks/${seed.askId}/answer`);
    const card = await pairedCard(page, seed.askId);
    // Both documents await, and each line says so.
    await expect(requestDocuments(card)).toHaveText([
      "spec.md v2 · Awaiting approval",
      "verification.md v1 · Awaiting approval",
    ]);
    await expectRequestAwaits(card, "2 await you", "Awaiting approval");
    await card.getByRole("button", { exact: true, name: "Approve" }).click();
    await expect
      .poll(async () => (await getAsk(seed.askId, { login: "alice" })).ask.state)
      .toBe("answered");
    expect(sent.map(({ input }) => input)).toEqual([
      { expected_edited_at: before.edited_at, selected: ["Approve"] },
    ]);
    expect((await getArtifact(seed.spec, { login: "alice" })).approval).toMatchObject({
      ask_id: seed.askId,
      state: "approved",
      version: 2,
    });
    expect((await getArtifact(seed.verification, { login: "alice" })).approval).toMatchObject({
      ask_id: seed.askId,
      state: "approved",
      version: 1,
    });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a request of two documents seeded through five writes, and an answer refused.
test("a refused approval in the Inbox writes nothing more @phone", async ({ browser }) => {
  const seed = await seedPairedRequest("verification");
  const refusal = "Only the issue's assignee may approve this request.";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const sent = watchWrites(page, "POST", `/api/v1/asks/${seed.askId}/answer`);
    await page.route(`**/api/v1/asks/${seed.askId}/answer`, (route) =>
      route.fulfill({ json: { code: "FORBIDDEN", error: refusal }, status: 403 })
    );
    const card = await pairedCard(page, seed.askId);
    await card.getByRole("button", { exact: true, name: "Approve" }).click();
    await expect(page.getByRole("alert").filter({ hasText: refusal })).toBeVisible();
    // The refusal stays the one write: nothing tries the answer again on its own.
    await page.waitForTimeout(1000);
    expect(sent).toHaveLength(1);
    expect((await getAsk(seed.askId, { login: "alice" })).ask.state).toBe("open");
    expect((await getArtifact(seed.verification, { login: "alice" })).approval).toMatchObject({
      state: "awaiting",
    });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a request seeded through five writes, a sixth while the page holds its refresh,
// and the refresh released.
test("an approval whose document changed after the Inbox drew it stores no review @phone", async ({
  browser,
}) => {
  const seed = await seedPairedRequest("verification");
  const alice = await asUser(browser, "alice");
  const release = Promise.withResolvers<void>();
  try {
    const page = await alice.newPage();
    const sent = watchWrites(page, "POST", `/api/v1/asks/${seed.askId}/answer`);
    const card = await pairedCard(page, seed.askId);
    await expect(requestDocuments(card)).toHaveText([
      "spec.md v1 · Approved",
      "verification.md v2 · Awaiting approval",
    ]);
    await expectRequestAwaits(card, "Verification v2 awaits you", "Approved v1");
    // From here every read of the Inbox waits, so the head keeps the revision it drew while the
    // Verification document takes version 3 and the request moves to it.
    let held = 0;
    await page.route("**/api/v1/inbox", async (route) => {
      held += 1;
      await release.promise;
      await route.continue();
    });
    await newVersion(seed.verification, "a second.", "a second and a third.");
    await expect
      .poll(async () =>
        (await getAsk(seed.askId, { login: "alice" })).ask.approval?.documents?.map(
          (document) => document.version
        )
      )
      .toEqual([1, 3]);
    const answered = page.waitForResponse(
      (response) => new URL(response.url()).pathname === `/api/v1/asks/${seed.askId}/answer`
    );
    await card.getByRole("button", { exact: true, name: "Approve" }).click();
    const response = await answered;
    expect(response.status()).toBe(409);
    const refused: unknown = await response.json();
    expect(refused).toMatchObject({ code: "ASK_EDITED" });
    await expect(
      page.getByRole("alert").filter({ hasText: "a document of this request changed" })
    ).toBeVisible();
    expect(held).toBeGreaterThan(0);
    expect((await getAsk(seed.askId, { login: "alice" })).ask.state).toBe("open");
    expect((await getArtifact(seed.spec, { login: "alice" })).approval?.ask_id).not.toBe(
      seed.askId
    );
    expect((await getArtifact(seed.verification, { login: "alice" })).approval?.state).toBe(
      "awaiting"
    );
    // The Inbox read again holds the request at version 3, which the card offers anew.
    release.resolve();
    await expect(requestDocuments(card)).toHaveText([
      "spec.md v1 · Approved",
      "verification.md v3 · Awaiting approval",
    ]);
    await expectRequestAwaits(card, "Verification v3 awaits you", "Approved v1");
    await expect(card.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    expect(sent).toHaveLength(1);
  } finally {
    release.resolve();
    await alice.close();
  }
});
