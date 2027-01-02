/** @stack real every row writes a record through the API and reads it back on a page the server
 * builds from that write - Done's answered asks are its `/me/answers` over the asks alice
 * answered and replied on, the Reply thread is its `/me/replies` - and each key, address and
 * party draws with the title and name the server's issue summaries and agent registry answer
 */
import { agreeWithAnswer, answerAsk, createAsk, createComment } from "./api";
import { answerEvents } from "./done-seed";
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

// SLOW(>=2s): the reading world, an ask answered with one of its options, agreed with and changed, and Done.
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
  const first = await answerAsk(ask.id, { expected_edited_at: null, selected: [label] });
  if (first.answer === null) throw new Error("the first answer is not in its write's response");
  const [agreed] = await answerEvents(ask.id);
  if (agreed === undefined) throw new Error("the first answer has no event");
  await agreeWithAnswer(ask.id, agreed);
  await answerAsk(ask.id, {
    expected_answer_at: first.answer.at,
    expected_edited_at: null,
    selected: ["Later"],
  });

  await openAnswered(page, ask.id);
  await expectReadsReferences(
    answerEntries(page, ask.id, "answer").first().locator(RENDERED_BODY),
    world,
    "link"
  );
});

// SLOW(>=2s): the reading world, an ask asked, answered, agreed with and changed, and the ask opened in Done.
test("answers-answer: an answer's text in Done draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(
    world.host.key,
    { options: OPTIONS, question: PLAIN_QUESTION },
    asReadingSession
  );
  const first = await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: [],
    text: readingText(world),
  });
  if (first.answer === null) throw new Error("the first answer is not in its write's response");
  const [agreed] = await answerEvents(ask.id);
  if (agreed === undefined) throw new Error("the first answer has no event");
  await agreeWithAnswer(ask.id, agreed);
  await answerAsk(ask.id, {
    expected_answer_at: first.answer.at,
    expected_edited_at: null,
    selected: [],
    text: "Later.",
  });

  await openAnswered(page, ask.id);
  await expectReadsReferences(
    answerEntries(page, ask.id, "answer").first().locator(RENDERED_BODY),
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
    (url) => url.pathname === "/" && url.searchParams.get("type") === "check-in,reply"
  );
  for (const [index, forms] of groups.entries()) {
    const root = roots[index] ?? "";
    await selectRow(page, replyRowId(root));
    const subject = inboxPane(page).locator(
      `article[data-inbox-thread-card="${root}"] [data-inbox-thread-turn="${root}"]`
    );
    await expectReadsReferences(subject, world, "link", forms);
  }
});
