/**
 * The reading list's walk (`e2e/reading-rows.ts`) over what a person wrote on an
 * ask and reads back on their own pages: the four texts of Done's answered asks (the panels
 * design, 6.4 and 6.5) - the question an answered ask's row names, and in the record of the card
 * it opens as the label of an option the answer chose, the answer written on it, and a reply
 * written in its thread. Each is a stored record, and each draws every form a text names a node
 * by through the one renderer (R6): as its node's current name, the party as `@` and the
 * session's name, and none left as the characters written. None of the four hosts is a link or
 * a button - the row's owner is a link beside its question, never around it, and a reply's words
 * stand outside the press that shows it in the thread - so each reference is a link there.
 *
 * Each row writes `readingText` into the one record its surface shows and plain words into any
 * other record the surface needs: the question the reading session asks and the options it
 * offers, and the answer and the reply alice writes on it.
 *
 * @stack real every row writes a record through the API and reads it back on a page the server
 * builds from that write - its `/me/answers` over the asks alice answered and replied on - and
 * each key, address and party draws with the title and name the server's issue summaries and
 * agent registry answer
 */
import { answerAsk, createAsk, createComment } from "./api";
import { inboxPane, selectRow } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import {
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

/** The entries of the record that the card of one ask holds in Done: its card opens in the
 *  reading column as its row is selected (`selectRow`). */
function answerRow(page: Page, askId: string): Locator {
  return page.locator(`[data-answer-card="${askId}"] [data-answer-row="${askId}"]`);
}

/** Done, with the card of `askId` open beside its row, where the record's entries stand. */
async function openInDone(page: Page, askId: string): Promise<void> {
  await page.goto("/?show=done");
  await selectRow(page, askId);
}

// SLOW(>=2s): the reading world, an ask asked and answered, and Done drawn.
test("answers-subject: an answered ask's row question in Done draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  // The session asks and alice answers: that is what puts the ask in her Done, under the
  // question the session wrote.
  const ask = await createAsk(
    world.host.key,
    { options: OPTIONS, question: readingText(world) },
    asReadingSession
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Yes"] });

  await page.goto("/?show=done");
  // The row's subject line is the question's preview, drawn in the row itself rather than in a
  // link, so its references are links.
  await expectReadsReferences(answeredQuestionPreview(page, ask.id), world, "link");
});

// SLOW(>=2s): the reading world, an ask asked and answered with one of its options, and Done
// drawn with the ask's card open.
test("answers-chosen-options: an answer's chosen option in Done's record draws every form of a stored reference through the renderer", async ({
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

  await openInDone(page, ask.id);
  // The answer chose that option and wrote no text, so its entry's one rendered body is the
  // option, drawn from the tree the row carries beside it, in the entry itself rather than in a
  // link, so its references are links.
  await expectReadsReferences(answerRow(page, ask.id).locator(RENDERED_BODY), world, "link");
});

// SLOW(>=2s): the reading world, an ask asked and answered, and Done drawn with its card open.
test("answers-answer: an answer in Done's record draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(
    world.host.key,
    { options: OPTIONS, question: PLAIN_QUESTION },
    asReadingSession
  );
  // The answer chooses no option, so no option is a second rendered body in its entry
  // (`answers-chosen-options` reads that one).
  await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: [],
    text: readingText(world),
  });

  await openInDone(page, ask.id);
  // An answer's entry draws one rendered body, the text written with the answer.
  await expectReadsReferences(answerRow(page, ask.id).locator(RENDERED_BODY), world, "link");
});

// SLOW(>=2s): the reading world, an ask and a reply in its thread, and Done drawn with its card
// open.
test("answers-reply: a reply in Done's record draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(
    world.host.key,
    { options: OPTIONS, question: PLAIN_QUESTION },
    asReadingSession
  );
  // A comment alice writes in the ask's thread is a reply of hers on it, which puts the ask in
  // her Done and an entry in its record although she gave no answer.
  await createComment(world.host.key, { ask_id: ask.id, body: readingText(world) });

  await openInDone(page, ask.id);
  const row = answerRow(page, ask.id);
  await expect(row).toContainText("You replied");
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
  // forms a first line holds whole (`firstLineForms`).
  const groups = firstLineForms(world);
  const roots: string[] = [];
  for (const forms of groups) {
    const root = await createComment(world.host.key, { body: readingText(world, forms) });
    await createComment(world.host.key, { body: "On it.", reply_to: root.id }, asReadingSession);
    roots.push(root.id);
  }

  // `/replies` lands on the Inbox's Comment and Message rows. The address is read parameter by
  // parameter, since the reading column writes the row it selects into it the moment it opens
  // (`?item=`). At this project's width the Inbox draws that column, which opens the selected
  // thread with its root as the thread's first turn: words the reader reads, not a control, so
  // its references are links. The root turn is read inside the selected thread alone, where no
  // other turn or row repeats its words.
  await page.goto("/replies");
  await expect(page).toHaveURL(
    (url) => url.pathname === "/" && url.searchParams.get("type") === "comment,message"
  );
  for (const [index, forms] of groups.entries()) {
    const root = roots[index] ?? "";
    await selectRow(page, replyRowId(root));
    const subject = inboxPane(page)
      .locator(`[data-inbox-thread="${root}"]`)
      .locator(`[data-inbox-thread-turn="${root}"]`);
    await expect(subject).toHaveCount(1);
    await expectReadsReferences(subject, world, "link", forms);
  }
});
