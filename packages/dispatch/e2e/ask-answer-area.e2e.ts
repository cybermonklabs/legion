/** @stack real
 *  Answer, Ask back and Reply are writes the rows re-read, the picked session's message is read
 *  back from the fake Envoy, and the decision-block rows answer inside the live document. */
import { expect, type Locator, type Page, test } from "@playwright/test";

import { type RelativeTimeForm, relativeTimeLabel } from "../web/src/components/list/relative-time";
import { type FakeSession, getSentMessages, plannerMention, setLiveSessions } from "./agents";
import { answerAsk, createAsk, createComment, createIssue, createProject, resolveAsk } from "./api";
import { expectHosted } from "./ask-blocks-rows";
import { sendAskBack } from "./ask-card";
import { recordClipboard } from "./clipboard";
import { documentEditor, indexedBlockAsk } from "./editor";
import { openDrawerRow, peekTrigger } from "./inbox-drawer";
import { askCard, inboxRow, readingView } from "./inbox-pane";
import { asSession } from "./inbox-threads";
import { type KeyedWrite, keptWrites, watchWrites } from "./keyed-writes";
import { hasReadingPane } from "./reading-pane";
import { openRefPicker, pickReference } from "./ref-picker";
import { resetDatabase } from "./reset";
import { spendPageClock } from "./round-trips";
import { pasteFile } from "./sends";
import { sessionIds } from "./session-ids";
import { asUser } from "./users";

/**
 * The ask card's answer box and the reply box under an answered ask share the
 * Conversation tab's field and reference picker. Ask back and Reply send a picked session's
 * reference in the comment body, and the server delivers the comment to that session. An answer
 * keeps the reference as a link in its text. A refused button says why in place
 * (`RefusableButton`), and one ask's header reads the same wherever the ask is drawn.
 */

/** The one live session the `@` picker offers. */
const planner = {
  capabilities: ["steer"],
  dir: "/workspaces/planner",
  last_seen: 1_700_000_000_000,
  machine_id: "e2e",
  roles: [],
  session_id: sessionIds.planner,
  title: "Planner",
} satisfies FakeSession;

const PLANNER_TARGET = `session:${sessionIds.planner}`;

/** The asker of every ask these rows seed. */
const asker = asSession(planner);

const EMPTY_ANSWER_REFUSAL = "Pick an option or write an answer.";
const EMPTY_DRAFT_REFUSAL = "Write something first.";

test.beforeEach(async () => {
  await resetDatabase();
  await setLiveSessions([planner]);
});

/** An issue with one open ask on it, asked by the live session. */
async function seedOpenAsk(question = "Which release path?") {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Answer area" });
  const ask = await createAsk(issue.key, { question }, asker);
  return { ask, issue };
}

/** Picks Planner's session at the end of `prefix` and checks the draft's reference. */
async function pickPlanner(field: Locator, prefix: string): Promise<void> {
  await pickReference(field, `${prefix}@`, /^Planner\b/);
  await expect(field).toHaveValue(`${prefix}${plannerMention}`);
}

/** The comments the page posts on `issueKey` from here on, as the bodies it sent. */
function postedComments(page: Page, issueKey: string): KeyedWrite<unknown>[] {
  return watchWrites(page, "POST", `/api/v1/issues/${issueKey}/comments`);
}

/** Opens `path` once the page is done with the answer to `askId` it sent from the Inbox: every
 *  write the page shows has landed, and the Inbox has moved off the row the answer took out of
 *  it. While a write is still out the page asks the browser to confirm leaving
 *  (`features/writes/write-storage.ts`), which Playwright answers by staying, so the navigation
 *  ends `net::ERR_ABORTED`; an answer's response reaches the network a few milliseconds before
 *  the page takes it (CI run 46036933044, this file's Inbox row on the iPhone: the answer's 200
 *  at 410134 ms, the goto at 410136 ms, `beforeunload` at 410143 ms). The page lets go of a
 *  write's kept copy as it takes the answer, so none kept is the page ready to leave. The Inbox
 *  re-reads its rows after that, and the answered row leaves them: below the column's width the
 *  reading view steps back to the list, and at it the column moves the selection off the row.
 *  Either is a navigation of the page's own, and one made while a goto is under way cancels the
 *  goto, which also ends `net::ERR_ABORTED` (CI run 47925657550, this file's Inbox Ask back row
 *  on the iPhone: no write kept by 654150 ms, the goto at 654182 ms, the page at `/` by
 *  654244 ms). An address that no longer names the answered row is the Inbox done moving. */
async function gotoOnceAnswerSettles(page: Page, askId: string, path: string): Promise<void> {
  await expect.poll(() => keptWrites(page), { message: "a write the page shows is out" }).toBe(0);
  await expect(page, "the Inbox is still on the answered row").not.toHaveURL(
    new RegExp(`[?&]item=${askId}(&|$)`)
  );
  await page.goto(path);
}

/** One ask's whole turn in the Conversation: an answered ask's card is the record alone, and the
 *  thread under it - its replies and its Write a reply control - is the turn's, beside it. */
function conversationTurn(page: Page, askId: string): Locator {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li")
    .filter({ has: page.getByTestId(`ask-${askId}`) });
}

/** How long before the page's held clock the rows that read a header's time seed their asks:
 *  long enough that the time's two forms differ ("45 minutes ago", "45m ago"), so a place that
 *  draws the short form and one that draws the long form say the same instant in their own
 *  words, and a row that read the words alone would tell them apart. */
const ASKED_BEFORE_MS = 45 * 60_000;

type HeaderFacts = {
  ask: { id: string; created_at: string };
  asker: string;
  issue: { key: string; title: string };
  state: "open" | "answered" | "resolved";
  urgency: "med" | "high";
};

async function expectByline(byline: Locator, { ask, asker }: HeaderFacts): Promise<void> {
  const name = byline.locator("[data-ask-asker-name]");
  await expect(name).toBeVisible();
  // The session's full name replaces its short ID when the agent registry read settles.
  await expect(name).toHaveText(asker);
  const time = byline.locator("[data-byline-time] time");
  await expect(time).toBeVisible();
  await expect(time).toHaveAttribute("datetime", ask.created_at);
  const { at, now, short, text } = await time.evaluate((element: HTMLTimeElement) => {
    const drawn = [...element.querySelectorAll<HTMLElement>("[data-time-form]")].find((part) =>
      part.checkVisibility({ opacityProperty: true, visibilityProperty: true })
    );
    return {
      at: element.dateTime,
      now: Date.now(),
      short: drawn?.dataset.timeForm === "short",
      text: element.innerText.trim(),
    };
  });
  const form: RelativeTimeForm = short ? "short" : "long";
  expect(text, `the time of ${at} says its ${form} form`).toBe(
    relativeTimeLabel(new Date(at), now, form)
  );
}

const URGENCY_WORDS = { med: "Medium", high: "High" } as const;

/** Read the selected card's own head and byline, not another decision inside its document. */
async function expectFrameFacts(
  card: Locator,
  facts: HeaderFacts,
  phoneBar?: Locator
): Promise<void> {
  const { ask, issue, state, urgency } = facts;
  await expect(card).toBeVisible();
  await expect(card).toHaveAccessibleName(`Urgency: ${URGENCY_WORDS[urgency]}`);
  const head = card.locator(":scope > div > [data-ask-card-head]");
  await expect(head).toBeVisible();
  await expect(head).toHaveAttribute("data-ask-copy", `dispatch://${issue.key}/ask/${ask.id}`);
  const owner = phoneBar ?? head.locator("[data-ask-head-issue]");
  const ownerLink = owner.getByRole("link", { exact: true, name: `${issue.key} ${issue.title}` });
  await expect(ownerLink).toBeVisible();
  await expect(ownerLink).toHaveAttribute("href", `/issues/${issue.key}`);
  const stateLabel = head.locator("[data-ask-state]");
  if (state === "open") {
    const urgencyMark = head.locator("[data-ask-head-urgency]");
    await expect(urgencyMark).toBeVisible();
    await expect(urgencyMark).toHaveAttribute("data-ask-urgency", urgency);
    await expect(urgencyMark).toHaveText(URGENCY_WORDS[urgency]);
    // The shared head draws no closed-state chip on an open card. Its live answer form is
    // checked with the options, including when that form stands inside a decision block.
    await expect(stateLabel).toHaveCount(0);
  } else {
    await expect(stateLabel).toBeVisible();
    await expect(stateLabel).toHaveAttribute("data-ask-state", state);
    await expect(stateLabel).toHaveText(state === "answered" ? "Answered" : "Resolved");
    await expect(card.locator(`[data-ask-answer-form="${ask.id}"]`)).toHaveCount(0);
  }
  const body = state === "open" ? ":scope > div > [data-ask-body]" : ":scope > div";
  await expectByline(card.locator(`${body} > [data-ask-byline]`), facts);
}

async function expectOpenOptions(place: Locator, askId: string, labels: readonly string[]) {
  await expect(place.locator(`[data-ask-answer-form="${askId}"]`)).toBeVisible();
  const options = place.getByRole("group", { exact: true, name: "Answer options" });
  await expect(options.locator("[data-ask-option]")).toHaveCount(labels.length);
  for (const name of labels) {
    await expect(options.getByRole("radio", { exact: true, name })).toBeVisible();
  }
}

async function expectRecordedOptions(record: Locator, labels: readonly string[], chosen?: string) {
  const options = record.getByRole("list", { exact: true, name: "Options" });
  const rows = options.getByRole("listitem");
  await expect(rows).toHaveCount(labels.length);
  for (const [index, label] of labels.entries()) {
    const row = rows.nth(index);
    await expect(row.getByText(label, { exact: true })).toBeVisible();
    await expect(row.getByRole("img", { exact: true, name: "Selected" })).toHaveCount(
      label === chosen ? 1 : 0
    );
  }
}

async function expectBlockFacts(block: Locator, facts: HeaderFacts): Promise<void> {
  const { ask, issue, state, urgency } = facts;
  const head = block.locator(":scope > [data-dispatch-ask-header]");
  const fields = head.locator("header[data-ask-header]");
  await expect(fields).toBeVisible();
  await expect(fields).toHaveAttribute("data-ask-state", state);
  await expect(fields).toHaveAttribute("data-ask-urgency", urgency);
  const pill = fields.locator(`[data-dispatch-ask-pill="${urgency}"]`);
  await expect(pill).toBeVisible();
  await expect(pill).toHaveText(URGENCY_WORDS[urgency]);
  const label = block.locator("[data-ask-state-label]").filter({ visible: true });
  await expect(label).toHaveText(state === "open" ? "Open" : "Resolved");
  const reference = `dispatch://${issue.key}/ask/${ask.id}`;
  await expect(fields).toHaveAttribute("data-ask-copy", reference);
  await expect(
    fields.getByRole("button", { exact: true, name: `Copy reference ${reference}` })
  ).toBeVisible();
  await expectByline(head.locator("[data-ask-block-byline] > [data-ask-byline]"), facts);
  // A decision block is its own anchor; its options and provenance must not add a quote.
  await expect(block.locator("blockquote")).toHaveCount(0);
}

test("one ask header says the same of an open, an answered and a resolved ask wherever it is drawn @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe mirror replays the ledger on a cold start.\n",
    title: "Header everywhere",
  });
  const quote = "replays the ledger";
  const labels = ["Left", "Right"];
  const options = labels.map((label) => ({ label }));
  const open = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote },
      options,
      question: "Does a cold start replay the ledger?",
    },
    asker
  );
  const answeredAsk = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote }, options, question: "Which mirror keeps the budget?" },
    asker
  );
  await answerAsk(answeredAsk.id, {
    expected_edited_at: null,
    selected: ["Left"],
    text: "The left one.",
  });
  const resolved = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote }, options, question: "Should the mirror retry?" },
    asker
  );
  await resolveAsk(resolved.id, { kind: "resolved", reason: "Decided elsewhere." });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // Every byline says 45 minutes, in the form its place draws.
    await page.clock.setFixedTime(Date.now() + ASKED_BEFORE_MS);
    const openFacts = {
      ask: open,
      asker: "Planner",
      issue,
      state: "open",
      urgency: "med",
    } as const;
    const phoneBar = hasReadingPane(page)
      ? undefined
      : readingView(page).locator("[data-inbox-reading-bar]");
    const expectOpen = async (card: Locator, owner?: Locator) => {
      await expectFrameFacts(card, openFacts, owner);
      await expect(card.locator("[data-ask-about] blockquote")).toHaveText(quote);
      await expectOpenOptions(card, open.id, labels);
    };

    // Open the exact ask from the Inbox list and from the drawer's own list.
    await page.goto("/");
    await expectOpen(await askCard(page, open.id), phoneBar);
    await page.goto(`/issues/${issue.key}`);
    await peekTrigger(page).click();
    const row = await openDrawerRow(page, open.id);
    await expectOpen(row.locator(`[data-ask-card="${open.id}"]`));
    await page.keyboard.press("Escape");

    // In Conversation the outer card owns the head; the inner record owns the settled options.
    await page.goto(`/issues/${issue.key}/conversation`);
    const conversation = page.locator("#issue-conversation-panel");
    await expectOpen(conversation.locator(`[data-ask-card="${open.id}"]`));
    for (const [state, ask, chosen] of [
      ["answered", answeredAsk, "Left"],
      ["resolved", resolved, undefined],
    ] as const) {
      const frame = conversation.locator(`[data-ask-card="${ask.id}"]`);
      await expectFrameFacts(frame, { ...openFacts, ask, state });
      const record = frame.locator(`[data-ask-record="${ask.id}"]`);
      await expect(record.locator("[data-ask-about] blockquote")).toHaveText(quote);
      await expectRecordedOptions(record, labels, chosen);
    }
  } finally {
    await alice.close();
  }
});

test("a decision block draws the same header fields as the ask's other places, without its anchor @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: 'Intro.\n\n:::ask{#decide urgency="high" multiple="false" state="open"}\nWhich way?\n\n- Left\n- Right\n:::\n\n:::ask{#settle urgency="med" multiple="false" state="open"}\nShip it?\n\n- Ship\n- Hold\n:::\n',
    title: "Block header",
  });
  const blockAsk = await indexedBlockAsk(issue.key, "decide");
  const settled = await indexedBlockAsk(issue.key, "settle");
  await resolveAsk(settled.id, { kind: "resolved", reason: "Settled elsewhere." }, { as: "agent" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.setFixedTime(Date.now() + ASKED_BEFORE_MS);
    await page.goto("/");
    const openFacts = {
      ask: blockAsk,
      asker: "alice",
      issue,
      state: "open",
      urgency: "high",
    } as const;
    const inboxCard = await askCard(page, blockAsk.id);
    await expectFrameFacts(
      inboxCard,
      openFacts,
      hasReadingPane(page) ? undefined : readingView(page).locator("[data-inbox-reading-bar]")
    );
    const inboxBlock = inboxCard.locator('[data-dispatch-ask-block="decide"]');
    await expect(inboxBlock).toContainText("Which way?");
    await expect(inboxBlock.locator("[data-ask-answer-form]")).toHaveCount(0);
    await expectOpenOptions(inboxCard, blockAsk.id, ["Left", "Right"]);

    // The document owns both blocks. Each has its own head, byline and exact set of options.
    await page.goto(`/issues/${issue.key}`);
    const issueHead = page.getByTestId("issue-header");
    await expect(issueHead).toContainText(issue.key);
    await expect(issueHead.getByRole("heading", { exact: true, name: issue.title })).toBeVisible();
    const editor = documentEditor(page);
    const block = editor.locator('[data-dispatch-ask-block="decide"]');
    const openCard = await expectHosted(block);
    await expectBlockFacts(block, openFacts);
    await expectOpenOptions(openCard, blockAsk.id, ["Left", "Right"]);
    const settledBlock = editor.locator('[data-dispatch-ask-block="settle"]');
    const settledCard = await expectHosted(settledBlock);
    await expectBlockFacts(settledBlock, {
      ...openFacts,
      ask: settled,
      state: "resolved",
      urgency: "med",
    });
    await expect(settledBlock.locator(`[data-ask-answer-form="${settled.id}"]`)).toHaveCount(0);
    await expectRecordedOptions(settledCard, ["Ship", "Hold"]);
  } finally {
    await alice.close();
  }
});

test("a session picked in an Inbox ask's answer area goes out on Ask back, and an answer keeps it as a link @phone", async ({
  browser,
}) => {
  const { ask, issue } = await seedOpenAsk();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const comments = postedComments(page, issue.key);
    const answers = watchWrites(page, "POST", `/api/v1/asks/${ask.id}/answer`);
    await page.goto("/");
    const card = await askCard(page, ask.id);
    const field = card.getByLabel("Your answer");
    await pickPlanner(field, "Ask ");

    // Ask back posts it as a comment that names the session, and the session gets it.
    await sendAskBack(card);
    await expect
      .poll(() => comments.map((write) => write.input))
      .toEqual([{ ask_id: ask.id, body: `Ask ${plannerMention}` }]);
    await expect
      .poll(() => getSentMessages())
      .toMatchObject([{ target_session: planner.session_id }]);
    await expect(field).toHaveValue("");

    // Answer sends a draft that names the session, with the reference in the answer's text.
    await pickPlanner(field, "Over to ");
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(() => answers.map((write) => write.input))
      .toEqual([{ expected_edited_at: null, selected: [], text: `Over to ${plannerMention}` }]);

    // The recorded answer reads the session as a link to it.
    await gotoOnceAnswerSettles(page, ask.id, `/issues/${issue.key}/conversation`);
    const answered = page.locator("#issue-conversation-panel").getByTestId(`ask-${ask.id}`);
    const link = answered.locator(`a[data-dispatch-ref="dispatch://agent/${planner.session_id}"]`);
    await expect(link).toHaveText("@Planner");
    await expect(link).toHaveAttribute("href", `/agents/${planner.session_id}/live`);
  } finally {
    await alice.close();
  }
});

test("a decision block's answer area picks a session the same way and asks back with it @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: 'Intro.\n\n:::ask{#decide urgency="med" multiple="false" state="open"}\nWhich way?\n\n- Left\n- Right\n:::\n',
    title: "Block answer area",
  });
  const blockAsk = await indexedBlockAsk(issue.key, "decide");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const comments = postedComments(page, issue.key);
    await page.goto(`/issues/${issue.key}`);
    const block = documentEditor(page).locator('[data-dispatch-ask-block="decide"]');
    const card = await expectHosted(block);
    // The answer box stands in place under the options, named for the question back it holds
    // while none is picked.
    const field = card.getByLabel("Ask a question back");
    await pickPlanner(field, "Ask ");

    await sendAskBack(card);
    await expect
      .poll(() => comments.map((write) => write.input))
      .toEqual([{ ask_id: blockAsk.id, body: `Ask ${plannerMention}` }]);
    await expect
      .poll(() => getSentMessages())
      .toMatchObject([{ target_session: planner.session_id }]);
  } finally {
    await alice.close();
  }
});

test("the Conversation tab's copy of an ask, and the reply box under an answered ask, send a picked session @phone", async ({
  browser,
}) => {
  const { ask, issue } = await seedOpenAsk();
  const decided = await createAsk(issue.key, { question: "Which mirror?" }, asker);
  await answerAsk(decided.id, { expected_edited_at: null, selected: [], text: "The left one." });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const comments = postedComments(page, issue.key);
    await page.goto(`/issues/${issue.key}/conversation`);
    const conversation = page.locator("#issue-conversation-panel");

    // The open ask's own card in the timeline: the compact variant, whose answer area stands in
    // place under its options.
    const openCard = conversation.getByTestId(`ask-${ask.id}`);
    await pickPlanner(openCard.getByLabel("Your answer"), "Ask ");
    await sendAskBack(openCard);
    await expect
      .poll(() => comments.map((write) => write.input))
      .toEqual([{ ask_id: ask.id, body: `Ask ${plannerMention}` }]);

    // The reply box under the answered ask, behind its own Write a reply control. An answered
    // ask's card is its record, and the thread with that control is the turn's, beside it.
    const answeredTurn = conversationTurn(page, decided.id);
    await answeredTurn.getByRole("button", { name: "Write a reply" }).click();
    await pickPlanner(answeredTurn.getByLabel("Reply"), "Over to ");
    await answeredTurn.getByRole("button", { exact: true, name: "Reply" }).click();
    await expect.poll(() => comments.map((write) => write.input)).toHaveLength(2);
    expect(comments[1]?.input).toEqual({
      ask_id: decided.id,
      body: `Over to ${plannerMention}`,
    });
    await expect
      .poll(() => getSentMessages())
      .toMatchObject([
        { target_session: planner.session_id },
        { target_session: planner.session_id },
      ]);
  } finally {
    await alice.close();
  }
});

test("an ask draft keeps its picked mention when its box closes and opens again @phone", async ({
  browser,
}) => {
  const { issue } = await seedOpenAsk();
  const decided = await createAsk(issue.key, { question: "Which mirror?" }, asker);
  await answerAsk(decided.id, { expected_edited_at: null, selected: [], text: "The left one." });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const comments = postedComments(page, issue.key);
    await page.goto(`/issues/${issue.key}/conversation`);
    const turn = conversationTurn(page, decided.id);
    const open = turn.getByRole("button", { name: "Write a reply" });
    await open.click();
    await pickPlanner(turn.getByLabel("Reply"), "Over to ");

    // The box closes with its disclosure. The draft keeps the reference, so the reply still
    // reaches the session chosen before the box closed.
    await open.click();
    await expect(turn.getByLabel("Reply")).toHaveCount(0);
    await open.click();
    await expect(turn.getByLabel("Reply")).toHaveValue(`Over to ${plannerMention}`);
    await expect(turn.getByRole("list", { name: "Mention targets" })).toContainText(PLANNER_TARGET);
    await turn.getByRole("button", { exact: true, name: "Reply" }).click();
    await expect
      .poll(() => comments.map((write) => write.input))
      .toEqual([{ ask_id: decided.id, body: `Over to ${plannerMention}` }]);
    await expect
      .poll(() => getSentMessages())
      .toMatchObject([{ target_session: planner.session_id }]);
  } finally {
    await alice.close();
  }
});

test("Answer, Ask back and Reply refuse an empty ask box in place, sending nothing @phone", async ({
  browser,
}) => {
  const { ask, issue } = await seedOpenAsk();
  const decided = await createAsk(issue.key, { question: "Which mirror?" }, asker);
  await answerAsk(decided.id, { expected_edited_at: null, selected: [], text: "The left one." });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const comments = postedComments(page, issue.key);
    const answers = watchWrites(page, "POST", `/api/v1/asks/${ask.id}/answer`);
    // Each refused press's half second is spent on the page's clock at once (`spendPageClock`):
    // installed before the page's first load, so every timer the page sets is the clock's.
    await page.clock.install();
    await page.goto("/");
    const card = await askCard(page, ask.id);
    const expectRefused = async (button: Locator, reason: string) => {
      // A refused button keeps its place in the tab order, so the reader can reach and hold it;
      // pressing it anyway does nothing. The press is read after it as well as the reach before
      // it: a forced press lands on whatever the page leaves at that point, and the Reply half
      // of this row found its own press reaching another control's refused Send, so each press
      // here says where it landed - a refused button that keeps the focus is the button pressed.
      await button.focus();
      await expect(button).toBeFocused();
      await expect(button).toBeDisabled();
      await expect(button).toHaveAttribute("title", reason);
      await expect(button).toHaveAccessibleDescription(reason);
      // Before the press the reason is the button's description alone, drawn by nothing on the
      // screen; the press is what the line under the box answers.
      await expect(card.getByText(reason, { exact: true })).toHaveClass(/\bsr-only\b/);
      await button.scrollIntoViewIfNeeded();
      await button.click({ force: true });
      await expect(button).toBeFocused();
      await expect(card.getByText(reason, { exact: true })).toBeVisible();
      await expect(card.getByText(reason, { exact: true })).not.toHaveClass(/\bsr-only\b/);
      await expect(button).toHaveAccessibleDescription(reason);
    };
    await expectRefused(
      card.getByRole("button", { exact: true, name: "Answer" }),
      EMPTY_ANSWER_REFUSAL
    );
    // The menu's Ask back refuses the same empty box, and its press sends nothing.
    await card.locator("[data-ask-menu-button]").click();
    const askBackItem = page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]');
    await expect(askBackItem).toHaveAttribute("aria-disabled", "true");
    await expect(askBackItem).toHaveAccessibleDescription(EMPTY_DRAFT_REFUSAL);
    // A refused item keeps the focus and its menu on both Enter and a pointer press. Playwright
    // treats aria-disabled as disabled, so force the pointer press to exercise its handler.
    await askBackItem.focus();
    await expect(askBackItem).toBeFocused();
    await askBackItem.press("Enter");
    await expect(askBackItem).toBeFocused();
    await askBackItem.click({ force: true });
    await expect(askBackItem).toBeFocused();
    await expect(page.locator("[data-ask-menu]")).toBeVisible();
    await page.keyboard.press("Escape");
    // Nothing being sent cannot be awaited: half a second of the page's clock is the window either
    // press would have reached the server in, and every write this row makes lands well inside
    // it. The round trip after it has every request the page sent by then read.
    await spendPageClock(
      page,
      500,
      () => JSON.stringify({ answers, comments }),
      JSON.stringify({ answers: [], comments: [] }),
      "a refused Answer or Ask back sent a write"
    );
    expect(answers).toEqual([]);
    expect(comments).toEqual([]);

    await expect(card.locator("[data-ask-action]")).toHaveText("Answer");
    // And the same card, given words, answers: `answers` is the list this page's answers land
    // in, so its empty read above is Answer's refusal and not a watch on an address the page
    // never posts to. The answer is waited for as well as its request, so the page below loads
    // with no write of this one's still out; it posts no comment, so `comments` reads on as it
    // did.
    const field = card.getByLabel("Your answer");
    await field.fill("Ship it.");
    const landed = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/asks/${ask.id}/answer`
    );
    await field.press("ControlOrMeta+Enter");
    await expect
      .poll(() => answers.map((write) => write.input))
      .toEqual([{ expected_edited_at: null, selected: [], text: "Ship it." }]);
    await landed;

    await gotoOnceAnswerSettles(page, ask.id, `/issues/${issue.key}/conversation`);
    const turn = conversationTurn(page, decided.id);
    await turn.getByRole("button", { name: "Write a reply" }).click();
    const reply = turn.getByRole("button", { exact: true, name: "Reply" });
    await reply.focus();
    await expect(reply).toBeFocused();
    await expect(reply).toBeDisabled();
    await expect(reply).toHaveAttribute("title", EMPTY_DRAFT_REFUSAL);
    await expect(reply).toHaveAccessibleDescription(EMPTY_DRAFT_REFUSAL);
    await expect(turn.getByText(EMPTY_DRAFT_REFUSAL, { exact: true })).toHaveClass(/\bsr-only\b/);
    // The press is made where the button is the thing under it. On a phone the conversation's
    // own composer is pinned to the bottom of the screen, and the turn's Reply button lies
    // under it where the page leaves it: a forced press at that point reaches the composer's
    // own refused `Send` - which is where the focus then went, and why nothing below could be
    // read of Reply at all. A refused button takes no unforced press to wait for either
    // (`aria-disabled` is Playwright's "not enabled"), so the scroll is what makes the press
    // the reader's.
    await reply.evaluate((button) => {
      button.scrollIntoView({ block: "center" });
    });
    await reply.click({ force: true });
    // And the press left the focus where it was: what c-a1 asks of a refused Reply is that the
    // reader keeps it with its reason, and a focus read only before the press says nothing
    // about what the press did with it.
    await expect(reply).toBeFocused();
    await expect(turn.getByText(EMPTY_DRAFT_REFUSAL, { exact: true })).toBeVisible();
    await expect(turn.getByText(EMPTY_DRAFT_REFUSAL, { exact: true })).not.toHaveClass(
      /\bsr-only\b/
    );
    await expect(reply).toHaveAccessibleDescription(EMPTY_DRAFT_REFUSAL);
    await turn.getByLabel("Reply").press("ControlOrMeta+Enter");
    // Nothing being sent cannot be awaited: half a second of the page's clock is the window a
    // press that was going to post this reply would have posted it in. The round trip after it
    // has every request the page sent by then read.
    await spendPageClock(
      page,
      500,
      () => JSON.stringify(comments),
      JSON.stringify([]),
      "a refused Reply sent a write"
    );
    expect(comments).toEqual([]);

    // And the box, given words, posts its reply: `comments` is the list this page's comments
    // land in, so both of its empty reads above are refusals - Ask back's and Reply's - and not
    // a watch on an address the page never posts to.
    await turn.getByLabel("Reply").fill("The right one.");
    await turn.getByLabel("Reply").press("ControlOrMeta+Enter");
    await expect
      .poll(() => comments.map((write) => write.input))
      .toEqual([{ ask_id: decided.id, body: "The right one." }]);
  } finally {
    await alice.close();
  }
});

test("a file pasted into an ask's answer box and into its reply box adds its line, and Ctrl+Enter sends", async ({
  browser,
}) => {
  const { ask, issue } = await seedOpenAsk();
  const decided = await createAsk(issue.key, { question: "Which mirror?" }, asker);
  await answerAsk(decided.id, { expected_edited_at: null, selected: [], text: "The left one." });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const comments = postedComments(page, issue.key);
    const answers = watchWrites(page, "POST", `/api/v1/asks/${ask.id}/answer`);
    await page.goto("/");
    const card = await askCard(page, ask.id);
    const field = card.getByLabel("Your answer");
    await field.fill("See");
    await pasteFile(field, "notes.md", "the notes");
    // A file that is no picture joins the draft as its plain reference (`uploadedFileText`).
    const line = `dispatch://${issue.key}/artifact/notes-md`;
    await expect(field).toHaveValue(`See ${line}`);
    await field.press("ControlOrMeta+Enter");
    await expect
      .poll(() => answers.map((write) => write.input))
      .toEqual([{ expected_edited_at: null, selected: [], text: `See ${line}` }]);

    await gotoOnceAnswerSettles(page, ask.id, `/issues/${issue.key}/conversation`);
    const turn = conversationTurn(page, decided.id);
    await turn.getByRole("button", { name: "Write a reply" }).click();
    const replyField = turn.getByLabel("Reply");
    await replyField.fill("And");
    await pasteFile(replyField, "notes.md", "the notes");
    const second = `dispatch://${issue.key}/artifact/notes-md`;
    await expect(replyField).toHaveValue(`And ${second}`);
    await replyField.press("ControlOrMeta+Enter");
    await expect
      .poll(() => comments.map((write) => write.input))
      .toEqual([{ ask_id: decided.id, body: `And ${second}` }]);
  } finally {
    await alice.close();
  }
});

test("the open picker owns the arrows and Enter inside an Inbox ask card @phone", async ({
  browser,
}) => {
  const { ask } = await seedOpenAsk();
  await setLiveSessions([
    planner,
    {
      ...planner,
      last_seen: planner.last_seen - 1,
      session_id: sessionIds.tester,
      title: "Planning assistant",
    },
  ]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const card = await askCard(page, ask.id);
    const field = card.getByLabel("Your answer");
    const list = await openRefPicker(field, "@plan");
    const option = list.getByRole("option", { name: /^Planner\b/ });
    const next = list.getByRole("option", { name: /^Planning assistant\b/ });
    await expect(next).toBeVisible();
    // The shared picker highlights its first row on open. Both arrows move its highlight
    // without moving the Inbox's selection or the field's focus.
    await expect(option).toHaveAttribute("aria-selected", "true");
    await field.press("ArrowDown");
    await expect(next).toHaveAttribute("aria-selected", "true");
    await expect(field).toBeFocused();
    await field.press("ArrowUp");
    await expect(option).toHaveAttribute("aria-selected", "true");
    await expect(field).toBeFocused();
    await field.press("Enter");
    await expect(field).toHaveValue(plannerMention);
    await expect(list).toHaveCount(0);
    await expect(field).toBeFocused();
    // Nor did the arrows or the Enter move the Inbox: beside the reading column the question's
    // row is still on the screen and the one selected, and below the column's width, where the
    // Inbox reads the open row in place of the list, the reading view still reads
    // this question.
    if (hasReadingPane(page)) {
      await expect(inboxRow(page, ask.id)).toBeVisible();
      await expect(inboxRow(page, ask.id)).toHaveAttribute("data-inbox-selected", "true");
    } else {
      await expect(readingView(page)).toBeVisible();
      await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", ask.id);
    }
  } finally {
    await alice.close();
  }
});

test("an ask reply in the Inbox copies its own dispatch:// reference @phone", async ({
  browser,
}) => {
  const { ask, issue } = await seedOpenAsk();
  const posted = await createComment(
    issue.key,
    { ask_id: ask.id, body: "Which environment?" },
    asker
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const copied = await recordClipboard(page);
    await page.goto("/");
    const card = await askCard(page, ask.id);
    const reply = card.getByTestId(`thread-${ask.id}`).locator("li[data-reply]").first();
    await expect(reply).toContainText("Which environment?");
    await reply.getByRole("button", { name: /^Copy reference/ }).click();
    expect(await copied()).toEqual([`dispatch://${issue.key}/comment/${posted.id}`]);
  } finally {
    await alice.close();
  }
});
