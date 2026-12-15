/** @stack real the thread is the server's comment thread, the document opens the server's live
 *  room, and a reply is a write the server answers or refuses */
import { createHash } from "node:crypto";
import { writeFile } from "node:fs/promises";
import type { Browser, TestInfo } from "@playwright/test";

import type { ArtifactText } from "../web/src/api/types";
import { setInterests, setLiveSessions } from "./agents";
import {
  answerAsk,
  createArtifactComment,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  getArtifactText,
  getAsk,
  getComment,
  getInbox,
  listAskFollowers,
  listMyDefinitions,
  markThreadRead,
  patchIssue,
} from "./api";
import {
  badgeOf,
  defineRule,
  keptRewrite,
  pressMenuItem,
  rewriteRule,
  selectWords,
} from "./ask-card";
import { recordClipboard } from "./clipboard";
import { setModelRules } from "./fake-model-helpers";
import { nextFrames } from "./frames";
import { inboxPane, paneScroller, readingView } from "./inbox-pane";
import { waitOutPlacement } from "./inbox-pane-scroll";
import {
  asSession,
  holdReadMarks,
  OTHER_SESSION,
  replyRowId,
  THREAD_SESSION,
} from "./inbox-threads";
import { isPhone } from "./reading-pane";
import { refusePosts, WRITE_REFUSED_TEXT } from "./sends";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * The Inbox's reading column over a comment thread anchored in a document:
 * the thread draws its own content at the press, before and whatever its document's reads do,
 * and once the document is read and the editor draws the thread's block, the thread moves under
 * that block with no further press, keeping what the reader holds in it and where they read it.
 *
 * Each row holds the document's own read (`GET /api/v1/artifacts/{id}`) while the reader works
 * in the thread, then lets it go.
 */

const SECTION_HEADING = "Replay window";
const ANCHOR_QUOTE = "replays the ledger";
const SECOND_QUOTE = "three attempts per lease";

const documentContent = [
  "# Mirror runbook",
  "",
  ...Array.from({ length: 30 }, (_, index) => [
    `Runbook note ${index + 1}: the ledger and the mirror each keep a clock of their own.`,
    "",
  ]).flat(),
  `## ${SECTION_HEADING}`,
  "",
  "The mirror replays the ledger on a cold start, window by window.",
  "",
  ...Array.from({ length: 20 }, (_, index) => [
    `Window note ${index + 1}: the mirror keeps its own window.`,
    "",
  ]).flat(),
  "The replay budget is three attempts per lease.",
  "",
].join("\n");

/** A reply long enough that a few of them run past the column. */
function longReply(n: number): string {
  return Array.from(
    { length: 6 },
    (_, index) => `Reply ${n}, paragraph ${index + 1}: the replay window and the lease budget.`
  ).join("\n\n");
}

/** An issue whose spec holds `documentContent`, and a thread of alice's anchored to
 *  `ANCHOR_QUOTE` in it with the session's `replies`, the first `read` of them read. */
async function seedSpecThread(replies: readonly string[], read = 0) {
  await createProject({ key: "PLACE", name: "Placement" });
  const issue = await createIssue({
    project: "PLACE",
    spec: documentContent,
    title: "Mirror replay",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: ANCHOR_QUOTE },
    body: "How far back does a cold start replay?",
  });
  const answers = [];
  for (const body of replies) {
    answers.push(await createComment(issue.key, { body, reply_to: root.id }, asSession()));
  }
  const readThrough = answers[read - 1]?.created_at;
  if (readThrough !== undefined) await markThreadRead(root.id, readThrough);
  const artifactId = root.anchor?.artifact_id;
  const blockId = root.anchor?.block_id;
  if (artifactId === undefined || blockId === undefined || blockId === null) {
    throw new Error("the root comment was not anchored to a block of the spec");
  }
  return { answers, artifactId, blockId, issueKey: issue.key, root };
}

/** Holds every `GET` to `pattern` until the returned call, as a slow server would. */
async function holdGets(page: Page, pattern: string): Promise<() => void> {
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  await page.route(pattern, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    await held;
    return route.fallback();
  });
  return release;
}

/** Holds the document's own read until the returned call, so the column draws the thread before
 *  its document is read. */
function holdDocument(page: Page, artifactId: string): Promise<() => void> {
  return holdGets(page, `**/api/v1/artifacts/${artifactId}`);
}

interface ComputedResponse {
  body: Buffer;
  delivered: boolean;
  url: string;
}

interface ComputedHold {
  release: () => void;
  releaseRefreshes: () => void;
  snapshots: ComputedResponse[];
}

async function holdComputedGets(
  page: Page,
  pattern: string,
  holdRefreshes = false,
  passInitial = false
): Promise<ComputedHold> {
  const held = Promise.withResolvers<void>();
  const refreshes = Promise.withResolvers<void>();
  const snapshots: ComputedResponse[] = [];
  await page.route(pattern, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    const response = await route.fetch();
    expect(response.ok(), `the held placement read ${response.url()}`).toBe(true);
    const snapshot = { body: await response.body(), delivered: false, url: response.url() };
    snapshots.push(snapshot);
    const position = snapshots.length - 1;
    if (!passInitial || position !== 0) {
      await (holdRefreshes && position > (passInitial ? 1 : 0) ? refreshes.promise : held.promise);
    }
    await route.fulfill({ body: snapshot.body, response });
    snapshot.delivered = true;
  });
  return { release: held.resolve, releaseRefreshes: refreshes.resolve, snapshots };
}

async function computedSnapshot(hold: ComputedHold, position = 0): Promise<ComputedResponse> {
  await expect.poll(() => hold.snapshots.length).toBeGreaterThan(position);
  const snapshot = hold.snapshots[position];
  expect(snapshot.delivered).toBe(false);
  return snapshot;
}

async function placementEvidence(
  info: TestInfo,
  name: string,
  evidence: Record<string, unknown>
): Promise<void> {
  const path = info.outputPath(`${name}.json`);
  await writeFile(path, JSON.stringify(evidence, null, 2));
  await info.attach(name, { contentType: "application/json", path });
}

function responseEvidence(snapshot: ComputedResponse) {
  return {
    bytes: snapshot.body.length,
    delivered: snapshot.delivered,
    path: new URL(snapshot.url).pathname,
    sha256: createHash("sha256").update(snapshot.body).digest("hex"),
  };
}

/** Each document the page opens a live room for, in order. */
function watchRooms(page: Page): () => string[] {
  const rooms: string[] = [];
  page.on("websocket", (socket) => {
    const room = /\/ws\/doc\/([^/?#]+)/.exec(socket.url());
    if (room !== null) rooms.push(decodeURIComponent(room[1]));
  });
  return () => [...rooms];
}

/** Opens the Inbox with read marks held and selects the thread's row with the pointer. */
async function openThread(page: Page, threadId: string): Promise<Locator> {
  await holdReadMarks(page);
  await page.goto("/");
  await selectThread(page, threadId);
  return inboxPane(page);
}

async function selectThread(page: Page, threadId: string): Promise<void> {
  await selectInboxRow(page, replyRowId(threadId));
}

/** Selects the Inbox row `rowId` with the pointer, on the row's own time. */
async function selectInboxRow(page: Page, rowId: string): Promise<void> {
  const row = page.locator(`[data-inbox-row="${rowId}"]`);
  await expect(row).toBeVisible();
  await row.locator("time").first().click();
  await page.mouse.move(0, 0);
  await expect(row).toHaveAttribute("data-inbox-selected", "true");
}

/** The thread standing alone in the column, before its document places it. */
function earlyThread(pane: Locator, threadId: string): Locator {
  return pane.locator(`[data-inbox-pane-early] [data-inbox-thread="${threadId}"]`);
}

/** The thread placed under its block in the document. */
function placedThread(pane: Locator, blockId: string, threadId: string): Locator {
  return pane.locator(
    `[data-dispatch-thread-anchor="${blockId}"] [data-inbox-placed="${threadId}"] [data-inbox-thread="${threadId}"]`
  );
}

/** Where turn `id` stands under the top of the column's scroller, in pixels. */
function turnOffset(page: Page, id: string): Promise<number> {
  return paneScroller(page).evaluate((scroller, turnId) => {
    const turn = scroller.querySelector(`[data-inbox-thread-turn="${turnId}"]`);
    if (turn === null) throw new Error(`turn ${turnId} is not drawn`);
    return turn.getBoundingClientRect().top - scroller.getBoundingClientRect().top;
  }, id);
}

/** Every value the column's scroll position takes from now, read at each frame. */
async function recordScroll(page: Page): Promise<() => Promise<number[]>> {
  const seen = await paneScroller(page).evaluateHandle((scroller) => {
    const values: number[] = [];
    const read = () => {
      if (values.at(-1) !== scroller.scrollTop) values.push(scroller.scrollTop);
      requestAnimationFrame(read);
    };
    read();
    return values;
  });
  return () => seen.jsonValue();
}

/** The reply box's caret and whether it holds the focus. */
function caretOf(field: Locator) {
  return field.evaluate((box) => {
    if (!(box instanceof HTMLTextAreaElement)) throw new Error("the reply box is no textarea");
    return {
      caret: [box.selectionStart, box.selectionEnd, box.selectionDirection],
      focused: document.activeElement === box,
    };
  });
}

// SLOW(>=2s): an issue with a long spec and a thread seeded, the document read held and let go.
test("an anchored thread draws its own content while its document is held, then moves under its block with no further press", async ({
  browser,
}) => {
  const seeded = await seedSpecThread(["One hour, then it gives up."]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const rooms = watchRooms(page);
    const release = await holdDocument(page, seeded.artifactId);
    const pane = await openThread(page, seeded.root.id);

    const early = earlyThread(pane, seeded.root.id);
    await expect(early).toContainText("How far back does a cold start replay?");
    await expect(early).toContainText("One hour, then it gives up.");
    await expect(pane.locator("[data-inbox-thread-quote]")).toHaveCount(0);
    await expect(pane.locator("[data-dispatch-thread-anchor]")).toHaveCount(0);
    expect(rooms()).toEqual([]);

    release();
    await expect(placedThread(pane, seeded.blockId, seeded.root.id)).toBeVisible();
    await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
    await expect(pane.locator("[data-inbox-pane-fallback]")).toHaveCount(0);
    await expect(pane.locator("[data-inbox-thread-quote]")).toHaveCount(0);
    expect(rooms()).toEqual([seeded.artifactId]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a thread of six replies seeded, a draft written and the fold opened before placement.
test("placement keeps the reply's draft, focus, caret and selection, the open fold, and the turn the reader reads where it stands", async ({
  browser,
}) => {
  const replies = Array.from({ length: 6 }, (_, index) => `Reply ${index + 1} about the replay.`);
  const seeded = await seedSpecThread(replies, 6);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const release = await holdDocument(page, seeded.artifactId);
    const pane = await openThread(page, seeded.root.id);
    const early = earlyThread(pane, seeded.root.id);
    await early.getByRole("button", { name: "Show 4 earlier replies" }).click();
    await expect(early.locator("[data-inbox-thread-turn]")).toHaveCount(7);
    const field = pane.getByRole("textbox", { name: "Reply" });
    await field.fill("Half a reply");
    await field.evaluate((box) => {
      if (!(box instanceof HTMLTextAreaElement)) throw new Error("the reply box is no textarea");
      box.setSelectionRange(2, 6, "backward");
    });
    const readTurn = seeded.answers[0]?.id ?? "";
    const before = await turnOffset(page, readTurn);

    release();
    const placed = placedThread(pane, seeded.blockId, seeded.root.id);
    await expect(placed).toBeVisible();
    await expect(placed.locator("[data-inbox-thread-turn]")).toHaveCount(7);
    await expect(field).toHaveValue("Half a reply");
    expect(await caretOf(field)).toEqual({ caret: [2, 6, "backward"], focused: true });
    await expect
      .poll(async () => Math.abs((await turnOffset(page, readTurn)) - before))
      .toBeLessThan(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a thread seeded, a reply sent and held across placement, then refused.
test("a reply still out when the document places the thread keeps its draft, and its refusal shows under the block", async ({
  browser,
}) => {
  const seeded = await seedSpecThread(["One hour, then it gives up."]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const release = await holdDocument(page, seeded.artifactId);
    const pane = await openThread(page, seeded.root.id);
    const refuse = await refusePosts(page, `**/api/v1/issues/${seeded.issueKey}/comments`);
    const field = pane.getByRole("textbox", { name: "Reply" });
    await field.fill("Sent before the document");
    await pane.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    release();
    const placed = placedThread(pane, seeded.blockId, seeded.root.id);
    await expect(placed).toBeVisible();
    await expect(field).toBeDisabled();
    await expect(field).toHaveValue("Sent before the document");

    refuse();
    await expect(pane.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toHaveValue("Sent before the document");
    await expect(field).toBeEnabled();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a thread seeded, a reply sent and answered before the document is let go.
test("a reply answered before placement stays in the thread once it is placed", async ({
  browser,
}) => {
  const seeded = await seedSpecThread(["One hour, then it gives up."]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const release = await holdDocument(page, seeded.artifactId);
    const pane = await openThread(page, seeded.root.id);
    const field = pane.getByRole("textbox", { name: "Reply" });
    await field.fill("Answered before the document");
    await pane.getByRole("button", { exact: true, name: "Send" }).click();
    const early = earlyThread(pane, seeded.root.id);
    await expect(early).toContainText("Answered before the document");
    await expect(field).toHaveValue("");

    release();
    const placed = placedThread(pane, seeded.blockId, seeded.root.id);
    await expect(placed).toBeVisible();
    await expect(placed).toContainText("Answered before the document");
    await expect(placed.locator("[data-inbox-thread-turn]")).toHaveCount(3);
    await expect(field).toHaveValue("");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): actual document responses are computed before the successful early reply and delivered after it.
test("precomputed placement: a successful early reply survives older document bytes", async ({
  browser,
}, info) => {
  const replies = Array.from({ length: 6 }, (_, index) => `An older reply ${index + 1}.`);
  const seeded = await seedSpecThread(replies, replies.length);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const document = await holdComputedGets(page, `**/api/v1/artifacts/${seeded.artifactId}`);
    const text = await holdComputedGets(page, `**/api/v1/artifacts/${seeded.artifactId}/text*`);
    const pane = await openThread(page, seeded.root.id);
    const oldDocument = await computedSnapshot(document);
    const oldText = await computedSnapshot(text);
    const older = await getComment(seeded.root.id);
    expect(older.replies?.map((reply) => reply.body)).toEqual(replies);
    const early = earlyThread(pane, seeded.root.id);
    await early.getByRole("button", { name: "Show 4 earlier replies" }).click();
    await expect(early.locator("[data-inbox-thread-turn]")).toHaveCount(7);
    const field = early.getByRole("textbox", { name: "Reply" });
    const body = "A successful reply before the computed document arrives";
    await field.fill(body);
    await early.getByRole("button", { exact: true, name: "Send" }).click();
    await page.mouse.move(0, 0);
    await expect(early).toContainText(body);
    await expect(field).toHaveValue("");
    const stored = (await getComment(seeded.root.id)).replies?.find((reply) => reply.body === body);
    expect(stored).toMatchObject({
      artifact_id: null,
      ask_id: null,
      issue_key: seeded.issueKey,
      reply_to: seeded.root.id,
    });
    await expect(page.locator(`[data-inbox-row="${replyRowId(seeded.root.id)}"]`)).toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
    await field.fill("A second draft after the successful early reply.");
    await field.evaluate((box) => {
      if (!(box instanceof HTMLTextAreaElement)) throw new Error("the reply box is no textarea");
      box.setSelectionRange(3, 8, "backward");
    });
    expect(oldDocument.delivered).toBe(false);
    expect(oldText.delivered).toBe(false);
    document.release();
    text.release();
    const placed = placedThread(pane, seeded.blockId, seeded.root.id);
    await expect(placed).toContainText(body);
    await expect(placed.locator("[data-inbox-thread-turn]")).toHaveCount(8);
    const placedField = placed.getByRole("textbox", { name: "Reply" });
    await expect(placedField).toHaveValue("A second draft after the successful early reply.");
    expect(await caretOf(placedField)).toEqual({ caret: [3, 8, "backward"], focused: true });
    await expect(page.locator(`[data-inbox-row="${replyRowId(seeded.root.id)}"]`)).toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
    await placementEvidence(info, "precomputed-reply", {
      document: responseEvidence(oldDocument),
      text: responseEvidence(oldText),
      olderReplyIds: older.replies?.map((reply) => reply.id),
      stored,
    });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a long thread seeded, read to its third reply, scrolled before placement.
test("the early thread opens at its first unread reply, and placement after the reader scrolls keeps their place with no scroll of its own", async ({
  browser,
}) => {
  const replies = Array.from({ length: 8 }, (_, index) => longReply(index + 1));
  const seeded = await seedSpecThread(replies, 3);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const release = await holdDocument(page, seeded.artifactId);
    const pane = await openThread(page, seeded.root.id);
    const firstUnread = seeded.answers[3]?.id ?? "";
    await expect(earlyThread(pane, seeded.root.id)).toContainText("Reply 8, paragraph 6");
    await expect.poll(async () => Math.round(await turnOffset(page, firstUnread))).toBe(0);

    await paneScroller(page).hover();
    await page.mouse.wheel(0, 120);
    await expect
      .poll(async () => Math.round(await turnOffset(page, firstUnread)))
      .toBeLessThan(-60);
    const before = await turnOffset(page, firstUnread);
    const scrolls = await recordScroll(page);

    release();
    await expect(placedThread(pane, seeded.blockId, seeded.root.id)).toBeVisible();
    await expect
      .poll(async () => Math.abs((await turnOffset(page, firstUnread)) - before))
      .toBeLessThan(1);
    const heading = pane.getByRole("heading", { name: SECTION_HEADING });
    const headingTop = await heading.evaluate((node) => node.getBoundingClientRect().top);
    const columnTop = await paneScroller(page).evaluate((node) => node.getBoundingClientRect().top);
    // The section's heading is not scrolled to the column's top over the thread.
    expect(Math.round(headingTop - columnTop)).toBeLessThan(0);
    // One scroll holds the reader's turn as the thread moves; nothing scrolls after it.
    const seen = await scrolls();
    expect(seen.length).toBeLessThanOrEqual(2);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the document's read refused while the thread stands alone.
test("a document that cannot be read leaves the thread alone with its quote, and opens no room", async ({
  browser,
}) => {
  const seeded = await seedSpecThread(["One hour, then it gives up."]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const rooms = watchRooms(page);
    await page.route(`**/api/v1/artifacts/${seeded.artifactId}`, (route) =>
      route.request().method() === "GET"
        ? route.fulfill({
            body: JSON.stringify({ code: "NOT_FOUND", error: "no such document" }),
            contentType: "application/json",
            status: 404,
          })
        : route.fallback()
    );
    const pane = await openThread(page, seeded.root.id);
    const fallback = pane.locator("[data-inbox-pane-fallback]");
    await expect(fallback.locator(`[data-inbox-thread="${seeded.root.id}"]`)).toContainText(
      "One hour, then it gives up."
    );
    await expect(fallback.locator("[data-inbox-thread-quote]")).toHaveText(ANCHOR_QUOTE);
    await expect(pane.getByRole("textbox", { name: "Reply" })).toBeEnabled();
    await expect(pane.locator("[data-dispatch-thread-anchor]")).toHaveCount(0);
    expect(rooms()).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): five project documents, each with a thread, walked with the clock held.
// The column selects the first row by itself as the list lands, so that row's selection has
// stood still and its document is built before the walk; the walk is `j` over the other four.
test("holding j from a placed thread over the threads of four more documents draws each and opens one room, for the row the selection stops on", async ({
  browser,
}) => {
  await createProject({ key: "WALK", name: "Walk" });
  const byThread = new Map<string, string>();
  for (const n of [1, 2, 3, 4, 5]) {
    const created = await createProjectDocument("WALK", {
      content: `# Document ${n}\n\nThe lease of document ${n} holds three attempts.\n`,
      name: `walk-${n}.md`,
    });
    const root = await createArtifactComment(created.artifact.id, {
      anchor: { artifact: created.artifact.slug, quote: `document ${n}` },
      body: `The root of document ${n}.`,
    });
    await createArtifactComment(
      created.artifact.id,
      { body: `A reply in document ${n}.`, reply_to: root.id },
      asSession()
    );
    byThread.set(root.id, created.artifact.id);
  }
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const rooms = watchRooms(page);
    await page.clock.install();
    await holdReadMarks(page);
    await page.goto("/");
    const rows = page.locator('[data-inbox-row^="reply:"]');
    await expect(rows).toHaveCount(5);
    const order = await settledValue("the Inbox's thread rows in list order", () =>
      rows.evaluateAll((nodes) =>
        nodes.map((node) =>
          node instanceof HTMLElement ? (node.dataset.inboxRow ?? "").slice("reply:".length) : ""
        )
      )
    );
    const first = order[0] ?? "";
    await selectThread(page, first);
    const pane = inboxPane(page);
    await expect(pane.locator(`[data-inbox-placed="${first}"]`)).toBeVisible();
    // Rooms of the walked documents only: the first document's socket may reconnect across the
    // clock's jump.
    const walked = () => rooms().filter((room) => room !== byThread.get(first));
    await page.clock.pauseAt(Date.now() + 60_000);
    for (const threadId of order.slice(1)) {
      await page.keyboard.press("j");
      await expect(page.locator(`[data-inbox-row="${replyRowId(threadId)}"]`)).toHaveAttribute(
        "data-inbox-selected",
        "true"
      );
      // The clock stands paused so the settle timer cannot start a build, but TanStack hands a
      // read's answer over on a zero timer; each read moves the clock 1 ms so that timer fires,
      // a few ms in all against the 200 ms the selection must stand still.
      await expect
        .poll(async () => {
          await page.clock.runFor(1);
          return (await earlyThread(pane, threadId).allTextContents()).join("");
        })
        .toContain("A reply in document");
    }
    expect(walked()).toEqual([]);
    await page.clock.resume();
    const last = order.at(-1) ?? "";
    await expect(pane.locator(`[data-inbox-placed="${last}"]`)).toBeVisible();
    expect(walked()).toEqual([byThread.get(last)]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two threads on two blocks of one spec, the second opened after the first is placed.
test("a thread then another thread of another block of the same document keep its one built editor", async ({
  browser,
}) => {
  const seeded = await seedSpecThread(["One hour, then it gives up."]);
  const second = await createComment(seeded.issueKey, {
    anchor: { artifact: "spec", quote: SECOND_QUOTE },
    body: "Is three attempts enough?",
  });
  await createComment(
    seeded.issueKey,
    { body: "It has been so far.", reply_to: second.id },
    asSession()
  );
  const secondBlock = second.anchor?.block_id ?? "";
  expect(secondBlock).not.toBe(seeded.blockId);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const rooms = watchRooms(page);
    const pane = await openThread(page, seeded.root.id);
    await expect(placedThread(pane, seeded.blockId, seeded.root.id)).toBeVisible();
    await pane
      .locator(".ProseMirror")
      .evaluate((editor) => editor.setAttribute("data-place-kept", ""));

    await selectThread(page, second.id);
    await expect(placedThread(pane, secondBlock, second.id)).toBeVisible();
    await expect(pane.locator(".ProseMirror[data-place-kept]")).toHaveCount(1);
    expect(rooms()).toEqual([seeded.artifactId]);
  } finally {
    await alice.close();
  }
});

// ---------------------------------------------------------------------------
// Decision blocks: the early form, drawn from the block's readiness before its document.
// ---------------------------------------------------------------------------

const DECISION_QUESTION = "Which service moves first?";
const READINESS = "**/api/v2/artifacts/*/blocks/*/readiness*";

/** Decision block `blockId` asking `question`, with the blank line after it. */
function decisionLines(blockId: string, question: string): string[] {
  return [
    `:::ask{#${blockId} urgency="med" multiple="false" state="open"}`,
    question,
    "",
    "- Ledger first",
    "- Mirrors first",
    ":::",
    "",
  ];
}

/** The ask the server opened for decision block `blockId`, once alice's Inbox lists it, and the
 *  document the block stands in. */
async function indexedDecision(blockId: string): Promise<{ artifactId: string; askId: string }> {
  let askId: string | undefined;
  let artifactId: string | undefined;
  await expect
    .poll(
      async () => {
        const row = (await getInbox()).find((listed) => listed.block_id === blockId);
        askId = row?.id;
        artifactId = row?.block_artifact?.id;
        return askId !== undefined && artifactId !== undefined;
      },
      { message: "SETUP: the server indexes the decision block into alice's Inbox" }
    )
    .toBe(true);
  if (askId === undefined || artifactId === undefined) {
    throw new Error("the decision block opened no ask");
  }
  return { artifactId, askId };
}

/** An issue whose spec holds the decision block `blockId` under a heading, and the row alice's
 *  Inbox opens it from. An open decision is a question row of its own. An `answered` one has left
 *  her questions, and the session's comment under her answer makes it a Reply row, as the press
 *  seed's answered decisions are. */
async function seedDecision(blockId: string, answered = false, authored = false) {
  const project = answered ? "ANSWERED" : "DECIDE";
  await createProject({ key: project, name: answered ? "Answered decisions" : "Decisions" });
  const issue = await createIssue(
    {
      project,
      spec: [
        "# Rollout",
        "",
        "## Rollout order",
        "",
        "The ledger and the mirrors move in turn.",
        "",
        ...decisionLines(blockId, DECISION_QUESTION),
      ].join("\n"),
      title: "Rollout order",
    },
    authored
      ? {
          ...asSession(),
          actor: {
            ...asSession().actor,
            origin: { session_title: "Placement planner", tmux: "placement:1.2" },
          },
        }
      : {}
  );
  const { artifactId, askId } = await indexedDecision(blockId);
  if (answered) {
    await answerAsk(askId, { expected_edited_at: null, selected: ["Ledger first"] });
    await createComment(issue.key, { ask_id: askId, body: "Ledger first, I think." }, asSession());
  }
  return {
    answered,
    artifactId,
    askId,
    blockId,
    issueKey: issue.key,
    row: answered ? replyRowId(askId) : askId,
  };
}

/** An issue whose spec holds two decisions in one section, as the press seed's does: the first
 *  under its heading, the second 30 paragraphs further down. */
async function seedFarDecision() {
  await createProject({ key: "DECIDE", name: "Decisions" });
  await createIssue({
    project: "DECIDE",
    spec: [
      "# Rollout",
      "",
      "## Rollout order",
      "",
      ...decisionLines("near-order", DECISION_QUESTION),
      ...Array.from({ length: 30 }, (_, index) => [
        `Part ${index + 1}: the ledger and the mirrors must each finish their previous reading.`,
        "",
      ]).flat(),
      ...decisionLines("far-order", "Which reading ships second?"),
    ].join("\n"),
    title: "Rollout order",
  });
  const near = await indexedDecision("near-order");
  const far = await indexedDecision("far-order");
  return { artifactId: far.artifactId, far: far.askId, near: near.askId };
}

/** The decision's early form in the column, before its document places it. */
function earlyDecision(pane: Locator): Locator {
  return pane.locator('[data-inbox-pane-early] section[aria-label="Decision"]');
}

/** The decision's footer placed in its block of the document. */
function placedDecision(pane: Locator, blockId: string, askId: string): Locator {
  return pane.locator(`[data-dispatch-ask-block="${blockId}"] [data-inbox-placed="${askId}"]`);
}

/** Whether `element` stands wholly inside the column's visible box. */
function inColumn(element: Locator): Promise<boolean> {
  return element.evaluate((node) => {
    const column = node.closest("[data-inbox-pane-scroller]");
    if (column === null) throw new Error("the element stands outside the column");
    const box = node.getBoundingClientRect();
    const visible = column.getBoundingClientRect();
    return box.top >= visible.top - 1 && box.bottom <= visible.bottom + 1;
  });
}

/** Whether `element`'s top stands inside the column's visible box: where the base's section
 *  placement leaves a card right under its heading, cut or not by the column's foot. */
function topInColumn(element: Locator): Promise<boolean> {
  return element.evaluate((node) => {
    const column = node.closest("[data-inbox-pane-scroller]");
    if (column === null) throw new Error("the element stands outside the column");
    const top = node.getBoundingClientRect().top;
    const visible = column.getBoundingClientRect();
    return top >= visible.top - 1 && top < visible.bottom;
  });
}

/** Whether the page has drawn a decision's early form at any time since it loaded. */
async function watchEarlyDecision(page: Page): Promise<() => Promise<boolean>> {
  await page.addInitScript(() => {
    const seen = { early: false };
    Object.assign(window, { earlyDecisionSeen: seen });
    new MutationObserver(() => {
      if (document.querySelector('[data-inbox-pane-early] section[aria-label="Decision"]')) {
        seen.early = true;
      }
    }).observe(document, { childList: true, subtree: true });
  });
  return () =>
    page.evaluate(
      () => (window as unknown as { earlyDecisionSeen: { early: boolean } }).earlyDecisionSeen.early
    );
}

// SLOW(>=2s): an open and an answered decision seeded, each opened from its own row with its
// readiness and document held.
test("a decision draws nothing of its own until its readiness answers, then its question and the placed card's controls before its document, and is placed under its block with no further press", async ({
  browser,
}) => {
  for (const answered of [false, true]) {
    const seeded = await seedDecision(answered ? "place-reply" : "place-order", answered);
    const rowId = seeded.row;
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const rooms = watchRooms(page);
      const releaseReadiness = await holdGets(page, READINESS);
      const releaseDocument = await holdDocument(page, seeded.artifactId);
      await holdReadMarks(page);
      const asked = page.waitForRequest(READINESS);
      await page.goto("/");
      await selectInboxRow(page, rowId);
      const pane = inboxPane(page);
      await asked;
      await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
      await expect(pane.getByRole("radio")).toHaveCount(0);

      releaseReadiness();
      const early = earlyDecision(pane);
      await expect(early).toContainText(DECISION_QUESTION);
      if (answered) {
        await expect(early.getByRole("button", { name: "Change answer" })).toBeVisible();
        await expect(early.getByRole("radio")).toHaveCount(0);
      } else {
        await expect(early.getByRole("radio", { exact: true, name: "Ledger first" })).toBeVisible();
        await expect(
          early.getByRole("radio", { exact: true, name: "Mirrors first" })
        ).toBeVisible();
        await expect(early.getByRole("button", { exact: true, name: "Ask back" })).toBeVisible();
      }
      expect(rooms()).toEqual([]);

      releaseDocument();
      await expect(placedDecision(pane, seeded.blockId, seeded.askId)).toBeVisible();
      await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
      await expect(pane.locator(`[data-inbox-decision="${seeded.askId}"]`)).toHaveCount(1);
      await expect(pane.locator(":is([data-ask-card], [data-ask-record])")).toHaveCount(1);
      expect(rooms()).toEqual([seeded.artifactId]);
    } finally {
      await alice.close();
    }
  }
});

// SLOW(>=2s): a decision seeded, an answer drafted in its early form before the document is let go.
test("a decision's answer box keeps its pick, draft, focus, caret and selection through placement", async ({
  browser,
}) => {
  const seeded = await seedDecision("draft-order");
  const rowId = seeded.row;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const releaseDocument = await holdDocument(page, seeded.artifactId);
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, rowId);
    const pane = inboxPane(page);
    const early = earlyDecision(pane);
    await early.getByRole("radio", { exact: true, name: "Ledger first" }).click();
    const box = early.locator("[data-ask-answer]");
    await box.fill("Ledger first, the mirrors after.");
    await box.evaluate((field) => {
      if (!(field instanceof HTMLTextAreaElement)) throw new Error("the answer box is no textarea");
      field.setSelectionRange(2, 6, "backward");
    });

    releaseDocument();
    const placed = placedDecision(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    const field = placed.locator("[data-ask-answer]");
    await expect(field).toHaveValue("Ledger first, the mirrors after.");
    expect(await caretOf(field)).toEqual({ caret: [2, 6, "backward"], focused: true });
    await expect(placed.getByRole("radio", { exact: true, name: "Ledger first" })).toBeChecked();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision seeded, an answer sent from its early form and held across placement.
test("a decision's answer still out when the document places it stays out, and its refusal shows on the placed card", async ({
  browser,
}) => {
  const seeded = await seedDecision("refuse-order");
  const rowId = seeded.row;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const releaseDocument = await holdDocument(page, seeded.artifactId);
    const refuse = await refusePosts(page, `**/api/v1/asks/${seeded.askId}/answer`);
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, rowId);
    const pane = inboxPane(page);
    const early = earlyDecision(pane);
    await early.getByRole("radio", { exact: true, name: "Ledger first" }).click();
    await early.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect(early.getByRole("button", { name: "Answering…" })).toBeVisible();

    releaseDocument();
    const placed = placedDecision(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    await expect(placed.getByRole("button", { name: "Answering…" })).toBeVisible();

    refuse();
    await expect(placed.getByRole("alert")).toContainText("Could not save your answer.");
    await expect(placed.getByRole("radio", { exact: true, name: "Ledger first" })).toBeChecked();
    await expect(pane.locator("[data-ask-card]")).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

// The early form needs the block's readiness and its owner's closed state; whichever answers
// first, nothing of it draws until the other has.
// SLOW(>=2s): a decision seeded, its readiness and its issue's read let go in each order.
test("a decision's early form waits for its readiness and its issue's closed state, in either order", async ({
  browser,
}) => {
  const seeded = await seedDecision("order-order");
  const owner = `**/api/v1/issues/${seeded.issueKey}`;
  for (const [rowId, first] of [
    [seeded.row, READINESS],
    [seeded.row, owner],
  ] as const) {
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const releaseReadiness = await holdGets(page, READINESS);
      const releaseOwner = await holdGets(page, owner);
      await holdDocument(page, seeded.artifactId);
      await holdReadMarks(page);
      await page.goto("/");
      await selectInboxRow(page, rowId);
      const pane = inboxPane(page);
      const answered = page.waitForResponse(first);
      (first === READINESS ? releaseReadiness : releaseOwner)();
      await answered;
      await expect(earlyDecision(pane)).toHaveCount(0);
      await expect(pane.getByRole("radio")).toHaveCount(0);

      (first === READINESS ? releaseOwner : releaseReadiness)();
      const early = earlyDecision(pane);
      await expect(early).toContainText(DECISION_QUESTION);
      await expect(early.getByRole("radio", { exact: true, name: "Ledger first" })).toBeVisible();
    } finally {
      await alice.close();
    }
  }
});

/** Presses `j` or `k` until row `to` is selected, from row `from`, as the gate's keyboard
 *  sequence moves. */
async function keyTo(page: Page, from: string, to: string): Promise<void> {
  const order = await settledValue("the Inbox's rows in list order", () =>
    page
      .locator("[data-inbox-row]")
      .evaluateAll((nodes) =>
        nodes.map((node) => (node instanceof HTMLElement ? (node.dataset.inboxRow ?? "") : ""))
      )
  );
  const steps = order.indexOf(to) - order.indexOf(from);
  for (let step = 0; step < Math.abs(steps); step += 1) {
    await page.keyboard.press(steps > 0 ? "j" : "k");
  }
  await expect(page.locator(`[data-inbox-row="${to}"]`)).toHaveAttribute(
    "data-inbox-selected",
    "true"
  );
}

// SLOW(>=2s): two decisions of one section seeded, the far one opened, then both by keyboard.
test("a decision far below its section's heading has its card in the column on open, after placement, and when the keyboard comes back to it", async ({
  browser,
}) => {
  const seeded = await seedFarDecision();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const releaseDocument = await holdDocument(page, seeded.artifactId);
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.far);
    const pane = inboxPane(page);
    const early = earlyDecision(pane);
    await expect(early.getByRole("radio", { exact: true, name: "Ledger first" })).toBeVisible();
    await expect.poll(() => inColumn(early.locator("[data-ask-card]"))).toBe(true);

    releaseDocument();
    await expect(placedDecision(pane, "far-order", seeded.far)).toBeVisible();
    const farCard = pane.locator('[data-dispatch-ask-block="far-order"] [data-ask-card]');
    await expect.poll(() => inColumn(farCard)).toBe(true);
    await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);

    // Back and forth by keyboard the document stands built. The near decision, right under its
    // heading, is placed as the base places it, its card's top in the column; the far one is
    // brought into the column, as the base would leave it below.
    await keyTo(page, seeded.far, seeded.near);
    const nearCard = pane.locator('[data-dispatch-ask-block="near-order"] [data-ask-card]');
    await expect(nearCard).toBeVisible();
    await expect.poll(() => topInColumn(nearCard)).toBe(true);
    await keyTo(page, seeded.near, seeded.far);
    await expect(farCard).toBeVisible();
    await expect.poll(() => inColumn(farCard)).toBe(true);
  } finally {
    await alice.close();
  }
});

/** Where the elements `selector` names start in the open row's reading view, against the band
 *  over its column's top - the strip's foot on a phone, the column's own top where nothing lies
 *  over it - and the column's foot, and whether the strip has slid away. */
function belowTheStrip(page: Page, selector: string) {
  return readingView(page).evaluate((view, wanted) => {
    const scroller = view.querySelector('[data-testid="inbox-pane-scroller"]');
    const targets = [...view.querySelectorAll(wanted)];
    if (scroller === null || targets.length === 0) throw new Error(`${wanted} is not drawn`);
    const strip = view.querySelector("[data-inbox-reading-bar]");
    const column = scroller.getBoundingClientRect();
    return {
      band: strip === null ? column.top : strip.getBoundingClientRect().bottom,
      foot: column.bottom,
      stripHidden: strip?.hasAttribute("data-inbox-strip-hidden") === true,
      top: Math.min(...targets.map((target) => target.getBoundingClientRect().top)),
    };
  }, selector);
}

/** Slides the strip away with a scroll of the reader's and brings it back with another, and reads
 *  that the column stands where each scroll left it two frames after the strip moved: the band
 *  the column keeps clear for the strip comes and goes with it as scroll padding, which moves no
 *  scroll. */
async function expectStripMovesNoScroll(page: Page): Promise<void> {
  const scroller = paneScroller(page);
  const strip = readingView(page).locator("[data-inbox-reading-bar]");
  for (const [by, hidden] of [
    [200, true],
    [-100, false],
  ] as const) {
    const at = await scroller.evaluate((column, down) => {
      column.scrollBy(0, down);
      return column.scrollTop;
    }, by);
    if (hidden) await expect(strip).toHaveAttribute("data-inbox-strip-hidden", "");
    else await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
    await nextFrames(page);
    expect(
      await scroller.evaluate((column) => column.scrollTop),
      `the column as the strip ${hidden ? "went" : "came back"}`
    ).toBe(at);
  }
}

// Below 1280 px the row is read in place of the list. On a phone the strip lies over the column's
// top and stays in place through the placement's own scroll, and the column keeps its band clear:
// the comment's mark, which the placement brings to the column's visible top, and the far
// decision's question, whose card the placement brings up to the column's foot, stand at or below
// the strip's foot, never under it; at 1024 px nothing lies over the column. On a phone the strip
// then goes and comes back with the reader's scrolls, and its band with it, moving no scroll.
// SLOW(>=2s): a spec thread and two decisions seeded, each opened and left until the placement's
// own limit has passed.
test("below 1280 px the placed comment's mark and the placed decision's question stand under the strip's foot, with the strip in place @phone", async ({
  browser,
}) => {
  const thread = await seedSpecThread(["One hour, then it gives up."]);
  const markId = thread.root.anchor?.mark_id;
  if (markId === undefined || markId === null) throw new Error("the root comment has no mark");
  const decisions = await seedFarDecision();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    if (!isPhone(page)) await page.setViewportSize({ height: 768, width: 1024 });
    await holdReadMarks(page);
    const pane = inboxPane(page);
    for (const [row, placed, target] of [
      [
        replyRowId(thread.root.id),
        placedThread(pane, thread.blockId, thread.root.id),
        `[data-id="${markId}"]`,
      ],
      [
        decisions.far,
        placedDecision(pane, "far-order", decisions.far),
        '[data-dispatch-ask-block="far-order"] [data-proof-block-content]',
      ],
    ] as const) {
      await page.goto("/");
      await selectInboxRow(page, row);
      await expect(placed).toBeVisible();
      await waitOutPlacement(page);
      const place = await belowTheStrip(page, target);
      expect(place.stripHidden, `the strip over ${target}`).toBe(false);
      expect(place.top, `${target} against the strip's foot`).toBeGreaterThanOrEqual(
        place.band - 1
      );
      expect(place.top, `${target} against the column's foot`).toBeLessThan(place.foot);
      if (isPhone(page) && target === `[data-id="${markId}"]`) await expectStripMovesNoScroll(page);
    }
  } finally {
    await alice.close();
  }
});

/** Answers the readiness read with the error a projection of the block gives, as the text read
 *  answers a tree outside the page's schema: the column has no early form to draw from. */
async function failReadiness(page: Page): Promise<void> {
  await page.route(READINESS, (route) =>
    route.fulfill({
      json: { code: "DOC_SCHEMA", error: "The document is outside this page's schema." },
      status: 409,
    })
  );
}

// A failed readiness read ends the early form: the column takes the base's path, its skeleton
// and then the document, whose block draws its own card.
// SLOW(>=2s): a decision seeded, opened from each of its rows with its readiness read refused.
test("a decision whose readiness read fails draws no early form and opens as the base opens it", async ({
  browser,
}) => {
  for (const answered of [false, true]) {
    const seeded = await seedDecision(answered ? "failed-reply" : "failed-order", answered);
    const rowId = seeded.row;
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const sawEarly = await watchEarlyDecision(page);
      await failReadiness(page);
      const releaseDocument = await holdDocument(page, seeded.artifactId);
      await holdReadMarks(page);
      const readinessAnswered = page.waitForResponse(READINESS);
      await page.goto("/");
      await selectInboxRow(page, rowId);
      const pane = inboxPane(page);
      await readinessAnswered;
      await expect(pane.getByRole("status", { name: /^Opening / })).toBeVisible();
      await expect(pane.getByRole("radio")).toHaveCount(0);

      releaseDocument();
      const card = pane.locator(
        `[data-dispatch-ask-block="${seeded.blockId}"] :is([data-ask-card], [data-ask-record])`
      );
      await expect(
        answered
          ? card.getByRole("button", { name: "Change answer" })
          : card.getByRole("radio", { exact: true, name: "Ledger first" })
      ).toBeVisible();
      await expect(pane.locator("[data-inbox-decision-footer]")).toHaveCount(0);
      expect(await sawEarly()).toBe(false);
    } finally {
      await alice.close();
    }
  }
});

/** The controls the decision block `blockId` offers once placed, by role and name, read from the
 *  page's accessibility tree with what the reader typed left out. */
async function placedControls(
  browser: Browser,
  rowId: string,
  blockId: string,
  readiness: "served" | "failed"
): Promise<string[]> {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    if (readiness === "failed") await failReadiness(page);
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, rowId);
    const block = inboxPane(page).locator(`[data-dispatch-ask-block="${blockId}"]`);
    await expect(block).toBeVisible();
    await expect(inboxPane(page).locator("[data-inbox-pane-early]")).toHaveCount(0);
    const controls = await settledValue(`the controls of placed decision ${blockId}`, async () =>
      (await block.ariaSnapshot())
        .split("\n")
        .map((line) => line.trim())
        .filter((line) => /^- (button|checkbox|radio|textbox|combobox)\b/.test(line))
        .map((line) => line.replace(/:.*$/, ""))
    );
    return controls;
  } finally {
    await alice.close();
  }
}

// The early form's footer is the one the placed block keeps, so once placed the block offers
// what the base's own card offers it: the same controls for an open decision and for one whose
// issue is closed, where nothing can be answered.
// SLOW(>=2s): a decision seeded and placed four times, by its early footer and by the base's card,
// before and after its issue is closed.
test("a decision placed through its early form offers the controls the base's placed card offers, open and closed", async ({
  browser,
}) => {
  const open = await seedDecision("parity-order");
  const opened = await placedControls(browser, open.row, open.blockId, "served");
  expect(opened).toContainEqual('- radio "Ledger first"');
  expect(opened).toEqual(await placedControls(browser, open.row, open.blockId, "failed"));

  const answered = await seedDecision("parity-reply", true);
  const reply = await placedControls(browser, answered.row, answered.blockId, "served");
  expect(reply).toContainEqual('- button "Change answer"');
  expect(reply).toEqual(await placedControls(browser, answered.row, answered.blockId, "failed"));

  await patchIssue(answered.issueKey, { status: "done" });
  const closed = await placedControls(browser, answered.row, answered.blockId, "served");
  expect(closed.filter((line) => line.startsWith("- radio"))).toEqual([]);
  expect(closed).toEqual(await placedControls(browser, answered.row, answered.blockId, "failed"));
});

interface DecisionFixture {
  artifactId: string;
  askId: string;
  blockId: string;
  issueKey: string;
  row: string;
}

async function openEarlyDecision(page: Page, seeded: DecisionFixture) {
  const release = await holdDocument(page, seeded.artifactId);
  await holdReadMarks(page);
  await page.goto("/");
  await selectInboxRow(page, seeded.row);
  const pane = inboxPane(page);
  const early = earlyDecision(pane);
  await expect(early).toContainText(DECISION_QUESTION);
  await expect(pane.locator("[data-inbox-placed]")).toHaveCount(0);
  return { early, pane, release };
}

async function decisionCensus(page: Page, scope: Locator) {
  const controls = await settledValue("the decision's controls", async () =>
    (await scope.ariaSnapshot())
      .split("\n")
      .map((line) => line.trim())
      .filter((line) => /^- (button|checkbox|radio|textbox|combobox)\b/.test(line))
      .map((line) => line.replace(/:.*$/, ""))
      .sort()
  );
  const hasMenu = await settledValue("the decision's menu availability", () =>
    scope.locator("[data-ask-menu-button]").count()
  );
  let menu: { id: string | null; refused: string | null }[] = [];
  if (hasMenu !== 0) {
    await scope.locator("[data-ask-menu-button]").click();
    await expect(page.locator("[data-ask-menu]")).toBeVisible();
    menu = await page.locator("[data-ask-menu-item]").evaluateAll((items) =>
      items.map((item) => ({
        id: item.getAttribute("data-ask-menu-item"),
        refused: item.getAttribute("aria-disabled"),
      }))
    );
    await page.keyboard.press("Escape");
  }
  return { controls, menu };
}

async function readOnlyDecision(page: Page) {
  await page.addInitScript(() => {
    const Native = window.WebSocket;
    window.WebSocket = class extends Native {
      constructor(url: string | URL, protocols?: string | string[]) {
        const raised = new URL(String(url), window.location.href);
        if (raised.pathname.startsWith("/ws/doc/")) {
          raised.searchParams.set(
            "schema_creatable",
            String(Number(raised.searchParams.get("schema_version")) + 1)
          );
        }
        super(raised.toString(), protocols);
      }
    };
  });
  await page.route(READINESS, async (route) => {
    const url = new URL(route.request().url());
    url.searchParams.set(
      "schema_creatable",
      String(Number(url.searchParams.get("schema_version")) + 1)
    );
    const response = await route.fetch({ url: url.toString() });
    expect((await response.json()).admission.state).toBe("read_only");
    await route.fulfill({ response });
  });
}

for (const state of ["open", "answered", "closed", "schema-read-only"] as const) {
  // SLOW(>=2s): the base card's completed path and the held early form read the same stored decision.
  test(`early actions: ${state} availability matches the base placed card before presentation is released`, async ({
    browser,
  }, info) => {
    const seeded = await seedDecision(`census-${state}`, state !== "open");
    if (state === "closed") await patchIssue(seeded.issueKey, { status: "done" });
    const baseReader = await asUser(browser, "alice");
    const earlyReader = await asUser(browser, "alice");
    try {
      const basePage = await baseReader.newPage();
      if (state === "schema-read-only") await readOnlyDecision(basePage);
      await failReadiness(basePage);
      await holdReadMarks(basePage);
      await basePage.goto("/");
      await selectInboxRow(basePage, seeded.row);
      const baseBlock = inboxPane(basePage).locator(
        `[data-dispatch-ask-block="${seeded.blockId}"]`
      );
      await expect(baseBlock).toContainText(DECISION_QUESTION);
      await expect(inboxPane(basePage).locator("[data-inbox-pane-early]")).toHaveCount(0);
      const base = await decisionCensus(basePage, baseBlock);
      const page = await earlyReader.newPage();
      const copied = await recordClipboard(page);
      if (state === "schema-read-only") await readOnlyDecision(page);
      const { early, pane, release } = await openEarlyDecision(page, seeded);
      const actual = await decisionCensus(page, early);
      expect(actual).toEqual(base);
      if (state === "open") {
        expect(actual.menu.map((item) => item.id)).toEqual([
          "rewrite",
          "hand-on",
          "decline",
          "define",
        ]);
        expect(actual.menu.at(-1)?.refused).toBe("true");
      } else if (state === "answered") {
        expect(actual.controls).toContain('- button "Change answer"');
        expect(actual.controls).toContain('- button "Write a reply"');
      } else {
        expect(actual.menu).toEqual([]);
        await expect(early.getByRole("textbox")).toHaveCount(0);
        await expect(
          early.getByRole("button", { name: /Change answer|Write a reply/ })
        ).toHaveCount(0);
        const reference = `dispatch://${seeded.issueKey}/ask/${seeded.askId}`;
        await early
          .getByRole("button", { name: `Copy reference ${reference}`, exact: true })
          .click();
        await expect.poll(copied).toEqual([reference]);
      }
      release();
      await expect(placedDecision(pane, seeded.blockId, seeded.askId)).toBeVisible();
      await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
      expect(
        await decisionCensus(page, pane.locator(`[data-dispatch-ask-block="${seeded.blockId}"]`))
      ).toEqual(base);
      await placementEvidence(info, `early-${state}-census`, {
        actual,
        base,
        copied: await copied(),
      });
    } finally {
      await baseReader.close();
      await earlyReader.close();
    }
  });
}

// SLOW(>=2s): an early answer commits while actual document bytes holding the open state remain undelivered.
test("precomputed placement: a successful early answer keeps its row advance and its new state", async ({
  browser,
}, info) => {
  const seeded = await seedDecision("computed-answer");
  const next = await createAsk(seeded.issueKey, { question: "Which service moves next?" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const document = await holdComputedGets(page, `**/api/v1/artifacts/${seeded.artifactId}`);
    const text = await holdComputedGets(page, `**/api/v1/artifacts/${seeded.artifactId}/text*`);
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    const pane = inboxPane(page);
    const early = earlyDecision(pane);
    await expect(early).toContainText(DECISION_QUESTION);
    const oldDocument = await computedSnapshot(document);
    const oldText = await computedSnapshot(text);
    const oldTextData: ArtifactText = JSON.parse(oldText.body.toString());
    const oldAsks = oldTextData.asks ?? [];
    expect(oldAsks.find((ask) => ask.block_id === seeded.blockId)).toMatchObject({
      state: "open",
    });
    await early.getByRole("radio", { name: "Mirrors first", exact: true }).click();
    await early.locator("[data-ask-answer]").fill("The mirrors go before the ledger.");
    await early.getByRole("button", { name: "Answer", exact: true }).click();
    await page.mouse.move(0, 0);
    await expect(page.locator(`[data-inbox-row="${next.id}"]`)).toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
    const stored = (await getAsk(seeded.askId)).ask;
    expect(stored).toMatchObject({
      answer: { selected: ["Mirrors first"], text: "The mirrors go before the ledger." },
      state: "answered",
    });
    expect(oldDocument.delivered).toBe(false);
    expect(oldText.delivered).toBe(false);
    document.release();
    text.release();
    await expect.poll(() => oldDocument.delivered && oldText.delivered).toBe(true);
    await expect(page.locator(`[data-inbox-row="${next.id}"]`)).toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
    await expect(pane).toContainText("Which service moves next?");
    await createComment(
      seeded.issueKey,
      { ask_id: seeded.askId, body: "Now that it is answered, keep discussing the order." },
      asSession()
    );
    await selectInboxRow(page, replyRowId(seeded.askId));
    const placed = placedDecision(pane, seeded.blockId, seeded.askId);
    await expect(placed).toContainText("The mirrors go before the ledger.");
    await expect(placed.getByRole("button", { name: "Change answer" })).toBeVisible();
    await placementEvidence(info, "precomputed-answer", {
      document: responseEvidence(oldDocument),
      olderAsk: oldAsks.find((ask) => ask.block_id === seeded.blockId),
      selectedAfterDelivery: next.id,
      stored,
      text: responseEvidence(oldText),
    });
  } finally {
    await alice.close();
  }
});

for (const destination of ["same-document", "different-document"] as const) {
  // SLOW(>=2s): a recorded answer is changed in the early form, then older presentation bytes arrive.
  test(`early actions: Change answer saves and Cancel restores before older placement arrives (${destination})`, async ({
    browser,
  }, info) => {
    const seeded = await seedDecision("change-early", true);
    const next =
      destination === "same-document"
        ? await createComment(seeded.issueKey, {
            anchor: { artifact: "spec", quote: "The ledger and the mirrors move in turn." },
            body: "Which correction comes next?",
          })
        : await createAsk(seeded.issueKey, { question: "Which correction comes next?" });
    const nextRow = destination === "same-document" ? replyRowId(next.id) : next.id;
    if (destination === "same-document") {
      await createComment(
        seeded.issueKey,
        { body: "The mirrored reading needs another check.", reply_to: next.id },
        asSession()
      );
    }
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const rooms = watchRooms(page);
      const document = await holdComputedGets(page, `**/api/v1/artifacts/${seeded.artifactId}`);
      const text = await holdComputedGets(
        page,
        `**/api/v1/artifacts/${seeded.artifactId}/text*`,
        true,
        true
      );
      await holdReadMarks(page);
      await page.goto("/");
      await selectInboxRow(page, seeded.row);
      const pane = inboxPane(page);
      const early = earlyDecision(pane);
      const oldDocument = await computedSnapshot(document);
      document.release();
      const oldText = await computedSnapshot(text, 1);
      expect(text.snapshots[0].delivered).toBe(true);
      await expect(early.getByRole("button", { name: "Change answer", exact: true })).toBeVisible();
      await expect(pane.locator("[data-inbox-placed]")).toHaveCount(0);
      const oldTextData: ArtifactText = JSON.parse(oldText.body.toString());
      const olderAsk = oldTextData.asks?.find((ask) => ask.block_id === seeded.blockId);
      expect(olderAsk).toMatchObject({ selected: ["Ledger first"], state: "answered" });
      await early.getByRole("button", { name: "Change answer" }).click();
      await early.getByRole("radio", { name: "Mirrors first", exact: true }).click();
      await early.locator("[data-ask-answer]").fill("An abandoned correction.");
      await early.getByRole("button", { name: "Cancel", exact: true }).click();
      expect((await getAsk(seeded.askId)).ask.answer?.selected).toEqual(["Ledger first"]);
      await early.getByRole("button", { name: "Change answer" }).click();
      await early.getByRole("radio", { name: "Mirrors first", exact: true }).click();
      await early.locator("[data-ask-answer]").fill("A correction saved before placement.");
      const saved = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname === `/api/v1/asks/${seeded.askId}/answer`
      );
      await early.getByRole("button", { name: "Save answer", exact: true }).click();
      expect((await saved).ok()).toBe(true);
      await page.mouse.move(0, 0);
      await expect(page.locator(`[data-inbox-row="${nextRow}"]`)).toHaveAttribute(
        "data-inbox-selected",
        "true"
      );
      const stored = (await getAsk(seeded.askId)).ask;
      expect(stored.answer).toMatchObject({
        selected: ["Mirrors first"],
        text: "A correction saved before placement.",
      });
      expect(oldDocument.delivered).toBe(true);
      expect(oldText.delivered).toBe(false);
      await createComment(
        seeded.issueKey,
        { ask_id: seeded.askId, body: "Discuss the corrected order before its document arrives." },
        asSession()
      );
      await selectInboxRow(page, seeded.row);
      await expect(early.getByRole("button", { name: "Change answer", exact: true })).toBeVisible();
      await expect(early.locator("[data-ask-record]")).toContainText(
        "A correction saved before placement."
      );
      await early.getByRole("button", { name: "Write a reply", exact: true }).click();
      const draft = "A reply kept through older and fresher placement reads.";
      await early.getByRole("textbox", { name: "Reply", exact: true }).fill(draft);
      await early.getByRole("textbox", { name: "Reply", exact: true }).evaluate((field) => {
        if (!(field instanceof HTMLTextAreaElement))
          throw new Error("the reply box is no textarea");
        field.setSelectionRange(3, 9, "backward");
      });
      expect(oldText.delivered).toBe(false);
      expect(text.snapshots.filter((snapshot) => snapshot.delivered)).toHaveLength(1);
      if (destination === "same-document") expect(text.snapshots).toHaveLength(2);
      text.release();
      if (destination === "different-document") {
        const remountText = await computedSnapshot(text, 2);
        const remountData: ArtifactText = JSON.parse(remountText.body.toString());
        expect(remountData.asks?.find((ask) => ask.block_id === seeded.blockId)).toMatchObject({
          answer: "A correction saved before placement.",
          selected: ["Mirrors first"],
        });
        text.releaseRefreshes();
      }
      const placed = placedDecision(pane, seeded.blockId, seeded.askId);
      await expect(placed).toContainText("A correction saved before placement.");
      expect(oldText.delivered).toBe(true);
      if (destination === "same-document") {
        expect(text.snapshots.filter((snapshot) => snapshot.delivered)).toHaveLength(2);
      } else {
        expect(
          text.snapshots.filter((snapshot) => snapshot.delivered).length
        ).toBeGreaterThanOrEqual(3);
      }
      await expect(placed.getByRole("button", { name: "Change answer" })).toBeVisible();
      await expect(page.locator(`[data-inbox-row="${seeded.row}"]`)).toHaveAttribute(
        "data-inbox-selected",
        "true"
      );
      const reply = placed.getByRole("textbox", { name: "Reply", exact: true });
      await expect(reply).toHaveValue(draft);
      expect(await caretOf(reply)).toEqual({ caret: [3, 9, "backward"], focused: true });
      expect(rooms()).toEqual([seeded.artifactId]);
      const placementReadsBeforeRefresh = text.snapshots.map((snapshot, response) => ({
        ...responseEvidence(snapshot),
        computedBeforeAnswer: response < 2,
        response,
      }));
      text.releaseRefreshes();
      await expect.poll(() => text.snapshots.every((snapshot) => snapshot.delivered)).toBe(true);
      await expect(placed.locator("[data-ask-record]")).toContainText(
        "A correction saved before placement."
      );
      await expect(reply).toHaveValue(draft);
      expect(await caretOf(reply)).toEqual({ caret: [3, 9, "backward"], focused: true });
      await expect(page.locator(`[data-inbox-row="${seeded.row}"]`)).toHaveAttribute(
        "data-inbox-selected",
        "true"
      );
      await placementEvidence(info, "early-change-answer", {
        advancedTo: nextRow,
        destination,
        placementAdmissionResponse: destination === "same-document" ? 1 : 2,
        draft,
        placementTextReads: text.snapshots.length,
        placementReadsBeforeRefresh,
        document: responseEvidence(oldDocument),
        olderAsk,
        stored,
        text: responseEvidence(oldText),
      });
    } finally {
      await alice.close();
    }
  });
}

async function storedAskReply(seeded: DecisionFixture, body: string) {
  const read = await getAsk(seeded.askId);
  const reply = read.replies?.find((reply) => reply.body === body);
  expect(reply, "the early send is stored under this decision").toBeDefined();
  expect(reply).toMatchObject({
    artifact_id: null,
    ask_id: seeded.askId,
    issue_key: seeded.issueKey,
    reply_to: null,
  });
  expect(reply?.deliveries ?? []).toEqual([]);
  return reply;
}

for (const send of ["primary", "menu"] as const) {
  // SLOW(>=2s): a question back commits through the real comment writer while presentation stays held.
  test(`early actions: Ask back through its ${send} stores the decision target and survives placement`, async ({
    browser,
  }, info) => {
    const seeded = await seedDecision(`ask-back-${send}`);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const { early, pane, release } = await openEarlyDecision(page, seeded);
      const box = early.locator("[data-ask-answer]");
      await early.locator("[data-ask-card]").focus();
      await page.keyboard.press("b");
      await expect(early.getByText("Write something first.")).toBeVisible();
      expect((await getAsk(seeded.askId)).replies ?? []).toHaveLength(0);
      const body = `Which mirror do you mean, through the ${send}?`;
      await box.fill(body);
      if (send === "menu") {
        await early.getByRole("radio", { name: "Ledger first", exact: true }).click();
        await pressMenuItem(early, "ask-back");
      } else {
        await early.getByRole("button", { name: "Ask back", exact: true }).click();
      }
      await expect(box).toHaveValue("");
      await expect(early).toContainText(body);
      const stored = await storedAskReply(seeded, body);
      expect((await getAsk(seeded.askId)).ask.state).toBe("open");
      await expect(pane.locator("[data-inbox-placed]")).toHaveCount(0);
      release();
      const placed = placedDecision(pane, seeded.blockId, seeded.askId);
      await expect(placed).toContainText(body);
      await expect(placed.locator("[data-ask-answer]")).toHaveValue("");
      await placementEvidence(info, `early-ask-back-${send}`, { stored });
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): the early settled thread sends a reply and retains a second draft and its open fold through placement.
test("early actions: settled-thread replies and header copies retain their targets through placement", async ({
  browser,
}, info) => {
  const seeded = await seedDecision("settled-early", true);
  for (const index of [1, 2, 3, 4]) {
    await createComment(
      seeded.issueKey,
      { ask_id: seeded.askId, body: `An earlier settled reply ${index}.` },
      asSession()
    );
  }
  const before = await getAsk(seeded.askId);
  const newest = before.replies?.at(-1);
  if (newest === undefined) throw new Error("the settled thread has no seeded reply");
  await markThreadRead(seeded.askId, newest.created_at);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const copied = await recordClipboard(page);
    const { early, pane, release } = await openEarlyDecision(page, seeded);
    await early.getByRole("button", { name: "Show 3 earlier replies" }).click();
    await expect(early.locator("[data-reply]")).toHaveCount(5);
    await early.getByRole("button", { name: "Write a reply", exact: true }).click();
    const box = early.getByRole("textbox", { name: "Reply", exact: true });
    const body = "An actual settled reply before presentation.";
    await box.fill(body);
    await early.getByRole("button", { name: "Reply", exact: true }).click();
    await expect(box).toHaveValue("");
    await expect(early).toContainText(body);
    const stored = await storedAskReply(seeded, body);
    const reference = `dispatch://${seeded.issueKey}/ask/${seeded.askId}`;
    await early.getByRole("button", { name: `Copy reference ${reference}`, exact: true }).click();
    const replyReference = `dispatch://${seeded.issueKey}/comment/${stored?.id}`;
    await early
      .getByRole("button", { name: `Copy reference ${replyReference}`, exact: true })
      .click();
    await expect.poll(copied).toEqual([reference, replyReference]);
    await box.fill("A second settled draft.");
    await box.evaluate((field) => {
      if (!(field instanceof HTMLTextAreaElement)) throw new Error("the reply box is no textarea");
      field.setSelectionRange(2, 7, "backward");
    });
    await expect(pane.locator("[data-inbox-placed]")).toHaveCount(0);
    release();
    const placed = placedDecision(pane, seeded.blockId, seeded.askId);
    await expect(placed).toContainText(body);
    await expect(placed.locator("[data-reply]")).toHaveCount(6);
    const placedBox = placed.getByRole("textbox", { name: "Reply", exact: true });
    await expect(placedBox).toHaveValue("A second settled draft.");
    expect(await caretOf(placedBox)).toEqual({ caret: [2, 7, "backward"], focused: true });
    await placementEvidence(info, "early-settled-reply", { copied: await copied(), stored });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Define and Rewrite call the real server/model boundary before the document is released.
test("early actions: Define and Rewrite execute while presentation is held and keep their results", async ({
  browser,
}, info) => {
  const seeded = await seedDecision("word-actions");
  const rewritten = "Do the ledger or the mirrors move before the other service?";
  await setModelRules([
    defineRule("Ledger first", "Move the ledger before the mirrors.", []),
    rewriteRule(await keptRewrite(seeded.askId, () => rewritten)),
  ]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const copied = await recordClipboard(page);
    const { early, pane, release } = await openEarlyDecision(page, seeded);
    const reference = `dispatch://${seeded.issueKey}/ask/${seeded.askId}`;
    await early.getByRole("button", { name: `Copy reference ${reference}`, exact: true }).click();
    await expect.poll(copied).toEqual([reference]);
    await selectWords(early.locator("fieldset").first(), "Ledger first");
    const defined = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === "/api/v1/definitions"
    );
    await pressMenuItem(early, "define");
    const definitionResponse = await defined;
    expect(definitionResponse.ok()).toBe(true);
    expect(definitionResponse.request().postDataJSON()).toEqual({
      ask_id: seeded.askId,
      words: ["Ledger first"],
    });
    await expect(page.locator("[data-define-popover]")).toContainText(
      "Move the ledger before the mirrors."
    );
    const definitions = await listMyDefinitions();
    expect(definitions.items).toHaveLength(1);
    await page.keyboard.press("Escape");
    await pressMenuItem(early, "rewrite");
    await expect(badgeOf(early)).toHaveText("Rewritten", { timeout: 20_000 });
    await expect
      .poll(async () => (await getArtifactText(seeded.artifactId)).markdown)
      .toContain(rewritten);
    await badgeOf(early).click();
    await expect(badgeOf(early)).toHaveText("Original");
    await expect(early.locator("[data-ask-card] [data-ask-question]")).toContainText(
      DECISION_QUESTION
    );
    await badgeOf(early).click();
    await expect(badgeOf(early)).toHaveText("Rewritten");
    const stored = (await getAsk(seeded.askId)).ask;
    expect(stored.state).toBe("open");
    expect(stored.rewrite).toMatchObject({ state: "rewritten" });
    await expect(pane.locator("[data-inbox-placed]")).toHaveCount(0);
    release();
    const placed = placedDecision(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    await expect(pane.locator(`[data-dispatch-ask-block="${seeded.blockId}"]`)).toContainText(
      rewritten
    );
    await expect(badgeOf(placed)).toHaveText("Rewritten");
    await placementEvidence(info, "early-word-actions", { definitions, stored });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): header recipient removals write the actual follower/subscriber targets before placement.
test("early actions: the asker header copies its handles and removes only the chosen recipients", async ({
  browser,
}, info) => {
  const seeded = await seedDecision("header-early", false, true);
  await createComment(
    seeded.issueKey,
    { ask_id: seeded.askId, body: "The reviewer follows this ordinary decision." },
    asSession(OTHER_SESSION)
  );
  const watcher = "placement-watcher";
  await setLiveSessions([
    THREAD_SESSION,
    OTHER_SESSION,
    { session_id: watcher, title: "Placement watcher" },
  ]);
  await setInterests([
    { session_id: watcher, topics: [`notifications.dispatch.issue.${seeded.issueKey}.>`] },
  ]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const copied = await recordClipboard(page);
    const { early, pane, release } = await openEarlyDecision(page, seeded);
    await early.locator('[data-control="panel-trigger"]').click();
    const header = page.getByRole("dialog").filter({
      has: page.getByRole("button", { name: `Copy session ID ${THREAD_SESSION.session_id}` }),
    });
    for (const name of [
      `Copy session ID ${THREAD_SESSION.session_id}`,
      "Copy session title Placement planner",
      "Copy tmux target placement:1.2",
    ]) {
      await header.getByRole("button", { name, exact: true }).click();
    }
    await expect
      .poll(copied)
      .toEqual([THREAD_SESSION.session_id, "Placement planner", "placement:1.2"]);
    const recipients = header.getByRole("region", { name: "Recipients", exact: true });
    await expect(recipients).toContainText("Reaches 3");
    await recipients
      .getByRole("list", { name: "Followers", exact: true })
      .getByRole("listitem")
      .filter({ has: page.locator(`[title="${OTHER_SESSION.session_id}"]`) })
      .getByRole("button", { name: "Unfollow", exact: true })
      .click();
    await page
      .getByRole("dialog", { name: "Unfollow", exact: true })
      .getByRole("button", { name: "Confirm", exact: true })
      .click();
    await expect
      .poll(async () =>
        ((await listAskFollowers(seeded.askId)).followers ?? []).map((row) => row.session_id)
      )
      .toEqual([THREAD_SESSION.session_id]);
    await recipients
      .getByRole("list", { name: "Via issue subscription", exact: true })
      .getByRole("button", { name: "Unsubscribe", exact: true })
      .click();
    await page
      .getByRole("dialog", { name: "Unsubscribe", exact: true })
      .getByRole("button", { name: "Confirm", exact: true })
      .click();
    await expect(recipients).toContainText("Reaches 1");
    const subscribers = await page.request.get(`/api/v1/issues/${seeded.issueKey}/subscribers`);
    expect(subscribers.ok()).toBe(true);
    expect(await subscribers.json()).toEqual([]);
    await expect(pane.locator("[data-inbox-placed]")).toHaveCount(0);
    await early.locator('[data-control="panel-trigger"]').click();
    await expect(header).toHaveCount(0);
    release();
    const placed = placedDecision(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    await placed.locator('[data-control="panel-trigger"]').click();
    await expect(page.getByRole("region", { name: "Recipients", exact: true })).toContainText(
      "Reaches 1"
    );
    await placementEvidence(info, "early-header-actions", {
      copied: await copied(),
      followers: (await listAskFollowers(seeded.askId)).followers,
      subscribers: await subscribers.json(),
    });
  } finally {
    await alice.close();
  }
});

for (const action of ["decline", "hand-on"] as const) {
  // SLOW(>=2s): a terminal early action writes the real decision and legitimately advances the selected row.
  test(`early actions: ${action} commits its outcome before presentation is released`, async ({
    browser,
  }, info) => {
    const seeded = await seedDecision(`terminal-${action}`);
    const next = await createAsk(seeded.issueKey, { question: "Which action comes next?" });
    const bob = await asUser(browser, "bob");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const { early, pane, release } = await openEarlyDecision(page, seeded);
      await pressMenuItem(early, action);
      if (action === "decline") {
        const dialog = page.getByRole("dialog", { name: "Decline to answer", exact: true });
        await dialog.getByRole("textbox").fill("Proceed without my answer.");
        await dialog.getByRole("button", { name: "Decline to answer", exact: true }).click();
      } else {
        await page
          .getByRole("dialog", { name: "Hand this question to", exact: true })
          .locator('[data-ask-hand-on-person="bob"]')
          .click();
      }
      await page.mouse.move(0, 0);
      await expect(page.locator(`[data-inbox-row="${next.id}"]`)).toHaveAttribute(
        "data-inbox-selected",
        "true"
      );
      const stored = (await getAsk(seeded.askId)).ask;
      if (action === "decline") {
        expect(stored).toMatchObject({
          resolution: {
            actor: { id: "alice", kind: "user" },
            kind: "declined",
            reason: "Proceed without my answer.",
          },
          state: "resolved",
        });
      } else {
        expect(stored).toMatchObject({
          asked_of: "bob",
          asked_of_by: "alice",
          state: "open",
          waiting_on_person: "bob",
        });
        expect((await getInbox({ login: "bob" })).map((ask) => ask.id)).toContain(seeded.askId);
      }
      release();
      await expect(pane).toContainText("Which action comes next?");
      await expect(page.locator(`[data-inbox-row="${next.id}"]`)).toHaveAttribute(
        "data-inbox-selected",
        "true"
      );
      expect((await getAsk(seeded.askId)).ask).toEqual(stored);
      if (action === "hand-on") {
        const receivingPage = await bob.newPage();
        await holdReadMarks(receivingPage);
        await receivingPage.goto("/");
        await selectInboxRow(receivingPage, seeded.askId);
        const received = placedDecision(inboxPane(receivingPage), seeded.blockId, seeded.askId);
        await expect(received.locator("[data-ask-handed-on]")).toContainText("handed on by alice");
        await expect(
          received.getByRole("radio", { name: "Ledger first", exact: true })
        ).toBeEnabled();
      }
      await placementEvidence(info, `early-${action}`, { selected: next.id, stored });
    } finally {
      await bob.close();
      await alice.close();
    }
  });
}

/** A pre-mortem whose retained questions hold decision block `blockId`, the shape the
 *  conversion that retires a document reads. */
function retiredContent(blockId: string, far = false): string {
  return [
    "# Retained questions",
    "",
    "## Verdict",
    "",
    "Retained questions must open without a live document room.",
    "",
    "## Risk 0, a question left waiting on a refused room",
    "",
    "- **Early warning:** the selected question never completes.",
    "- **Prevention:** resolve the question from authoritative document facts.",
    "",
    "## What a world-class implementation looks like",
    "",
    "The current question and its eligible actions remain available.",
    "",
    "## The smallest first slice that proves the model",
    "",
    "Open the question after the server retires its document.",
    "",
    "## Questions retained after retirement",
    "",
    ...(far
      ? Array.from({ length: 30 }, (_, index) => [
          `Retained note ${index + 1}: the ledger and the mirrors each keep their own reading.`,
          "",
        ]).flat()
      : []),
    ...decisionLines(blockId, DECISION_QUESTION),
  ].join("\n");
}

/** An issue's document holding decision block `blockId`, retired by its pre-mortem conversion
 *  from alice's `page`, the one route that retires a document. An `answered` decision leaves
 *  her questions and is a Reply row, as `seedDecision`'s is. */
async function seedRetiredDecision(page: Page, blockId: string, answered = false, far = false) {
  const project = answered ? "RETREPLY" : "RETIRED";
  await createProject({ key: project, name: "Retired decisions" });
  const issue = await createIssue({ project, title: "Retained questions" });
  const created = await createIssueArtifact(issue.key, {
    content: retiredContent(blockId, far),
    name: "retained-questions.md",
  });
  const { artifactId, askId } = await indexedDecision(blockId);
  if (answered) {
    await answerAsk(askId, { expected_edited_at: null, selected: ["Ledger first"] });
    await createComment(issue.key, { ask_id: askId, body: "Ledger first, I think." }, asSession());
  }
  await page.goto("/");
  const path = `/api/v1/issues/${issue.key}/artifacts/${created.artifact.slug}/premortem-convert`;
  const converted = await page.evaluate(async (route) => {
    const response = await fetch(route, {
      body: JSON.stringify({
        prevented_by: [{ checks: [], reason: "The row opens the retained question.", risk: 0 }],
      }),
      headers: { "Content-Type": "application/json" },
      method: "POST",
    });
    return { body: await response.text(), status: response.status };
  }, path);
  expect(
    converted.status,
    `SETUP: the conversion retires the document, answered ${converted.body}`
  ).toBeLessThan(300);
  return {
    artifactId,
    askId,
    blockId,
    issueKey: issue.key,
    row: answered ? replyRowId(askId) : askId,
  };
}

/** The retired document's current text, drawn with no room, around the selected decision. */
function retiredContext(pane: Locator, blockId: string, askId: string): Locator {
  return pane.locator(
    `[data-inbox-retired-context] [data-block-id="${blockId}"] [data-inbox-placed="${askId}"]`
  );
}

// SLOW(>=2s): a decision seeded and its document retired, then opened with its text held.
test("a decision in a retired document completes with its notice, question and actions and no room, then is placed in its current text keeping its draft", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "retired-order");
    const rooms = watchRooms(page);
    const releaseText = await holdGets(page, `**/api/v1/artifacts/${seeded.artifactId}/text*`);
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    const pane = inboxPane(page);
    const early = earlyDecision(pane);
    await expect(early).toContainText("This document is retired.");
    await expect(early).toContainText(DECISION_QUESTION);
    await early.getByRole("radio", { exact: true, name: "Ledger first" }).click();
    await early.getByRole("button", { name: "More actions" }).click();
    const menu = page.getByRole("menu", { name: "More actions" });
    await expect(menu.getByRole("menuitem", { name: /Decline to answer/ })).toBeVisible();
    await expect(menu.getByRole("menuitem", { name: /Rewrite/ })).toHaveCount(0);
    await page.keyboard.press("Escape");
    const box = early.locator("[data-ask-answer]");
    await box.fill("Ledger first, the mirrors after.");

    releaseText();
    const placed = retiredContext(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    await expect(placed.locator("[data-ask-answer]")).toHaveValue(
      "Ledger first, the mirrors after."
    );
    await expect(placed.getByRole("radio", { exact: true, name: "Ledger first" })).toBeChecked();
    await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
    await expect(pane).toContainText("This document is retired.");
    await expect(pane.locator(".ProseMirror")).toHaveCount(0);
    expect(rooms()).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an answered decision seeded, its document retired and its issue closed.
test("a decision in a retired document of a closed issue draws its record with nothing to answer", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "closed-order", true);
    await patchIssue(seeded.issueKey, { status: "done" });
    const rooms = watchRooms(page);
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    const pane = inboxPane(page);
    const placed = retiredContext(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    await expect(pane).toContainText("This document is retired.");
    await expect(pane).toContainText(DECISION_QUESTION);
    await expect(placed.getByRole("radio")).toHaveCount(0);
    await expect(placed.locator("[data-ask-answer]")).toHaveCount(0);
    expect(rooms()).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision seeded and its document retired, then its current text refused.
test("a retired document whose current text cannot be read says so and keeps the completed question", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "unread-order");
    await page.route(`**/api/v1/artifacts/${seeded.artifactId}/text*`, (route) =>
      route.request().method() === "GET"
        ? route.fulfill({ json: { code: "INTERNAL", error: "unavailable" }, status: 500 })
        : route.fallback()
    );
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    const pane = inboxPane(page);
    const early = earlyDecision(pane);
    await expect(pane.getByText("The document's current text could not be read.")).toBeVisible();
    await expect(early).toContainText("This document is retired.");
    await expect(early).toContainText(DECISION_QUESTION);
    await expect(early.getByRole("radio", { exact: true, name: "Ledger first" })).toBeVisible();
  } finally {
    await alice.close();
  }
});

/** The column's answer to a decision in a retired document whose facts could not be read: the
 *  question alone, with the retirement and the failure said, nothing to answer, and no room. */
async function expectUnreadableDecision(pane: Locator, rooms: () => string[]): Promise<void> {
  const fallback = pane.locator("[data-inbox-pane-fallback]");
  await expect(fallback.getByText("This question's facts could not be read.")).toBeVisible();
  await expect(fallback).toContainText("This document is retired.");
  await expect(fallback).toContainText(DECISION_QUESTION);
  await expect(fallback.getByRole("radio")).toHaveCount(0);
  await expect(fallback.getByRole("textbox")).toHaveCount(0);
  await expect(
    fallback.getByRole("button", { name: /Answer|Ask back|More actions|Rewrite/ })
  ).toHaveCount(0);
  await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
  await expect(pane.locator(".ProseMirror")).toHaveCount(0);
  expect(rooms()).toEqual([]);
}

// SLOW(>=2s): a decision seeded and its document retired, then its readiness read refused.
test("a decision in a retired document whose readiness read fails shows its question with nothing to answer and opens no room", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "failread-order");
    const rooms = watchRooms(page);
    await failReadiness(page);
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    await expectUnreadableDecision(inboxPane(page), rooms);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision seeded and its document retired, then its readiness answered without it.
test("a decision in a retired document whose readiness answers without its block shows its question with nothing to answer and opens no room", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "noblock-order");
    const rooms = watchRooms(page);
    await page.route(READINESS, async (route) => {
      const response = await route.fetch();
      const readiness = await response.json();
      await route.fulfill({
        json: {
          ...readiness,
          node: { content: [{ text: "Not a decision.", type: "text" }], type: "paragraph" },
        },
        response,
      });
    });
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    await expectUnreadableDecision(inboxPane(page), rooms);
  } finally {
    await alice.close();
  }
});

// The document's own read is held: a retired decision's block is placed as its current text
// draws, with no settle and no live document read to wait for.
// SLOW(>=2s): a far decision seeded in a long retained section and its document retired.
test("a far decision in a retired document opens placed in its current text with its card in the column", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "far-retired", false, true);
    await holdDocument(page, seeded.artifactId);
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    const pane = inboxPane(page);
    const placed = retiredContext(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    await expect.poll(() => inColumn(placed.locator("[data-ask-card]"))).toBe(true);
  } finally {
    await alice.close();
  }
});
