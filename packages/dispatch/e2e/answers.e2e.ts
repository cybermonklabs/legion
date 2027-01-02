/** @stack real answers and answer changes written, then re-read on other surfaces */
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  editArtifact,
  editAsk,
  getArtifactText,
  getAsk,
  getIssue,
  getIssueEvents,
  listMyAnswers,
} from "./api";
import { documentEditor, holdFirstRequest } from "./editor";
import { focusLabel } from "./focus";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { doneControl, pressDone } from "./inbox-filter";
import {
  answerCard,
  answerEntries,
  DONE,
  headControls,
  inboxList,
  inboxPane,
  inboxRow,
  openAnswered,
  openCardMore,
  pressChangeAnswer,
  selectRow,
} from "./inbox-pane";
import { drawnIds } from "./inbox-view";
import { showLoadedRow } from "./inbox-window";
import { onBody } from "./keyboard-issue";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { expectClearPresses } from "./press-areas";
import { answeredReplyPreview } from "./reference-surfaces";
import { safariPress } from "./safari-press";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const session = {
  actor: { id: "e2e-answers", kind: "session" as const },
  as: "agent" as const,
};
const shipOrHold = [{ label: "Ship" }, { label: "Hold" }];

function doneRows(page: Page): Locator {
  return inboxList(page).locator("[data-inbox-row]");
}

async function expectSelectedMarginAsk(page: Page, id: string): Promise<void> {
  const sheet = page.getByTestId("margin-sheet");
  const item = sheet.locator(`[data-margin-item="${id}"]`);
  await expect(item).toHaveAttribute("aria-current", "true");
  await expect(item).toBeInViewport();
}

async function expectFocusedAskTurn(page: Page, id: string): Promise<void> {
  const turn = page.locator(`li[data-turn="ask:${id}"][aria-current="true"]`);
  await expect(turn).toBeVisible();
  await expect(turn).toBeInViewport();
}

// SLOW(>=2s): Seed 51 recorded answers through the server to cross the real page boundary.
test("Show more keeps the focus while the next page of answers is read", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Paged answers" });
  const oldest = await createAsk(
    issue.key,
    { options: shipOrHold, question: "Oldest ask?" },
    session
  );
  await answerAsk(oldest.id, { expected_edited_at: null, selected: ["Ship"] });
  const batch: string[] = [];
  for (let index = 0; index < 50; index += 1) {
    const ask = await createAsk(
      issue.key,
      { options: shipOrHold, question: `Ship batch ${index}?` },
      session
    );
    await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
    batch.push(ask.id);
  }

  const firstPage = [...batch].reverse();
  const loaded = [...firstPage, oldest.id];
  const lastId = firstPage.at(-1);
  if (lastId === undefined) throw new Error("the answer-page seed holds no newest-page row");
  const nextPage = /\/api\/v2\/me\/answers\?(?:[^#]*&)?offset=50(?:&|$)/u;
  const { held } = await holdFirstRequest(page, nextPage, { method: "GET" });
  await page.goto(DONE);
  const older = inboxRow(page, oldest.id);
  const more = page.locator('[data-inbox-show-more="done"]');
  await expect(doneRows(page).first()).toHaveAttribute("aria-setsize", "50");
  await expect(older).toHaveCount(0);
  await expect(more).toHaveText("Show more");

  await showLoadedRow(page, firstPage, lastId);
  const read = await held;
  await inboxRow(page, lastId).locator("[data-done-change]").focus();
  await page.keyboard.press("Tab");
  await expect(more).toBeFocused();
  await expect(more).toHaveText("Loading…");
  await expect.poll(() => focusLabel(more, "Show more")).toBe("Show more");
  await expect(more).toHaveAttribute("aria-disabled", "true");
  await read.continue();
  await expect(doneRows(page).first()).toHaveAttribute("aria-setsize", "51");
  await showLoadedRow(page, loaded, oldest.id);
  await expect(older).toContainText("Oldest ask?");

  const manual = await page.context().newPage();
  try {
    const { held: manualHeld } = await holdFirstRequest(manual, nextPage, { method: "GET" });
    await manual.goto(DONE);
    const manualMore = manual.locator('[data-inbox-show-more="done"]');
    await expect(doneRows(manual).first()).toHaveAttribute("aria-setsize", "50");
    await expect(inboxRow(manual, oldest.id)).toHaveCount(0);
    await expect(manualMore).toHaveText("Show more");
    await manualMore.evaluate((button: HTMLElement) => button.focus({ preventScroll: true }));
    await expect(manualMore).toBeFocused();
    await manual.keyboard.press("Enter");
    const manualRead = await manualHeld;
    await expect(manualMore).toHaveText("Loading…");
    await expect.poll(() => focusLabel(manualMore, "Show more")).toBe("Show more");
    await expect(manualMore).toHaveAttribute("aria-disabled", "true");
    await manualRead.continue();
    await expect(doneRows(manual).first()).toHaveAttribute("aria-setsize", "51");
    for (const id of loaded) {
      await showLoadedRow(manual, loaded, id);
      await expect(inboxRow(manual, id)).toHaveCount(1);
    }
    await showLoadedRow(manual, loaded, oldest.id);
    await expect(inboxRow(manual, oldest.id)).toContainText("Oldest ask?");
  } finally {
    await manual.close();
  }
});

// SLOW(>=2s): Open the change form through a cold thread read after loading Done.
test("a row Change answer puts the focus on the form it opens", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Changeable answer" });
  const ask = await createAsk(issue.key, { options: shipOrHold, question: "Ship it?" }, session);
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Hold"] });

  await page.goto(DONE);
  const row = inboxRow(page, ask.id);
  await expect(row).toContainText("Ship it?");
  const change = row.getByRole("button", { name: "Change answer", exact: true });
  const card = answerCard(page, ask.id);
  await expect(page.getByRole("button", { name: "Save answer" })).toHaveCount(0);
  await row.getByRole("button", { name: "Agree", exact: true }).focus();
  await page.keyboard.press("Tab");
  await expect(change).toBeFocused();
  await page.keyboard.press("Enter");

  const first = card.getByRole("radio", { name: "Ship", exact: true });
  await expect(card.getByRole("radio", { name: "Hold", exact: true })).toBeChecked();
  await expect.poll(() => focusLabel(first, "Ship")).toBe("Ship");
});

// SLOW(>=2s): Open the same answered card twice, once for each kind of press.
test("the card's own Change answer puts the focus on the form it opens, by key and by mouse, and Cancel gives it back", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Changeable answer" });
  const ask = await createAsk(issue.key, { options: shipOrHold, question: "Ship it?" }, session);
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Hold"] });

  await openAnswered(page, ask.id);
  const card = answerCard(page, ask.id);
  const change = card.locator("[data-ask-result] [data-ask-change-answer]");
  const first = card.getByRole("radio", { name: "Ship", exact: true });
  for (const press of ["key", "mouse"] as const) {
    await expect(change, `${press}: the band's Change answer`).toBeVisible();
    await expect(card.getByRole("button", { name: "Save answer" })).toHaveCount(0);
    if (press === "key") {
      await change.focus();
      await expect(change).toBeFocused();
      await page.keyboard.press("Enter");
    } else {
      await change.click();
    }

    await expect(card.getByRole("radio", { name: "Hold", exact: true })).toBeChecked();
    await expect
      .poll(() => focusLabel(first, "Ship"), { message: `${press}: the focus after the press` })
      .toBe("Ship");
    const cancel = card.getByRole("button", { exact: true, name: "Cancel" });
    if (press === "key") {
      await cancel.focus();
      await page.keyboard.press("Enter");
    } else {
      await cancel.click();
    }
    await expect(change, `${press}: Cancel gives the focus back to Change answer`).toBeFocused();
  }
});

for (const width of [1280, 390]) {
  // SLOW(>=2s): Seed an answered ask, then walk its card by Tab.
  test(`at ${width} px a link in the chosen label is one link and one Tab stop, in the headline`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Linked choice" });
    const label = "[Read rollout plan](https://example.com/rollout-plan)";
    const ask = await createAsk(
      issue.key,
      {
        options: [{ description: "Follow the plan.", label }, { label: "Wait" }],
        question: "Which path?",
      },
      session
    );
    await answerAsk(ask.id, { expected_edited_at: null, selected: [label] });
    await page.setViewportSize({ height: width === 390 ? 844 : 900, width });

    await openAnswered(page, ask.id);
    const card = answerCard(page, ask.id);
    const headline = card.locator("[data-ask-result-headline]");
    await expect(headline).toHaveText("You chose Read rollout plan");
    const link = card.getByRole("link", { name: "Read rollout plan", exact: true });
    await expect(link).toHaveCount(1);
    await expect(
      headline.getByRole("link", { name: "Read rollout plan", exact: true })
    ).toHaveCount(1);
    await expect(link).toHaveAttribute("href", "https://example.com/rollout-plan");

    await link.focus();
    await page.keyboard.press("Tab");
    await expect(card.locator("[data-ask-result] [data-ask-change-answer]")).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(card.getByRole("button", { name: "Agree", exact: true })).toBeFocused();
  });
}

// SLOW(>=2s): Seed an answered ask, then open its card in Done.
test("a chosen label that is only a picture stands once, in the headline, which reads You chose and the picture's words", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Picture choice" });
  const label = `![Deploy the canary](data:image/png;base64,${ONE_PIXEL_PNG})`;
  const ask = await createAsk(
    issue.key,
    { options: [{ label }, { label: "Wait" }], question: "Which path?" },
    session
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: [label] });

  await openAnswered(page, ask.id);
  const card = answerCard(page, ask.id);
  const headline = card.locator("[data-ask-result-headline]");
  await expect(headline.getByRole("img", { name: "Deploy the canary", exact: true })).toHaveCount(
    1
  );
  await expect(card.getByRole("img", { name: "Deploy the canary", exact: true })).toHaveCount(1);
  const read = await headline.evaluate((root) => {
    const parts: string[] = [];
    const walk = (node: Node) => {
      if (node.nodeType === Node.TEXT_NODE) parts.push(node.textContent ?? "");
      else if (node instanceof HTMLImageElement) parts.push(` ${node.alt} `);
      else for (const child of node.childNodes) walk(child);
    };
    walk(root);
    return parts.join("").replace(/\s+/g, " ").trim();
  });
  expect(read, "the headline's words with its picture named").toBe("You chose Deploy the canary");
});

// SLOW(>=2s): Hold the ask's thread read across a Safari-shaped press. In Done the row itself
test("a Safari pointer Change answer focuses its form when the press left focus on its row", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Safari change answer" });
  const ask = await createAsk(issue.key, { options: shipOrHold, question: "Ship it?" }, session);
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Hold"] });

  const { held } = await holdFirstRequest(page, new RegExp(`/api/v1/asks/${ask.id}(?:\\?|$)`), {
    method: "GET",
  });
  await page.goto("/answers");
  const row = inboxRow(page, ask.id);
  await expect(row).toContainText("Ship it?");
  const change = row.getByRole("button", { name: "Change answer", exact: true });
  const card = answerCard(page, ask.id);
  await expect(page.getByRole("button", { name: "Save answer" })).toHaveCount(0);
  await expect(card.getByRole("radio")).toHaveCount(0);
  await safariPress(change);
  const threadRead = await held;
  await expect(row).toBeFocused();
  await expect(change).toHaveCount(1);
  await expect(page.getByRole("button", { name: "Save answer" })).toHaveCount(0);
  await expect(card.getByRole("radio")).toHaveCount(0);
  await threadRead.continue();

  const first = card.getByRole("radio", { name: "Ship", exact: true });
  await expect(card.getByRole("radio", { name: "Hold", exact: true })).toBeChecked();
  await expect.poll(() => focusLabel(first, "Ship")).toBe("Ship");
});

// SLOW(>=2s): Hold one form's read while another answer changes and a later focus stop goes
test("Change answer leaves loose focus alone after the reader's later control goes away", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Change while another row updates" });
  const opened = await createAsk(
    issue.key,
    { options: shipOrHold, question: "Ship the first route?" },
    session
  );
  await answerAsk(opened.id, { expected_edited_at: null, selected: ["Hold"] });
  const other = await createAsk(
    issue.key,
    { options: shipOrHold, question: "Ship the other route?" },
    session
  );
  const otherAnswered = await answerAsk(other.id, {
    expected_edited_at: null,
    selected: ["Hold"],
  });
  const otherAt = otherAnswered.answer?.at;
  if (otherAt === undefined) throw new Error("the other ask's answer has no at");

  const observer = await page.context().newPage();
  try {
    await observer.setViewportSize({ height: 900, width: 1440 });
    await openAnswered(observer, other.id);
    await expect(
      answerCard(observer, other.id).locator('[data-ask-result="answered"]')
    ).toContainText("Hold");
    await expect(answerEntries(observer, other.id)).toHaveCount(0);
    await observer.mouse.move(0, 0);
    await observer.getByRole("searchbox", { name: "Search asks" }).focus();
    await page.bringToFront();
    const { held } = await holdFirstRequest(
      page,
      new RegExp(`/api/v1/asks/${opened.id}(?:\\?|$)`),
      { method: "GET" }
    );
    await page.goto("/answers");
    const openedRow = inboxRow(page, opened.id);
    await expect(openedRow).toContainText("Ship the first route?");
    await openedRow.getByRole("button", { name: "Change answer", exact: true }).click();
    const threadRead = await held;
    await expect(page.getByRole("button", { name: "Save answer" })).toHaveCount(0);
    await expect(answerCard(page, opened.id).getByRole("radio")).toHaveCount(0);
    await expect(openedRow.getByRole("button", { name: "Change answer", exact: true })).toHaveCount(
      1
    );
    await page.evaluate(() => {
      const button = document.createElement("button");
      button.dataset.answerLaterControl = "";
      button.textContent = "A later control";
      Object.assign(button.style, { left: "0", position: "fixed", top: "0" });
      document.body.append(button);
    });
    const wentTo = page.locator("[data-answer-later-control]");
    await wentTo.focus();
    await expect(wentTo).toBeFocused();
    await answerAsk(other.id, {
      expected_answer_at: otherAt,
      expected_edited_at: null,
      selected: ["Ship"],
    });
    await expect(inboxRow(page, other.id).locator("[data-done-handled]")).toHaveText(
      "Answer changed"
    );
    await observer.bringToFront();
    await expect(inboxRow(observer, other.id).locator("[data-done-handled]")).toHaveText(
      "Answer changed"
    );
    await page.bringToFront();
    await wentTo.focus();
    await expect(wentTo).toBeFocused();
    await wentTo.evaluate((element) => element.remove());
    await expect(wentTo).toHaveCount(0);
    await expect.poll(() => onBody(page)).toBe(true);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    await threadRead.continue();

    const card = answerCard(page, opened.id);
    await expect(card.getByRole("radio", { name: "Ship", exact: true })).toBeVisible();
    await expect(card.getByRole("radio", { name: "Hold", exact: true })).toBeChecked();
    await expectStillOnBody(
      page,
      offsets,
      before,
      "a Change answer must not take the body's focus once its reader went elsewhere, even if that later control disappeared"
    );
  } finally {
    await observer.close();
  }
});

// SLOW(>=2s): Two people need two contexts: alice's Done view and bob's empty one are the same
test("Done lists a person's answers and replies, opens each ask, and changes an answer", async ({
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

  await createComment(repliedIssue.key, { ask_id: replied.id, body: "Does nightly count?" });
  await answerAsk(anchored.id, { expected_edited_at: null, selected: ["Ship"] });
  await answerAsk(changed.id, {
    expected_edited_at: null,
    selected: ["Ship"],
    text: "Freeze after the run.",
  });

  const listed = await listMyAnswers();
  expect(listed.total).toBe(3);
  expect((listed.items ?? []).map((row) => [row.kind, row.ask_id, row.ref])).toEqual([
    ["answer", changed.id, `/issues/${changedIssue.key}/asks/${changed.id}`],
    ["answer", anchored.id, `/issues/${anchoredIssue.key}/asks/${anchored.id}`],
    ["reply", replied.id, `/issues/${repliedIssue.key}/asks/${replied.id}`],
  ]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await pressDone(page, "done");
    await expect(page).toHaveURL(/[?&]show=done(&|$)/);
    await expect(doneRows(page)).toHaveCount(3);
    await expect
      .poll(() => drawnIds(inboxList(page)))
      .toEqual([changed.id, anchored.id, replied.id]);

    for (const [id, issue, question] of [
      [changed.id, changedIssue, "Freeze billing?"],
      [anchored.id, anchoredIssue, "Ship it?"],
      [replied.id, repliedIssue, "Which build?"],
    ] as const) {
      const row = inboxRow(page, id);
      await expect(row.locator("time").first()).toBeVisible();
      await expect(row.getByRole("link", { name: new RegExp(issue.key) })).toHaveAttribute(
        "href",
        `/issues/${issue.key}`
      );
      await selectRow(page, id);
      await expect(
        inboxPane(page).locator("[data-ask-card-head] [data-inbox-owner]")
      ).toHaveAttribute("href", `/issues/${issue.key}/asks/${id}`);
      await expect(row).toContainText(issue.title);
      await expect(row).toContainText(question);
    }
    await selectRow(page, changed.id);
    const result = (id: string) => answerCard(page, id).locator('[data-ask-result="answered"]');
    await expect(result(changed.id)).toContainText("Ship");
    await expect(result(changed.id)).toContainText("Freeze after the run.");
    await expect(answerEntries(page, changed.id)).toHaveCount(0);
    await selectRow(page, anchored.id);
    await expect(result(anchored.id)).toContainText("Ship");
    await expect(answerEntries(page, anchored.id)).toHaveCount(0);
    await selectRow(page, replied.id);
    await expect(answerEntries(page, replied.id, "reply")).toContainText("Replied:");
    await expect(answerEntries(page, replied.id, "reply")).toContainText("Does nightly count?");
    await expect(answerEntries(page, replied.id, "answer")).toHaveCount(0);
    await expect(inboxRow(page, replied.id).locator("[data-done-change]")).toHaveCount(0);

    const open = async () =>
      (await openCardMore(await headControls(page))).getByRole("menuitem", {
        exact: true,
        name: "Open page",
      });
    await selectRow(page, anchored.id);
    await (await open()).click();
    await expect(page).toHaveURL(`/issues/${anchoredIssue.key}/spec?ask=${anchored.id}`);
    await expectSelectedMarginAsk(page, anchored.id);
    for (const [id, issue] of [
      [changed.id, changedIssue],
      [replied.id, repliedIssue],
    ] as const) {
      await navigateInApp(page, DONE);
      await selectRow(page, id);
      await (await open()).click();
      await expect(page).toHaveURL(`/issues/${issue.key}/asks/${id}`);
      await expectFocusedAskTurn(page, id);
    }

    await page.goto(DONE);
    await expect(doneRows(page)).toHaveCount(3);
    const card = await pressChangeAnswer(page, changed.id);
    await expect(card.getByRole("radio", { name: "Ship" })).toBeChecked();
    await expect(card.getByLabel("Your answer", { exact: true })).toHaveValue(
      "Freeze after the run."
    );
    await expect(card).not.toContainText("Answered by");
    await card.getByRole("radio", { name: "Hold" }).check();
    await card.getByLabel("Your answer", { exact: true }).fill("");
    await card.getByRole("button", { name: "Save answer" }).click();

    await expect(inboxRow(page, changed.id).locator("[data-done-handled]")).toHaveText(
      "Answer changed"
    );
    expect(await drawnIds(inboxList(page))).toEqual([changed.id, anchored.id, replied.id]);
    await expect(answerEntries(page, changed.id)).toHaveCount(0);
    await expect(card.locator('[data-ask-result="answered"]')).toContainText("You chose Hold");
    await expect(
      card.getByRole("list", { name: "Not chosen" }).locator("[data-ask-option-label]")
    ).toHaveText(["Ship"]);
    await expect(card.getByRole("list", { name: "Options" })).toHaveCount(0);
    await expect(card.getByRole("img", { name: "Selected" })).toHaveCount(0);
    await expect(card.locator("[data-ask-option-label]")).toHaveText(["Ship"]);
    await card.getByText("Show 1 earlier answer").click();
    await expect(card).toContainText("Freeze after the run.");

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

  expect((await listMyAnswers({}, { login: "bob" })).items).toEqual([]);
  const bob = await asUser(browser, "bob");
  try {
    const page = await bob.newPage();
    await page.goto(DONE);
    await expect(doneControl(page)).toHaveAttribute("aria-pressed", "true");
    await expect(
      page.getByText("Nothing here yet. The threads you dismiss and the asks you answer come here.")
    ).toBeVisible();
    await expect(doneRows(page)).toHaveCount(0);
  } finally {
    await bob.close();
  }
});

function shownTimes(card: Locator, words: string): Promise<number> {
  return card.evaluate((root, text) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    let count = 0;
    while (walker.nextNode()) {
      const parent = walker.currentNode.parentElement;
      if (!walker.currentNode.textContent?.includes(text) || parent === null) continue;
      if (parent.checkVisibility({ opacityProperty: true, visibilityProperty: true })) count += 1;
    }
    return count;
  }, words);
}

for (const width of [1280, 390]) {
  // SLOW(>=2s): Seed an answered ask, then change its answer in Done and load the page again.
  test(`at ${width} px the card of a changed answer in Done shows each label once, after Cancel, after Save and after a reload`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Changeable answer" });
    const ask = await createAsk(
      issue.key,
      { options: shipOrHold, question: "Which way?" },
      session
    );
    await answerAsk(ask.id, { expected_edited_at: null, selected: ["Hold"] });
    await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
    await openAnswered(page, ask.id);
    const card = answerCard(page, ask.id);
    const change = card.locator("[data-ask-result] [data-ask-change-answer]");
    const once = async (when: string, chosen: string) => {
      await expect(card.locator("[data-ask-result-headline]"), when).toHaveText(
        `You chose ${chosen}`
      );
      await expect
        .poll(async () => [await shownTimes(card, "Ship"), await shownTimes(card, "Hold")], {
          message: `${when}: Ship and Hold each shown once`,
        })
        .toEqual([1, 1]);
    };
    await change.click();
    await card.getByRole("radio", { name: "Ship" }).check();
    await card.getByRole("button", { exact: true, name: "Cancel" }).click();
    await once("after Cancel", "Hold");
    await change.click();
    await card.getByRole("radio", { name: "Ship" }).check();
    await card.getByRole("button", { name: "Save answer" }).click();
    await once("after Save", "Ship");
    await page.reload();
    await openAnswered(page, ask.id);
    await once("after a reload", "Ship");
  });
}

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

// SLOW(>=2s): a cold load of the Conversation by touch, then a tap on each of two neighbours
test("on a touch screen 1280 px wide, a tap on the lower edge of Show 1 earlier answer opens it, and one just over Change answer opens the form", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Tap at an answer" });
  const ask = await createAsk(issue.key, { options: shipOrHold, question: "Ship it?" }, session);
  const first = await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
  if (first.answer === null) throw new Error("the first answer is not in its write's response");
  await answerAsk(ask.id, {
    expected_answer_at: first.answer.at,
    expected_edited_at: null,
    selected: ["Hold"],
  });
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const turn = page.locator(`[data-turn="ask:${ask.id}"]`);
    const earlier = turn.getByText("Show 1 earlier answer", { exact: true });
    const change = turn.getByRole("button", { exact: true, name: "Change answer" });
    await expect(change).toBeVisible();
    const above = await earlier.boundingBox();
    const below = await change.boundingBox();
    if (above === null || below === null) throw new Error("a control of the record is not drawn");
    const x = below.x + below.width / 2;
    await page.touchscreen.tap(x, above.y + above.height - 1);
    const history = turn.locator('[data-ask-history="answers"]');
    await expect(history).toBeVisible();
    await expect(history).toContainText("Ship");
    await expect(change).toBeVisible();

    const moved = await change.boundingBox();
    if (moved === null) throw new Error("Change answer is not drawn");
    await page.touchscreen.tap(x, moved.y - 10);
    await expect(turn.getByRole("radio", { name: "Hold" })).toBeChecked();
  } finally {
    await context.close();
  }
});

for (const [width, height] of [
  [1280, 28],
  [820, 28],
  [390, 36],
] as const) {
  // SLOW(>=2s): two questions reworded and one answered twice, then their folds on two pages.
  test(`by touch at ${width} px the folds of a question's earlier wordings and answers are ${height} px high and take a press of 44 px over nothing`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Reworded questions" });
    const ask = async (question: string) => {
      const made = await createAsk(issue.key, { options: shipOrHold, question: "Ship?" }, session);
      return editAsk(made.id, { question }, session);
    };
    const open = await ask("Ship it this week?");
    await createComment(
      issue.key,
      { body: `See dispatch://${issue.key}/ask/${open.id}.` },
      session
    );
    const changed = await ask("Ship it tonight?");
    const first = await answerAsk(changed.id, {
      expected_edited_at: changed.edited_at,
      selected: ["Ship"],
    });
    if (first.answer === null) throw new Error("the first answer is not in its write's response");
    await answerAsk(changed.id, {
      expected_answer_at: first.answer.at,
      expected_edited_at: changed.edited_at,
      selected: ["Hold"],
    });
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      const page = await context.newPage();
      const wordings = "Show 1 previous version";
      const readFolds = async (card: Locator, path: string, words: readonly string[]) => {
        const folds = card.getByRole("button", {
          name: /^Show 1 (previous version|earlier answer)$/,
        });
        for (const turned of ["none", "90deg"]) {
          await expect(folds, `the folds of ${path}`).toHaveText([...words]);
          const where = `on ${path} at ${width} px, turned ${turned}`;
          for (const fold of await folds.all()) {
            await expect(fold.locator("svg"), where).toHaveCSS("rotate", turned);
            expect((await fold.boundingBox())?.height, where).toBeCloseTo(height, 1);
          }
          await expectClearPresses(folds, where);
          await expect(card.locator("[data-ask-history]")).toHaveCount(
            turned === "none" ? 0 : words.length
          );
          if (turned === "none") for (const fold of await folds.all()) await fold.tap();
        }
      };
      await page.goto("/");
      await selectRow(page, open.id);
      const card = inboxPane(page).getByTestId(`ask-${open.id}`);
      await expect(card.getByRole("button", { name: "Referenced by (1)" })).toBeVisible();
      await readFolds(card, "the Inbox", [wordings]);
      await page.goto(`/issues/${issue.key}/conversation`);
      const turn = page.locator(`[data-turn="ask:${changed.id}"]`);
      await expect(turn.getByRole("button", { exact: true, name: "Change answer" })).toBeVisible();
      await readFolds(turn, "the Conversation", [wordings, "Show 1 earlier answer"]);
    } finally {
      await context.close();
    }
  });
}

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

test("Done formats a reply in an ask's record and clamps it to three lines", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Build question" });
  const ask = await createAsk(
    issue.key,
    { options: shipOrHold, question: "Which build?" },
    session
  );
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
    await openAnswered(page, ask.id);
    const entry = answerEntries(page, ask.id, "reply");
    await expect(entry).toContainText("Replied:");
    const quoted = answeredReplyPreview(page, ask.id);
    await expect(quoted).toContainText("Nightly counts");
    await expect(quoted.locator("strong")).toHaveText("Nightly");

    await expect(quoted).toContainText("a tagged build is a release");
    await expect(quoted).toContainText("bun run build --nightly");
    await expect(quoted.locator("code")).toHaveText("bun run build --nightly --branch main");
    await expect(entry).not.toContainText("**");
    await expect(entry).not.toContainText("`");
    await expect(entry).not.toContainText("- the nightly job");

    await expect(quoted).toHaveCSS("-webkit-line-clamp", "3");
    await expect
      .poll(() => quoted.evaluate((element) => element.scrollHeight > element.clientHeight))
      .toBe(true);
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`done-clamped-reply-${testInfo.project.name}.png`),
    });
  } finally {
    await alice.close();
  }
});
