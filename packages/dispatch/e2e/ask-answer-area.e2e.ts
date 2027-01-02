/** @stack real
 *  Answer, an ask's Reply and a thread's Reply are writes the rows re-read, the picked session's message is read
 *  back from the fake Envoy, and the decision-block rows answer inside the live document. */
import { expect, type Locator, type Page, test } from "@playwright/test";

import { type RelativeTimeForm, relativeTimeLabel } from "../web/src/components/list/relative-time";
import { type FakeSession, getSentMessages, plannerMention, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  getAsk,
  requestApproval,
  resolveAsk,
} from "./api";
import { expectHosted } from "./ask-blocks-rows";
import { sendAskReply } from "./ask-card";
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
import { drawer, peekTrigger } from "./inbox-drawer";
import { askCard, inboxRow, readingView } from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { asSession } from "./inbox-threads";
import { viewPanel } from "./issue-views";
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

const EMPTY_ANSWER_REFUSAL = "Write your answer first.";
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
    const conversation = viewPanel(page, "Conversation");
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

test("a session picked in an Inbox ask's answer area goes out on Reply, and an answer keeps it as a link @phone", async ({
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
    const field = card.getByLabel("Reply or answer");
    await pickPlanner(field, "Ask ");

    await sendAskReply(card);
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
    const answered = viewPanel(page, "Conversation").getByTestId(`ask-${ask.id}`);
    const link = answered.locator(`a[data-dispatch-ref="dispatch://agent/${planner.session_id}"]`);
    await expect(link).toHaveText("@Planner");
    await expect(link).toHaveAttribute("href", `/agents/${planner.session_id}/live`);
  } finally {
    await alice.close();
  }
});

test("a decision block's answer area picks a session the same way and replies with it @phone", async ({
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
    const field = card.getByLabel("Reply or answer");
    await pickPlanner(field, "Ask ");

    await sendAskReply(card);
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
      field: viewPanel(page, "Conversation")
        .getByTestId(`ask-${askId}`)
        .getByLabel("Reply or answer"),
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
    const conversation = viewPanel(page, "Conversation");

    const openCard = conversation.getByTestId(`ask-${ask.id}`);
    await pickPlanner(openCard.getByLabel("Reply or answer"), "Ask ");
    await sendAskReply(openCard);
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

test("Answer, an ask's Reply and a thread's Reply refuse an empty box in place, sending nothing @phone", async ({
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
    await expectRefused(card.locator("[data-ask-reply]"), EMPTY_DRAFT_REFUSAL);
    await spendPageClock(
      page,
      500,
      () => JSON.stringify({ answers, comments }),
      JSON.stringify({ answers: [], comments: [] }),
      "a refused Answer or Reply sent a write"
    );
    expect(answers).toEqual([]);
    expect(comments).toEqual([]);

    await expect(card.locator("[data-ask-action]")).toHaveText("Answer");
    const field = card.getByLabel("Reply or answer");
    await field.fill("Ship it.");
    const landed = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/asks/${ask.id}/answer`
    );
    await field.press("ControlOrMeta+Shift+Enter");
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
    const field = card.getByLabel("Reply or answer");
    await field.fill("See");
    await pasteFile(field, "notes.md", "the notes");
    const line = `dispatch://${issue.key}/artifact/notes-md`;
    await expect(field).toHaveValue(`See ${line}`);
    await field.press("ControlOrMeta+Enter");
    await expect
      .poll(() => comments.map((write) => write.input))
      .toEqual([{ ask_id: ask.id, body: `See ${line}` }]);
    expect(answers).toEqual([]);

    await expect.poll(() => keptWrites(page), { message: "a write the page shows is out" }).toBe(0);
    await page.goto(`/issues/${issue.key}/conversation`);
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
      .toEqual([
        { ask_id: ask.id, body: `See ${line}` },
        { ask_id: decided.id, body: `And ${second}` },
      ]);
    expect(answers).toEqual([]);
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
    const field = card.getByLabel("Reply or answer");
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

const NESTED_DECISIONS =
  'Intro, with [a link](https://example.test/intro).\n\n:::ask{#outer urgency="high" multiple="false" state="open"}\nWhich way?\n\n- Left\n- Right\n:::\n\n:::ask{#inner urgency="high" multiple="false" state="open"}\nWhich mirror?\n\n- North\n- South\n:::\n';

async function heldCard(page: Page): Promise<string | null> {
  return page.evaluate(
    () => document.activeElement?.closest("[data-ask-card]")?.getAttribute("data-ask-card") ?? null
  );
}

async function ownText(card: Locator): Promise<string> {
  return card.evaluate((element) => {
    const copy = element.cloneNode(true) as HTMLElement;
    for (const documents of copy.querySelectorAll("[data-ask-documents]")) documents.remove();
    return copy.textContent ?? "";
  });
}

async function openWithOuterPicked(
  open: () => Promise<Locator>,
  ids: { inner: string; outer: string },
  where: string
): Promise<{ inner: Locator; outer: Locator; outerOption: Locator }> {
  const outer = await open();
  const inner = outer.locator(`[data-ask-documents] [data-ask-card="${ids.inner}"]`);
  await expect(
    inner,
    `${where}: the other decision's card in the opened one's document`
  ).toBeVisible({ timeout: 30_000 });
  const outerOption = outer
    .locator("[data-ask-option]:not([data-ask-documents] [data-ask-option])")
    .first();
  if (!(await outerOption.isChecked())) await outerOption.check();
  await expect(
    outerOption,
    `${where}: the opened decision holds a pick it could send`
  ).toBeChecked();
  return { inner, outer, outerOption };
}

async function pressInDocument(
  page: Page,
  documents: Locator,
  where: string,
  covers: readonly string[]
): Promise<void> {
  const controls = await documents.evaluate((box) =>
    [...box.querySelectorAll<HTMLElement>("a[href], button, select, [tabindex]")]
      .filter(
        (element) => element.closest("[data-ask-card]")?.closest("[data-ask-documents]") !== box
      )
      .filter((element) => !element.isContentEditable && element.checkVisibility())
      .map((element, index) => {
        element.setAttribute("data-e2e-control", String(index));
        return element.getAttribute("aria-label") ?? element.textContent?.trim().slice(0, 40) ?? "";
      })
  );
  console.log(
    `${where}: shown controls in the document outside any question: ${controls.join(" | ")}`
  );
  expect(controls.length, `${where}: the document shows a control to press in`).toBeGreaterThan(0);
  expect(controls, `${where}: the document's shown controls`).toEqual(
    expect.arrayContaining([...covers])
  );
  for (const [index, name] of controls.entries()) {
    const control = documents.locator(`[data-e2e-control="${index}"]`);
    await control.focus();
    await expect(control, `${where}: ${name} holds the focus as Ctrl+Enter goes`).toBeFocused();
    await page.keyboard.press("ControlOrMeta+Enter");
  }
}

async function seedNestedDecisions(): Promise<{ inner: string; outer: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: NESTED_DECISIONS,
    title: "Nested decisions",
  });
  const outer = await indexedBlockAsk(issue.key, "outer");
  const inner = await indexedBlockAsk(issue.key, "inner");
  return { inner: inner.id, outer: outer.id };
}

async function stateOf(id: string): Promise<string> {
  return (await getAsk(id)).ask.state;
}

function openedFresh(page: Page, id: string): () => Promise<Locator> {
  return async () => {
    await page.goto(inboxAt(id));
    return askCard(page, id);
  };
}

async function sendFromOwnBox(
  page: Page,
  outer: Locator,
  id: string,
  where: string
): Promise<void> {
  const words = "Left, for the mirror.";
  const box = outer
    .locator("[data-ask-answer]:not([data-ask-documents] [data-ask-answer])")
    .first();
  await box.fill(words);
  await page.keyboard.press("ControlOrMeta+Enter");
  await expect
    .poll(
      async () => {
        const read = await getAsk(id);
        return { last: (read.replies ?? []).at(-1)?.body, state: read.ask.state };
      },
      { message: `${where}: the check sees Ctrl+Enter send the opened decision's words as a reply` }
    )
    .toEqual({ last: words, state: "open" });
  await expect(box, `${where}: the reply that landed empties the box`).toHaveValue("");
  await expect(
    box
      .locator("xpath=ancestor::*[@data-ask-card][1]")
      .locator("[data-ask-action]:not([data-ask-documents] [data-ask-action])"),
    `${where}: Answer, held busy in the second after the reply lands, takes a press again`
  ).not.toHaveAttribute("aria-busy");
  await box.focus();
  await page.keyboard.press("ControlOrMeta+Shift+Enter");
  await expect
    .poll(() => stateOf(id), {
      message: `${where}: the check sees Ctrl+Shift+Enter send the opened decision's answer`,
    })
    .toBe("answered");
}

// SLOW(>=2s): two decision blocks indexed out of a live document, opened in the Inbox and in the drawer.
test("Enter, Ctrl+Enter, Ctrl+Shift+Enter and a digit in a decision drawn in another decision's document act on that decision alone @phone", async ({
  browser,
}) => {
  const ids = await seedNestedDecisions();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const where = hasReadingPane(page) ? "the reading pane" : "the reading view";
    const { inner, outer, outerOption } = await openWithOuterPicked(
      openedFresh(page, ids.outer),
      ids,
      where
    );
    const innerOption = inner.locator("[data-ask-option]").first();
    const before = await ownText(outer);
    await innerOption.focus();
    await page.keyboard.press("Enter");
    expect(await heldCard(page), `${where}: Enter on the other decision's option`).toBe(ids.inner);
    await innerOption.focus();
    await page.keyboard.press("ControlOrMeta+Enter");
    await innerOption.focus();
    await page.keyboard.press("ControlOrMeta+Shift+Enter");
    await innerOption.focus();
    await page.keyboard.press("2");
    await expect(
      inner.locator("[data-ask-option]").nth(1),
      `${where}: 2 picks in the focused question`
    ).toBeChecked();
    await expect(outerOption, `${where}: the opened decision keeps its own pick`).toBeChecked();
    await pressInDocument(page, outer.locator("[data-ask-documents]"), where, ["a link"]);
    await page.waitForTimeout(1000);
    expect(await stateOf(ids.outer), `${where}: the opened decision is not sent`).toBe("open");
    expect(await ownText(outer), `${where}: the opened decision's own card is unchanged`).toBe(
      before
    );
    const drawnPage = await alice.newPage();
    await drawnPage.goto("/agents");
    await peekTrigger(drawnPage).click();
    const drawnCard = drawer(drawnPage).getByTestId(`ask-${ids.outer}`);
    await expect(drawnCard).toBeVisible();
    await expect(
      drawnCard.locator("[data-ask-documents] [data-ask-card]"),
      "the drawer's decision card draws no document, so no question in one"
    ).toHaveCount(0);
    await page.bringToFront();
    await sendFromOwnBox(page, outer, ids.outer, where);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two decision blocks indexed out of a live document, the Inbox opened afresh for each letter.
test("r, a, b and n in a decision drawn in another decision's document act on that decision alone @phone", async ({
  browser,
}) => {
  const ids = await seedNestedDecisions();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const where = hasReadingPane(page) ? "the reading pane" : "the reading view";
    const open = openedFresh(page, ids.outer);
    for (const letter of ["r", "a", "b", "n"]) {
      const drawn = await openWithOuterPicked(open, ids, `${where}, ${letter}`);
      const shown = await ownText(drawn.outer);
      await drawn.inner.locator("[data-ask-option]").first().focus();
      await page.keyboard.press(letter);
      expect(await heldCard(page), `${where}: ${letter} on the other decision's option`).not.toBe(
        ids.outer
      );
      await page.waitForTimeout(1000);
      expect(
        await stateOf(ids.outer),
        `${where}: ${letter} sends no answer to the opened decision`
      ).toBe("open");
      expect(
        await ownText(drawn.outer),
        `${where}: ${letter} leaves the opened decision's card`
      ).toBe(shown);
    }
    const control = await openWithOuterPicked(open, ids, `${where}, control`);
    await sendFromOwnBox(page, control.outer, ids.outer, where);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an approval request opened on a stored document version, whose document draws its own controls.
test("Ctrl+Enter on a control of an approval request's document leaves the request open @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The plan, with [a link](https://example.test/plan).",
    title: "Approval keys",
  });
  const askId = (await requestApproval(issue.primary_artifact_id, {}, asker)).ask?.id;
  if (askId === undefined) throw new Error("the approval request opened no ask");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const where = hasReadingPane(page) ? "the reading pane" : "the reading view";
    const card = await openedFresh(page, askId)();
    const documents = card.locator("[data-ask-documents]");
    await expect(documents.getByRole("link", { name: "a link" })).toBeVisible({ timeout: 30_000 });
    await card.getByRole("button", { exact: true, name: "Request changes" }).first().click();
    const reason = card.getByRole("textbox", { name: "Reason (required)" });
    await reason.fill("Name the rollback step.");
    await pressInDocument(page, documents, where, ["Version 1", "a link"]);
    await page.waitForTimeout(1000);
    expect(await stateOf(askId), `${where}: the request is not answered`).toBe("open");
    await expect(reason, `${where}: the reason stays unsent`).toHaveValue(
      "Name the rollback step."
    );
    await card.getByRole("button", { name: "Send request for changes" }).click();
    await expect
      .poll(() => stateOf(askId), { message: `${where}: the check sees the request answered` })
      .toBe("answered");
  } finally {
    await alice.close();
  }
});
