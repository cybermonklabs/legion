/** @stack real Typed words become an ask's answer only when the person presses Answer: with Other
 *  picked, or on a free-text ask, Reply and Ctrl/Cmd+Enter post them as a reply and record no
 *  answer, and a picked option clears so that Reply sends words alone; and the person who answered
 *  takes the answer back, which opens the ask again and marks the answer taken back in the history,
 *  the answer ledger and the issue's History and Activity, and an answer given again stands beside
 *  it. An approver takes back an approval the same way, and the document then awaits approval.
 *  What the asking session receives is read off the bus in e2e/ask-take-back.bus.e2e.ts. */

import {
  answerAsk,
  baseUrl,
  createIssue,
  e2eAgentToken,
  getArtifact,
  getAsk,
  listMyAnswers,
  requestApproval,
  userHeaders,
  withOpenedAsk,
} from "./api";
import {
  OPTIONS,
  openSurface,
  PROJECT,
  QUESTION,
  type Seeded,
  type Surface,
  seedProject,
  seedSurface,
  tester,
} from "./ask-card";
import { drawer, peekTrigger } from "./inbox-drawer";
import { hidePhoneOptions, showPhoneOptions } from "./inbox-filter";
import { askControls, backToList, DONE, inboxRow, openAnswered } from "./inbox-pane";
import { gotoIssue, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const WIDTHS = [1280, 390] as const;

const SURFACES: readonly Surface[] = [
  "inbox row",
  "reading pane",
  "conversation",
  "decision block",
];

const WORDS = "Audit first; the mirror is stale.";

const WORDS_AGAIN = "Move first; the audit runs after.";

const TOOK_BACK = "took back the answer to";

const NO_PICK = "Pick an option first.";

const CLEARED_WORDS = "I need the numbers before I choose.";

const NO_ANSWER_HOLD_MS = 3_000;

const NO_ANSWER_READ_GAP_MS = 250;

const HOLD = `${NO_ANSWER_HOLD_MS / 1000} s`;

const QUOTED_WORDS = [
  "> Then the provider has a request that is not in the log.",
  "",
  "yeah, but so what? Nobody receives the reply.",
  "",
  "> - An attacker can use this only if he can stop the gateway immediately after his request.",
  "",
  "Explain",
].join("\n");

const FREE_REPLY = "After the freeze.";

const FREE_ANSWER = "Ship it after the freeze.";

const APPROVAL_NOTE = "Ship it once the audit is done.";

const APPROVAL_SESSION = {
  actor: { id: "e2e-session", kind: "session" as const, origin: { session_title: "architect" } },
  as: "agent" as const,
};

async function writesOn(askId: string) {
  const read = await getAsk(askId);
  return {
    answer: read.ask.answer ?? null,
    answers: (read.answers ?? []).length,
    replies: (read.replies ?? []).map((reply) => reply.body),
    state: read.ask.state,
  };
}

async function expectReplyOnly(
  page: Page,
  askId: string,
  words: string,
  how: string
): Promise<void> {
  await expect
    .poll(
      async () => {
        const written = await writesOn(askId);
        return written.answers + written.replies.length;
      },
      { message: `${how} sends a write` }
    )
    .toBeGreaterThan(0);
  const holdsUntil = Date.now() + NO_ANSWER_HOLD_MS;
  let written = await writesOn(askId);
  for (let read = 1; ; read += 1) {
    expect(
      { answer: written.answer, answers: written.answers, state: written.state },
      `${how} records no answer and leaves the ask open, at read ${read} in the ${NO_ANSWER_HOLD_MS} ms after the first write`
    ).toEqual({ answer: null, answers: 0, state: "open" });
    if (Date.now() >= holdsUntil) break;
    await page.waitForTimeout(NO_ANSWER_READ_GAP_MS);
    written = await writesOn(askId);
  }
  expect(written.replies, `${how} posts the words as the ask's reply`).toEqual([words]);
}

async function expectAnswered(askId: string, words: string, how: string): Promise<void> {
  await expect
    .poll(async () => (await getAsk(askId)).ask.state, { message: `${how} records an answer` })
    .toBe("answered");
  const read = await getAsk(askId);
  expect(
    { selected: read.ask.answer?.selected ?? [], text: read.ask.answer?.text },
    `${how} records the words as the answer with no option`
  ).toEqual({ selected: [], text: words });
}

async function openCard(
  page: Page,
  surface: Surface,
  seeded: Seeded,
  width: number
): Promise<Locator> {
  if (surface === "decision block" || surface === "inbox row") {
    return (await openSurface(page, surface, seeded, "desktop", { width })).card;
  }
  await page.setViewportSize({ height: 900, width });
  await page.goto(
    surface === "reading pane"
      ? `/?item=${seeded.askId}`
      : `/issues/${seeded.issueKey}/conversation`
  );
  const card = page.locator(`[data-ask-card="${seeded.askId}"] >> visible=true`).first();
  await expect(card).toBeVisible();
  return card;
}

const TAKE_BACK_SURFACES = [
  "the conversation",
  "Done",
  "the drawer's Done",
  "the tree",
  "a document block",
] as const;

type TakeBackSurface = (typeof TAKE_BACK_SURFACES)[number];

const ANSWERED_ON: Record<Exclude<TakeBackSurface, "the tree">, Surface> = {
  "a document block": "decision block",
  Done: "reading pane",
  "the conversation": "conversation",
  "the drawer's Done": "inbox row",
};

async function send(path: string, body: object, as: "agent" | "alice"): Promise<string> {
  const headers =
    as === "agent" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  const response = await fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "agent" ? { actor: tester, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `POST ${path}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function seedTreeAsk(): Promise<Seeded> {
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    title: "Flip audit",
  });
  const root = `dispatch://${issue.key}`;
  const post = await send(
    `/api/v2/issues/${issue.key}/comments`,
    { body: "The ledger moves on Friday.", under: root },
    "alice"
  );
  const askId = await send(
    `/api/v2/issues/${issue.key}/asks`,
    { options: OPTIONS, question: QUESTION, under: `${root}/comment/${post}` },
    "agent"
  );
  return { artifactId: issue.primary_artifact_id, askId, issueKey: issue.key };
}

async function openQuestion(
  page: Page,
  where: TakeBackSurface,
  seeded: Seeded,
  width: number
): Promise<Locator> {
  if (where !== "the tree") return openCard(page, ANSWERED_ON[where], seeded, width);
  await page.setViewportSize({ height: 900, width });
  await page.goto(`/issues/${seeded.issueKey}/conversation?conversation=tree`);
  const question = treeRow(page, `ask/${seeded.askId}`);
  await expect(question.locator("[data-ask-answer]")).toBeVisible();
  return question;
}

function treeRow(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

async function moveToTop(key: string, askId: string): Promise<void> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({
      ops: [{ node: `dispatch://${key}/ask/${askId}`, op: "move", under: `dispatch://${key}` }],
    }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `the move of ${askId} to the top: ${await response.clone().text()}`).toBe(
    true
  );
}

async function listedOrder(key: string, askId: string): Promise<readonly string[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  const { nodes } = (await response.json()) as {
    readonly nodes: readonly {
      readonly answer?: unknown;
      readonly id: string;
      readonly kind: string;
    }[];
  };
  return nodes
    .filter((node) => node.id === askId || node.kind === "requirement")
    .map((node) => (node.kind === "ask" ? `ask ${node.answer ? "answered" : "open"}` : node.kind));
}

async function treeLevels(page: Page, rows: readonly string[]): Promise<readonly number[]> {
  const levels: number[] = [];
  for (const id of rows) {
    const row = treeRow(page, id);
    await expect(row, `the tree lists ${id}`).toHaveCount(1);
    levels.push(
      await row.evaluate((node) =>
        Number((node.closest('[role="treeitem"]') ?? node).getAttribute("aria-level") ?? Number.NaN)
      )
    );
  }
  return levels;
}

const DOCUMENT_BLOCK = '[data-proof-block-type="ask"] >> visible=true';

async function openTakeBack(
  page: Page,
  where: TakeBackSurface,
  seeded: Seeded,
  width: number
): Promise<Locator> {
  await page.setViewportSize({ height: 900, width });
  if (where === "Done") {
    await openAnswered(page, seeded.askId);
    return page.locator(`[data-answer-card="${seeded.askId}"] >> visible=true`).first();
  }
  if (where === "the drawer's Done") {
    await page.goto("/agents");
    await peekTrigger(page).click();
    const done = drawer(page).locator("[data-done-control]");
    await done.click();
    await expect(done).toHaveAttribute("aria-pressed", "true");
    return drawer(page).locator(`[data-answer-card="${seeded.askId}"]`);
  }
  if (where === "the tree") {
    await page.goto(`/issues/${seeded.issueKey}/conversation?conversation=tree`);
    const answer = treeRow(page, `ask/${seeded.askId}/answer`);
    await expect(answer).toBeVisible();
    await answer.click();
    await page.keyboard.press("e");
    const form = answer.locator("[data-tree-answering]");
    await expect(form).toBeVisible();
    return form;
  }
  if (where === "a document block") {
    await page.goto(`/issues/${seeded.issueKey}/spec`);
    return page.locator(DOCUMENT_BLOCK).first();
  }
  await page.goto(`/issues/${seeded.issueKey}/conversation`);
  return page.locator(`[data-ask-record="${seeded.askId}"] >> visible=true`).first();
}

function askCardIn(page: Page, where: TakeBackSurface, askId: string): Locator {
  switch (where) {
    case "Done":
      return page.locator(`[data-answer-card="${askId}"] >> visible=true`).first();
    case "the drawer's Done":
      return drawer(page).locator(`[data-answer-card="${askId}"]`);
    case "the tree":
      return treeRow(page, `ask/${askId}`).locator("[data-tree-answering]");
    case "a document block":
      return page.locator(DOCUMENT_BLOCK).first().locator(`[data-ask-card="${askId}"]`);
    case "the conversation":
      return page.locator(`[data-ask-card="${askId}"] >> visible=true`).first();
  }
}

for (const width of WIDTHS) {
  const phone = width === 390 ? " @phone" : "";
  for (const surface of SURFACES) {
    // SLOW(>=2s): after the reply lands, the row reads the ask for 3 s to see that no answer follows.
    test(`on the ${surface} at ${width} px a picked option clears, and the words then go as a reply, with no answer for ${HOLD} after${phone}`, async ({
      browser,
    }, testInfo) => {
      await seedProject();
      const seeded = await seedSurface(surface);
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const card = await openCard(page, surface, seeded, width);
        const action = card.locator("[data-ask-action]");
        const option = card.getByRole("radio", { name: /^Run it first/ });
        await option.check();
        await card.locator("[data-ask-answer]").fill(CLEARED_WORDS);
        await expect(action).toHaveText("Answer");
        await testInfo.attach(`picked-${surface}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });

        await card.getByRole("button", { name: "Clear selection" }).click();
        await expect(option).not.toBeChecked();
        await expect(option).toBeFocused();
        await expect(card.getByRole("button", { name: "Clear selection" })).toHaveCount(0);
        await expect(action).toHaveText("Answer");
        await expect(action).toHaveAccessibleDescription(NO_PICK);
        await expect(card.locator("[data-ask-reply]")).toHaveText("Reply");
        await testInfo.attach(`cleared-${surface}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });

        await card.locator("[data-ask-reply]").click();
        await expectReplyOnly(page, seeded.askId, CLEARED_WORDS, "Reply after Clear selection");
        await testInfo.attach(`replied-${surface}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });
      } finally {
        await alice.close();
      }
    });
  }

  for (const where of TAKE_BACK_SURFACES) {
    test(`in ${where} at ${width} px the answerer takes back an answer, which opens the ask again${phone}`, async ({
      browser,
    }, testInfo) => {
      await seedProject();
      const seeded =
        where === "the tree" ? await seedTreeAsk() : await seedSurface(ANSWERED_ON[where]);
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const card = await openQuestion(page, where, seeded, width);
        await card.getByRole("radio", { name: /^Run it first/ }).check();
        await card.locator("[data-ask-answer]").fill(WORDS);
        await card.locator("[data-ask-action]").click();
        await expect.poll(async () => (await getAsk(seeded.askId)).ask.state).toBe("answered");
        const answered = await openTakeBack(page, where, seeded, width);
        const takeBack = answered.getByRole("button", { name: "Take back answer" });
        await expect(takeBack).toBeVisible();
        await testInfo.attach(`answered-${where}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });

        await takeBack.click();
        await expect
          .poll(async () => {
            const read = await getAsk(seeded.askId);
            return {
              answer: read.ask.answer,
              state: read.ask.state,
              takenBack: (read.answers ?? []).map((entry) => entry.withdrawn_at !== undefined),
            };
          })
          .toEqual({ answer: null, state: "open", takenBack: [true] });
        const reopened = askCardIn(page, where, seeded.askId);
        const option = reopened.getByRole("radio", { name: /^Run it first/ });
        const field = reopened.locator("[data-ask-answer]");
        await expect(option).not.toBeChecked();
        await expect(field).toHaveValue(WORDS);
        if (where === "the tree") {
          await expect(treeRow(page, `ask/${seeded.askId}/answer`)).toHaveCount(0);
          await expect(field).toBeFocused();
        } else {
          await expect(option).toBeFocused();
        }
        await expect(reopened.getByText("Answer taken back")).toBeVisible();
        await testInfo.attach(`taken-back-${where}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });

        const ledger = await listMyAnswers({}, { login: "alice" });
        const rows = (ledger.rows ?? []).filter(
          (row) => row.ask_id === seeded.askId && row.kind === "answer"
        );
        expect(rows.map((row) => [row.current, row.withdrawn_at !== undefined])).toEqual([
          [false, true],
        ]);

        await page.goto(DONE);
        await expect(inboxRow(page, seeded.askId).locator("[data-done-unchangeable]")).toHaveText(
          "Taken back: answer it again from the Inbox"
        );
        await testInfo.attach(`done-row-${where}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });

        await page.goto("/");
        await expect(inboxRow(page, seeded.askId)).toHaveAttribute("data-inbox-section", "human");
        await testInfo.attach(`inbox-again-${where}-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });
      } finally {
        await alice.close();
      }
    });
  }

  test(`in Done at ${width} px the approver takes back an approval, which opens the request again and leaves the document awaiting approval${phone}`, async ({
    browser,
  }, testInfo) => {
    await seedProject();
    const issue = await createIssue({
      assignee: "alice",
      force: true,
      project: PROJECT,
      spec: "The rollout plan.",
      title: "Rollout approval",
    });
    const { ask } = withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, {}, APPROVAL_SESSION)
    );
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width });
      await page.goto("/");
      const card = await askControls(page, ask.id);
      await card.getByRole("textbox", { name: "Note (optional)" }).fill(APPROVAL_NOTE);
      await card.getByRole("button", { exact: true, name: "Approve" }).click();
      await expect.poll(async () => (await getAsk(ask.id)).ask.state).toBe("answered");
      await expect
        .poll(
          async () =>
            (await getArtifact(issue.primary_artifact_id, { login: "alice" })).approval?.state
        )
        .toBe("approved");

      await openAnswered(page, ask.id);
      const answered = page.locator(`[data-answer-card="${ask.id}"] >> visible=true`).first();
      const takeBack = answered.getByRole("button", { name: "Take back approval" });
      await expect(takeBack).toBeVisible();
      await testInfo.attach(`approved-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });

      await takeBack.click();
      await expect
        .poll(async () => {
          const read = await getAsk(ask.id);
          return {
            answer: read.ask.answer,
            state: read.ask.state,
            takenBack: (read.answers ?? []).map((entry) => entry.withdrawn_at !== undefined),
          };
        })
        .toEqual({ answer: null, state: "open", takenBack: [true] });
      await expect(answered.getByRole("radio", { name: /^Approve/ })).not.toBeChecked();
      await expect(answered.getByRole("radio", { name: /^Request changes/ })).not.toBeChecked();
      await expect(answered.getByRole("textbox", { name: "Reply or answer" })).toHaveValue(
        APPROVAL_NOTE
      );
      await expect(answered.getByText("Approval taken back")).toBeVisible();
      await testInfo.attach(`approval-taken-back-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });

      await backToList(page);
      await showPhoneOptions(page);
      const doneControl = (
        width === 390
          ? page.getByRole("dialog", { name: "Inbox options" })
          : page.locator("[data-inbox-head]")
      ).locator("[data-done-control]");
      await doneControl.click();
      await expect.poll(() => new URL(page.url()).searchParams.get("show")).toBeNull();
      await hidePhoneOptions(page);
      await expect(inboxRow(page, ask.id)).toHaveAttribute("data-inbox-section", "human");
      const request = await askControls(page, ask.id);
      await expect(request.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
      await expect(
        request.getByRole("button", { exact: true, name: "Request changes" })
      ).toBeVisible();
      await expect(request.getByRole("textbox", { name: "Reason (required)" })).toHaveCount(0);
      await expect(request.getByRole("textbox", { name: "Note (optional)" })).toHaveValue(
        APPROVAL_NOTE
      );
      await testInfo.attach(`approval-open-in-the-inbox-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });

      const ledger = await listMyAnswers({}, { login: "alice" });
      const rows = (ledger.rows ?? []).filter(
        (row) => row.ask_id === ask.id && row.kind === "answer"
      );
      expect(rows.map((row) => [row.current, row.withdrawn_at !== undefined])).toEqual([
        [false, true],
      ]);
      await expect
        .poll(
          async () =>
            (await getArtifact(issue.primary_artifact_id, { login: "alice" })).approval?.state
        )
        .toBe("awaiting");

      await page.goto(`/issues/${issue.key}`);
      await expect(page.getByRole("button", { name: "Awaiting approval" }).first()).toBeVisible();
      await testInfo.attach(`issue-awaiting-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): after the reply lands, the row reads the ask for 3 s to see that no answer follows.
  test(`in the tree at ${width} px a picked option clears, and the words then go as a reply, with no answer for ${HOLD} after${phone}`, async ({
    browser,
  }, testInfo) => {
    await seedProject();
    const seeded = await seedTreeAsk();
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const question = await openQuestion(page, "the tree", seeded, width);
      const action = question.locator("[data-ask-action]");
      const option = question.getByRole("radio", { name: /^Run it first/ });
      const field = question.locator("[data-ask-answer]");
      const fieldBefore = await field.boundingBox();
      await option.check();
      await expect(question.getByRole("button", { name: "Clear selection" })).toBeVisible();
      expect(
        await field.boundingBox(),
        "Clear selection stands beside the last option, so the pick moves no field"
      ).toEqual(fieldBefore);
      await field.fill(CLEARED_WORDS);
      await expect(action).toHaveText("Answer");

      await question.getByRole("button", { name: "Clear selection" }).click();
      await expect(option).not.toBeChecked();
      await expect(option).toBeFocused();
      await expect(question.getByRole("button", { name: "Clear selection" })).toHaveCount(0);
      await expect(action).toHaveText("Answer");
      await expect(action).toHaveAccessibleDescription(NO_PICK);
      await expect(question.locator("[data-ask-reply]")).toHaveText("Reply");
      await testInfo.attach(`cleared-the-tree-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });

      await question.locator("[data-ask-reply]").click();
      await expectReplyOnly(page, seeded.askId, CLEARED_WORDS, "Reply after Clear selection");
      await testInfo.attach(`replied-the-tree-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): after the reply lands, the row reads the ask for 3 s to see that no answer follows.
  test(`at ${width} px in the Inbox, with Other picked on a one-choice ask, Ctrl+Enter (Cmd+Enter on macOS) posts words that open with a quoted line as a reply, records no answer for ${HOLD} after, and keeps Other picked${phone}`, async ({
    browser,
  }, testInfo) => {
    await seedProject();
    const seeded = await seedSurface("reading pane");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const card = await openCard(page, "reading pane", seeded, width);
      const other = card.getByRole("radio", { exact: true, name: "Other" });
      await other.check();
      const box = card.locator("textarea[data-ask-answer]");
      await box.fill(QUOTED_WORDS);
      await box.press("ControlOrMeta+Enter");
      await expectReplyOnly(page, seeded.askId, QUOTED_WORDS, "Ctrl+Enter with Other picked");

      await expect(card).toContainText("Nobody receives the reply.");
      await expect(other).toBeChecked();
      await expect(card.locator("[data-ask-action]")).toHaveText("Answer");
      await testInfo.attach(`other-key-reply-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): after the reply lands, the row reads the ask for 3 s to see that no answer follows.
  test(`at ${width} px in the Inbox, with Other picked on a one-choice ask, Reply posts the typed words as a reply and records no answer for ${HOLD} after${phone}`, async ({
    browser,
  }, testInfo) => {
    await seedProject();
    const seeded = await seedSurface("reading pane");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const card = await openCard(page, "reading pane", seeded, width);
      const other = card.getByRole("radio", { exact: true, name: "Other" });
      await other.check();
      await card.locator("textarea[data-ask-answer]").fill(QUOTED_WORDS);
      const reply = card.locator("[data-ask-reply]");
      await expect(reply).toHaveText("Reply");
      await expect(card.locator("[data-ask-action]")).toHaveText("Answer");
      await testInfo.attach(`other-reply-button-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });

      await reply.click();
      await expectReplyOnly(page, seeded.askId, QUOTED_WORDS, "Reply with Other picked");
      await expect(other).toBeChecked();
    } finally {
      await alice.close();
    }
  });

  test(`at ${width} px in the Inbox, with Other picked on a one-choice ask, Answer records the typed words as the answer with no option picked${phone}`, async ({
    browser,
  }, testInfo) => {
    await seedProject();
    const seeded = await seedSurface("reading pane");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const card = await openCard(page, "reading pane", seeded, width);
      await card.getByRole("radio", { exact: true, name: "Other" }).check();
      await card.locator("textarea[data-ask-answer]").fill(QUOTED_WORDS);
      await card.locator("[data-ask-action]").click();
      await expectAnswered(seeded.askId, QUOTED_WORDS, "Answer with Other picked");
      expect((await writesOn(seeded.askId)).replies, "Answer posts no reply").toEqual([]);
      await testInfo.attach(`other-answered-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): after the reply lands, the row reads the ask for 3 s to see that no answer follows.
  test(`at ${width} px in the Inbox, on a free-text ask, Ctrl+Enter (Cmd+Enter on macOS) posts the typed words as a reply with no answer for ${HOLD} after, and Answer then records the answer${phone}`, async ({
    browser,
  }, testInfo) => {
    await seedProject();
    const seeded = await seedSurface("reading pane", { options: [] });
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const card = await openCard(page, "reading pane", seeded, width);
      const box = card.locator("textarea[data-ask-answer]");
      await box.fill(FREE_REPLY);
      await box.press("ControlOrMeta+Enter");
      await expectReplyOnly(page, seeded.askId, FREE_REPLY, "Ctrl+Enter on a free-text ask");
      await expect(card.locator("[data-ask-reply]")).toHaveText("Reply");
      await testInfo.attach(`free-text-replied-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });

      await box.fill(FREE_ANSWER);
      await card.locator("[data-ask-action]").click();
      await expectAnswered(seeded.askId, FREE_ANSWER, "Answer on a free-text ask");
      expect((await writesOn(seeded.askId)).replies, "Answer posts no second reply").toEqual([
        FREE_REPLY,
      ]);
      await testInfo.attach(`free-text-answered-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): after the reply lands, the row reads the ask for 3 s to see that no answer follows.
  test(`in the conversation at ${width} px, on a free-text ask, Ctrl+Enter (Cmd+Enter on macOS) posts a reply, and Ctrl+Shift+Enter (Cmd+Shift+Enter on macOS) then records the new words as the answer${phone}`, async ({
    browser,
  }, testInfo) => {
    await seedProject();
    const seeded = await seedSurface("conversation", { options: [] });
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const card = await openCard(page, "conversation", seeded, width);
      const box = card.locator("textarea[data-ask-answer]");
      await box.fill(FREE_REPLY);
      await box.press("ControlOrMeta+Enter");
      await expectReplyOnly(page, seeded.askId, FREE_REPLY, "Ctrl+Enter on a free-text ask");

      await box.fill(FREE_ANSWER);
      await box.press("ControlOrMeta+Shift+Enter");
      await expectAnswered(seeded.askId, FREE_ANSWER, "Ctrl+Shift+Enter on a free-text ask");
      expect(
        (await writesOn(seeded.askId)).replies,
        "Ctrl+Shift+Enter posts no second reply"
      ).toEqual([FREE_REPLY]);
      await testInfo.attach(`free-text-key-answered-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });
    } finally {
      await alice.close();
    }
  });

  test(`in the conversation at ${width} px an answer taken back shows in History and Activity, and an answer given again stands while the ask's history keeps the one taken back${phone}`, async ({
    browser,
  }, testInfo) => {
    await seedProject();
    const seeded = await seedSurface("conversation");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const card = await openQuestion(page, "the conversation", seeded, width);
      await card.getByRole("radio", { name: /^Run it first/ }).check();
      await card.locator("[data-ask-answer]").fill(WORDS);
      await card.locator("[data-ask-action]").click();
      await expect.poll(async () => (await getAsk(seeded.askId)).ask.state).toBe("answered");
      const answered = await openTakeBack(page, "the conversation", seeded, width);
      await answered.getByRole("button", { name: "Take back answer" }).click();
      await expect.poll(async () => (await getAsk(seeded.askId)).ask.state).toBe("open");

      const reader = await asUser(browser, "alice");
      try {
        await withIssuePage(reader, "alice");
        const details = await reader.newPage();
        await details.setViewportSize({ height: 900, width });
        await gotoIssue(details, `/issues/${seeded.issueKey}/conversation`);
        await openDetails(details);
        const history = details.locator('[data-testid="issue-history"] >> visible=true').first();
        await expect(history).toContainText(TOOK_BACK);
        await testInfo.attach(`history-taken-back-${width}`, {
          body: await details.screenshot(),
          contentType: "image/png",
        });
      } finally {
        await reader.close();
      }

      await page.goto(`/issues/${seeded.issueKey}/activity`);
      const activity = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
      await expect(activity.filter({ hasText: TOOK_BACK })).toHaveCount(1);
      await testInfo.attach(`activity-taken-back-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });

      const again = await openCard(page, "conversation", seeded, width);
      await again.getByRole("radio", { name: /^Move first/ }).check();
      await again.locator("[data-ask-answer]").fill(WORDS_AGAIN);
      await again.locator("[data-ask-action]").click();
      await expect
        .poll(async () => {
          const read = await getAsk(seeded.askId);
          return {
            selected: read.ask.answer?.selected,
            state: read.ask.state,
            takenBack: (read.answers ?? []).map((entry) => entry.withdrawn_at !== undefined),
            text: read.ask.answer?.text,
          };
        })
        .toEqual({
          selected: ["Move first"],
          state: "answered",
          takenBack: [true, false],
          text: WORDS_AGAIN,
        });

      const record = await openTakeBack(page, "the conversation", seeded, width);
      await expect(record).toContainText(WORDS_AGAIN);
      const earlier = record.getByTestId("ask-answer-history");
      await earlier.getByText("Show 1 earlier answer").click();
      const takenBack = earlier.locator("[data-ask-answer-taken-back]");
      await expect(takenBack).toContainText(WORDS);
      await expect(takenBack).toContainText("taken back");
      await testInfo.attach(`answered-again-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });
    } finally {
      await alice.close();
    }
  });
}

const TREE_APPROVALS = [
  { selected: "Approve", way: "row menu", width: 1440 },
  { selected: "Approve", way: "Edit in the row menu", width: 390 },
  { selected: "Request changes", way: "e", width: 1440 },
  { selected: "Request changes", way: "row menu", width: 390 },
] as const;

const APPROVAL_TAKE_BACK = {
  Approve: { label: "Take back approval", state: "approved", taken: "Approval taken back" },
  "Request changes": {
    label: "Take back change request",
    state: "changes_requested",
    taken: "Change request taken back",
  },
} as const;

async function answeredApproval(
  title: string,
  selected: keyof typeof APPROVAL_TAKE_BACK
): Promise<{ readonly askId: string; readonly documentId: string; readonly key: string }> {
  await seedProject();
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: "The rollout plan.",
    title,
  });
  const { ask } = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, {}, APPROVAL_SESSION)
  );
  await answerAsk(ask.id, {
    expected_edited_at: ask.edited_at ?? null,
    selected: [selected],
    text: APPROVAL_NOTE,
  });
  await expect
    .poll(
      async () => (await getArtifact(issue.primary_artifact_id, { login: "alice" })).approval?.state
    )
    .toBe(APPROVAL_TAKE_BACK[selected].state);
  return { askId: ask.id, documentId: issue.primary_artifact_id, key: issue.key };
}

async function expectTakenBack(askId: string, documentId: string): Promise<void> {
  await expect
    .poll(async () => {
      const read = await getAsk(askId);
      return {
        answer: read.ask.answer,
        state: read.ask.state,
        takenBack: (read.answers ?? []).map((entry) => entry.withdrawn_at !== undefined),
      };
    })
    .toEqual({ answer: null, state: "open", takenBack: [true] });
  await expect
    .poll(async () => (await getArtifact(documentId, { login: "alice" })).approval?.state)
    .toBe("awaiting");
}

for (const { selected, way, width } of TREE_APPROVALS) {
  const { label, taken } = APPROVAL_TAKE_BACK[selected];
  const phone = width === 390 ? " @phone" : "";
  // SLOW(>=2s): the row seeds an issue, an approval request and its answer, moves the request, and reads the server after each step.
  test(`in the tree at ${width} px an approval request moved to the top of the issue is listed, and the person who answered ${selected} takes it back through ${way}, which opens the request again with nothing picked, the note back in its box and the document awaiting approval${phone}`, async ({
    browser,
  }, testInfo) => {
    const { askId, documentId, key } = await answeredApproval(
      "Rollout approval in the tree",
      selected
    );
    expect(
      await listedOrder(key, askId),
      "a request with no place and nothing under it is not listed"
    ).toEqual([]);
    await moveToTop(key, askId);
    expect(await listedOrder(key, askId), "the move gives the request its place").toEqual([
      "ask answered",
    ]);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width });
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const answer = treeRow(page, `ask/${askId}/answer`);
      await expect(answer).toBeVisible();
      expect(await treeLevels(page, [`ask/${askId}`, `ask/${askId}/answer`])).toEqual([1, 2]);
      if (way === "row menu") {
        await answer.getByRole("button", { name: "Menu of this row" }).click();
        await expect(page.getByRole("menuitem", { name: /^Edit/ })).toBeVisible();
        await testInfo.attach(`tree-${selected}-menu-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });
        await page.getByRole("menuitem", { name: label }).click();
      } else {
        if (way === "e") {
          await answer.click();
          await page.keyboard.press("e");
        } else {
          await answer.getByRole("button", { name: "Menu of this row" }).click();
          await page.getByRole("menuitem", { name: /^Edit/ }).click();
        }
        const form = answer.locator(`[data-tree-answering="${askId}"]`);
        const takeBack = form.getByRole("button", { name: label });
        await expect(takeBack).toBeFocused();
        await expect(form.getByRole("radio")).toHaveCount(0);
        await testInfo.attach(`tree-${selected}-form-${width}`, {
          body: await page.screenshot(),
          contentType: "image/png",
        });
        await takeBack.click();
      }

      await expectTakenBack(askId, documentId);
      await expect(answer).toHaveCount(0);
      const question = treeRow(page, `ask/${askId}`).locator("[data-tree-answering]");
      const field = question.locator("[data-ask-answer]");
      await expect(field).toBeFocused();
      await expect(field).toHaveValue(APPROVAL_NOTE);
      await expect(question.getByRole("radio", { name: /^Approve/ })).not.toBeChecked();
      await expect(question.getByRole("radio", { name: /^Request changes/ })).not.toBeChecked();
      await expect(question.getByText(taken)).toBeVisible();
      await testInfo.attach(`tree-${selected}-taken-back-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });
      expect(await treeLevels(page, [`ask/${askId}`])).toEqual([1]);
      expect(await listedOrder(key, askId)).toEqual(["ask open"]);

      const ledger = await listMyAnswers({}, { login: "alice" });
      const rows = (ledger.rows ?? []).filter(
        (row) => row.ask_id === askId && row.kind === "answer"
      );
      expect(rows.map((row) => [row.current, row.withdrawn_at !== undefined])).toEqual([
        [false, true],
      ]);
    } finally {
      await alice.close();
    }
  });
}

const CHIP_TAKE_BACKS = [
  { selected: "Approve", width: 1280 },
  { selected: "Request changes", width: 390 },
] as const;

for (const { selected, width } of CHIP_TAKE_BACKS) {
  const { label } = APPROVAL_TAKE_BACK[selected];
  const phone = width === 390 ? " @phone" : "";
  // SLOW(>=2s): the row seeds an issue, an approval request and its answer, and reads the server after the take-back.
  test(`on the issue page at ${width} px the person who answered ${selected} takes it back from the approval chip, a second open page draws the document awaiting approval with no reload, and Request changes opens with the note back in its reason${phone}`, async ({
    browser,
  }, testInfo) => {
    const { askId, documentId, key } = await answeredApproval("Rollout approval chip", selected);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const other = await alice.newPage();
      for (const each of [page, other]) {
        await each.setViewportSize({ height: 900, width });
        await each.goto(`/issues/${key}`);
      }
      const state = page.getByTestId("issue-state");
      const otherState = other.getByTestId("issue-state");
      const takeBack = state.getByRole("button", { name: label });
      await expect(takeBack).toBeVisible();
      await expect(otherState.getByRole("button", { name: label })).toBeVisible();
      await testInfo.attach(`chip-${selected}-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });

      await takeBack.click();
      await expectTakenBack(askId, documentId);
      await expect(state.getByRole("button", { name: "Awaiting approval" })).toBeVisible();
      await expect(
        otherState.getByRole("button", { name: "Awaiting approval" }),
        "the second page reads the document's approval again on the take-back"
      ).toBeVisible();
      await expect(otherState.getByRole("button", { name: label })).toHaveCount(0);
      await testInfo.attach(`chip-${selected}-second-page-${width}`, {
        body: await other.screenshot(),
        contentType: "image/png",
      });

      await state.getByRole("button", { exact: true, name: "Request changes" }).click();
      const reason = page.getByRole("dialog", { name: "Request changes" }).getByLabel("Reason");
      await expect(reason).toHaveValue(APPROVAL_NOTE);
      await testInfo.attach(`chip-${selected}-request-changes-${width}`, {
        body: await page.screenshot(),
        contentType: "image/png",
      });
    } finally {
      await alice.close();
    }
  });
}
