/** @stack real
 *  The letters a reader types at once after r on a thread whose read is still on its way, on the
 *  Inbox and on an issue's Threads tab: they wait for the thread's reply box and nothing else
 *  takes them. */

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, getIssue, patchIssue } from "./api";
import { indexedBlockAsk } from "./editor";
import {
  asSession,
  holdReadMarks,
  OTHER_SESSION,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { expect, type Locator, type Page, test } from "./test";

const PRIORITY = 3;

const FIRST = "Letters first: does the reply box take the words typed at once?";

const SECOND = "Letters second: a thread the reader moves to while a reply waits.";

const REPLY_BOX = ":is([data-inbox-thread-body], [data-held-foot]) textarea";

interface Seeded {
  readonly first: string;
  readonly key: string;
  readonly second: string;
  readonly threads: Readonly<Record<string, { readonly id: string; readonly words: string }>>;
}

async function seed(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Letters typed after r" });
  await patchIssue(issue.key, { assignee: "alice", priority: PRIORITY });
  const second = await seedCommentThread(issue.key, SECOND, "The second thread's reply.");
  const first = await seedCommentThread(issue.key, FIRST, "The first thread's reply.");
  return {
    first: replyRowId(first),
    key: issue.key,
    second: replyRowId(second),
    threads: {
      [replyRowId(first)]: { id: first, words: FIRST },
      [replyRowId(second)]: { id: second, words: SECOND },
    },
  };
}

interface Surface {
  readonly address: (key: string) => string;
  readonly answersAtOnce: boolean;
  readonly back: string;
  readonly name: string;
  readonly pane: string;
  readonly root: string;
  readonly singlePane: string;
}

const SURFACES: readonly Surface[] = [
  {
    address: () => "/",
    answersAtOnce: true,
    back: "Back to the Inbox list",
    name: "the Inbox",
    pane: "[data-testid='inbox-pane']",
    root: "#main-content",
    singlePane: "[data-testid='inbox-reading-view']",
  },
  {
    address: (key) => `${buildIssuePath({ key, kind: "threads" })}?threads=1`,
    answersAtOnce: false,
    back: "Back to the issue's threads",
    name: "the Threads tab",
    pane: "#issue-threads-panel [data-testid='inbox-pane']",
    root: "#issue-threads-panel",
    singlePane: "#issue-threads-panel",
  },
];

interface HeldReads {
  readonly asked: Promise<void>;
  readonly release: () => void;
}

const THREAD_READS = /\/api\/v1\/comments\//;

async function holdThreadReads(page: Page, reads: RegExp = THREAD_READS): Promise<HeldReads> {
  const asked = Promise.withResolvers<void>();
  const open = Promise.withResolvers<void>();
  await page.route(reads, async (route) => {
    if (route.request().method() === "GET") {
      asked.resolve();
      await open.promise;
    }
    await route.fallback();
  });
  return { asked: asked.promise, release: () => open.resolve() };
}

async function openSlowly(page: Page, surface: Surface, seeded: Seeded): Promise<HeldReads> {
  await page.setViewportSize({ height: 900, width: 1440 });
  await holdReadMarks(page);
  const reads = await holdThreadReads(page);
  await page.goto(surface.address(seeded.key));
  await clickRow(page, surface, seeded.first);
  await reads.asked;
  await expect(page.locator(surface.pane).getByText(FIRST).first()).toBeVisible();
  return reads;
}

async function clickRow(page: Page, surface: Surface, row: string): Promise<void> {
  await page
    .locator(surface.root)
    .locator(`[data-inbox-row="${row}"]`)
    .locator('time[data-list-part="age"]')
    .first()
    .click();
}

function replyBox(page: Page, surface: Surface): Locator {
  return page.locator(surface.pane).locator(REPLY_BOX);
}

function searchBox(page: Page, surface: Surface): Locator {
  return page.locator(surface.root).locator("[data-control='search-box']");
}

for (const surface of SURFACES) {
  test(`on ${surface.name}, the letters typed at 60 ms a key after r on a thread whose read is held arrive in its reply box, and no key of the page takes one`, async ({
    page,
  }) => {
    const seeded = await seed();
    const reads = await openSlowly(page, surface, seeded);
    await page.keyboard.press("r");
    await page.keyboard.type("half a reply", { delay: 60 });
    await expect(replyBox(page, surface), "the read is still held").toHaveCount(0);
    reads.release();
    await expect(replyBox(page, surface)).toHaveValue("half a reply");
    await expect(replyBox(page, surface)).toBeFocused();
    await expect(searchBox(page, surface)).toHaveValue("");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    expect((await getIssue(seeded.key)).priority).toBe(PRIORITY);
  });

  test(`on ${surface.name}, letters held after r stay out of the search box the reader clicks into while the read is held, and out of the thread`, async ({
    page,
  }) => {
    const seeded = await seed();
    const reads = await openSlowly(page, surface, seeded);
    await page.keyboard.press("r");
    await page.keyboard.type("ha", { delay: 60 });
    await searchBox(page, surface).click();
    reads.release();
    await expect(replyBox(page, surface)).toHaveCount(1);
    await expect(replyBox(page, surface)).toHaveValue("");
    await expect(searchBox(page, surface)).toBeFocused();
    await expect(searchBox(page, surface)).toHaveValue("");
  });

  test(`on ${surface.name}, letters held after r do not follow the reader to another row clicked while the read is held`, async ({
    page,
  }) => {
    const seeded = await seed();
    const reads = await openSlowly(page, surface, seeded);
    await page.keyboard.press("r");
    await page.keyboard.type("ha", { delay: 60 });
    await clickRow(page, surface, seeded.second);
    reads.release();
    await expect(page.locator(surface.pane).getByText(SECOND).first()).toBeVisible();
    await expect(replyBox(page, surface)).toHaveCount(1);
    await expect(replyBox(page, surface)).toHaveValue("");
    await expect(replyBox(page, surface)).not.toBeFocused();
    await expect(page.locator("[data-text-hold]")).toHaveCount(0);
  });
}

interface Walk {
  readonly held: boolean;
  readonly pause: number;
  readonly single: boolean;
}

const WALKS: readonly Walk[] = [false, true].flatMap((single) =>
  [60, 0].flatMap((pause) => [false, true].map((held) => ({ held, pause, single })))
);

interface Typed {
  readonly answers: string;
  readonly box: string;
  readonly drawn: readonly string[];
  readonly value: string;
}

async function noteTyping(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const typed: Typed[] = [];
    const seen = window as unknown as { paneOf?: string; typedInto: Typed[] };
    seen.typedInto = typed;
    document.addEventListener(
      "input",
      (event) => {
        const box = event.target;
        if (!(box instanceof HTMLTextAreaElement) || box.hasAttribute("data-text-hold")) return;
        const pane = seen.paneOf === undefined ? null : document.querySelector(seen.paneOf);
        typed.push({
          answers:
            box.closest("[data-ask-answer-form]")?.getAttribute("data-ask-answer-form") ?? "",
          box: box.getAttribute("aria-label") ?? "",
          drawn: [...(pane?.querySelectorAll("[data-inbox-thread]") ?? [])].map(
            (thread) => thread.getAttribute("data-inbox-thread") ?? ""
          ),
          value: box.value,
        });
      },
      true
    );
  });
}

function typedInto(page: Page): Promise<readonly Typed[]> {
  return page.evaluate(() => (window as unknown as { typedInto: Typed[] }).typedInto);
}

function draftsOf(page: Page, id: string): Promise<readonly string[]> {
  return page.evaluate(
    (thread) =>
      Object.keys(window.sessionStorage)
        .filter((name) => name.startsWith("dispatch.draft:") && name.includes(thread))
        .map((name) => window.sessionStorage.getItem(name) ?? ""),
    id
  );
}

interface Listed {
  readonly before: { readonly id: string; readonly words: string };
  readonly from: string;
  readonly next: { readonly id: string; readonly words: string };
  readonly pane: Locator;
  readonly to: string;
}

async function openList(
  page: Page,
  surface: Surface,
  seeded: Seeded,
  single: boolean
): Promise<Listed> {
  const width = page.viewportSize()?.width ?? 0;
  if (!single) await page.setViewportSize({ height: 900, width: 1440 });
  else if (width >= 768) await page.setViewportSize({ height: 900, width: 800 });
  await holdReadMarks(page);
  await noteTyping(page);
  await page.goto(surface.address(seeded.key));
  const shownRows = page.locator(surface.root).locator("[data-inbox-row]").filter({
    visible: true,
  });
  await expect(shownRows.first()).toBeVisible();
  const order = await shownRows.evaluateAll((rows) =>
    rows.map((row) => row.getAttribute("data-inbox-row") ?? "")
  );
  const at = Math.min(order.indexOf(seeded.first), order.indexOf(seeded.second));
  const from = order[at] ?? "";
  const to = order[at + 1] ?? "";
  expect([from, to].sort(), `the two threads stand next to each other in ${order}`).toEqual(
    [seeded.first, seeded.second].sort()
  );
  const before = seeded.threads[from];
  const next = seeded.threads[to];
  if (before === undefined || next === undefined) throw new Error("the list has no threads");
  const paneOf = single ? surface.singlePane : surface.pane;
  await page.evaluate((selector) => {
    (window as unknown as { paneOf?: string }).paneOf = selector;
  }, paneOf);
  return { before, from, next, pane: page.locator(paneOf), to };
}

function shows(listed: Listed, words: string): Locator {
  return listed.pane.getByText(words).filter({ visible: true }).first();
}

async function expectNoLetterIn(page: Page, thread: string, where: string): Promise<void> {
  expect(
    (await typedInto(page)).filter((each) => each.drawn.includes(thread)),
    `no letter went into the reply box of ${where}`
  ).toEqual([]);
  expect(
    (await draftsOf(page, thread)).filter((draft) => draft.includes("ha")),
    `no draft of ${where} holds a letter`
  ).toEqual([]);
}

function walkName(walk: Walk): string {
  const layout = walk.single ? "in the single layout" : "beside the list";
  const pause = walk.pause > 0 ? `${walk.pause} ms apart` : "with no pause";
  const read = walk.held ? ", the next thread's read held," : "";
  return `${layout}, j then r and the letters ${pause}${read}`;
}

for (const surface of SURFACES) {
  for (const walk of WALKS) {
    test(`on ${surface.name}, ${walkName(walk)} put the letters in the next thread's reply box and none in the thread before${walk.single ? " @phone" : ""}`, async ({
      page,
    }) => {
      const seeded = await seed();
      const listed = await openList(page, surface, seeded, walk.single);
      await clickRow(page, surface, listed.from);
      await expect(shows(listed, listed.before.words)).toBeVisible();
      await expect(listed.pane.locator(REPLY_BOX)).toBeVisible();
      const reads = walk.held ? await holdThreadReads(page) : undefined;
      await page.keyboard.press("j");
      if (walk.pause > 0) await page.waitForTimeout(walk.pause);
      await page.keyboard.press("r");
      if (walk.pause > 0) await page.waitForTimeout(walk.pause);
      await page.keyboard.type("half a reply", { delay: walk.pause });
      reads?.release();
      await expect(shows(listed, listed.next.words)).toBeVisible();
      await expect(listed.pane.locator(REPLY_BOX)).toHaveValue("half a reply");
      await expect(listed.pane.locator(REPLY_BOX)).toBeFocused();
      await expectNoLetterIn(page, listed.before.id, "the thread before");
      const searched = await searchBox(page, surface).evaluateAll((fields) =>
        fields.map((field) => (field as HTMLInputElement).value)
      );
      expect(
        searched.filter((words) => words !== ""),
        "no letter reached the search"
      ).toEqual([]);
      await expect(page.getByRole("dialog")).toHaveCount(0);
      expect((await getIssue(seeded.key)).priority).toBe(PRIORITY);
    });
  }
}

async function rOnTheFirst(page: Page, surface: Surface, listed: Listed, single: boolean) {
  const row = page.locator(surface.root).locator(`[data-inbox-row="${listed.from}"]`);
  if (single) {
    await row.focus();
    await expect(row).toBeFocused();
  } else {
    await clickRow(page, surface, listed.from);
    await expect(shows(listed, listed.before.words)).toBeVisible();
  }
  await page.keyboard.press("r");
  await expect(shows(listed, listed.before.words)).toBeVisible();
  await expect(listed.pane.locator(REPLY_BOX), "the first thread's read is held").toHaveCount(0);
}

const MOVES = [
  { by: "an arrow key", single: false },
  { by: "a click on the next row", single: false },
  { by: "a click on Back", single: true },
] as const;

for (const surface of SURFACES) {
  for (const move of MOVES) {
    test(`on ${surface.name}, ${move.single ? "in the single layout" : "beside the list"}, r and then ${move.by} before the reply box is drawn leave no letter typed after in the first thread's box or draft${move.single ? " @phone" : ""}`, async ({
      page,
    }) => {
      const seeded = await seed();
      const reads = await holdThreadReads(page);
      const listed = await openList(page, surface, seeded, move.single);
      await rOnTheFirst(page, surface, listed, move.single);
      if (move.by === "an arrow key") await page.keyboard.press("ArrowDown");
      else if (move.by === "a click on the next row") await clickRow(page, surface, listed.to);
      else {
        await page
          .getByRole("button", { exact: true, name: surface.back })
          .filter({ visible: true })
          .click();
      }
      await expect(page.locator("[data-text-hold]")).toHaveCount(0);
      if (!move.single) await expect(shows(listed, listed.next.words)).toBeVisible();
      await page.keyboard.type("half a reply", { delay: 60 });
      reads.release();
      await page.waitForTimeout(500);
      await expectNoLetterIn(page, listed.before.id, "the first thread");
      await expect(page.locator("[data-text-hold]")).toHaveCount(0);
    });
  }

  for (const single of [false, true]) {
    test(`on ${surface.name}, ${single ? "in the single layout" : "beside the list"}, r, letters and Escape, then j and r on the next row and its letters put only the second letters in the second thread${single ? " @phone" : ""}`, async ({
      page,
    }) => {
      const seeded = await seed();
      const reads = await holdThreadReads(page);
      const listed = await openList(page, surface, seeded, single);
      await rOnTheFirst(page, surface, listed, single);
      await page.keyboard.type("ha", { delay: 60 });
      await page.keyboard.press("Escape");
      await expect(page.locator("[data-text-hold]")).toHaveCount(0);
      await page.keyboard.press("j");
      await expect(shows(listed, listed.next.words)).toBeVisible();
      await page.keyboard.press("r");
      await page.keyboard.type("half a reply", { delay: 60 });
      reads.release();
      await expect(listed.pane.locator(REPLY_BOX)).toHaveValue("half a reply");
      await expect(listed.pane.locator(REPLY_BOX)).toBeFocused();
      await expect
        .poll(() => draftsOf(page, listed.next.id), "the second thread keeps its draft")
        .toEqual([expect.stringContaining("half a reply")]);
      await expectNoLetterIn(page, listed.before.id, "the first thread");
    });
  }
}

const ASKED = "Letters asked first: does the answer box take the words typed at once?";

const ASKED_NEXT = "Letters asked second: a question the reader moves to while an answer waits.";

const OPTIONS = [{ label: "Ship" }, { label: "Hold" }];

const QUESTIONS = [
  { decision: false, name: "an ordinary question", reads: /\/api\/v1\/asks\// },
  {
    decision: true,
    name: "a decision whose document is still loading",
    reads: /\/api\/v1\/artifacts\//,
  },
] as const;

type Question = (typeof QUESTIONS)[number];

async function seedQuestions(question: Question): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const title = "Letters typed after Enter";
  const block = (name: string, words: string) =>
    `:::ask{#${name} urgency="med"}\n${words}\n\n- Ship\n- Hold\n:::\n\n`;
  const issue = await createIssue(
    question.decision
      ? {
          project: "CORE",
          spec: `Intro.\n\n${block("writer", ASKED)}Between.\n\n${block("reader", ASKED_NEXT)}After.\n`,
          title,
        }
      : { project: "CORE", title }
  );
  await patchIssue(issue.key, { assignee: "alice", priority: PRIORITY });
  const first = question.decision
    ? await indexedBlockAsk(issue.key, "writer")
    : await createAsk(issue.key, { options: OPTIONS, question: ASKED }, asSession());
  const second = question.decision
    ? await indexedBlockAsk(issue.key, "reader")
    : await createAsk(issue.key, { options: OPTIONS, question: ASKED_NEXT }, asSession());
  return {
    first: first.id,
    key: issue.key,
    second: second.id,
    threads: {
      [first.id]: { id: first.id, words: ASKED },
      [second.id]: { id: second.id, words: ASKED_NEXT },
    },
  };
}

function answerBox(page: Page, id: string): Locator {
  return page.locator(`[data-ask-answer-form="${id}"] [data-ask-answer]`).filter({ visible: true });
}

async function keyOnTheFirst(
  page: Page,
  surface: Surface,
  listed: Listed,
  single: boolean,
  key: string
): Promise<void> {
  const row = page.locator(surface.root).locator(`[data-inbox-row="${listed.from}"]`);
  if (single) {
    await row.focus();
    await expect(row).toBeFocused();
  } else {
    await clickRow(page, surface, listed.from);
    await expect(row).toHaveAttribute("data-inbox-selected", "true");
  }
  await page.keyboard.press(key);
}

async function expectNoLetterInAnswer(page: Page, id: string, where: string): Promise<void> {
  expect(
    (await typedInto(page)).filter((each) => each.answers === id),
    `no letter went into the answer box of ${where}`
  ).toEqual([]);
  expect(
    (await draftsOf(page, id)).filter((draft) => draft.includes("ha")),
    `no draft of ${where} holds a letter`
  ).toEqual([]);
}

async function expectNothingSent(page: Page, surface: Surface, seeded: Seeded): Promise<void> {
  const issue = await getIssue(seeded.key);
  expect(issue.priority, "the issue keeps its priority").toBe(PRIORITY);
  expect(
    (issue.open_asks ?? []).map((ask) => ask.id).sort(),
    "both questions are still open"
  ).toEqual([seeded.first, seeded.second].sort());
  const searched = await searchBox(page, surface).evaluateAll((fields) =>
    fields.map((field) => (field as HTMLInputElement).value)
  );
  expect(
    searched.filter((words) => words !== ""),
    "no letter reached the search"
  ).toEqual([]);
  await expect(page.getByRole("dialog")).toHaveCount(0);
}

const ANSWER_KEYS = [
  { key: "Enter", name: "Enter" },
  { key: "3", name: "the digit for Other" },
] as const;

for (const surface of SURFACES) {
  for (const question of QUESTIONS) {
    for (const single of [false, true]) {
      const layout = single ? "in the single layout" : "beside the list";
      for (const { key, name } of ANSWER_KEYS) {
        test(`on ${surface.name}, ${layout}, ${name} on ${question.name} and the letters typed at 60 ms a key put the letters in its answer box, and nothing is sent${single ? " @phone" : ""}`, async ({
          page,
        }) => {
          const seeded = await seedQuestions(question);
          const reads = await holdThreadReads(page, question.reads);
          const listed = await openList(page, surface, seeded, single);
          await keyOnTheFirst(page, surface, listed, single, key);
          await page.keyboard.type("half a reply", { delay: 60 });
          reads.release();
          await expect(answerBox(page, listed.from)).toHaveValue("half a reply");
          await expect(answerBox(page, listed.from)).toBeFocused();
          if (key !== "Enter") {
            await expect(
              page
                .locator(`[data-ask-card="${listed.from}"]`)
                .getByRole("radio", { name: /other/iu })
                .filter({ visible: true })
            ).toBeChecked();
          }
          expect(
            (await typedInto(page)).filter((each) => each.answers !== listed.from),
            "no letter went into another box"
          ).toEqual([]);
          await expect(page.locator("[data-text-hold]")).toHaveCount(0);
          await expectNothingSent(page, surface, seeded);
        });
      }
    }

    if (surface.answersAtOnce && !question.decision) continue;

    for (const move of MOVES) {
      test(`on ${surface.name}, ${move.single ? "in the single layout" : "beside the list"}, Enter on ${question.name} and then ${move.by} before the answer box is drawn leave no letter typed after in its answer box or draft${move.single ? " @phone" : ""}`, async ({
        page,
      }) => {
        const seeded = await seedQuestions(question);
        const reads = await holdThreadReads(page, question.reads);
        const listed = await openList(page, surface, seeded, move.single);
        await keyOnTheFirst(page, surface, listed, move.single, "Enter");
        await expect(answerBox(page, listed.from), "its answer box is not drawn yet").toHaveCount(
          0
        );
        if (move.by === "an arrow key") await page.keyboard.press("ArrowDown");
        else if (move.by === "a click on the next row") await clickRow(page, surface, listed.to);
        else {
          await page
            .getByRole("button", { exact: true, name: surface.back })
            .filter({ visible: true })
            .click();
        }
        await expect(page.locator("[data-text-hold]")).toHaveCount(0);
        await page.keyboard.type("half a reply", { delay: 60 });
        reads.release();
        await page.waitForTimeout(500);
        await expectNoLetterInAnswer(page, listed.from, "the first question");
        await expect(page.locator("[data-text-hold]")).toHaveCount(0);
      });
    }

    for (const single of [false, true]) {
      test(`on ${surface.name}, ${single ? "in the single layout" : "beside the list"}, Enter on ${question.name}, letters and Escape, then j and Enter on the next question and its letters put only the second letters in its answer box${single ? " @phone" : ""}`, async ({
        page,
      }) => {
        const seeded = await seedQuestions(question);
        const reads = await holdThreadReads(page, question.reads);
        const listed = await openList(page, surface, seeded, single);
        await keyOnTheFirst(page, surface, listed, single, "Enter");
        await page.keyboard.type("ha", { delay: 60 });
        await expect(answerBox(page, listed.from), "its answer box is not drawn yet").toHaveCount(
          0
        );
        await page.keyboard.press("Escape");
        await expect(page.locator("[data-text-hold]")).toHaveCount(0);
        await page.keyboard.press("j");
        if (!single) {
          await expect(
            page.locator(surface.root).locator(`[data-inbox-row="${listed.to}"]`)
          ).toHaveAttribute("data-inbox-selected", "true");
        }
        await page.keyboard.press("Enter");
        await page.keyboard.type("half a reply", { delay: 60 });
        reads.release();
        await expect(answerBox(page, listed.to)).toHaveValue("half a reply");
        await expect(answerBox(page, listed.to)).toBeFocused();
        await expectNoLetterInAnswer(page, listed.from, "the first question");
        await expectNothingSent(page, surface, seeded);
      });
    }
  }
}
