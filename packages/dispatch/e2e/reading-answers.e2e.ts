/**
 * The reading list's walk (`e2e/reading-rows.ts`) over what a person wrote on an
 * ask or in a thread and reads back on their own pages: Done's four texts - the question an
 * answered ask's row names, and in the record its opened pane holds the label of an option the
 * answer chose, the answer written on it, and a reply written in its thread - and the subject
 * line the Inbox's reading column opens a Reply thread under, which is where `/replies` lands.
 * Each is a stored record, and each draws every form a text names a node by through the one
 * renderer (R6): as its node's current name, the party as `@` and the session's name, and none
 * left as the characters written. None of the five hosts is a link or a button - the row's owner
 * link stands beside its question, never around it, a chosen option is a pill, and the reading
 * column's subject line is a heading - so each reference is a link there.
 *
 * Each row writes `readingText` into the one record its surface shows and plain words into any
 * other record the surface needs: the question the reading session asks and the options it
 * offers, the answer and the reply alice writes on it, and the root of a comment thread alice
 * starts and the session answers.
 *
 * @stack real every row writes a record through the API and reads it back on a page the server
 * builds from that write - Done's answered asks are its `/me/answers` over the asks alice
 * answered and replied on, the Reply thread is its `/me/replies` - and each key, address and
 * party draws with the title and name the server's issue summaries and agent registry answer
 */
import { answerAsk, createAsk, createComment } from "./api";
import { answerEntries, DONE, inboxPane, openAnswered, selectRow } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import {
  expectReadsReferences,
  firstLineForms,
  READING_SESSION_ID,
  readingText,
  seedReadingWorld,
} from "./reading-rows";
import { answeredQuestionPreview, answeredReplyPreview, RENDERED_BODY } from "./reference-surfaces";
import { expect, test } from "./test";

const asReadingSession = {
  actor: { id: READING_SESSION_ID, kind: "session" as const },
  as: "agent" as const,
};

const OPTIONS = [{ label: "Yes" }, { label: "No" }];

const PLAIN_QUESTION = "Which one goes first?";

// SLOW(>=2s): the reading world, an ask asked and answered, and Done drawn.
test("answers-subject: an answered ask's row in Done draws every form of a stored reference in its question through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(
    world.host.key,
    { options: OPTIONS, question: readingText(world) },
    asReadingSession
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Yes"] });

  await page.goto(DONE);
  await expectReadsReferences(answeredQuestionPreview(page, ask.id), world, "link");
});

// SLOW(>=2s): the reading world, an ask asked and answered with one of its options, and the
test("answers-chosen-options: an answer's chosen option in Done draws every form of a stored reference through the renderer", async ({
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

  await openAnswered(page, ask.id);
  await expectReadsReferences(
    answerEntries(page, ask.id, "answer").locator(RENDERED_BODY),
    world,
    "link"
  );
});

// SLOW(>=2s): the reading world, an ask asked and answered, and the ask opened in Done.
test("answers-answer: an answer's text in Done draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(
    world.host.key,
    { options: OPTIONS, question: PLAIN_QUESTION },
    asReadingSession
  );
  await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: [],
    text: readingText(world),
  });

  await openAnswered(page, ask.id);
  await expectReadsReferences(
    answerEntries(page, ask.id, "answer").locator(RENDERED_BODY),
    world,
    "link"
  );
});

// SLOW(>=2s): the reading world, an ask and a reply in its thread, and the ask opened in Done.
test("answers-reply: a reply in Done draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(
    world.host.key,
    { options: OPTIONS, question: PLAIN_QUESTION },
    asReadingSession
  );
  await createComment(world.host.key, { ask_id: ask.id, body: readingText(world) });

  await openAnswered(page, ask.id);
  await expect(answerEntries(page, ask.id, "reply")).toContainText("Replied:");
  await expectReadsReferences(answeredReplyPreview(page, ask.id), world, "link");
});

// SLOW(>=2s): the reading world, a comment thread and its reply for each group of forms a first
test("my-reply-subject: a Reply thread's subject line draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const groups = firstLineForms(world);
  const roots: string[] = [];
  for (const forms of groups) {
    const root = await createComment(world.host.key, { body: readingText(world, forms) });
    await createComment(world.host.key, { body: "On it.", reply_to: root.id }, asReadingSession);
    roots.push(root.id);
  }

  await page.goto("/replies");
  await expect(page).toHaveURL(
    (url) => url.pathname === "/" && url.searchParams.get("type") === "comment,message"
  );
  for (const [index, forms] of groups.entries()) {
    await selectRow(page, replyRowId(roots[index] ?? ""));
    const subject = inboxPane(page).locator("[data-inbox-thread-subject]");
    await expectReadsReferences(subject, world, "link", forms);
  }
});
