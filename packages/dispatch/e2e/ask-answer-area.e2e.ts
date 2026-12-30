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
import { setDefaultFont } from "./default-font";
import {
  barAction,
  composer,
  documentEditor,
  indexedBlockAsk,
  openSpec,
  selectEditorText,
} from "./editor";
import { drawer } from "./inbox-drawer";
import { askCard, inboxRow, readingView } from "./inbox-pane";
import { asSession } from "./inbox-threads";
import { type KeyedWrite, keptWrites, watchWrites } from "./keyed-writes";
import { hasReadingPane } from "./reading-pane";
import { hiddenParts, openFresh, openRefPicker, pickReference } from "./ref-picker";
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
    const inboxFacts = await headerFacts(await askCard(page, open.id));
    expect(inboxFacts, "the Inbox card's header").toMatchObject({
      anchor: quote,
      asker: "Planner",
      at: open.created_at,
      copy: `dispatch://${issue.key}/ask/${open.id}`,
      label: "Open",
      state: "open",
      time: open.created_at,
      urgency: "med",
    });

    await page.goto(`/issues/${issue.key}`);
    await page
      .getByRole("button", { name: /^(Open inbox|Peek at the inbox)/ })
      .first()
      .click();
    const inbox = drawer(page);
    await expect(inbox.getByTestId(`ask-${open.id}`)).toBeVisible();
    expect(
      await headerFacts(inbox.getByTestId(`ask-${open.id}`)),
      "the Inbox drawer card's header"
    ).toMatchObject(inboxFacts);
    await page.keyboard.press("Escape");

    await page.goto(`/issues/${issue.key}/conversation`);
    const conversation = page.locator("#issue-conversation-panel");
    expect(
      await headerFacts(conversation.getByTestId(`ask-${open.id}`)),
      "the Conversation tab's open card's header"
    ).toMatchObject(inboxFacts);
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
    const inboxFacts = await headerFacts(await askCard(page, blockAsk.id));
    expect(inboxFacts, "the Inbox card's header").toMatchObject({
      asker: "alice",
      at: blockAsk.created_at,
      copy: `dispatch://${issue.key}/ask/${blockAsk.id}`,
      label: "Open",
      state: "open",
      time: blockAsk.created_at,
      urgency: "high",
    });

    await page.goto(`/issues/${issue.key}`);
    const block = documentEditor(page).locator('[data-dispatch-ask-block="decide"]');
    await expectHosted(block);
    expect.soft(await headerFacts(block), "the open decision block's headers").toEqual({
      ...inboxFacts,
      anchor: undefined,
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

function referenceFields(page: Page, issueKey: string, askId: string) {
  return [
    {
      field: page
        .locator("#issue-conversation-panel")
        .getByTestId(`ask-${askId}`)
        .getByLabel("Your answer"),
      path: `/issues/${issueKey}/conversation`,
      where: "the answer box",
    },
    {
      field: page.getByTestId("agent-composer").locator("textarea"),
      path: `/agents/${planner.session_id}/live`,
      where: "an agent's composer",
    },
  ];
}

async function openPlannerRow(field: Locator) {
  const list = await openFresh(field, "Ask @");
  const row = list.getByRole("option", { name: /^Planner\b/ });
  const documents = row.getByRole("button", { exact: true, name: "Documents" });
  await expect(documents).toBeVisible();
  await row.scrollIntoViewIfNeeded();
  return { documents, list, row };
}

function drawnName(button: Locator): Promise<"a cut word" | "the sign" | "the word"> {
  return button.evaluate((node) => {
    const word = document.createTreeWalker(node, NodeFilter.SHOW_TEXT).nextNode();
    const sign = node.querySelector("svg");
    const letters = document.createRange();
    letters.selectNodeContents(word ?? node);
    const endsShown = (box: DOMRect | undefined, owner: Element | null | undefined) =>
      box === undefined || owner == null
        ? 0
        : [box.left + 1, box.right - 1].filter((x) =>
            owner.contains(document.elementFromPoint(x, box.top + box.height / 2))
          ).length;
    const wordEnds = endsShown(letters.getBoundingClientRect(), word?.parentElement);
    const signEnds = endsShown(sign?.getBoundingClientRect(), sign?.parentElement);
    if (wordEnds === 2 && signEnds === 0) return "the word";
    return wordEnds === 0 && signEnds === 2 ? "the sign" : "a cut word";
  });
}

// SLOW(>=2s): three pages are drawn at each of two font sizes, and the list of a writing box on each opened.
test("the list of references is whole, nothing covers it and the line being typed stays in the window at 320 px, with a font of 16 px and of 32 px, in an answer box, an agent's composer and a comment on a document", async ({
  browser,
}) => {
  await setLiveSessions([
    planner,
    ...["Ada", "Bea", "Cyd", "Dee", "Eve", "Fay"].map((title) => ({
      ...planner,
      session_id: `crew-${title.toLowerCase()}`,
      title,
    })),
  ]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The words of a comment.",
    title: "Large letters",
  });
  const ask = await createAsk(issue.key, { question: "Which release path?" }, asker);
  const alice = await asUser(browser, "alice", { viewport: { height: 700, width: 320 } });
  try {
    const page = await alice.newPage();
    const expectWhole = async (field: Locator, where: string) => {
      const list = await openFresh(field, "@");
      await expect(list.getByRole("option", { name: /^Fay\b/ }), where).toBeAttached();
      await expect(list, where).toBeInViewport({ ratio: 1 });
      await expect.poll(() => hiddenParts(list), { message: where }).toEqual([]);
      await expect
        .poll(() => field.evaluate((node) => node.getBoundingClientRect().top), { message: where })
        .toBeGreaterThan(-1);
      await field.fill("");
    };
    for (const font of [16, 32]) {
      await setDefaultFont(page, font);
      for (const { field, path, where } of referenceFields(page, issue.key, ask.id)) {
        await page.goto(path);
        await expectWhole(field, `${where}, ${font} px`);
      }
      await openSpec(page, issue.key, "The words of a comment.");
      await selectEditorText(page, "The words of a comment.");
      await barAction(page, "Comment");
      await expectWhole(
        composer(page).getByRole("textbox", { exact: true, name: "Comment" }),
        `a comment on a document, ${font} px`
      );
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two pages are drawn, and the list of each opened and pressed at three widths.
test("the middle of a session's row picks the session on a narrow screen, and Documents stands beside it as a whole word or a sign @phone", async ({
  browser,
  hasTouch,
}) => {
  const { ask, issue } = await seedOpenAsk();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const { field, path, where } of referenceFields(page, issue.key, ask.id)) {
      await page.goto(path);
      for (const width of [320, 375, 390]) {
        await page.setViewportSize({ height: 844, width });
        const { documents, row } = await openPlannerRow(field);
        const past = await row.evaluate((node) => {
          const box = node.getBoundingClientRect();
          const button = node.querySelector("button")?.getBoundingClientRect();
          return button === undefined ? Number.NaN : button.left - (box.left + box.width / 2);
        });
        const at = `${where}, ${width} px`;
        expect(
          Math.round(past),
          `${at}: a finger on the middle of the row reaches Documents`
        ).toBeGreaterThanOrEqual(20);
        expect(await drawnName(documents), at).not.toBe("a cut word");
        await (hasTouch ? row.tap() : row.click());
        await expect
          .poll(async () => (await field.inputValue()).trim(), { message: at })
          .toBe(`Ask ${plannerMention}`);
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two pages are drawn, and the list of each opened and pressed twice.
test("on a wide touch screen a finger just above or below Documents opens the documents of the session", async ({
  browser,
}) => {
  const { ask, issue } = await seedOpenAsk();
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  try {
    const page = await alice.newPage();
    for (const { field, path, where } of referenceFields(page, issue.key, ask.id)) {
      await page.goto(path);
      for (const off of [-21, 21]) {
        const at = `${where}, ${off} px from the middle of Documents`;
        const { documents, list } = await openPlannerRow(field);
        expect(await drawnName(documents), at).toBe("the word");
        const box = await documents.boundingBox();
        if (box === null) throw new Error(`${at}: Documents has no box`);
        expect(box.height / 2, `${at}: the press lands on the button's own box`).toBeLessThan(20);
        await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2 + off);
        await expect(list.getByTestId("ref-picker-no-parts"), at).toBeVisible();
        await expect(field, at).toHaveValue("Ask @");
      }
    }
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
