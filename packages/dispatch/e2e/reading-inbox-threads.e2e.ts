/** @stack real each row writes a record through the API and reads it back in the Inbox: the server
 *  lists the Reply rows, builds the approval's question around the summary, and answers each
 *  reference's title and the session's name as they are now */
import {
  createAsk,
  createComment,
  createIssueArtifact,
  createMessage,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { askCard, inboxPane, inboxRow, openFootConversation, selectRow } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import {
  expectReadsReferences,
  firstLineForms,
  READING_SESSION_ID,
  type ReadingWorld,
  readingQuestionBlock,
  readingText,
  scopedTo,
  seedReadingWorld,
} from "./reading-rows";
import { expect, test } from "./test";

const readingAgent = {
  actor: { id: READING_SESSION_ID, kind: "session" as const },
  as: "agent" as const,
};

interface HostThread {
  readonly root: string;
  readonly reply: string;
}

async function seedHostThread(
  world: ReadingWorld,
  root: string,
  reply: string
): Promise<HostThread> {
  const head = await createComment(world.host.key, { body: root });
  const answer = await createComment(
    world.host.key,
    { body: reply, reply_to: head.id },
    readingAgent
  );
  return { reply: answer.id, root: head.id };
}

// SLOW(>=2s): a database reset, the reading world, an ask with its reply, and the Inbox opened
test("ask-thread-reply: a reply under an ask draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(
    world.host.key,
    { options: [{ label: "Now" }, { label: "Later" }], question: "When should the cache warm?" },
    readingAgent
  );
  await createComment(world.host.key, { ask_id: ask.id, body: readingText(world) }, readingAgent);

  await page.goto("/");
  const card = await askCard(page, ask.id);
  await openFootConversation(card);
  const reply = card
    .locator("[data-held-foot]")
    .getByTestId(`thread-${ask.id}`)
    .locator("[data-foot-replies] li[data-reply]");
  await expect(reply).toHaveCount(1);
  await expectReadsReferences(reply, world, "link");
});

// SLOW(>=2s): a database reset, the reading world, a document and its approval request, and the
test("approval-ask-question: an approval's question in the reading column draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const seeded = await seedReadingWorld();
  const notes = await createIssueArtifact(
    seeded.host.key,
    {
      content: `# Cache notes\n\nThe cache warms before the queue drains.\n\n${readingQuestionBlock()}\n`,
      name: "cache-notes.md",
    },
    readingAgent
  );
  const world = await scopedTo(seeded, notes.artifact.id);
  const approval = withOpenedAsk(
    await requestApproval(notes.artifact.id, { summary: readingText(world) }, readingAgent)
  );

  await page.goto("/");
  await selectRow(page, approval.ask.id);
  const question = inboxPane(page).locator("[data-ask-card-words][data-ask-question]");
  await expect(question).toHaveCount(1);
  await expectReadsReferences(question, world, "link");
});

// SLOW(>=2s): a database reset, the reading world, a comment thread, and the Inbox opened on that
test("inbox-thread-turn: a thread turn's body in the reading column draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const thread = await seedHostThread(world, "Where does the cache warm?", readingText(world));

  await page.goto("/");
  await selectRow(page, replyRowId(thread.root));
  const turn = inboxPane(page).locator(`[data-inbox-thread-turn="${thread.reply}"]`);
  await expectReadsReferences(turn, world, "link");
});

// SLOW(>=2s): a database reset, the reading world, a comment thread for each group of forms a
test("inbox-thread-title: a thread row's title draws every form of a stored reference as a name inside its link", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const groups = firstLineForms(world);
  const roots: string[] = [];
  for (const forms of groups) {
    const text = readingText(world, forms);
    roots.push((await seedHostThread(world, text, "It warms before the drain.")).root);
  }

  await page.goto("/");
  for (const [index, forms] of groups.entries()) {
    const title = inboxRow(page, replyRowId(roots[index] ?? "")).locator("a[data-inbox-owner]");
    await expect(title).toHaveCount(1);
    await expectReadsReferences(title, world, "inert", forms);
  }
});

// SLOW(>=2s): the reading world and a stored message thread opened in the real Inbox
test("inbox-thread-title: the Inbox localizes a session's subject and message body", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const agent = await createMessage(
    world.host.key,
    { body: "The agent opens at 2026-03-08T06:30:00Z." },
    readingAgent
  );
  const human = await createMessage(world.host.key, {
    body: "The human opens at 2026-03-08T06:30:00Z.",
    in_reply_to: agent.id,
  });
  const reply = await createMessage(
    world.host.key,
    { body: "The agent closes at 2026-03-08T06:30:00Z.", in_reply_to: human.id },
    readingAgent
  );

  await page.goto("/");
  const row = inboxRow(page, replyRowId(agent.id));
  const stamp = 'time[datetime="2026-03-08T06:30:00Z"]';
  await expect(row.locator("a[data-inbox-owner]").locator(stamp)).toBeVisible();
  await selectRow(page, replyRowId(agent.id));
  const pane = inboxPane(page);
  const card = pane.locator(`article[data-inbox-thread-card="${agent.id}"]`);
  const first = card.locator(`[data-inbox-thread-turn="${agent.id}"]`);
  await expect(first.locator(stamp)).toBeVisible();
  await expect(pane.locator(`[data-inbox-thread-turn="${reply.id}"]`).locator(stamp)).toBeVisible();
  const humanTurn = pane.locator(`[data-inbox-thread-turn="${human.id}"]`);
  await expect(humanTurn).toContainText("2026-03-08T06:30:00Z");
  await expect(humanTurn.locator(stamp)).toHaveCount(0);
});
