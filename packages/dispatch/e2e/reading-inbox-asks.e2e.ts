/** @stack real the server reads each stored question, option, answer, earlier wording and resolution
 * reason into the tree the card draws, resolves each reference's title and the live session's name,
 * and decides which closed asks the Inbox lists as Reply rows
 */
import {
  answerAsk,
  createAsk,
  createComment,
  createIssueArtifact,
  editAsk,
  requestApproval,
  resolveAsk,
  withOpenedAsk,
} from "./api";
import { answerCard, askCard, inboxPane, inboxRow, openAnswered, selectRow } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import {
  expectReadsReferences,
  readingQuestionBlock,
  readingText,
  scopedTo,
  seedReadingWorld,
} from "./reading-rows";
import { RENDERED_BODY } from "./reference-surfaces";
import { expect, test } from "./test";

const asker = {
  actor: { id: "e2e-reading-asks", kind: "session" as const },
  as: "agent" as const,
};

const PLAIN_QUESTION = "Which one goes first?";

// SLOW(>=2s): a database reset, the reading world, an open ask, and the Inbox drawn with it.
test("inbox-ask-row: an ask row's one-line question draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(world.host.key, { question: readingText(world) }, asker);

  await page.goto("/");
  const line = inboxRow(page, ask.id).locator("[data-markdown-preview]");
  await expect(line).toHaveCount(1);
  await expectReadsReferences(line, world, "link");
});

// SLOW(>=2s): a database reset, the reading world, an open ask, and the Inbox opened on its card.
test("ask-card-question: an ask card's question draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(world.host.key, { question: readingText(world) }, asker);

  await page.goto("/");
  const card = await askCard(page, ask.id);
  await expectReadsReferences(card.locator(RENDERED_BODY).first(), world, "link");
});

// SLOW(>=2s): a database reset, the reading world, an open ask with two options, and the Inbox
test("ask-option-text: an ask option's label and description draw every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(
    world.host.key,
    {
      options: [{ description: readingText(world), label: readingText(world) }, { label: "Later" }],
      question: PLAIN_QUESTION,
    },
    asker
  );

  await page.goto("/");
  const card = await askCard(page, ask.id);
  const option = card.getByRole("group", { name: "Answer options" }).locator("label").first();
  const texts = option.locator(RENDERED_BODY);
  await expect(texts).toHaveCount(2);
  await expectReadsReferences(texts.first(), world, "link");
  await expectReadsReferences(texts.last(), world, "link");
});

// SLOW(>=2s): a database reset, the reading world, an open ask reworded once, and the Inbox
test("ask-edit-history: an ask card's earlier wording draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(world.host.key, { question: readingText(world) }, asker);
  await editAsk(ask.id, { question: PLAIN_QUESTION }, asker);

  await page.goto("/");
  const card = await askCard(page, ask.id);
  await card.getByText("Show 1 previous version").click();
  const history = card.locator("details").filter({ hasText: "Show 1 previous version" });
  await expectReadsReferences(history, world, "link");
});

// SLOW(>=2s): a database reset, the reading world, an ask answered and replied under, and the
test("answered-ask: an answered ask's question and answer draw every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(world.host.key, { question: readingText(world) }, asker);
  await answerAsk(ask.id, { expected_edited_at: null, selected: [], text: readingText(world) });
  await createComment(world.host.key, { ask_id: ask.id, body: "Reading both now." }, asker);

  await page.goto("/");
  await selectRow(page, replyRowId(ask.id));
  const bodies = inboxPane(page).getByTestId(`ask-${ask.id}`).locator(RENDERED_BODY);
  await expect(bodies).toHaveCount(2);
  await expectReadsReferences(bodies.first(), world, "link");
  await expectReadsReferences(bodies.last(), world, "link");
});

// SLOW(>=2s): a database reset, the reading world, a document's approval request answered with a
// request for changes and replied under, and the Inbox opened on the reply row.
test("answered-ask: a request for changes draws every form of a stored reference in its question and its note through the renderer", async ({
  page,
}) => {
  const seeded = await seedReadingWorld();
  const notes = await createIssueArtifact(
    seeded.host.key,
    {
      content: `# Cache notes\n\nThe cache warms before the queue drains.\n\n${readingQuestionBlock()}\n`,
      name: "cache-notes.md",
    },
    asker
  );
  const world = await scopedTo(seeded, notes.artifact.id);
  const { ask } = withOpenedAsk(
    await requestApproval(notes.artifact.id, { summary: readingText(world) }, asker)
  );
  await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: ["Request changes"],
    text: readingText(world),
  });
  await createComment(seeded.host.key, { ask_id: ask.id, body: "Reading both now." }, asker);

  await page.goto("/");
  await selectRow(page, replyRowId(ask.id));
  const card = inboxPane(page).getByTestId(`ask-${ask.id}`);
  await expect(card.locator('[data-ask-result="changes_requested"]')).toHaveCount(1);
  const question = card.locator("[data-ask-header]").locator(RENDERED_BODY).first();
  const note = card.locator("[data-ask-result-note]");
  await expect(question).toBeVisible();
  await expect(note).toHaveCount(1);
  await expectReadsReferences(question, world, "link");
  await expectReadsReferences(note, world, "link");
});

// SLOW(>=2s): a database reset, the reading world, an ask answered twice and replied under, and
test("ask-answer-history: an ask card's earlier answer draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(world.host.key, { question: PLAIN_QUESTION }, asker);
  const first = await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: [],
    text: readingText(world),
  });
  const answeredAt = first.answer?.at;
  if (answeredAt === undefined) {
    throw new Error("setup: the reader's first answer came back with no answer on the ask");
  }
  await answerAsk(ask.id, {
    expected_answer_at: answeredAt,
    expected_edited_at: null,
    selected: [],
    text: "The cache, then the queue.",
  });
  await createComment(world.host.key, { ask_id: ask.id, body: "Taking the cache first." }, asker);

  await page.goto("/");
  await selectRow(page, replyRowId(ask.id));
  const record = inboxPane(page).getByTestId(`ask-${ask.id}`);
  await record.getByText("Show 1 earlier answer").click();
  const history = record.locator("details").filter({ hasText: "Show 1 earlier answer" });
  await expectReadsReferences(history, world, "link");
});

// SLOW(>=2s): a database reset, the reading world, an ask answered with one option and then
test("earlier-chosen-option: the option an ask card's earlier answer chose draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const label = readingText(world);
  const ask = await createAsk(
    world.host.key,
    { options: [{ label }, { label: "Later" }], question: PLAIN_QUESTION },
    asker
  );
  const first = await answerAsk(ask.id, { expected_edited_at: null, selected: [label] });
  const answeredAt = first.answer?.at;
  if (answeredAt === undefined) {
    throw new Error("setup: the reader's first answer came back with no answer on the ask");
  }
  await answerAsk(ask.id, {
    expected_answer_at: answeredAt,
    expected_edited_at: null,
    selected: ["Later"],
  });
  await createComment(world.host.key, { ask_id: ask.id, body: "Taking the cache first." }, asker);

  await page.goto("/");
  await selectRow(page, replyRowId(ask.id));
  const record = inboxPane(page).getByTestId(`ask-${ask.id}`);
  await record.getByText("Show 1 earlier answer").click();
  const history = record.locator("details").filter({ hasText: "Show 1 earlier answer" });
  await expectReadsReferences(history.locator(RENDERED_BODY), world, "link");
});

// SLOW(>=2s): a database reset, the reading world, an ask answered with one option, and Done
// opened on its card.
test("ask-option-text: an answered card draws the chosen label once, in its headline, with every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const label = readingText(world);
  const ask = await createAsk(
    world.host.key,
    { options: [{ label }, { label: "Later" }], question: PLAIN_QUESTION },
    asker
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: [label] });

  await openAnswered(page, ask.id);
  const result = answerCard(page, ask.id).locator('[data-ask-result="answered"]');
  const headline = result.locator("[data-ask-result-headline]");
  await expectReadsReferences(headline, world, "link");
  const drawn = await headline.locator("[data-dispatch-ref]").count();
  expect(drawn, "the headline draws the label's references").toBeGreaterThan(0);
  await expect(result.locator("[data-dispatch-ref]")).toHaveCount(drawn);
  await expect(result.getByRole("list", { name: "Not chosen" })).toHaveText(
    /^Not chosen\s*Later$|^Later$/
  );
});

// SLOW(>=2s): a database reset, the reading world, an ask replied under and resolved, and the
test("resolved-ask: a resolved ask's question and reason draw every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(world.host.key, { question: readingText(world) }, asker);
  await createComment(world.host.key, { ask_id: ask.id, body: "Does the order matter here?" });
  await createComment(world.host.key, { ask_id: ask.id, body: "Settled elsewhere." }, asker);
  await resolveAsk(ask.id, { kind: "resolved", reason: readingText(world) }, asker);

  await page.goto("/");
  await selectRow(page, replyRowId(ask.id));
  const record = inboxPane(page).getByTestId(`ask-${ask.id}`);
  await expect(
    inboxPane(page).locator(
      `article[data-ask-card="${ask.id}"] [data-ask-head-status] [data-ask-state]`
    )
  ).toHaveText("Resolved");
  const bodies = record.locator(RENDERED_BODY);
  await expect(bodies).toHaveCount(2);
  await expectReadsReferences(bodies.first(), world, "link");
  await expectReadsReferences(bodies.last(), world, "link");
});
