/** @stack real
 *  The letters a reader types at once after r on a thread whose read is still on its way, on the
 *  Inbox and on an issue's Threads tab: they wait for the thread's reply box and nothing else
 *  takes them. */

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, getIssue, patchIssue } from "./api";
import { indexedBlockAsk } from "./editor";
import {
  agentRowId,
  asSession,
  holdReadMarks,
  OTHER_SESSION,
  replyRowId,
  seedAgentThread,
  seedAskThread,
  seedCommentThread,
  seedMessageThread,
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
  readonly back: string;
  readonly name: string;
  readonly pane: string;
  readonly root: string;
  readonly singlePane: string;
}

const SURFACES: readonly Surface[] = [
  {
    address: () => "/",
    back: "Back to the Inbox list",
    name: "the Inbox",
    pane: "[data-testid='inbox-pane']",
    root: "#main-content",
    singlePane: "[data-testid='inbox-reading-view']",
  },
  {
    address: (key) => `${buildIssuePath({ key, kind: "threads" })}?threads=1`,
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

async function holdThreadReads(
  page: Page,
  reads: RegExp = /\/api\/v1\/comments\//
): Promise<HeldReads> {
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

interface BoxState {
  readonly caret: number;
  readonly focused: boolean;
  readonly same: boolean;
  readonly top: number;
  readonly value: string;
}

async function boxState(page: Page, surface: Surface, note = false): Promise<BoxState> {
  return page.evaluate(
    ({ box, note }) => {
      const seen = window as unknown as { notedBox?: Element | null };
      const element = document.querySelector<HTMLTextAreaElement>(box);
      if (note) seen.notedBox = element;
      return {
        caret: element?.selectionStart ?? -1,
        focused: element !== null && document.activeElement === element,
        same: element !== null && seen.notedBox === element,
        top: element?.getBoundingClientRect().top ?? Number.NaN,
        value: element?.value ?? "",
      };
    },
    { box: `${surface.pane} ${REPLY_BOX}`, note }
  );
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
    await expect(replyBox(page, surface), "the read is still held").toHaveValue("half a reply");
    await expect(replyBox(page, surface)).toBeFocused();
    const before = await boxState(page, surface, true);
    reads.release();
    await expect(
      page.locator(surface.pane).getByText("The first thread's reply.").first()
    ).toBeVisible();
    const after = await boxState(page, surface);
    console.log(`MEASURE ${"box across the read"} ${JSON.stringify({ after, before })}`);
    expect(after.same, "the box is the same element").toBe(true);
    expect(after.focused).toBe(true);
    expect(after.caret).toBe("half a reply".length);
    expect(after.value).toBe("half a reply");
    await expect(searchBox(page, surface)).toHaveValue("");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    expect((await getIssue(seeded.key)).priority).toBe(PRIORITY);
    await page.keyboard.press("Control+z");
    const undone = await boxState(page, surface);
    console.log(`MEASURE ${"after undo"} ${JSON.stringify(undone)}`);
    expect(undone.value, "undo takes back typed letters").not.toBe("half a reply");
  });

  test(`on ${surface.name}, the letters typed with no pause after r on a thread whose read is held arrive in its reply box, and no key of the page takes one`, async ({
    page,
  }) => {
    const seeded = await seed();
    const reads = await openSlowly(page, surface, seeded);
    await page.keyboard.press("r");
    await page.keyboard.type("half a reply");
    await expect(replyBox(page, surface), "the read is still held").toHaveValue("half a reply");
    reads.release();
    await expect(
      page.locator(surface.pane).getByText("The first thread's reply.").first()
    ).toBeVisible();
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
    await expect(
      page.locator(surface.pane).getByText("The first thread's reply.").first()
    ).toBeVisible();
    await expect(replyBox(page, surface)).toHaveCount(1);
    await expect(replyBox(page, surface), "the thread keeps its own letters").toHaveValue("ha");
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
    await expect
      .poll(
        () => draftsOf(page, seeded.threads[seeded.first]?.id ?? ""),
        "the first thread keeps its letters"
      )
      .toEqual([expect.stringContaining("ha")]);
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
  await expect(
    listed.pane.locator(REPLY_BOX),
    "the box is there while the read is held"
  ).toBeFocused();
}

const MOVES = [
  { by: "Escape and an arrow key", single: false },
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
      if (move.by === "Escape and an arrow key") {
        await page.keyboard.press("Escape");
        await page.keyboard.press("ArrowDown");
      } else if (move.by === "a click on the next row") await clickRow(page, surface, listed.to);
      else {
        await page
          .getByRole("button", { exact: true, name: surface.back })
          .filter({ visible: true })
          .click();
      }
      if (!move.single) await expect(shows(listed, listed.next.words)).toBeVisible();
      await page.keyboard.type("half a reply", { delay: 60 });
      reads.release();
      await page.waitForTimeout(500);
      await expectNoLetterIn(page, listed.before.id, "the first thread");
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
      expect(
        (await typedInto(page))
          .filter((each) => each.drawn.includes(listed.before.id))
          .map((each) => each.value),
        "the first thread took only its own letters"
      ).toEqual(["h", "ha"]);
      expect(
        (await draftsOf(page, listed.before.id)).filter((draft) => draft.includes("half")),
        "no draft of the first thread holds the second letters"
      ).toEqual([]);
    });
  }
}

interface KindSeed {
  readonly reply: string;
  readonly row: string;
  readonly words: string;
}

interface Kind {
  readonly inboxOnly: boolean;
  readonly name: string;
  readonly reads: RegExp;
  readonly seed: (key: string) => Promise<KindSeed>;
}

const KINDS: readonly Kind[] = [
  {
    inboxOnly: false,
    name: "a message thread",
    reads: /\/api\/v1\/issues\/[^/]+\/messages\//,
    seed: async (key) => {
      const words = "Kinds: where is the nightly build?";
      return {
        reply: "On the mirror.",
        row: replyRowId(await seedMessageThread(key, words, "On the mirror.")),
        words,
      };
    },
  },
  {
    inboxOnly: true,
    name: "an agent conversation",
    reads: /\/api\/v1\/agents\/[^/]+\/messages/,
    seed: async () => {
      const words = "Kinds: what is the rollout status?";
      return {
        reply: "Green and steady.",
        row: agentRowId(await seedAgentThread({ body: words, replies: ["Green and steady."] })),
        words,
      };
    },
  },
  {
    inboxOnly: false,
    name: "a question's thread",
    reads: /\/api\/v1\/asks\//,
    seed: async (key) => {
      const words = "Kinds: which window does the mirror replay?";
      return {
        reply: "Noted and filed.",
        row: replyRowId(await seedAskThread(key, words, "Noted and filed.")),
        words,
      };
    },
  },
];

for (const surface of SURFACES) {
  for (const kind of KINDS) {
    if (kind.inboxOnly && surface.name !== "the Inbox") continue;
    test(`on ${surface.name}, r on ${kind.name} whose read is held and letters at 60 ms a key go into its reply box at once`, async ({
      page,
    }) => {
      await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Letters by kind" });
      await patchIssue(issue.key, { assignee: "alice", priority: PRIORITY });
      const seeded = await kind.seed(issue.key);
      await page.setViewportSize({ height: 900, width: 1440 });
      await holdReadMarks(page);
      const reads = await holdThreadReads(page, kind.reads);
      await page.goto(surface.address(issue.key));
      await clickRow(page, surface, seeded.row);
      await reads.asked;
      await expect(page.locator(surface.pane).getByText(seeded.words).first()).toBeVisible();
      await page.keyboard.press("r");
      await page.keyboard.type("half a reply", { delay: 60 });
      const before = await boxState(page, surface, true);
      console.log(`MEASURE ${"box while held"} ${JSON.stringify(before)}`);
      await expect(replyBox(page, surface), "the box is there while the read is held").toHaveValue(
        "half a reply"
      );
      reads.release();
      await expect(page.locator(surface.pane).getByText(seeded.reply).first()).toBeVisible();
      const after = await boxState(page, surface);
      test
        .info()
        .annotations.push({ description: JSON.stringify(after), type: "box after the read" });
      expect(after.same, "the box is the same element").toBe(true);
      expect(after.focused).toBe(true);
      expect(after.value).toBe("half a reply");
      await expect(searchBox(page, surface)).toHaveValue("");
      await expect(page.getByRole("dialog")).toHaveCount(0);
    });
  }
}

for (const surface of SURFACES) {
  for (const single of [false, true]) {
    test(`on ${surface.name}, ${single ? "in the single layout" : "beside the list"}, the reply box drawn before the read stays the same element with its caret when the read lands${single ? " @phone" : ""}`, async ({
      page,
    }) => {
      const seeded = await seed();
      const reads = await holdThreadReads(page);
      const listed = await openList(page, surface, seeded, single);
      await rOnTheFirst(page, surface, listed, single);
      await page.keyboard.type("half a reply", { delay: 60 });
      await page.keyboard.press("ArrowLeft");
      const box = listed.pane.locator(REPLY_BOX);
      const state = () =>
        box.evaluate((element) => {
          const seen = window as unknown as { notedBox?: Element };
          seen.notedBox ??= element;
          const field = element as HTMLTextAreaElement;
          return {
            caret: field.selectionStart,
            focused: document.activeElement === field,
            same: seen.notedBox === field,
            top: Math.round(field.getBoundingClientRect().top),
            value: field.value,
          };
        });
      const before = await state();
      reads.release();
      await expect(
        shows(
          listed,
          listed.before.words === FIRST ? "The first thread's reply." : "The second thread's reply."
        )
      ).toBeVisible();
      const after = await state();
      console.log(
        `MEASURE layout ${single ? "single" : "beside"} ${JSON.stringify({ after, before })}`
      );
      expect(after.same, "the box is the same element").toBe(true);
      expect(after.focused).toBe(true);
      expect(after.caret, "the caret stays where the reader put it").toBe(
        "half a reply".length - 1
      );
      expect(after.value).toBe("half a reply");
    });
  }
}

const ASKED = "Card first: does the answer box take the words typed at once?";

const ASKED_NEXT = "Card second: a question the reader moves to while an answer waits.";

const QUESTIONS = [
  { decision: false, name: "an ordinary question", reads: /\/api\/v1\/asks\// },
  { decision: true, name: "a decision whose document is held", reads: /\/api\/v1\/artifacts\// },
] as const;

type Question = (typeof QUESTIONS)[number];

async function seedQuestions(question: Question): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const title = "Card drawn before its read";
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
  const options = [{ label: "Ship" }, { label: "Hold" }];
  const first = question.decision
    ? await indexedBlockAsk(issue.key, "writer")
    : await createAsk(issue.key, { options, question: ASKED }, asSession());
  const second = question.decision
    ? await indexedBlockAsk(issue.key, "reader")
    : await createAsk(issue.key, { options, question: ASKED_NEXT }, asSession());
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
      const card = document.querySelector(`[data-ask-card="${id}"]`);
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

const CARD_KEYS = [
  { key: "Enter", letters: true, name: "Enter" },
  { key: "1", letters: false, name: "the digit for an option" },
  { key: "3", letters: true, name: "the digit for Other" },
] as const;

for (const surface of SURFACES) {
  for (const question of QUESTIONS) {
    for (const single of [false, true]) {
      for (const each of CARD_KEYS) {
        test(`card at once: on ${surface.name}, ${single ? "in the single layout" : "beside the list"}, ${each.name} on ${question.name}, read held, acts at once${single ? " @phone" : ""}`, async ({
          page,
        }) => {
          const seeded = await seedQuestions(question);
          const reads = await holdThreadReads(page, question.reads);
          const listed = await openList(page, surface, seeded, single);
          const row = page.locator(surface.root).locator(`[data-inbox-row="${listed.from}"]`);
          if (single) {
            await row.focus();
          } else {
            await clickRow(page, surface, listed.from);
            await expect(row).toHaveAttribute("data-inbox-selected", "true");
          }
          await page.keyboard.press(each.key);
          if (each.letters) await page.keyboard.type("half a reply");
          const held = await answerState(page, listed.from, true);
          console.log(
            `MEASURE card ${surface.name} ${single ? "single" : "beside"} ${question.decision ? "decision" : "ordinary"} ${each.key} held ${JSON.stringify(held)}`
          );
          reads.release();
          await page.waitForTimeout(1_500);
          const after = await answerState(page, listed.from);
          console.log(
            `MEASURE card ${surface.name} ${single ? "single" : "beside"} ${question.decision ? "decision" : "ordinary"} ${each.key} after ${JSON.stringify(after)}`
          );
          if (each.letters) {
            expect(held.value, "the answer box takes the letters while the read is held").toBe(
              "half a reply"
            );
            expect(after.same, "the same answer box after the read").toBe(true);
            expect(after.focused).toBe(true);
            expect(after.value).toBe("half a reply");
          } else {
            expect(held.picked, "the option is picked while the read is held").toEqual(["Ship"]);
          }
          const issue = await getIssue(seeded.key);
          expect(issue.priority, "the issue keeps its priority").toBe(PRIORITY);
          expect((issue.open_asks ?? []).map((ask) => ask.id).sort(), "nothing is sent").toEqual(
            [seeded.first, seeded.second].sort()
          );
        });
      }
    }
  }
}

for (const surface of SURFACES) {
  test(`card at once: on ${surface.name}, r on a question's thread, read held, takes the letters at once`, async ({
    page,
  }) => {
    await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "A question's thread" });
    await patchIssue(issue.key, { assignee: "alice", priority: PRIORITY });
    const words = "Card thread: which window does the mirror replay?";
    await seedAskThread(issue.key, words, "Noted and filed.");
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    const reads = await holdThreadReads(page, /\/api\/v1\/asks\//);
    await page.goto(surface.address(issue.key));
    await page
      .locator(surface.root)
      .locator("[data-inbox-row]")
      .filter({ hasText: words })
      .locator('time[data-list-part="age"]')
      .first()
      .click();
    await expect(page.locator(surface.pane).getByText(words).first()).toBeVisible();
    await page.keyboard.press("r");
    await page.keyboard.type("half a reply");
    const held = await boxState(page, surface, true);
    console.log(`MEASURE question thread ${surface.name} held ${JSON.stringify(held)}`);
    reads.release();
    await page.waitForTimeout(1_500);
    const after = await boxState(page, surface);
    console.log(`MEASURE question thread ${surface.name} after ${JSON.stringify(after)}`);
    expect(held.value, "the reply box takes the letters while the read is held").toBe(
      "half a reply"
    );
    expect(after.same).toBe(true);
    expect(after.focused).toBe(true);
  });
}
