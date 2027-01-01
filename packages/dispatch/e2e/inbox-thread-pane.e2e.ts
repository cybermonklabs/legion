/** @stack real opens the document's live room; the reply is delivered and re-read; the session's
 *  turn comes from the relay */
import { exchangeDelivery } from "../web/src/features/agents/exchange-delivery";
import { compareTimestamps } from "../web/src/lib/timestamps";
import { setLiveSessions } from "./agents";
import {
  acceptAgentDelivery,
  createAgentMessage,
  createArtifactComment,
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
import { inboxPane } from "./inbox-pane";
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
import { holdMermaidWorkers } from "./mermaid-helpers";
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

async function seedAnchoredThread(content = documentContent) {
  await createProject({ key: "CORE", name: "Core" });
  const document = await createProjectDocument("CORE", {
    content,
    name: "mirror-runbook.md",
  });
  const root = await createArtifactComment(document.artifact.id, {
    anchor: { artifact: document.artifact.slug, quote: ANCHOR_QUOTE },
    body: "How far back does a cold start replay?",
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
  const { blockId, markId, root } = await seedAnchoredThread();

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

    const reply = anchored.locator("[data-inbox-thread-turn]").last();
    for (const [part, space] of [
      [reply.locator("p").first(), "12px"],
      [reply.getByText("It tries:", { exact: true }), "14px"],
      [reply.getByRole("list"), "14px"],
      [reply.getByRole("listitem").first(), "3.5px"],
    ] as const) {
      await expect(part).toBeVisible();
      await expect(part).toHaveCSS("margin-bottom", space);
    }
    const code = reply.getByText("replay", { exact: true });
    await expect(code).toHaveCSS("font-size", "12.6px");
    await expect(code).toHaveCSS("line-height", "20.16px");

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
  } finally {
    await alice.close();
  }
});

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
    for (const { anchor, id } of roots) {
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
        ).toContainText(ANCHORED_REPLY);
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
      (url) => url.pathname === `/api/v1/artifacts/${artifactId}`,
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
    await expect(anchored).toContainText(ANCHORED_REPLY);
    await expect(anchored.getByText(root.body, { exact: true })).toBeVisible();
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
    await expect(anchored).toContainText(ANCHORED_REPLY);
    const foot = pane.locator("[data-held-foot]");
    const box = foot.getByRole("textbox", { name: "Reply" });
    await expect(box).toBeVisible();
    await expect(anchored.getByRole("textbox", { name: "Reply" })).toHaveCount(0);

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
    await expect(anchored).toContainText(reply);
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
    const order = await body.evaluate((node) => {
      const marks = [
        ...node.querySelectorAll("[data-inbox-thread-turn], [data-inbox-thread-fold]"),
      ];
      const box = node.querySelector('textarea, [role="textbox"]');
      return {
        box: box === null ? -1 : box.getBoundingClientRect().top,
        last: marks.at(-1)?.getBoundingClientRect().top ?? -1,
      };
    });
    expect(order.box).toBeGreaterThan(order.last);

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
    const comment = pane.getByRole("textbox", { name: "Comment" });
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

// SLOW(>=2s): scratch readings
for (const part of ["1440 threads", "390 inbox", "390 threads", "late"]) test(`scratch readings of the pane, ${part} @webkit`, async ({ browser }, info) => {
  test.setTimeout(150_000);
  const say = (what: string, value: unknown) =>
    console.log(`READING ${JSON.stringify({ what: `${info.project.name}: ${what}`, value })}`);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: [
      "# Mirror runbook", "", "Before the code.", "",
      "```js", "const lantern = 1;", `const wide = "${"wide ".repeat(60)}";`, "```", "",
      "Between the two.", "",
      "```mermaid", "graph TD", `  ${DIAGRAM_STEP}`, "  Mirror --> Ledger", "```", "",
      "After the diagram.", "",
      ...RUNBOOK_NOTES.slice(0, 12),
      `## ${SECTION_HEADING}`, "", ANCHORED_LINE, "", ...WINDOW_NOTES,
    ].join("\n"),
    title: "Mirror cold start",
  });
  const roots: Record<string, Awaited<ReturnType<typeof createComment>>> = {};
  for (const quote of [ANCHOR_QUOTE, "const lantern", DIAGRAM_STEP]) {
    const root = await createComment(issue.key, { anchor: { artifact: "spec", quote }, body: `Does "${quote}" hold?` });
    await createComment(issue.key, { body: ANCHORED_REPLY, reply_to: root.id }, asSession());
    roots[quote] = root;
  }
  const boxes = (page: Page) => page.evaluate(() => {
    const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
    const editor = column?.querySelector<HTMLElement>(".ProseMirror");
    if (!column || !editor) return null;
    return [...editor.querySelectorAll("pre")].map((pre) => {
      let outer: HTMLElement = pre;
      while (outer.parentElement !== null && outer.parentElement !== editor) outer = outer.parentElement;
      const r = outer.getBoundingClientRect();
      const before = outer.previousElementSibling?.getBoundingClientRect();
      const after = outer.nextElementSibling?.getBoundingClientRect();
      const p = pre.getBoundingClientRect();
      const style = getComputedStyle(pre);
      const code = getComputedStyle(pre.querySelector("code") ?? pre);
      return {
        above: before === undefined ? null : Math.round((r.top - before.bottom) * 10) / 10,
        below: after === undefined ? null : Math.round((after.top - r.bottom) * 10) / 10,
        height: Math.round(r.height * 10) / 10,
        width: Math.round(r.width * 10) / 10,
        pre: [p.height, style.fontSize, style.lineHeight, style.backgroundColor, style.borderRadius, style.padding, pre.getAttribute("role"), pre.getAttribute("aria-label")],
        code: [code.fontSize, code.lineHeight, code.color],
        colours: new Set([...pre.querySelectorAll("span")].map((span) => getComputedStyle(span).color)).size,
        outer: outer.outerHTML.slice(0, 120),
      };
    });
  });
  const stops = async (page: Page, key = "Tab") => {
    const seen: string[] = [];
    await page.evaluate((back) => {
      const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
      const last = [...document.querySelectorAll<HTMLElement>('[data-testid="inbox-pane"] button')].at(-1);
      (back ? last : column)?.focus();
    }, key !== "Tab");
    for (let press = 0; press < 30; press += 1) {
      const at = await page.evaluate(() => {
        const on = document.activeElement;
        if (!(on instanceof HTMLElement)) return "none";
        const inPane = on.closest('[data-testid="inbox-pane"]') !== null;
        return `${inPane ? "" : "OUT "}${on.tagName} ${(on.getAttribute("aria-label") ?? on.textContent ?? "").trim().slice(0, 40)}`;
      });
      seen.push(at);
      if (at.startsWith("OUT")) break;
      await page.keyboard.press(key);
    }
    return seen;
  };
  const alice = await asUser(browser, "alice");
  try {
    for (const viewport of [{ height: 900, width: 1440 }, { height: 844, width: 390 }]) {
      const page = await alice.newPage();
      await page.setViewportSize(viewport);
      await holdReadMarks(page);
      for (const [quote, root] of Object.entries(roots)) {
        for (const [where, address] of [["inbox", inboxAt(replyRowId(root.id))], ["threads", `/issues/${issue.key}/threads/${root.id}?threads=1`]] as const) {
          const at = `${viewport.width} ${where} at ${quote}`;
          if (!at.startsWith(part)) continue;
          await page.goto(address);
          await expect(page.locator(`[data-dispatch-thread-anchor="${root.anchor?.block_id}"] [data-inbox-thread-body]`)).toHaveCount(1, { timeout: 20_000 }).catch(() => say(`${at}: no thread in the document`, page.url()));
          await page.waitForTimeout(4_000);
          say(`${at}: boxes`, await boxes(page).catch(String));
          say(`${at}: diagrams`, await page.getByRole("img", { exact: true, name: "Rendered Mermaid diagram" }).count());
          say(`${at}: mark`, await page.evaluate((id) => {
            const box = document.querySelector('[data-testid="inbox-pane-scroller"]')?.getBoundingClientRect();
            const mark = document.querySelector(`[data-id="${id}"] .dispatch-mark-active`)?.getBoundingClientRect();
            return { box: [box?.top, box?.bottom], mark: [mark?.top, mark?.bottom] };
          }, root.anchor?.mark_id));
          if (quote !== "const lantern") {
            say(`${at}: tab stops`, await stops(page));
            say(`${at}: shift tab stops`, await stops(page, "Shift+Tab"));
          }
        }
      }
      await page.screenshot({ path: info.outputPath(`pane-${viewport.width}.png`) });
      await page.close();
    }
    if (part !== "late") return;
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    await holdMermaidWorkers(page);
    await page.goto(inboxAt(replyRowId(roots[ANCHOR_QUOTE]?.id ?? "")));
    await expect(page.getByTestId("inbox-pane").getByText(ANCHORED_LINE)).toBeVisible();
    const place = () => page.evaluate((heading) => {
      const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
      const found = [...(column?.querySelectorAll("h2") ?? [])].find((h) => h.textContent?.trim() === heading);
      return [Math.round((found?.getBoundingClientRect().top ?? 0) - (column?.getBoundingClientRect().top ?? 0)), column?.scrollTop, column?.scrollHeight];
    }, SECTION_HEADING);
    await page.waitForTimeout(1_500);
    say("late diagram: heading, scrollTop, height before", await place());
    await page.evaluate(() => window.__releaseMermaid?.());
    await page.waitForTimeout(3_000);
    say("late diagram: after", await place());
    await page.waitForTimeout(12_000);
    say("late diagram: 12 s later", await place());
  } finally {
    await alice.close();
  }
});
