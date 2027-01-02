/** @stack real opens the document's live room; the reply is delivered and re-read; the session's
 *  turn comes from the relay */
import { exchangeDelivery } from "../web/src/features/agents/exchange-delivery";
import { compareTimestamps } from "../web/src/lib/timestamps";
import { setLiveSessions } from "./agents";
import {
  acceptAgentDelivery,
  createAgentMessage,
  createArtifactComment,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  createProjectDocument,
  listAgentMessages,
  listAgents,
  listArtifactComments,
  listComments,
  listIssueMessages,
  listMyReplies,
  markThreadRead,
  putAgentState,
  replyToMessageDelivery,
} from "./api";
import { readsDocument } from "./document-reads";
import { drawer } from "./inbox-drawer";
import { inboxPane, openFootConversation, selectRow as openRow, readingView } from "./inbox-pane";
import { inboxAt, restingColumn } from "./inbox-pane-scroll";
import { seedOpenPage } from "./inbox-reading-pane";
import {
  agentRowId,
  asSession,
  holdReadMarks,
  replyRowId,
  seedAgentThread,
  sessionActor,
  THREAD_SESSION,
} from "./inbox-threads";
import { openInboxDrawer } from "./pick-writes";
import { expectClearPresses } from "./press-areas";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

async function selectRow(page: Page, id: string): Promise<Locator> {
  const row = page.locator(`[data-inbox-row="${id}"]`);
  await expect(row).toBeVisible();
  await row.locator("time").first().click();
  await page.mouse.move(0, 0);
  await expect(row).toHaveAttribute("data-inbox-selected", "true");
  return row;
}

async function listedThread(id: string) {
  const { rows } = await listMyReplies({ kind: ["reply", "agent"], state: "inbox" });
  return (rows ?? []).find((listed) => listed.thread_id === id);
}

async function expectKeptRead(page: Page, id: string, rowId: string): Promise<void> {
  await expect
    .poll(async () => (await listedThread(id))?.unread, { message: `alice's row of ${rowId}` })
    .toBe(false);
  const row = page.locator(`[data-inbox-row="${rowId}"]`);
  await expect(row).toHaveAttribute("data-inbox-selected", "true");
  await expect(row.getByRole("img", { exact: true, name: "Unread" })).toHaveCount(0);
}

const SECTION_HEADING = "Replay window";
const ANCHORED_LINE = "The mirror replays the ledger on a cold start, window by window.";
const ANCHOR_QUOTE = "replays the ledger";
const RUNBOOK_NOTES = Array.from({ length: 30 }, (_, index) => [
  `Runbook note ${index + 1}: the ledger and the mirror each keep a clock of their own.`,
  "",
]).flat();
const WINDOW_NOTES = Array.from({ length: 20 }, (_, index) => [
  `Window note ${index + 1}: the replay budget is three attempts per lease.`,
  "",
]).flat();
const documentContent = [
  "# Mirror runbook",
  "",
  ...RUNBOOK_NOTES,
  `## ${SECTION_HEADING}`,
  "",
  ANCHORED_LINE,
  "",
  ...WINDOW_NOTES,
].join("\n");
const ANCHORED_REPLY = "One hour, then replay gives up.";
const RICH_ROOT =
  "How far back does a cold start replay?\n\nThe `rewind` job.\n\nIt tries:\n\n- once a minute\n- three times";

async function seedAnchoredThread(
  content = documentContent,
  rootBody = "How far back does a cold start replay?"
) {
  await createProject({ key: "CORE", name: "Core" });
  const document = await createProjectDocument("CORE", {
    content,
    name: "mirror-runbook.md",
  });
  const root = await createArtifactComment(document.artifact.id, {
    anchor: { artifact: document.artifact.slug, quote: ANCHOR_QUOTE },
    body: rootBody,
  });
  expect(root.anchor).not.toBeNull();
  const blockId = root.anchor?.block_id;
  const markId = root.anchor?.mark_id;
  expect(blockId).toBeTruthy();
  await createArtifactComment(
    document.artifact.id,
    {
      body: "One hour, then `replay` gives up.\n\nIt tries:\n\n- once a minute\n- three times",
      reply_to: root.id,
    },
    asSession()
  );
  return { artifactId: document.artifact.id, blockId, markId, root };
}

test("the pane opens an anchored thread's document at its section, quote lit, thread under its block", async ({
  browser,
}) => {
  const { blockId, markId, root } = await seedAnchoredThread(documentContent, RICH_ROOT);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    await selectRow(page, replyRowId(root.id));

    const pane = inboxPane(page);
    const anchored = pane.locator(`[data-dispatch-thread-anchor="${blockId}"]`);
    await expect(anchored).toBeVisible();
    await expect(pane.locator(`[data-id="${markId}"] .dispatch-mark-active`)).toHaveCount(1);
    await expect(anchored.locator("[data-inbox-thread-body]")).toBeVisible();
    expect(
      await anchored.evaluate((frame, id) => {
        const slot = frame.querySelector(`[data-dispatch-thread-slot="${id}"]`);
        const block = frame.querySelector(`[data-block-id="${id}"]`);
        return slot !== null && block !== null && slot.previousElementSibling === block;
      }, blockId)
    ).toBe(true);

    const placement = () =>
      pane.evaluate(
        (node, { heading, id }: { heading: string; id: string }) => {
          let scroller = node;
          for (const candidate of node.querySelectorAll<HTMLElement>("*")) {
            const overflow = window.getComputedStyle(candidate).overflowY;
            if (
              (overflow === "auto" || overflow === "scroll") &&
              candidate.scrollHeight > candidate.clientHeight
            ) {
              scroller = candidate;
              break;
            }
          }
          const blocks = [...node.querySelectorAll<HTMLElement>("[data-block-id]")];
          const section = blocks.find((block) => (block.textContent ?? "").trim() === heading);
          const at = blocks.findIndex((block) => block.dataset.blockId === id);
          const anchoredBlock = node.querySelector<HTMLElement>("[data-dispatch-thread-anchor]");
          const headLine = node.querySelector<HTMLElement>("[data-pane-head-line]");
          const box = scroller.getBoundingClientRect();
          const underHead = box.top + (headLine?.getBoundingClientRect().height ?? 0);
          return {
            anchored: anchoredBlock?.getBoundingClientRect().top ?? null,
            bottom: box.bottom,
            scrollTop: scroller.scrollTop,
            section: section?.getBoundingClientRect().top ?? null,
            tags: blocks.slice(Math.max(0, at - 2), at + 1).map((block) => block.tagName),
            where: `${at}/${blocks.length}`,
            top: underHead,
          };
        },
        { heading: SECTION_HEADING, id: blockId ?? "" }
      );
    await expect
      .poll(async () => {
        const seen = await placement();
        const delta = seen.section === null ? null : Math.round(Math.abs(seen.section - seen.top));
        return `${delta} (scrollTop ${Math.round(seen.scrollTop)}, block ${seen.where}, before ${seen.tags.join(",")})`;
      })
      .toMatch(/^[0-8] /);
    const settled = await placement();
    expect(settled.anchored ?? 0).toBeGreaterThanOrEqual(settled.top);
    expect(settled.anchored ?? 0).toBeLessThan(settled.bottom);

    const firstComment = anchored.locator("[data-inbox-thread-turn]").first();
    for (const [part, space] of [
      [firstComment.locator("p").first(), "12px"],
      [firstComment.getByText("It tries:", { exact: true }), "14px"],
      [firstComment.getByRole("list"), "14px"],
      [firstComment.getByRole("listitem").first(), "3.5px"],
    ] as const) {
      await expect(part).toBeVisible();
      await expect(part).toHaveCSS("margin-bottom", space);
    }
    const code = firstComment.getByText("rewind", { exact: true });
    await expect(code).toHaveCSS("font-size", "12.6px");
    await expect(code).toHaveCSS("line-height", "20.16px");

    await openFootConversation(pane);
    await expect(pane.locator("[data-foot-replies] [data-inbox-thread-turn]").last()).toContainText(
      ANCHORED_REPLY
    );
  } finally {
    await alice.close();
  }
});

const LONG_SECTION = [
  "# Mirror runbook",
  "",
  `## ${SECTION_HEADING}`,
  "",
  ...Array.from({ length: 60 }, (_, index) => [
    `Window note ${index + 1}: the replay budget is three attempts per lease.`,
    "",
  ]).flat(),
  ANCHORED_LINE,
  "",
  ...RUNBOOK_NOTES,
].join("\n");

for (const { height, width } of [
  { height: 900, width: 1440 },
  { height: 844, width: 390 },
]) {
  // SLOW(>=2s): a document with a long section and a comment with a reply is seeded, then opened.
  test(`at ${width} px a comment on words far down a long section opens with the comment in sight and its quoted words right above it`, async ({
    browser,
  }) => {
    const { blockId, markId, root } = await seedAnchoredThread(LONG_SECTION);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height, width });
      await holdReadMarks(page);
      await page.goto("/");
      await openRow(page, replyRowId(root.id));
      const column = (width >= 1024 ? inboxPane(page) : readingView(page)).getByTestId(
        "inbox-pane-scroller"
      );
      await expect(
        column
          .locator(`[data-dispatch-thread-anchor="${blockId}"] [data-inbox-thread-turn]`)
          .first()
      ).toContainText("How far back does a cold start replay?");
      await expect
        .poll(() =>
          column.evaluate(
            (scroller, { block, mark }) => {
              const box = scroller.getBoundingClientRect();
              const head = scroller.querySelector("[data-pane-head-line]");
              const top = Math.max(box.top, head?.getBoundingClientRect().bottom ?? box.top);
              const turn = scroller.querySelector(
                `[data-dispatch-thread-anchor="${block}"] [data-inbox-thread-turn]`
              );
              const words = [...scroller.querySelectorAll(`[data-id="${mark}"]`)].map((span) =>
                span.getBoundingClientRect()
              );
              if (turn === null || words.length === 0) return "the comment or its words not drawn";
              const comment = turn.getBoundingClientRect();
              const wordsTop = Math.min(...words.map((line) => line.top));
              const wordsBottom = Math.max(...words.map((line) => line.bottom));
              return [
                comment.top >= top - 1 && comment.bottom <= box.bottom + 1
                  ? "the comment in sight"
                  : `the comment from ${Math.round(comment.top - top)} px under the top to ${Math.round(comment.bottom - box.bottom)} px past the bottom`,
                wordsTop >= top - 1 && wordsBottom <= comment.top + 1
                  ? "its quoted words above it in sight"
                  : `its quoted words ${Math.round(wordsTop - top)} px under the top, the comment ${Math.round(comment.top - top)} px`,
              ].join(", ");
            },
            { block: blockId ?? "", mark: markId ?? "" }
          )
        )
        .toBe("the comment in sight, its quoted words above it in sight");
    } finally {
      await alice.close();
    }
  });
}

const DIAGRAM_STEP = "Ledger --> Mirror";

// SLOW(>=2s): a document that draws a diagram is opened at two comments, from two pages each.
test("a document opened at a comment draws its diagram and shows the comment's words, in the Inbox and on an issue's Threads tab @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: [
      "# Mirror runbook",
      "",
      "```mermaid",
      "graph TD",
      `  ${DIAGRAM_STEP}`,
      "```",
      "",
      `## ${SECTION_HEADING}`,
      "",
      ANCHORED_LINE,
      "",
      ...WINDOW_NOTES,
    ].join("\n"),
    title: "Mirror cold start",
  });
  const roots = [];
  for (const quote of [ANCHOR_QUOTE, DIAGRAM_STEP]) {
    const root = await createComment(issue.key, {
      anchor: { artifact: "spec", quote },
      body: `Does "${quote}" hold?`,
    });
    await createComment(issue.key, { body: ANCHORED_REPLY, reply_to: root.id }, asSession());
    roots.push(root);
  }

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    for (const { anchor, body, id } of roots) {
      for (const address of [
        inboxAt(replyRowId(id)),
        `/issues/${issue.key}/threads/${id}?threads=1`,
      ]) {
        await page.goto(address);
        const pane = inboxPane(page);
        await expect(
          pane.getByRole("img", { exact: true, name: "Rendered Mermaid diagram" })
        ).toBeVisible();
        const block = pane.locator(
          `[data-dispatch-thread-anchor="${anchor?.block_id}"] > [data-block-id="${anchor?.block_id}"]`
        );
        await expect(block).toBeVisible();
        await expect(
          block.locator("xpath=following-sibling::*[1]").locator("[data-inbox-thread-body]")
        ).toContainText(body);
        await expect(pane.locator("[data-held-foot]")).toContainText(ANCHORED_REPLY);
        await restingColumn(page);
        await expect(
          pane.locator(`[data-id="${anchor?.mark_id}"] .dispatch-mark-active`).first()
        ).toBeInViewport();
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a document that draws a diagram is opened at two comments of its source, one after the other.
test("choosing another comment on the source of a diagram opens the source the reader closed @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const quotes = ["Ledger", "Mirror"];
  const issue = await createIssue({
    project: "CORE",
    spec: `# Runbook\n\n\`\`\`mermaid\ngraph TD\n  ${DIAGRAM_STEP}\n\`\`\``,
    title: "Mirror cold start",
  });
  const roots = [];
  for (const quote of quotes) {
    const root = await createComment(issue.key, {
      anchor: { artifact: "spec", quote },
      body: `What does "${quote}" keep?`,
    });
    await createComment(issue.key, { body: ANCHORED_REPLY, reply_to: root.id }, asSession());
    roots.push(root);
  }

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    await page.goto("/");
    const pane = inboxPane(page);
    const source = pane.locator("summary", { hasText: "Mermaid source" });
    for (const { anchor, id } of roots) {
      await selectRow(page, replyRowId(id));
      const words = pane.locator(`[data-id="${anchor?.mark_id}"] .dispatch-mark-active`).first();
      await expect(
        pane.getByRole("img", { exact: true, name: "Rendered Mermaid diagram" })
      ).toBeVisible();
      await restingColumn(page);
      await expect(words).toBeVisible();
      await expect(words).toBeInViewport();
      await source.click();
      await expect(words).toBeHidden();
    }
  } finally {
    await alice.close();
  }
});

test("an anchored comment has one level-two heading with its subject while its document is read and once the document is drawn", async ({
  browser,
}) => {
  const { artifactId, blockId, root } = await seedAnchoredThread();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    const released = Promise.withResolvers<void>();
    await page.route(
      (url) => readsDocument(url, artifactId),
      async (route) => {
        await released.promise;
        await route.fallback();
      }
    );
    await page.goto("/");
    await selectRow(page, replyRowId(root.id));

    const pane = inboxPane(page);
    const subject = pane.getByRole("heading", { exact: true, level: 2, name: root.body });
    await expect(pane.locator("[data-inbox-document-loading]")).toBeVisible();
    await expect(subject, "the document is held").toHaveCount(1);
    await expect(pane.getByRole("heading", { level: 2 })).toHaveCount(1);

    released.resolve();
    const anchored = pane.locator(`[data-dispatch-thread-anchor="${blockId}"]`);
    await expect(anchored.getByText(root.body, { exact: true })).toBeVisible();
    await openFootConversation(pane);
    await expect(pane.locator("[data-foot-replies]")).toContainText(ANCHORED_REPLY);
    await expect(pane.locator("[data-inbox-document-loading]")).toHaveCount(0);
    await expect(subject, "the document is drawn").toHaveCount(1);
  } finally {
    await alice.close();
  }
});

test("an anchored thread's reply box stands in the column's held foot and sends into its thread", async ({
  browser,
}) => {
  const { artifactId, blockId, root } = await seedAnchoredThread();
  const reply = "Two hours on a cold start, then it gives up.";

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    await selectRow(page, replyRowId(root.id));

    const pane = inboxPane(page);
    const anchored = pane.locator(`[data-dispatch-thread-anchor="${blockId}"]`);
    await expect(anchored.locator("[data-inbox-thread-body]")).toBeVisible();
    await expect(anchored).toContainText("How far back does a cold start replay?");
    const foot = pane.locator("[data-held-foot]");
    await openFootConversation(pane);
    const replies = foot.locator("[data-foot-replies]");
    await expect(replies).toContainText(ANCHORED_REPLY);
    const box = foot.getByRole("textbox", { name: "Reply" });
    await expect(box).toBeVisible();
    await expect(anchored.getByRole("textbox", { name: "Reply" })).toHaveCount(0);
    await expect(anchored).not.toContainText(ANCHORED_REPLY);

    await box.click();
    await expect(box).toBeFocused();
    await page.keyboard.type(reply);
    const send = foot.getByRole("button", { name: /^(Send|Sending…)$/ });
    await send.focus();
    await page.keyboard.press("Enter");
    await expect
      .poll(async () =>
        (await listArtifactComments(artifactId)).map((comment) => [comment.body, comment.reply_to])
      )
      .toContainEqual([reply, root.id]);
    await expect(replies).toContainText(reply);
    await expect(box).toHaveValue("");
    await expect(send).toHaveText("Send");
    await expect(send).toBeFocused();
  } finally {
    await alice.close();
  }
});

async function openAtHeldRead(page: Page, threadId: string) {
  const read = Promise.withResolvers<void>();
  await page.route(
    (url) => url.pathname === `/api/v1/comments/${threadId}`,
    async (route) => {
      await read.promise;
      await route.fallback();
    }
  );
  await holdReadMarks(page);
  await page.goto(inboxAt(replyRowId(threadId)));
  const pane = inboxPane(page);
  await expect(pane.getByRole("status", { name: "Opening the thread" })).toBeVisible();
  return { pane, read };
}

test("a drag over the words above an anchored thread, held while the thread's read lands, selects the words it passes", async ({
  browser,
}) => {
  const { root } = await seedAnchoredThread(
    ["# Mirror runbook", "", ...RUNBOOK_NOTES, ANCHORED_LINE, "", ...WINDOW_NOTES].join("\n")
  );
  const words = "the ledger and the mirror";

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const { pane, read } = await openAtHeldRead(page, root.id);
    const { top } = await restingColumn(page);
    const line = await pane.getByText("Runbook note 30:").evaluate((block, wanted) => {
      const text = block.firstChild;
      const from = (text?.textContent ?? "").indexOf(wanted);
      if (text === null || from < 0) throw new Error(`the last note does not say ${wanted}`);
      const range = document.createRange();
      range.setStart(text, from);
      range.setEnd(text, from + wanted.length);
      const { height, left, right, top } = range.getBoundingClientRect();
      return { left: left + 1, right: right - 1, y: top + height / 2 };
    }, words);
    await page.mouse.move(line.left, line.y);
    await page.mouse.down();
    await page.mouse.move((line.left + line.right) / 2, line.y, { steps: 4 });

    read.resolve();
    await expect(pane.getByText(ANCHORED_REPLY)).toHaveCount(1);
    await expect(pane.getByRole("textbox", { name: "Reply" })).toBeVisible();
    expect((await restingColumn(page)).top, "the column stands where the drag began").toBe(top);

    await page.mouse.move(line.right, line.y, { steps: 4 });
    await page.mouse.up();
    expect(await page.evaluate(() => window.getSelection()?.toString())).toBe(words);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one thread in a document, opened at four sizes, three of them with a finger.
test("the column of an anchored thread is as high while the thread is read as over its reply box", async ({
  browser,
}) => {
  const { root } = await seedAnchoredThread();
  for (const { hasTouch, height, width } of [
    { hasTouch: false, height: 900, width: 1440 },
    { hasTouch: true, height: 1024, width: 1366 },
    { hasTouch: true, height: 768, width: 1024 },
    { hasTouch: true, height: 844, width: 390 },
  ]) {
    const alice = await asUser(browser, "alice", { hasTouch });
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height, width });
      const { pane, read } = await openAtHeldRead(page, root.id);
      const column = pane.getByTestId("inbox-pane-scroller");
      const reading = (await column.boundingBox())?.height;
      read.resolve();
      await expect(pane.getByRole("textbox", { name: "Reply" })).toBeVisible();
      expect
        .soft(
          reading,
          `at ${width} px with a ${hasTouch ? "finger" : "mouse"}, the column while the thread is read`
        )
        .toBe((await column.boundingBox())?.height);
    } finally {
      await alice.close();
    }
  }
});

// SLOW(>=2s): two threads in documents of their own, each opened beside the list and on a phone
test("r puts the caret in the reply box of a thread in a document and of a decision's thread, beside the list and on a phone", async ({
  browser,
}) => {
  const { root } = await seedAnchoredThread();
  const { answeredThread } = await seedOpenPage();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    for (const { thread, what } of [
      { thread: replyRowId(root.id), what: "a comment's thread" },
      { thread: answeredThread, what: "a decision's thread" },
    ]) {
      for (const width of [1440, 390]) {
        await page.setViewportSize({ height: 900, width });
        await page.goto("/");
        const row = page.locator(`[data-inbox-row="${thread}"]`);
        if (width === 1440) await selectRow(page, thread);
        const view = width === 1440 ? inboxPane(page) : page.getByTestId("inbox-reading-view");
        await row.focus();
        if (width === 1440)
          await expect(view.getByRole("textbox", { name: "Reply" })).toBeVisible();
        await page.keyboard.press("r");
        await expect(
          view.getByRole("textbox", { name: "Reply" }),
          `${what} at ${width} px`
        ).toBeFocused();
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seed a thread of six replies and open it in the drawer.
test("by touch at 1280 px, in the drawer, a tap on the lower edge of the fold of earlier replies opens the fold and does not press Mark read under it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const root = await createComment(issue.key, { body: "How far back does a replay go?" });
  let last = root;
  for (let index = 1; index <= 6; index += 1) {
    last = await createComment(
      issue.key,
      { body: `Reply ${index} about the replay budget.`, reply_to: root.id },
      asSession()
    );
  }
  await markThreadRead(root.id, last.created_at);

  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  try {
    const page = await alice.newPage();
    await page.goto("/settings");
    await openInboxDrawer(page);
    const card = drawer(page).locator("[data-inbox-thread-card]");
    await card.getByRole("button", { name: /^Thread order/ }).tap();
    const fold = card.getByRole("button", { name: "Show 4 earlier replies" });
    const markRead = card.getByRole("button", { exact: true, name: "Mark read" });
    await markRead.scrollIntoViewIfNeeded();
    await expectClearPresses(fold, "the fold of earlier replies");
    const foldBox = await fold.boundingBox();
    const markBox = await markRead.boundingBox();
    if (foldBox === null || markBox === null) throw new Error("the fold or Mark read has no box");
    expect(markBox.y, "Mark read stands under the fold").toBeGreaterThan(foldBox.y);
    const x = markBox.x + markBox.width / 2;
    expect(x, "the tap is over Mark read").toBeLessThan(foldBox.x + foldBox.width);
    await page.touchscreen.tap(x, foldBox.y + foldBox.height - 2);
    await expect(
      card.getByRole("button", { name: "Show fewer replies" }),
      "the tap opened the fold"
    ).toHaveAttribute("aria-expanded", "true");
    await expect(
      card.getByRole("button", { name: "Show fewer replies" }).locator("svg"),
      "the fold's triangle turns"
    ).toHaveCSS("rotate", "90deg");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seed a question with three replies and a reference, and open it and its recipients in the drawer.
test("by touch at 1280 px, in the drawer, the folds of a question's earlier replies, of its references and of its recipients share no press", async ({
  browser,
}) => {
  await setLiveSessions([{ ...THREAD_SESSION, title: "Bo" }]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const ask = await createAsk(
    issue.key,
    {
      options: [{ label: "A day" }, { label: "A week" }],
      question: "How far back does a replay go?",
    },
    asSession()
  );
  let last = ask.created_at;
  for (let index = 1; index <= 3; index += 1) {
    const reply = await createComment(
      issue.key,
      { ask_id: ask.id, body: `Reply ${index} about the replay budget.` },
      asSession()
    );
    last = reply.created_at;
  }
  await markThreadRead(ask.id, last);
  const other = await createIssue({ project: "CORE", title: "Replay store" });
  await createComment(other.key, {
    body: `The store waits for dispatch://${issue.key}/ask/${ask.id}.`,
  });

  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  try {
    const page = await alice.newPage();
    await page.goto("/settings");
    await openInboxDrawer(page);
    const card = drawer(page).locator("[data-ask-card]");
    await card.getByRole("button", { name: /^Thread order/ }).tap();
    const replies = card.getByRole("button", { name: "Show 1 earlier reply" });
    const references = card.getByRole("button", { name: "Referenced by (1)" });
    await references.scrollIntoViewIfNeeded();
    await expect(replies, "the fold of earlier replies").toBeInViewport({ ratio: 1 });
    await expectClearPresses(replies.or(references), "in the question's card");
    const repliesBox = await replies.boundingBox();
    const referencesBox = await references.boundingBox();
    if (repliesBox === null || referencesBox === null) throw new Error("a fold has no box");
    const between = referencesBox.y - repliesBox.y - repliesBox.height;
    expect(between, "the references' fold stands under the other").toBeGreaterThan(0);
    expect(between, "nothing else stands between the two folds").toBeLessThan(32);

    const reaches = card.locator("[data-ask-reaches]");
    await expectClearPresses(reaches, "in the card's foot");
    await reaches.tap();
    const unfollow = card
      .getByRole("list", { name: "Followers" })
      .getByRole("button", { name: "Unfollow" });
    await expect(unfollow).toBeVisible();
    const reachesBox = await reaches.boundingBox();
    const unfollowBox = await unfollow.boundingBox();
    if (reachesBox === null || unfollowBox === null) throw new Error("a button has no box");
    expect(unfollowBox.x, "Unfollow of a short name stands under Reaches").toBeLessThan(
      reachesBox.x + reachesBox.width
    );
    await expectClearPresses(reaches.or(unfollow), "in the open list of recipients");
  } finally {
    await alice.close();
  }
});

test("a thread of six read replies folds the oldest four and ends in its reply box", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const root = await createComment(issue.key, { body: "How far back does a replay go?" });
  for (let index = 1; index <= 6; index += 1) {
    await createComment(
      issue.key,
      { body: `Reply ${index} about the replay budget.`, reply_to: root.id },
      asSession()
    );
  }
  const listed = await listMyReplies({ state: "unread" });
  const row = (listed.rows ?? []).find((candidate) => candidate.thread_id === root.id);
  expect(row?.unread).toBe(true);
  await markThreadRead(root.id, row?.reply.created_at ?? "");
  expect((await listMyReplies({ state: "unread" })).total).toBe(0);
  expect((await listMyReplies({ state: "inbox" })).total).toBe(1);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    await selectRow(page, replyRowId(root.id));
    const body = inboxPane(page).locator("[data-inbox-thread-body]");
    await expect(body).toBeVisible();

    const fold = body.getByRole("button", { name: "Show 4 earlier replies" });
    await expect(fold).toBeVisible();
    await expect(body.locator("[data-inbox-thread-turn]")).toHaveCount(3);
    await expect(body).toContainText("Reply 5 about the replay budget.");
    await expect(body).toContainText("Reply 6 about the replay budget.");
    await expect(body).not.toContainText("Reply 4 about the replay budget.");
    const box = await body.getByRole("textbox").boundingBox();
    for (const part of [fold, body.locator("[data-inbox-thread-turn]").last()]) {
      const stands = await part.boundingBox();
      if (box === null || stands === null) throw new Error("the reply box or a part has no box");
      expect(box.y, "the reply box stands under it").toBeGreaterThan(stands.y);
    }

    await fold.click();
    await expect(body.locator("[data-inbox-thread-turn]")).toHaveCount(7);
    await expect(body).toContainText("Reply 1 about the replay budget.");
  } finally {
    await alice.close();
  }
});

async function seedThreeShapes(): Promise<{
  agent: string;
  comment: string;
  message: string;
}> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });

  const comment = await createComment(issue.key, { body: "How far back does a replay go?" });
  for (let index = 1; index <= 5; index += 1) {
    await createComment(
      issue.key,
      { body: `Comment reply ${index}.`, reply_to: comment.id },
      asSession()
    );
  }
  const message = await createMessage(issue.key, { body: "Where is the nightly build?" });
  for (let index = 1; index <= 5; index += 1) {
    await createMessage(
      issue.key,
      { body: `Message reply ${index}.`, in_reply_to: message.id },
      asSession()
    );
  }
  const agent = await seedAgentThread({
    body: "What is the rollout status?",
    delivery: "aside",
    replies: [1, 2, 3, 4, 5].map((index) => `Agent reply ${index}.`),
  });

  const comments = (await listComments(issue.key))
    .filter((candidate) => candidate.reply_to === comment.id)
    .sort((left, right) => compareTimestamps(left.created_at, right.created_at));
  await markThreadRead(comment.id, comments[2]?.created_at ?? "");
  const messages = (await listIssueMessages(issue.key)).find(
    (read) => read.message.id === message.id
  );
  await markThreadRead(message.id, (messages?.replies ?? [])[2]?.created_at ?? "");
  const exchange = (await listAgentMessages(THREAD_SESSION.session_id)).find(
    (read) => read.message.id === agent
  );
  await putAgentState(THREAD_SESSION.session_id, {
    read_replies: (exchange?.replies ?? []).slice(0, 3).map((reply) => reply.id),
  });

  const listed = await listMyReplies({ kind: ["reply", "agent"], state: "unread" });
  expect(
    (listed.rows ?? []).map((row) => row.unread_count).sort((left, right) => left - right)
  ).toEqual([2, 2, 2]);
  return { agent, comment: comment.id, message: message.id };
}

test("a comment thread, a message conversation and an Agent thread are drawn alike, New on each unread message", async ({
  browser,
}) => {
  const seeded = await seedThreeShapes();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    for (const [id, kind] of [
      [replyRowId(seeded.comment), "comment"],
      [replyRowId(seeded.message), "message"],
      [agentRowId(seeded.agent), "agent"],
    ] as const) {
      await selectRow(page, id);
      const body = inboxPane(page).locator(`[data-inbox-thread-body="${kind}"]`);
      await expect(body, kind).toBeVisible();
      await openFootConversation(body);
      await expect(
        body.getByRole("button", { name: "Show 3 earlier replies" }),
        kind
      ).toBeVisible();
      await expect(body.locator("[data-inbox-thread-turn]"), kind).toHaveCount(3);
      await expect(body.locator("[data-inbox-thread-unread]"), kind).toHaveCount(2);
      const unreadMark = { exact: true, name: "Unread" } as const;
      await expect(body.getByRole("img", unreadMark), kind).toHaveCount(2);
      await expect(
        body.locator("[data-inbox-thread-unread]").getByRole("img", unreadMark),
        kind
      ).toHaveCount(2);
    }
  } finally {
    await alice.close();
  }
});

test("a reply sent from the pane reaches the thread, and an Agent reply goes in the Agents page's mode", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const root = await createComment(issue.key, { body: "How far back does a replay go?" });
  await createComment(
    issue.key,
    { body: "One hour, then it gives up.", reply_to: root.id },
    asSession()
  );
  const agent = await seedAgentThread({
    body: "What is the rollout status?",
    delivery: "aside",
    replies: ["Green."],
  });
  const before = (await listAgentMessages(THREAD_SESSION.session_id)).find(
    (read) => read.message.id === agent
  );
  const live = (await listAgents()).find(
    (candidate) => candidate.session_id === THREAD_SESSION.session_id
  );
  if (before === undefined || live === undefined) throw new Error("the seeded exchange is missing");
  const expected = exchangeDelivery(live, before);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");

    expect((await listedThread(root.id))?.unread, "alice's row of the comment thread").toBe(true);
    await selectRow(page, replyRowId(root.id));
    const pane = inboxPane(page);
    await expect(pane.getByText("One hour, then it gives up.", { exact: true })).toBeVisible();
    const reply = pane.getByRole("textbox", { name: "Reply" });
    await reply.fill("Then we widen the window.");
    await expect(reply).toHaveValue("Then we widen the window.");
    await pane.getByRole("button", { name: "Send" }).click();
    await expectKeptRead(page, root.id, replyRowId(root.id));
    await expect(pane.getByText("Then we widen the window.", { exact: true })).toBeVisible();

    expect((await listedThread(agent))?.unread, "alice's Agent row").toBe(true);
    await selectRow(page, agentRowId(agent));
    await expect(pane.getByText("Green.", { exact: true })).toBeVisible();
    const comment = pane.getByRole("textbox", { name: "Reply" });
    await comment.fill("Hold the mirror for an hour.");
    await expect(comment).toHaveValue("Hold the mirror for an hour.");
    await pane.getByRole("button", { name: "Send" }).click();
    await expectKeptRead(page, agent, agentRowId(agent));

    await page.reload();
    await selectRow(page, replyRowId(root.id));
    await expect(pane.getByText("Then we widen the window.", { exact: true })).toBeVisible();
    await selectRow(page, agentRowId(agent));
    await expect(pane.getByText("Hold the mirror for an hour.", { exact: true })).toBeVisible();

    expect(expected.target).toBe(`session:${THREAD_SESSION.session_id}`);
    expect(expected.delivery).toBe("aside");
    await expect
      .poll(async () => {
        const read = (await listAgentMessages(THREAD_SESSION.session_id)).find(
          (candidate) => candidate.message.id === agent
        );
        const sent = (read?.replies ?? []).find(
          (reply) => reply.body === "Hold the mirror for an hour."
        );
        return (sent?.deliveries ?? []).at(-1)?.delivery;
      })
      .toBe(expected.delivery);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an Agent thread read twice, before and after the session answers the taken reply
test("a reply the session takes as its own turn says it is not yet confirmed until the session answers it, and links the live view", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  const root = await seedAgentThread({
    body: "What is the rollout status?",
    delivery: "btw",
    replies: ["Green."],
  });
  const followUp = await createAgentMessage(THREAD_SESSION.session_id, {
    body: "Then hold the mirror.",
    delivery: "steer",
    in_reply_to: root,
  });
  await acceptAgentDelivery(followUp.id, 1, sessionActor());

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    await expect
      .poll(async () => (await listedThread(root))?.unread, { message: "alice's Agent row" })
      .toBe(false);
    await selectRow(page, agentRowId(root));
    await openFootConversation(inboxPane(page));
    const turn = inboxPane(page).locator(`[data-inbox-thread-turn="${followUp.id}"]`);
    await expect(turn).toBeVisible();
    await expect(turn.getByTestId("agent-reply-accepted")).toHaveText(
      "Accepted as a turn of the live conversation, not yet confirmed in it."
    );
    await expect(turn.getByRole("link", { name: "Live view" })).toHaveAttribute(
      "href",
      `/agents/${THREAD_SESSION.session_id}/live`
    );

    await replyToMessageDelivery(
      followUp.id,
      { attempt: 1, body: "Holding the mirror." },
      sessionActor()
    );
    await page.reload();
    await selectRow(page, agentRowId(root));
    await expect(turn.getByTestId("agent-reply-accepted")).toHaveText(
      "Accepted as a turn of the live conversation."
    );
  } finally {
    await alice.close();
  }
});
