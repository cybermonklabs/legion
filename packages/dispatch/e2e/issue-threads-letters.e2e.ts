/** @stack real
 *  The reply box of a comment thread, a message thread or an agent conversation that a reader
 *  opens with r while its read is still on its way, on the Inbox and on an issue's Threads tab:
 *  the box stands at once and takes the letters typed at once, Send waits for the read, and the
 *  box keeps its element, words and caret when the read lands. On the Threads tab a question's card
 *  comes at once from the tab's list, so its reply box takes the letters at once and its Reply
 *  waits for the read; on the Inbox a question's thread still draws its box with the card, after
 *  the read. */

import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import { untilRoutesSeeRequests } from "./held-press";
import {
  agentRowId,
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

const FIRST_REPLY = "The first thread's reply.";

const SECOND = "Letters second: a thread the reader moves to while a reply waits.";

const SECOND_REPLY = "The second thread's reply.";

const REPLY_BOX = ":is([data-inbox-thread-body], [data-held-foot]) textarea";

const COMMENT_READS = /\/api\/v1\/comments\//;

const AGENT_LIST_READS = /\/api\/v2\/agents\/[^/]+\/comments/;

const SENT = /\/comments$/;

const SEND_WAITS = "Send waits until the thread loads.";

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
  const second = await seedCommentThread(issue.key, SECOND, SECOND_REPLY);
  const first = await seedCommentThread(issue.key, FIRST, FIRST_REPLY);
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
  readonly questionRow: (askId: string) => string;
  readonly root: string;
  readonly singlePane: string;
}

const SURFACES: readonly Surface[] = [
  {
    address: () => "/",
    back: "Back to the Inbox list",
    name: "the Inbox",
    pane: "[data-testid='inbox-pane']",
    questionRow: replyRowId,
    root: "#main-content",
    singlePane: "[data-testid='inbox-reading-view']",
  },
  {
    address: (key) => `${buildIssuePath({ key, kind: "threads" })}?threads=1`,
    back: "Back to the issue's threads",
    name: "the Threads tab",
    pane: "#issue-threads-panel [data-testid='inbox-pane']",
    questionRow: (askId) => askId,
    root: "#issue-threads-panel",
    singlePane: "#issue-threads-panel",
  },
];

interface HeldReads {
  readonly asked: Promise<void>;
  readonly letThrough: () => void;
  readonly refuse: (status: number) => void;
  readonly release: () => void;
  readonly waiting: () => number;
}

async function holdThreadReads(page: Page, reads: RegExp = COMMENT_READS): Promise<HeldReads> {
  const asked = Promise.withResolvers<void>();
  const gate = Promise.withResolvers<void>();
  let refusal: number | undefined;
  let waiting = 0;
  await page.route(reads, async (route) => {
    if (route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    asked.resolve();
    waiting += 1;
    await gate.promise;
    waiting -= 1;
    if (refusal === undefined) await route.fallback();
    else {
      await route.fulfill({
        json: { code: "TEST_REFUSED", error: "the thread's read is refused" },
        status: refusal,
      });
    }
  });
  return {
    asked: asked.promise,
    letThrough: () => {
      refusal = undefined;
    },
    refuse: (status) => {
      refusal = status;
      gate.resolve();
    },
    release: () => gate.resolve(),
    waiting: () => waiting,
  };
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
  readonly value: string;
}

async function boxState(page: Page, pane: string, note = false): Promise<BoxState> {
  return page.evaluate(
    ({ box, note }) => {
      const seen = window as unknown as { notedBox?: Element | null };
      const element = document.querySelector<HTMLTextAreaElement>(box);
      if (note) seen.notedBox = element;
      return {
        caret: element?.selectionStart ?? -1,
        focused: element !== null && document.activeElement === element,
        same: element !== null && seen.notedBox === element,
        value: element?.value ?? "",
      };
    },
    { box: `${pane} ${REPLY_BOX}`, note }
  );
}

function searchBox(page: Page, surface: Surface): Locator {
  return page.locator(surface.root).locator("[data-control='search-box']");
}

function watchSends(page: Page): () => number {
  let sent = 0;
  page.on("request", (request) => {
    if (request.method() === "POST" && SENT.test(new URL(request.url()).pathname)) sent += 1;
  });
  return () => sent;
}

function watchReadMarks(page: Page, threadId: string): () => number {
  let marks = 0;
  page.on("request", (request) => {
    if (
      request.method() !== "GET" &&
      new URL(request.url()).pathname === `/api/v1/me/threads/${threadId}/read`
    ) {
      marks += 1;
    }
  });
  return () => marks;
}

function sendButton(pane: Locator): Locator {
  return pane.getByRole("button", { exact: true, name: "Send" });
}

for (const surface of SURFACES) {
  // SLOW(>=2s): one issue and two threads seeded, the first thread's read held until the letters are in.
  test(`main case: on ${surface.name}, r and then letters typed 60 ms apart while the thread's read is delayed all stand in its reply box, in order, nothing is sent, and the box keeps its element, caret and letters when the read lands`, async ({
    page,
  }) => {
    const seeded = await seed();
    const sent = watchSends(page);
    const reads = await openSlowly(page, surface, seeded);
    await page.keyboard.press("r");
    await page.keyboard.type("half a reply", { delay: 60 });
    await expect(replyBox(page, surface), "the read is still held").toHaveValue("half a reply");
    expect(sent(), "nothing is sent while the read is held").toBe(0);
    await expect(replyBox(page, surface)).toBeFocused();
    await expect(inThread(page.locator(surface.pane), FIRST_REPLY)).toHaveCount(0);
    await boxState(page, surface.pane, true);
    reads.release();
    await expect(inThread(page.locator(surface.pane), FIRST_REPLY).first()).toBeVisible();
    expect(await boxState(page, surface.pane)).toEqual({
      caret: "half a reply".length,
      focused: true,
      same: true,
      value: "half a reply",
    });
    await expect(searchBox(page, surface)).toHaveValue("");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    expect((await getIssue(seeded.key)).priority).toBe(PRIORITY);
    await page.waitForTimeout(500);
    expect(sent(), "nothing is sent when the read lands").toBe(0);
  });

  // SLOW(>=2s): one issue and two threads seeded, the first thread's read held until the letters are in.
  test(`on ${surface.name}, the letters typed with no pause after r on a thread whose read is held go into its reply box, and no key of the page takes one`, async ({
    page,
  }) => {
    const seeded = await seed();
    const reads = await openSlowly(page, surface, seeded);
    await page.keyboard.press("r");
    await page.keyboard.type("half a reply");
    await expect(replyBox(page, surface), "the read is still held").toHaveValue("half a reply");
    reads.release();
    await expect(inThread(page.locator(surface.pane), FIRST_REPLY).first()).toBeVisible();
    await expect(replyBox(page, surface)).toHaveValue("half a reply");
    await expect(replyBox(page, surface)).toBeFocused();
    await expect(searchBox(page, surface)).toHaveValue("");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    expect((await getIssue(seeded.key)).priority).toBe(PRIORITY);
  });

  // SLOW(>=2s): one issue and two threads seeded, the first thread's read held past a click in the search box.
  test(`on ${surface.name}, letters typed after r stay in the thread's box when the reader clicks into the search box while the read is held, and the landing read takes the focus nowhere`, async ({
    page,
  }) => {
    const seeded = await seed();
    const reads = await openSlowly(page, surface, seeded);
    await page.keyboard.press("r");
    await page.keyboard.type("ha", { delay: 60 });
    await searchBox(page, surface).click();
    reads.release();
    await expect(inThread(page.locator(surface.pane), FIRST_REPLY).first()).toBeVisible();
    await expect(replyBox(page, surface)).toHaveCount(1);
    await expect(replyBox(page, surface), "the thread keeps its own letters").toHaveValue("ha");
    await expect(searchBox(page, surface)).toBeFocused();
    await expect(searchBox(page, surface)).toHaveValue("");
  });
}

interface Walk {
  readonly held: boolean;
  readonly pause: number;
  readonly single: boolean;
}

const WALKS: readonly Walk[] = [false, true].flatMap((single) =>
  [60, 0].map((pause) => ({ held: true, pause, single }))
);

interface Typed {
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
        if (!(box instanceof HTMLTextAreaElement)) return;
        const pane = seen.paneOf === undefined ? null : document.querySelector(seen.paneOf);
        typed.push({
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
  readonly paneOf: string;
  readonly to: string;
}

async function setLayout(page: Page, single: boolean): Promise<void> {
  const width = page.viewportSize()?.width ?? 0;
  if (!single) await page.setViewportSize({ height: 900, width: 1440 });
  else if (width >= 768) await page.setViewportSize({ height: 900, width: 800 });
}

async function openList(
  page: Page,
  surface: Surface,
  seeded: Seeded,
  single: boolean
): Promise<Listed> {
  await setLayout(page, single);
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
  return { before, from, next, pane: page.locator(paneOf), paneOf, to };
}

function shows(listed: Listed, words: string): Locator {
  return listed.pane.getByText(words).filter({ visible: true }).first();
}

function inThread(pane: Locator, words: string): Locator {
  return pane.locator("[data-inbox-thread-body]").getByText(words);
}

function replyOf(words: string): string {
  return words === FIRST ? FIRST_REPLY : SECOND_REPLY;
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
    if (walk.single !== (surface.name === "the Threads tab")) continue;
    // SLOW(>=2s): one issue and two threads seeded, the list walked with j and the next thread's read held in half the rows.
    test(`on ${surface.name}, ${walkName(walk)} put the letters in the next thread's reply box and none in the thread before${walk.single ? " @phone" : ""}`, async ({
      page,
    }) => {
      const seeded = await seed();
      const listed = await openList(page, surface, seeded, walk.single);
      await clickRow(page, surface, listed.from);
      await expect(shows(listed, listed.before.words)).toBeVisible();
      await expect(listed.pane.locator(REPLY_BOX)).toBeVisible();
      const reads = walk.held ? await holdThreadReads(page) : undefined;
      if (reads !== undefined) await untilRoutesSeeRequests(page);
      await page.keyboard.press("j");
      if (walk.pause > 0) await page.waitForTimeout(walk.pause);
      await page.keyboard.press("r");
      if (walk.pause > 0) await page.waitForTimeout(walk.pause);
      await page.keyboard.type("half a reply", { delay: walk.pause });
      reads?.release();
      await expect(shows(listed, listed.next.words)).toBeVisible();
      await expect(inThread(listed.pane, replyOf(listed.next.words)).first()).toBeVisible();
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
  await expect(listed.pane.locator(REPLY_BOX)).toBeFocused();
}

const MOVES = [
  { by: "a click on the next row", single: false },
  { by: "a click on Back", single: true },
] as const;

for (const surface of SURFACES) {
  for (const move of MOVES) {
    // SLOW(>=2s): one issue and two threads seeded, the first thread left while its read is held.
    test(`on ${surface.name}, ${move.single ? "in the single layout" : "beside the list"}, r, letters and then ${move.by} while the read is held keep the letters in the first thread's draft, and its landing read sends it no read mark and takes the caret nowhere${move.single ? " @phone" : ""}`, async ({
      page,
    }) => {
      const seeded = await seed();
      const reads = await holdThreadReads(page);
      const listed = await openList(page, surface, seeded, move.single);
      const marks = watchReadMarks(page, listed.before.id);
      const nextMarks = watchReadMarks(page, listed.next.id);
      await rOnTheFirst(page, surface, listed, move.single);
      await page.keyboard.type("ha", { delay: 60 });
      if (move.by === "a click on the next row") await clickRow(page, surface, listed.to);
      else {
        await page
          .getByRole("button", { exact: true, name: surface.back })
          .filter({ visible: true })
          .click();
      }
      if (!move.single) await expect(shows(listed, listed.next.words)).toBeVisible();
      const away = await page.evaluate(() => {
        const at = document.activeElement;
        (window as unknown as { leftTo?: Element | null }).leftTo = at;
        return at?.tagName ?? "";
      });
      reads.release();
      await expect.poll(() => reads.waiting(), "the held reads go on").toBe(0);
      if (!move.single) {
        await expect(inThread(listed.pane, replyOf(listed.next.words)).first()).toBeVisible();
        await expect(listed.pane.locator(REPLY_BOX)).toHaveValue("");
        await expect
          .poll(nextMarks, {
            message: "the thread the reader moved to is marked read",
            timeout: 30_000,
          })
          .toBeGreaterThan(0);
      } else await page.waitForTimeout(1_000);
      expect(
        await page.evaluate(
          () => (window as unknown as { leftTo?: Element | null }).leftTo === document.activeElement
        ),
        `the focus stays on the ${away} the reader moved it to`
      ).toBe(true);
      expect(marks(), "no read mark for the thread the reader left").toBe(0);
      await expect
        .poll(() => draftsOf(page, listed.before.id), "the first thread keeps its letters")
        .toEqual([expect.stringContaining("ha")]);
      expect(
        (await typedInto(page))
          .filter((each) => each.drawn.includes(listed.before.id))
          .map((each) => each.value),
        "the first thread took only its own letters"
      ).toEqual(["h", "ha"]);
    });
  }
}

interface KeyRow {
  readonly keys: readonly string[];
  readonly name: string;
  readonly text: string;
}

const KEY_ROWS: readonly KeyRow[] = [
  { keys: ["Escape"], name: "Escape in the empty box", text: "" },
  { keys: ["Escape", "ArrowDown"], name: "Escape and ArrowDown from the empty box", text: "" },
  { keys: ["Escape"], name: "Escape in the box with text", text: "ha" },
  { keys: ["ArrowLeft"], name: "ArrowLeft in the box with text", text: "ha" },
  { keys: ["ArrowUp"], name: "ArrowUp in the box with text", text: "ha" },
  { keys: ["ArrowDown"], name: "ArrowDown in the box with text", text: "ha" },
  { keys: ["ArrowDown"], name: "ArrowDown in the empty box", text: "" },
  { keys: ["Control+z"], name: "Control+z in the box with text", text: "ha" },
  { keys: ["Tab"], name: "Tab in the box with text", text: "ha" },
  { keys: ["Control+Enter"], name: "Control+Enter in the box with text", text: "ha" },
];

interface KeyState {
  readonly caret: number | null;
  readonly focus: string;
  readonly open: string;
  readonly sent: number;
  readonly value: string | null;
}

async function keyState(page: Page, listed: Listed, sent: number): Promise<KeyState> {
  const shown = await page.evaluate(
    ({ box, first, pane, second }) => {
      const at = document.activeElement;
      const view = document.querySelector(pane);
      const field = view?.querySelector<HTMLTextAreaElement>(box) ?? null;
      const describe = (): string => {
        if (at === null || at === document.body) return "nothing";
        if (field !== null && at === field) return "the reply box";
        const row = at.closest("[data-inbox-row]")?.getAttribute("data-inbox-row");
        if (row !== null && row !== undefined) {
          return `${at.matches("[data-inbox-row]") ? "" : `${at.tagName} in `}the row ${row}`;
        }
        const id = at.getAttribute("data-testid");
        if (id !== null) return id;
        return `${at.tagName} ${at.getAttribute("aria-label") ?? at.textContent?.trim().slice(0, 30) ?? ""}`;
      };
      const open = view?.querySelector("[data-inbox-thread]")?.getAttribute("data-inbox-thread");
      return {
        caret: field === null ? null : field.selectionStart,
        focus: describe(),
        open: open === first ? "first" : open === second ? "second" : "none",
        value: field?.value ?? null,
      };
    },
    {
      box: REPLY_BOX,
      first: listed.before.id,
      pane: listed.paneOf,
      second: listed.next.id,
    }
  );
  const focus = shown.focus
    .replaceAll(listed.from, "of the first thread")
    .replaceAll(listed.to, "of the second thread");
  return { ...shown, focus, sent };
}

async function steadyKeyState(page: Page, listed: Listed, sent: () => number): Promise<KeyState> {
  let last = "";
  let state: KeyState | undefined;
  await expect
    .poll(
      async () => {
        state = await keyState(page, listed, sent());
        const now = JSON.stringify(state);
        const same = now === last;
        last = now;
        return same;
      },
      { intervals: [400], message: "the page settles after the keys" }
    )
    .toBe(true);
  if (state === undefined) throw new Error("no state was read");
  return state;
}

async function pressRow(
  page: Page,
  surface: Surface,
  seeded: Seeded,
  single: boolean,
  row: KeyRow,
  held: boolean
): Promise<KeyState> {
  const reads = held ? await holdThreadReads(page) : undefined;
  const listed = await openList(page, surface, seeded, single);
  const sent = watchSends(page);
  const first = page.locator(surface.root).locator(`[data-inbox-row="${listed.from}"]`);
  const reply = inThread(listed.pane, replyOf(listed.before.words));
  if (single) {
    await first.focus();
    await expect(first).toBeFocused();
  } else {
    await clickRow(page, surface, listed.from);
    await expect(shows(listed, listed.before.words)).toBeVisible();
    if (!held) await expect(reply.first()).toBeVisible();
  }
  await page.keyboard.press("r");
  if (reads !== undefined) {
    await reads.asked;
    await expect(reply).toHaveCount(0);
  } else await expect(reply.first()).toBeVisible();
  await expect(listed.pane.locator(REPLY_BOX)).toBeFocused();
  if (row.text !== "") await page.keyboard.type(row.text, { delay: 30 });
  for (const key of row.keys) await page.keyboard.press(key);
  if (reads !== undefined) {
    const sentBefore = sent();
    reads.release();
    await expect.poll(() => reads.waiting(), "the held reads go on").toBe(0);
    expect(sent(), "a press while the read was held sent nothing").toBe(sentBefore);
  }
  return steadyKeyState(page, listed, sent);
}

for (const surface of SURFACES) {
  if (surface.name !== "the Inbox") continue;
  for (const single of [false, true]) {
    // SLOW(>=2s): ten keys pressed twice each on a page loaded anew, once with the thread's read held and once after it.
    test(`on ${surface.name}, ${single ? "in the single layout" : "beside the list"}, each key after r does with the thread's read held what it does after the read: Escape in the empty box, Escape and ArrowDown, Escape with text, the arrows, Control+z, Tab and Control+Enter`, async ({
      page,
    }) => {
      test.setTimeout(240_000);
      const seeded = await seed();
      const pressed = async (row: KeyRow, held: boolean) => {
        const tab = await page.context().newPage();
        try {
          return await pressRow(tab, surface, seeded, single, row, held);
        } finally {
          await tab.close();
        }
      };
      for (const row of KEY_ROWS) {
        const held = await pressed(row, true);
        const done = await pressed(row, false);
        console.log(
          `KEYS ${surface.name} | ${single ? "single" : "beside"} | ${row.name} | held ${JSON.stringify(held)} | read ${JSON.stringify(done)}`
        );
        if (row.keys.includes("Control+Enter")) {
          expect(held, `${row.name}: with the read held Send waits and keeps the words`).toEqual({
            ...done,
            caret: row.text.length,
            sent: 0,
            value: row.text,
          });
          expect(done.sent, `${row.name}: after the read it sends`).toBe(1);
        } else expect(held, row.name).toEqual(done);
      }
    });
  }
}

interface KindSeed {
  readonly id: string;
  readonly reply: string;
  readonly row: (surface: Surface) => string;
  readonly words: string;
}

interface Kind {
  readonly failure: string;
  readonly inboxOnly: boolean;
  readonly name: string;
  readonly reads: RegExp;
  readonly seed: (key: string) => Promise<KindSeed>;
}

const KINDS: readonly Kind[] = [
  {
    failure: "Could not load this thread.",
    inboxOnly: false,
    name: "a comment thread",
    reads: COMMENT_READS,
    seed: async (key) => {
      const words = "Kinds: which mirror takes the nightly build?";
      const id = await seedCommentThread(key, words, "The east mirror.");
      return { id, reply: "The east mirror.", row: () => replyRowId(id), words };
    },
  },
  {
    failure: "Could not load this thread.",
    inboxOnly: false,
    name: "a message thread",
    reads: COMMENT_READS,
    seed: async (key) => {
      const words = "Kinds: where is the nightly build?";
      const id = await seedMessageThread(key, words, "On the mirror.");
      return { id, reply: "On the mirror.", row: () => replyRowId(id), words };
    },
  },
  {
    failure: "Could not load this conversation.",
    inboxOnly: true,
    name: "an agent conversation",
    reads: AGENT_LIST_READS,
    seed: async () => {
      const words = "Kinds: what is the rollout status?";
      const id = await seedAgentThread({ body: words, replies: ["Green and steady."] });
      return { id, reply: "Green and steady.", row: () => agentRowId(id), words };
    },
  },
];

async function seedKind(kind: Kind): Promise<{ readonly key: string; readonly thread: KindSeed }> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Letters by kind" });
  await patchIssue(issue.key, { assignee: "alice", priority: PRIORITY });
  return { key: issue.key, thread: await kind.seed(issue.key) };
}

async function openKind(
  page: Page,
  surface: Surface,
  kind: Kind
): Promise<{ readonly pane: Locator; readonly reads: HeldReads; readonly thread: KindSeed }> {
  const { key, thread } = await seedKind(kind);
  await page.setViewportSize({ height: 900, width: 1440 });
  await holdReadMarks(page);
  const reads = await holdThreadReads(page, kind.reads);
  await page.goto(surface.address(key));
  await clickRow(page, surface, thread.row(surface));
  await reads.asked;
  const pane = page.locator(surface.pane);
  await expect(pane.getByText(thread.words).first()).toBeVisible();
  return { pane, reads, thread };
}

for (const surface of SURFACES) {
  for (const kind of KINDS) {
    if (surface.name !== "the Inbox" && kind.name !== "a comment thread") continue;
    // SLOW(>=2s): one thread seeded, its read held while the letters, a click on Send and Control+Enter go in.
    test(`on ${surface.name}, r on ${kind.name} whose read is held draws its reply box at once; neither a click on Send nor Control+Enter sends then, the box says why, and nothing is sent when the read lands until the reader sends`, async ({
      page,
    }) => {
      const sent = watchSends(page);
      const { pane, reads, thread } = await openKind(page, surface, kind);
      await page.keyboard.press("r");
      await page.keyboard.type("half a reply", { delay: 60 });
      await expect(replyBox(page, surface), "the box is there while the read is held").toHaveValue(
        "half a reply"
      );
      await expect(replyBox(page, surface)).toBeFocused();
      await expect(pane.getByText(SEND_WAITS, { exact: true })).toBeVisible();
      await page.keyboard.press("Control+Enter");
      const send = await sendButton(pane).boundingBox();
      if (send === null) throw new Error("the reply box has no Send");
      await page.mouse.click(send.x + send.width / 2, send.y + send.height / 2);
      await page.waitForTimeout(300);
      expect(sent(), "nothing is sent while the read is held").toBe(0);
      await expect(replyBox(page, surface)).toHaveValue("half a reply");
      await replyBox(page, surface).focus();
      await boxState(page, surface.pane, true);
      reads.release();
      await expect(inThread(pane, thread.reply).first()).toBeVisible();
      expect(await boxState(page, surface.pane)).toEqual({
        caret: "half a reply".length,
        focused: true,
        same: true,
        value: "half a reply",
      });
      await expect(pane.getByText(SEND_WAITS, { exact: true })).toHaveCount(0);
      await page.waitForTimeout(1_000);
      expect(sent(), "the landing read sends nothing by itself").toBe(0);
      await expect(searchBox(page, surface)).toHaveValue("");
      await expect(page.getByRole("dialog")).toHaveCount(0);
      await page.keyboard.press("Control+Enter");
      await expect.poll(sent, "Control+Enter sends once the thread is read").toBe(1);
      await expect(pane.getByText("half a reply").first()).toBeVisible();
    });

    const statuses =
      surface.name !== "the Inbox"
        ? [404, 500]
        : kind.name === "a comment thread"
          ? [403, 404, 500]
          : [403, 500];
    for (const status of statuses) {
      const gone = status !== 500;
      // SLOW(>=2s): one thread seeded, its read held while the letters go in and then refused through the client's own retries.
      test(`on ${surface.name}, ${kind.name} whose held read is refused with ${status} ${gone ? "takes its reply box away and keeps the letters as a draft" : "keeps its reply box with the letters and the caret, holds Send, and Retry brings the thread"}`, async ({
        page,
      }) => {
        const sent = watchSends(page);
        const { pane, reads, thread } = await openKind(page, surface, kind);
        await page.keyboard.press("r");
        await page.keyboard.type("half a reply", { delay: 30 });
        await page.keyboard.press("ArrowLeft");
        await expect(replyBox(page, surface)).toHaveValue("half a reply");
        await boxState(page, surface.pane, true);
        reads.refuse(status);
        const failure = pane.getByRole("alert").filter({ hasText: kind.failure });
        await expect(failure).toBeVisible({ timeout: 30_000 });
        if (gone || !kind.inboxOnly) await expect(inThread(pane, thread.reply)).toHaveCount(0);
        if (gone) {
          await expect(replyBox(page, surface)).toHaveCount(0);
          await expect
            .poll(() => draftsOf(page, thread.id), "the letters stay as the thread's draft")
            .toEqual([expect.stringContaining("half a reply")]);
          await expect(
            pane.locator("[data-inbox-thread-turn]").first(),
            "the focus goes to the thread's first turn"
          ).toBeFocused();
          expect(sent()).toBe(0);
          return;
        }
        expect(await boxState(page, surface.pane)).toEqual({
          caret: "half a reply".length - 1,
          focused: true,
          same: true,
          value: "half a reply",
        });
        const retry = failure.getByRole("button", { name: "Retry" });
        const above = await retry.boundingBox();
        const box = await replyBox(page, surface).boundingBox();
        expect(above?.y ?? Number.NaN, "the failure line stands above the box").toBeLessThan(
          box?.y ?? Number.NaN
        );
        await expect(pane.getByText(SEND_WAITS, { exact: true })).toBeVisible();
        await page.keyboard.press("Control+Enter");
        await page.waitForTimeout(300);
        expect(sent(), "nothing is sent while the thread is not read").toBe(0);
        reads.letThrough();
        await retry.click();
        await expect(inThread(pane, thread.reply).first()).toBeVisible();
        await expect(failure).toHaveCount(0);
        expect((await boxState(page, surface.pane)).same, "the box is the same element").toBe(true);
        await expect(replyBox(page, surface)).toHaveValue("half a reply");
        await expect(pane.getByText(SEND_WAITS, { exact: true })).toHaveCount(0);
        expect(sent()).toBe(0);
      });
    }
  }
}

type ListAnswer = "whole" | "without" | 403 | 500;

interface HeldList {
  readonly answer: (how: ListAnswer) => void;
  readonly asked: Promise<void>;
}

function leaveOut(body: unknown, id: string): unknown {
  const keep = (entry: unknown) => (entry as { readonly id?: string }).id !== id;
  if (Array.isArray(body)) return body.filter(keep);
  if (typeof body !== "object" || body === null) return body;
  return Object.fromEntries(
    Object.entries(body).map(([name, value]) => [
      name,
      Array.isArray(value) ? value.filter(keep) : value,
    ])
  );
}

async function holdConversationReads(page: Page, newer: () => string): Promise<HeldList> {
  const asked = Promise.withResolvers<void>();
  const gate = Promise.withResolvers<void>();
  let how: ListAnswer = "whole";
  await page.route(
    (url) => url.pathname === DISPATCH_TIMING_GET_ROUTES.comment.replace("{id}", newer()),
    async (route) => {
      await gate.promise;
      if (how === "whole") await route.fallback();
      else {
        await route.fulfill({
          json: { code: "TEST_REFUSED", error: "the conversation is refused" },
          status: how === "without" ? 404 : how,
        });
      }
    }
  );
  await page.route(AGENT_LIST_READS, async (route) => {
    if (route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    asked.resolve();
    await gate.promise;
    if (how === "whole") await route.fallback();
    else if (how === "without") {
      const response = await route.fetch();
      await route.fulfill({ json: leaveOut(await response.json(), newer()), response });
    } else {
      await route.fulfill({
        json: { code: "TEST_REFUSED", error: "the session's list is refused" },
        status: how,
      });
    }
  });
  return {
    answer: (next) => {
      how = next;
      gate.resolve();
    },
    asked: asked.promise,
  };
}

const EARLIER_WORDS = "Warm list: is the canary still green?";
const NEWER_WORDS = "Warm list: which region goes next?";
const NEWER_REPLY = "The west region.";

const LIST_ANSWERS: readonly { readonly how: ListAnswer; readonly name: string }[] = [
  {
    how: "whole",
    name: "brings the conversation: the box keeps its element, words and caret, Send is free, and nothing is sent by itself",
  },
  {
    how: "without",
    name: "comes back without the conversation, whose own read is refused with 404: the box goes, the words stay as its draft, and the focus goes to its first turn",
  },
  {
    how: 403,
    name: "is refused with 403: the box goes, the words stay as its draft, and the focus goes to its first turn",
  },
  {
    how: 500,
    name: "fails with 500: the box stays with its words and caret under the failure and its Retry, and Send stays held",
  },
];

for (const answer of LIST_ANSWERS) {
  // SLOW(>=2s): two conversations of one agent seeded, the second one after the first one's list is read, and the next list read held past the letters.
  test(`on the Inbox, r on a newly listed conversation of an agent whose list is already read without it takes the letters typed 60 ms apart while the next list read is held, and that read ${answer.name}`, async ({
    page,
  }) => {
    await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    const sent = watchSends(page);
    const earlier = await seedAgentThread({ body: EARLIER_WORDS, replies: ["Still green."] });
    await page.goto("/");
    const pane = page.locator(SURFACES[0].pane);
    await clickRow(page, SURFACES[0], agentRowId(earlier));
    await expect(inThread(pane, "Still green.").first()).toBeVisible();
    let newer = "";
    const list = await holdConversationReads(page, () => newer);
    newer = await seedAgentThread({ body: NEWER_WORDS, replies: [NEWER_REPLY] });
    const row = page.locator(SURFACES[0].root).locator(`[data-inbox-row="${agentRowId(newer)}"]`);
    await expect(row.first()).toBeVisible({ timeout: 30_000 });
    await clickRow(page, SURFACES[0], agentRowId(newer));
    await list.asked;
    await expect(pane.getByText(NEWER_WORDS).first()).toBeVisible();
    await page.keyboard.press("r");
    await page.keyboard.type("half a reply", { delay: 60 });
    await expect(replyBox(page, SURFACES[0]), "the list read is still held").toHaveValue(
      "half a reply"
    );
    await expect(replyBox(page, SURFACES[0])).toBeFocused();
    await expect(pane.getByText(SEND_WAITS, { exact: true })).toBeVisible();
    await page.keyboard.press("Control+Enter");
    await page.waitForTimeout(300);
    expect(sent(), "nothing is sent while the list read is held").toBe(0);
    await boxState(page, SURFACES[0].pane, true);
    list.answer(answer.how);
    if (answer.how === "whole") {
      await expect(pane.getByText(SEND_WAITS, { exact: true })).toHaveCount(0);
      expect(await boxState(page, SURFACES[0].pane)).toEqual({
        caret: "half a reply".length,
        focused: true,
        same: true,
        value: "half a reply",
      });
      await expect(sendButton(pane)).not.toHaveAttribute("aria-disabled", "true");
      await page.waitForTimeout(1_000);
      expect(sent(), "the landing read sends nothing by itself").toBe(0);
      return;
    }
    if (answer.how === 500) {
      const failure = pane.getByRole("alert").filter({ hasText: "Could not load" });
      await expect(failure).toBeVisible({ timeout: 30_000 });
      expect(await boxState(page, SURFACES[0].pane)).toEqual({
        caret: "half a reply".length,
        focused: true,
        same: true,
        value: "half a reply",
      });
      await expect(pane.getByText(SEND_WAITS, { exact: true })).toBeVisible();
      expect(sent()).toBe(0);
      return;
    }
    await expect(replyBox(page, SURFACES[0])).toHaveCount(0, { timeout: 30_000 });
    await expect
      .poll(() => draftsOf(page, newer), "the letters stay as the conversation's draft")
      .toEqual([expect.stringContaining("half a reply")]);
    await expect(
      pane.locator("[data-inbox-thread-turn]").first(),
      "the focus goes to the conversation's first turn"
    ).toBeFocused();
    expect(sent()).toBe(0);
  });
}

for (const surface of SURFACES) {
  const atOnce = surface.name === "the Threads tab";
  // SLOW(>=2s): one question with a reply seeded, its read held past r.
  test(`on ${surface.name}, ${atOnce ? "a question's card comes from the list with its reply box while its read is held, the box takes letters at once, and Reply waits for the read and says why" : "a question's thread still draws no reply box while its read is held, and draws it with the question's card"}`, async ({
    page,
  }) => {
    await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "A question's thread" });
    await patchIssue(issue.key, { assignee: "alice", priority: PRIORITY });
    const words = "Kinds: which window does the mirror replay?";
    const askId = await seedAskThread(issue.key, words, "Noted and filed.");
    const sent = watchSends(page);
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    const reads = await holdThreadReads(page, /\/api\/v1\/asks\//);
    await page.goto(surface.address(issue.key));
    await clickRow(page, surface, surface.questionRow(askId));
    await reads.asked;
    await page.keyboard.press("r");
    if (!atOnce) {
      await page.waitForTimeout(300);
      await expect(replyBox(page, surface)).toHaveCount(0);
      reads.release();
      await expect(inThread(page.locator(surface.pane), "Noted and filed.").first()).toBeVisible();
      await expect(replyBox(page, surface).first()).toBeVisible();
      return;
    }
    const region = page.getByRole("tabpanel", { name: /^Threads\b/ });
    const box = region.getByRole("textbox", { exact: true, name: "Reply" });
    const reply = region.getByRole("button", { exact: true, name: "Reply" });
    const waits = region.locator("p").filter({ hasText: SEND_WAITS });
    await expect(box, "the box is there while the read is held").toBeVisible();
    await box.click();
    await page.keyboard.type("half a reply", { delay: 60 });
    await expect(box).toHaveValue("half a reply");
    await expect(box).toBeFocused();
    await expect(reply).toHaveAttribute("aria-disabled", "true");
    await expect(reply).toHaveAccessibleDescription(SEND_WAITS);
    await page.keyboard.press("Control+Enter");
    await reply.click({ force: true });
    await page.waitForTimeout(300);
    expect(sent(), "nothing is sent while the read is held").toBe(0);
    await expect(waits, "the held Reply says why").toBeVisible();
    const held = await box.elementHandle();
    reads.release();
    await expect(inThread(region, "Noted and filed.").first()).toBeVisible();
    await expect(waits, "the reason goes when the read lands").toHaveCount(0);
    expect(
      await box.evaluate((element, before) => element === before, held),
      "the box is the same element"
    ).toBe(true);
    await expect(box).toHaveValue("half a reply");
    await expect(reply).not.toHaveAttribute("aria-disabled", "true");
    await page.waitForTimeout(1_000);
    expect(sent(), "the landing read sends nothing by itself").toBe(0);
    await box.press("Control+Enter");
    await expect.poll(sent, "Control+Enter sends once the thread is read").toBe(1);
  });
}

for (const surface of SURFACES) {
  for (const single of [false, true]) {
    // SLOW(>=2s): one issue and two threads seeded, the first thread's read held past r and the letters.
    test(`on ${surface.name}, ${single ? "in the single layout" : "beside the list"}, the reply box drawn before the read stays the same element with its caret when the read lands${single ? " @phone" : ""}`, async ({
      page,
    }) => {
      const seeded = await seed();
      const reads = await holdThreadReads(page);
      const listed = await openList(page, surface, seeded, single);
      await rOnTheFirst(page, surface, listed, single);
      await page.keyboard.type("half a reply", { delay: 60 });
      await page.keyboard.press("ArrowLeft");
      await boxState(page, listed.paneOf, true);
      reads.release();
      await expect(inThread(listed.pane, replyOf(listed.before.words)).first()).toBeVisible();
      expect(await boxState(page, listed.paneOf)).toEqual({
        caret: "half a reply".length - 1,
        focused: true,
        same: true,
        value: "half a reply",
      });
    });
  }
}
