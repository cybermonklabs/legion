/** @stack real the thread is the server's comment thread, the document opens the server's live
 *  room, and a reply is a write the server answers or refuses */
import { createHash } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { setTimeout as pause } from "node:timers/promises";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import type { Browser, Request, TestInfo } from "@playwright/test";

import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import type { ArtifactText } from "../web/src/api/types";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { TIMING_MARK } from "../web/src/lib/timing-contract";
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
  editArtifact,
  getArtifact,
  getArtifactText,
  getArtifactVersion,
  getAsk,
  getComment,
  getInbox,
  listAskFollowers,
  listMyDefinitions,
  markThreadRead,
  patchIssue,
  resolveAsk,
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
import {
  connectedDot,
  documentEditor,
  documentTransport,
  openSpec,
  placeCaret,
  selectTextIn,
} from "./editor";
import { setModelRules } from "./fake-model-helpers";
import { nextFrames } from "./frames";
import { markPressedSince } from "./inbox-open-press-record";
import { inboxPane, paneScroller, readingView } from "./inbox-pane";
import { runOutPlacement } from "./inbox-pane-scroll";
import { enableOpenMarks } from "./inbox-thread-parity-snapshot";
import { watchRetiredReadiness } from "./inbox-thread-retired";
import {
  asSession,
  holdReadMarks,
  OTHER_SESSION,
  replyRowId,
  THREAD_SESSION,
} from "./inbox-threads";
import { sql } from "./psql";
import { isPhone } from "./reading-pane";
import { requestRoundTrip } from "./round-trips";
import { sqlLiteral } from "./seed";
import { refusePosts, WRITE_REFUSED_TEXT } from "./sends";
import { settledValue } from "./settled";
import { type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

// The Inbox open's controls fail these rows on purpose, and a run of record keeps no credential,
// while a failed row's trace records the session cookie its requests carry.
test.use({ trace: "off" });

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
    `[data-dispatch-thread-anchor="${blockId}"] [data-inbox-thread="${threadId}"]`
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
    // Each document whose own read the page sends: the column reads a document only once the
    // selection has stood still on it.
    const documentReads: string[] = [];
    page.on("request", (request: Request) => {
      const read = /^\/api\/v1\/artifacts\/([^/]+)$/.exec(new URL(request.url()).pathname);
      if (request.method() === "GET" && read !== null) {
        documentReads.push(decodeURIComponent(read[1]));
      }
    });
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
    await expect(
      pane.locator(`[data-dispatch-thread-anchor] [data-inbox-thread="${first}"]`)
    ).toBeVisible();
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
    expect(
      documentReads.filter((id) => id !== byThread.get(first)),
      "a document read for a row the walk passed over"
    ).toEqual([]);
    expect(walked()).toEqual([]);
    await page.clock.resume();
    const last = order.at(-1) ?? "";
    await expect(
      pane.locator(`[data-dispatch-thread-anchor] [data-inbox-thread="${last}"]`)
    ).toBeVisible();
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

/** The session, with the title and tmux target its header copies, as the author of a write. */
function authoredBySession() {
  return {
    ...asSession(),
    actor: {
      ...asSession().actor,
      origin: { session_title: "Placement planner", tmux: "placement:1.2" },
    },
  };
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
    authored ? authoredBySession() : {}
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
 *  under its heading, the second 30 paragraphs further down, and the section's text going on
 *  after it, so a column can stand the second anywhere in its height. */
async function seedFarDecision() {
  await createProject({ key: "DECIDE", name: "Decisions" });
  const issue = await createIssue({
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
      ...Array.from({ length: 30 }, (_, index) => [
        `Afterword ${index + 1}: the mirrors keep reading once the ledger has moved.`,
        "",
      ]).flat(),
    ].join("\n"),
    title: "Rollout order",
  });
  const near = await indexedDecision("near-order");
  const far = await indexedDecision("far-order");
  return { artifactId: far.artifactId, far: far.askId, issueKey: issue.key, near: near.askId };
}

/** The decision's early form in the column, before its document places it. */
function earlyDecision(pane: Locator): Locator {
  return pane.locator('[data-inbox-pane-early] section[aria-label="Decision"]');
}

/** The decision's footer placed in its block of the document. */
function placedDecision(pane: Locator, blockId: string, askId: string): Locator {
  return pane.locator(
    `[data-dispatch-ask-block="${blockId}"] [data-inbox-decision-footer="${askId}"]`
  );
}

/** The selected decision's footer, wherever a block holds it: in the live editor's block, or in
 *  the block of a retired document's current text. */
function anyPlacedDecision(pane: Locator): Locator {
  return pane.locator("[data-dispatch-ask-footer] [data-inbox-decision-footer]");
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
 *  that the column stands where each scroll left it two frames after the strip moved: the strip
 *  slides over the column and writes no scroll. */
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
// then goes and comes back with the reader's scrolls, moving no scroll.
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
    // The placement's bound is run out on the page's clock (`runOutPlacement`), installed before
    // the first load.
    await page.clock.install();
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
      await runOutPlacement(page);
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
  await expect(anyPlacedDecision(pane)).toHaveCount(0);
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

/** Raises the page's creatable schema above its own, in its document sockets and its readiness
 *  reads, so the fleet admits the page read-only; the readiness read must answer `expected`. */
async function readOnlyDecision(
  page: Page,
  expected: Record<string, string> = { state: "read_only" }
) {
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
    expect((await response.json()).admission).toMatchObject(expected);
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
      await expect(anyPlacedDecision(pane)).toHaveCount(0);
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
      await expect(anyPlacedDecision(pane)).toHaveCount(0);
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
    await expect(anyPlacedDecision(pane)).toHaveCount(0);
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
    await expect(anyPlacedDecision(pane)).toHaveCount(0);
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
    await expect(anyPlacedDecision(pane)).toHaveCount(0);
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
  return retainedContent(decisionLines(blockId, DECISION_QUESTION), far);
}

/** A pre-mortem whose retained questions hold the lines `blocks`. */
function retainedContent(blocks: readonly string[], far = false): string {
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
    ...blocks,
  ].join("\n");
}

interface RetainedDecision extends DecisionFixture {
  slug: string;
}

interface RetainedOptions {
  /** Answered by alice with the session's comment under it, so it is a Reply row. */
  answered?: boolean;
  /** Asked by the session, which makes the issue and writes the document whose block asks it, so
   *  its header names the session. */
  authored?: boolean;
  /** The document's text, in place of `retiredContent`'s. */
  content?: string;
  far?: boolean;
  project?: string;
}

/** An issue's document holding decision block `blockId`, not yet retired. An `answered` decision
 *  leaves her questions and is a Reply row, as `seedDecision`'s is. */
async function seedRetainedDecision(
  blockId: string,
  {
    answered = false,
    authored = false,
    content,
    far = false,
    project = answered ? "RETREPLY" : "RETIRED",
  }: RetainedOptions = {}
): Promise<RetainedDecision> {
  await createProject({ key: project, name: "Retired decisions" });
  const issue = await createIssue(
    { project, title: "Retained questions" },
    authored ? authoredBySession() : {}
  );
  const created = await createIssueArtifact(
    issue.key,
    { content: content ?? retiredContent(blockId, far), name: "retained-questions.md" },
    authored ? authoredBySession() : {}
  );
  const { artifactId, askId } = await indexedDecision(blockId);
  if (answered) {
    await answerAsk(askId, { expected_edited_at: null, selected: ["Ledger first"] });
    await createComment(issue.key, { ask_id: askId, body: "Ledger first, I think." }, asSession());
  }
  return {
    artifactId,
    askId,
    blockId,
    issueKey: issue.key,
    row: answered ? replyRowId(askId) : askId,
    slug: created.artifact.slug,
  };
}

/** Retires `seeded`'s document by its pre-mortem conversion from alice's `page`, the one route
 *  that retires a document. */
async function retireDocument(
  page: Page,
  seeded: { readonly issueKey: string; readonly slug: string }
): Promise<void> {
  if (page.url() === "about:blank") await page.goto("/");
  const path = `/api/v1/issues/${seeded.issueKey}/artifacts/${seeded.slug}/premortem-convert`;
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
}

/** An issue's document holding decision block `blockId`, retired from alice's `page`. */
async function seedRetiredDecision(
  page: Page,
  blockId: string,
  options: RetainedOptions = {}
): Promise<RetainedDecision> {
  const seeded = await seedRetainedDecision(blockId, options);
  await retireDocument(page, seeded);
  return seeded;
}

/** The retired document's current text, drawn with no room, around the selected decision. */
function retiredContext(pane: Locator, blockId: string, askId: string): Locator {
  return pane.locator(
    `[data-inbox-retired-context] [data-block-id="${blockId}"] [data-inbox-decision-footer="${askId}"]`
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
    const seeded = await seedRetiredDecision(page, "closed-order", { answered: true });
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
  // A Reply row's own fall-back, the thread alone, stands inside this one.
  const fallback = pane
    .locator("[data-inbox-pane-fallback]")
    .filter({ hasText: "This question's facts could not be read." });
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

for (const { readiness, slug } of [
  { readiness: "read fails", slug: "failread-order" },
  { readiness: "answers without its block", slug: "noblock-order" },
] as const) {
  // SLOW(>=2s): a decision seeded and its document retired, then its readiness read refused or
  // answered without its block.
  test(`a decision in a retired document whose readiness ${readiness} shows its question with nothing to answer and opens no room`, async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const seeded = await seedRetiredDecision(page, slug);
      const rooms = watchRooms(page);
      if (readiness === "read fails") {
        await failReadiness(page);
      } else {
        await page.route(READINESS, async (route) => {
          const response = await route.fetch();
          const answer = await response.json();
          await route.fulfill({
            json: {
              ...answer,
              node: { content: [{ text: "Not a decision.", type: "text" }], type: "paragraph" },
            },
            response,
          });
        });
      }
      await holdReadMarks(page);
      await page.goto("/");
      await selectInboxRow(page, seeded.row);
      await expectUnreadableDecision(inboxPane(page), rooms);
    } finally {
      await alice.close();
    }
  });
}

// The document's own read is held: a retired decision's block is placed as its current text
// draws, with no settle and no live document read to wait for.
// SLOW(>=2s): a far decision seeded in a long retained section and its document retired.
test("a far decision in a retired document opens placed in its current text with its card in the column", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "far-retired", { far: true });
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

// ---------------------------------------------------------------------------
// The open's mark over each fact a decision waits on, retired questions, readiness races and read
// marks.
// ---------------------------------------------------------------------------

/** Longer than the early form's 200 ms read grace (`EARLY_READ_GRACE_MS` of PaneDocument.tsx, a
 *  module of the page this file does not load), after which the column builds the document
 *  without waiting for the early form's reads. */
const PAST_EARLY_GRACE_MS = 400;

/** Longer than the settle timer and that grace together (`DOCUMENT_SETTLE_MS` of column-limit.ts
 *  and `EARLY_READ_GRACE_MS` of PaneDocument.tsx), by which a document whose early form's reads
 *  are still out is built. */
const PAST_SETTLE_AND_GRACE_MS = 1_000;

/** What the column showed as the page sent an open's measured mark, the row then selected, and
 *  the moment of the mark (`at`, page clock) with its context. */
interface OpenMark {
  readonly at: number;
  readonly buttons: string[];
  readonly context: Readonly<Record<string, unknown>>;
  readonly notice: boolean;
  readonly questions: string[];
  readonly radios: string[];
  readonly records: string[];
  readonly row: string | null;
}

/** Records each Inbox open's measured mark (`TIMING_MARK.inboxOpen` with its `duration_ms`) the
 *  page sends from now, with what the column shows, read inside the page's own `addAction` call;
 *  answers the read of those sent while a given row was selected, of opens pressed since the
 *  watch began (`markPressedSince`), or since `from`, a time on the page's clock taken before a
 *  later press. The selected row does not name a mark's open: an open pressed before, whose watch
 *  took its frame estimate, ends there when the next press stops that watch, so its mark can come
 *  after that press, under the pressed row. The page must have loaded with RUM configured
 *  (`enableOpenMarks`). */
async function watchMarks(
  page: Page
): Promise<(row: string, from?: number) => Promise<OpenMark[]>> {
  await page.waitForFunction(() => {
    const rum: DatadogRum | undefined = Reflect.get(window, "DD_RUM");
    return rum?.getInitConfiguration() !== undefined;
  });
  const since = await page.evaluate((mark) => {
    const rum: DatadogRum | undefined = Reflect.get(window, "DD_RUM");
    if (rum === undefined) throw new Error("the page's RUM has not loaded");
    const marks: unknown[] = [];
    Reflect.set(window, "__placeMarks", marks);
    const words = (node: Element | null | undefined) =>
      (node?.textContent ?? "").replace(/\s+/g, " ").trim();
    const addAction = rum.addAction.bind(rum);
    rum.addAction = (name, context) => {
      if (
        name === mark &&
        context !== undefined &&
        "duration_ms" in context &&
        typeof context.duration_ms === "number"
      ) {
        const at = performance.now();
        const pane = document.querySelector('[data-testid="inbox-pane"]');
        const shown = (selector: string) =>
          [...(pane?.querySelectorAll(selector) ?? [])].filter((node) => node.checkVisibility());
        marks.push({
          at,
          buttons: shown("button").map((node) => node.getAttribute("aria-label") ?? words(node)),
          context: JSON.parse(JSON.stringify(context)),
          notice: words(pane).includes("This document is retired."),
          questions: shown("[data-ask-question]").map(words),
          radios: shown('input[type="radio"]').map((node) => words(node.closest("label"))),
          records: shown("[data-ask-record], [data-dispatch-ask-record]").map(words),
          row:
            document
              .querySelector('[data-inbox-selected="true"]')
              ?.getAttribute("data-inbox-row") ?? null,
        });
      }
      addAction(name, context);
    };
    return performance.now();
  }, TIMING_MARK.inboxOpen);
  return async (row, from = since) =>
    (await page.evaluate(() => Reflect.get(window, "__placeMarks") as OpenMark[])).filter(
      (mark) => mark.row === row && markPressedSince(mark.at, mark.context, from)
    );
}

/** A question on an issue of its own, which alice's Inbox lands on: a press of the row already
 *  selected times no open, so the row a test opens is pressed from here. */
async function seedLanding(): Promise<string> {
  await createProject({ key: "LAND", name: "Landing" });
  const issue = await createIssue({ project: "LAND", title: "Landing" });
  return (await createAsk(issue.key, { question: "Which window opens first?" })).id;
}

/** Lands alice's Inbox on `landing` with RUM configured and read marks held, then presses `row`
 *  with the open's measured marks watched (`watchMarks`). A row of these marks waits on the wall
 *  clock, never on `page.clock`: the page's clock replaces `performance.now()` and each event's
 *  `timeStamp`, which the open's mark reads against the paint times of Element Timing, and the
 *  page's clock moves none of those. */
async function pressWithMarks(
  page: Page,
  landing: string,
  row: string
): Promise<() => Promise<OpenMark[]>> {
  await enableOpenMarks(page);
  await holdReadMarks(page);
  await page.goto(`/?item=${encodeURIComponent(landing)}`);
  await expect(page.locator(`[data-inbox-row="${landing}"]`)).toHaveAttribute(
    "data-inbox-selected",
    "true"
  );
  const marksOf = await watchMarks(page);
  await selectInboxRow(page, row);
  return () => marksOf(row);
}

/** The one measured mark of the open, once it has come, read again after a further half second in
 *  which no second one may come. */
async function onlyMark(marks: () => Promise<OpenMark[]>): Promise<OpenMark> {
  await expect.poll(async () => (await marks()).length, { message: "the open's mark" }).toBe(1);
  // A second mark of the same open must not come in this half second.
  await pause(500);
  const sent = await marks();
  expect(sent, "a second mark of the same open").toHaveLength(1);
  return sent[0];
}

// SLOW(>=2s): a project document with a thread of three replies seeded, its read held and let go.
test("a project document's anchored thread draws its root and every reply and opens no room while its document is held, then moves under its anchor and opens one room", async ({
  browser,
}) => {
  await createProject({ key: "PROJDOC", name: "Project documents" });
  const created = await createProjectDocument("PROJDOC", {
    content: documentContent,
    name: "mirror-runbook.md",
  });
  const root = await createArtifactComment(created.artifact.id, {
    anchor: { artifact: created.artifact.slug, quote: ANCHOR_QUOTE },
    body: "How far back does a cold start replay?",
  });
  const replies = [
    "One hour, then it gives up.",
    "Unless the lease runs out first.",
    "Then it starts again from the ledger.",
  ];
  for (const body of replies) {
    await createArtifactComment(created.artifact.id, { body, reply_to: root.id }, asSession());
  }
  const blockId = root.anchor?.block_id;
  if (blockId === undefined || blockId === null) {
    throw new Error("the root comment was not anchored to a block of the project document");
  }
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const rooms = watchRooms(page);
    const release = await holdDocument(page, created.artifact.id);
    const pane = await openThread(page, root.id);
    const early = earlyThread(pane, root.id);
    await expect(early).toContainText("How far back does a cold start replay?");
    for (const body of replies) await expect(early).toContainText(body);
    await expect(early.locator("[data-inbox-thread-turn]")).toHaveCount(replies.length + 1);
    await expect(pane.locator("[data-dispatch-thread-anchor]")).toHaveCount(0);
    expect(rooms()).toEqual([]);

    release();
    const placed = placedThread(pane, blockId, root.id);
    await expect(placed).toBeVisible();
    for (const body of replies) await expect(placed).toContainText(body);
    await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
    expect(rooms()).toEqual([created.artifact.id]);
  } finally {
    await alice.close();
  }
});

for (const answered of [false, true]) {
  // A question row's ask comes in its row; a Reply row reads its ask, and sends its readiness and
  // owner reads only once that read answers.
  // SLOW(>=2s): a decision seeded and opened once for each of its facts held last, past the
  // early form's read grace.
  test(`a decision's ${answered ? "Reply" : "question"} row draws no early form, radio or Change answer and sends no open mark while any of its facts is held, each held last past 200 ms, then sends one mark holding its question and controls`, async ({
    browser,
  }) => {
    const seeded = await seedDecision(answered ? "watched-reply" : "watched-order", answered);
    const landing = await seedLanding();
    const owner = `**/api/v1/issues/${seeded.issueKey}`;
    const askRead = `**/api/v1/asks/${seeded.askId}`;
    const facts = answered ? [READINESS, owner, askRead] : [READINESS, owner];
    for (const last of facts) {
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const sawEarly = await watchEarlyDecision(page);
        const releases = new Map<string, () => void>();
        for (const fact of facts) releases.set(fact, await holdGets(page, fact));
        await holdDocument(page, seeded.artifactId);
        const marks = await pressWithMarks(page, landing, seeded.row);
        const pane = inboxPane(page);
        const first = facts.filter((fact) => fact !== last);
        const answers =
          answered && last === askRead ? [] : first.map((fact) => page.waitForResponse(fact));
        for (const fact of first) releases.get(fact)?.();
        await Promise.all(answers);
        // Past the early form's read grace, a form drawn without the held fact would show here.
        await pause(PAST_EARLY_GRACE_MS);
        await expect(earlyDecision(pane), `${last} held last`).toHaveCount(0);
        await expect(pane.getByRole("radio")).toHaveCount(0);
        await expect(pane.getByRole("button", { name: "Change answer" })).toHaveCount(0);
        expect(await sawEarly(), `an early form drawn with ${last} held`).toBe(false);
        expect(await marks(), `a mark sent with ${last} held`).toEqual([]);

        releases.get(last)?.();
        const early = earlyDecision(pane);
        await expect(early).toContainText(DECISION_QUESTION);
        await expect(
          answered
            ? early.getByRole("button", { name: "Change answer" })
            : early.getByRole("radio", { exact: true, name: "Ledger first" })
        ).toBeVisible();
        const mark = await onlyMark(marks);
        expect(mark.questions).toContain(DECISION_QUESTION);
        if (answered) expect(mark.buttons).toContain("Change answer");
        else expect(mark.radios).toEqual(expect.arrayContaining(["Ledger first", "Mirrors first"]));
      } finally {
        await alice.close();
      }
    }
  });
}

/** The column's body offers nothing to answer or ask with: no radio, no text box, and no Answer,
 *  Ask back or More actions. */
async function expectNothingToActOn(pane: Locator): Promise<void> {
  const body = pane.locator("[data-inbox-pane-content]");
  await expect(body.getByRole("radio")).toHaveCount(0);
  await expect(body.getByRole("textbox")).toHaveCount(0);
  await expect(body.getByRole("button", { name: /^(Answer|Ask back|More actions)$/ })).toHaveCount(
    0
  );
}

// SLOW(>=2s): a decision of each row seeded and its document retired, its readiness refused, each
// press watched past its fall-back's draw.
test("a decision in a retired document whose readiness read fails sends no measured mark for its press", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const setup = await alice.newPage();
    const question = await seedRetiredDecision(setup, "unmarked-order");
    const reply = await seedRetiredDecision(setup, "unmarked-reply", { answered: true });
    const landing = await seedLanding();
    // A Reply row's column holds the press's open, which the fall-back's thread would complete.
    for (const seeded of [question, reply]) {
      const page = await alice.newPage();
      const rooms = watchRooms(page);
      await failReadiness(page);
      const marks = await pressWithMarks(page, landing, seeded.row);
      await expectUnreadableDecision(inboxPane(page), rooms);
      // A mark of the fall-back's draw would come within frames of that draw.
      await pause(1_000);
      expect(
        await marks(),
        `a mark sent from the ${seeded === reply ? "Reply" : "question"} row`
      ).toEqual([]);
      await page.close();
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision seeded and its document retired, then pressed with its marks watched.
test("a decision in a retired document sends one measured mark, whose column holds its notice, its question and its options", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "marked-order");
    const landing = await seedLanding();
    const rooms = watchRooms(page);
    const marks = await pressWithMarks(page, landing, seeded.row);
    await expect(retiredContext(inboxPane(page), seeded.blockId, seeded.askId)).toBeVisible();
    const mark = await onlyMark(marks);
    expect(mark.notice).toBe(true);
    expect(mark.questions).toContain(DECISION_QUESTION);
    expect(mark.radios).toEqual(expect.arrayContaining(["Ledger first", "Mirrors first"]));
    expect(rooms()).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision seeded for each refusal and its document retired, its readiness held past
// the settle and the grace while its room is tried, then let go and watched 3 s more.
test("a retired decision whose readiness is held while its refused room is tried shows nothing to act on and sends no mark, then completes with one mark and tries the room no more", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const setup = await alice.newPage();
    const landing = await seedLanding();
    // The server refuses a retired document's socket. A refusal of the live text read that admits
    // the room fails the document itself, which takes the base's fall-back but for a decision
    // whose readiness is still out.
    for (const refused of ["socket", "admission"] as const) {
      const seeded = await seedRetiredDecision(
        setup,
        refused === "socket" ? "refused-order" : "refused-admission",
        { project: refused === "socket" ? "RETIRED" : "RETADMIT" }
      );
      const page = await alice.newPage();
      const rooms = watchRooms(page);
      const releaseReadiness = await holdGets(page, READINESS);
      const liveText = (url: URL) =>
        url.pathname === `/api/v1/artifacts/${seeded.artifactId}/text` &&
        !url.searchParams.has("blocks");
      let refusals = 0;
      if (refused === "admission") {
        await page.route(liveText, (route) => {
          if (route.request().method() !== "GET") return route.fallback();
          refusals += 1;
          return route.fulfill({
            json: { code: "DOCUMENT_RETIRED", error: "The document was retired." },
            status: 409,
          });
        });
      }
      const marks = await pressWithMarks(page, landing, seeded.row);
      const pane = inboxPane(page);
      if (refused === "socket") {
        await expect
          .poll(() => rooms().length, {
            message: "SETUP: the page tries the retired document's room with its readiness held",
          })
          .toBeGreaterThan(0);
      } else {
        // The document fails only once the read and its two retries are refused (`queryRetry`).
        await expect
          .poll(() => refusals, {
            message: "SETUP: the live text read and its two retries are refused",
          })
          .toBeGreaterThanOrEqual(3);
      }
      // Past the settle timer and the read grace, and past the failure of a refused admission, a
      // fallback built over the held readiness would show.
      await pause(PAST_SETTLE_AND_GRACE_MS);
      await expect(pane.locator("[data-inbox-pane-fallback]")).toHaveCount(0);
      await expectNothingToActOn(pane);
      expect(await marks()).toEqual([]);

      releaseReadiness();
      await expect(retiredContext(pane, seeded.blockId, seeded.askId)).toBeVisible();
      const mark = await onlyMark(marks);
      expect(mark.notice).toBe(true);
      expect(mark.radios).toEqual(expect.arrayContaining(["Ledger first", "Mirrors first"]));
      const tried = rooms().length;
      // Longer than the first reconnect's 2 s spread, in which a page still holding the room
      // would try it again.
      await pause(3_000);
      expect(rooms(), "a room tried after the question completed").toHaveLength(tried);
      await expect(pane.locator(".ProseMirror")).toHaveCount(0);
      await page.close();
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a retired decision of each row seeded, each opened once for each of its facts held
// last, one of them past the early form's read grace.
test("a decision in a retired document offers nothing to act on and sends no mark while any of its facts is held, from either row and in each order, then completes with one mark", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const setup = await alice.newPage();
    const question = await seedRetiredDecision(setup, "partial-order");
    const reply = await seedRetiredDecision(setup, "partial-reply", { answered: true });
    const landing = await seedLanding();
    for (const { seeded, last, past } of [
      { last: "readiness", past: true, seeded: question },
      { last: "owner", past: false, seeded: question },
      { last: "ask", past: false, seeded: reply },
      { last: "owner", past: false, seeded: reply },
      { last: "readiness", past: true, seeded: reply },
    ] as const) {
      const page = await alice.newPage();
      const owner = `**/api/v1/issues/${seeded.issueKey}`;
      const askRead = `**/api/v1/asks/${seeded.askId}`;
      const facts = seeded === reply ? [READINESS, owner, askRead] : [READINESS, owner];
      const held = { ask: askRead, owner, readiness: READINESS }[last];
      const releases = new Map<string, () => void>();
      for (const fact of facts) releases.set(fact, await holdGets(page, fact));
      await holdDocument(page, seeded.artifactId);
      const marks = await pressWithMarks(page, landing, seeded.row);
      const pane = inboxPane(page);
      const first = facts.filter((fact) => fact !== held);
      const answers = held === askRead ? [] : first.map((fact) => page.waitForResponse(fact));
      for (const fact of first) releases.get(fact)?.();
      await Promise.all(answers);
      // Past the early form's read grace, a form or mark sent with the fact held would show.
      if (past) await pause(PAST_EARLY_GRACE_MS);
      await expectNothingToActOn(pane);
      expect(await marks(), `a mark sent with ${last} held`).toEqual([]);

      releases.get(held)?.();
      await expect(retiredContext(pane, seeded.blockId, seeded.askId)).toBeVisible();
      const mark = await onlyMark(marks);
      expect(mark.notice).toBe(true);
      expect(mark.questions).toContain(DECISION_QUESTION);
      await page.close();
    }
  } finally {
    await alice.close();
  }
});

/** Answers whether the readiness read of `seeded`'s block has failed in `page`, as a read the page
 *  gives up when it moves on does: its answer then never reaches the page. */
function watchCancelledReadiness(page: Page, seeded: { readonly blockId: string }): () => boolean {
  let cancelled = false;
  page.on("requestfailed", (request: Request) => {
    if (new URL(request.url()).pathname.endsWith(`/blocks/${seeded.blockId}/readiness`)) {
      cancelled = true;
    }
  });
  return () => cancelled;
}

// SLOW(>=2s): a retired and a live decision seeded, the retired one's readiness computed and held
// across the move to the live one.
test("a retired decision's readiness answer let go after the reader moved to a live decision draws nothing there: the live one keeps its live footer, shows no notice, and its one mark is its own", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const retiredOne = await seedRetiredDecision(page, "stale-retired");
    const live = await seedDecision("stale-live");
    // The Inbox lands on a row of no document, so no readiness answer is held before the retired
    // one's read: the live one's own answer, read first, would serve a read the two shared.
    const landing = await seedLanding();
    const held = await holdComputedGets(
      page,
      `**/api/v2/artifacts/${retiredOne.artifactId}/blocks/${retiredOne.blockId}/readiness*`
    );
    const cancelled = watchCancelledReadiness(page, retiredOne);
    await enableOpenMarks(page);
    await holdReadMarks(page);
    await page.goto(`/?item=${encodeURIComponent(landing)}`);
    await expect(page.locator(`[data-inbox-row="${landing}"]`)).toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
    await selectInboxRow(page, retiredOne.row);
    const computed = await computedSnapshot(held);
    expect(JSON.parse(computed.body.toString()).admission).toMatchObject({
      code: "DOCUMENT_RETIRED",
      state: "refused",
    });
    const marksOf = await watchMarks(page);
    const marks = () => marksOf(live.row);
    await selectInboxRow(page, live.row);
    const pane = inboxPane(page);
    await expect(pane.getByRole("radio", { exact: true, name: "Ledger first" })).toBeVisible();

    held.release();
    await expect
      .poll(() => computed.delivered || cancelled(), {
        message: "the retired decision's answer lands, or its read was given up",
      })
      .toBe(true);
    const mark = await onlyMark(marks);
    await expect(pane).not.toContainText("This document is retired.");
    await expect(pane.locator("[data-inbox-retired-context]")).toHaveCount(0);
    await expect(pane.getByRole("radio", { exact: true, name: "Ledger first" })).toBeVisible();
    expect(mark.notice).toBe(false);
    expect(mark.radios).toEqual(expect.arrayContaining(["Ledger first", "Mirrors first"]));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a retired and a live decision seeded, both readiness reads refused, the retired
// document's present read held across the move to the live one.
test("a retired decision's present read let go after the reader moved to a live decision, both readiness reads refused, draws nothing there: the live one takes the base's path and shows no notice", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const retiredOne = await seedRetiredDecision(page, "header-retired");
    const live = await seedDecision("header-live");
    const landing = await seedLanding();
    await failReadiness(page);
    // The read a failed readiness read asks whether the retired document is retired.
    const releaseRetired = await holdGets(page, `**/api/v1/artifacts/${retiredOne.artifactId}`);
    const asked = page.waitForRequest(`**/api/v1/artifacts/${retiredOne.artifactId}`);
    await holdReadMarks(page);
    await page.clock.install();
    await page.goto(`/?item=${encodeURIComponent(landing)}`);
    await selectInboxRow(page, retiredOne.row);
    const retiredRead = await asked;
    await selectInboxRow(page, live.row);
    const pane = inboxPane(page);
    const liveCard = pane
      .locator(`[data-dispatch-ask-block="${live.blockId}"]`)
      .getByRole("radio", { exact: true, name: "Ledger first" });
    await expect(liveCard).toBeVisible();

    releaseRetired();
    // The retired document's answer, taken for the live one's, would draw once it has come, on the
    // timers and in the frames after it.
    await (await retiredRead.response())?.finished();
    await page.clock.runFor(500);
    await nextFrames(page);
    await expectNotRetired(pane);
    await expect(liveCard).toBeVisible();
  } finally {
    await alice.close();
  }
});

/** Whether the page has drawn decision `askId`'s early form live and writable - its radios with no
 *  retired notice - since it loaded or since the last `reset`. */
async function watchLiveDecision(page: Page, askId: string) {
  await page.addInitScript((id) => {
    const seen = { live: false };
    Object.assign(window, { liveDecisionSeen: seen });
    new MutationObserver(() => {
      const early = document.querySelector(
        `[data-inbox-pane-early] [data-inbox-decision="${CSS.escape(id)}"]`
      );
      if (
        early?.querySelector('input[type="radio"]') != null &&
        !(early.textContent ?? "").includes("This document is retired.")
      ) {
        seen.live = true;
      }
    }).observe(document, { characterData: true, childList: true, subtree: true });
  }, askId);
  return {
    reset: () =>
      page.evaluate(() => {
        const seen: { live: boolean } = Reflect.get(window, "liveDecisionSeen");
        seen.live = false;
      }),
    seen: () =>
      page.evaluate(() => {
        const seen: { live: boolean } = Reflect.get(window, "liveDecisionSeen");
        return seen.live;
      }),
  };
}

// SLOW(>=2s): a decision seeded and drawn live and writable, its document retired while it is
// selected, then selected again with each readiness read after the retirement held.
test("a decision whose writable readiness was computed before its document was retired is not drawn live and writable once selected again", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetainedDecision("reverse-order");
    const landing = await seedLanding();
    const live = await watchLiveDecision(page, seeded.askId);
    const held = await holdComputedGets(
      page,
      `**/api/v2/artifacts/${seeded.artifactId}/blocks/${seeded.blockId}/readiness*`,
      true
    );
    await holdDocument(page, seeded.artifactId);
    await holdReadMarks(page);
    await page.clock.install();
    await page.goto(`/?item=${encodeURIComponent(landing)}`);
    await selectInboxRow(page, seeded.row);
    const computed = await computedSnapshot(held);
    expect(JSON.parse(computed.body.toString()).admission).toMatchObject({ state: "writable" });
    held.release();
    const pane = inboxPane(page);
    await expect(
      earlyDecision(pane).getByRole("radio", { exact: true, name: "Ledger first" })
    ).toBeVisible();
    await retireDocument(page, seeded);
    // The retirement's event marks the writable answer stale and reads the readiness again; that
    // read, and each after it, stays held.
    await computedSnapshot(held, 1);
    await selectInboxRow(page, landing);

    await live.reset();
    await selectInboxRow(page, seeded.row);
    // The read again stays held a while, in which an answer the page kept would be drawn: on the
    // page's timers of that while and in the frames after them.
    await page.clock.runFor(500);
    await nextFrames(page);
    held.releaseRefreshes();
    await expect(pane).toContainText("This document is retired.");
    await expect(pane).toContainText(DECISION_QUESTION);
    expect(await live.seen(), "the decision drawn live and writable once selected again").toBe(
      false
    );
  } finally {
    await alice.close();
  }
});

/** A restricted presentation of the selected question: nothing to answer, no menu, no Ask back,
 *  and no reply, fold or reply composer of its own. */
async function expectRestricted(pane: Locator): Promise<void> {
  const body = pane.locator("[data-inbox-pane-content]");
  await expect(body.getByRole("radio")).toHaveCount(0);
  await expect(body.locator("[data-ask-answer]")).toHaveCount(0);
  await expect(body.locator("[data-ask-menu-button]")).toHaveCount(0);
  await expect(body.getByRole("button", { name: /^(Ask back|Write a reply)$/ })).toHaveCount(0);
  await expect(body.locator("[data-inbox-ask-reply]")).toHaveCount(0);
  await expect(
    body.getByRole("button", { name: /^Show (\d+ earlier replies|fewer replies)$/ })
  ).toHaveCount(0);
  await expect(body.locator("[data-ask-thread] textarea")).toHaveCount(0);
}

// SLOW(>=2s): a decision seeded and its document retired, opened with the page's creatable schema
// raised above its own.
test("a decision in a retired document that a raised schema admits read-only draws its notice, its question and its record, with nothing to answer and no room", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetainedDecision("raised-order");
    // Retired from a page of its own: a page loaded before the routes below reads the readiness
    // again on the retirement's event, with its own schema, which the watch would take.
    const retiring = await alice.newPage();
    await retireDocument(retiring, seeded);
    await retiring.close();
    const readiness = watchRetiredReadiness(page, {
      artifact: seeded.artifactId,
      block: seeded.blockId,
    });
    const admission = { code: "DOCUMENT_RETIRED", otherwise: "read_only", state: "refused" };
    await readOnlyDecision(page, admission);
    const rooms = watchRooms(page);
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    const pane = inboxPane(page);
    expect((await readiness.read()).answer.admission).toMatchObject(admission);
    const placed = retiredContext(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    await expect(placed.locator("[data-dispatch-ask-record]")).toBeVisible();
    await expect(pane).toContainText("This document is retired.");
    await expect(pane).toContainText(DECISION_QUESTION);
    await expectRestricted(pane);
    expect(rooms()).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision seeded, resolved with the session's comment under it, its document
// retired and its issue closed.
test("a resolved decision in a retired document of a closed issue draws its resolution record, with no reply, fold or composer", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetainedDecision("resolved-order", { project: "RESOLVED" });
    await resolveAsk(
      seeded.askId,
      { kind: "resolved", reason: "Decided in the review." },
      { as: "agent" }
    );
    await createComment(
      seeded.issueKey,
      { ask_id: seeded.askId, body: "The review settled it." },
      asSession()
    );
    await retireDocument(page, seeded);
    await patchIssue(seeded.issueKey, { status: "done" });
    const rooms = watchRooms(page);
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, replyRowId(seeded.askId));
    const pane = inboxPane(page);
    const placed = retiredContext(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    await expect(placed.locator(`[data-ask-record="${seeded.askId}"]`)).toContainText(
      "Decided in the review."
    );
    await expect(placed.locator("[data-dispatch-ask-record]")).toHaveCount(0);
    await expect(pane).toContainText("This document is retired.");
    await expectRestricted(pane);
    expect(rooms()).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an answered decision seeded, its document retired and its issue closed.
test("an answered decision in a retired document of a closed issue draws its attribute record with its answer, with no reply, fold or composer", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "recorded-order", {
      answered: true,
      project: "RETRECORD",
    });
    await patchIssue(seeded.issueKey, { status: "done" });
    const rooms = watchRooms(page);
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    const pane = inboxPane(page);
    const placed = retiredContext(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    await expect(placed.locator("[data-dispatch-ask-record]")).toContainText("Ledger first");
    await expect(placed.locator("[data-ask-card]")).toHaveCount(0);
    await expect(pane).toContainText("This document is retired.");
    await expect(pane).toContainText(DECISION_QUESTION);
    await expectRestricted(pane);
    expect(rooms()).toEqual([]);
  } finally {
    await alice.close();
  }
});

/** The reason the server stored for decision `askId` once its settlement found the block
 *  malformed (its `invalid`), or null where it stored none. */
async function storedInvalid(askId: string): Promise<string | null> {
  const reason = await sql(`select coalesce((select case when asserted then to_id end
    from graph_tuples where from_kind = 'ask' and from_id = ${sqlLiteral(askId)}
      and kind = 'invalid' and to_kind = 'value' order by seq desc limit 1), '')`);
  return reason === "" ? null : reason;
}

/** The decision block `blockId`'s editable content in a document page's editor. */
function blockContent(page: Page, blockId: string): Locator {
  return documentEditor(page).locator(
    `[data-dispatch-ask-block="${blockId}"] > [data-proof-block-content]`
  );
}

/** Opens `seeded`'s document page in a page of `context`'s, its room connected and its editor
 *  showing `words`. */
async function openDocumentPage(
  context: BrowserContext,
  seeded: RetainedDecision,
  words: string,
  clock = false
) {
  const page = await context.newPage();
  if (clock) await page.clock.install();
  const transport = await documentTransport(page);
  await page.goto(`/issues/${seeded.issueKey}/artifacts/${seeded.slug}`);
  await expect(blockContent(page, seeded.blockId)).toContainText(words);
  await expect(connectedDot(page)).toHaveText("connected");
  return { page, transport };
}

/** Has two editors of `context` each add an option list under the question of `seeded`'s block,
 *  which holds none, while their edits cross, as two collaborators' can: the merged block holds
 *  two lists, which no write path takes (`INVALID_ASK_BLOCK`). Each page's clock is installed
 *  before it loads, since its severed transport's reconnect waits a delay the page draws. */
async function crossOptionLists(context: BrowserContext, seeded: RetainedDecision): Promise<void> {
  const opened = [];
  for (const option of ["Option A", "Option B"]) {
    opened.push({ option, ...(await openDocumentPage(context, seeded, DECISION_QUESTION, true)) });
  }
  for (const { transport } of opened) {
    transport.hold();
    await transport.sever();
  }
  await Promise.all(
    opened.map(async ({ option, page }) => {
      await placeCaret(page, "after", DECISION_QUESTION);
      await page.keyboard.press("Enter");
      await page.keyboard.insertText(option);
      await page.keyboard.press("Home");
      await page.keyboard.type("- ");
    })
  );
  await Promise.all(opened.map(({ transport }) => transport.release()));
  await Promise.all(opened.map(({ page }) => page.clock.runFor(RECONNECT_SPREAD_MS)));
  await expect
    .poll(async () => {
      const { markdown } = await getArtifactText(seeded.artifactId);
      return markdown.includes("Option A") && markdown.includes("Option B");
    })
    .toBe(true);
  for (const { page } of opened) await page.close();
}

for (const malformed of ["empty question", "empty option", "second option list"] as const) {
  // Each block is made malformed in a browser before its document is retired: every server write
  // refuses such a block (`INVALID_ASK_BLOCK`), and settlement stores the reason it gives.
  // SLOW(>=2s): a decision seeded, its block made malformed in the document page, its document
  // retired.
  test(`a decision in a retired document whose block holds an ${malformed} draws the server's malformed reason, with no reply, fold or composer`, async ({
    browser,
  }) => {
    const blockId = `malformed-${malformed.replaceAll(" ", "-")}`;
    const bare = [
      `:::ask{#${blockId} urgency="med" multiple="false" state="open"}`,
      DECISION_QUESTION,
      ":::",
      "",
    ];
    const alice = await asUser(browser, "alice");
    try {
      const seeded = await seedRetainedDecision(blockId, {
        content:
          malformed === "second option list" ? retainedContent(bare) : retiredContent(blockId),
      });
      if (malformed === "second option list") {
        await crossOptionLists(alice, seeded);
      } else {
        const { page: editor } = await openDocumentPage(alice, seeded, DECISION_QUESTION);
        await selectTextIn(
          editor,
          blockContent(editor, blockId),
          malformed === "empty question" ? DECISION_QUESTION : "Mirrors first"
        );
        await editor.keyboard.press("Backspace");
        await expect(blockContent(editor, blockId)).not.toContainText(
          malformed === "empty question" ? DECISION_QUESTION : "Mirrors first"
        );
        await editor.close();
      }
      await expect
        .poll(() => storedInvalid(seeded.askId), {
          message: "SETUP: settlement stores the block's malformed reason",
          timeout: 20_000,
        })
        .not.toBeNull();
      const reason = (await storedInvalid(seeded.askId)) ?? "";
      expect(reason).toMatch(
        malformed === "empty question"
          ? new RegExp(`^ask block "${blockId}" has an empty question$`)
          : malformed === "empty option"
            ? new RegExp(`^ask block "${blockId}" has (an empty option|an option without a label)$`)
            : new RegExp(
                `^ask block "${blockId}", asking "${DECISION_QUESTION.replace("?", "\\?")}", holds a second bullet list `
              )
      );
      const page = await alice.newPage();
      await retireDocument(page, seeded);
      const rooms = watchRooms(page);
      await holdReadMarks(page);
      await page.goto("/");
      await selectInboxRow(page, seeded.row);
      const pane = inboxPane(page);
      await expect(pane).toContainText("This document is retired.");
      await expect(pane.getByText(reason, { exact: true })).toBeVisible();
      await expectRestricted(pane);
      expect(rooms()).toEqual([]);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): a spec decision seeded, and a document uploaded by the session holding its own
// decision beside a copy of the spec's, settled, opened live, then retired and opened again.
test("a copied decision block opens no Inbox row, shows where it was copied from and nothing to answer, and once its document is retired draws nothing in its footer", async ({
  browser,
}) => {
  const source = await seedDecision("copy-source");
  const uploaded = await createIssueArtifact(
    source.issueKey,
    {
      content: retainedContent([
        ...decisionLines("copy-own", "Which reading ships second?"),
        ...decisionLines("copy-source", DECISION_QUESTION),
      ]),
      name: "retained-questions.md",
    },
    asSession()
  );
  const copy = uploaded.artifact.id;
  await expect
    .poll(
      async () =>
        (await getArtifactText(copy)).asks?.find((ask) => ask.block_id === "copy-source")
          ?.copied_from,
      { message: "SETUP: settlement marks the block a copy of the spec's ask", timeout: 20_000 }
    )
    .toBe(source.askId);
  const own = await indexedDecision("copy-own");
  expect(own.artifactId).toBe(copy);
  expect(
    (await getInbox()).filter(
      (row) => row.block_id === "copy-source" && row.block_artifact?.id === copy
    )
  ).toEqual([]);
  const alice = await asUser(browser, "alice");
  try {
    const livePage = await alice.newPage();
    await holdReadMarks(livePage);
    await livePage.goto("/");
    await selectInboxRow(livePage, own.askId);
    const liveCopy = inboxPane(livePage).locator('[data-dispatch-ask-block="copy-source"]');
    await expect(liveCopy.locator("[data-dispatch-ask-copied-from]")).toBeVisible();
    await expect(liveCopy.getByRole("radio")).toHaveCount(0);
    await expect(liveCopy.locator("[data-ask-answer]")).toHaveCount(0);
    await livePage.close();

    const page = await alice.newPage();
    await retireDocument(page, { issueKey: source.issueKey, slug: uploaded.artifact.slug });
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, own.askId);
    const pane = inboxPane(page);
    await expect(retiredContext(pane, "copy-own", own.askId)).toBeVisible();
    const retiredCopy = pane.locator('[data-inbox-retired-context] [data-block-id="copy-source"]');
    await expect(retiredCopy).toContainText(DECISION_QUESTION);
    await expect(retiredCopy.getByRole("radio")).toHaveCount(0);
    await expect(retiredCopy.locator("[data-ask-answer]")).toHaveCount(0);
    await expect(retiredCopy.locator("[data-dispatch-ask-footer]")).toBeEmpty();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision seeded and its document retired, its readiness answered with no
// disposition apart from retirement.
test("a decision in a retired document whose readiness gives no disposition shows its question with nothing to answer, and sends no mark", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "undisposed-order");
    const landing = await seedLanding();
    const rooms = watchRooms(page);
    await page.route(READINESS, async (route) => {
      const response = await route.fetch();
      const readiness = await response.json();
      await route.fulfill({
        json: {
          ...readiness,
          admission: { code: readiness.admission.code, state: readiness.admission.state },
        },
        response,
      });
    });
    const marks = await pressWithMarks(page, landing, seeded.row);
    await expectUnreadableDecision(inboxPane(page), rooms);
    // A mark of the fall-back's draw would come within frames of that draw.
    await pause(1_000);
    expect(await marks()).toEqual([]);
  } finally {
    await alice.close();
  }
});

/** Opens retired decision `seeded` with its current text held, so its early form stands, and
 *  records each write the page sends to its document and each write naming a document version. */
async function openRetiredEarly(page: Page, seeded: DecisionFixture) {
  const rooms = watchRooms(page);
  const sourceWrites: string[] = [];
  page.on("request", (request: Request) => {
    if (request.method() === "GET") return;
    const path = new URL(request.url()).pathname;
    if (
      path.startsWith(`/api/v1/artifacts/${seeded.artifactId}`) ||
      /"(version|versions_through|base)"\s*:/.test(request.postData() ?? "")
    ) {
      sourceWrites.push(`${request.method()} ${path}`);
    }
  });
  const release = await holdGets(page, `**/api/v1/artifacts/${seeded.artifactId}/text*`);
  await holdReadMarks(page);
  await page.goto("/");
  await selectInboxRow(page, seeded.row);
  const pane = inboxPane(page);
  const early = earlyDecision(pane);
  await expect(early).toContainText("This document is retired.");
  await expect(early).toContainText(DECISION_QUESTION);
  await expect(anyPlacedDecision(pane)).toHaveCount(0);
  return { early, pane, release, rooms, sourceWrites };
}

/** The question's controls and menu offer nothing that writes its document's source from it - no
 *  Rewrite and no Apply - and no approval. */
async function expectNoSourceAction(page: Page, scope: Locator): Promise<void> {
  const census = await decisionCensus(page, scope);
  expect(census.menu.map((item) => item.id)).not.toContain("rewrite");
  expect(census.controls.filter((control) => /Rewrite|Apply|Approve/.test(control))).toEqual([]);
}

/** Nothing the page sent wrote `seeded`'s document or named one of its versions, its text is
 *  `markdown` still, and the page opened no room. */
async function expectSourceUntouched(
  seeded: DecisionFixture,
  markdown: string,
  opened: { readonly rooms: () => string[]; readonly sourceWrites: readonly string[] }
): Promise<void> {
  expect(opened.sourceWrites).toEqual([]);
  expect((await getArtifactText(seeded.artifactId)).markdown).toBe(markdown);
  expect(opened.rooms()).toEqual([]);
}

// SLOW(>=2s): a decision seeded and its document retired, answered from its early form with its
// text held, then opened again from its Reply row.
test("a decision in a retired document is answered from its early form with its text held: the answer is stored, the next question is selected, and its placed record shows the answer", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "retired-answer");
    const next = await createAsk(seeded.issueKey, { question: "Which service moves next?" });
    const markdown = (await getArtifactText(seeded.artifactId)).markdown;
    const opened = await openRetiredEarly(page, seeded);
    const { early, pane } = opened;
    await expectNoSourceAction(page, early);
    await early.getByRole("radio", { exact: true, name: "Mirrors first" }).click();
    await early.locator("[data-ask-answer]").fill("The mirrors go before the ledger.");
    const answered = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/asks/${seeded.askId}/answer`
    );
    await early.getByRole("button", { exact: true, name: "Answer" }).click();
    expect((await answered).ok()).toBe(true);
    await page.mouse.move(0, 0);
    await expect(page.locator(`[data-inbox-row="${next.id}"]`)).toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
    expect((await getAsk(seeded.askId)).ask).toMatchObject({
      answer: { selected: ["Mirrors first"], text: "The mirrors go before the ledger." },
      state: "answered",
    });
    opened.release();
    await createComment(
      seeded.issueKey,
      { ask_id: seeded.askId, body: "Now that it is answered, keep discussing the order." },
      asSession()
    );
    await selectInboxRow(page, replyRowId(seeded.askId));
    const placed = retiredContext(pane, seeded.blockId, seeded.askId);
    await expect(placed).toContainText("The mirrors go before the ledger.");
    await expect(placed.getByRole("button", { name: "Change answer" })).toBeVisible();
    await expectNoSourceAction(page, placed);
    await expectSourceUntouched(seeded, markdown, opened);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision seeded, its document retired, then answered with the session's comment
// under it; its answer changed from the early form with its text held.
test("a decision answered after its document was retired shows the stored answer and state, and Change answer saves from its early form into its placed record", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "retired-change", { project: "RETCHANGE" });
    await answerAsk(seeded.askId, { expected_edited_at: null, selected: ["Ledger first"] });
    await createComment(
      seeded.issueKey,
      { ask_id: seeded.askId, body: "Ledger first, I think." },
      asSession()
    );
    const fixture = { ...seeded, row: replyRowId(seeded.askId) };
    const next = await createAsk(seeded.issueKey, { question: "Which correction comes next?" });
    const markdown = (await getArtifactText(seeded.artifactId)).markdown;
    const stored = (await getAsk(seeded.askId)).ask;
    expect(stored).toMatchObject({ answer: { selected: ["Ledger first"] }, state: "answered" });
    const opened = await openRetiredEarly(page, fixture);
    const { early, pane } = opened;
    await expect(early.locator("[data-ask-record]")).toContainText("Ledger first");
    // The block's header holds the state the ask stores, not the open state the retired block's
    // own attributes still record.
    await expect(early.locator("[data-ask-header]:has([data-dispatch-ask-pill])")).toHaveAttribute(
      "data-ask-state",
      "answered"
    );
    await expectNoSourceAction(page, early);
    await early.getByRole("button", { name: "Change answer" }).click();
    const options = [...(stored.options ?? []).map((option) => option.label), "Other"];
    await expect(early.getByRole("radio")).toHaveCount(options.length);
    for (const name of options) {
      await expect(early.getByRole("radio", { exact: true, name })).toBeVisible();
    }
    await expect(early.getByRole("radio", { exact: true, name: "Ledger first" })).toBeChecked();
    await early.getByRole("radio", { exact: true, name: "Mirrors first" }).click();
    await early.locator("[data-ask-answer]").fill("A correction saved before placement.");
    const saved = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/asks/${seeded.askId}/answer`
    );
    await early.getByRole("button", { exact: true, name: "Save answer" }).click();
    expect((await saved).ok()).toBe(true);
    await page.mouse.move(0, 0);
    await expect(page.locator(`[data-inbox-row="${next.id}"]`)).toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
    expect((await getAsk(seeded.askId)).ask.answer).toMatchObject({
      selected: ["Mirrors first"],
      text: "A correction saved before placement.",
    });
    opened.release();
    await createComment(
      seeded.issueKey,
      { ask_id: seeded.askId, body: "Discuss the corrected order." },
      asSession()
    );
    await selectInboxRow(page, fixture.row);
    const placed = retiredContext(pane, seeded.blockId, seeded.askId);
    await expect(placed.locator("[data-ask-record]")).toContainText(
      "A correction saved before placement."
    );
    await expectNoSourceAction(page, placed);
    await expectSourceUntouched(seeded, markdown, opened);
  } finally {
    await alice.close();
  }
});

for (const send of ["primary", "menu"] as const) {
  // SLOW(>=2s): a decision seeded and its document retired, asked back through its early form's
  // ${send} with its text held.
  test(`a decision in a retired document asks back through its early form's ${send} with its text held: the reply is stored on the decision and kept in its placed card`, async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const seeded = await seedRetiredDecision(page, `retired-back-${send}`);
      const markdown = (await getArtifactText(seeded.artifactId)).markdown;
      const opened = await openRetiredEarly(page, seeded);
      const { early, pane } = opened;
      const body = `Which mirror do you mean, through the ${send}?`;
      await early.locator("[data-ask-answer]").fill(body);
      if (send === "menu") {
        await early.getByRole("radio", { exact: true, name: "Ledger first" }).click();
        await pressMenuItem(early, "ask-back");
      } else {
        await early.getByRole("button", { exact: true, name: "Ask back" }).click();
      }
      await expect(early.locator("[data-ask-answer]")).toHaveValue("");
      await expect(early).toContainText(body);
      await storedAskReply(seeded, body);
      expect((await getAsk(seeded.askId)).ask.state).toBe("open");
      opened.release();
      const placed = retiredContext(pane, seeded.blockId, seeded.askId);
      await expect(placed).toContainText(body);
      await expectNoSourceAction(page, placed);
      await expectSourceUntouched(seeded, markdown, opened);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): an answered decision seeded and its document retired, replied to from its early
// form with its text held.
test("an answered decision in a retired document takes a settled reply from its early form with its text held, stored on the decision and kept in its placed card", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "retired-settled", { answered: true });
    const markdown = (await getArtifactText(seeded.artifactId)).markdown;
    const opened = await openRetiredEarly(page, seeded);
    const { early, pane } = opened;
    await early.getByRole("button", { exact: true, name: "Write a reply" }).click();
    const box = early.getByRole("textbox", { exact: true, name: "Reply" });
    const body = "A settled reply on a retired document's question.";
    await box.fill(body);
    await early.getByRole("button", { exact: true, name: "Reply" }).click();
    await expect(box).toHaveValue("");
    await expect(early).toContainText(body);
    await storedAskReply(seeded, body);
    opened.release();
    const placed = retiredContext(pane, seeded.blockId, seeded.askId);
    await expect(placed).toContainText(body);
    await expectNoSourceAction(page, placed);
    await expectSourceUntouched(seeded, markdown, opened);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Define calls the real server and model boundary while a retired decision's text is
// held.
test("a decision in a retired document defines a word of its options from its early form with its text held, and offers no Rewrite", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "retired-define");
    await setModelRules([defineRule("Ledger first", "Move the ledger before the mirrors.", [])]);
    const markdown = (await getArtifactText(seeded.artifactId)).markdown;
    const opened = await openRetiredEarly(page, seeded);
    const { early, pane } = opened;
    await expectNoSourceAction(page, early);
    await selectWords(early.locator("fieldset").first(), "Ledger first");
    const defined = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === "/api/v1/definitions"
    );
    await pressMenuItem(early, "define");
    const definition = await defined;
    expect(definition.ok()).toBe(true);
    expect(definition.request().postDataJSON()).toEqual({
      ask_id: seeded.askId,
      words: ["Ledger first"],
    });
    await expect(page.locator("[data-define-popover]")).toContainText(
      "Move the ledger before the mirrors."
    );
    expect((await listMyDefinitions()).items).toHaveLength(1);
    await page.keyboard.press("Escape");
    opened.release();
    const placed = retiredContext(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    await expectNoSourceAction(page, placed);
    await expectSourceUntouched(seeded, markdown, opened);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a session-authored decision seeded and its document retired, its header's copies and
// recipient removals written while its text is held.
test("a decision in a retired document copies its asker's handles and removes only the chosen recipients from its early header with its text held", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "retired-header", { authored: true });
    await createComment(
      seeded.issueKey,
      { ask_id: seeded.askId, body: "The reviewer follows this retained decision." },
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
    const markdown = (await getArtifactText(seeded.artifactId)).markdown;
    const copied = await recordClipboard(page);
    const opened = await openRetiredEarly(page, seeded);
    const { early, pane } = opened;
    await early.locator('[data-control="panel-trigger"]').click();
    const header = page.getByRole("dialog").filter({
      has: page.getByRole("button", { name: `Copy session ID ${THREAD_SESSION.session_id}` }),
    });
    for (const name of [
      `Copy session ID ${THREAD_SESSION.session_id}`,
      "Copy session title Placement planner",
      "Copy tmux target placement:1.2",
    ]) {
      await header.getByRole("button", { exact: true, name }).click();
    }
    await expect
      .poll(copied)
      .toEqual([THREAD_SESSION.session_id, "Placement planner", "placement:1.2"]);
    const recipients = header.getByRole("region", { exact: true, name: "Recipients" });
    await expect(recipients).toContainText("Reaches 3");
    await recipients
      .getByRole("list", { exact: true, name: "Followers" })
      .getByRole("listitem")
      .filter({ has: page.locator(`[title="${OTHER_SESSION.session_id}"]`) })
      .getByRole("button", { exact: true, name: "Unfollow" })
      .click();
    await page
      .getByRole("dialog", { exact: true, name: "Unfollow" })
      .getByRole("button", { exact: true, name: "Confirm" })
      .click();
    await expect
      .poll(async () =>
        ((await listAskFollowers(seeded.askId)).followers ?? []).map((row) => row.session_id)
      )
      .toEqual([THREAD_SESSION.session_id]);
    await recipients
      .getByRole("list", { exact: true, name: "Via issue subscription" })
      .getByRole("button", { exact: true, name: "Unsubscribe" })
      .click();
    await page
      .getByRole("dialog", { exact: true, name: "Unsubscribe" })
      .getByRole("button", { exact: true, name: "Confirm" })
      .click();
    await expect(recipients).toContainText("Reaches 1");
    const subscribers = await page.request.get(`/api/v1/issues/${seeded.issueKey}/subscribers`);
    expect(subscribers.ok()).toBe(true);
    expect(await subscribers.json()).toEqual([]);
    await early.locator('[data-control="panel-trigger"]').click();
    await expect(header).toHaveCount(0);
    opened.release();
    const placed = retiredContext(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    await placed.locator('[data-control="panel-trigger"]').click();
    await expect(page.getByRole("region", { exact: true, name: "Recipients" })).toContainText(
      "Reaches 1"
    );
    await expectSourceUntouched(seeded, markdown, opened);
  } finally {
    await alice.close();
  }
});

for (const action of ["decline", "hand-on"] as const) {
  // SLOW(>=2s): a terminal action on a retired decision writes its outcome and advances the row
  // while its text is held.
  test(`a decision in a retired document commits ${action} from its early form with its text held, and the next question is selected`, async ({
    browser,
  }) => {
    const bob = await asUser(browser, "bob");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const seeded = await seedRetiredDecision(page, `retired-${action}`);
      const next = await createAsk(seeded.issueKey, { question: "Which action comes next?" });
      const markdown = (await getArtifactText(seeded.artifactId)).markdown;
      const opened = await openRetiredEarly(page, seeded);
      const { early, pane } = opened;
      await expectNoSourceAction(page, early);
      await pressMenuItem(early, action);
      if (action === "decline") {
        const dialog = page.getByRole("dialog", { exact: true, name: "Decline to answer" });
        await dialog.getByRole("textbox").fill("Proceed without my answer.");
        await dialog.getByRole("button", { exact: true, name: "Decline to answer" }).click();
      } else {
        await page
          .getByRole("dialog", { exact: true, name: "Hand this question to" })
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
      opened.release();
      await expect(pane).toContainText("Which action comes next?");
      expect((await getAsk(seeded.askId)).ask).toEqual(stored);
      await expectSourceUntouched(seeded, markdown, opened);
    } finally {
      await bob.close();
      await alice.close();
    }
  });
}

/** Answers the `Dispatch-Document-Retired` header of each answer to the document's own read the
 *  page receives. */
function watchRetiredHeaders(page: Page, artifactId: string): () => (string | undefined)[] {
  const headers: (string | undefined)[] = [];
  page.on("response", (response) => {
    if (
      response.request().method() === "GET" &&
      new URL(response.url()).pathname === `/api/v1/artifacts/${artifactId}`
    ) {
      headers.push(response.headers()["dispatch-document-retired"]);
    }
  });
  return () => [...headers];
}

/** The column says nothing of a retired document: no notice, no unreadable facts, no context. */
async function expectNotRetired(pane: Locator): Promise<void> {
  await expect(pane).not.toContainText("This document is retired.");
  await expect(pane).not.toContainText("This question's facts could not be read.");
  await expect(pane.locator("[data-inbox-retired-context]")).toHaveCount(0);
}

/** Closes each document socket the page opens as a server that failed would: abnormally, before
 *  it syncs anything; answers how many it has closed. */
async function failDocumentSockets(page: Page): Promise<() => number> {
  let closed = 0;
  await page.routeWebSocket(/\/ws\/doc\//u, async (socket) => {
    closed += 1;
    await socket.close({ code: 1011, reason: "The room failed." });
  });
  return () => closed;
}

for (const failure of [
  "document socket closes abnormally",
  "readiness read aborts",
  "document and header reads answer 500",
  "readiness refuses its room for another reason",
] as const) {
  // SLOW(>=2s): a live decision seeded and opened while its ${failure}.
  test(`a live decision whose ${failure} is not taken for a retired one, and takes the base's path`, async ({
    browser,
  }) => {
    const seeded = await seedDecision("generic-order");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const retiredHeaders = watchRetiredHeaders(page, seeded.artifactId);
      const closed =
        failure === "document socket closes abnormally" ? await failDocumentSockets(page) : () => 0;
      let readinessReads = 0;
      if (
        failure === "readiness read aborts" ||
        failure === "document and header reads answer 500"
      ) {
        await page.route(READINESS, (route) => {
          readinessReads += 1;
          return route.abort();
        });
      }
      if (failure === "document and header reads answer 500") {
        await page.route(`**/api/v1/artifacts/${seeded.artifactId}`, (route) =>
          route.request().method() === "GET"
            ? route.fulfill({ json: { code: "INTERNAL", error: "unavailable" }, status: 500 })
            : route.fallback()
        );
      }
      if (failure === "readiness refuses its room for another reason") {
        await page.route(READINESS, async (route) => {
          const response = await route.fetch();
          const readiness = await response.json();
          await route.fulfill({
            json: { ...readiness, admission: { code: "DOC_SCHEMA", state: "refused" } },
            response,
          });
        });
      }
      let documentReads = 0;
      page.on("request", (request) => {
        if (
          request.method() === "GET" &&
          new URL(request.url()).pathname === `/api/v1/artifacts/${seeded.artifactId}`
        ) {
          documentReads += 1;
        }
      });
      await holdReadMarks(page);
      await page.clock.install();
      await page.goto("/");
      await selectInboxRow(page, seeded.row);
      const pane = inboxPane(page);
      if (failure === "document socket closes abnormally") {
        await expect(
          earlyDecision(pane).getByRole("radio", { exact: true, name: "Ledger first" })
        ).toBeVisible();
        await expect
          .poll(closed, { message: "SETUP: the page tries the document's room" })
          .toBeGreaterThan(0);
        // Past the settle timer and the read grace, a refused room taken as retirement would replace
        // the form: on the page's timers of that span and in the frames after them.
        await page.clock.runFor(PAST_SETTLE_AND_GRACE_MS);
        await nextFrames(page);
        // Retirement is looked for before the form, so a close taken for it fails on the retired
        // notice it draws, not on the form that notice replaces.
        await expectNotRetired(pane);
        await expect(
          earlyDecision(pane).getByRole("radio", { exact: true, name: "Ledger first" })
        ).toBeVisible();
      } else if (failure === "document and header reads answer 500") {
        // The base's path for a document it cannot open: the question's own card, in no block.
        await expect(
          pane
            .locator(`[data-ask-card="${seeded.askId}"]`)
            .getByRole("radio", { exact: true, name: "Ledger first" })
        ).toBeVisible();
        await expect(pane.locator(`[data-dispatch-ask-block="${seeded.blockId}"]`)).toHaveCount(0);
        await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
      } else {
        await expect(
          pane
            .locator(`[data-dispatch-ask-block="${seeded.blockId}"]`)
            .getByRole("radio", { exact: true, name: "Ledger first" })
        ).toBeVisible();
        await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
      }
      if (failure === "readiness read aborts") {
        // The readiness read fails for good once it and its two retries have aborted
        // (`queryRetry`); only then does the column ask the document's present read whether it is
        // retired.
        await expect
          .poll(() => readinessReads, {
            message: "SETUP: the readiness read and its retries abort",
          })
          .toBeGreaterThanOrEqual(3);
        // That read comes on the page's timers, and a failure taken for retirement would draw from
        // its answer: each document read the page sent has answered, and the frames after it ran.
        await page.clock.runFor(500);
        await requestRoundTrip(page);
        await expect
          .poll(() => retiredHeaders().length, {
            message: "each document read the page sent answered",
          })
          .toBe(documentReads);
        await nextFrames(page);
      }
      await expectNotRetired(pane);
      const headers = retiredHeaders();
      expect(headers.length, "the document's own read answered").toBeGreaterThan(0);
      expect(headers.filter((header) => header !== undefined)).toEqual([]);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): a spec thread seeded and opened while its document's socket closes abnormally.
test("an anchored thread whose document socket closes abnormally is not taken for a retired document: it stands alone, neither fallen back nor marked retired", async ({
  browser,
}) => {
  const seeded = await seedSpecThread(["One hour, then it gives up."]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const closed = await failDocumentSockets(page);
    await page.clock.install();
    const pane = await openThread(page, seeded.root.id);
    await expect(earlyThread(pane, seeded.root.id)).toContainText("One hour, then it gives up.");
    await expect
      .poll(closed, { message: "SETUP: the page tries the document's room" })
      .toBeGreaterThan(0);
    // Past the settle timer and the read grace, a refused room taken as retirement would replace
    // the thread: on the page's timers of that span and in the frames after them.
    await page.clock.runFor(PAST_SETTLE_AND_GRACE_MS);
    await nextFrames(page);
    await expect(earlyThread(pane, seeded.root.id)).toContainText("One hour, then it gives up.");
    await expect(pane.locator("[data-inbox-pane-fallback]")).toHaveCount(0);
    await expectNotRetired(pane);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision seeded, its document edited live in another page that keeps typing until
// the document is retired, then opened.
test("a retired document's context shows the current text a live edit left unsettled, labels no older version current, and shows the question's current state", async ({
  browser,
}) => {
  const seeded = await seedRetainedDecision("unsettled-order");
  const words = "The current text holds a sentence no version stores.";
  const writer = await asUser(browser, "alice");
  const alice = await asUser(browser, "alice");
  try {
    const { page: editor } = await openDocumentPage(writer, seeded, DECISION_QUESTION);
    await placeCaret(
      editor,
      "after",
      "The current question and its eligible actions remain available."
    );
    await editor.keyboard.insertText(` ${words}`);
    // The room settles a settle delay after its last keystroke, and at once when its last page
    // leaves, so the writer keeps typing with its page open until the retirement has committed:
    // from then on no settlement writes a version of the document.
    let typing = true;
    const keystrokes = (async () => {
      while (typing) await editor.keyboard.type(".");
    })();
    await expect
      .poll(
        async () => {
          const text = await getArtifactText(seeded.artifactId);
          return text.unsettled === true && text.markdown.includes(words);
        },
        { message: "SETUP: the live room holds the edit, still unsettled" }
      )
      .toBe(true);
    const page = await alice.newPage();
    await retireDocument(page, seeded);
    typing = false;
    await keystrokes;
    await editor.close();
    const text = await getArtifactText(seeded.artifactId);
    expect(text.unsettled, "SETUP: the retired document's current text is unsettled").toBe(true);
    expect(text.markdown).toContain(words);
    const latest = (await getArtifact(seeded.artifactId)).versions?.at(-1)?.number;
    if (latest === undefined) throw new Error("the retired document has no stored version");
    expect(JSON.stringify(await getArtifactVersion(seeded.artifactId, latest))).not.toContain(
      words
    );
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    const pane = inboxPane(page);
    const placed = retiredContext(pane, seeded.blockId, seeded.askId);
    await expect(placed).toBeVisible();
    const context = pane.locator("[data-inbox-retired-context]");
    await expect(context).toContainText(words);
    await expect(context).not.toContainText(/\bversion \d+\b|\bcurrent version\b|\(current\)/i);
    expect((await getAsk(seeded.askId)).ask.state).toBe("open");
    await expect(placed.getByRole("radio", { exact: true, name: "Ledger first" })).toBeVisible();
  } finally {
    await writer.close();
    await alice.close();
  }
});

/** Answers the retired document's current text read (`/text*`) with its tree changed by
 *  `change`, which takes the tree's top-level nodes and the block entries beside them. */
async function changeCurrentText(
  page: Page,
  artifactId: string,
  change: (content: Record<string, unknown>[], blocks: Record<string, unknown>[]) => void
): Promise<void> {
  await page.route(`**/api/v1/artifacts/${artifactId}/text*`, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    const response = await route.fetch();
    const text = await response.json();
    change(text.markdown_tree?.content ?? [], text.blocks ?? []);
    await route.fulfill({ json: text, response });
  });
}

// SLOW(>=2s): a decision seeded and its document retired, its current text answered without its
// decision block.
test("a retired document's current text that holds no such question says so, keeping the early question, its options and its answer box, with no room", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "removed-order");
    const rooms = watchRooms(page);
    await changeCurrentText(page, seeded.artifactId, (content, blocks) => {
      const at = content.findIndex((node) => node.type === "ask");
      if (at < 0) throw new Error("the current text holds no decision block");
      content[at] = {
        content: [{ text: "The question was taken out.", type: "text" }],
        type: "paragraph",
      };
      if (blocks[at] !== undefined) blocks[at] = { ...blocks[at], id: "removed-question" };
    });
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    const pane = inboxPane(page);
    await expect(
      pane.getByText("The document's current text holds no such question.")
    ).toBeVisible();
    await expect(pane).toContainText("The question was taken out.");
    const early = earlyDecision(pane);
    await expect(early).toContainText("This document is retired.");
    await expect(early).toContainText(DECISION_QUESTION);
    await expect(early.getByRole("radio", { exact: true, name: "Ledger first" })).toBeVisible();
    await expect(early.locator("[data-ask-answer]")).toBeVisible();
    expect(rooms()).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision seeded and its document retired, its current text answered with a node
// this build's schema does not hold.
test("a retired document's current text that cannot be drawn says so and keeps the completed question", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const seeded = await seedRetiredDecision(page, "undrawable-order");
    const rooms = watchRooms(page);
    await changeCurrentText(page, seeded.artifactId, (content) => {
      const at = content.findIndex((node) => node.type === "paragraph");
      if (at < 0) throw new Error("the current text holds no paragraph");
      content[at] = { ...content[at], type: "no_such_node" };
    });
    await holdReadMarks(page);
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    const pane = inboxPane(page);
    await expect(pane.getByText("The document's current text could not be read.")).toBeVisible();
    const early = earlyDecision(pane);
    await expect(early).toContainText("This document is retired.");
    await expect(early).toContainText(DECISION_QUESTION);
    await expect(early.getByRole("radio", { exact: true, name: "Ledger first" })).toBeVisible();
    expect(rooms()).toEqual([]);
  } finally {
    await alice.close();
  }
});

/** The decision's question as another client edits it in its document. */
const EDITED_QUESTION = "Which service moves second?";

/** Resolves once the page's live socket delivers an event of `type`. Install it before the page
 *  loads: the page opens its live socket as it starts. */
function watchLiveEvent(page: Page, type: string): Promise<void> {
  const seen = Promise.withResolvers<void>();
  page.on("websocket", (socket) => {
    if (!new URL(socket.url()).pathname.startsWith("/ws/live")) return;
    socket.on("framereceived", ({ payload }) => {
      if (String(payload).includes(`"${type}"`)) seen.resolve();
    });
  });
  return seen.promise;
}

// SLOW(>=2s): two decisions of two documents seeded, the first pressed with its readiness held and
// left by keyboard for the second, the row next to it.
test("a decision left by keyboard while its readiness is held draws nothing, its read is cancelled, and the next decision opens its own room and sends the one mark, holding its own question and controls", async ({
  browser,
}) => {
  const first = await seedDecision("race-first");
  // A question row too, so the pane that holds the first's readiness read stays drawn and moves to
  // the next block's read, which is what cancels the first's. Its question is its own, so whatever
  // of the first it drew would show.
  const next = await seedRetainedDecision("race-next", {
    content: retainedContent(decisionLines("race-next", EDITED_QUESTION)),
    project: "RACENEXT",
  });
  const landing = await seedLanding();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const rooms = watchRooms(page);
    const firstReadiness = `**/api/v2/artifacts/${first.artifactId}/blocks/${first.blockId}/readiness*`;
    const releaseFirst = await holdGets(page, firstReadiness);
    const cancelled = watchCancelledReadiness(page, first);
    await enableOpenMarks(page);
    await holdReadMarks(page);
    await page.goto(`/?item=${encodeURIComponent(landing)}`);
    await expect(page.locator(`[data-inbox-row="${landing}"]`)).toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
    const marksOf = await watchMarks(page);
    const asked = page.waitForRequest(firstReadiness);
    await selectInboxRow(page, first.row);
    await asked;
    const nextFrom = await page.evaluate(() => performance.now());
    await keyTo(page, first.row, next.row);
    const pane = inboxPane(page);
    await expect(placedDecision(pane, next.blockId, next.askId)).toBeVisible();
    await expect
      .poll(cancelled, { message: "the first decision's readiness read is cancelled" })
      .toBe(true);
    releaseFirst();
    const mark = await onlyMark(() => marksOf(next.row, nextFrom));
    await expect(pane.locator(`[data-inbox-decision="${first.askId}"]`)).toHaveCount(0);
    await expect(pane).not.toContainText(DECISION_QUESTION);
    expect(rooms()).toEqual([next.artifactId]);
    expect(await marksOf(first.row)).toEqual([]);
    expect(mark.questions).toContain(EDITED_QUESTION);
    expect(mark.questions).not.toContain(DECISION_QUESTION);
    expect(mark.radios).toEqual(expect.arrayContaining(["Ledger first", "Mirrors first"]));
  } finally {
    await alice.close();
  }
});

for (const change of ["edits", "answers"] as const) {
  // SLOW(>=2s): a decision seeded, its readiness computed and held while another client ${change}
  // it, then the answer read after held a while longer.
  test(`a decision's readiness answer composed before another client ${change} its block draws nothing and sends no mark; the answer read after draws the newer facts and sends the one mark`, async ({
    browser,
  }) => {
    const seeded = await seedDecision(`stale-${change}`, change === "answers");
    const landing = await seedLanding();
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const reported = watchLiveEvent(
        page,
        change === "edits" ? "artifact.version" : "ask.answered"
      );
      const held = await holdComputedGets(
        page,
        `**/api/v2/artifacts/${seeded.artifactId}/blocks/${seeded.blockId}/readiness*`,
        true
      );
      await holdDocument(page, seeded.artifactId);
      const marks = await pressWithMarks(page, landing, seeded.row);
      await computedSnapshot(held);
      if (change === "edits") {
        await editArtifact(
          seeded.artifactId,
          { ops: [{ find: DECISION_QUESTION, op: "replace", with: EDITED_QUESTION }] },
          { as: "agent" }
        );
      } else {
        const { ask: current } = await getAsk(seeded.askId);
        await answerAsk(seeded.askId, {
          expected_answer_at: current.answer?.at,
          expected_edited_at: current.edited_at,
          selected: ["Mirrors first"],
          text: "Changed in another tab.",
        });
      }
      await reported;
      held.release();
      await computedSnapshot(held, 1);
      // The read after the change stays held a while, in which the stale answer would be drawn.
      await pause(500);
      const pane = inboxPane(page);
      await expect(earlyDecision(pane)).toHaveCount(0);
      expect(await marks(), "a mark sent for the stale answer").toEqual([]);

      held.releaseRefreshes();
      const early = earlyDecision(pane);
      if (change === "edits") {
        await expect(early).toContainText(EDITED_QUESTION);
        await expect(early.getByRole("radio", { exact: true, name: "Ledger first" })).toBeVisible();
      } else {
        await expect(early.locator("[data-ask-record]")).toContainText("Changed in another tab.");
      }
      const mark = await onlyMark(marks);
      if (change === "edits") {
        expect(mark.questions).toContain(EDITED_QUESTION);
        expect(mark.questions).not.toContain(DECISION_QUESTION);
      } else {
        expect(mark.records.join(" ")).toContain("Changed in another tab.");
      }
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): a decision seeded, a draft written in its early form, its block edited by another
// client, then its document let go.
test("a decision whose block is edited after its early form drew follows the newer question in its early and placed forms, keeping the reader's draft, focus and caret", async ({
  browser,
}) => {
  const seeded = await seedDecision("drawn-edited");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const reported = watchLiveEvent(page, "artifact.version");
    const { early, pane, release } = await openEarlyDecision(page, seeded);
    const box = pane.locator("[data-ask-answer]");
    await box.fill("Ledger first, the mirrors after.");
    await box.evaluate((field) => {
      if (!(field instanceof HTMLTextAreaElement)) throw new Error("the answer box is no textarea");
      field.setSelectionRange(2, 6, "backward");
    });
    await editArtifact(
      seeded.artifactId,
      { ops: [{ find: DECISION_QUESTION, op: "replace", with: EDITED_QUESTION }] },
      { as: "agent" }
    );
    await reported;
    await expect(early).toContainText(EDITED_QUESTION);
    await expect(box).toHaveValue("Ledger first, the mirrors after.");
    expect(await caretOf(box)).toEqual({ caret: [2, 6, "backward"], focused: true });

    release();
    await expect(placedDecision(pane, seeded.blockId, seeded.askId)).toBeVisible();
    await expect(pane.locator(`[data-dispatch-ask-block="${seeded.blockId}"]`)).toContainText(
      EDITED_QUESTION
    );
    await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
    await expect(box).toHaveValue("Ledger first, the mirrors after.");
    expect(await caretOf(box)).toEqual({ caret: [2, 6, "backward"], focused: true });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a decision seeded and opened with its readiness held until its document placed it
// and the reader drafted an answer in the placed card.
test("a decision whose readiness answers after its document placed it keeps its placed card and draws no early form", async ({
  browser,
}) => {
  const seeded = await seedDecision("late-readiness");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const sawEarly = await watchEarlyDecision(page);
    const releaseReadiness = await holdGets(page, READINESS);
    await holdReadMarks(page);
    await page.clock.install();
    await page.goto("/");
    await selectInboxRow(page, seeded.row);
    const pane = inboxPane(page);
    const card = pane.locator(`[data-dispatch-ask-block="${seeded.blockId}"] [data-ask-card]`);
    await card.getByRole("radio", { exact: true, name: "Ledger first" }).click();
    const box = card.locator("[data-ask-answer]");
    await box.fill("Ledger first, the mirrors after.");
    await box.evaluate((field) => {
      if (!(field instanceof HTMLTextAreaElement)) throw new Error("the answer box is no textarea");
      field.setSelectionRange(2, 6, "backward");
    });
    const answered = page.waitForResponse(READINESS);
    releaseReadiness();
    await (await answered).finished();
    // A form the late answer drew, or a card it put in place of the placed one, would stand on the
    // page's timers after it and in the frames after them.
    await page.clock.runFor(500);
    await nextFrames(page);
    await expect(card.getByRole("radio", { exact: true, name: "Ledger first" })).toBeChecked();
    await expect(box).toHaveValue("Ledger first, the mirrors after.");
    expect(await caretOf(box)).toEqual({ caret: [2, 6, "backward"], focused: true });
    await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
    expect(await sawEarly()).toBe(false);
  } finally {
    await alice.close();
  }
});

/** Where the far decision's question stands under the top of the column's scroller, in pixels:
 *  the early form's question, or the placed block's own. */
function farQuestionOffset(page: Page): Promise<number> {
  return paneScroller(page).evaluate((scroller) => {
    const question = [
      ...scroller.querySelectorAll("[data-ask-question], [data-proof-block-content] > p"),
    ].find(
      (node) =>
        node.checkVisibility() &&
        (node.textContent ?? "").replace(/\s+/g, " ").trim() === "Which reading ships second?"
    );
    if (question === undefined) throw new Error("the far decision's question is not drawn");
    return question.getBoundingClientRect().top - scroller.getBoundingClientRect().top;
  });
}

for (const answered of [false, true]) {
  // SLOW(>=2s): two decisions of one section seeded, the far one opened from its
  // ${answered ? "Reply" : "question"} row with its document held while the reader acts.
  test(`a far decision's ${answered ? "Reply" : "question"} row keeps its question where it stood, the reader's draft and caret, after they wheel, type and select before placement, with no scroll of the placement's own`, async ({
    browser,
  }) => {
    const seeded = await seedFarDecision();
    if (answered) {
      await answerAsk(seeded.far, { expected_edited_at: null, selected: ["Ledger first"] });
      await createComment(
        seeded.issueKey,
        { ask_id: seeded.far, body: "Ledger first, I think." },
        asSession()
      );
    }
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      // Chrome reveals a focused box's caret, and a column cut short at the early form's foot
      // defers that reveal until the document draws below it, which is the reader's scroll, not
      // the placement's. A window that holds the whole early form lets the reveal land first.
      await page.setViewportSize({ height: 1000, width: 1280 });
      const release = await holdDocument(page, seeded.artifactId);
      await holdReadMarks(page);
      await page.goto("/");
      await selectInboxRow(page, answered ? replyRowId(seeded.far) : seeded.far);
      const pane = inboxPane(page);
      const early = earlyDecision(pane);
      await expect(early).toContainText("Which reading ships second?");
      await expect
        .poll(() => inColumn(early.locator(":is([data-ask-card], [data-ask-record])").first()))
        .toBe(true);
      await paneScroller(page).hover();
      await page.mouse.wheel(0, 40);
      if (answered) await early.getByRole("button", { exact: true, name: "Write a reply" }).click();
      // The far decision's own footer, which placement moves into its block: once placed, the
      // near decision's card draws an answer box of its own.
      const footer = pane.locator(`[data-inbox-decision-footer="${seeded.far}"]`);
      const field = answered
        ? footer.getByRole("textbox", { exact: true, name: "Reply" })
        : footer.locator("[data-ask-answer]");
      await field.fill("Ledger first, the mirrors after.");
      await field.evaluate((box) => {
        if (!(box instanceof HTMLTextAreaElement)) throw new Error("the box is no textarea");
        box.setSelectionRange(2, 6, "backward");
      });
      await expect
        .poll(() => inColumn(field), { message: "SETUP: the box holding the caret stands in view" })
        .toBe(true);
      const before = await farQuestionOffset(page);
      const scrolls = await recordScroll(page);

      release();
      await expect(placedDecision(pane, "far-order", seeded.far)).toBeVisible();
      await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
      await expect
        .poll(async () => Math.abs((await farQuestionOffset(page)) - before))
        .toBeLessThan(1);
      expect((await scrolls()).length).toBeLessThanOrEqual(2);
      await expect(field).toHaveValue("Ledger first, the mirrors after.");
      expect(await caretOf(field)).toEqual({ caret: [2, 6, "backward"], focused: true });
    } finally {
      await alice.close();
    }
  });
}

// The clock stands paused, so the settle timer cannot fire, but TanStack hands a read's answer over
// on a zero timer: each step moves the clock 1 ms so that timer fires.
// SLOW(>=2s): a decision seeded and pressed from its question row with the page's clock paused.
test("a decision's readiness is read and its early form drawn before the paused settle timer could fire, and before its document is read", async ({
  browser,
}) => {
  const seeded = await seedDecision("unsettled-press");
  const landing = await seedLanding();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const documentReads: string[] = [];
    const readinessReads: string[] = [];
    page.on("request", (request: Request) => {
      if (request.method() !== "GET") return;
      const path = new URL(request.url()).pathname;
      if (path === `/api/v1/artifacts/${seeded.artifactId}`) documentReads.push(path);
      if (path.endsWith(`/blocks/${seeded.blockId}/readiness`)) readinessReads.push(path);
    });
    await page.clock.install();
    await holdReadMarks(page);
    await page.goto(`/?item=${encodeURIComponent(landing)}`);
    await expect(page.locator(`[data-inbox-row="${landing}"]`)).toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
    await page.clock.pauseAt(Date.now() + 60_000);
    await selectInboxRow(page, seeded.row);
    const pane = inboxPane(page);
    let stepped = 0;
    await expect
      .poll(async () => {
        await page.clock.runFor(1);
        stepped += 1;
        return earlyDecision(pane)
          .getByRole("radio", { exact: true, name: "Ledger first" })
          .count();
      })
      .toBe(1);
    expect(stepped, "paused milliseconds stepped before the early form drew").toBeLessThan(200);
    expect(readinessReads.length).toBeGreaterThan(0);
    expect(documentReads).toEqual([]);
  } finally {
    await alice.close();
  }
});

/** Deletes decision block `blockId` from the document `page`'s editor holds, as a person does: a
 *  selection from the end of the text before the block to the end of its last option, then
 *  Backspace. An agent's write may not remove an open decision's block (`INVALID_ASK_BLOCK`); a
 *  person's edit in the editor may. */
async function deleteDecisionBlock(page: Page, blockId: string): Promise<void> {
  const editor = documentEditor(page);
  await editor.focus();
  await editor.evaluate((root, id) => {
    const block = root.querySelector(`[data-dispatch-ask-block="${CSS.escape(id)}"]`);
    if (block === null) throw new Error(`the editor holds no block ${id}`);
    const editable: Text[] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      if (node instanceof Text && node.parentElement?.isContentEditable === true) {
        editable.push(node);
      }
    }
    const before = editable
      .filter(
        (node) =>
          !block.contains(node) &&
          (node.compareDocumentPosition(block) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
      )
      .at(-1);
    const last = editable.filter((node) => block.contains(node)).at(-1);
    if (before === undefined || last === undefined) {
      throw new Error(`block ${id} has no text before it or none of its own`);
    }
    const range = document.createRange();
    range.setStart(before, before.length);
    range.setEnd(last, last.length);
    const selection = window.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
  }, blockId);
  await page.keyboard.press("Backspace");
}

// Ruling Q2's case: the drawn document lacks the block the readiness served, the case the base
// draws as the document with no card. The block is deleted after its early form drew, with the
// Inbox's own refresh held so the row stays where the reader has it.
// SLOW(>=2s): a decision seeded and drawn early, its block deleted in the spec's editor, then its
// document let go.
test("a decision whose drawn document lacks the block its readiness served shows the document with no card, as the base does, and its early form does not stay", async ({
  browser,
}) => {
  const seeded = await seedDecision("missing-order");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdComputedGets(page, "**/api/v1/inbox", true, true);
    const { pane, release } = await openEarlyDecision(page, seeded);
    const editor = await alice.newPage();
    await openSpec(editor, seeded.issueKey, DECISION_QUESTION);
    await deleteDecisionBlock(editor, seeded.blockId);
    await expect
      .poll(async () => (await getArtifactText(seeded.artifactId)).markdown, {
        message: "SETUP: the person's edit removes the decision block from the stored text",
      })
      .not.toContain(`#${seeded.blockId}`);
    await editor.close();

    release();
    await expect(pane.locator('[data-document-drawn="true"]')).toBeVisible();
    await expect(pane).toContainText("The ledger and the mirrors move in turn.");
    await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
    await expect(pane.locator(":is([data-ask-card], [data-ask-record])")).toHaveCount(0);
    await expect(pane.locator("[data-inbox-pane-fallback]")).toHaveCount(0);
    await expect(pane.getByRole("radio")).toHaveCount(0);
    await expect(page.locator(`[data-inbox-row="${seeded.row}"]`)).toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
  } finally {
    await alice.close();
  }
});

/** A thread of unread session replies alice's Inbox lists, as one kind of item: where it is placed,
 *  the read held until the test lets it go, and its newest reply. */
interface ReadTarget {
  readonly hold: string;
  readonly newest: { readonly created_at: string; readonly id: string };
  readonly placed: (pane: Locator) => Locator;
  readonly thread: string;
}

/** Seeds `kind` with three unread replies of the session's, long enough with `long` that the
 *  newest stands below the column's foot once placed, and short enough without it that every
 *  reply stands in view. A decision opened from its Reply row is `answered`: an open one waits on
 *  her and has no Reply row, and alice's answer, with the session's replies under it, makes one. */
async function seedReadTarget(
  page: Page,
  kind: "spec-comment" | "decision" | "retired-decision",
  long: boolean,
  answered: boolean
): Promise<ReadTarget> {
  const bodies = Array.from({ length: 3 }, (_, index) =>
    long ? longReply(index + 1) : `Reply ${index + 1} about the order.`
  );
  if (kind === "spec-comment") {
    const seeded = await seedSpecThread(bodies);
    const newest = seeded.answers.at(-1);
    if (newest === undefined) throw new Error("the thread has no reply");
    return {
      hold: `**/api/v1/artifacts/${seeded.artifactId}`,
      newest,
      placed: (pane) => placedThread(pane, seeded.blockId, seeded.root.id),
      thread: seeded.root.id,
    };
  }
  const retained =
    kind === "retired-decision"
      ? await seedRetainedDecision("read-retired", { answered })
      : undefined;
  const seeded = retained ?? (await seedDecision(`read-${kind}`, answered));
  const replies = [];
  for (const body of bodies) {
    replies.push(await createComment(seeded.issueKey, { ask_id: seeded.askId, body }, asSession()));
  }
  const newest = replies.at(-1);
  if (newest === undefined) throw new Error("the decision has no reply");
  if (retained !== undefined) await retireDocument(page, retained);
  return {
    hold:
      kind === "retired-decision"
        ? `**/api/v1/artifacts/${seeded.artifactId}/text*`
        : `**/api/v1/artifacts/${seeded.artifactId}`,
    newest,
    placed: (pane) =>
      kind === "retired-decision"
        ? retiredContext(pane, seeded.blockId, seeded.askId)
        : placedDecision(pane, seeded.blockId, seeded.askId),
    thread: seeded.askId,
  };
}

for (const [kind, row] of [
  ["spec-comment", "Reply"],
  ["decision", "question"],
  ["decision", "Reply"],
  ["retired-decision", "question"],
  ["retired-decision", "Reply"],
] as const) {
  for (const placement of ["keeps the newest reply in view", "moves it below the fold"] as const) {
    // SLOW(>=2s): ${kind} seeded with unread replies and opened from its ${row} row with its pane
    // hidden, shown, hidden and shown again around the base's 1,000 ms dwell.
    test(`${kind} from its ${row} row is marked read only once its newest reply stands visible a whole dwell, through a placement mid-dwell that ${placement}`, async ({
      browser,
    }) => {
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const below = placement === "moves it below the fold";
        const target = await seedReadTarget(page, kind, below, row === "Reply");
        // An open decision waits on its reader, so the server lists it in her Waiting on you and
        // never in her unread replies (`myRepliesOwner` in `api/replies.go`), the one set a read
        // mark watches (`useMarkThreadRead`): the base sends it no mark at all.
        const marksNothing = row === "question";
        if (!below && kind !== "spec-comment") {
          // A decision's card under its section heading holds its question, its options and its
          // thread, which a 720 px window cuts at its foot: a taller one shows the whole card.
          await page.setViewportSize({ height: 1000, width: 1280 });
        }
        const landing = await seedLanding();
        const newest = `:is([data-inbox-thread-turn="${target.newest.id}"], [data-inbox-ask-reply="${target.newest.id}"])`;
        await page.addInitScript(() => {
          document.addEventListener("DOMContentLoaded", () => {
            const style = document.createElement("style");
            style.id = "place-unseen";
            style.textContent = "#inbox-pane { display: none !important; }";
            document.head.append(style);
          });
        });
        // From the page's first script on, whether the newest reply stands three quarters in the
        // column, by frames, early stage included: the dwell counts from the first such frame.
        await page.addInitScript((selector) => {
          const exposure: { longest: number; shown: boolean; since: number | null } = {
            longest: 0,
            shown: false,
            since: null,
          };
          Reflect.set(window, "__newestExposure", exposure);
          const read = () => {
            const column = document
              .querySelector("[data-inbox-pane-scroller]")
              ?.getBoundingClientRect();
            const reply = document.querySelector(selector)?.getBoundingClientRect();
            const now = performance.now();
            const share =
              column === undefined || reply === undefined || reply.height <= 0
                ? 0
                : (Math.min(reply.bottom, column.bottom) - Math.max(reply.top, column.top)) /
                  reply.height;
            exposure.shown = share >= 0.75;
            if (exposure.shown) {
              exposure.since ??= now;
              exposure.longest = Math.max(exposure.longest, now - exposure.since);
            } else {
              exposure.since = null;
            }
            requestAnimationFrame(read);
          };
          requestAnimationFrame(read);
        }, newest);
        const exposure = () =>
          page.evaluate((): { longest: number; shown: boolean } =>
            Reflect.get(window, "__newestExposure")
          );
        // The dwell is a page timer (`DWELL_MS`), so the page's own clock spends it, installed
        // before the first load. That clock runs at the wall clock's pace between the jumps this
        // row makes, so the page's time is the wall clock's plus every jump spent so far.
        let spent = 0;
        const pageTime = () => Date.now() + spent;
        const spend = async (ms: number) => {
          spent += ms;
          await page.clock.runFor(ms);
          await requestRoundTrip(page);
        };
        const marks: { at: number; readThrough: unknown }[] = [];
        page.on("request", (request: Request) => {
          if (
            request.method() === "PUT" &&
            new URL(request.url()).pathname === `/api/v1/me/threads/${target.thread}/read`
          ) {
            const mark: unknown = request.postDataJSON();
            marks.push({
              at: pageTime(),
              readThrough:
                mark !== null && typeof mark === "object" && "read_through" in mark
                  ? mark.read_through
                  : mark,
            });
          }
        });
        const release = await holdGets(page, target.hold);
        await page.clock.install();
        await page.goto(`/?item=${encodeURIComponent(landing)}`);
        await expect(page.locator(`[data-inbox-row="${landing}"]`)).toHaveAttribute(
          "data-inbox-selected",
          "true"
        );
        const expose = (visible: boolean) =>
          page.evaluate((visible) => {
            const style = document.querySelector<HTMLStyleElement>("#place-unseen");
            if (style === null) throw new Error("the hidden-pane style was not installed");
            style.disabled = visible;
          }, visible);
        await selectInboxRow(page, row === "question" ? target.thread : replyRowId(target.thread));
        const pane = inboxPane(page);
        await expect(pane.locator(newest)).toBeAttached();
        // A mount alone sends no mark: one dwell and 150 ms more would have sent it.
        await spend(DWELL_MS + 150);
        expect(marks, "a mark of the hidden, mounted stage").toEqual([]);
        // Each time the reply is shown, the observer reports it at the browser's next rendering,
        // which the page's two frames at the wall clock's pace leave room for, so its dwell has
        // begun before the jump.
        await expose(true);
        await nextFrames(page);
        // Shown for a third of the dwell only, which must send no mark.
        await spend(Math.floor(DWELL_MS / 3));
        await expose(false);
        expect(marks, "a mark of a third of the dwell").toEqual([]);
        // Hidden again for a whole dwell and more, in which hidden content must send no mark.
        await spend(DWELL_MS + 150);
        expect(marks, "a mark of hidden content").toEqual([]);

        const shownAt = pageTime();
        await expose(true);
        if (!below && kind === "spec-comment") {
          // The reader wheels before the placement lands, so what keeps the newest reply where
          // they read it is the placement's hold on their turn, not its section's scroll.
          await paneScroller(page).hover();
          await page.mouse.wheel(0, 40);
        }
        // Half a dwell shown before the placement lands, which the mark's dwell must not count short.
        await nextFrames(page);
        await spend(Math.floor(DWELL_MS / 2));
        release();
        await expect(target.placed(pane)).toBeVisible();
        await nextFrames(page);
        expect((await exposure()).shown, "SETUP: where the placement leaves the newest reply").toBe(
          !below
        );
        if (marksNothing) {
          // Two dwells shown, in which no mark may come.
          await spend(2 * DWELL_MS);
          await pane.locator(newest).scrollIntoViewIfNeeded();
          await nextFrames(page);
          // A dwell and 150 ms with the newest reply scrolled to, in which no mark may come either.
          await spend(DWELL_MS + 150);
          expect(marks, "a mark of a decision that waits on its reader").toEqual([]);
        } else if (!below) {
          await expect.poll(() => marks.length, { timeout: 10_000 }).toBe(1);
          expect(marks[0].at - shownAt).toBeGreaterThanOrEqual(DWELL_MS);
          expect(marks[0].readThrough).toBe(target.newest.created_at);
          // Two dwells more, in which the same reading must send no second mark.
          await spend(2 * DWELL_MS);
          expect(marks, "a second mark of the same reading").toHaveLength(1);
        } else {
          // Two dwells, in which a reply below the fold must send no mark.
          await spend(2 * DWELL_MS);
          expect(marks, "a mark of a reply below the fold").toEqual([]);
          expect((await exposure()).longest).toBeLessThan(DWELL_MS);
          const scrolledAt = pageTime();
          await pane.locator(newest).scrollIntoViewIfNeeded();
          await expect.poll(() => marks.length, { timeout: 10_000 }).toBe(1);
          expect(marks[0].at - scrolledAt).toBeGreaterThanOrEqual(DWELL_MS);
          expect(marks[0].readThrough).toBe(target.newest.created_at);
        }
      } finally {
        await alice.close();
      }
    });
  }
}
