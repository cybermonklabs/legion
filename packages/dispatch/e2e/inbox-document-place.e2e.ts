/** @stack real the thread is the server's comment thread, the document opens the server's live
 *  room, and a reply is a write the server answers or refuses */
import {
  createArtifactComment,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  markThreadRead,
} from "./api";
import { inboxPane, paneScroller } from "./inbox-pane";
import { asSession, holdReadMarks, replyRowId } from "./inbox-threads";
import { refusePosts, WRITE_REFUSED_TEXT } from "./sends";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * The Inbox's reading column over a comment thread anchored in a document (LINUX-3826, spec R4):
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
  const issue = await createIssue({ project: "PLACE", spec: documentContent, title: "Mirror replay" });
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

/** Holds the document's own read until the returned call, so the column draws the thread before
 *  its document is read. */
async function holdDocument(page: Page, artifactId: string): Promise<() => void> {
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  await page.route(`**/api/v1/artifacts/${artifactId}`, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    await held;
    return route.fallback();
  });
  return release;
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
  const row = page.locator(`[data-inbox-row="${replyRowId(threadId)}"]`);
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
    await expect(pane.locator("[data-inbox-pane-early] [data-inbox-thread-quote]")).toHaveText(
      ANCHOR_QUOTE
    );
    await expect(pane.locator("[data-dispatch-thread-anchor]")).toHaveCount(0);
    expect(rooms()).toEqual([]);

    release();
    await expect(placedThread(pane, seeded.blockId, seeded.root.id)).toBeVisible();
    await expect(pane.locator("[data-inbox-pane-early]")).toHaveCount(0);
    await expect(pane.locator("[data-inbox-pane-fallback]")).toHaveCount(0);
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
    await expect.poll(async () => Math.abs((await turnOffset(page, readTurn)) - before)).toBeLessThan(1);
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
    await expect.poll(async () => Math.round(await turnOffset(page, firstUnread))).toBeLessThan(-60);
    const before = await turnOffset(page, firstUnread);
    const scrolls = await recordScroll(page);

    release();
    await expect(placedThread(pane, seeded.blockId, seeded.root.id)).toBeVisible();
    await expect
      .poll(async () => Math.abs((await turnOffset(page, firstUnread)) - before))
      .toBeLessThan(1);
    const heading = pane.getByRole("heading", { name: SECTION_HEADING });
    const headingTop = await heading.evaluate((node) => node.getBoundingClientRect().top);
    const columnTop = await paneScroller(page).evaluate(
      (node) => node.getBoundingClientRect().top
    );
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
test("holding j over the threads of five documents draws each and opens one room, for the row the selection stops on", async ({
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
    await page.clock.pauseAt(Date.now() + 60_000);
    await selectThread(page, order[0] ?? "");
    const pane = inboxPane(page);
    for (const [index, threadId] of order.entries()) {
      if (index > 0) {
        await page.keyboard.press("j");
        await expect(
          page.locator(`[data-inbox-row="${replyRowId(threadId)}"]`)
        ).toHaveAttribute("data-inbox-selected", "true");
      }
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
    expect(rooms()).toEqual([]);
    await page.clock.resume();
    const last = order.at(-1) ?? "";
    await expect(pane.locator(`[data-inbox-placed="${last}"]`)).toBeVisible();
    expect(rooms()).toEqual([byThread.get(last)]);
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
  await createComment(seeded.issueKey, { body: "It has been so far.", reply_to: second.id }, asSession());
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
