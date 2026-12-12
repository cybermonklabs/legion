/**
 * The reading list's walk (`e2e/reading-rows.ts`) over the surfaces that show a
 * record through another record's reference to it, and over the search palette: the card under
 * a body that is one reference and nothing else, the two lines a Dispatch card draws of its target, the
 * hover card over a reference to a comment and to an ask, the palette's hits, and the excerpt a
 * backlink panel lists a citing record by. Each is a stored record drawn by the one renderer
 * (R6), so every form a text names a node by draws in it as its node's current name, the party
 * as `@` and the session's name, and none is left as the characters written.
 *
 * Where each reference is a link is the host's to say. A body in the Conversation is a record
 * a reader reads, so its references and the card after it are links, and so is a backlink's
 * excerpt, which the panel draws beside the link to its source rather than inside it. A card,
 * the hover card and a palette row are each one link or one button already, so what they draw
 * of a record links nothing of its own: the references there are inert names.
 *
 * Each row writes `readingText` through the API into the record its surface shows - a message,
 * a comment or an ask's question as an agent, the ask's answer as alice - and reaches the surface
 * the way its row of `DISPATCH_READING_SURFACES` says. The card row writes bodies of references
 * alone, since only a body of one reference has a card, and says so where it does.
 *
 * @stack real each row writes a record through the API and reads it on another record's surface: a
 * card and the hover card read their target as the server stores it, and the palette's hits are the
 * server's ranking and its ts_headline snippet
 */
import { answerAsk, createAsk, createComment, createMessage } from "./api";
import { issueReferencedBy } from "./issue-details";
import { modKey } from "./keyboard-palette";
import {
  expectReadsForms,
  expectReadsReferences,
  formReadings,
  READING_LEAD,
  type ReadingWorld,
  readingText,
  seedReadingWorld,
} from "./reading-rows";
import { conversationTurn, RENDERED_BODY, referenceAgent } from "./reference-surfaces";
import { searchable } from "./search";
import { expect, type Locator, type Page, test } from "./test";

/** Opens the search palette with Ctrl+K, as a reader does on any route, searches for the word
 *  every reading text opens with, and answers the palette. No title of the world holds that
 *  word, so the hits are the records holding the text and no issue besides. The text is no
 *  more than nine words, and an ask is searched by its question and then its answer, eighteen:
 *  either is inside the 24 words of the headline's window, so a hit's snippet is its whole text
 *  (`pmdoc.SearchSnippet`) whichever of its words matched. */
async function searchPalette(page: Page): Promise<Locator> {
  await page.goto("/");
  await expect(page.getByRole("button", { name: /^search/i })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  const dialog = page.getByRole("dialog", { name: "Search" });
  await expect(dialog).toBeVisible();
  await page.getByRole("combobox", { name: "Search" }).fill(READING_LEAD);
  return dialog;
}

/** Writes a message on the host that names `reference` in prose, hovers the link it draws for
 *  it, and answers the hover card that opens. The prose beside the reference keeps the message
 *  from being a body of references alone, which would draw a card under it as well. */
async function hoverCard(page: Page, world: ReadingWorld, reference: string): Promise<Locator> {
  const referring = await createMessage(
    world.host.key,
    { body: `Before the rollout, see ${reference} first.` },
    referenceAgent
  );
  await page.goto(`/issues/${world.host.key}/conversation`);
  const link = conversationTurn(page, "message", referring.id).locator(
    `a[data-dispatch-ref="${reference}"]`
  );
  await expect(link).toBeVisible();
  await link.hover();
  const card = page.locator("#ref-preview");
  await expect(card).toBeVisible();
  return card;
}

// SLOW(>=2s): the reading world and the host's Conversation drawn with a message of every form
// and a message of each form alone, with the card after each of those.
test("body-reference-cards: a body of nothing but references draws each form inline and no card, and a body of one reference its one card", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  // A body has a card only when it is one reference and nothing else (`Unfurl.tsx`'s
  // `soleReference`), so these bodies are not `readingText`: the picker's party is a link
  // whose words stand beside its address, and the prose around the others is words of its own.
  // They hold the same forms with only spaces between them, the party written as its bare
  // address, which reads as the session's current name alone: the `@` of `readingText` is the
  // words the picker wrote.
  const forms = formReadings(world).map((reading) =>
    reading.form === "party"
      ? { ...reading, reads: reading.name, unread: undefined, written: reading.reference }
      : reading
  );
  const body = forms.map((reading) => reading.written).join(" ");
  const message = await createMessage(world.host.key, { body }, referenceAgent);
  const alone: string[] = [];
  for (const { written } of forms) {
    alone.push((await createMessage(world.host.key, { body: written }, referenceAgent)).id);
  }

  await page.goto(`/issues/${world.host.key}/conversation`);
  // A body of one reference draws its one card after it, a link to its node reading as the
  // node's own name, which for an issue is its title alone.
  for (const [index, { form, name, opens }] of forms.entries()) {
    const region = conversationTurn(page, "message", alone[index] ?? "").getByRole("region", {
      name: "References",
    });
    const card = region.getByRole("link");
    await expect(card, `the ${form} alone draws its one card`).toHaveCount(1);
    await expect(card).toHaveAttribute("href", opens);
    await expect(card.locator("span").first()).toHaveText(name);
    await expect(region).not.toContainText("dispatch://");
  }

  // The body of every form is a record a reader reads, so each reference is a link drawn
  // inline, and none is left as written. A body of two or more references draws no card, so it
  // reads as prose rather than a column of cards.
  const turn = conversationTurn(page, "message", message.id);
  await expectReadsForms(turn.locator(RENDERED_BODY), forms, "link");
  await expect(turn.getByRole("region", { name: "References" })).toHaveCount(0);
});

// SLOW(>=2s): the reading world, two messages, and the host's Conversation drawn with the card
// under the second.
test("dispatch-reference-card: a card's two lines draw every form of its target's stored references as names that link nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const target = await createMessage(world.host.key, { body: readingText(world) }, referenceAgent);
  // A message's card draws the message's whole text under its title (`useReferenceTarget`), and
  // a body that is the reference alone is what draws the card.
  const referring = await createMessage(
    world.host.key,
    { body: `dispatch://${world.host.key}/message/${target.id}` },
    referenceAgent
  );

  await page.goto(`/issues/${world.host.key}/conversation`);
  const card = conversationTurn(page, "message", referring.id)
    .getByRole("region", { name: "References" })
    .getByRole("link");
  await expect(card).toHaveCount(1);
  // The card is one link to the message, so what it draws of the message links nothing.
  await expectReadsReferences(card.locator("[data-markdown-preview]"), world, "inert");
});

// SLOW(>=2s): the reading world, a comment and a message, and the host's Conversation drawn
// before the hover card opens over it.
test("reference-hover-card: the hover card over a reference to a comment draws every form of its stored references as names that link nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const comment = await createComment(world.host.key, { body: readingText(world) }, referenceAgent);
  const card = await hoverCard(page, world, `dispatch://${world.host.key}/comment/${comment.id}`);
  // The card is one link to the comment, so what it draws of the comment links nothing.
  await expectReadsReferences(card, world, "inert");
});

// SLOW(>=2s): the reading world, an ask and a message, and the host's Conversation drawn before
// the hover card opens over it.
test("reference-hover-card-ask: the hover card over a reference to an ask draws every form of its stored references as names that link nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(world.host.key, { question: readingText(world) }, referenceAgent);
  const card = await hoverCard(page, world, `dispatch://${world.host.key}/ask/${ask.id}`);
  // The card heads with the ask's question, inside the one link to the ask.
  await expectReadsReferences(card, world, "inert");
});

// SLOW(>=2s): the reading world, an ask answered by alice, and the palette's search answered by
// Postgres's headline.
test("search-ask-status: an ask hit draws every form of its stored question's and answer's references as names that link nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(world.host.key, { question: readingText(world) }, referenceAgent);
  const answered = await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: [],
    text: readingText(world),
  });
  expect(answered.answer).not.toBeNull();
  // The palette finds the ask by the lead word, so it is searchable before the palette searches.
  await searchable(READING_LEAD, "ask", ask.id);

  const dialog = await searchPalette(page);
  const hit = dialog.locator(`#search-option-ask-${ask.id}`);
  await expect(hit).toContainText("Answered");
  // The hit's two rendered texts: its snippet, which is the question and then the answer the ask
  // is searched by, and the start of the latest answer under its status line (`AskHitStatus`).
  // The row is one button, a `control` host, so neither links anything.
  const previews = hit.locator("[data-markdown-preview]");
  await expect(previews).toHaveCount(2);
  await expectReadsReferences(previews.nth(0), world, "inert");
  await expectReadsReferences(previews.nth(1), world, "inert");
});

// SLOW(>=2s): the reading world, an ask answered by alice with one of its options, and the
// palette's search answered by Postgres's headline.
test("search-ask-chosen-options: an ask hit's chosen option draws every form of a stored reference as a name that links nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const label = readingText(world);
  // The question opens with the word the palette searches for and names nothing, so the hit is
  // found by it and the one text of the hit's status line that names anything is the label.
  const ask = await createAsk(
    world.host.key,
    { options: [{ label }, { label: "Later" }], question: `${READING_LEAD} which reading first?` },
    referenceAgent
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: [label] });
  // The palette finds the ask by the lead word, so it is searchable before the palette searches.
  await searchable(READING_LEAD, "ask", ask.id);

  const dialog = await searchPalette(page);
  const hit = dialog.locator(`#search-option-ask-${ask.id}`);
  await expect(hit).toContainText("Chose");
  // The hit's snippet is a preview, and the answer wrote no text to preview, so the one body the
  // hit renders is the label `Chose …` names, drawn from the tree the hit carries beside it. The
  // row is one button, a `control` host, so it links nothing.
  await expectReadsReferences(hit.locator(RENDERED_BODY), world, "inert");
});

// SLOW(>=2s): the reading world, a comment, and the palette's search answered by Postgres's
// headline.
test("search-result: a result row's snippet draws every form of a stored reference as a name that links nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const comment = await createComment(world.host.key, { body: readingText(world) }, referenceAgent);
  // The palette finds the comment by the lead word, so it is searchable before the palette
  // searches.
  await searchable(READING_LEAD, "comment", comment.id);

  const dialog = await searchPalette(page);
  const hit = dialog.locator(`#search-option-comment-${comment.id}`);
  await expect(hit).toBeVisible();
  // The row is one button, a `control` host, so the snippet links nothing.
  await expectReadsReferences(hit.locator("[data-markdown-preview]"), world, "inert");
});

// SLOW(>=2s): the reading world, a comment, and the cited issue's page drawn with its header's
// backlink panel open.
test("referenced-by-excerpt: a backlink's excerpt draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  // The comment cites the issue its text names by address, so it is one of that issue's
  // backlinks, and the panel lists it by the head of its own body.
  await createComment(world.host.key, { body: readingText(world) }, referenceAgent);

  await page.goto(`/issues/${world.addressed.key}`);
  // What references the issue stands at the foot of the page, under the body (the design's
  // 11.3; 11.4 takes it out of the header and of Details).
  const foot = issueReferencedBy(page);
  await foot.getByRole("button", { name: /^Referenced by/ }).click();
  const panel = foot.getByRole("region", { name: "Referenced by" });
  await expect(panel).toContainText(`Comment · ${world.host.key}`);
  // The one excerpt the renderer draws here: the issue's other backlink is its own spec
  // document, which is listed by its name, a line of text. A head short enough to show whole is
  // a body and a longer one a clamped preview, and both are the renderer's.
  await expectReadsReferences(panel.locator(".dispatch-markdown"), world, "link");
});
