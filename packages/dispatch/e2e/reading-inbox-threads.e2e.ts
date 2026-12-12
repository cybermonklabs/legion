/** @stack real each row writes a record through the API and reads it back in the Inbox: the server
 *  lists the Reply rows and answers each reference's title and the session's name as they are now */
import type { DispatchReadingForm } from "@legion/contracts";
import { answerAsk, createAsk, createComment } from "./api";
import { askCard, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import { replyRowId, seedMessageThread } from "./inbox-threads";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
import {
  expectReadsReferences,
  firstLineForms,
  READING_SESSION_ID,
  type ReadingWorld,
  readingSession,
  readingText,
  seedReadingWorld,
} from "./reading-rows";
import { expect, test } from "./test";

/**
 * The reading list's walk (`e2e/reading-rows.ts`) across the Inbox's questions
 * and threads: a reply under an ask, a thread turn's body in the reading column, a thread row's
 * title, and a thread row's newest reply on the phone layout. Each is a record a reader meets on
 * `/`, so each must draw every form a stored text names a node by through the one renderer (R6):
 * as its node's current name, the party as `@` and its current name, and none left as the
 * characters written.
 *
 * Three of the four are records a reader reads, where each reference is a link. The other, a
 * thread row's title, is the link the row's `o` follows (`ThreadTitle.tsx`), so the references
 * in it draw as their names and link nothing.
 *
 * An approval's question in the reading column is no row here: the column draws no question of
 * its own, the shared ask card draws it through `ask-body/ask-text.tsx`, and that text is
 * `ask-card-question`, whose one driver is `reading-inbox-asks.e2e.ts`'s row. The reading list
 * holds one driver per surface (`e2e/__tests__/reading-walk.test.ts`), and a second row reading
 * the same renderer through another host proves nothing the first does not.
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
 * `seedCommentThread` writes, kept here for the reply's id as well: the turn row reads the root
 * and the reply each by its own id.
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

// SLOW(>=2s): a database reset, the reading world, a comment thread whose root and reply each hold
// the reading text, and the Inbox opened through `/replies` on that thread in the reading column.
test("inbox-thread-turn: a thread turn's body in the reading column draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  // The column draws the thread's root as its first turn and the reply under it, each body whole
  // and through the one renderer (`ThreadBody.tsx`'s `ThreadTurnView`), so the root and the reply
  // each store the whole text: neither turn shows a first line the server cut.
  const text = readingText(world);
  const thread = await seedHostThread(world, text, text);

  // `/replies` lands on the Inbox's Comment and Message rows. The address is read parameter by
  // parameter, since the reading column writes the row it selects into it the moment it opens
  // (`?item=`).
  await page.goto("/replies");
  await expect(page).toHaveURL(
    (url) => url.pathname === "/" && url.searchParams.get("type") === "comment,message"
  );
  await selectRow(page, replyRowId(thread.root));
  // Both turns hold the same text, so each is read by its own id inside the selected thread: the
  // reply, and then the root, the thread's first turn.
  const opened = inboxPane(page).locator(`[data-inbox-thread="${thread.root}"]`);
  for (const [name, id] of [
    ["reply", thread.reply],
    ["root", thread.root],
  ] as const) {
    await test.step(`the thread's ${name}`, async () => {
      const turn = opened.locator(`[data-inbox-thread-turn="${id}"]`);
      await expect(turn, `the thread's ${name}`).toHaveCount(1);
      await expectReadsReferences(turn, world, "link");
    });
  }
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
