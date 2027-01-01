/** @stack real
 *  A question opened on an issue's Threads tab is drawn at once from the tab's list, so Enter, the
 *  digit for an option and the digit for Other act at once, and every send waits for the
 *  question's own read. */

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createIssue,
  createProject,
  editAsk,
  getAsk,
  getIssue,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { asSession, holdReadMarks, OTHER_SESSION, THREAD_SESSION } from "./inbox-threads";
import { expect, type Locator, type Page, test } from "./test";

const PRIORITY = 3;

const ASKED = "Card first: does the answer box take the words typed at once?";

const ASKED_NEXT = "Card second: a question the reader moves to while an answer waits.";

const EDITED = "Card first, edited: does the answer box keep the words through an edit?";

const TYPED = "half a reply";

const OPTIONS = [{ label: "Ship" }, { label: "Hold" }];

const ROOT = "#issue-threads-panel";

interface Layout {
  readonly name: string;
  readonly single: boolean;
  readonly tag: string;
}

const LAYOUTS: readonly Layout[] = [
  { name: "beside the list", single: false, tag: "" },
  { name: "in the single layout", single: true, tag: " @phone" },
];

const BESIDE = LAYOUTS.filter((layout) => !layout.single);

interface Seeded {
  readonly first: string;
  readonly key: string;
  readonly second: string;
}

async function seedQuestions(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Card drawn before its read" });
  await patchIssue(issue.key, { assignee: "alice", priority: PRIORITY });
  const second = await createAsk(
    issue.key,
    { options: OPTIONS, question: ASKED_NEXT },
    asSession()
  );
  const first = await createAsk(issue.key, { options: OPTIONS, question: ASKED }, asSession());
  return { first: first.id, key: issue.key, second: second.id };
}

interface HeldReads {
  readonly asked: Promise<void>;
  readonly release: (status?: number) => void;
}

async function holdQuestionReads(page: Page, id?: string): Promise<HeldReads> {
  const asked = Promise.withResolvers<void>();
  const open = Promise.withResolvers<number | undefined>();
  const reads =
    id === undefined
      ? /\/api\/v1\/asks\/[^/?]+(?:\?.*)?$/
      : new RegExp(`/api/v1/asks/${id}(?:\\?.*)?$`);
  await page.route(reads, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    asked.resolve();
    const status = await open.promise;
    if (status === undefined) return route.fallback();
    return route.fulfill({
      body: JSON.stringify({ code: status === 404 ? "NOT_FOUND" : "FORBIDDEN", error: "gone" }),
      contentType: "application/json",
      status,
    });
  });
  return { asked: asked.promise, release: (status) => open.resolve(status) };
}

interface Sends {
  readonly list: () => readonly string[];
}

function watchSends(page: Page): Sends {
  const made: string[] = [];
  page.on("request", (request) => {
    const method = request.method();
    if (method === "GET" || method === "HEAD" || method === "OPTIONS") return;
    const path = new URL(request.url()).pathname;
    const pinned =
      /^\/api\/v1\/me\/issues\/[^/]+\/state$/.test(path) &&
      (request.postDataJSON() as { dismissed?: unknown } | null)?.dismissed !== undefined;
    if (
      pinned ||
      /^\/api\/v[12]\/asks\//.test(path) ||
      /^\/api\/v1\/issues\/[^/]+\/comments$/.test(path) ||
      /^\/api\/v1\/artifacts\/[^/]+\/comments$/.test(path) ||
      /^\/api\/v2\/definitions$/.test(path) ||
      (method === "PATCH" && /^\/api\/v1\/issues\/[^/]+$/.test(path))
    ) {
      made.push(`${method} ${path}`);
    }
  });
  return { list: () => [...made] };
}

async function setLayout(page: Page, layout: Layout): Promise<void> {
  const width = page.viewportSize()?.width ?? 0;
  if (!layout.single) await page.setViewportSize({ height: 900, width: 1440 });
  else if (width >= 768) await page.setViewportSize({ height: 900, width: 800 });
}

async function openList(page: Page, layout: Layout, key: string): Promise<void> {
  await setLayout(page, layout);
  await holdReadMarks(page);
  await page.goto(`${buildIssuePath({ key, kind: "threads" })}?threads=1`);
  await expect(page.locator(ROOT).locator("[data-inbox-row]").first()).toBeVisible();
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(ROOT).locator(`[data-inbox-row="${id}"]`);
}

async function takeRow(page: Page, layout: Layout, id: string): Promise<void> {
  const row = rowOf(page, id);
  if (layout.single) {
    await row.focus();
    await expect(row).toBeFocused();
    return;
  }
  await row.locator('time[data-list-part="age"]').first().click();
  await expect(row).toHaveAttribute("data-inbox-selected", "true");
}

function cardOf(page: Page, id: string): Locator {
  return page.locator(`[data-ask-card="${id}"]`).filter({ visible: true }).first();
}

function answerBoxOf(page: Page, id: string): Locator {
  return page
    .locator(`[data-ask-answer-form="${id}"] [data-ask-answer]`)
    .filter({ visible: true })
    .first();
}

async function openCard(page: Page, layout: Layout, id: string): Promise<Locator> {
  await takeRow(page, layout, id);
  await page.keyboard.press("Enter");
  await expect(answerBoxOf(page, id)).toBeFocused();
  return cardOf(page, id);
}

function answerState(page: Page, id: string, note = false) {
  return page.evaluate(
    ({ id, note }) => {
      const seen = window as unknown as { notedAnswer?: Element | null };
      const field = [
        ...document.querySelectorAll<HTMLTextAreaElement>(
          `[data-ask-answer-form="${id}"] [data-ask-answer]`
        ),
      ].find((each) => each.getClientRects().length > 0);
      if (note) seen.notedAnswer = field ?? null;
      const card = [...document.querySelectorAll(`[data-ask-card="${id}"]`)].find(
        (each) => each.getClientRects().length > 0
      );
      const picked = [...(card?.querySelectorAll<HTMLInputElement>("input[type=radio]") ?? [])]
        .filter((radio) => radio.checked && radio.getClientRects().length > 0)
        .map((radio) => radio.closest("label")?.textContent?.trim() ?? radio.value);
      return {
        caret: field?.selectionStart ?? -1,
        focused: field !== undefined && document.activeElement === field,
        picked,
        same: field !== undefined && seen.notedAnswer === field,
        top: field === undefined ? null : Math.round(field.getBoundingClientRect().top),
        value: field?.value ?? null,
      };
    },
    { id, note }
  );
}

async function expectUntouched(seeded: Seeded, sends: Sends, why: string): Promise<void> {
  expect(sends.list(), why).toEqual([]);
  const issue = await getIssue(seeded.key);
  expect(issue.priority, "the issue keeps its priority").toBe(PRIORITY);
  expect(
    (issue.open_asks ?? []).map((ask) => ask.id).sort(),
    "both questions are still open"
  ).toEqual([seeded.first, seeded.second].sort());
}

async function settleAfterRelease(page: Page): Promise<void> {
  await page.waitForTimeout(1_500);
}

function readLanded(page: Page, id: string) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === "GET" &&
      new URL(response.url()).pathname === `/api/v1/asks/${id}`
  );
}

const CARD_KEYS = [
  { key: "Enter", letters: true, name: "Enter" },
  { key: "1", letters: false, name: "the digit for an option" },
  { key: "3", letters: true, name: "the digit for Other" },
] as const;

for (const layout of LAYOUTS) {
  for (const each of CARD_KEYS) {
    test(`question at once: ${layout.name}, ${each.name} and letters at no pause act on the card while its read is held${layout.tag}`, async ({
      page,
    }, testInfo) => {
      const seeded = await seedQuestions();
      const sends = watchSends(page);
      const reads = await holdQuestionReads(page);
      await openList(page, layout, seeded.key);
      await takeRow(page, layout, seeded.first);
      await page.keyboard.press(each.key);
      if (each.letters) await page.keyboard.type(TYPED);
      const held = await answerState(page, seeded.first, true);
      if (each.letters) {
        expect(held.value, "the answer box takes the letters while the read is held").toBe(TYPED);
        expect(held.focused).toBe(true);
      } else {
        expect(held.picked, "the option is picked while the read is held").toEqual(["Ship"]);
      }
      await reads.asked;
      const landed = readLanded(page, seeded.first);
      reads.release();
      await landed;
      await settleAfterRelease(page);
      const after = await answerState(page, seeded.first);
      if (each.letters) {
        expect(after.same, "the same answer box after the read").toBe(true);
        expect(after.focused, "the answer box keeps the focus").toBe(true);
        expect(after.value).toBe(TYPED);
        expect(after.caret, "the caret stays after the last letter").toBe(TYPED.length);
        expect(after.top, "the answer box stays in its place").toBe(held.top);
        if (testInfo.project.name === "chromium") {
          await page.keyboard.press("ControlOrMeta+z");
          const undone = await answerState(page, seeded.first);
          expect(
            undone.value !== null &&
              undone.value.length < TYPED.length &&
              TYPED.startsWith(undone.value),
            `undo takes back the typed letters, not more (${undone.value})`
          ).toBe(true);
        }
      } else {
        expect(after.picked, "the option stays picked after the read").toEqual(["Ship"]);
      }
      await expectUntouched(seeded, sends, "nothing is sent");
    });
  }
}

interface HeldSend {
  readonly name: string;
  readonly press: (page: Page, card: Locator, seeded: Seeded) => Promise<void>;
  readonly kept?: (page: Page, card: Locator, seeded: Seeded) => Promise<void>;
  readonly after?: (page: Page, card: Locator, seeded: Seeded, sends: Sends) => Promise<void>;
}

async function expectBoxKeeps(page: Page, seeded: Seeded): Promise<void> {
  await expect(answerBoxOf(page, seeded.first)).toHaveValue(TYPED);
}

function sentOnce(sends: Sends, path: RegExp): () => number {
  return () => sends.list().filter((each) => path.test(each)).length;
}

const HELD_SENDS: readonly HeldSend[] = [
  {
    name: "Answer with an option picked",
    press: async (_page, card) => {
      await card.getByRole("radio", { name: /^Ship/ }).check();
      await card.locator("[data-ask-action]").click();
      await expect(card.locator("[data-ask-action]")).not.toHaveText("Answering…");
    },
    kept: async (_page, card) => {
      await expect(card.getByRole("radio", { name: /^Ship/ })).toBeChecked();
    },
    after: async (_page, card, seeded, sends) => {
      await card.locator("[data-ask-action]").click();
      await expect.poll(sentOnce(sends, new RegExp(`/asks/${seeded.first}/answer$`))).toBe(1);
      await expect.poll(async () => (await getAsk(seeded.first)).ask.state).toBe("answered");
    },
  },
  {
    name: "Ctrl+Enter on Other with words",
    press: async (page, card, seeded) => {
      await card.getByRole("radio", { name: /^Other/ }).check();
      await answerBoxOf(page, seeded.first).fill(TYPED);
      await answerBoxOf(page, seeded.first).press("ControlOrMeta+Enter");
    },
    kept: async (page, _card, seeded) => expectBoxKeeps(page, seeded),
    after: async (page, _card, seeded, sends) => {
      await answerBoxOf(page, seeded.first).press("ControlOrMeta+Enter");
      await expect.poll(sentOnce(sends, new RegExp(`/asks/${seeded.first}/answer$`))).toBe(1);
      await expect.poll(async () => (await getAsk(seeded.first)).ask.state).toBe("answered");
    },
  },
];

for (const layout of BESIDE) {
  for (const send of HELD_SENDS) {
    test(`question at once: ${layout.name}, ${send.name} on a card drawn from the list sends nothing until the read lands, and nothing by itself after${layout.tag}`, async ({
      page,
    }) => {
      const seeded = await seedQuestions();
      const sends = watchSends(page);
      const reads = await holdQuestionReads(page);
      await openList(page, layout, seeded.key);
      const card = await openCard(page, layout, seeded.first);
      await reads.asked;
      await send.press(page, card, seeded);
      await page.waitForTimeout(500);
      await expectUntouched(seeded, sends, `${send.name} sends nothing while the read is held`);
      await send.kept?.(page, card, seeded);
      const landed = readLanded(page, seeded.first);
      reads.release();
      await landed;
      await settleAfterRelease(page);
      await expectUntouched(seeded, sends, `${send.name} sends nothing by itself after the read`);
      await send.kept?.(page, card, seeded);
      await send.after?.(page, card, seeded, sends);
    });
  }
}

const REPLIED = "Card answered: which window does the mirror replay?";

for (const layout of BESIDE) {
  test(`question at once: ${layout.name}, Reply on an answered question drawn from the list sends nothing until the read lands${layout.tag}`, async ({
    page,
  }) => {
    await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "An answered question" });
    await patchIssue(issue.key, { assignee: "alice", priority: PRIORITY });
    const ask = await createAsk(issue.key, { options: OPTIONS, question: REPLIED }, asSession());
    await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
    const sends = watchSends(page);
    const reads = await holdQuestionReads(page);
    await openList(page, layout, issue.key);
    await takeRow(page, layout, ask.id);
    if (layout.single) await page.keyboard.press("Enter");
    const card = cardOf(page, ask.id);
    const box = card.getByRole("textbox", { name: "Reply" });
    await expect(box).toBeVisible();
    await reads.asked;
    await box.fill(TYPED);
    await card.getByRole("button", { exact: true, name: "Reply" }).click();
    await page.waitForTimeout(500);
    expect(sends.list(), "Reply sends nothing while the read is held").toEqual([]);
    await expect(box).toHaveValue(TYPED);
    await expect(card.getByText("Replying…")).toHaveCount(0);
    const landed = readLanded(page, ask.id);
    reads.release();
    await landed;
    await settleAfterRelease(page);
    expect(sends.list(), "Reply sends nothing by itself after the read").toEqual([]);
    await expect(box).toHaveValue(TYPED);
    await card.getByRole("button", { exact: true, name: "Reply" }).click();
    await expect
      .poll(async () => ((await getAsk(ask.id)).replies ?? []).map((reply) => reply.body))
      .toContain(TYPED);
    expect((await getIssue(issue.key)).priority).toBe(PRIORITY);
  });
}

for (const layout of BESIDE) {
  test(`question at once: ${layout.name}, an edit that lands with the read keeps the words, and the one-second hold refuses a repeated Ctrl+Enter${layout.tag}`, async ({
    page,
  }) => {
    const seeded = await seedQuestions();
    const sends = watchSends(page);
    const reads = await holdQuestionReads(page);
    await openList(page, layout, seeded.key);
    await takeRow(page, layout, seeded.first);
    await page.keyboard.press("3");
    await page.keyboard.type(TYPED);
    await page.keyboard.press("ControlOrMeta+Enter");
    await reads.asked;
    await editAsk(seeded.first, { question: EDITED }, asSession());
    const card = cardOf(page, seeded.first);
    await expect(card).toContainText(ASKED);
    const landed = readLanded(page, seeded.first);
    reads.release();
    await landed;
    await expect(card).toContainText(EDITED);
    await page.keyboard.press("ControlOrMeta+Enter");
    await page.waitForTimeout(300);
    expect(sends.list(), "a Ctrl+Enter within a second of the new version sends nothing").toEqual(
      []
    );
    const after = await answerState(page, seeded.first);
    expect(after.value, "the typed words stay through the edit").toBe(TYPED);
    expect(after.focused).toBe(true);
    await page.waitForTimeout(1_000);
    expect(sends.list(), "nothing is sent by itself").toEqual([]);
    await page.keyboard.press("ControlOrMeta+Enter");
    await expect.poll(async () => (await getAsk(seeded.first)).ask.state).toBe("answered");
    expect((await getAsk(seeded.first)).ask.answer?.text).toBe(TYPED);
    expect((await getIssue(seeded.key)).priority).toBe(PRIORITY);
  });
}

const OPTION_CHANGES = [
  {
    name: "the picked option taken out",
    next: [{ label: "Hold" }, { label: "Later" }],
    pick: "1",
    picked: "Ship",
  },
] as const;

for (const layout of BESIDE) {
  for (const change of OPTION_CHANGES) {
    test(`question at once: ${layout.name}, with ${change.name} when the read lands, no option is left picked${layout.tag}`, async ({
      page,
    }) => {
      const seeded = await seedQuestions();
      const sends = watchSends(page);
      const reads = await holdQuestionReads(page);
      await openList(page, layout, seeded.key);
      await takeRow(page, layout, seeded.first);
      await page.keyboard.press(change.pick);
      const held = await answerState(page, seeded.first);
      expect(held.picked).toEqual([change.picked]);
      await reads.asked;
      await editAsk(seeded.first, { options: [...change.next] }, asSession());
      const landed = readLanded(page, seeded.first);
      reads.release();
      await landed;
      const card = cardOf(page, seeded.first);
      await expect(card.locator("[data-ask-option]")).toHaveCount(change.next.length + 1);
      await expect(card).toContainText(change.next[1].label);
      await settleAfterRelease(page);
      const after = await answerState(page, seeded.first);
      expect(after.picked, "no option of the old version stays picked").toEqual([]);
      await expectUntouched(seeded, sends, "nothing is sent");
    });
  }
}

for (const layout of BESIDE) {
  for (const status of [403] as const) {
    test(`question at once: ${layout.name}, a read answered ${status} takes the card away with the words the page uses today${layout.tag}`, async ({
      page,
    }) => {
      const seeded = await seedQuestions();
      const sends = watchSends(page);
      const reads = await holdQuestionReads(page, seeded.first);
      await openList(page, layout, seeded.key);
      const card = await openCard(page, layout, seeded.first);
      await page.keyboard.type(TYPED);
      await reads.asked;
      await card.locator("[data-ask-action]").click();
      reads.release(status);
      await expect(page.locator(`[data-ask-card="${seeded.first}"]`)).toHaveCount(0);
      await expect(page.locator(ROOT).getByText("Could not load this thread.")).toBeVisible();
      await settleAfterRelease(page);
      expect(sends.list(), "nothing is sent").toEqual([]);
    });
  }
}

for (const layout of BESIDE) {
  test(`question at once: ${layout.name}, an approval keeps its loading view and shows no Approve before its read${layout.tag}`, async ({
    page,
  }) => {
    await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
    await createProject({ key: "GATE", name: "Gate" });
    const issue = await createIssue({ project: "GATE", spec: "The plan.", title: "Approve it" });
    await patchIssue(issue.key, { assignee: "alice", priority: PRIORITY });
    const requested = withOpenedAsk(
      await requestApproval(
        issue.primary_artifact_id,
        { summary: "Caps retries at three attempts." },
        {
          actor: { id: "e2e-session", kind: "session", origin: { session_title: "architect" } },
          as: "agent",
        }
      )
    );
    const id = requested.ask.id;
    const sends = watchSends(page);
    const reads = await holdQuestionReads(page);
    await openList(page, layout, issue.key);
    await takeRow(page, layout, id);
    if (layout.single) await page.keyboard.press("Enter");
    await reads.asked;
    await page.waitForTimeout(500);
    await expect(page.locator(`[data-ask-card="${id}"]`)).toHaveCount(0);
    await expect(
      page.locator(ROOT).getByRole("button", { exact: true, name: "Approve" })
    ).toHaveCount(0);
    const landed = readLanded(page, id);
    reads.release();
    await landed;
    await expect(cardOf(page, id)).toBeVisible();
    await settleAfterRelease(page);
    expect(sends.list(), "nothing is sent").toEqual([]);
    expect((await getIssue(issue.key)).priority).toBe(PRIORITY);
  });
}

for (const layout of BESIDE) {
  test(`question at once: ${layout.name}, a gap in the connection while the read is held never lets the old question be sent, and the edited one comes after${layout.tag}`, async ({
    page,
  }) => {
    const seeded = await seedQuestions();
    const sends = watchSends(page);
    const reads = await holdQuestionReads(page);
    await openList(page, layout, seeded.key);
    await takeRow(page, layout, seeded.first);
    await page.keyboard.press("3");
    await page.keyboard.type(TYPED);
    await reads.asked;
    await editAsk(seeded.first, { question: EDITED }, asSession());
    await page.context().setOffline(true);
    reads.release();
    await page.waitForTimeout(500);
    const box = answerBoxOf(page, seeded.first);
    if ((await box.count()) > 0) await box.press("ControlOrMeta+Enter");
    await page.waitForTimeout(500);
    await page.context().setOffline(false);
    const card = cardOf(page, seeded.first);
    const failed = page.locator(ROOT).getByRole("button", {
      exact: true,
      name: "Retry",
    });
    await expect
      .poll(
        async () => {
          if ((await card.count()) > 0 && (await card.textContent())?.includes(EDITED)) {
            return "edited";
          }
          if ((await failed.count()) > 0) await failed.first().click();
          return "waiting";
        },
        { timeout: 20_000 }
      )
      .toBe("edited");
    await expect(answerBoxOf(page, seeded.first)).toHaveValue(TYPED);
    await settleAfterRelease(page);
    await expectUntouched(seeded, sends, "nothing is sent, during the gap or by itself after it");
  });
}
