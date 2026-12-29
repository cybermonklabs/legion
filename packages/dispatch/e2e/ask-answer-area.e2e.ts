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
import { drawer } from "./inbox-drawer";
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

const asker = asSession(planner);

const EMPTY_ANSWER_REFUSAL = "Pick an option or write an answer.";
const EMPTY_DRAFT_REFUSAL = "Write something first.";

test.beforeEach(async () => {
  await resetDatabase();
  await setLiveSessions([planner]);
});

async function seedOpenAsk(question = "Which release path?") {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Answer area" });
  const ask = await createAsk(issue.key, { question }, asker);
  return { ask, issue };
}

async function pickPlanner(field: Locator, prefix: string): Promise<void> {
  await pickReference(field, `${prefix}@`, /^Planner\b/);
  await expect(field).toHaveValue(`${prefix}${plannerMention}`);
}

function postedComments(page: Page, issueKey: string): KeyedWrite<unknown>[] {
  return watchWrites(page, "POST", `/api/v1/issues/${issueKey}/comments`);
}

async function gotoOnceAnswerSettles(page: Page, askId: string, path: string): Promise<void> {
  await expect.poll(() => keptWrites(page), { message: "a write the page shows is out" }).toBe(0);
  await expect(page, "the Inbox is still on the answered row").not.toHaveURL(
    new RegExp(`[?&]item=${askId}(&|$)`)
  );
  await page.goto(path);
}

function conversationTurn(page: Page, askId: string): Locator {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li")
    .filter({ has: page.getByTestId(`ask-${askId}`) });
}

const ASKED_BEFORE_MS = 45 * 60_000;

async function headerFacts(place: Locator): Promise<Record<string, string | undefined>> {
  const drawnHeaders = place.locator("[data-ask-header]");
  await expect(drawnHeaders.first()).toBeAttached();
  await expect(
    drawnHeaders.locator('[data-agent-state="unknown"]'),
    "a session the header names is unknown until the page takes the agent registry's answer"
  ).toHaveCount(0);
  const { held, now, times } = await place.evaluate((node) => {
    const names = ["urgency", "asker", "at", "copy", "state"];
    const held: Record<string, string | undefined> = {};
    const headers = [...node.querySelectorAll<HTMLElement>("[data-ask-header]")];
    const joined = (values: readonly string[]) => {
      const distinct = [...new Set(values)];
      return distinct.length === 0 ? undefined : distinct.join(" ≠ ");
    };
    const shown = (element: Element) =>
      element.checkVisibility({ opacityProperty: true, visibilityProperty: true });
    for (const name of names) {
      held[name] = joined(
        headers
          .map((header) => header.dataset[`ask${name[0]?.toUpperCase()}${name.slice(1)}`])
          .filter((value) => value !== undefined)
      );
    }
    const labels = headers
      .flatMap((header) => [...header.querySelectorAll<HTMLElement>("[data-ask-state-label]")])
      .filter(shown)
      .map((label) => label.innerText.trim());
    held.label = labels.length === 0 ? undefined : labels.join(" + ");
    const times = headers.flatMap((header) => {
      const time = header.querySelector("time");
      if (header.dataset.askAt === undefined || time === null) return [];
      const drawn = [...time.querySelectorAll<HTMLElement>("[data-time-form]")].find(shown);
      return [
        { at: time.dateTime, short: drawn?.dataset.timeForm === "short", text: time.innerText },
      ];
    });
    held.time = joined(times.map((time) => time.at));
    const quote = node.querySelector("blockquote");
    held.anchor = quote?.textContent ?? undefined;
    return { held, now: Date.now(), times };
  });
  for (const { at, short, text } of times) {
    const form: RelativeTimeForm = short ? "short" : "long";
    expect
      .soft(text.trim(), `the time of ${at} says its ${form} form`)
      .toBe(relativeTimeLabel(new Date(at), now, form));
  }
  return held;
}

/** The same facts as `headerFacts`, read where the accepted Inbox card draws them: urgency, state
 *  and reference in its head, asker and time in the byline under it. Only this card's own head
 *  and byline count, not those of a card in its document. An open ask's head draws no state. */
async function cardFacts(card: Locator): Promise<Record<string, string | undefined>> {
  await expect(card.locator("[data-ask-card-head]").first()).toBeAttached();
  await expect(card.locator("[data-ask-byline]").first()).toBeAttached();
  await expect(
    card.locator('[data-ask-byline] [data-agent-state="unknown"]'),
    "a session the byline names is unknown until the page takes the agent registry's answer"
  ).toHaveCount(0);
  const { held, now, times } = await card.evaluate((node) => {
    const own = (selector: string) =>
      [...node.querySelectorAll<HTMLElement>(selector)].filter(
        (found) => found.closest("[data-ask-card]") === node
      );
    const shown = (element: Element) =>
      element.checkVisibility({ opacityProperty: true, visibilityProperty: true });
    const joined = (values: readonly (string | undefined)[]) => {
      const distinct = [...new Set(values.filter((value) => value !== undefined))];
      return distinct.length === 0 ? undefined : distinct.join(" ≠ ");
    };
    const heads = own("[data-ask-card-head]");
    const bylines = own("[data-ask-byline]");
    const within = (parts: readonly HTMLElement[], selector: string) =>
      parts.flatMap((part) => [...part.querySelectorAll<HTMLElement>(selector)]).filter(shown);
    const states = within(heads, "[data-ask-state]");
    const held: Record<string, string | undefined> = {
      asker: joined(within(bylines, "[data-byline-name]").map((name) => name.innerText.trim())),
      copy: joined(heads.map((head) => head.dataset.askCopy)),
      label: joined(states.map((state) => state.innerText.trim())),
      state: joined(states.map((state) => state.dataset.askState)),
      urgency: joined(
        within(heads, "[data-ask-head-urgency]").map((word) => word.dataset.askUrgency)
      ),
    };
    const times = bylines.flatMap((byline) => {
      const time = byline.querySelector<HTMLTimeElement>("[data-byline-time] time");
      if (time === null) return [];
      const drawn = [...time.querySelectorAll<HTMLElement>("[data-time-form]")].find(shown);
      return [
        { at: time.dateTime, short: drawn?.dataset.timeForm === "short", text: time.innerText },
      ];
    });
    held.at = joined(times.map((time) => time.at));
    held.time = held.at;
    held.anchor = node.querySelector("blockquote")?.textContent ?? undefined;
    return { held, now: Date.now(), times };
  });
  for (const { at, short, text } of times) {
    const form: RelativeTimeForm = short ? "short" : "long";
    expect
      .soft(text.trim(), `the time of ${at} says its ${form} form`)
      .toBe(relativeTimeLabel(new Date(at), now, form));
  }
  return held;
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
  const open = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote }, question: "Does a cold start replay the ledger?" },
    asker
  );
  const answeredAsk = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote }, question: "Which mirror keeps the budget?" },
    asker
  );
  await answerAsk(answeredAsk.id, {
    expected_edited_at: null,
    selected: [],
    text: "The left one.",
  });
  const resolved = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote }, question: "Should the mirror retry?" },
    asker
  );
  await resolveAsk(resolved.id, { kind: "resolved", reason: "Decided elsewhere." });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.setFixedTime(Date.now() + ASKED_BEFORE_MS);
    await page.goto("/");
    const inboxFacts = await cardFacts(await askCard(page, open.id));
    const shared = {
      anchor: quote,
      asker: "Planner",
      at: open.created_at,
      copy: `dispatch://${issue.key}/ask/${open.id}`,
      time: open.created_at,
      urgency: "med",
    };
    expect(inboxFacts, "the Inbox card's head and byline").toEqual({
      ...shared,
      label: undefined,
      state: undefined,
    });

    await page.goto(`/issues/${issue.key}`);
    await page
      .getByRole("button", { name: /^(Open inbox|Peek at the inbox)/ })
      .first()
      .click();
    const inbox = drawer(page);
    await expect(inbox.getByTestId(`ask-${open.id}`)).toBeVisible();
    expect(
      await cardFacts(inbox.getByTestId(`ask-${open.id}`)),
      "the Inbox drawer card's head and byline"
    ).toEqual(inboxFacts);
    await page.keyboard.press("Escape");

    await page.goto(`/issues/${issue.key}/conversation`);
    const conversation = page.locator("#issue-conversation-panel");
    expect(
      await headerFacts(conversation.getByTestId(`ask-${open.id}`)),
      "the Conversation tab's open card's header"
    ).toMatchObject({ ...shared, label: "Open", state: "open" });
    const answeredFacts = await headerFacts(conversation.getByTestId(`ask-${answeredAsk.id}`));
    expect(answeredFacts, "the Conversation tab's answered record's header").toMatchObject({
      anchor: quote,
      asker: "Planner",
      at: answeredAsk.created_at,
      copy: `dispatch://${issue.key}/ask/${answeredAsk.id}`,
      label: "Answered",
      state: "answered",
      time: answeredAsk.created_at,
      urgency: "med",
    });
    const resolvedFacts = await headerFacts(conversation.getByTestId(`ask-${resolved.id}`));
    expect(resolvedFacts, "the Conversation tab's resolved record's header").toMatchObject({
      anchor: quote,
      asker: "Planner",
      at: resolved.created_at,
      copy: `dispatch://${issue.key}/ask/${resolved.id}`,
      label: "Resolved",
      state: "resolved",
      time: resolved.created_at,
      urgency: "med",
    });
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
    const inboxFacts = await cardFacts(await askCard(page, blockAsk.id));
    const shared = {
      asker: "alice",
      at: blockAsk.created_at,
      copy: `dispatch://${issue.key}/ask/${blockAsk.id}`,
      time: blockAsk.created_at,
      urgency: "high",
    };
    expect(inboxFacts, "the Inbox card's head and byline").toEqual({
      ...shared,
      anchor: undefined,
      label: undefined,
      state: undefined,
    });

    await page.goto(`/issues/${issue.key}`);
    const block = documentEditor(page).locator('[data-dispatch-ask-block="decide"]');
    await expectHosted(block);
    expect.soft(await headerFacts(block), "the open decision block's headers").toEqual({
      ...shared,
      anchor: undefined,
      label: "Open",
      state: "open",
    });
    const settledBlock = documentEditor(page).locator('[data-dispatch-ask-block="settle"]');
    await expectHosted(settledBlock);
    expect.soft(await headerFacts(settledBlock), "the resolved decision block's headers").toEqual({
      anchor: undefined,
      asker: "alice",
      at: settled.created_at,
      copy: `dispatch://${issue.key}/ask/${settled.id}`,
      label: "Resolved",
      state: "resolved",
      time: settled.created_at,
      urgency: "med",
    });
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

    await sendAskBack(card);
    await expect
      .poll(() => comments.map((write) => write.input))
      .toEqual([{ ask_id: ask.id, body: `Ask ${plannerMention}` }]);
    await expect
      .poll(() => getSentMessages())
      .toMatchObject([{ target_session: planner.session_id }]);
    await expect(field).toHaveValue("");

    await pickPlanner(field, "Over to ");
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(() => answers.map((write) => write.input))
      .toEqual([{ expected_edited_at: null, selected: [], text: `Over to ${plannerMention}` }]);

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

    const openCard = conversation.getByTestId(`ask-${ask.id}`);
    await pickPlanner(openCard.getByLabel("Your answer"), "Ask ");
    await sendAskBack(openCard);
    await expect
      .poll(() => comments.map((write) => write.input))
      .toEqual([{ ask_id: ask.id, body: `Ask ${plannerMention}` }]);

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
    await page.clock.install();
    await page.goto("/");
    const card = await askCard(page, ask.id);
    const expectRefused = async (button: Locator, reason: string) => {
      await button.focus();
      await expect(button).toBeFocused();
      await expect(button).toBeDisabled();
      await expect(button).toHaveAttribute("title", reason);
      await expect(button).toHaveAccessibleDescription(reason);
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
    await card.locator("[data-ask-menu-button]").click();
    const askBackItem = page.locator('[data-ask-menu] [data-ask-menu-item="ask-back"]');
    await expect(askBackItem).toHaveAttribute("aria-disabled", "true");
    await expect(askBackItem).toHaveAccessibleDescription(EMPTY_DRAFT_REFUSAL);
    await askBackItem.focus();
    await expect(askBackItem).toBeFocused();
    await askBackItem.press("Enter");
    await expect(askBackItem).toBeFocused();
    await askBackItem.click({ force: true });
    await expect(askBackItem).toBeFocused();
    await expect(page.locator("[data-ask-menu]")).toBeVisible();
    await page.keyboard.press("Escape");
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
    await reply.evaluate((button) => {
      button.scrollIntoView({ block: "center" });
    });
    await reply.click({ force: true });
    await expect(reply).toBeFocused();
    await expect(turn.getByText(EMPTY_DRAFT_REFUSAL, { exact: true })).toBeVisible();
    await expect(turn.getByText(EMPTY_DRAFT_REFUSAL, { exact: true })).not.toHaveClass(
      /\bsr-only\b/
    );
    await expect(reply).toHaveAccessibleDescription(EMPTY_DRAFT_REFUSAL);
    await turn.getByLabel("Reply").press("ControlOrMeta+Enter");
    await spendPageClock(
      page,
      500,
      () => JSON.stringify(comments),
      JSON.stringify([]),
      "a refused Reply sent a write"
    );
    expect(comments).toEqual([]);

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
