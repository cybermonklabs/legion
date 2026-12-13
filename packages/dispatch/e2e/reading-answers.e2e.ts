/**
 * The reading list's walk (`e2e/reading-rows.ts`) over what a person wrote on an
 * ask or in a thread and reads back on their own pages: the Answers page's four texts - the
 * question a row answers, the label of an option the answer chose, the answer written on it, and
 * a reply written in its thread - and the subject line the Inbox's reading column opens a Reply
 * thread under, which is where `/replies` lands. Each is a stored record, and each draws every
 * form a text names a node by through the one renderer (R6): as its node's current name, the
 * party as `@` and the session's name, and none left as the characters written. None of the
 * five hosts is a link or a button - an Answers row's Open is a link beside its texts, never
 * around them, a chosen option is a pill, and the reading column's subject line is a heading -
 * so each reference is a link there.
 *
 * Each row writes `readingText` into the one record its surface shows and plain words into any
 * other record the surface needs: the question the reading session asks and the options it
 * offers, the answer and the reply alice writes on it, and the root of a comment thread alice
 * starts and the session answers.
 *
 * @stack real every row writes a record through the API and reads it back on a page the server
 * builds from that write - the Answers rows are its `/me/answers` over the asks alice answered and
 * replied on, the Reply thread is its `/me/replies` - and each key, address and party draws with
 * the title and name the server's issue summaries and agent registry answer
 */
import { answerAsk, createAsk, createComment } from "./api";
import { inboxPane, selectRow } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import {
  blockOpeningRecords,
  type CutReading,
  expectCutReads,
  expectReadsReferences,
  firstLineForms,
  READING_SESSION_ID,
  readingText,
  seedReadingWorld,
} from "./reading-rows";
import { answeredQuestionPreview, answeredReplyPreview, RENDERED_BODY } from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";

/** The reading session as an author: it asks every question here and answers alice's thread,
 *  as an agent session writes. */
const asReadingSession = {
  actor: { id: READING_SESSION_ID, kind: "session" as const },
  as: "agent" as const,
};

/** The options every ask here offers, so that alice's answer picks one. */
const OPTIONS = [{ label: "Yes" }, { label: "No" }];

/** The question of a row whose surface is its answer or its reply: it names nothing, so the one
 *  text in the row that names anything is the one the row reads. */
const PLAIN_QUESTION = "Which one goes first?";

/** The rows of the Answers page that name one ask. */
function answerRow(page: Page, askId: string): Locator {
  return page.locator(`[data-answer-row="${askId}"]`);
}

// SLOW(>=2s): the reading world, an ask asked and answered, and the Answers page drawn.
test("answers-subject: an Answers row's question draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  // The session asks and alice answers: that is what puts the ask on her Answers page, under the
  // question the session wrote.
  const ask = await createAsk(
    world.host.key,
    { options: OPTIONS, question: readingText(world) },
    asReadingSession
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Yes"] });

  await page.goto("/answers");
  // The row's subject line is the question's preview, drawn in the row itself rather than in its
  // Open link, so its references are links.
  await expectReadsReferences(answeredQuestionPreview(page, ask.id), world, "link");
});

// SLOW(>=2s): the reading world, an ask asked and answered with one of its options, and the
// Answers page drawn.
test("answers-chosen-options: an Answers row's chosen option draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const label = readingText(world);
  const ask = await createAsk(
    world.host.key,
    { options: [{ label }, { label: "Later" }], question: PLAIN_QUESTION },
    asReadingSession
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: [label] });

  await page.goto("/answers");
  // The answer chose that option and wrote no text, so the row's one rendered body is the
  // option's pill, below the question's preview: its label is drawn from the tree the row
  // carries beside it, in the row itself rather than in its Open link, so its references are
  // links.
  await expectReadsReferences(answerRow(page, ask.id).locator(RENDERED_BODY), world, "link");
});

// SLOW(>=2s): the reading world, an ask asked and answered, and the Answers page drawn.
test("answers-answer: an Answers row's answer draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(
    world.host.key,
    { options: OPTIONS, question: PLAIN_QUESTION },
    asReadingSession
  );
  // The answer chooses no option, so no option's pill is a second rendered body in its row
  // (`answers-chosen-options` reads that one).
  await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: [],
    text: readingText(world),
  });

  await page.goto("/answers");
  // An answer's row draws one rendered body, the text written with the answer, below the
  // question's preview.
  await expectReadsReferences(answerRow(page, ask.id).locator(RENDERED_BODY), world, "link");
});

// SLOW(>=2s): the reading world, an ask and a reply in its thread, and the Answers page drawn.
test("answers-reply: an Answers row's reply draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(
    world.host.key,
    { options: OPTIONS, question: PLAIN_QUESTION },
    asReadingSession
  );
  // A comment alice writes in the ask's thread is a reply of hers on it, which the Answers page
  // lists as a row of its own although she gave no answer.
  await createComment(world.host.key, { ask_id: ask.id, body: readingText(world) });

  await page.goto("/answers");
  const row = answerRow(page, ask.id);
  await expect(row).toContainText("Replied:");
  await expectReadsReferences(answeredReplyPreview(row), world, "link");
});

// SLOW(>=2s): the reading world, a comment thread and its reply for each group of forms a first
// line holds, and the Inbox drawn with each thread open in its reading column.
test("my-reply-subject: a Reply thread's subject line draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  // Alice's root and the session's reply under it make the thread a Reply row of hers, and its
  // subject line is the root's first line as the server cuts it: one thread for each group of
  // forms a first line holds whole (`firstLineForms`), and one for each root whose first line
  // opens a block form (`blockOpeningRecords`).
  const groups = firstLineForms(world);
  const thread = async (body: string): Promise<string> => {
    const root = await createComment(world.host.key, { body });
    await createComment(world.host.key, { body: "On it.", reply_to: root.id }, asReadingSession);
    return root.id;
  };
  const roots: string[] = [];
  for (const forms of groups) {
    roots.push(await thread(readingText(world, forms)));
  }
  const opening: { root: string; cut: CutReading }[] = [];
  for (const { text, cut } of blockOpeningRecords(world)) {
    opening.push({ cut, root: await thread(text) });
  }

  // `/replies` lands on the Inbox's Comment and Message rows. The address is read parameter by
  // parameter, since the reading column writes the row it selects into it the moment it opens
  // (`?item=`). At this project's width the Inbox draws that column, which opens the selected
  // thread under its subject line: a heading, not a control, so its references are links.
  await page.goto("/replies");
  await expect(page).toHaveURL(
    (url) => url.pathname === "/" && url.searchParams.get("type") === "comment,message"
  );
  for (const [index, forms] of groups.entries()) {
    await selectRow(page, replyRowId(roots[index] ?? ""));
    const subject = inboxPane(page).locator("[data-inbox-thread-subject]");
    await expectReadsReferences(subject, world, "link", forms);
  }
  for (const [index, { root, cut }] of opening.entries()) {
    await selectRow(page, replyRowId(root));
    await expectCutReads(
      inboxPane(page).locator("[data-inbox-thread-subject]"),
      `the subject line of block-opening root ${index + 1}`,
      cut
    );
  }
});
