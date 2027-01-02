/** @stack real every row seeds an issue's conversation through the API - an ask a session asked
 *  and a person answered, a person's post, a thread only a session wrote, and a session's
 *  proposals written through the node-operations route - and the Conversation in tree mode draws the server's
 *  conversation read of it; Accept, Edit, Reject and their undo are node-operations writes the
 *  server stores, and the next read and a reload show what it stored */

import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createProject,
  deleteComment,
  e2eAgentToken,
  editAsk,
  editComment,
  userHeaders,
} from "./api";
import { openBearerContext } from "./bearer-browser";
import { expectView } from "./issue-views";
import { pressChord } from "./keyboard";
import { marksWritten } from "./mark-requests";
import { sessionIds } from "./session-ids";
import { openSignOut } from "./shell";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

interface RowMove {
  readonly id: string;
  readonly from: number;
  readonly to: number | null;
}

interface RowWatch {
  readonly base: Record<string, number>;
  frames: number;
  readonly moved: RowMove[];
  stopped: boolean;
}

declare global {
  interface Window {
    __treeWatch?: RowWatch;
    __focusTrail?: string[];
  }
}

const PROJECT = "TREE";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const asSession = { actor: SESSION, as: "agent" as const };

const WORDS = {
  agentThread: "I read the log module before I asked.",
  answer: "Keep the order of the writes.",
  first: "Writes keep their order.",
  late: "A crash loses no acknowledged write.",
  only: "Two writes read back in the order they were made.",
  post: "A reader must never see a later write before an earlier one.",
  question: "Which order should the log keep?",
  second: "A read sees every earlier write.",
  shared: "A read after two writes sees both of them.",
} as const;

interface Written {
  readonly address: string;
  readonly state: string;
  readonly revision: string;
}

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly parent: { readonly kind: string; readonly id: string } | null;
  readonly revision: string;
  readonly state: string;
  readonly text: string;
}

interface ReadPage {
  readonly nodes: readonly ReadNode[];
  readonly may_write: boolean;
  readonly may_settle: boolean;
}

interface Seeded {
  readonly key: string;
  readonly ask: string;
  readonly source: string;
  readonly first: Written;
  readonly second: Written;
  readonly only: Written;
  readonly shared: Written;
}

const ALL_ROWS = 7;

const DESK = { height: 1400, width: 1280 };

function rowIdOf(address: string): string {
  return address.replace(/^dispatch:\/\//, "");
}

async function nodeOperations(key: string, ops: readonly object[]): Promise<readonly Written[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({ actor: SESSION, ops }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `a session's node operations: ${await response.clone().text()}`).toBe(
    200
  );
  const answer: { readonly nodes: readonly Written[] } = await response.json();
  return answer.nodes;
}

async function readTree(key: string, headers?: Record<string, string>): Promise<ReadPage> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: headers ?? (await userHeaders("alice")),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  const page: ReadPage = await response.json();
  return page;
}

function storedOf(page: ReadPage, written: Written): ReadNode | undefined {
  return page.nodes.find((node) => `${node.kind}/${node.id}` === rowIdOf(written.address));
}

async function seedTree(): Promise<Seeded> {
  await createProject({ key: PROJECT, name: "Ordered log" });
  const issue = await createIssue({ project: PROJECT, title: "Keep the log in order" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Write order" }, { label: "Clock order" }], question: WORDS.question },
    asSession
  );
  await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: ["Write order"],
    text: WORDS.answer,
  });
  const posted = await fetch(new URL(`/api/v2/issues/${issue.key}/comments`, baseUrl), {
    body: JSON.stringify({ body: WORDS.post, under: `dispatch://${issue.key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(posted.ok, `the person's post: ${await posted.clone().text()}`).toBe(true);
  await createComment(issue.key, { body: WORDS.agentThread }, asSession);
  const source = `dispatch://${issue.key}/ask/${ask.id}`;
  const [first, second] = await nodeOperations(issue.key, [
    { kind: "requirement", op: "create", text: WORDS.first, under: source },
    { kind: "requirement", op: "create", text: WORDS.second, under: source },
  ]);
  const [only, shared] = await nodeOperations(issue.key, [
    {
      fields: { negative_control: "Swap the two writes." },
      kind: "check",
      op: "create",
      serves: [first.address],
      text: WORDS.only,
      under: first.address,
    },
    {
      fields: { negative_control: "Drop the second write." },
      kind: "check",
      op: "create",
      serves: [first.address, second.address],
      text: WORDS.shared,
      under: first.address,
    },
  ]);
  for (const written of [first, second, only, shared]) {
    expect(written.state, `a session's ${rowIdOf(written.address)} waits for a person`).toBe(
      "proposed"
    );
  }
  const stored = (await readTree(issue.key)).nodes.map((node) => `${node.kind}/${node.id}`);
  expect(
    stored.indexOf(rowIdOf(only.address)),
    `the read holds one batch's checks in the order of its ops: ${stored.join(" ")}`
  ).toBeLessThan(stored.indexOf(rowIdOf(shared.address)));
  return { ask: ask.id, first, key: issue.key, only, second, shared, source };
}

async function ownRow(key: string, what: "post" | "question", words: string): Promise<string> {
  const under = `dispatch://${key}`;
  const [route, body] =
    what === "post"
      ? ["comments", { body: words, under }]
      : ["asks", { options: [], question: words, under }];
  const made = await fetch(new URL(`/api/v2/issues/${key}/${route}`, baseUrl), {
    body: JSON.stringify(body),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(made.ok, `the person's own ${what}: ${await made.clone().text()}`).toBe(true);
  const { id } = (await made.json()) as { readonly id: string };
  return `${what === "post" ? "comment" : "ask"}/${id}`;
}

function treeOf(page: Page): Locator {
  return page.getByRole("tree", { name: "Conversation tree" });
}

function rowOf(page: Page, written: Written | string): Locator {
  const id = typeof written === "string" ? written : rowIdOf(written.address);
  return page.locator(`[data-tree-row="${id}"]`);
}

function act(row: Locator, name: "Accept" | "Edit" | "Reject"): Locator {
  return row.getByRole("button", { exact: true, name });
}

function trafficOf(page: Page): string[] {
  const seen: string[] = [];
  page.on("requestfinished", (request) => {
    const url = new URL(request.url());
    if (url.pathname.endsWith("/node-operations")) seen.push("write");
    if (url.pathname.endsWith("/tree") && url.searchParams.get("view") === "conversation") {
      seen.push("read");
    }
  });
  return seen;
}

async function wroteThenRead(seen: readonly string[], from: number): Promise<void> {
  await expect
    .poll(() => {
      const after = seen.slice(from);
      const wrote = after.indexOf("write");
      return wrote !== -1 && after.indexOf("read", wrote) !== -1;
    })
    .toBe(true);
}

function drawnOrder(page: Page): Promise<string[]> {
  return page
    .locator("[data-tree-row]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-tree-row") ?? ""));
}

function seededOrder(seeded: Seeded, post: string): string[] {
  return [
    `ask/${seeded.ask}`,
    `ask/${seeded.ask}/answer`,
    rowIdOf(seeded.first.address),
    rowIdOf(seeded.only.address),
    rowIdOf(seeded.shared.address),
    rowIdOf(seeded.second.address),
    post,
  ];
}

async function openTree(page: Page, seeded: Seeded): Promise<void> {
  await page.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
  await expect(page.locator("[data-tree-row]")).toHaveCount(ALL_ROWS);
  const post = await treeOf(page)
    .locator('[data-tree-row][data-tree-kind="post"]')
    .getAttribute("data-tree-row");
  expect(
    await drawnOrder(page),
    "the rows in the read's order, each batch's proposals in the order of its ops"
  ).toEqual(seededOrder(seeded, post ?? ""));
}

async function watchRows(page: Page): Promise<void> {
  await page.evaluate(() => {
    const tops = (): Record<string, number> => {
      const read: Record<string, number> = {};
      for (const row of document.querySelectorAll<HTMLElement>("[data-tree-row]")) {
        read[row.dataset.treeRow ?? ""] = row.getBoundingClientRect().top;
      }
      return read;
    };
    const watch: RowWatch = { base: tops(), frames: 0, moved: [], stopped: false };
    const frame = () => {
      if (watch.stopped) return;
      watch.frames += 1;
      const now = tops();
      for (const [id, from] of Object.entries(watch.base)) {
        const to = now[id];
        if ((to === undefined || Math.abs(to - from) > 0.5) && watch.moved.length < 20) {
          watch.moved.push({ from, id, to: to ?? null });
        }
      }
      requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
    window.__treeWatch = watch;
  });
}

async function expectNothingMoved(page: Page, what: string): Promise<void> {
  await page.waitForFunction(() => (window.__treeWatch?.frames ?? 0) > 2);
  const watch = await page.evaluate(() => {
    const held = window.__treeWatch;
    if (held === undefined) return undefined;
    held.stopped = true;
    return { moved: held.moved, rows: Object.keys(held.base).length };
  });
  expect(watch, `the row watch of ${what} ran`).toBeDefined();
  expect(watch?.rows, `the rows the watch of ${what} measured`).toBe(ALL_ROWS);
  expect(watch?.moved, `rows that moved on ${what}`).toEqual([]);
}

async function undo(page: Page): Promise<void> {
  await page.keyboard.press("ControlOrMeta+z");
}

function wordsOf(row: Locator): Locator {
  return row.locator(":scope > div").first();
}

// SLOW(>=2s): a seeded issue, two stored acts and their reads, an undo, and a reload.
test("tree-accept: Accept settles a session's proposal in place, Ctrl+Z puts it back, and a reload shows what the server stored", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  const seen = trafficOf(page);
  await openTree(page, seeded);
  await expect(treeOf(page).getByText(WORDS.post)).toBeVisible();
  await expect(treeOf(page).getByText(WORDS.answer)).toBeVisible();
  await expect(page.getByText(WORDS.agentThread)).toHaveCount(0);

  const first = rowOf(page, seeded.first);
  await watchRows(page);
  await first.getByText(WORDS.first).click();
  await expect(first).toHaveAttribute("aria-selected", "true");
  const before = seen.length;
  await act(first, "Accept").click();
  await expect(first).toHaveAttribute("data-tree-state", "settled");
  await wroteThenRead(seen, before);
  await expectNothingMoved(page, "select and Accept");
  expect(storedOf(await readTree(seeded.key), seeded.first)?.state).toBe("settled");

  await undo(page);
  await expect(first).toHaveAttribute("data-tree-state", "proposed");
  await expect(act(first, "Accept")).toBeVisible();
  await expect
    .poll(async () => storedOf(await readTree(seeded.key), seeded.first)?.state)
    .toBe("proposed");

  const second = rowOf(page, seeded.second);
  await act(second, "Accept").click();
  await expect(second).toHaveAttribute("data-tree-state", "settled");
  await expect
    .poll(async () => storedOf(await readTree(seeded.key), seeded.second)?.state)
    .toBe("settled");
  await page.reload();
  await expect(page.locator("[data-tree-row]")).toHaveCount(ALL_ROWS);
  await expect(second).toHaveAttribute("data-tree-state", "settled");
  await expect(act(second, "Accept")).toHaveCount(0);
  await expect(first).toHaveAttribute("data-tree-state", "proposed");
  await expect(act(first, "Accept")).toBeVisible();
});

// SLOW(>=2s): a seeded issue, an Accept, a Reopen in a second browser, and their reads.
test("tree-reopen: a person reopens a requirement another person accepted, from its place in the tree; it then waits again in both people's tree and in the Spec view", async ({
  browser,
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  await openTree(page, seeded);
  const rule = rowOf(page, seeded.second);
  await act(rule, "Accept").click();
  await expect(rule).toHaveAttribute("data-tree-state", "settled");
  await expect
    .poll(async () => storedOf(await readTree(seeded.key), seeded.second)?.state)
    .toBe("settled");

  const other = await asUser(browser, "bob");
  try {
    const later = await other.newPage();
    await later.setViewportSize(DESK);
    await later.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
    await expect(later.locator("[data-tree-row]")).toHaveCount(ALL_ROWS);
    const theirs = rowOf(later, seeded.second);
    await expect(theirs).toHaveAttribute("data-tree-state", "settled");
    await theirs.getByRole("button", { name: "Menu of this row" }).click();
    await later.getByRole("menuitem", { name: /^Reopen/ }).click();
    await expect(theirs).toHaveAttribute("data-tree-state", "proposed");
    await expect(act(theirs, "Accept")).toBeVisible();
    await expect
      .poll(async () => storedOf(await readTree(seeded.key), seeded.second)?.state)
      .toBe("proposed");

    await later.goto(`/issues/${seeded.key}/spec?conversation=tree`);
    const inSpec = later.locator(`[data-view-requirement="${rowIdOf(seeded.second.address)}"]`);
    await expect(inSpec.locator("[data-view-waits]"), "the Spec view shows it waiting").toHaveCount(
      1
    );
  } finally {
    await other.close();
  }

  await page.reload();
  await expect(page.locator("[data-tree-row]")).toHaveCount(ALL_ROWS);
  await expect(rule, "it waits for the person again").toHaveAttribute(
    "data-tree-state",
    "proposed"
  );
  await expect(act(rule, "Accept")).toBeVisible();
  await page.goto(`/issues/${seeded.key}/spec?conversation=tree`);
  await expect(
    page.locator(`[data-view-requirement="${rowIdOf(seeded.second.address)}"] [data-view-waits]`)
  ).toHaveCount(1);
});

// SLOW(>=2s): a seeded issue, two stored edits and their reads, an undo, and a reload.
test("tree-edit: Edit changes a proposal's words in place, Ctrl+Z puts the old words back, and a reload shows the stored words", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  await openTree(page, seeded);

  const second = rowOf(page, seeded.second);
  const changed = "A read sees every write acknowledged before it.";
  await act(second, "Edit").click();
  const editor = page.locator(`[data-tree-editor="${rowIdOf(seeded.second.address)}"]`);
  await expect(editor).toBeFocused();
  await expect(editor).toHaveValue(WORDS.second);
  await editor.fill(changed);
  await page.keyboard.press("Escape");
  await expect(editor).toHaveCount(0);
  await expect(wordsOf(second)).toHaveText(changed);
  await expect
    .poll(async () => storedOf(await readTree(seeded.key), seeded.second)?.text)
    .toBe(changed);

  await undo(page);
  await expect(wordsOf(second)).toHaveText(WORDS.second);
  await expect
    .poll(async () => storedOf(await readTree(seeded.key), seeded.second)?.text)
    .toBe(WORDS.second);

  const first = rowOf(page, seeded.first);
  const kept = "Writes keep the order they were acknowledged in.";
  await act(first, "Edit").click();
  const firstEditor = page.locator(`[data-tree-editor="${rowIdOf(seeded.first.address)}"]`);
  await firstEditor.fill(kept);
  await page.keyboard.press("Escape");
  await expect
    .poll(async () => storedOf(await readTree(seeded.key), seeded.first)?.text)
    .toBe(kept);
  await page.reload();
  await expect(page.locator("[data-tree-row]")).toHaveCount(ALL_ROWS);
  await expect(wordsOf(first)).toHaveText(kept);
  await expect(wordsOf(second)).toHaveText(WORDS.second);
  await expect(first).toHaveAttribute("data-tree-state", "proposed");
});

// SLOW(>=2s): a seeded issue, two pages, a stored edit and its reads.
test("tree-edit-leave: words typed into a proposal are stored when the browser's Forward takes the reader to the Inbox with the caret still in the field, and the row holds them when the tree opens again", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  await openTree(page, seeded);
  const inbox = page.locator('nav a[href="/"]').first();
  await inbox.click();
  await expect(page).toHaveURL((url) => url.pathname === "/");
  await page.goBack();
  await expect(page.locator("[data-tree-row]")).toHaveCount(ALL_ROWS);

  const second = rowOf(page, seeded.second);
  const changed = "A read sees every write acknowledged before it.";
  await act(second, "Edit").click();
  const editor = page.locator(`[data-tree-editor="${rowIdOf(seeded.second.address)}"]`);
  await expect(editor).toBeFocused();
  await editor.fill(changed);
  await page.goForward();
  await expect(page).toHaveURL((url) => url.pathname === "/");
  await expect
    .poll(async () => storedOf(await readTree(seeded.key), seeded.second)?.text)
    .toBe(changed);

  await page.goBack();
  await expect(wordsOf(second)).toHaveText(changed);
});

// SLOW(>=2s): a seeded issue, two pages, a kept edit and its reads.
test("tree-edit-closed: words typed into a proposal stand in its open field when the page was closed with the caret in it and the tree opens again, and leaving the field stores them", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  await openTree(page, seeded);

  const changed = "A read sees every write acknowledged before it.";
  const id = rowIdOf(seeded.second.address);
  await act(rowOf(page, seeded.second), "Edit").click();
  const editor = page.locator(`[data-tree-editor="${id}"]`);
  await expect(editor).toBeFocused();
  await editor.fill(changed);
  const context = page.context();
  await page.close();
  expect(storedOf(await readTree(seeded.key), seeded.second)?.text).toBe(WORDS.second);

  const again = await context.newPage();
  await again.setViewportSize(DESK);
  await again.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
  await expect(again.locator("[data-tree-row]")).toHaveCount(ALL_ROWS);
  const kept = again.locator(`[data-tree-editor="${id}"]`);
  await expect(kept).toHaveValue(changed);
  await expect(kept).toBeFocused();
  await again.keyboard.press("Escape");
  await expect(kept).toHaveCount(0);
  await expect(wordsOf(rowOf(again, seeded.second))).toHaveText(changed);
  await expect
    .poll(async () => storedOf(await readTree(seeded.key), seeded.second)?.text)
    .toBe(changed);
});

for (const what of ["proposal", "question"] as const) {
  // SLOW(>=2s): a seeded issue, two pages, a held answer, two edits of one row and their reads.
  test(`tree-edit-twice-closed: a second edit of a saved ${what}, left with Escape while the answer to the first is held, is stored after the page was closed and the tree opens again`, async ({
    page,
  }) => {
    await page.setViewportSize(DESK);
    const seeded = await seedTree();
    const id =
      what === "proposal"
        ? rowIdOf(seeded.second.address)
        : await ownRow(seeded.key, "question", "Who reads the log first?");
    const held = Promise.withResolvers<void>();
    let writes = 0;
    await page.route(/\/api\/v\d\/(asks|comments)\/|\/node-operations/u, async (route) => {
      if (!["PATCH", "POST"].includes(route.request().method())) return route.continue();
      writes += 1;
      const answer = await route.fetch();
      await held.promise;
      await route.fulfill({ response: answer }).catch(() => undefined);
    });
    await page.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
    const editor = page.locator(`[data-tree-editor="${id}"]`);
    const [first, second] = ["The first change of this row.", "The second change of this row."];
    await rowOf(page, id).locator("[data-tree-words]").click();
    for (const words of [first, second]) {
      await page.keyboard.press("e");
      await expect(editor).toBeFocused();
      await editor.fill(words);
      await page.keyboard.press("Escape");
      await expect(editor).toHaveCount(0);
      await expect
        .poll(() => storedText(seeded.key, id), "the server holds the first change")
        .toBe(first);
    }
    expect(writes, "the second change waits for the first answer").toBe(1);
    const context = page.context();
    await page.close();
    held.resolve();

    const again = await context.newPage();
    await again.setViewportSize(DESK);
    await again.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
    await expect(wordsOf(rowOf(again, id))).toHaveText(second);
    await expect.poll(() => storedText(seeded.key, id), "the second change is stored").toBe(second);
  });
}

for (const what of ["post", "question"] as const) {
  // SLOW(>=2s): a seeded issue, a held save, a visit to the Inbox, three edits of one row and their reads.
  test(`tree-edit-thrice-inbox: a saved ${what} edited twice while its first save hangs, and a third time after a visit to the Inbox, ends with the third words, and no send of the second words comes after them`, async ({
    page,
  }) => {
    await page.setViewportSize(DESK);
    const seeded = await seedTree();
    const id = await ownRow(seeded.key, what, "Who reads the log first?");
    const held = Promise.withResolvers<void>();
    const sent: string[] = [];
    await page.route(/\/api\/v\d\/(asks|comments)\//u, async (route) => {
      if (route.request().method() !== "PATCH") return route.continue();
      sent.push(route.request().postData() ?? "");
      if (sent.length === 1) await held.promise;
      return route.continue();
    });
    await page.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
    const editor = page.locator(`[data-tree-editor="${id}"]`);
    const words = ["The first change.", "The second change.", "The third change."] as const;
    const edit = async (text: string) => {
      await rowOf(page, id).locator("[data-tree-words]").click();
      await page.keyboard.press("e");
      await expect(editor).toBeFocused();
      await editor.fill(text);
      await page.keyboard.press("Escape");
      await expect(editor).toHaveCount(0);
    };
    await edit(words[0]);
    await expect.poll(() => sent.length, "the first save is on its way").toBe(1);
    await edit(words[1]);

    await page.locator('nav a[href="/"]').first().click();
    await expect(page).toHaveURL((url) => url.pathname === "/");
    await page.goBack();
    await expect.soft(wordsOf(rowOf(page, id))).toHaveText(words[1]);
    await edit(words[2]);
    held.resolve();

    await expect.poll(() => sent.some((body) => body.includes(words[2]))).toBe(true);
    await page.waitForTimeout(1_500);
    const last = (text: string) => sent.map((body) => body.includes(text)).lastIndexOf(true);
    expect(last(words[1]), "the second words went out after the third").toBeLessThan(
      last(words[2])
    );
    expect(await storedText(seeded.key, id), "the server holds the third words").toBe(words[2]);
    await page.reload();
    await expect(wordsOf(rowOf(page, id))).toHaveText(words[2]);
  });
}

const REFUSED = "A read sees every write acknowledged before it.";
const OTHER = "A read sees the last write.";
const CHANGED = "Not saved: these words changed meanwhile";
const TYPED = "Each write is read back once.";

interface GoingOn {
  readonly situation: "after-pause" | "answer-held";
  readonly way: "click-e" | "arrows-e" | "enter-enter";
  readonly leave: "Escape" | "Enter";
  readonly pause: number;
  readonly hold: number;
}

type Meant =
  | { readonly edits: string; readonly was: string }
  | { readonly under: string; readonly edits?: undefined };

const GOING_ON: readonly GoingOn[] = [
  { hold: 1_000, leave: "Escape", pause: 120, situation: "answer-held", way: "click-e" },
  { hold: 1_000, leave: "Escape", pause: 120, situation: "answer-held", way: "enter-enter" },
  { hold: 0, leave: "Enter", pause: 2_000, situation: "after-pause", way: "arrows-e" },
];

async function holdFirstSave(page: Page, key: string, ms: number): Promise<void> {
  let saves = 0;
  await page.route(`**/api/v2/issues/${key}/node-operations`, async (route) => {
    saves += 1;
    if (saves === 1 && ms > 0) await page.waitForTimeout(ms);
    return route.continue();
  });
}

async function traceFocus(page: Page): Promise<void> {
  await page.evaluate(() => {
    const trail: string[] = [];
    window.__focusTrail = trail;
    document.addEventListener(
      "focusin",
      (event) => {
        const target = event.target instanceof Element ? event.target : null;
        const editor = target?.getAttribute("data-tree-editor");
        trail.push(editor == null ? (target?.tagName ?? "") : `editor:${editor}`);
      },
      true
    );
  });
}

async function openChanged(page: Page, seeded: Seeded): Promise<void> {
  await openTree(page, seeded);
  const editor = page.locator(`[data-tree-editor="${rowIdOf(seeded.second.address)}"]`);
  await act(rowOf(page, seeded.second), "Edit").click();
  await expect(editor).toBeFocused();
  await nodeOperations(seeded.key, [{ node: seeded.second.address, op: "text", text: OTHER }]);
  await editor.fill(REFUSED);
  await traceFocus(page);
}

async function goOn(page: Page, seeded: Seeded, going: GoingOn): Promise<Meant> {
  const between = () => page.waitForTimeout(120);
  const typing = (words: string) => page.keyboard.type(words, { delay: 100 });
  const first = rowOf(page, seeded.first);
  const postId =
    (await treeOf(page)
      .locator('[data-tree-row][data-tree-kind="post"]')
      .first()
      .getAttribute("data-tree-row")) ?? "";
  if (going.way === "click-e") {
    await first.locator("[data-tree-words]").getByText(WORDS.first).click();
    await between();
    await page.keyboard.press("e");
    await between();
    await typing(` ${TYPED}`);
    return { edits: rowIdOf(seeded.first.address), was: WORDS.first };
  }
  if (going.way === "arrows-e") {
    await page.keyboard.press(going.leave);
    await page.waitForTimeout(going.pause);
    await page.keyboard.press("ArrowDown");
    await between();
    await page.keyboard.press("e");
    await between();
    await typing(` ${TYPED}`);
    return { edits: postId, was: WORDS.post };
  }
  await page.keyboard.press("Enter");
  await between();
  await page.keyboard.press("Enter");
  await between();
  await typing(TYPED);
  return { under: rowIdOf(seeded.second.address) };
}

async function storedText(key: string, id: string): Promise<string | undefined> {
  return (await readTree(key)).nodes.find((node) => `${node.kind}/${node.id}` === id)?.text;
}

for (const going of GOING_ON) {
  // SLOW(>=2s): a seeded issue, a change by a session, a refused save, typing at 100 ms a key, and their reads.
  test(`tree-edit-refused-${going.situation}-${going.way}: a session changes a proposal while the person has it open; the person leaves it and goes on (${going.way}); the refusal opens no field and takes no focus, the typed words stand in the row they were meant for, and the refused words stay in their own row with the note`, async ({
    page,
  }) => {
    await page.setViewportSize(DESK);
    const seeded = await seedTree();
    await holdFirstSave(page, seeded.key, going.hold);
    await openChanged(page, seeded);
    const refusedRow = rowOf(page, seeded.second);
    const meant = await goOn(page, seeded, going);
    await expect(refusedRow).toContainText(CHANGED);
    if (meant.edits !== undefined) {
      const words = `${meant.was} ${TYPED}`;
      await expect(page.locator(`[data-tree-editor="${meant.edits}"]`)).toHaveValue(words);
      await page.keyboard.press("Escape");
      await expect.poll(() => storedText(seeded.key, meant.edits)).toBe(words);
      await expect(rowOf(page, meant.edits).locator("[data-tree-words]")).toHaveText(words);
    } else {
      await expect(page.locator("[data-tree-line] textarea").first()).toHaveValue(TYPED);
      await page.keyboard.press("Escape");
      const under = meant.under.replace(/^[a-z]+\//u, "");
      await expect
        .poll(async () => {
          const node = (await readTree(seeded.key)).nodes.find((each) => each.text === TYPED);
          return node === undefined ? "not stored" : `${node.kind} under ${node.parent?.id}`;
        })
        .toBe(`comment under ${under}`);
      await expect(treeOf(page).getByText(TYPED, { exact: true })).toBeVisible();
    }
    expect(await storedText(seeded.key, rowIdOf(seeded.second.address))).toBe(OTHER);
    await expect(refusedRow.locator("[data-tree-words]")).toHaveText(REFUSED);
    await expect(refusedRow).toContainText(CHANGED);
    if (going.way === "click-e") {
      await expect(act(refusedRow, "Accept")).toHaveCount(0);
      await expect(act(refusedRow, "Reject")).toHaveCount(0);
      await expect(act(refusedRow, "Edit")).toHaveCount(1);
    }
    await expect(refusedRow.locator("[data-tree-editor]")).toHaveCount(0);
    expect(
      await page.evaluate(() => window.__focusTrail ?? ["no trail"]),
      "the refused row took the focus"
    ).not.toContain(`editor:${rowIdOf(seeded.second.address)}`);
  });
}

async function refusedInRow(page: Page, seeded: Seeded, written: Written): Promise<void> {
  const row = rowOf(page, written);
  const editor = page.locator(`[data-tree-editor="${rowIdOf(written.address)}"]`);
  await act(row, "Edit").click();
  await expect(editor).toBeFocused();
  const standing = storedOf(await readTree(seeded.key), written);
  await nodeOperations(seeded.key, [
    { node: written.address, op: "text", revision: standing?.revision, text: OTHER },
  ]);
  await editor.fill(REFUSED);
  await page.keyboard.press("Escape");
  await expect(row).toContainText(CHANGED);
  await page.waitForTimeout(1_000);
  if ((await editor.count()) > 0) {
    await page.keyboard.press("Escape");
    await expect(editor).toHaveCount(0);
  }
  await page.waitForTimeout(500);
}

// SLOW(>=2s): a seeded issue, a stored edit, a change by a session, a refused save, two undos and their reads.
test("tree-undo-refused: a row shows refused words and its person presses Ctrl+Z; nothing is written and the row keeps the words with the note; once the row is emptied, a second Ctrl+Z leaves the other writer's words and says that nothing was undone", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  await openTree(page, seeded);
  const id = rowIdOf(seeded.second.address);
  const row = rowOf(page, seeded.second);
  const editor = page.locator(`[data-tree-editor="${id}"]`);
  const earlier = "A read sees each earlier write in order.";
  await act(row, "Edit").click();
  await expect(editor).toBeFocused();
  await editor.fill(earlier);
  await page.keyboard.press("Escape");
  await expect.poll(() => storedText(seeded.key, id)).toBe(earlier);
  await page.waitForTimeout(1_500);
  await refusedInRow(page, seeded, seeded.second);
  const seen = trafficOf(page);
  await page.keyboard.press("ControlOrMeta+z");
  await page.waitForTimeout(1_500);
  expect(
    seen.filter((each) => each === "write"),
    "the undo wrote over words the row does not show"
  ).toEqual([]);
  expect(await storedText(seeded.key, id)).toBe(OTHER);
  await expect(row.locator("[data-tree-words]")).toHaveText(REFUSED);
  await expect(row).toContainText(CHANGED);

  await act(row, "Edit").click();
  await expect(editor).toBeFocused();
  await editor.fill("");
  await page.keyboard.press("Escape");
  await expect(row.locator("[data-tree-words]")).toHaveText(OTHER);
  await page.keyboard.press("ControlOrMeta+z");
  await expect(row).toContainText("Changed since; not undone.");
  await page.waitForTimeout(1_000);
  expect(await storedText(seeded.key, id), "the undo replaced the other writer's words").toBe(
    OTHER
  );
  await expect(row.locator("[data-tree-words]")).toHaveText(OTHER);
});

// SLOW(>=2s): a seeded issue, a change by a session, a refused save, a stored reject and restore, and their reads.
test("tree-reject-refused: a check shows refused words, Reject of its requirement takes it along, and Ctrl+Z brings it back with those words and the note; the server keeps the session's words", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  await openTree(page, seeded);
  const first = rowOf(page, seeded.first);
  const only = rowOf(page, seeded.only);
  await refusedInRow(page, seeded, seeded.only);
  await act(first, "Reject").click();
  await expect(first).toHaveAttribute("data-tree-state", "rejected");
  await expect(only).toHaveAttribute("data-tree-state", "rejected");
  await expect
    .poll(async () => storedOf(await readTree(seeded.key), seeded.only)?.state)
    .toBe("rejected");
  await expect(only.locator("[data-tree-words]"), "the refused words are gone").toHaveText(REFUSED);
  await page.keyboard.press("ControlOrMeta+z");
  await expect(first).toHaveAttribute("data-tree-state", "proposed");
  await expect(only).toHaveAttribute("data-tree-state", "proposed");
  await expect(only.locator("[data-tree-words]")).toHaveText(REFUSED);
  await expect(only).toContainText(CHANGED);
  expect(await storedText(seeded.key, rowIdOf(seeded.only.address))).toBe(OTHER);
});

for (const what of ["post", "question"] as const) {
  // SLOW(>=2s): a seeded issue, two pages, a kept draft, a change through the API and its reads.
  test(`tree-edit-closed-changed: a draft in a saved ${what}, kept when its page was closed, does not replace words stored since when the tree opens again and the field is left: the server refuses it, and the row keeps the draft with the note`, async ({
    page,
  }) => {
    await page.setViewportSize(DESK);
    const seeded = await seedTree();
    const id = await ownRow(seeded.key, what, "Who reads the log last?");
    const made = id.slice(id.indexOf("/") + 1);
    const newer = "These words were stored while the page was closed.";
    const draft = "These words were typed before the page was closed.";
    await page.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
    await rowOf(page, id).locator("[data-tree-words]").click();
    await page.keyboard.press("e");
    const editor = page.locator(`[data-tree-editor="${id}"]`);
    await expect(editor).toBeFocused();
    await editor.fill(draft);
    const context = page.context();
    await page.close();
    if (what === "post") await editComment(made, { body: newer });
    else await editAsk(made, { question: newer });

    const again = await context.newPage();
    await again.setViewportSize(DESK);
    const writes: number[] = [];
    again.on("response", (response) => {
      const request = response.request();
      if (request.method() === "PATCH" && marksWritten(request) === undefined)
        writes.push(response.status());
    });
    await again.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
    const kept = again.locator(`[data-tree-editor="${id}"]`);
    await expect(kept).toHaveValue(draft);
    await expect(kept).toBeFocused();
    await again.waitForTimeout(1_500);
    await again.keyboard.press("Escape");
    await expect(rowOf(again, id)).toContainText(CHANGED);
    await expect(rowOf(again, id).locator("[data-tree-words]")).toHaveText(draft);
    await again.waitForTimeout(1_000);
    expect(
      writes,
      "the draft goes out once, at the words it was typed over, and is refused"
    ).toEqual([409]);
    expect(await storedText(seeded.key, id)).toBe(newer);
  });
}

for (const what of ["post", "requirement"] as const) {
  // SLOW(>=2s): a seeded issue, a page load, a save without an answer and a sign-out.
  test(`tree-edit-sign-out: Sign out asks before it discards words of a saved ${what} whose save got no answer, and they stay when the person says no`, async ({
    browser,
  }) => {
    const seeded = await seedTree();
    const id =
      what === "post"
        ? await ownRow(seeded.key, "post", "Who reads the log last?")
        : rowIdOf(seeded.second.address);
    const words = "These words wait for an answer.";
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize(DESK);
      await page.route(/\/api\/v1\/comments\/|\/node-operations/u, (route) =>
        ["PATCH", "POST"].includes(route.request().method())
          ? route.abort("internetdisconnected")
          : route.fallback()
      );
      await page.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
      await rowOf(page, id).locator("[data-tree-words]").click();
      await page.keyboard.press("e");
      const editor = page.locator(`[data-tree-editor="${id}"]`);
      await expect(editor).toBeFocused();
      await editor.fill(words);
      await page.keyboard.press("Escape");
      await expect(rowOf(page, id)).toContainText("yours stay here, not saved");

      const asked: string[] = [];
      page.on("dialog", (dialog) => {
        asked.push(dialog.message());
        void dialog.dismiss();
      });
      await (await openSignOut(page)).click();
      await expect
        .poll(() => asked)
        .toEqual([
          `Sign out and discard 1 unsent change?\n\n• Words in the conversation of ${seeded.key}`,
        ]);
      await expect(rowOf(page, id).locator("[data-tree-words]")).toHaveText(words);
    } finally {
      await context.close();
    }
  });
}

for (const what of ["saved", "new"] as const) {
  // SLOW(>=2s): a seeded issue, a page load, a held save, a sign-out and a read of the stored words.
  test(`tree-edit-sign-out-open: Sign out with the caret still in a ${what} post waits for the save of its words and does not ask to discard them`, async ({
    browser,
  }) => {
    const seeded = await seedTree();
    const id = await ownRow(seeded.key, "post", "Who reads the log last?");
    const words = "These words are saved by the press on Sign out.";
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize(DESK);
      await page.route(
        /\/api\/v1\/comments\/|\/api\/v2\/issues\/[^/]+\/comments$/u,
        async (route) => {
          if (!["PATCH", "POST"].includes(route.request().method())) return route.fallback();
          await new Promise((resolve) => setTimeout(resolve, 700));
          await route.continue();
        }
      );
      await page.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
      await rowOf(page, id).locator("[data-tree-words]").click();
      await page.keyboard.press(what === "saved" ? "e" : "Enter");
      const field =
        what === "saved"
          ? page.locator(`[data-tree-editor="${id}"]`)
          : page.locator("[data-tree-line] textarea").first();
      await expect(field).toBeFocused();
      await page.keyboard.press("ControlOrMeta+a");
      await page.keyboard.type(words);
      const asked: string[] = [];
      page.on("dialog", (dialog) => {
        asked.push(dialog.message());
        void dialog.dismiss();
      });
      const signedOut = page.waitForRequest((request) => request.url().includes("/auth/logout"));
      await (await openSignOut(page)).click();
      await signedOut;
      expect(asked).toEqual([]);
      await expect
        .poll(async () => {
          const { nodes } = await readTree(seeded.key, await userHeaders("bob"));
          return nodes.filter((node) => node.text === words).length;
        })
        .toBe(1);
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): a seeded issue, two pages, a kept draft, a delete through the API and its reads.
test("tree-edit-closed-deleted: a draft in a saved post that is deleted while the page is closed stands in an open field when the tree opens again; once the field is left the row says why it is not saved, and j and k still move", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  const id = await ownRow(seeded.key, "post", "Who reads the log last?");
  const draft = "These words were typed before the page was closed.";
  await page.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
  await rowOf(page, id).locator("[data-tree-words]").click();
  await page.keyboard.press("e");
  await expect(page.locator(`[data-tree-editor="${id}"]`)).toBeFocused();
  await page.locator(`[data-tree-editor="${id}"]`).fill(draft);
  const context = page.context();
  await page.close();
  await deleteComment(id.slice(id.indexOf("/") + 1));

  const again = await context.newPage();
  await again.setViewportSize(DESK);
  await again.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
  await expect(rowOf(again, seeded.first)).toBeVisible();
  const field = treeOf(again).getByRole("textbox", { name: "Row words" });
  await expect(field).toHaveValue(draft);
  await expect(field).toBeFocused();
  await again.keyboard.press("Escape");
  await expect(field).toHaveCount(0);
  const row = treeOf(again).locator("[data-tree-row]").filter({ hasText: draft });
  await expect(row).toContainText("yours stay here, not saved");
  await expect(row).toHaveAttribute("aria-selected", "true");
  await again.keyboard.press("j");
  await expect(row).toHaveAttribute("aria-selected", "false");
  await again.keyboard.press("k");
  await expect(row).toHaveAttribute("aria-selected", "true");
});

function isSave(request: { method(): string; url(): string }): boolean {
  const { pathname } = new URL(request.url());
  if (request.method() === "PATCH") return /^\/api\/v\d\/(asks|comments)\//u.test(pathname);
  return request.method() === "POST" && pathname.endsWith("/node-operations");
}

async function holdSaves(
  tab: Page
): Promise<{ readonly count: () => number; readonly release: () => void }> {
  const release = Promise.withResolvers<void>();
  let count = 0;
  await tab.route(/\/api\/v\d\/(asks|comments)\/|\/node-operations/u, async (route) => {
    if (!isSave(route.request())) return route.continue();
    count += 1;
    if (count === 1) await release.promise;
    return route.continue();
  });
  return { count: () => count, release: () => release.resolve() };
}

async function leaveWith(tab: Page, id: string, words: string): Promise<void> {
  await tab.bringToFront();
  const editor = tab.locator(`[data-tree-editor="${id}"]`);
  await rowOf(tab, id).locator("[data-tree-words]").click();
  await tab.keyboard.press("e");
  await expect(editor).toBeFocused();
  await editor.fill(words);
  await tab.keyboard.press("Escape");
  await expect(editor).toHaveCount(0);
}

function savedRowOf(
  seeded: Seeded,
  what: "post" | "question" | "requirement" | "check"
): Promise<string> | string {
  if (what === "requirement") return rowIdOf(seeded.second.address);
  if (what === "check") return rowIdOf(seeded.only.address);
  return ownRow(seeded.key, what, "Who reads the log first?");
}

for (const what of ["post", "question", "requirement", "check"] as const) {
  // SLOW(>=2s): a seeded issue, two pages, two edits typed letter by letter and their reads.
  test(`tree-edit-two-tabs: every letter typed into a saved ${what} stays and is stored while a second tab shows the same tree`, async ({
    page,
  }) => {
    await page.setViewportSize(DESK);
    const seeded = await seedTree();
    const id = await savedRowOf(seeded, what);
    const path = `/issues/${seeded.key}/conversation?conversation=tree`;
    await page.goto(path);
    const other = await page.context().newPage();
    await other.setViewportSize(DESK);
    await other.goto(path);
    await expect(rowOf(other, id)).toBeVisible();
    await page.bringToFront();
    const editor = page.locator(`[data-tree-editor="${id}"]`);
    for (const words of ["The first words of one person.", "Other words, typed over them."]) {
      await rowOf(page, id).locator("[data-tree-words]").click();
      await page.keyboard.press("e");
      await expect(editor).toBeFocused();
      await page.keyboard.press("ControlOrMeta+a");
      await page.keyboard.type(words, { delay: 14 });
      await expect(editor).toHaveValue(words);
      await page.keyboard.press("Escape");
      await expect
        .poll(() => storedText(seeded.key, id), "the server holds each letter")
        .toBe(words);
      await expect(rowOf(page, id).locator("[data-tree-words]")).toHaveText(words);
      await expect(rowOf(other, id).locator("[data-tree-words]")).toHaveText(words);
    }
  });
}

function asksSentBy(tab: Page): string[] {
  const sent: string[] = [];
  tab.on("request", (request) => {
    if (request.method() !== "PATCH") return;
    if (new URL(request.url()).pathname.startsWith("/api/v2/asks/")) {
      sent.push(request.postData() ?? "");
    }
  });
  return sent;
}

// SLOW(>=2s): a seeded issue, two pages on one page clock, a held save, a field open past two minutes, a closed page and their reads.
test("tree-edit-open-tab: words typed into a saved question in a tab whose field stays open past two minutes are sent by no other tab; once that tab is closed without a word to the others, the other tab stores them", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  const id = await ownRow(seeded.key, "question", "Who reads the log last?");
  const path = `/issues/${seeded.key}/conversation?conversation=tree`;
  const [first, whole] = ["The first words.", "The first words. Then more words."];
  await page.clock.install();
  await page.goto(path);
  await expect(rowOf(page, id)).toBeVisible();
  const typing = await page.context().newPage();
  await typing.setViewportSize(DESK);
  await typing.goto(path);
  await expect(rowOf(typing, id)).toBeVisible();
  const fromWatcher = asksSentBy(page);
  const fromTyping = asksSentBy(typing);
  const release = Promise.withResolvers<void>();
  let held = 0;
  await typing.route(/\/api\/v2\/asks\//u, async (route) => {
    if (route.request().method() !== "PATCH") return route.continue();
    held += 1;
    if (held === 1) await release.promise;
    return route.continue();
  });
  const editor = typing.locator(`[data-tree-editor="${id}"]`);
  const open = async () => {
    await rowOf(typing, id).locator("[data-tree-words]").click();
    await typing.keyboard.press("e");
    await expect(editor).toBeFocused();
  };

  await typing.bringToFront();
  await open();
  await editor.fill(first);
  await typing.keyboard.press("Escape");
  await expect(editor).toHaveCount(0);
  await expect.poll(() => held, "the first save hangs").toBe(1);
  await open();
  await editor.fill(whole);
  release.resolve();
  await expect.poll(() => storedText(seeded.key, id), "the first words are stored").toBe(first);
  for (const ms of [130_000, 10_000, 10_000]) await page.clock.fastForward(ms);
  await page.waitForTimeout(1_000);
  expect(
    fromWatcher.filter((body) => body.includes(whole)),
    "the other tab sends nothing of the open field"
  ).toEqual([]);
  expect(await storedText(seeded.key, id)).toBe(first);
  await expect(editor).toHaveValue(whole);

  await typing.evaluate(() =>
    window.addEventListener("pagehide", (event) => event.stopImmediatePropagation(), {
      capture: true,
    })
  );
  await typing.close({ runBeforeUnload: false });
  await expect
    .poll(
      async () => {
        await page.clock.fastForward(2_000);
        return storedText(seeded.key, id);
      },
      { message: "the other tab stores the words of the closed tab", timeout: 30_000 }
    )
    .toBe(whole);
  expect(fromWatcher.filter((body) => body.includes(whole))).toHaveLength(1);
  expect(fromTyping.filter((body) => body.includes(whole))).toEqual([]);
});

for (const what of ["post", "question"] as const) {
  for (const count of [2, 3] as const) {
    // SLOW(>=2s): a seeded issue, three pages, a save held for 5.5 s, two edits of one row and their reads.
    test(`tree-edit-late-save-${count}-tabs: a person changes a saved ${what} in one of ${count} tabs and leaves it, writes newer words in another tab 1.5 s later while the first save hangs, and the first save reaches the server 4 s after the newer words are stored; the server and every tab keep the newer words and show no note`, async ({
      page,
    }) => {
      await page.setViewportSize(DESK);
      const seeded = await seedTree();
      const id = await ownRow(seeded.key, what, "Who reads the log first?");
      const path = `/issues/${seeded.key}/conversation?conversation=tree`;
      const [older, newer] = ["The older words of this row.", "The newer words of this row."];
      await page.goto(path);
      const context = page.context();
      const opened: Page[] = [];
      for (let each = 1; each < count; each += 1) {
        const other = await context.newPage();
        await other.setViewportSize(DESK);
        await other.goto(path);
        await expect(rowOf(other, id)).toBeVisible();
        opened.push(other);
      }
      const [slow] = opened;
      if (slow === undefined) throw new Error("a second tab is open");
      const tabs = [page, ...opened];
      const saves = await holdSaves(slow);
      await leaveWith(slow, id, older);
      await expect.poll(saves.count, "the first save hangs").toBe(1);
      await page.waitForTimeout(1_500);
      await leaveWith(page, id, newer);
      await expect.poll(() => storedText(seeded.key, id), "the newer words are stored").toBe(newer);
      await page.waitForTimeout(4_000);
      const late = slow.waitForResponse((response) => isSave(response.request()));
      saves.release();
      await late;
      await page.waitForTimeout(1_500);

      expect(await storedText(seeded.key, id), "the server keeps the newer words").toBe(newer);
      for (const tab of tabs) {
        await expect(rowOf(tab, id).locator("[data-tree-words]")).toHaveText(newer);
        await expect(treeOf(tab).locator("[data-tree-note]:not(:empty)")).toHaveCount(0);
      }
      await page.reload();
      await expect(rowOf(page, id).locator("[data-tree-words]")).toHaveText(newer);
    });
  }
}

for (const what of ["post", "question"] as const) {
  // SLOW(>=2s): a seeded issue, a page whose reads are held, a change through the API, a refused save and its read.
  test(`tree-edit-other-words: another writer changes a saved ${what} while the person has it open and the page has not read the change; the person's save is refused, the row keeps the person's words with the note, the server keeps the other words, and nothing is sent again`, async ({
    page,
  }) => {
    await page.setViewportSize(DESK);
    const seeded = await seedTree();
    const id = await ownRow(seeded.key, what, "Who reads the log first?");
    const made = id.slice(id.indexOf("/") + 1);
    const [mine, theirs] = ["The person's words for this row.", "Another writer's words."];
    await page.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
    await expect(rowOf(page, id)).toBeVisible();
    const reads = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === `/api/v2/issues/${seeded.key}/tree`,
      async (route) => {
        await reads.promise;
        await route.continue().catch(() => undefined);
      }
    );
    const saves: string[] = [];
    page.on("request", (request) => {
      if (isSave(request)) saves.push(new URL(request.url()).pathname);
    });
    const editor = page.locator(`[data-tree-editor="${id}"]`);
    await rowOf(page, id).locator("[data-tree-words]").click();
    await page.keyboard.press("e");
    await expect(editor).toBeFocused();
    await editor.fill(mine);
    if (what === "post") await editComment(made, { body: theirs });
    else await editAsk(made, { question: theirs });

    const answered = page.waitForResponse((response) => isSave(response.request()));
    await page.keyboard.press("Escape");
    expect((await answered).status(), "the save made over the first words is refused").toBe(409);
    reads.resolve();
    await expect(rowOf(page, id)).toContainText(CHANGED);
    await expect(rowOf(page, id).locator("[data-tree-words]")).toHaveText(mine);
    await page.waitForTimeout(1_500);
    expect(saves, "the refused words were sent again").toHaveLength(1);
    expect(await storedText(seeded.key, id), "the server keeps the other words").toBe(theirs);
  });
}

for (const what of ["post", "question", "requirement", "check"] as const) {
  // SLOW(>=2s): a seeded issue, two browsers of one person, a save held for 5.5 s, two edits of one row and their reads.
  test(`tree-edit-late-save-two-browsers: a person changes a saved ${what} in one browser and leaves it, writes newer words in a second browser 1.5 s later while the first save hangs, and the first save reaches the server 4 s after the newer words are stored; the server refuses it and keeps the newer words, the second browser shows them with no note, and the first keeps its older words with the note`, async ({
    browser,
    page,
  }) => {
    await page.setViewportSize(DESK);
    const seeded = await seedTree();
    const id = await savedRowOf(seeded, what);
    const path = `/issues/${seeded.key}/conversation?conversation=tree`;
    const [older, newer] = ["The older words of this row.", "The newer words of this row."];
    await page.goto(path);
    await expect(rowOf(page, id)).toBeVisible();
    const context = await asUser(browser, "alice");
    try {
      const slow = await context.newPage();
      await slow.setViewportSize(DESK);
      await slow.goto(path);
      await expect(rowOf(slow, id)).toBeVisible();
      const saves = await holdSaves(slow);
      await leaveWith(slow, id, older);
      await expect.poll(saves.count, "the first save hangs").toBe(1);
      await page.waitForTimeout(1_500);
      await leaveWith(page, id, newer);
      await expect.poll(() => storedText(seeded.key, id), "the newer words are stored").toBe(newer);
      await page.waitForTimeout(4_000);
      const late = slow.waitForResponse((response) => isSave(response.request()));
      saves.release();
      expect((await late).status(), "the server refuses the older save").toBe(409);
      await expect(rowOf(slow, id)).toContainText(CHANGED);
      await expect(rowOf(slow, id).locator("[data-tree-words]")).toHaveText(older);
      await page.waitForTimeout(1_500);

      expect(saves.count(), "the older words were sent again").toBe(1);
      expect(await storedText(seeded.key, id), "the server keeps the newer words").toBe(newer);
      await expect(rowOf(page, id).locator("[data-tree-words]")).toHaveText(newer);
      await expect(treeOf(page).locator("[data-tree-note]:not(:empty)")).toHaveCount(0);
      await page.reload();
      await expect(rowOf(page, id).locator("[data-tree-words]")).toHaveText(newer);
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): a seeded issue, a held save, two saves of one row, typing at 100 ms a key, and their reads.
test("tree-edit-again-alone: one person leaves a proposal, opens it again while its save is not answered, changes it again and goes on to the next row; both rows store the person's words and nothing is refused", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  await holdFirstSave(page, seeded.key, 1_500);
  const traffic: string[] = [];
  page.on("request", (request) => {
    if (new URL(request.url()).pathname.endsWith("/node-operations")) traffic.push("sent");
  });
  page.on("response", (response) => {
    if (new URL(response.url()).pathname.endsWith("/node-operations")) {
      traffic.push(String(response.status()));
    }
  });
  await openTree(page, seeded);
  const id = rowIdOf(seeded.second.address);
  const editor = page.locator(`[data-tree-editor="${id}"]`);
  await act(rowOf(page, seeded.second), "Edit").click();
  await expect(editor).toBeFocused();
  await editor.fill(REFUSED);
  await page.keyboard.press("Escape");
  await page.waitForTimeout(120);
  await page.keyboard.press("e");
  await expect(editor).toBeFocused();
  await expect(editor).toHaveValue(REFUSED);
  const again = `${REFUSED} Twice.`;
  await page.keyboard.type(" Twice.", { delay: 100 });
  await page.waitForTimeout(120);
  await rowOf(page, seeded.first).locator("[data-tree-words]").getByText(WORDS.first).click();
  await page.waitForTimeout(120);
  await page.keyboard.press("e");
  await page.waitForTimeout(120);
  await page.keyboard.type(` ${TYPED}`, { delay: 100 });
  await page.keyboard.press("Escape");
  const firstId = rowIdOf(seeded.first.address);
  await expect.poll(() => storedText(seeded.key, firstId)).toBe(`${WORDS.first} ${TYPED}`);
  await expect.poll(() => storedText(seeded.key, id)).toBe(again);
  await expect(rowOf(page, seeded.second).locator("[data-tree-words]")).toHaveText(again);
  await expect(treeOf(page).getByText(CHANGED)).toHaveCount(0);
  await expect(treeOf(page).locator("[data-tree-note]:not(:empty)")).toHaveCount(0);
  const answers = traffic.filter((each) => each !== "sent");
  expect(answers.length, "the node-operations answers").toBeGreaterThanOrEqual(3);
  expect(answers, "an answer refused a save").not.toContain("409");
  expect(
    traffic.slice(0, 2),
    "a second node-operations request went out before the first answer"
  ).toEqual(["sent", "200"]);
});

// SLOW(>=2s): a seeded issue, a stored reject and a stored restore, their reads, and a reload.
test("tree-reject: Reject takes a requirement with the check that serves only it, keeps the check that serves another in place through the next read, and Ctrl+Z restores both under it", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  const seen = trafficOf(page);
  await openTree(page, seeded);

  const first = rowOf(page, seeded.first);
  const only = rowOf(page, seeded.only);
  const shared = rowOf(page, seeded.shared);
  const level = Number(await first.getAttribute("aria-level"));
  await expect(shared).toHaveAttribute("aria-level", String(level + 1));

  await watchRows(page);
  await first.getByText(WORDS.first).click();
  const before = seen.length;
  await act(first, "Reject").click();
  await expect(first).toHaveAttribute("data-tree-state", "rejected");
  await expect(only).toHaveAttribute("data-tree-state", "rejected");
  await expect(shared).toHaveAttribute("data-tree-state", "proposed");
  await wroteThenRead(seen, before);
  await expect(shared).toHaveAttribute("aria-level", String(level + 1));
  await expect(first).toHaveAttribute("data-tree-state", "rejected");
  await expectNothingMoved(page, "select, Reject and the read after it");

  const rejected = await readTree(seeded.key);
  expect(storedOf(rejected, seeded.first)?.state, "the rejected requirement stands, rejected").toBe(
    "rejected"
  );
  expect(storedOf(rejected, seeded.only)?.state, "the check that served only it").toBe("rejected");
  expect(
    storedOf(rejected, seeded.shared)?.parent,
    "the check that serves another requirement stays under the rejected one"
  ).toMatchObject({ id: rowIdOf(seeded.first.address).split("/")[1], kind: "requirement" });

  await watchRows(page);
  const restoring = seen.length;
  await undo(page);
  await expect(first).toHaveAttribute("data-tree-state", "proposed");
  await expect(only).toHaveAttribute("data-tree-state", "proposed");
  await wroteThenRead(seen, restoring);
  await expectNothingMoved(page, "Ctrl+Z of Reject and the read after it");
  const restored = await readTree(seeded.key);
  expect(storedOf(restored, seeded.only)?.state).toBe("proposed");
  expect(storedOf(restored, seeded.shared)?.parent).toMatchObject({
    id: rowIdOf(seeded.first.address).split("/")[1],
    kind: "requirement",
  });

  await page.reload();
  await expect(page.locator("[data-tree-row]")).toHaveCount(ALL_ROWS);
  await expect(shared).toHaveAttribute("aria-level", String(level + 1));
  await expect(act(first, "Reject")).toBeVisible();
});

async function withBearerPage(
  browser: Browser,
  scopes: readonly string[],
  use: (page: Page, bearer: string) => Promise<void>
): Promise<void> {
  const response = await fetch(new URL("/api/v2/me/agent-tokens", baseUrl), {
    body: JSON.stringify({ name: "A reader that may not settle", scopes }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `the mint of the token: ${await response.clone().text()}`).toBe(201);
  const minted: { readonly token: string } = await response.json();
  const { token } = minted;
  const context = await openBearerContext(browser, { bearer: token, origin: baseUrl });
  try {
    await use(await context.newPage(), token);
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): a seeded issue, a minted token, and a page in a context of its own.
test("tree-no-settle: a reader whose credential may write but not settle sees each proposal and no Accept, Edit or Reject", async ({
  browser,
}) => {
  const seeded = await seedTree();
  await withBearerPage(browser, ["person"], async (page, bearer) => {
    const read = await readTree(seeded.key, { Authorization: `Bearer ${bearer}` });
    expect(read.may_write, "the reader may write").toBe(true);
    expect(read.may_settle, "the reader may not settle").toBe(false);
    await page.setViewportSize(DESK);
    await page.goto(new URL(`/issues/${seeded.key}/conversation?conversation=tree`, baseUrl).href);
    await expect(page.locator("[data-tree-row]")).toHaveCount(ALL_ROWS);
    await expect(page.locator('[data-tree-row][data-tree-state="proposed"]')).toHaveCount(4);
    for (const name of ["Accept", "Edit", "Reject"]) {
      await expect(page.getByRole("button", { exact: true, name })).toHaveCount(0);
    }
    await expect(
      rowOf(page, seeded.first).locator("[data-tree-label] [data-node-state]")
    ).toHaveText("Proposed");
  });
});

// SLOW(>=2s): a seeded issue, a later proposal, and the read a comment's event starts.
test("tree-live: a proposal a session makes after the page loaded shows without a reload", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  await openTree(page, seeded);
  await expect(page.getByText(WORDS.late)).toHaveCount(0);
  const [late] = await nodeOperations(seeded.key, [
    { kind: "requirement", op: "create", text: WORDS.late, under: seeded.source },
  ]);
  await createComment(seeded.key, { body: "One more rule is proposed." });
  await expect(rowOf(page, late)).toBeVisible();
  await expect(act(rowOf(page, late), "Accept")).toBeVisible();
});

// SLOW(>=2s): a seeded issue and a stored act at a phone width.
test("tree-phone: at a phone width Accept, Edit and Reject stand on one line inside the page, and a tap on Accept moves no row @phone @phone-only", async ({
  page,
}) => {
  const seeded = await seedTree();
  const seen = trafficOf(page);
  await openTree(page, seeded);
  const first = rowOf(page, seeded.first);
  const width = page.viewportSize()?.width ?? 0;
  expect(width, "the phone's width").toBeLessThan(400);
  const boxes = await Promise.all(
    (["Accept", "Edit", "Reject"] as const).map((name) => act(first, name).boundingBox())
  );
  for (const box of boxes) {
    expect(box, "a button's box").not.toBeNull();
    expect(box?.x ?? -1).toBeGreaterThanOrEqual(0);
    expect((box?.x ?? 0) + (box?.width ?? 0)).toBeLessThanOrEqual(width);
    expect(box?.y, "the buttons share one line").toBe(boxes[0]?.y);
  }

  await act(first, "Accept").scrollIntoViewIfNeeded();
  await watchRows(page);
  const before = seen.length;
  await act(first, "Accept").tap();
  await expect(first).toHaveAttribute("data-tree-state", "settled");
  await wroteThenRead(seen, before);
  await expectNothingMoved(page, "a tap on Accept");
});

const UNWRITTEN_CURSOR = "a-cursor-the-server-never-wrote";

interface PlantedCursors {
  readonly cursors: string[];
  readonly refusals: number[];
  unwritten: number;
}

async function plantCursors(page: Page, key: string): Promise<PlantedCursors> {
  const planted: PlantedCursors = { cursors: [], refusals: [], unwritten: 0 };
  await page.route(
    (url) =>
      url.pathname === `/api/v2/issues/${key}/tree` &&
      url.searchParams.get("view") === "conversation",
    async (route) => {
      const cursor = new URL(route.request().url()).searchParams.get("cursor");
      planted.cursors.push(cursor ?? "first");
      if (cursor !== null || planted.unwritten === 0) {
        await route.continue();
        return;
      }
      planted.unwritten -= 1;
      const response = await route.fetch();
      const answer = await response.json();
      await route.fulfill({ json: { ...answer, cursor: UNWRITTEN_CURSOR }, response });
    }
  );
  page.on("response", (response) => {
    if (new URL(response.url()).searchParams.get("cursor") === UNWRITTEN_CURSOR) {
      planted.refusals.push(response.status());
    }
  });
  return planted;
}

// SLOW(>=2s): a seeded issue, reads whose first page names a cursor the server refuses, and a Retry.
test("tree-cursor: a cursor the server refuses reads the tree again from the first page, with no error shown and no row moved; refusals past the limit show the error with Retry", async ({
  browser,
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  const held = await plantCursors(page, seeded.key);
  await openTree(page, seeded);

  await watchRows(page);
  const before = held.cursors.length;
  held.unwritten = 1;
  await page.evaluate(() =>
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }))
  );
  await expect.poll(() => held.cursors.slice(before)).toEqual(["first", UNWRITTEN_CURSOR, "first"]);
  expect(held.refusals, "the server refuses the cursor").toEqual([400]);
  await expect(page.locator("[data-tree-row]")).toHaveCount(ALL_ROWS);
  await expectNothingMoved(page, "a read whose cursor the server refused");
  await expect(page.getByText("The tree could not be read.")).toHaveCount(0);

  const context = await asUser(browser, "alice");
  try {
    const fresh = await context.newPage();
    await fresh.setViewportSize(DESK);
    const empty = await plantCursors(fresh, seeded.key);
    empty.unwritten = 4;
    await fresh.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
    const failed = fresh.getByText("The tree could not be read.");
    await expect(failed).toBeVisible();
    expect(empty.cursors, "four reads, each refused at its cursor, and no read after them").toEqual(
      Array.from({ length: 4 }, () => ["first", UNWRITTEN_CURSOR]).flat()
    );
    expect(empty.refusals).toEqual([400, 400, 400, 400]);
    await expect(fresh.locator("[data-tree-row]")).toHaveCount(0);
    await fresh.getByRole("button", { exact: true, name: "Retry" }).click();
    await expect(fresh.locator("[data-tree-row]")).toHaveCount(ALL_ROWS);
    await expect(failed).toHaveCount(0);
  } finally {
    await context.close();
  }
});

async function postAtTop(key: string, body: string): Promise<string> {
  const posted = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under: `dispatch://${key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(posted.ok, `the person's post: ${await posted.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await posted.json();
  return `comment/${written.id}`;
}

interface IssueEvent {
  readonly type: string;
  readonly payload: { readonly id?: string; readonly reply_to?: string | null };
}

async function commentEvent(key: string, id: string): Promise<IssueEvent | undefined> {
  const response = await fetch(
    new URL(`/api/v1/issues/${key}/events?order=desc&limit=50`, baseUrl),
    {
      headers: await userHeaders("alice"),
    }
  );
  expect(response.status, `the issue's events: ${await response.clone().text()}`).toBe(200);
  const events: readonly IssueEvent[] = await response.json();
  return events.find(
    (each) => each.type === "comment.created" && `comment/${each.payload.id}` === id
  );
}

// SLOW(>=2s): a seeded issue, two replies stored through the page, their reads, and a reload.
test("tree-beside: a reply to a post saved with no other key stands at the post's level, right after it; a second reply moved with Tab stands one level under the post; both stay after a reload", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const seeded = await seedTree();
  const later = await postAtTop(seeded.key, "A later post at the top of the tree.");
  await page.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
  await expect(page.locator("[data-tree-row]")).toHaveCount(ALL_ROWS + 1);
  const postId =
    (await treeOf(page)
      .locator(`[data-tree-row][data-tree-kind="post"]:not([data-tree-row="${later}"])`)
      .getAttribute("data-tree-row")) ?? "";
  const seededRows = [...seededOrder(seeded, postId), later];
  expect(await drawnOrder(page)).toEqual(seededRows);
  const post = rowOf(page, postId);
  const level = await post.getAttribute("aria-level");
  const line = page.locator("[data-tree-line]");
  const storedWith = async (text: string) =>
    (await readTree(seeded.key)).nodes.find(
      (node) => node.kind === "comment" && node.text === text
    );

  await post.focus();
  await page.keyboard.press("Enter");
  await expect(line).toHaveCount(1);
  await expect(line).toHaveAttribute("aria-level", level ?? "");
  await page.keyboard.type("A first reply at the post's level.");
  await page.keyboard.press("Escape");
  await expect
    .poll(async () => {
      const node = await storedWith("A first reply at the post's level.");
      if (node === undefined) return "not stored";
      return node.parent === null || node.parent.kind === "issue" ? "at the top" : node.parent.kind;
    })
    .toBe("at the top");
  const firstNode = await storedWith("A first reply at the post's level.");
  const first = `comment/${firstNode?.id}`;
  await expect(line).toHaveCount(0);
  await expect(rowOf(page, first)).toHaveAttribute("aria-level", level ?? "");
  expect(await drawnOrder(page), "the reply stands right after the post").toEqual([
    ...seededRows.slice(0, -1),
    first,
    later,
  ]);
  const told = await commentEvent(seeded.key, first);
  expect(told, "the reply is an issue comment that wakes the issue's session").toBeDefined();
  expect(told?.payload.reply_to ?? null, "and no reply in a thread").toBeNull();

  await post.focus();
  await page.keyboard.press("Enter");
  await expect(line).toHaveCount(1);
  await page.keyboard.press("Tab");
  await expect(line).toHaveAttribute("aria-level", String(Number(level) + 1));
  await page.keyboard.type("A second reply one level under the post.");
  await page.keyboard.press("Escape");
  await expect
    .poll(async () => (await storedWith("A second reply one level under the post."))?.parent?.id)
    .toBe(postId.replace(/^comment\//, ""));
  const second = `comment/${(await storedWith("A second reply one level under the post."))?.id}`;
  await expect(line).toHaveCount(0);
  const both = [...seededRows.slice(0, -1), second, first, later];
  await expect(rowOf(page, second)).toHaveAttribute("aria-level", String(Number(level) + 1));
  expect(await drawnOrder(page)).toEqual(both);

  await page.reload();
  await expect(page.locator("[data-tree-row]")).toHaveCount(ALL_ROWS + 3);
  expect(await drawnOrder(page), "nothing moved on the reload").toEqual(both);
  await expect(rowOf(page, first)).toHaveAttribute("aria-level", level ?? "");
  await expect(rowOf(page, second)).toHaveAttribute("aria-level", String(Number(level) + 1));
});

// SLOW(>=2s): a seeded post, a reply written with r and stored through the page, and its read.
test("tree-reply-key: r on a post writes a new row one level under it, whose field takes r as a letter, and the row is stored under that post", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  await createProject({ key: PROJECT, name: "Ordered log" });
  const issue = await createIssue({ project: PROJECT, title: "Reply with r" });
  const postId = await postAtTop(issue.key, "A post to reply to.");
  await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);
  const post = rowOf(page, postId);
  await expect(post).toBeVisible();
  const level = Number(await post.getAttribute("aria-level"));
  const line = page.locator("[data-tree-line]");

  await post.focus();
  await page.keyboard.press("r");
  await expect(line).toHaveCount(1);
  await expect(line).toHaveAttribute("data-tree-parent", postId);
  await expect(line).toHaveAttribute("aria-level", String(level + 1));
  const words = "r: a reply written under the post.";
  await page.keyboard.type(words);
  await expect(line.getByRole("textbox")).toHaveValue(words);
  await page.keyboard.press("Escape");
  await expect
    .poll(async () => {
      const node = (await readTree(issue.key)).nodes.find(
        (each) => each.kind === "comment" && each.text === words
      );
      return node?.parent?.id;
    })
    .toBe(postId.replace(/^comment\//, ""));
  await expect(line).toHaveCount(0);
});

// SLOW(>=2s): a seeded post and two loads of its page, each with a chord pressed on its row.
test("tree-row-chords: on a focused row, the page's t s opens the Spec tab, and the application's g i goes to the Inbox", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  await createProject({ key: PROJECT, name: "Ordered log" });
  const issue = await createIssue({ project: PROJECT, title: "Chords from a row" });
  const postId = await postAtTop(issue.key, "A post to press chords on.");
  const address = `/issues/${issue.key}/conversation?conversation=tree`;
  const post = rowOf(page, postId);
  const path = () => new URL(page.url()).pathname;

  await page.goto(address);
  await post.focus();
  await expect(post).toBeFocused();
  await pressChord(page, "t", "s");
  await expectView(page, "Spec");
  await expect.poll(path).toBe(`/issues/${issue.key}/spec`);

  await page.goto(address);
  await post.focus();
  await expect(post).toBeFocused();
  await pressChord(page, "g", "i");
  await expect.poll(path).toBe("/");
});
interface ReadAnswer {
  readonly selected: readonly string[];
  readonly text: string | null;
}

async function storedAnswer(key: string, ask: string): Promise<ReadAnswer | undefined> {
  const node = (await readTree(key)).nodes.find((each) => each.kind === "ask" && each.id === ask);
  return (node as (ReadNode & { readonly answer?: ReadAnswer }) | undefined)?.answer;
}

// SLOW(>=2s): a seeded issue, one page load and a resize with an open editor.
test("tree-edit-fits: an open row editor grows to show its words after a resize", async ({
  page,
}) => {
  await page.setViewportSize({ height: 1400, width: 1440 });
  await createProject({ key: PROJECT, name: "Ordered log" });
  const issue = await createIssue({ project: PROJECT, title: "Edit a post after resizing" });
  const postId = await postAtTop(issue.key, "A short post.");
  await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);

  const post = rowOf(page, postId);
  await expect(post).toBeVisible();
  await post.focus();
  await page.keyboard.press("e");
  const editor = post.getByRole("textbox", { name: "Row words" });
  await expect(editor).toBeFocused();
  await expect(editor).toHaveValue("A short post.");
  const wide = await editor.evaluate((field) => field.clientWidth);

  await page.setViewportSize({ height: 1400, width: 800 });
  await expect.poll(() => editor.evaluate((field) => field.clientWidth)).toBeLessThan(wide);
  await page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    return promise;
  });
  const typed = "Keep the order.\nCheck the log.\nWait for the reader.\nWrite the result.";
  await editor.fill(typed);
  await expect(editor).toHaveValue(typed);
  await expect
    .poll(() => editor.evaluate((field) => field.scrollHeight - field.clientHeight), {
      message: "the textarea shows every line without scrolling",
    })
    .toBeLessThanOrEqual(0);
});

// SLOW(>=2s): one issue seed and page load, then two keyboard actions with a held frame.
test("tree-edit-after-escape: closing an empty reply leaves focus in the editor opened next", async ({
  page,
}) => {
  await page.setViewportSize({ height: 1400, width: 800 });
  await createProject({ key: PROJECT, name: "Ordered log" });
  const issue = await createIssue({ project: PROJECT, title: "Edit after closing a reply" });
  const words = "The reader keeps her place.";
  const postId = await postAtTop(issue.key, words);
  await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);

  const post = rowOf(page, postId);
  await post.focus();
  await expect(post).toBeFocused();
  await page.keyboard.press("Enter");
  const reply = treeOf(page).locator("[data-tree-line]");
  const draft = reply.locator("textarea");
  await expect(draft).toBeFocused();
  await expect(draft).toHaveValue("");

  const handoff = await draft.evaluateHandle((field, id) => {
    const requestFrame = window.requestAnimationFrame;
    const held: FrameRequestCallback[] = [];
    let returnedBeforeRemoval = false;
    const recordReturn = (event: FocusEvent) => {
      const target = event.target;
      if (
        field.isConnected &&
        target instanceof HTMLElement &&
        target.getAttribute("data-tree-row") === id
      ) {
        returnedBeforeRemoval = true;
      }
    };
    document.addEventListener("focusin", recordReturn);
    window.requestAnimationFrame = (callback) => {
      const event = window.event;
      if (
        event instanceof KeyboardEvent &&
        event.type === "keydown" &&
        event.key === "Escape" &&
        event.target === field &&
        event.defaultPrevented
      ) {
        held.push(callback);
        return requestFrame.call(window, () => {});
      }
      return requestFrame.call(window, callback);
    };
    return {
      restore: () => {
        window.requestAnimationFrame = requestFrame;
        document.removeEventListener("focusin", recordReturn);
        return { held: held.length, returnedBeforeRemoval };
      },
      release: () => {
        const { promise, resolve } = Promise.withResolvers<void>();
        requestFrame.call(window, (at) => {
          for (const callback of held) callback(at);
          requestFrame.call(window, () => resolve());
        });
        return promise;
      },
    };
  }, postId);
  try {
    await page.keyboard.press("Escape");
    const observed = await handoff.evaluate((frame) => frame.restore());
    await expect(reply).toHaveCount(0);
    expect(observed.held, "Escape schedules at most one focus handoff").toBeLessThanOrEqual(1);
    expect(
      observed.held === 1 || observed.returnedBeforeRemoval,
      "Escape queues the handoff or returns focus to the post before removing the reply"
    ).toBe(true);
    await post.focus();
    await expect(post).toBeFocused();
    await page.keyboard.press("e");
    const editor = post.locator("textarea[data-tree-editor]");
    await expect(editor).toBeFocused();

    await handoff.evaluate((frame) => frame.release());
    await expect(editor, "the Escape handoff leaves focus in the post editor").toBeFocused();
    await expect(editor).toHaveValue(words);
  } finally {
    await handoff.evaluate((frame) => frame.restore());
    await handoff.dispose();
  }
});

for (const width of [1440, 800] as const) {
  const mouse = width === 1440;
  // SLOW(>=2s): a seeded issue, a stored edit and a stored answer change, and a reload.
  test(`tree-own-rows-${width}: the reader changes her own post and her own answer in place, and both stand after a reload`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 1400, width });
    const seeded = await seedTree();
    await openTree(page, seeded);
    const postId =
      (await treeOf(page)
        .locator('[data-tree-row][data-tree-kind="post"]')
        .getAttribute("data-tree-row")) ?? "";
    const post = rowOf(page, postId);
    const postWords = post.locator("[data-tree-words]");
    const editor = page.locator(`[data-tree-editor="${postId}"]`);

    await postWords.getByText(WORDS.post).click();
    await expect(post).toHaveAttribute("aria-selected", "true");
    await expect(editor, "the first press only selects").toHaveCount(0);
    if (mouse) {
      const before = await postWords.boundingBox();
      await watchRows(page);
      await postWords.getByText(WORDS.post).click();
      await expect(editor).toBeFocused();
      await expectNothingMoved(page, "the second press that opens the post");
      const after = await postWords.boundingBox();
      expect(after?.y, "the post's words stay where they stood").toBeCloseTo(before?.y ?? -1, 0);
      expect(after?.height, "and keep their lines").toBeCloseTo(before?.height ?? -1, 0);
    } else {
      await postWords.getByText(WORDS.post).click();
      await expect(
        page.locator("[data-tree-line]"),
        "the second press does what Enter does"
      ).toHaveCount(1);
      await page.keyboard.press("Escape");
      await expect(page.locator("[data-tree-line]")).toHaveCount(0);
      await post.focus();
      await page.keyboard.press("e");
      await expect(editor).toBeFocused();
    }
    await expect(editor).toHaveValue(WORDS.post);
    await page.keyboard.press("End");
    await page.keyboard.type(" Even after a crash.");
    await page.keyboard.press("Escape");
    await expect(editor).toHaveCount(0);
    await expect
      .poll(
        async () =>
          (await readTree(seeded.key)).nodes.find((n) => `${n.kind}/${n.id}` === postId)?.text
      )
      .toBe(`${WORDS.post} Even after a crash.`);

    const accepted = rowOf(page, seeded.first);
    await act(accepted, "Accept").click();
    await expect(accepted).toHaveAttribute("data-tree-state", "settled");
    await expect
      .poll(async () => storedOf(await readTree(seeded.key), seeded.first)?.state)
      .toBe("settled");

    const answer = rowOf(page, `ask/${seeded.ask}/answer`);
    const form = answer.locator("[data-tree-answering]");
    const line = answer.locator("[data-tree-answer-line]");
    const fromMenu = async () => {
      await answer.getByRole("button", { name: "Menu of this row" }).click();
      await page.getByRole("menuitem", { name: /^Edit/ }).click();
    };
    if (mouse) {
      await answer.locator("[data-tree-words]").getByText(WORDS.answer).click();
      await expect(form, "the first press only selects").toHaveCount(0);
      await answer.locator("[data-tree-words]").getByText(WORDS.answer).click();
    } else {
      await fromMenu();
    }
    await expect(form.getByRole("radio", { name: "Write order" })).toBeChecked();
    const field = form.getByRole("textbox", { name: "Your answer" });
    await expect(field).toHaveValue(WORDS.answer);
    await field.focus();
    await page.keyboard.press("Escape");
    await expect(form).toHaveCount(0);
    await expect(line).toContainText("Write order");

    if (mouse) {
      await fromMenu();
    } else {
      await answer.focus();
      await page.keyboard.press("e");
    }
    await form.getByRole("radio", { name: "Clock order" }).click();
    await form.getByRole("button", { name: "Save answer" }).click();
    await expect(form).toHaveCount(0);
    await expect(line).toContainText("Clock order");
    await expect
      .poll(async () => (await storedAnswer(seeded.key, seeded.ask))?.selected)
      .toEqual(["Clock order"]);

    expect(
      storedOf(await readTree(seeded.key), seeded.first)?.state,
      "the change corrects the answer's words only: its requirement stays accepted"
    ).toBe("settled");
    await page.goto(`/issues/${seeded.key}/spec?conversation=tree`);
    const specRule = page.locator(`[data-view-requirement="${rowIdOf(seeded.first.address)}"]`);
    await expect(specRule).toBeVisible();
    await expect(
      specRule.locator("[data-view-waits]"),
      "the Spec view still shows it accepted"
    ).toHaveCount(0);
    await page.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
    await expect(page.locator("[data-tree-row]")).toHaveCount(ALL_ROWS);
    await expect(line).toContainText("Clock order");
    await expect(postWords).toContainText("Even after a crash.");
    await expect(accepted).toHaveAttribute("data-tree-state", "settled");
    expect(await drawnOrder(page), "no row moved through the change and the reload").toEqual(
      seededOrder(seeded, postId)
    );
  });
}

for (const what of ["post", "question", "requirement", "check"] as const) {
  // SLOW(>=2s): a seeded issue, a draft in one tab, a second tab that loads twice, and their reads.
  test(`tree-edit-earlier-build: an edit of a ${what} that a tab of an earlier build left unanswered is not sent over newer words while another tab holds a draft of that row; the draft is stored, and the earlier words can be copied`, async ({
    page,
  }) => {
    await page.setViewportSize(DESK);
    const seeded = await seedTree();
    const node = what === "requirement" ? seeded.second : seeded.only;
    const isPosted = what === "post" || what === "question";
    const saved = "The newer saved words.";
    const id = isPosted ? await ownRow(seeded.key, what, saved) : rowIdOf(node.address);
    if (!isPosted) {
      await nodeOperations(seeded.key, [{ node: node.address, op: "text", text: saved }]);
    }
    const path = `/issues/${seeded.key}/conversation?conversation=tree`;
    const draft = "The draft of the newer page.";
    const earlier = "Words of the earlier build.";
    await page.goto(path);
    await rowOf(page, id).locator("[data-tree-words]").click();
    await page.keyboard.press("e");
    const editor = page.locator(`[data-tree-editor="${id}"]`);
    await expect(editor).toBeFocused();
    await editor.fill(draft);

    const old = await page.context().newPage();
    await old.setViewportSize(DESK);
    const key = `earlier-${id.replace("/", "-")}`;
    const requests = {
      check: {
        body: {
          ops: [{ node: node.address, op: "text", revision: node.revision, text: earlier }],
        },
        method: "POST",
        path: `/api/v2/issues/${seeded.key}/node-operations`,
      },
      post: {
        body: { body: earlier },
        method: "PATCH",
        path: `/api/v1/comments/${id.replace("comment/", "")}`,
      },
      question: {
        body: { question: earlier },
        method: "PATCH",
        path: `/api/v2/asks/${id.replace("ask/", "")}`,
      },
    };
    const request = isPosted ? requests[what] : requests.check;
    await old.addInitScript(
      ({ entry, name }) => {
        if (window !== window.top || window.sessionStorage.getItem("seeded") !== null) return;
        window.sessionStorage.setItem("seeded", "1");
        window.sessionStorage.setItem(name, JSON.stringify(entry));
      },
      {
        entry: {
          carried: request.method,
          detail: null,
          issue: seeded.key,
          key,
          keyed: true,
          kind: "write",
          label: "Save the words",
          login: "alice",
          made: "saved",
          presentation: "indicator",
          pressedAt: Date.now(),
          request,
          sent: true,
          state: { status: "sending" },
          target: null,
          version: 1,
        },
        name: `dispatch.write:${key}`,
      }
    );
    const sent: string[] = [];
    old.on("request", (each) => {
      if (each.method() === request.method) sent.push(each.postData() ?? "");
    });
    for (const load of ["the first load", "the next load"]) {
      await old.goto(path);
      await expect(rowOf(old, id)).toBeVisible();
      const pending = old.getByTestId("pending-writes");
      await expect(pending, load).toContainText(earlier);
      await expect(pending.getByRole("button", { name: "Copy your text" }), load).toBeVisible();
      await expect(pending.getByRole("button", { name: "Retry" }), load).toHaveCount(0);
      await old.waitForTimeout(1_500);
      expect(
        sent.filter((body) => body.includes(earlier)),
        `${load}: the earlier words went out`
      ).toEqual([]);
      expect(await storedText(seeded.key, id), load).not.toBe(earlier);
    }

    await page.bringToFront();
    await expect(editor).toHaveValue(draft);
    await editor.press("Escape");
    await expect.poll(() => storedText(seeded.key, id), "the draft is stored").toBe(draft);
    await expect(wordsOf(rowOf(page, id))).toHaveText(draft);
  });
}
