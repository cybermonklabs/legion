import type { DispatchReadingForm } from "@legion/contracts";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssueArtifact,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { askCard, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import { replyRowId, seedMessageThread } from "./inbox-threads";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
import {
  expectReadsReferences,
  firstLineForms,
  formsOfSurface,
  READING_SESSION_ID,
  type ReadingWorld,
  readingQuestionBlock,
  readingSession,
  readingText,
  scopedTo,
  seedReadingWorld,
} from "./reading-rows";
import { expect, test } from "./test";

/**
 * The reading list's walk (`e2e/reading-rows.ts`) across the Inbox's questions
 * and threads: a reply under an ask, an approval's question in the reading column, a thread
 * turn's body in the reading column, a thread row's title, and a thread row's newest reply on
 * the phone layout. Each is a record a reader meets on `/`, so each must draw every form a stored
 * text names a node by through the one renderer (R6): as its node's current name, the party as
 * `@` and its current name, and none left as the characters written.
 *
 * Four of the five are records a reader reads, where each reference is a link. The other, a
 * thread row's title, is the link the row's `o` follows (`ThreadTitle.tsx`), so the references
 * in it draw as their names and link nothing.
 *
 * Every row runs at the `chromium` project's 1280 px, above the split width
 * (`e2e/reading-pane.ts`'s `SPLIT_WIDTH`), where the Inbox draws its reading column, since that
 * column is where two of these surfaces are and where a thread row is the short row whose title
 * is a link; the phone reply's row moves the window below the split width itself. No row
 * carries `@phone`: a phone row draws the same preview at every width under the split.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

/** The reading world's own session, writing as itself: an ask, a reply and an approval request
 *  are a session's writes, and a Reply row needs somebody other than the reader to have written
 *  in the thread. */
const readingAgent = {
  actor: { id: READING_SESSION_ID, kind: "session" as const },
  as: "agent" as const,
};

/** Where a host thread's two comments are: the root, which is the thread's id and its Reply
 *  row's, and the reply under it. */
interface HostThread {
  readonly root: string;
  readonly reply: string;
}

/**
 * A comment thread on the host that the reader started and the reading session answered, which
 * makes it a Reply row of the reader's Inbox. It is the thread `e2e/inbox-threads.ts`'s
 * `seedCommentThread` writes, kept here for the reply's id as well, which the turn row reads.
 */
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

/** An ask on the host that the reader asked and bob answered in words: a Reply row whose newest
 *  write is the answer, which is the ask itself. Answers the ask's id, the thread's. */
async function seedAnsweredAsk(world: ReadingWorld, question: string, answer: string) {
  const ask = await createAsk(world.host.key, { question });
  await answerAsk(ask.id, { expected_edited_at: null, text: answer }, { login: "bob" });
  return ask.id;
}

// SLOW(>=2s): a database reset, the reading world, an ask with its reply, and the Inbox opened
// on that ask's card; measured at 4.3 s on one run in an issue pod on one worker.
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
  const reply = card.getByTestId(`thread-${ask.id}`).locator("li[data-reply]");
  await expect(reply).toHaveCount(1);
  await expectReadsReferences(reply, world, "link");
});

// SLOW(>=2s): a database reset, the reading world, a document and its approval request, and the
// Inbox opened on that request's reading column, which reads the document under the question.
// The column draws no question of its own now: the shared ask card draws it, under the test id
// the column hands it, so this row reads the card's question where the approval stands and the
// reading list holds no `approval-ask-question` row. It claims no surface of its own: the one
// driver of `ask-card-question` is `reading-inbox-asks.e2e.ts`'s row, and the guard of
// `e2e/__tests__/reading-walk.test.ts` holds each surface to one
// (`packages/contracts/src/dispatch-reading-surfaces.ts`).
test("an approval's question in the reading column draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  // The column draws the shared ask card, so this row reads what `ask-card-question` carries
  // without driving that surface, whose one driver is `reading-inbox-asks.e2e.ts`'s row.
  const seeded = await seedReadingWorld(formsOfSurface("ask-card-question"));
  // The approval's question is read against the document it asks about, so that document
  // declares the question a `#id` in the question names, and the world is scoped to it.
  const notes = await createIssueArtifact(
    seeded.host.key,
    {
      content: `# Cache notes\n\nThe cache warms before the queue drains.\n\n${readingQuestionBlock()}\n`,
      name: "cache-notes.md",
    },
    readingAgent
  );
  const world = await scopedTo(seeded, notes.artifact.id);
  // The server writes the question as its own `Approve …?` and then the summary, so the summary
  // is where the stored text goes.
  const approval = withOpenedAsk(
    await requestApproval(notes.artifact.id, { summary: readingText(world) }, readingAgent)
  );

  await page.goto("/");
  await selectRow(page, approval.ask.id);
  const question = inboxPane(page).getByTestId("pane-approval-question");
  await expectReadsReferences(question, world, "link");
});

// SLOW(>=2s): a database reset, the reading world, a comment thread, and the Inbox opened on that
// thread in the reading column; measured at 3.9 s on one run in an issue pod on one worker.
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
// first line holds, and the Inbox drawn with the threads' rows; measured at 2.8 s on one run in
// an issue pod on one worker.
test("inbox-thread-title: a thread row's title draws every form of a stored reference as a name inside its link", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  // The title is the first line of the thread root's own text, as the server cuts it, so the
  // stored text is the reader's root: one thread for each group of forms a first line holds
  // whole (`firstLineForms`).
  const groups = firstLineForms(world);
  const roots: string[] = [];
  for (const forms of groups) {
    const text = readingText(world, forms);
    roots.push((await seedHostThread(world, text, "It warms before the drain.")).root);
  }

  await page.goto("/");
  for (const [index, forms] of groups.entries()) {
    // The short row's title is the row's one owner link, the one `o` follows; the owner line
    // beside it links the issue without that mark.
    const title = inboxRow(page, replyRowId(roots[index] ?? "")).locator("a[data-inbox-owner]");
    await expect(title).toHaveCount(1);
    await expectReadsReferences(title, world, "inert", forms);
  }
});

// SLOW(>=2s): a database reset, the reading world, a comment thread, a message thread and an
// answered ask for each group of forms a first line holds, and the Inbox drawn on its phone
// layout with the threads' rows.
test("inbox-phone-reply: a thread row's newest reply below the split width draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  // The row shows the first line of the reply, as the server cuts it, so the stored text is the
  // reply: for each group of forms a first line holds whole (`firstLineForms`), a comment the
  // reading session wrote, a message it wrote and an answer bob wrote. A `#id` in the line is
  // read against the record the reply is, and those are its three kinds.
  const threads: { forms: DispatchReadingForm[]; reply: string; root: string }[] = [];
  for (const forms of firstLineForms(world)) {
    const text = readingText(world, forms);
    const comment = await seedHostThread(world, "Where does the cache warm?", text);
    threads.push({ forms, reply: "a comment", root: comment.root });
    const message = await seedMessageThread(
      world.host.key,
      "Where does the queue drain?",
      text,
      readingSession
    );
    threads.push({ forms, reply: "a message", root: message });
    const answered = await seedAnsweredAsk(world, "Which index ships first?", text);
    threads.push({ forms, reply: "an answer", root: answered });
  }

  await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
  await page.goto("/");
  for (const { forms, reply, root } of threads) {
    await test.step(`the row whose newest reply is ${reply}`, async () => {
      const text = inboxRow(page, replyRowId(root)).locator("[data-inbox-row-text]");
      await expect(text, `the row whose newest reply is ${reply}`).toHaveCount(1);
      await expectReadsReferences(text, world, "link", forms);
    });
  }
});
