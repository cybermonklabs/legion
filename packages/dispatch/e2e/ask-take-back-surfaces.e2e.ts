/** @stack real The answerer takes back an answer, and clears a picked option, on the issue
 *  Outline's question row, an ask's address in the Outline view, the Outline's Threads tab, the
 *  classic Threads tab and a dashboard ask, at 1280 and 390 px. Each row reads the server after
 *  the press: the ask is open, its answer carries withdrawn_at, and /api/v1/me/answers reports
 *  it as no longer current. The Outline row and permalink also send a new answer with the
 *  restored words and a different pick. */

import { ASK_FORM_WORDS, ASK_RECORD_WORDS } from "../web/src/features/ask-body/ask-body-words";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  getAsk,
  listMyAnswers,
  userHeaders,
} from "./api";
import { asTester, OPTIONS, PROJECT, QUESTION, seedProject } from "./ask-card";
import { itemOf, waitingOf } from "./dashboard-support";
import { gotoIssue } from "./issue-page";
import { expectIssuePageDrawn, expectOpeningLanded, focusRow } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { watchWrites } from "./keyed-writes";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const WIDTHS = [1280, 390] as const;

const WORDS = "Audit first; the mirror is stale.";

const FIRST = OPTIONS[0]?.label ?? "";

const SECOND = OPTIONS[1]?.label ?? "";

const TAKE_BACK = ASK_RECORD_WORDS.take_back.answer.label;

const TAKEN_BACK = ASK_RECORD_WORDS.take_back.answer.taken;

interface Answered {
  readonly askId: string;
  readonly key: string;
}

async function seedAnswered(title: string): Promise<Answered> {
  await seedProject();
  const issue = await createIssue({ assignee: "alice", force: true, project: PROJECT, title });
  const ask = await createAsk(
    issue.key,
    { multiple: false, options: [...OPTIONS], question: QUESTION, urgency: "high" },
    asTester
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: [FIRST], text: WORDS });
  await expect.poll(async () => (await getAsk(ask.id)).ask.state).toBe("answered");
  return { askId: ask.id, key: issue.key };
}

async function takeBackByApi(askId: string): Promise<string> {
  const at = (await getAsk(askId)).ask.answer?.at;
  expect(at, "the seeded ask holds an answer to take back").toBeDefined();
  const response = await fetch(new URL(`/api/v2/asks/${askId}/state`, baseUrl), {
    body: JSON.stringify({ expected_answer_at: at, state: "open" }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "PUT",
  });
  expect(response.ok, `PUT the ask's state: ${await response.clone().text()}`).toBe(true);
  const withdrawn = (await getAsk(askId)).answers?.find((entry) => entry.at === at)?.withdrawn_at;
  if (withdrawn == null) throw new Error("the server recorded no withdrawn_at for the answer");
  return withdrawn;
}

async function expectTakenBack(askId: string, answers: number, how: string): Promise<void> {
  await expect
    .poll(
      async () => {
        const read = await getAsk(askId);
        return {
          answer: read.ask.answer ?? null,
          state: read.ask.state,
          takenBack: (read.answers ?? []).map((entry) => entry.withdrawn_at != null),
        };
      },
      { message: `${how}: the ask opens and each answer carries withdrawn_at` }
    )
    .toEqual({ answer: null, state: "open", takenBack: Array(answers).fill(true) });
  const ledger = await listMyAnswers({}, { login: "alice" });
  const rows = (ledger.rows ?? []).filter((row) => row.ask_id === askId && row.kind === "answer");
  expect(
    rows.map((row) => [row.current, row.withdrawn_at != null]),
    `${how}: /api/v1/me/answers reports each answer as taken back and not current`
  ).toEqual(Array(answers).fill([false, true]));
}

async function expectStillOpen(askId: string, answers: number, how: string): Promise<void> {
  const read = await getAsk(askId);
  expect(
    {
      answer: read.ask.answer ?? null,
      answers: (read.answers ?? []).length,
      state: read.ask.state,
    },
    `${how}: Clear selection sends nothing`
  ).toEqual({ answer: null, answers, state: "open" });
}

async function outlineRowTakeBack(page: Page, row: Locator, seeded: Answered, how: string) {
  const takeBack = row.getByRole("button", { name: TAKE_BACK });
  await expect(takeBack, `${how}: the focused row offers ${TAKE_BACK}`).toBeVisible();
  await takeBack.click();
  await expectTakenBack(seeded.askId, 1, how);
  const first = row.locator(`[data-pick-option="${FIRST}"]`);
  await expect(first, `${how}: the focus goes to the first option`).toBeFocused();
  await expect(row.locator('[data-pick-option][aria-pressed="true"]')).toHaveCount(0);
  await expect(row.getByRole("button", { name: TAKE_BACK })).toHaveCount(0);

  const second = row.locator(`[data-pick-option="${SECOND}"]`);
  await second.click();
  await expect(second).toHaveAttribute("aria-pressed", "true");
  await row.getByRole("button", { name: ASK_FORM_WORDS.clear_selection }).click();
  await expect(row.locator('[data-pick-option][aria-pressed="true"]')).toHaveCount(0);
  await expect(first, `${how}: Clear selection leaves the focus on the first option`).toBeFocused();
  await expect(
    row.locator("[aria-live]").filter({ hasText: ASK_FORM_WORDS.selection_cleared })
  ).toHaveCount(1);
  await expect(row.getByRole("button", { name: ASK_FORM_WORDS.clear_selection })).toHaveCount(0);
  await expectStillOpen(seeded.askId, 1, how);

  await second.click();
  await expect(second).toHaveAttribute("aria-pressed", "true");
  await row.getByRole("button", { exact: true, name: "Answer" }).click();
  const composer = page.getByTestId("issue-composer");
  await expect(
    composer.getByRole("textbox", { exact: true, name: "Reply or answer" }),
    `${how}: the Outline opens the question's composer with the restored words`
  ).toHaveValue(WORDS);
  const answer = composer.getByRole("button", { exact: true, name: "Answer" });
  await expect(answer).toBeEnabled();
  const writes = watchWrites(page, "POST", `/api/v1/asks/${seeded.askId}/answer`);
  const comments = watchWrites(page, "POST", `/api/v1/issues/${seeded.key}/comments`);
  await answer.click();

  await expect
    .poll(async () => (await getAsk(seeded.askId)).ask, {
      message: `${how}: the server records the restored words and new pick as the current answer`,
    })
    .toMatchObject({ answer: { selected: [SECOND], text: WORDS }, state: "answered" });
  expect(
    writes.map((write) => write.input),
    `${how}: the browser posts an answer`
  ).toEqual([{ expected_edited_at: null, selected: [SECOND], text: WORDS }]);
  expect(comments, `${how}: the browser posts no issue comment`).toEqual([]);
}

async function cardTakeBack(
  scope: Locator,
  seeded: Answered,
  answers: number,
  how: string,
  reopenedIn: Locator = scope
): Promise<void> {
  const takeBack = scope.getByRole("button", { name: TAKE_BACK }).filter({ visible: true }).first();
  await expect(takeBack, `${how}: the answered ask offers ${TAKE_BACK}`).toBeVisible();
  await takeBack.click();
  await expectTakenBack(seeded.askId, answers, how);
  const first = reopenedIn
    .getByRole("radio", { name: new RegExp(`^${FIRST}`) })
    .filter({ visible: true })
    .first();
  await expect(first, `${how}: the reopened ask picks no option`).not.toBeChecked();
  await expect(first, `${how}: the focus goes to the first option`).toBeFocused();
  await expect(
    reopenedIn.locator("[data-ask-answer]").filter({ visible: true }).first(),
    `${how}: the answer's words are back in the box`
  ).toHaveValue(WORDS);
  await expect(reopenedIn.getByText(TAKEN_BACK).filter({ visible: true }).first()).toBeVisible();
}

async function cardClearSelection(scope: Locator, seeded: Answered, answers: number, how: string) {
  const first = scope
    .getByRole("radio", { name: new RegExp(`^${FIRST}`) })
    .filter({ visible: true })
    .first();
  const second = scope
    .getByRole("radio", { name: new RegExp(`^${SECOND}`) })
    .filter({ visible: true })
    .first();
  await second.check();
  await expect(second).toBeChecked();
  await scope
    .getByRole("button", { name: ASK_FORM_WORDS.clear_selection })
    .filter({ visible: true })
    .first()
    .click();
  await expect(second, `${how}: Clear selection unpicks the option`).not.toBeChecked();
  await expect(first, `${how}: Clear selection leaves the focus on the first option`).toBeFocused();
  await expect(
    scope.locator("[aria-live]").filter({ hasText: ASK_FORM_WORDS.selection_cleared })
  ).toHaveCount(1);
  await expectStillOpen(seeded.askId, answers, how);
}

async function expectColdHistory(body: Locator, withdrawnAt: string, how: string): Promise<void> {
  const history = body.getByTestId("ask-answer-history");
  await expect(history, `${how}: a cold load draws the taken-back answer`).toContainText(
    TAKEN_BACK
  );
  await expect(
    history.locator("p").first().locator("time"),
    `${how}: the taken-back line reads the server's time`
  ).toHaveAttribute("datetime", withdrawnAt);
}

for (const width of WIDTHS) {
  const phone = width === 390 ? " @phone" : "";

  // SLOW(>=2s): seeds an issue and an answer, then polls the server after each press.
  test(`in the Outline at ${width} px the answerer takes back an answer, clears a pick and answers again${phone}`, async ({
    browser,
  }) => {
    const seeded = await seedAnswered("Outline take-back");
    const alice = await asUser(browser, "alice");
    try {
      await withIssuePage(alice, "alice");
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width });
      await gotoIssue(page, presetPath(seeded.key, "conversation"));
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      const row = await focusRow(page, seeded.askId);
      await outlineRowTakeBack(page, row, seeded, `the Outline at ${width} px`);
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): seeds an issue and an answer, then polls the server after each press.
  test(`at an ask's address in the Outline view at ${width} px the answerer takes back an answer, clears a pick and answers again${phone}`, async ({
    browser,
  }) => {
    const seeded = await seedAnswered("Permalink take-back");
    const alice = await asUser(browser, "alice");
    try {
      await withIssuePage(alice, "alice");
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width });
      await gotoIssue(page, buildIssuePath({ id: seeded.askId, key: seeded.key, kind: "ask" }));
      await expectIssuePageDrawn(page);
      const row = await focusRow(page, seeded.askId);
      await outlineRowTakeBack(page, row, seeded, `the ask's address at ${width} px`);
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): two loads of the record, a take-back through the API and one through the page.
  test(`on the Outline's Threads tab at ${width} px a cold load reads a taken-back answer at the server's time, and the answerer takes back and clears there${phone}`, async ({
    browser,
  }) => {
    const seeded = await seedAnswered("Threads record take-back");
    const withdrawnAt = await takeBackByApi(seeded.askId);
    const alice = await asUser(browser, "alice");
    try {
      await withIssuePage(alice, "alice");
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width });
      const record = `/issues/${seeded.key}/threads/${seeded.askId}`;
      const body = page.locator(
        `[data-thread-record="${seeded.askId}"] [data-thread-entry="${seeded.askId}"] [data-ask-body]`
      );
      await page.goto(record);
      await expect(body).toBeVisible();
      await expectColdHistory(body, withdrawnAt, `the Threads record at ${width} px`);

      await answerAsk(seeded.askId, { expected_edited_at: null, selected: [FIRST], text: WORDS });
      await page.goto(record);
      await expect(body).toBeVisible();
      await cardTakeBack(body, seeded, 2, `the Threads record at ${width} px`);
      await cardClearSelection(body, seeded, 2, `the Threads record at ${width} px`);
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): seeds an issue and an answer, then polls the server after each press.
  test(`on the classic Threads tab at ${width} px the answerer takes back an answer and clears a pick, with no forced press${phone}`, async ({
    browser,
  }) => {
    const seeded = await seedAnswered("Classic Threads take-back");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width });
      await page.goto(`${buildIssuePath({ key: seeded.key, kind: "threads" })}?threads=1`);
      const panel = page.getByRole("tabpanel", { name: /^Threads\b/ });
      await panel
        .getByRole("list", { name: "Threads" })
        .getByText(QUESTION, { exact: true })
        .click();
      const record = buildIssuePath({ key: seeded.key, kind: "threads", record: seeded.askId });
      await expect(page).toHaveURL((address) => address.pathname === record);
      const how = `the classic Threads tab at ${width} px`;
      await cardTakeBack(panel, seeded, 1, how);
      await cardClearSelection(panel, seeded, 1, how);
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): two loads of the dashboard, a take-back through the API and one through the page.
  test(`on the dashboard at ${width} px a cold load reads a taken-back answer at the server's time, and the answerer takes back and clears there${phone}`, async ({
    browser,
  }) => {
    const seeded = await seedAnswered("Dashboard take-back");
    const withdrawnAt = await takeBackByApi(seeded.askId);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width });
      const how = `the dashboard at ${width} px`;
      await page.goto(`/issues/${seeded.key}/dashboard`);
      const waiting = waitingOf(page.locator("#issue-dashboard-panel"));
      const question = itemOf(waiting, { id: seeded.askId, kind: "question" }).locator(
        "[data-ask-body]"
      );
      await expect(question, `${how}: the reopened ask waits on the reader`).toBeVisible();
      await expectColdHistory(question, withdrawnAt, how);

      await answerAsk(seeded.askId, { expected_edited_at: null, selected: [FIRST], text: WORDS });
      await createComment(seeded.key, { ask_id: seeded.askId, body: "Which ledger do you mean?" });
      await createComment(seeded.key, { ask_id: seeded.askId, body: "The main ledger." }, asTester);
      await page.reload();
      const thread = waiting
        .locator('[data-testid^="dashboard-item-thread-"] [data-ask-body]')
        .filter({ hasText: QUESTION })
        .first();
      await expect(thread, `${how}: the reply thread draws the answered ask`).toBeVisible();
      await cardTakeBack(thread, seeded, 2, how, question);
      await expect(thread, `${how}: the reply thread leaves for the reopened question`).toHaveCount(
        0
      );
      await cardClearSelection(question, seeded, 2, how);
    } finally {
      await alice.close();
    }
  });
}
