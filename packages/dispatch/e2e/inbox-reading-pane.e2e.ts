/** @stack real the answer is a write; approval is the server's computation; the withdrawal is the
 *  server's */
import { MAX_BACKOFF_MS } from "../web/src/features/writes/keyed-write";
import { openAgents } from "./agents";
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
  withOpenedAsk,
} from "./api";
import { readsDocument } from "./document-reads";
import { documentEditor, holdFirstRequest } from "./editor";
import { listTrigger, pickFromList } from "./filters";
import { frameAndTask } from "./focus";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { handTo } from "./hand-on";
import {
  askControls,
  backToList,
  headControls,
  inboxList,
  inboxPane,
  inboxRow,
  openCardMore,
  paneScroller,
  readingView,
  readingViewOf,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import { restingColumn } from "./inbox-pane-scroll";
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
  OPEN_ANSWERED,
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
  WORDS_AFTER,
} from "./inbox-reading-pane";
import { pressOnceTheShellListens } from "./keyboard";
import { onBody } from "./keyboard-issue";
import { answerTo, pendingWrites, watchWrites } from "./keyed-writes";
import {
  expectReadWhileHeld,
  holdIssuePatches,
  inboxAnswerAsks,
  inboxRead,
  logReads,
  savesEnded,
  watchShown,
} from "./pick-writes";
import { sql } from "./psql";
import { isPhone, PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { spendPageClock } from "./round-trips";
import {
  expectBoxIsNamedStop,
  expectNoUnnamedScrollStop,
  expectRunsPast,
  walkTabStops,
} from "./scroll-box-stops";
import { sqlLiteral } from "./seed";
import { navigateInApp } from "./sends";
import { type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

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
      await expect
        .poll(async () => {
          const offsets = await paneOffsets(page, DECISION_BLOCK);
          return offsets.head - offsets.columnTop;
        })
        .toBeLessThanOrEqual(48);
      expect((await restingColumn(page)).top, "the column opens at its top").toBe(0);
      const placed = await paneOffsets(page, DECISION_BLOCK);
      expect(placed.head - placed.columnTop).toBeGreaterThanOrEqual(0);
      expect(placed.head - placed.columnTop).toBeLessThanOrEqual(48);
      expect(placed.heading, "the document's heading stands below the card's head").toBeGreaterThan(
        placed.headBottom
      );
      expect(placed.block).toBeGreaterThan(placed.heading);
      expect(placed.block).toBeGreaterThan(placed.columnBottom);
    }

    await (await openCardMore(await headControls(page)))
      .getByRole("menuitem", { name: "Show in the document" })
      .click();
    await expect
      .poll(async () => {
        const offsets = await paneOffsets(page, DECISION_BLOCK);
        return offsets.block >= offsets.columnTop - 1 && offsets.block < offsets.columnBottom;
      })
      .toBe(true);

    const card = pane.getByTestId(`ask-${seed.decisionAskId}`);
    const firstOption = card.getByRole("radio").first();
    await expect(firstOption).not.toBeInViewport();
    await (await openCardMore(await headControls(page)))
      .getByRole("menuitem", { name: "Skip to the answer" })
      .click();
    await expect(firstOption).toBeFocused();
    await expect(firstOption).toBeInViewport({ ratio: 1 });
    const answerBox = card.locator("[data-held-foot] [data-ask-answer]");
    await expect(answerBox).toHaveValue("");
    await card.getByRole("radio", { exact: true, name: "Ledger first" }).click();
    await expect(answerBox).toHaveValue("");
    await card.getByRole("button", { exact: true, name: "Answer" }).click();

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

    const approve = pane
      .locator("[data-held-foot]")
      .getByRole("button", { exact: true, name: "Approve" });
    await expect(approve).toBeVisible();
    await expect(pane.getByRole("region", { name: "Document version 4" })).toBeVisible();

    const changed = pane.locator(".dispatch-change-block");
    await expect(changed).toHaveCount(CHANGED_BLOCKS);

    const words = pane.locator(".dispatch-change-block", { hasText: "The retry budget is" });
    await expect(words).toHaveCount(1);
    await expect(words.locator(".dispatch-change-added")).toHaveText([ADDED_WORD]);
    await expect(words.locator(".dispatch-change-removed-words")).toHaveText([REMOVED_WORD]);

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

    const unchanged = pane.locator("p", { hasText: SCOPE_ANCHOR });
    await expect(unchanged).toHaveCount(1);
    await expect(unchanged).not.toHaveClass(/dispatch-change-block/);
    await expect(
      unchanged.locator(".dispatch-change-added, .dispatch-change-removed-words")
    ).toHaveCount(0);

    await expect(approve).not.toHaveAttribute("aria-disabled", "true");
    await selectedRow(page).focus();
    await page.keyboard.press("a");
    await expect
      .poll(async () => (await getArtifact(seed.approvalArtifactId, { login: "alice" })).approval)
      .toMatchObject({ state: "approved", version: 4 });
    await expect(inboxList(page).locator(`[data-inbox-row="${seed.approvalAskId}"]`)).toHaveCount(
      0
    );

    await navigateInApp(page, inboxAt(seed.firstApprovalAskId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.firstApprovalAskId);
    await expect(pane.getByRole("region", { name: "Document version 1" })).toBeVisible();
    for (const mark of CHANGE_CLASSES) {
      await expect(pane.locator(`.${mark}`)).toHaveCount(0);
    }

    const requestChanges = pane.getByRole("button", { exact: true, name: "Request changes" });
    await expect(requestChanges).not.toHaveAttribute("aria-disabled", "true");
    const reviews = watchWrites(page, "POST", `/api/v1/asks/${seed.firstApprovalAskId}/answer`);
    const before = (await getArtifact(seed.firstApprovalArtifactId, { login: "alice" })).approval;
    const reason = pane.getByRole("textbox", { exact: true, name: "Reason (required)" });
    await selectedRow(page).focus();
    await page.keyboard.press("Shift+R");
    await expect(reason).toBeFocused();
    await reason.fill("This unsent reason must not be recorded.");
    await pane.getByRole("button", { exact: true, name: "Cancel" }).click();
    await expect(reason).toHaveCount(0);
    expect(reviews).toHaveLength(0);
    expect((await getArtifact(seed.firstApprovalArtifactId, { login: "alice" })).approval).toEqual(
      before
    );

    await selectedRow(page).focus();
    await page.keyboard.press("Shift+R");
    await expect(reason).toBeFocused();
    await reason.fill("Name the rollback path.");
    await page.keyboard.press("Control+Enter");
    await expect
      .poll(
        async () => (await getArtifact(seed.firstApprovalArtifactId, { login: "alice" })).approval
      )
      .toMatchObject({ state: "changes_requested", version: 1 });
    expect(reviews).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

const SECOND_PRESS_OVER_MS = 1_100;

function approvalRead(artifactId: string, version: number): (url: URL) => boolean {
  return ({ pathname, searchParams }) =>
    pathname === `/api/v2/artifacts/${artifactId}` &&
    searchParams.get("version") === String(version);
}

for (const key of ["a", "Shift+R"] as const) {
  // SLOW(>=2s): hold the version's text while a key is pressed and held down over the request.
  test(`compact approval ignores ${key} until the version it names is drawn`, async ({
    browser,
  }) => {
    const seed = await seedInbox();
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 800, width: 1023 });
      await page.goto(INBOX);
      const artifact = seed.approvalArtifactId;
      const approval = async () => (await getArtifact(artifact, { login: "alice" })).approval;
      const before = await approval();
      const writes = watchWrites(page, "POST", `/api/v1/asks/${seed.approvalAskId}/answer`);
      const versionRead = await holdFirstRequest(page, approvalRead(artifact, 4), {
        method: "GET",
      });
      await selectRow(page, seed.approvalAskId);
      const view = readingView(page);
      const reason = view.getByRole("textbox", { exact: true, name: "Reason (required)" });
      const approve = view.getByRole("button", { exact: true, name: "Approve" });
      const untouched = async () => {
        await frameAndTask(page);
        await expect(reason).toHaveCount(0);
        expect(writes).toHaveLength(0);
        expect(await approval()).toEqual(before);
      };
      const held = await versionRead.held;
      const letter = key === "a" ? "a" : "R";
      try {
        await expect(approve).toBeVisible();
        await expect(view.getByRole("region", { name: "Document version 4" })).toHaveCount(0);
        await paneScroller(page).focus();
        if (key === "Shift+R") await page.keyboard.down("Shift");
        await page.keyboard.down(letter);
        await untouched();
      } finally {
        await held.continue();
      }
      await expect(view.getByRole("region", { name: "Document version 4" })).toContainText(
        "The retry budget is"
      );
      await expect(approve).not.toHaveAttribute("aria-disabled", "true");
      await page.keyboard.down(letter);
      await untouched();
      await page.keyboard.up(letter);
      if (key === "Shift+R") await page.keyboard.up("Shift");

      await page.waitForTimeout(SECOND_PRESS_OVER_MS);
      await page.keyboard.press(key);
      if (key === "Shift+R") {
        await expect(reason).toBeFocused();
        expect(writes).toHaveLength(0);
        await reason.fill("Keep the rollback step.");
        await page.keyboard.press("Control+Enter");
      }
      await expect
        .poll(approval)
        .toMatchObject({ state: key === "a" ? "approved" : "changes_requested", version: 4 });
      expect(writes).toHaveLength(1);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): open one request from the compact list by each key, over the version's own read.
test("from the compact list a opens an approval without approving it, and Shift+R opens it at its reason box", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 800, width: 1023 });
    await page.goto(INBOX);
    const row = inboxRow(page, seed.approvalAskId);
    const view = readingView(page);
    const reason = view.getByRole("textbox", { exact: true, name: "Reason (required)" });
    const approve = view.getByRole("button", { exact: true, name: "Approve" });
    const writes = watchWrites(page, "POST", `/api/v1/asks/${seed.approvalAskId}/answer`);

    await row.focus();
    await page.keyboard.press("Shift+R");
    await expect(view).toHaveAttribute("data-inbox-reading-row", seed.approvalAskId);
    await expect(reason).toBeFocused();
    expect(writes).toHaveLength(0);
    await view.getByRole("button", { exact: true, name: "Cancel" }).click();
    await expect(reason).toHaveCount(0);

    await backToList(page);
    await row.focus();
    await page.keyboard.press("a");
    await expect(view).toHaveAttribute("data-inbox-reading-row", seed.approvalAskId);
    await expect(approve).not.toHaveAttribute("aria-disabled", "true");
    await expect(paneScroller(page)).toBeFocused();
    await expect(view.getByRole("region", { name: "Document version 4" })).toContainText(
      "The retry budget is"
    );
    await frameAndTask(page);
    expect(writes).toHaveLength(0);
    expect((await getAsk(seed.approvalAskId, { login: "alice" })).ask.state).toBe("open");

    await page.waitForTimeout(SECOND_PRESS_OVER_MS);
    await page.keyboard.press("a");
    await expect
      .poll(async () => (await getArtifact(seed.approvalArtifactId, { login: "alice" })).approval)
      .toMatchObject({ state: "approved", version: 4 });
    expect(writes).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): allow the request to advance while retaining the original rendered document.
test("compact approval waits when the visible request names a newer document", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 800, width: 1023 });
    await page.goto(INBOX);
    await selectRow(page, seed.approvalAskId);
    const view = readingView(page);
    const approve = view.getByRole("button", { exact: true, name: "Approve" });
    await expect(view.getByRole("region", { name: "Document version 4" })).toContainText(
      "The retry budget is"
    );
    await expect(approve).not.toHaveAttribute("aria-disabled", "true");
    const artifact = seed.approvalArtifactId;
    const versionRead = await holdFirstRequest(page, approvalRead(artifact, 5), { method: "GET" });
    const writes = watchWrites(page, "POST", `/api/v1/asks/${seed.approvalAskId}/answer`);
    await newVersion(artifact, WORDS_AFTER, "Keep eight attempts per lease.");
    const held = await versionRead.held;
    try {
      await expect
        .poll(async () => (await getAsk(seed.approvalAskId, { login: "alice" })).ask.approval)
        .toMatchObject({ version: 5 });
      await paneScroller(page).focus();
      await page.waitForTimeout(SECOND_PRESS_OVER_MS);
      await page.keyboard.press("a");
      await frameAndTask(page);
      expect(writes).toHaveLength(0);
      expect((await getAsk(seed.approvalAskId, { login: "alice" })).ask).toMatchObject({
        approval: { version: 5 },
        state: "open",
      });
    } finally {
      await held.continue();
    }
    const newer = view.getByRole("region", { name: "Document version 5" });
    await expect(newer).toContainText("eight");
    await expect(newer).not.toHaveAttribute("aria-busy", "true");
    await expect(paneScroller(page)).toBeFocused();
    await page.waitForTimeout(SECOND_PRESS_OVER_MS);
    await page.keyboard.press("a");
    await expect
      .poll(async () => (await getArtifact(artifact, { login: "alice" })).approval)
      .toMatchObject({ state: "approved", version: 5 });
    expect(writes).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): create a document approval and approve its version from the drawer row.
test("a on an approval drawer row approves it without opening Hand on", async ({ browser }) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ width: 1440, height: 900 });
    await openAgents(page);
    await pressOnceTheShellListens(page, "i");
    const drawer = page.getByRole("dialog", { name: "Inbox" });
    const row = drawer.locator(`[data-inbox-row="${seed.approvalAskId}"]`);
    await row.focus();
    await page.keyboard.press("a");
    await expect
      .poll(async () => (await getArtifact(seed.approvalArtifactId, { login: "alice" })).approval)
      .toMatchObject({ state: "approved", version: 4 });
    await expect(drawer.getByRole("dialog", { name: /Hand/ })).toHaveCount(0);
    await expect(row).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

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
  const frame = inboxPane(page).locator(`article[data-ask-card="${askId}"]`);
  const row = inboxList(page).locator(`[data-inbox-row="${askId}"]`);
  return { card, frame, page, row };
}

function omitsAsk(body: unknown, askId: string): boolean {
  return !inboxAnswerAsks(body).some((ask) => ask.id === askId);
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

    await retractQuestion(seed.decisionAskId, "A newer question supersedes this one.");

    await expect(list.locator(`[data-inbox-row="${seed.decisionAskId}"]`)).toHaveCount(0);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.approvalAskId);
    await expect(page).toHaveURL(inboxAt(seed.approvalAskId));
    await expect(
      pane.locator("[data-held-foot]").getByRole("button", { exact: true, name: "Approve" })
    ).toBeVisible();
    await expect(pane.getByTestId(`ask-${seed.decisionAskId}`)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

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
    const { card, frame, page, row } = await openQuestionInColumns(alice, seed.anchoredAskId);
    await expect(card).toContainText(ANCHORED_QUESTION);

    await card.locator("[data-ask-answer]").fill(typed);
    await retractQuestion(seed.anchoredAskId, "Answered on another issue.");

    await expect(frame.locator("[data-ask-card-head] [data-ask-state]")).toHaveText("Retracted");
    await expect(frame.getByRole("button", { exact: true, name: "Answer" })).toHaveCount(0);
    await expect(frame.locator("[data-ask-answer]")).toHaveCount(0);
    await expect.poll(() => paneHoldsText(page, typed)).toBe(true);

    await page.keyboard.press("j");
    await expect(selectedRow(page)).not.toHaveAttribute("data-inbox-row", seed.anchoredAskId);
    await expect(frame).toHaveCount(0);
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
    const { card, frame, page, row } = await openQuestionInColumns(alice, seed.anchoredAskId);
    await card.locator("[data-ask-answer]").fill("Keep the last lease.");
    await row.focus();
    await expect(row).toBeFocused();

    const inboxAfterRetraction = page.waitForResponse(async (response) => {
      if (!inboxRead(new URL(response.url())) || !response.ok()) return false;
      return omitsAsk(await response.json(), seed.anchoredAskId);
    });
    await retractQuestion(seed.anchoredAskId);
    await inboxAfterRetraction;
    await expect(frame.locator("[data-ask-card-head] [data-ask-state]")).toHaveText("Retracted");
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

    const block = pane.locator(`[data-dispatch-ask-block="${DECISION_BLOCK}"]`);
    await expect(block).toContainText(DECISION_QUESTION);
    await (await openCardMore(await headControls(page)))
      .getByRole("menuitem", { name: "Skip to the answer" })
      .click();
    const card = pane.getByTestId(`ask-${seed.decisionAskId}`);
    await card.getByRole("radio", { exact: true, name: "Ledger first" }).click();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();

    await expect(card.getByRole("alert")).toContainText("expected_edited_at is required");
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
    const card = pane.getByTestId(`ask-${seed.decisionAskId}`);
    const answerBox = card.locator("[data-held-foot] [data-ask-answer]");
    await expect(answerBox).toBeVisible();
    await expect(answerBox).not.toBeFocused();

    await page.keyboard.press("Enter");
    await expect(answerBox).toBeFocused();

    await page.keyboard.type("Ledger first, for the lease.");
    await expect(card.locator("[data-held-foot] [data-ask-answer]")).toHaveValue(
      "Ledger first, for the lease."
    );
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.decisionAskId);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): six Inbox rows seeded and an approval's document drawn before Enter.
test("at 1440 px Enter on an approval's row puts the cursor in its note box", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const pane = inboxPane(page);
    await page.goto(INBOX);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.decisionAskId);
    await page.keyboard.press("j");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.approvalAskId);
    await expect(pane.getByRole("region", { name: "Document version 4" })).toBeVisible();
    const note = pane
      .getByTestId(`ask-${seed.approvalAskId}`)
      .locator("[data-held-foot]")
      .getByRole("textbox", { exact: true, name: "Note (optional)" });
    await expect(note).toBeVisible();
    await expect(note).not.toBeFocused();

    await page.keyboard.press("Enter");
    await expect(note).toBeFocused();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): six Inbox rows seeded and an approval opened from its row.
test("below 1024 px Enter on an approval's row opens it, and Enter again puts the cursor in its note box", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 768, width: PHONE_LAYOUT_WIDTH });
    await page.goto(INBOX);
    await inboxRow(page, seed.approvalAskId).focus();

    await page.keyboard.press("Enter");
    const view = readingViewOf(page, seed.approvalAskId);
    await expect(view).toBeVisible();
    await expect(view.getByRole("region", { name: "Document version 4" })).toBeVisible();
    const note = view
      .locator("[data-held-foot]")
      .getByRole("textbox", { exact: true, name: "Note (optional)" });
    await expect(note).toBeVisible();
    await expect(note).not.toBeFocused();

    await page.keyboard.press("Enter");
    await expect(note).toBeFocused();
  } finally {
    await alice.close();
  }
});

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
    const picker = listTrigger(await headControls(page), `Priority of ${issue.key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P3`);

    await selectedRow(page).focus();
    await page.keyboard.press("p");
    await page.getByRole("option", { name: "P1", exact: true }).click();
    await expect.poll(() => shown.values.at(-1)).toBe("P1");
    const fromPick = shown.values.length - 1;
    await expect.poll(() => held.sent.length).toBe(1);
    const renamedAt = Date.now();
    await patchIssue(issue.key, { title: renamed });
    await expect(
      (await headControls(page)).locator(`a[data-issue-unit="${issue.key}"]`)
    ).toHaveAccessibleName(`${issue.key} ${renamed}`);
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

    await selectedRow(page).focus();
    await page.keyboard.press("j");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", nextAsk.id);
    await expect(listTrigger(head, `Priority of ${nextIssue.key}`)).toBeVisible();
    await expect(inboxPane(page).getByText(nextQuestion, { exact: true })).toBeVisible();
    await expect(picker).toHaveCount(0);

    const refusal = answerTo(page, "PATCH", path);
    release.resolve();
    expect((await refusal).status()).toBe(422);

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
    await expect(head.getByText(reason)).toBeVisible();

    await selectedRow(page).focus();
    await page.keyboard.press("j");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", nextAsk.id);
    await expect(listTrigger(head, `Priority of ${issue.key}`)).toHaveCount(0);
    expect((await getIssue(issue.key)).priority).toBe(3);

    const failed = pendingWrites(page).getByRole("listitem").filter({ hasText: reason });
    await expect(failed).toContainText(`${issue.key} set to P1`);
    await failed.getByRole("button", { exact: true, name: "Retry" }).click();
    await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(1);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", nextAsk.id);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three documents and eight questions seeded, then four pages opened from the column
test("Open page opens the question's own page for each kind of question and for the Reply thread of a decision block, and a decision's or an approval's page opens its document", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const seed = await seedOpenPage();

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
    const openPage = pane.locator("[data-ask-card-head]").first().locator("[data-inbox-owner]");
    const showsTalk = () => expect(pane).toContainText(OPEN_TALK_HEADING);
    const issue = `/issues/${seed.issueKey}`;
    const askPage = (id: string) => `${issue}/asks/${id}`;
    const talk = `${issue}/artifacts/${seed.talkSlug}`;
    const specBlock = (await getAsk(seed.specDecision)).ask.block_id;
    const talkDecision = {
      href: askPage(seed.talkDecision),
      lands: `${talk}#b-${OPEN_TALK_DECISION}`,
      row: seed.talkDecision,
    };
    const specDecision = {
      href: askPage(seed.specDecision),
      lands: `${issue}/spec#b-${specBlock}`,
      row: seed.specDecision,
    };
    const approval = {
      href: askPage(seed.approval),
      lands: `${talk}?ask=${seed.approval}`,
      row: seed.approval,
    };
    const thread = {
      href: askPage(seed.answeredAskId),
      lands: `${talk}#b-${OPEN_ANSWERED}`,
      row: seed.answeredThread,
    };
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
        href: askPage(seed.quoted),
        row: seed.quoted,
        shows: () => expect(pane.getByTestId(`ask-${seed.quoted}`)).toBeVisible(),
      },
      {
        href: askPage(seed.plain),
        row: seed.plain,
        shows: () => expect(pane.getByTestId(`ask-${seed.plain}`)).toBeVisible(),
      },
      {
        href: `/projects/${OPEN_PROJECT}/documents/${seed.runbookSlug}?ask=${seed.runbookDecision}`,
        row: seed.runbookDecision,
        shows: () => expect(pane).toContainText(OPEN_RUNBOOK_HEADING),
      },
      {
        href: askPage(seed.beforeHeading),
        row: seed.beforeHeading,
        shows: showsTalk,
      },
      { ...thread, shows: showsTalk },
    ];

    for (const [index, item] of items.entries()) {
      if (index === 0) {
        await page.goto(inboxAt(item.row));
      } else {
        await navigateInApp(page, inboxAt(item.row));
      }
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", item.row);
      await item.shows();
      await expect
        .soft(openPage, `item ${index + 1}'s Open page`)
        .toHaveAttribute("href", item.href);
    }

    for (const [item, holds, lacks] of [
      [talkDecision, OPEN_TALK_HEADING, OPEN_SPEC_HEADING],
      [specDecision, OPEN_SPEC_HEADING, OPEN_TALK_HEADING],
      [approval, OPEN_TALK_HEADING, OPEN_SPEC_HEADING],
      [thread, OPEN_TALK_HEADING, OPEN_SPEC_HEADING],
    ] as const) {
      await navigateInApp(page, inboxAt(item.row));
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", item.row);
      await expect(openPage).toHaveAttribute("href", item.href);
      await (await openCardMore(await headControls(page)))
        .getByRole("menuitem", { exact: true, name: "Open page" })
        .click();
      await expect(page).toHaveURL(item.lands);
      await expect(documentEditor(page)).toContainText(holds);
      await expect(documentEditor(page)).not.toContainText(lacks);
      await page.goBack();
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", item.row);
    }

    for (const ask of [
      { lands: askPage(seed.plain), row: seed.plain },
      {
        lands: `/projects/${OPEN_PROJECT}/documents/${seed.runbookSlug}?ask=${seed.runbookDecision}`,
        row: seed.runbookDecision,
      },
    ]) {
      await navigateInApp(page, inboxAt(ask.row));
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", ask.row);
      await expect(openPage).toHaveAttribute("href", ask.lands);
      await page.locator("body").focus();
      await page.keyboard.press("o");
      await expect(page, `o on the question ${ask.row}`).toHaveURL(ask.lands);
      await page.goBack();
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", ask.row);
    }

    await selectRow(page, thread.row);
    await page.mouse.move(0, 0);
    await expect(openPage).toHaveAttribute("href", thread.href);
    await page.locator("body").focus();
    await page.keyboard.press("o");
    await expect(page).toHaveURL(thread.lands);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): six questions seeded, then a decision block answered, an approval stepped through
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

    await selectRow(page, seed.decisionAskId);
    const block = pane.locator(`[data-dispatch-ask-block="${DECISION_BLOCK}"]`);
    await expect(block).toContainText(DECISION_QUESTION);
    await (await openCardMore(await headControls(page)))
      .getByRole("menuitem", { name: "Show in the document" })
      .click();
    await expect(block).toBeInViewport();
    const card = pane.getByTestId(`ask-${seed.decisionAskId}`);
    await (await openCardMore(await headControls(page)))
      .getByRole("menuitem", { name: "Skip to the answer" })
      .click();
    await expect(card.getByRole("radio").first()).toBeInViewport({ ratio: 1 });
    await card.getByRole("radio", { exact: true, name: "Ledger first" }).click();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(async () => (await getInbox()).some((row) => row.id === seed.decisionAskId))
      .toBe(false);

    await expect(page.locator(`[data-inbox-reading-row="${seed.approvalAskId}"]`)).toBeVisible();
    await expect(pane.getByRole("region", { name: "Document version 4" })).toBeVisible();
    await expect(pane.locator(".dispatch-change-block")).toHaveCount(CHANGED_BLOCKS);
    await (await openCardMore(await headControls(page)))
      .getByRole("menuitem", { exact: true, name: "Next change" })
      .click();
    await expect(pane.locator(".dispatch-change-block").first()).toBeInViewport();
    await assertPageFits(page);
    await (await headControls(page))
      .locator("[data-held-foot]")
      .getByRole("button", { exact: true, name: "Approve" })
      .click();
    await expect
      .poll(async () => (await getArtifact(seed.approvalArtifactId, { login: "alice" })).approval)
      .toMatchObject({ state: "approved", version: 4 });

    await selectRow(page, seed.firstApprovalAskId);
    const foot = (await headControls(page)).locator("[data-held-foot]");
    await foot.getByRole("button", { exact: true, name: "Request changes" }).click();
    await foot
      .getByRole("textbox", { exact: true, name: "Reason (required)" })
      .fill("Name the rollback path.");
    await foot.getByRole("button", { exact: true, name: "Send request for changes" }).click();
    await expect(page.getByRole("textbox", { exact: true, name: "Reason (required)" })).toHaveCount(
      0
    );
    await expect
      .poll(
        async () =>
          (await getArtifact(seed.firstApprovalArtifactId, { login: "alice" })).approval?.state
      )
      .toBe("changes_requested");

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

// SLOW(>=2s): a question asked through the server, then drawn once in the column.
test("at 2560 px a finger presses Assign to me on the column head's one line over 44 px of height, and no part of the issue's link beside it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "The release train leaves with its three cars once the signed build is ready",
  });
  const ask = await createAsk(issue.key, { question: "Which release path?" }, session);
  await sql(`UPDATE issues SET assignee = '', priority = 1 WHERE key = ${sqlLiteral(issue.key)}`);
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 2560 },
  });
  const page = await context.newPage();
  try {
    await page.goto("/?assignee=unassigned");
    const head = await askControls(page, ask.id);
    const assign = head.getByRole("button", { exact: true, name: `Assign ${issue.key} to me` });
    await expect(assign).toBeInViewport({ ratio: 1 });
    const reach = await assign.evaluate((node) => {
      const box = node.getBoundingClientRect();
      const x = Math.round(box.left + box.width / 2);
      let top = Math.round(box.top + box.height / 2);
      let bottom = top;
      while (node.contains(document.elementFromPoint(x, top - 1))) top -= 1;
      while (node.contains(document.elementFromPoint(x, bottom))) bottom += 1;
      return bottom - top;
    });
    expect(reach, "the height Assign to me takes").toBeGreaterThanOrEqual(44);
    const link = head.getByRole("link", { name: issue.title });
    const middles = await Promise.all(
      [assign, link].map(async (part) => {
        const box = await part.boundingBox();
        return box === null ? Number.NaN : box.y + box.height / 2;
      })
    );
    expect(
      Math.abs((middles[0] ?? 0) - (middles[1] ?? 0)),
      "Assign to me on the issue's line"
    ).toBeLessThanOrEqual(4);
    const elsewhere = await link.evaluate((node) => {
      const box = node.getBoundingClientRect();
      let points = 0;
      for (let x = Math.ceil(box.left); x < box.right; x += 2) {
        for (let y = Math.ceil(box.top); y < box.bottom; y += 1) {
          if (!node.contains(document.elementFromPoint(x, y))) points += 1;
        }
      }
      return points;
    });
    expect(elsewhere, "the link's points that another control takes").toBe(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeding fourteen asks so the Inbox list overflows beside the reading column and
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

// SLOW(>=2s): six questions seeded, then the decision block's document drawn and placed.
test("on a phone Show in the document slides the strip away @phone @phone-only", async ({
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
    await (await openCardMore(await headControls(page)))
      .getByRole("menuitem", { name: "Show in the document" })
      .click();
    await expect
      .poll(() => scroller.evaluate((element) => element.scrollTop))
      .toBeGreaterThan(start);
    await expect(strip).toHaveAttribute("data-inbox-strip-hidden", "");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): six questions seeded, then a decision block's document held open across a snooze
test("an option key's pick whose decision block draws after a live update took away the control the reader moved to presses nothing and leaves the focus on the body", async ({
  browser,
}) => {
  const seed = await seedInbox();
  const documentId = (await getIssue(seed.decisionIssueKey)).primary_artifact_id;
  await snoozeAsk(seed.decisionAskId, new Date(Date.now() + 3 * 60 * 60 * 1000).toISOString());
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 800, width: PHONE_LAYOUT_WIDTH });
    await page.goto(INBOX);
    await expect(inboxList(page)).toBeVisible();
    await page.getByRole("button", { name: /^Snoozed \(1\)/ }).click();
    const row = inboxRow(page, seed.decisionAskId);
    await expect(row).toBeVisible();
    const documentRead = await holdFirstRequest(page, (url) => readsDocument(url, documentId), {
      method: "GET",
    });
    const textRead = page.waitForResponse((response) =>
      new RegExp(`/api/v1/artifacts/${documentId}/text(\\?|$)`).test(response.url())
    );
    await row.focus();
    await page.keyboard.press("1");
    const view = readingView(page);
    await expect(view).toHaveAttribute("data-inbox-reading-row", seed.decisionAskId);
    const held = await documentRead.held;
    await textRead;
    const block = inboxPane(page).locator(`[data-dispatch-ask-block="${DECISION_BLOCK}"]`);
    await expect(block, "the block drew before its document was read").toHaveCount(0);

    const unsnooze = (await headControls(page)).getByRole("button", { name: /^Un-snooze / });
    await unsnooze.focus();
    await expect(unsnooze).toBeFocused();
    await snoozeAsk(seed.decisionAskId, null);
    await expect(unsnooze).toHaveCount(0);
    await expect
      .poll(() => onBody(page), "Un-snooze went and the focus did not fall to the page's body")
      .toBe(true);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await held.continue();
    await expect(block).toContainText(DECISION_QUESTION);
    const option = inboxPane(page)
      .getByTestId(`ask-${seed.decisionAskId}`)
      .getByRole("radio", { exact: true, name: "Ledger first" });
    await expect(option).toBeAttached();
    await expectStillOnBody(page, offsets, before, "the block drew");
    await expect(option, "the pick pressed the option once the block drew").not.toBeChecked();
  } finally {
    await alice.close();
  }
});

function approvalItem(page: Page): Locator {
  return readingView(page).locator("[data-approval-held]");
}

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

function readStripKey(bar: Element): { headCut: boolean; ellipsisFits: boolean } {
  const title = bar.querySelector("[data-inbox-reading-title]");
  if (title === null) throw new Error("the strip lost its title");
  const key = document.createTreeWalker(title, NodeFilter.SHOW_TEXT).nextNode();
  const holder = key?.parentElement;
  if (key === null || holder == null) throw new Error("the strip's title draws no key");

  let clipRight = Number.POSITIVE_INFINITY;
  for (let box: Element | null = holder; box !== null && box !== bar; box = box.parentElement) {
    if (getComputedStyle(box).overflowX !== "visible") {
      clipRight = Math.min(clipRight, box.getBoundingClientRect().right);
    }
  }
  const range = document.createRange();
  range.setStart(key, 0);
  range.setEnd(key, 3);
  const head = range.getBoundingClientRect();
  const style = getComputedStyle(holder);
  const headCut =
    head.width === 0 || head.right > clipRight + 0.5 || style.visibility !== "visible";
  if (holder.scrollWidth <= holder.clientWidth + 0.5) return { headCut, ellipsisFits: true };
  if (style.textOverflow !== "ellipsis") return { headCut, ellipsisFits: false };

  const canvas = document.createElement("canvas").getContext("2d");
  if (canvas === null) throw new Error("could not measure the key's ellipsis");
  canvas.font = style.font;
  return {
    headCut,
    ellipsisFits: holder.clientWidth - head.width >= canvas.measureText("…").width,
  };
}

// SLOW(>=2s): a project, its issue with a spec, and one approval request are seeded.
test("on a phone an approval of one document opens the document's reviews from More, then Reviews, in the card head @phone @phone-only", async ({
  browser,
}) => {
  const project = "SOLODOCS";
  await createProject({ key: project, name: "Single-document approval" });
  const issue = await createIssue({
    project,
    spec: "# Spec\n\nOne document to approve.\n",
    title: "One document under one request",
  });
  expect(issue.key, "the seeded key is not ten characters long").toHaveLength(10);
  const spec = issue.primary_artifact_id;
  const askId = withOpenedAsk(await requestApproval(spec, {}, session)).ask.id;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 664, width: 390 });
    await page.goto(INBOX);
    await selectRow(page, askId);
    const strip = readingView(page).locator("[data-inbox-reading-bar]");
    const more = readingView(page).locator("[data-ask-card-head] [data-ask-more]");
    await expect(more, "at 390 px the card head's More is not visible").toBeVisible();
    await expect(
      strip.locator('button[aria-haspopup="dialog"]'),
      "at 390 px the strip holds an approval chip"
    ).toHaveCount(0);
    await expect(
      strip.locator("[data-request-awaits]"),
      "at 390 px the strip shows a waiting document"
    ).toHaveCount(0);

    await page.setViewportSize({ height: 664, width: 320 });
    await expect(more, "at 320 px the card head's More is not visible").toBeVisible();
    const moreRight = await more.evaluate((button) => button.getBoundingClientRect().right);
    expect
      .soft(moreRight, "at 320 px the card head's More ends past the screen")
      .toBeLessThanOrEqual(320 + 0.5);
    const label = await strip.evaluate(readDrawnText, { allowEllipsis: true, width: 320 });
    expect
      .soft(label.cutText, `at 320 px the strip draws a cut letter: ${label.cutText}`)
      .toBeNull();
    const keyFit = await strip.evaluate(readStripKey);
    expect
      .soft(keyFit.headCut, "at 320 px the strip cuts the key's first three characters")
      .toBe(false);
    expect
      .soft(keyFit.ellipsisFits, "at 320 px the strip cuts the key without its ellipsis")
      .toBe(true);
    await more.click();
    const reviewsItem = page.getByRole("menuitem", { name: "Reviews" });
    await expect(reviewsItem, "More does not list Reviews").toBeVisible();
    await reviewsItem.click();
    await expect(
      page.getByRole("dialog", { name: "Reviews" }),
      "More's Reviews does not open the Reviews dialog"
    ).toBeVisible();
  } finally {
    await alice.close();
  }
});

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

async function pairedHead(page: Page, askId: string): Promise<Locator> {
  if (!isPhone(page)) {
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(inboxAt(askId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", askId);
    return headControls(page);
  }
  await page.goto(INBOX);
  return askControls(page, askId);
}

function requestDocuments(head: Locator): Locator {
  return head.getByRole("list", { name: "Documents of this request" }).getByRole("listitem");
}

// SLOW(>=2s): a request of two documents seeded through five writes, then read and approved.
test("an approval whose Verification changed since its request is approved from the Inbox @phone", async ({
  browser,
}) => {
  const seed = await seedPairedRequest("verification");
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
    const head = await pairedHead(page, seed.askId);
    const approve = head.getByRole("button", { exact: true, name: "Approve" });
    await expect(approve).toBeVisible();
    await expect(requestDocuments(head)).toHaveText([
      "spec.md v1 · Approved",
      "verification.md v2 · Awaiting approval",
    ]);
    if (isPhone(page)) {
      const awaits = approvalItem(page).locator("[data-request-awaits]");
      await expect(
        awaits,
        "the phone item under the question does not name what awaits review"
      ).toHaveText("Verification v2 awaits you");
      await expect(awaits, "the waiting state has the wrong title").toHaveAttribute(
        "title",
        "Verification v2 awaits you"
      );
      const state = awaits.locator("xpath=..");
      await expect(state, "the phone item reads the request as approved").not.toContainText(
        "Approved"
      );
      const width = page.viewportSize()?.width;
      if (width === undefined) throw new Error("the phone row has no preset viewport width");
      const stateRight = await state.evaluate((box) => box.getBoundingClientRect().right);
      expect(
        stateRight,
        "the phone item's approval state ends past the screen"
      ).toBeLessThanOrEqual(width + 0.5);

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
      const more = readingView(page).locator("[data-ask-card-head] [data-ask-more]");
      await expect(more, "the card head's More is not visible").toBeVisible();
      const moreRight = await more.evaluate((button) => button.getBoundingClientRect().right);
      expect(moreRight, "the card head's More ends past the screen").toBeLessThanOrEqual(
        width + 0.5
      );

      const specLine = head.locator("[data-inbox-approval-line] [data-inbox-approval-state]");
      await expect(
        specLine,
        "the card's approval line does not show that the request waits"
      ).toHaveText("Awaiting approval");
      await (await openCardMore(head))
        .getByRole("menuitem", { exact: true, name: "Reviews" })
        .click();
      const reviews = page.getByRole("dialog", { name: "Reviews" });
      await expect(reviews, "More's Reviews does not open the Reviews dialog").toBeVisible();
      await reviews.getByRole("button", { exact: true, name: "Close" }).click();
      await expect(reviews, "the Reviews dialog stays open after Close").toHaveCount(0);
    }
    await approve.click();
    await expect
      .poll(async () => (await getAsk(seed.askId, { login: "alice" })).ask.state)
      .toBe("answered");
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

const LONG_KEY_PROJECT = "INFRAXYZ";
const WIDEST_REAL_KEY_PROJECT = "COMMS";
const WIDE_KEY_PROJECT = "WWWWWWWW";

const LONG_KEY_TITLE = "A key as long as the owner's";
const SECOND_LONG_KEY_TITLE = "Ledger rotation under a second key";

async function seedLongKeyRequest(project: string, finalVersion: number, title: string) {
  const issue = await createIssue({
    project,
    spec: PAIR_SPEC,
    title,
  });
  const spec = issue.primary_artifact_id;
  const verification = (
    await createIssueArtifact(issue.key, { content: PAIR_VERIFICATION, name: "verification.md" })
  ).artifact.id;
  await reviewArtifact(spec, { state: "approved" }, { login: "alice" });
  const askId = withOpenedAsk(await requestApproval(spec, { include_verification: true }, session))
    .ask.id;
  let check = "One check.";
  for (let version = 2; version <= finalVersion; version += 1) {
    const next = `One check, round ${version}.`;
    await newVersion(verification, check, next);
    check = next;
  }
  await expect
    .poll(async () =>
      (await getAsk(askId, { login: "alice" })).ask.approval?.documents?.map(
        (document) => document.version
      )
    )
    .toEqual([1, finalVersion]);
  return { askId, key: issue.key, title, version: finalVersion };
}

// SLOW(>=2s): four requests across three projects are seeded and each is read at three widths.
test("on a phone the item names a two-digit version whole and the strip keeps a key's first three characters @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: LONG_KEY_PROJECT, name: "Long keys" });
  const v12 = await seedLongKeyRequest(LONG_KEY_PROJECT, 12, LONG_KEY_TITLE);
  const v2 = await seedLongKeyRequest(LONG_KEY_PROJECT, 2, SECOND_LONG_KEY_TITLE);
  expect(v12.key, "the version 12 request has the wrong ten-character key").toBe("INFRAXYZ-1");
  expect(v2.key, "the version 2 request has the wrong ten-character key").toBe("INFRAXYZ-2");

  await createProject({ key: WIDEST_REAL_KEY_PROJECT, name: "Communications" });
  const real = await seedLongKeyRequest(WIDEST_REAL_KEY_PROJECT, 12, "Review the release notice");
  expect(real.key, "the widest real project key is not COMMS-1").toBe("COMMS-1");

  await createProject({ key: WIDE_KEY_PROJECT, name: "Wide keys" });
  await createIssue({ project: WIDE_KEY_PROJECT, title: "Replace the build runner" });
  await createIssue({ project: WIDE_KEY_PROJECT, title: "Audit invoice totals" });
  const wide = await seedLongKeyRequest(WIDE_KEY_PROJECT, 12, "Check the retention policy");
  expect(wide.key, "the synthetic wide key is not WWWWWWWW-3").toBe("WWWWWWWW-3");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const { askId, key, title, version } of [v12, v2, real, wide]) {
      for (const width of [390, 360, 320]) {
        const caseLabel = `${key} at ${width} px with Verification v${version}`;
        await test.step(caseLabel, async () => {
          await page.setViewportSize({ height: 664, width });
          await page.goto(INBOX);
          await selectRow(page, askId);

          const awaits = approvalItem(page).locator("[data-request-awaits]");
          const shownText = `Verification v${version}`;
          const awaitsText = `${shownText} awaits you`;
          await expect(
            awaits,
            `${caseLabel}: the item names the wrong waiting document`
          ).toHaveText(awaitsText);
          await expect(
            awaits,
            `${caseLabel}: the waiting state has the wrong title`
          ).toHaveAttribute("title", awaitsText);
          await expect(
            approvalItem(page).getByRole("region", { name: /^Document version \d+$/ }),
            `${caseLabel}: the item draws no document`
          ).toBeVisible();
          await awaits.scrollIntoViewIfNeeded();
          const label = await awaits.evaluate(readDrawnText, { allowEllipsis: false, width });
          expect
            .soft(
              label.text,
              `${caseLabel}: the item does not draw the waiting name and version whole`
            )
            .toBe(shownText);
          expect
            .soft(label.right, `${caseLabel}: the waiting label ends past the screen`)
            .toBeLessThanOrEqual(width + 0.5);

          await paneScroller(page).evaluate((scroller) => scroller.scrollTo({ top: 0 }));
          const strip = readingView(page).locator("[data-inbox-reading-bar]");
          await expect(
            strip,
            `${caseLabel}: the strip stays away at the column's top`
          ).not.toHaveAttribute("data-inbox-strip-hidden", "");
          await expect(
            strip.locator("[data-request-awaits]"),
            `${caseLabel}: the strip shows a waiting document`
          ).toHaveCount(0);
          await expect(
            strip.locator('button[aria-haspopup="dialog"]'),
            `${caseLabel}: the strip holds an approval chip`
          ).toHaveCount(0);
          await expect(
            strip,
            `${caseLabel}: the strip reads the request as approved`
          ).not.toContainText("Approved");
          const owner = strip.locator("[data-inbox-reading-title] a");
          await expect(
            owner,
            `${caseLabel}: the owner link title loses the whole key or title`
          ).toHaveAttribute("title", `${key} ${title}`);
          await expect(
            owner,
            `${caseLabel}: the owner link's accessible name loses the whole key or title`
          ).toHaveAccessibleName(new RegExp(`^${key}\\s?${title}$`));

          const fit = await strip.evaluate((bar, screen) => {
            const titleBox = bar.querySelector("[data-inbox-reading-title]");
            const previous = bar.querySelector("[data-inbox-previous]");
            if (titleBox === null || previous === null) {
              throw new Error("the strip lost its title or Previous control");
            }
            const controls = ["Back", "Previous", "Next"].map((name) => {
              const control = bar.querySelector(`[data-inbox-${name.toLowerCase()}]`);
              if (control === null) throw new Error(`the strip lost its ${name} control`);
              const { left, right, width: controlWidth, height } = control.getBoundingClientRect();
              return {
                name,
                onScreen: controlWidth > 0 && height > 0 && left >= 0 && right <= screen + 0.5,
              };
            });
            let edge = 0;
            let overlap = false;
            for (const part of bar.children) {
              if (getComputedStyle(part).clipPath === "inset(50%)") continue;
              const rect = part.getBoundingClientRect();
              if (rect.width === 0 || rect.height === 0) continue;
              if (rect.left < edge - 0.5) overlap = true;
              edge = rect.right;
            }
            return {
              controls,
              overlap,
              titleRight: titleBox.getBoundingClientRect().right,
              previousLeft: previous.getBoundingClientRect().left,
            };
          }, width);
          fit.controls.forEach(({ name, onScreen }) => {
            expect
              .soft(onScreen, `${caseLabel}: the strip's ${name} is not inside the screen`)
              .toBe(true);
          });
          expect
            .soft(fit.titleRight, `${caseLabel}: the strip's title covers Previous`)
            .toBeLessThanOrEqual(fit.previousLeft + 0.5);
          expect.soft(fit.overlap, `${caseLabel}: parts of the strip overlap`).toBe(false);
          const more = readingView(page).locator("[data-ask-card-head] [data-ask-more]");
          await expect(more, `${caseLabel}: the card head's More is not visible`).toBeVisible();
          const moreOnScreen = await more.evaluate((button, screen) => {
            const { left, right, width: moreWidth, height } = button.getBoundingClientRect();
            return moreWidth > 0 && height > 0 && left >= 0 && right <= screen + 0.5;
          }, width);
          expect
            .soft(moreOnScreen, `${caseLabel}: the card head's More is not inside the screen`)
            .toBe(true);

          const stripText = await strip.evaluate(readDrawnText, { allowEllipsis: true, width });
          expect
            .soft(
              stripText.cutText,
              `${caseLabel}: the strip draws a cut letter: ${stripText.cutText}`
            )
            .toBeNull();
          const keyFit = await strip.evaluate(readStripKey);
          expect
            .soft(keyFit.headCut, `${caseLabel}: the strip cuts the key's first three characters`)
            .toBe(false);
          expect
            .soft(keyFit.ellipsisFits, `${caseLabel}: the strip cuts the key without its ellipsis`)
            .toBe(true);
        });
      }
    }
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
    const head = await pairedHead(page, seed.askId);
    await expect(requestDocuments(head)).toHaveText([
      "spec.md v2 · Awaiting approval",
      "verification.md v1 · Awaiting approval",
    ]);
    await head.getByRole("button", { exact: true, name: "Approve" }).click();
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

test("a refused approval in the Inbox writes nothing more @phone", async ({ browser }) => {
  const seed = await seedPairedRequest("verification");
  const refusal = "Only the issue's assignee may approve this request.";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const sent = watchWrites(page, "POST", `/api/v1/asks/${seed.askId}/answer`);
    await page.route(`**/api/v1/asks/${seed.askId}/answer`, (route) =>
      route.fulfill({ json: { code: "FORBIDDEN", error: refusal }, status: 403 })
    );
    const head = await pairedHead(page, seed.askId);
    await head.getByRole("button", { exact: true, name: "Approve" }).click();
    await expect(page.getByRole("alert").filter({ hasText: refusal })).toBeVisible();
    await spendPageClock(
      page,
      MAX_BACKOFF_MS + 1,
      () => sent.length,
      1,
      "the answer was sent again"
    );
    expect((await getAsk(seed.askId, { login: "alice" })).ask.state).toBe("open");
    expect((await getArtifact(seed.verification, { login: "alice" })).approval).toMatchObject({
      state: "awaiting",
    });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a request seeded through five writes, a sixth while the page holds its refresh,
test("an approval whose document changed after the Inbox drew it stores no review @phone", async ({
  browser,
}) => {
  const seed = await seedPairedRequest("verification");
  const alice = await asUser(browser, "alice");
  const release = Promise.withResolvers<void>();
  try {
    const page = await alice.newPage();
    const sent = watchWrites(page, "POST", `/api/v1/asks/${seed.askId}/answer`);
    const head = await pairedHead(page, seed.askId);
    await expect(requestDocuments(head)).toHaveText([
      "spec.md v1 · Approved",
      "verification.md v2 · Awaiting approval",
    ]);
    const held = { ask: 0, inbox: 0 };
    await page.route(inboxRead, async (route) => {
      held.inbox += 1;
      await release.promise;
      await route.continue();
    });
    await page.route(
      (url) => url.pathname === `/api/v1/asks/${seed.askId}`,
      async (route) => {
        held.ask += 1;
        await release.promise;
        await route.continue();
      }
    );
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
    await head.getByRole("button", { exact: true, name: "Approve" }).click();
    const response = await answered;
    expect(response.status()).toBe(409);
    const refused: unknown = await response.json();
    expect(refused).toMatchObject({ code: "ASK_EDITED" });
    await expect(
      page.getByRole("alert").filter({ hasText: "a document of this request changed" })
    ).toBeVisible();
    await expect.poll(() => held.inbox).toBeGreaterThan(0);
    await expect.poll(() => held.ask).toBeGreaterThan(0);
    expect((await getAsk(seed.askId, { login: "alice" })).ask.state).toBe("open");
    expect((await getArtifact(seed.spec, { login: "alice" })).approval?.ask_id).not.toBe(
      seed.askId
    );
    expect((await getArtifact(seed.verification, { login: "alice" })).approval?.state).toBe(
      "awaiting"
    );

    release.resolve();
    const again = isPhone(page) ? await headControls(page) : head;
    await expect(requestDocuments(again)).toHaveText([
      "spec.md v1 · Approved",
      "verification.md v3 · Awaiting approval",
    ]);
    await expect(again.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    expect(sent).toHaveLength(1);
  } finally {
    release.resolve();
    await alice.close();
  }
});
