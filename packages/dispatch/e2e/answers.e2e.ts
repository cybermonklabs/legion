/** @stack real answers and answer changes written, then re-read on other surfaces */
import { DONE_WORDS } from "../web/src/features/inbox/done-words";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  editArtifact,
  getArtifactText,
  getAsk,
  getIssue,
  getIssueEvents,
  listMyAnswers,
} from "./api";
import { documentEditor, holdFirstRequest } from "./editor";
import { focusLabel } from "./focus";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { selectRow } from "./inbox-pane";
import { onBody } from "./keyboard-issue";
import { answeredReplyPreview } from "./reference-surfaces";
import { safariPress } from "./safari-press";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * The reader's answers and replies, which the Answered by you page lists and the Inbox's Done
 * holds too (the panels design, 6.3 to 6.7): one row for each ask the reader answered or replied
 * to, newest handled first, and, in the card an ask opens as in the reading column, the record of
 * every answer and reply of the reader's on it, with Change answer on the current one. `/answers`
 * opens the Answered by you page (`features/answers/AnswersPage.tsx`), `main`'s.
 */

const session = {
  actor: { id: "e2e-answers", kind: "session" as const },
  as: "agent" as const,
};
const shipOrHold = [{ label: "Ship" }, { label: "Hold" }];

/** Done's rows: here, where the reader dismissed no thread, one for each ask they answered or
 *  replied to, named by the ask's id. */
function doneRows(page: Page): Locator {
  return page.locator("[data-inbox-row]");
}

/** The ids of Done's rows, top to bottom. */
function doneRowIds(page: Page): Promise<string[]> {
  return doneRows(page).evaluateAll((rows) =>
    rows.map((row) => row.getAttribute("data-inbox-row") ?? "")
  );
}

/** The Answered by you page's rows, one for each answer or reply of the reader's. */
function answerRows(page: Page): Locator {
  return page.locator("[data-answer-row]");
}

/** The card an ask opens as in Done's reading column, which holds the reader's record of it. */
function doneCard(page: Page, askId: string): Locator {
  return page.locator(`[data-answer-card="${askId}"]`);
}

/** The entries of one kind in the record a card holds, newest first. */
function recordEntries(card: Locator, kind: "answer" | "reply"): Locator {
  return card.locator(`[data-done-entry="${kind}"]`);
}

/** The answered ask an item route selected on its document: the margin's decided card. */
async function expectSelectedMarginAsk(page: Page, id: string): Promise<void> {
  const sheet = page.getByTestId("margin-sheet");
  const item = sheet.locator(`[data-margin-item="${id}"]`);
  await expect(item).toHaveAttribute("aria-current", "true");
  await expect(item).toBeInViewport();
}

/** An unanchored ask's item route lands on its Conversation turn, focused. */
async function expectFocusedAskTurn(page: Page, id: string): Promise<void> {
  const turn = page.locator(`li[data-turn="ask:${id}"][aria-current="true"]`);
  await expect(turn).toBeVisible();
  await expect(turn).toBeInViewport();
}

// SLOW(>=2s): Seed 51 recorded answers through the server to cross the real page boundary.
test("Done's Show more keeps the focus while the next page of answers is read", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Paged answers" });
  const oldest = await createAsk(
    issue.key,
    { options: shipOrHold, question: "Oldest ask?" },
    session
  );
  await answerAsk(oldest.id, { expected_edited_at: null, selected: ["Ship"] });
  for (let index = 0; index < 50; index += 1) {
    const ask = await createAsk(
      issue.key,
      { options: shipOrHold, question: `Ship batch ${index}?` },
      session
    );
    await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
  }

  const { held } = await holdFirstRequest(
    page,
    /\/api\/v1\/me\/answers\?(?:[^#]*&)?offset=50(?:&|$)/u,
    {
      method: "GET",
    }
  );
  await page.goto("/?show=done");
  const older = doneRows(page).filter({ hasText: "Oldest ask?" });
  const more = page.locator('[data-inbox-show-more="answers"]');
  await expect(doneRows(page)).toHaveCount(50);
  await expect(older).toHaveCount(0);
  // Show more ends the list, in the tab order: back from it and forward again lands on it.
  await more.focus();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Tab");
  await expect(more).toHaveText("Show 50 more");
  await expect(more).toBeFocused();
  await page.keyboard.press("Enter");

  const read = await held;
  await expect(more).toHaveText("Loading…");
  await expect.poll(() => focusLabel(more, "Show more")).toBe("Show more");
  await expect(more).toHaveAttribute("aria-disabled", "true");
  await read.continue();
  await expect(doneRows(page)).toHaveCount(51);
  await expect(older).toHaveAttribute("data-inbox-row", oldest.id);
});

// SLOW(>=2s): Open the change form through a cold thread read after loading Done.
test("the record's Change answer puts the focus on the form it opens", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Changeable answer" });
  const ask = await createAsk(issue.key, { options: shipOrHold, question: "Ship it?" }, session);
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Hold"] });

  await page.goto("/?show=done");
  await expect(doneRows(page).filter({ hasText: "Ship it?" })).toHaveAttribute(
    "data-inbox-row",
    ask.id
  );
  await selectRow(page, ask.id);
  const card = doneCard(page, ask.id);
  const change = recordEntries(card, "answer").getByRole("button", {
    exact: true,
    name: "Change answer",
  });
  // The card stands as the answered ask, its form not open.
  await expect(card.getByRole("radio")).toHaveCount(0);
  // Change answer is in the tab order: back from it and forward again lands on it.
  await change.focus();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Tab");
  await expect(change).toBeFocused();
  await page.keyboard.press("Enter");

  const first = card.getByRole("radio", { name: "Ship", exact: true });
  await expect(card.getByRole("radio", { name: "Hold", exact: true })).toBeChecked();
  await expect.poll(() => focusLabel(first, "Ship")).toBe("Ship");
});

// The reader's own press of Change answer hands the focus to the form it opens, in every browser.
// Safari focuses no button a pointer press lands on: its press of Change answer walks up to the
// nearest element above it with a `tabindex`, the page's main element (`<main tabIndex={-1}>`),
// and focuses that. The press then takes Change answer away, and the card shows "Loading the ask"
// while the ask's thread is read. The main element holds the card, and the reader has not moved
// since the press, so that focus is the press's own, and the form takes it as the thread lands, as
// it takes the focus a keyboard press leaves on the body (the row above). The press is made as
// Safari makes it (`safariPress`), since Playwright's WebKit on Linux focuses a pressed button;
// the row below is the case the reader moved the focus and a live update took it away, where the
// body keeps it.
// `@webkit` for Safari's press, which the `webkit` project lists: the press is the row's own, so
// the row fails in every engine where the form takes only a focus on the body.
// SLOW(>=2s): a cold load of the Answers page, then the thread read held open while the focus
// Safari's press left is read, and let land.
test("a pointer press of Change answer, as Safari makes it, hands the focus to the form when its thread lands @webkit", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Changeable answer" });
  const ask = await createAsk(issue.key, { options: shipOrHold, question: "Ship it?" }, session);
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Hold"] });

  // Hold the thread read, as a slow server would, so the focus the press left is read while the
  // card is still loading.
  const { held } = await holdFirstRequest(
    page,
    new RegExp(`/api/v1/asks/${ask.id}(?:[?#]|$)`, "u"),
    { method: "GET" }
  );
  await page.goto("/answers");
  const row = answerRows(page).filter({ hasText: "Ship it?" });
  await expect(row).toHaveAttribute("data-answer-row", ask.id);
  const change = row.getByRole("button", { name: "Change answer", exact: true });
  const card = page.locator(`[data-answer-card="${ask.id}"]`);
  await expect(card).toHaveCount(0);
  await safariPress(change);

  const read = await held;
  await expect(card.getByRole("status", { name: "Loading the ask" })).toBeVisible();
  await expect(change, "the press left Change answer on the page").toHaveCount(0);
  await expect(
    page.getByTestId("main-content"),
    "Safari's press of Change answer left the focus off the page's main element"
  ).toBeFocused();

  await read.continue();
  const first = card.getByRole("radio", { name: "Ship", exact: true });
  await expect(card.getByRole("radio", { name: "Hold", exact: true })).toBeChecked();
  await expect
    .poll(
      () => focusLabel(first, "Ship"),
      "a pointer press of Change answer, as Safari makes it, left the focus off the form once its thread landed"
    )
    .toBe("Ship");
});

// The change form takes the focus as its thread lands only while the reader has not moved it
// since the press, so a focus on the page's body then says only that a control went, not who took
// it. Here the reader moves to another row's Change answer while the thread is loading, and that
// answer is then changed through the API with no act of theirs: its row reads "Changed since" and
// loses its Change answer, and the focus falls to the body, where the form opening leaves it,
// scrolling nothing. A form that took any focus on the body for one the press left there would
// pull the reader into its options. `@webkit` for Safari's press, which the `webkit` project lists,
// as the row above: the form takes the focus that press walks to, the page's main element, for the
// press's own, and this row shows, in WebKit too, that it takes none a live update left on the
// body.
// SLOW(>=2s): Two answered asks seeded through the server, a cold load of the Answers page, and a
// thread read held open across a change of the other answer, which the page reads through its
// live feed.
test("a change form whose thread lands after a live update took away the control the reader moved to leaves the focus on the body @webkit", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Changeable answers" });
  const opened = await createAsk(issue.key, { options: shipOrHold, question: "Ship it?" }, session);
  const other = await createAsk(issue.key, { options: shipOrHold, question: "Hold it?" }, session);
  await answerAsk(other.id, { expected_edited_at: null, selected: ["Hold"] });
  await answerAsk(opened.id, { expected_edited_at: null, selected: ["Hold"] });

  const { held } = await holdFirstRequest(
    page,
    new RegExp(`/api/v1/asks/${opened.id}(?:[?#]|$)`, "u"),
    { method: "GET" }
  );
  await page.goto("/answers");
  const openedRow = page.locator(`[data-answer-row="${opened.id}"]`);
  const otherRows = page.locator(`[data-answer-row="${other.id}"]`);
  await expect(openedRow).toContainText("Ship it?");
  await expect(otherRows).toHaveCount(1);
  await expect(otherRows).toContainText("Hold it?");
  const change = openedRow.getByRole("button", { name: "Change answer", exact: true });
  const otherChange = otherRows.getByRole("button", { name: "Change answer", exact: true });
  const card = page.locator(`[data-answer-card="${opened.id}"]`);
  await change.focus();
  await expect(change).toBeFocused();
  await page.keyboard.press("Enter");

  // The thread read is out, and the reader moves to the other row's Change answer.
  const read = await held;
  await expect(card.getByRole("status", { name: "Loading the ask" })).toBeVisible();
  await otherChange.focus();
  await expect(otherChange).toBeFocused();

  // That answer changes with no act of the reader's: its row reads as history and its Change
  // answer goes, which drops the focus to the body.
  const { ask: current } = await getAsk(other.id);
  await answerAsk(other.id, {
    expected_answer_at: current.answer?.at,
    expected_edited_at: current.edited_at,
    selected: ["Ship"],
  });
  const replaced = otherRows.filter({ hasText: "Changed since" });
  await expect(replaced, "the live update drew no replaced row").toHaveCount(1);
  await expect(replaced.getByRole("button", { name: "Change answer" })).toHaveCount(0);
  await expect
    .poll(() => onBody(page), "the Change answer went and the focus did not fall to the body")
    .toBe(true);
  const offsets = await scrollOffsets(page);
  const before = await offsets();

  await read.continue();
  // The form is drawn, which is when it decides whether to take the focus.
  await expect(card.getByRole("radio", { name: "Hold", exact: true })).toBeChecked();
  await expectStillOnBody(page, offsets, before, "the change form opened");
});

// SLOW(>=2s): Two people read Done in their own contexts, including a changed answer.
// @pr: Done opens every handled ask and changes the current answer in its record.
test("Done lists a person's answered and replied asks, opens each ask, and changes an answer in its record @pr", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const anchoredIssue = await createIssue({
    project: "CORE",
    spec: "Ship the release tonight.\n",
    title: "Release train",
  });
  const changedIssue = await createIssue({ project: "CORE", title: "Billing freeze" });
  const repliedIssue = await createIssue({ project: "CORE", title: "Build question" });
  const anchored = await createAsk(
    anchoredIssue.key,
    { anchor: { artifact: "spec", quote: "release" }, options: shipOrHold, question: "Ship it?" },
    session
  );
  const changed = await createAsk(
    changedIssue.key,
    { options: shipOrHold, question: "Freeze billing?" },
    session
  );
  const replied = await createAsk(
    repliedIssue.key,
    { options: shipOrHold, question: "Which build?" },
    session
  );

  // Oldest to newest: alice's reply, then her two answers.
  await createComment(repliedIssue.key, { ask_id: replied.id, body: "Does nightly count?" });
  await answerAsk(anchored.id, { expected_edited_at: null, selected: ["Ship"] });
  await answerAsk(changed.id, {
    expected_edited_at: null,
    selected: ["Ship"],
    text: "Freeze after the run.",
  });

  // The server names each issue ask by its item route, which is what Open follows.
  const listed = await listMyAnswers();
  expect(listed.total).toBe(3);
  expect((listed.rows ?? []).map((row) => [row.kind, row.ask_id, row.ref])).toEqual([
    ["answer", changed.id, `/issues/${changedIssue.key}/asks/${changed.id}`],
    ["answer", anchored.id, `/issues/${anchoredIssue.key}/asks/${anchored.id}`],
    ["reply", replied.id, `/issues/${repliedIssue.key}/asks/${replied.id}`],
  ]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    // Done stands where Answered by you stood, and opens the Inbox's own view of what the reader
    // handled (the panels design, 6.2).
    const done = page.locator("[data-done-control]");
    await done.click();
    // At 1440 px Done selects its first row, as the Inbox does, so `item=` rides beside `show`.
    await expect(page).toHaveURL(/^[^?]*\/\?(.*&)?show=done(&|$)/);
    await expect(done).toHaveAttribute("aria-pressed", "true");
    await expect(page).toHaveTitle(`${DONE_WORDS.name} · Dispatch`);
    await expect(doneRows(page)).toHaveCount(3);
    await expect.poll(() => doneRowIds(page)).toEqual([changed.id, anchored.id, replied.id]);

    const rowOf = (id: string) => page.locator(`[data-inbox-row="${id}"]`);
    for (const [id, issue, question, handled] of [
      [changed.id, changedIssue, "Freeze billing?", "Answered"],
      [anchored.id, anchoredIssue, "Ship it?", "Answered"],
      [replied.id, repliedIssue, "Which build?", "Replied"],
    ] as const) {
      const row = rowOf(id);
      // The row's line-one time, which holds the relative time it draws (`Timestamp`'s own).
      await expect(row.locator("time").first()).toBeVisible();
      // The row's owner opens the ask inside its issue, as an Inbox row's owner does.
      await expect(row.getByRole("link", { name: new RegExp(issue.key) })).toHaveAttribute(
        "href",
        `/issues/${issue.key}/asks/${id}`
      );
      await expect(row).toContainText(issue.title);
      await expect(row).toContainText(question);
      await expect(row.locator("[data-inbox-row-handled]")).toHaveText(handled);
    }
    // Each ask's record, in the card it opens as in the reading column.
    await selectRow(page, changed.id);
    const changedAnswer = recordEntries(doneCard(page, changed.id), "answer");
    await expect(changedAnswer).toContainText("Ship");
    await expect(changedAnswer).toContainText("Freeze after the run.");
    await selectRow(page, anchored.id);
    await expect(recordEntries(doneCard(page, anchored.id), "answer")).toContainText("Ship");
    await selectRow(page, replied.id);
    const repliedCard = doneCard(page, replied.id);
    await expect(recordEntries(repliedCard, "reply")).toContainText("You replied");
    await expect(recordEntries(repliedCard, "reply")).toContainText("Does nightly count?");
    await expect(
      repliedCard.locator("[data-done-record]").getByRole("button", { name: "Change answer" })
    ).toHaveCount(0);

    // The row's owner lands on the ask: an anchored one selected on its document, an unanchored
    // one on its Conversation turn.
    await rowOf(anchored.id)
      .getByRole("link", { name: new RegExp(anchoredIssue.key) })
      .click();
    await expect(page).toHaveURL(`/issues/${anchoredIssue.key}/spec?ask=${anchored.id}`);
    await expectSelectedMarginAsk(page, anchored.id);
    for (const [id, issue] of [
      [changed.id, changedIssue],
      [replied.id, repliedIssue],
    ] as const) {
      await navigateInApp(page, "/?show=done");
      await rowOf(id)
        .getByRole("link", { name: new RegExp(issue.key) })
        .click();
      await expect(page).toHaveURL(`/issues/${issue.key}/asks/${id}`);
      await expectFocusedAskTurn(page, id);
    }

    // Change answer on the record opens the card's form seeded with the current answer, not a
    // second completion card. One cold load of Done, so the change is made on a page that cached
    // nothing.
    await page.goto("/?show=done");
    await expect(doneRows(page)).toHaveCount(3);
    await selectRow(page, changed.id);
    const card = doneCard(page, changed.id);
    await recordEntries(card, "answer").getByRole("button", { name: "Change answer" }).click();
    await expect(card.getByRole("radio", { name: "Ship" })).toBeChecked();
    await expect(card.getByLabel("Your answer", { exact: true })).toHaveValue(
      "Freeze after the run."
    );
    await expect(card).not.toContainText("Answered by");
    await card.getByRole("radio", { name: "Hold" }).check();
    await card.getByLabel("Your answer", { exact: true }).fill("");
    await card.getByRole("button", { name: "Save answer" }).click();

    // The ask keeps its one row, first, now "Answer changed". Its record holds the new answer,
    // current, over the replaced one, which offers no Change answer; the card shows the new
    // answer, and the record holds the earlier one's words in place of the card's own fold.
    await expect(doneRows(page)).toHaveCount(3);
    await expect.poll(() => doneRowIds(page)).toEqual([changed.id, anchored.id, replied.id]);
    await expect(rowOf(changed.id).locator("[data-inbox-row-handled]")).toHaveText(
      "Answer changed"
    );
    const answers = recordEntries(card, "answer");
    await expect(answers).toHaveCount(2);
    const top = answers.nth(0);
    const older = answers.nth(1);
    await expect(top).toContainText("Hold");
    await expect(top).toContainText("· current");
    await expect(older).toContainText("· replaced");
    await expect(older.getByRole("button", { name: "Change answer" })).toHaveCount(0);
    await expect(card).toContainText("Answered by alice");
    await expect(card.locator('ul[aria-label="Options"] li[data-selected="true"]')).toContainText(
      "Hold"
    );
    await expect(card.getByText("Show 1 earlier answer")).toHaveCount(0);
    await expect(older).toContainText("Freeze after the run.");
    const read = await getAsk(changed.id);
    expect((read.answers ?? []).map((answer) => [answer.user, answer.selected])).toEqual([
      ["alice", ["Ship"]],
      ["alice", ["Hold"]],
    ]);
    const answered = (await getIssueEvents(changedIssue.key)).flatMap((event) =>
      event.type === "ask.answered" ? [event.payload] : []
    );
    expect(answered).toHaveLength(2);
    expect(answered[0]?.previous_answer).toBeUndefined();
    expect(answered[1]?.previous_answer?.selected).toEqual(["Ship"]);
    expect(answered[1]?.answer?.selected).toEqual(["Hold"]);
  } finally {
    await alice.close();
  }

  // Another person's Done holds none of alice's answers, nor does their Answered by you page,
  // which `/answers` opens.
  expect((await listMyAnswers({}, { login: "bob" })).rows).toEqual([]);
  const bob = await asUser(browser, "bob");
  try {
    const page = await bob.newPage();
    await page.goto("/?show=done");
    await expect(page.getByText(DONE_WORDS.empty)).toBeVisible();
    await expect(doneRows(page)).toHaveCount(0);
    await page.goto("/answers");
    await expect(page.getByText("You have not answered or replied on an ask yet.")).toBeVisible();
    await expect(answerRows(page)).toHaveCount(0);
  } finally {
    await bob.close();
  }
});

test("an issue page's decided ask offers Change answer to its answerer alone, and lists the earlier answer after a change", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Release train" });
  const ask = await createAsk(issue.key, { options: shipOrHold, question: "Ship it?" }, session);
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const turn = page.locator(`[data-turn="ask:${ask.id}"]`);
    await expect(turn).toContainText("Answered by alice");
    await expect(turn).not.toContainText("earlier answer");
    await turn.getByRole("button", { name: "Change answer" }).click();
    await expect(turn.getByRole("radio", { name: "Ship" })).toBeChecked();
    await turn.getByRole("radio", { name: "Hold" }).check();
    await turn.getByRole("button", { name: "Save answer" }).click();
    await expect(turn.locator('ul[aria-label="Options"] li[data-selected="true"]')).toContainText(
      "Hold"
    );
    await expect(turn.getByText("Show 1 earlier answer")).toBeVisible();
    await expect(turn.getByRole("button", { name: "Change answer" })).toBeVisible();
  } finally {
    await alice.close();
  }

  const bob = await asUser(browser, "bob");
  try {
    const page = await bob.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const turn = page.locator(`[data-turn="ask:${ask.id}"]`);
    await expect(turn).toContainText("Answered by alice");
    await expect(turn.getByText("Show 1 earlier answer")).toBeVisible();
    await expect(turn.getByRole("button", { name: "Change answer" })).toHaveCount(0);
  } finally {
    await bob.close();
  }
});

test("changing a decision block's answer rewrites the block in the document", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nContext\n",
    title: "Ask block",
  });
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown:
            ':::ask{#ship-decision urgency="high" multiple="false" state="open"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n',
          op: "insert",
        },
      ],
    },
    { as: "agent" }
  );
  await expect
    .poll(
      async () =>
        ((await getIssue(issue.key)).open_asks ?? []).some(
          (ask) => ask.block_id === "ship-decision"
        ),
      { intervals: [50, 50, 100, 200, 500] }
    )
    .toBe(true);
  // The text routes answer the decision's answer in their asks, read from the ask; their markdown
  // holds none of it.
  const shipAnswer = async () => {
    const text = await getArtifactText(issue.primary_artifact_id);
    expect(text.markdown).not.toMatch(/\s(state|answered_by|answered_at|selected|answer)="/);
    return text.asks?.find((entry) => entry.block_id === "ship-decision");
  };

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    const block = documentEditor(page).locator('[data-dispatch-ask-block="ship-decision"]');
    const hosted = block.locator("article[data-testid^=ask-]");
    await expect(hosted).toBeVisible();
    await hosted.getByLabel("Ask a question back").fill("Release tonight.");
    await hosted.getByRole("radio", { name: "Ship Release it" }).check();
    await hosted.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect(block).toContainText("Answered by alice");

    await expect.poll(async () => (await shipAnswer())?.selected).toEqual(["Ship"]);
    const first = await shipAnswer();
    expect(first?.answer).toBe("Release tonight.");
    const firstAnsweredAt = first?.answered_at;
    expect(firstAnsweredAt).toBeDefined();

    // The compact card shows the note the change seeds, so it is cleared on purpose, not sent
    // unseen.
    await hosted.getByRole("button", { name: "Change answer" }).click();
    await expect(hosted.getByLabel("Your answer")).toHaveValue("Release tonight.");
    await hosted.getByLabel("Your answer").fill("");
    await hosted.getByRole("radio", { name: "Hold Wait for review" }).check();
    await hosted.getByRole("button", { name: "Save answer" }).click();
    await expect(block.locator('ul[aria-label="Options"] li[data-selected="true"]')).toContainText(
      "Hold"
    );
    await expect(block.getByText("Show 1 earlier answer")).toBeVisible();

    await expect.poll(async () => (await shipAnswer())?.selected).toEqual(["Hold"]);
    const second = await shipAnswer();
    expect(second?.answer).toBeUndefined();
    const secondAnsweredAt = second?.answered_at;
    expect(secondAnsweredAt).toBeDefined();
    expect(Date.parse(secondAnsweredAt ?? "")).toBeGreaterThan(Date.parse(firstAnsweredAt ?? ""));
  } finally {
    await alice.close();
  }
});

// A reply in Done's record is Markdown its author wrote, formatted and then cut, rather than a
// first block with every later one flattened behind it: its first line, clamped by the browser
// (the panels design, 6.5), so a long reply says there is more without the entry growing to hold
// it. The whole reply stands in the card's thread.
test("Done's record formats a reply and clamps it to its first line", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Build question" });
  const ask = await createAsk(
    issue.key,
    { options: shipOrHold, question: "Which build?" },
    session
  );
  // Long enough that its rendered text runs past three lines at any width this project uses, so
  // the clamp has something to cut.
  const reply = [
    "**Nightly** counts, with these caveats:",
    "",
    "- the nightly job starts at 02:00 UTC and tags nothing it builds, so a tag you see on",
    "  one of its artefacts was put there by somebody else afterwards",
    "- a tagged build is a release, never a nightly, however it was started and whoever",
    "  started it, and the release notes name it as such",
    "- a rerun keeps the first run's number, so a rerun of last night's build is that build",
    "  again and not a second one to count",
    "- a build from a branch other than main is nobody's nightly, even on the nightly",
    "  schedule, because the schedule names the branch it builds",
    "",
    "```sh",
    "bun run build --nightly --branch main",
    "```",
    "",
    "Ask the release owner before any of that changes, and say here what they answered, so",
    "the next person reading this thread does not have to ask them again.",
  ].join("\n");
  await createComment(issue.key, { ask_id: ask.id, body: reply });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/?show=done");
    await selectRow(page, ask.id);
    const row = recordEntries(doneCard(page, ask.id), "reply");
    await expect(row).toContainText("You replied");
    const quoted = answeredReplyPreview(row);
    await expect(quoted).toContainText("Nightly counts");
    await expect(quoted.locator("strong")).toHaveText("Nightly");

    // Every block is in it, formatted: no source character of the bold, the list or the fence.
    await expect(quoted).toContainText("a tagged build is a release");
    await expect(quoted).toContainText("bun run build --nightly");
    // The fence is a code element holding the command, not three backticks and a language.
    await expect(quoted.locator("code")).toHaveText("bun run build --nightly --branch main");
    await expect(row).not.toContainText("**");
    await expect(row).not.toContainText("`");
    await expect(row).not.toContainText("- the nightly job");

    // One line, and there is more behind the cut.
    await expect(quoted).toHaveCSS("-webkit-line-clamp", "1");
    await expect
      .poll(() => quoted.evaluate((element) => element.scrollHeight > element.clientHeight))
      .toBe(true);
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`answers-clamped-reply-${testInfo.project.name}.png`),
    });
  } finally {
    await alice.close();
  }
});
