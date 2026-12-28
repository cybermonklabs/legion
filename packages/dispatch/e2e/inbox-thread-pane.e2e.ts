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
  listComments,
  listIssueMessages,
  listMyReplies,
  markThreadRead,
  putAgentState,
} from "./api";
import { inboxPane } from "./inbox-pane";
import {
  agentRowId,
  asSession,
  holdReadMarks,
  replyRowId,
  seedAgentThread,
  sessionActor,
  THREAD_SESSION,
} from "./inbox-threads";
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
const documentContent = [
  "# Mirror runbook",
  "",
  ...Array.from({ length: 30 }, (_, index) => [
    `Runbook note ${index + 1}: the ledger and the mirror each keep a clock of their own.`,
    "",
  ]).flat(),
  `## ${SECTION_HEADING}`,
  "",
  ANCHORED_LINE,
  "",
  ...Array.from({ length: 20 }, (_, index) => [
    `Window note ${index + 1}: the replay budget is three attempts per lease.`,
    "",
  ]).flat(),
].join("\n");

function turnOffset(pane: Locator, id: string): Promise<number> {
  return pane.getByTestId("inbox-pane-scroller").evaluate((scroller, turnId) => {
    const turn = scroller.querySelector(`[data-inbox-thread-turn="${turnId}"]`);
    if (turn === null) throw new Error(`turn ${turnId} is not drawn`);
    return turn.getBoundingClientRect().top - scroller.getBoundingClientRect().top;
  }, id);
}

function turnAndMark(
  pane: Locator,
  id: string,
  markId: string
): Promise<{ height: number; markTop: number; turn: number }> {
  return pane.getByTestId("inbox-pane-scroller").evaluate(
    (scroller, { mark, turnId }) => {
      const box = scroller.getBoundingClientRect();
      const turn = scroller.querySelector(`[data-inbox-thread-turn="${turnId}"]`);
      if (turn === null) throw new Error(`turn ${turnId} is not drawn`);
      const spans = [...scroller.querySelectorAll(`[data-id="${mark}"]`)];
      if (spans.length === 0) throw new Error(`mark ${mark} is not drawn`);
      return {
        height: box.height,
        markTop: Math.min(...spans.map((span) => span.getBoundingClientRect().top)) - box.top,
        turn: turn.getBoundingClientRect().top - box.top,
      };
    },
    { mark: markId, turnId: id }
  );
}

test("the pane places an anchored thread under its block with the quote lit, keeping the turn the reader saw, and opens the document's next thread at its section", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const document = await createProjectDocument("CORE", {
    content: documentContent,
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
  const reply = await createArtifactComment(
    document.artifact.id,
    { body: "One hour, then it gives up.", reply_to: root.id },
    asSession()
  );
  const next = await createArtifactComment(document.artifact.id, {
    anchor: { artifact: document.artifact.slug, quote: "Window note 3" },
    body: "Is the window the same on every mirror?",
  });
  const nextBlockId = next.anchor?.block_id;
  expect(nextBlockId).toBeTruthy();
  expect(nextBlockId).not.toBe(blockId);
  await createArtifactComment(
    document.artifact.id,
    { body: "Each mirror keeps its own.", reply_to: next.id },
    asSession()
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    const { promise: held, resolve: release } = Promise.withResolvers<void>();
    await page.route(`**/api/v1/artifacts/${document.artifact.id}`, async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      await held;
      return route.fallback();
    });
    await page.goto("/");
    await selectRow(page, replyRowId(root.id));

    const pane = inboxPane(page);
    await expect(
      pane.locator(`[data-inbox-pane-early] [data-inbox-thread="${root.id}"]`)
    ).toBeVisible();
    const early = await turnOffset(pane, reply.id);
    release();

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
    await expect
      .poll(async () => {
        const at = await turnAndMark(pane, reply.id, markId ?? "");
        const moved = at.turn - early;
        const markIfKept = at.markTop - moved;
        const inColumn = at.turn >= 0 && at.turn < at.height;
        return markIfKept >= 0
          ? `kept ${Math.abs(moved) < 1}, in the column ${inColumn}`
          : `mark at the top ${Math.abs(at.markTop) < 1}, in the column ${inColumn}`;
      })
      .toMatch(/^(kept|mark at the top) true, in the column true$/);

    await selectRow(page, replyRowId(next.id));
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
          const anchoredBlock = node.querySelector<HTMLElement>(
            `[data-dispatch-thread-anchor="${id}"]`
          );
          const box = scroller.getBoundingClientRect();
          return {
            anchored: anchoredBlock?.getBoundingClientRect().top ?? null,
            bottom: box.bottom,
            scrollTop: scroller.scrollTop,
            section: section?.getBoundingClientRect().top ?? null,
            tags: blocks.slice(Math.max(0, at - 2), at + 1).map((block) => block.tagName),
            where: `${at}/${blocks.length}`,
            top: box.top,
          };
        },
        { heading: SECTION_HEADING, id: nextBlockId ?? "" }
      );
    await expect(
      pane.locator(`[data-dispatch-thread-anchor="${nextBlockId}"] [data-inbox-thread-body]`)
    ).toBeVisible();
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
      await expect(body.getByText("New", { exact: true }), kind).toHaveCount(2);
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

test("a reply the session takes as its own turn says so and links the live view", async ({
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
      "Taken as a turn of the live conversation."
    );
    await expect(turn.getByRole("link", { name: "Live view" })).toHaveAttribute(
      "href",
      `/agents/${THREAD_SESSION.session_id}/live`
    );
  } finally {
    await alice.close();
  }
});
