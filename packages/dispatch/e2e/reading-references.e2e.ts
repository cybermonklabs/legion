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
import { answerAsk, createAsk, createComment, createIssueArtifact, createMessage } from "./api";
import { openIssueDetails } from "./issue-details";
import { modKey } from "./keyboard-palette";
import {
  excerptCutRecords,
  expectCutReads,
  expectReadsForms,
  expectReadsMath,
  expectReadsReferences,
  formGroups,
  formReadings,
  inlineCutRecord,
  quotedReadingText,
  READING_LEAD,
  type ReadingWorld,
  readingText,
  seedReadingWorld,
} from "./reading-rows";
import { conversationTurn, RENDERED_BODY, referenceAgent } from "./reference-surfaces";
import { searchable } from "./search";
import { SEARCH_CUT_RECORDS } from "./search-cut-records";
import { expect, type Locator, type Page, test } from "./test";

/** Opens search by its keyboard shortcut. The default lead matches reading records,
 *  not any title in the seeded world. */
async function searchPalette(page: Page, query = READING_LEAD): Promise<Locator> {
  await page.goto("/");
  await expect(page.getByRole("button", { name: /^search/i })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  const dialog = page.getByRole("dialog", { name: "Search" });
  await expect(dialog).toBeVisible();
  await page.getByRole("combobox", { name: "Search" }).fill(query);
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
  // A card draws its target's text (`Unfurl.tsx`), so a body of one reference to a message whose
  // text holds the reading math draws that math in its card.
  const target = await createMessage(world.host.key, { body: readingText(world) }, referenceAgent);
  const referring = await createMessage(
    world.host.key,
    { body: `dispatch://${world.host.key}/message/${target.id}` },
    referenceAgent
  );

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
  await expectReadsMath(
    conversationTurn(page, "message", referring.id).getByRole("region", { name: "References" }),
    world
  );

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

/** How many words a hit's snippet holds whole (`pmdoc.SearchSnippetWords`). */
const SNIPPET_WORDS = 24;

/** How many characters of an ask's latest answer its hit shows (`ANSWER_PREVIEW_CHARS`). */
const ANSWER_CHARACTERS = 280;

/** The question each ask of the ask-hit row puts, which holds no reference and no formula. */
const ASK_HIT_QUESTION = "Which goes first?";

// SLOW(>=2s): the reading world, an ask answered by alice for each group of forms, and the
// palette's search answered by Postgres's headline.
test("search-ask-status: an ask hit's snippet and answer draw every form of a stored reference as names that link nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  // An ask is searched by its question and then its answer, and its hit draws two texts of them:
  // the snippet of that pair, a window of words, and under its status line the start of the
  // latest answer (`AskHitStatus`). Each ask's answer is one group of forms whose text both hold
  // whole: few enough words beside the question for the window, few enough characters for the
  // answer's start.
  const groups = formGroups(world, (forms) => {
    const answer = readingText(world, forms);
    const words = `${ASK_HIT_QUESTION} ${answer}`.split(/\s+/u).length;
    return words <= SNIPPET_WORDS && answer.length <= ANSWER_CHARACTERS;
  });
  const asks: string[] = [];
  for (const forms of groups) {
    const ask = await createAsk(world.host.key, { question: ASK_HIT_QUESTION }, referenceAgent);
    const answered = await answerAsk(ask.id, {
      expected_edited_at: null,
      selected: [],
      text: readingText(world, forms),
    });
    expect(answered.answer).not.toBeNull();
    // The palette finds the ask by the lead word of its answer, so it is searchable before the
    // palette searches.
    await searchable(READING_LEAD, "ask", ask.id);
    asks.push(ask.id);
  }
  // One more ask whose answer's start is cut inside its inline formula (`inlineCutRecord`).
  const inlineCut = inlineCutRecord(ANSWER_CHARACTERS);
  const cutAsk = await createAsk(world.host.key, { question: ASK_HIT_QUESTION }, referenceAgent);
  await answerAsk(cutAsk.id, { expected_edited_at: null, selected: [], text: inlineCut.text });
  await searchable(READING_LEAD, "ask", cutAsk.id);

  const dialog = await searchPalette(page);
  for (const [index, forms] of groups.entries()) {
    const hit = dialog.locator(`#search-option-ask-${asks[index] ?? ""}`);
    await expect(hit).toContainText("Answered");
    // The row is one button, a `control` host, so neither text links anything.
    const previews = hit.locator("[data-markdown-preview]");
    await expect(previews).toHaveCount(2);
    await expectReadsReferences(previews.nth(0), world, "inert", forms);
    await expectReadsReferences(previews.nth(1), world, "inert", forms);
  }
  // The answer's start, the hit's second text, is the cut; its snippet is the search-result row's.
  const cutPreviews = dialog.locator(`#search-option-ask-${cutAsk.id} [data-markdown-preview]`);
  await expect(cutPreviews).toHaveCount(2);
  await expectCutReads(
    cutPreviews.nth(1),
    "the answer's start cut inside its inline formula",
    inlineCut.cut
  );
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

// SLOW(>=2s): the reading world, the whole-record comment and six cut records, and the
// palette's searches answered by Postgres's headline.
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

  for (const [name, record] of SEARCH_CUT_RECORDS) {
    const cutComment = await createComment(world.host.key, { body: record.text }, referenceAgent);
    await searchable("anchor", "comment", cutComment.id);
    const cutDialog = await searchPalette(page, "anchor");
    await expectCutReads(
      cutDialog.locator(`#search-option-comment-${cutComment.id} [data-markdown-preview]`),
      `search-result: ${name}`,
      record.cut
    );
  }
});

/** How many runes of a citing block its stored excerpt keeps (`refs/heads.go`'s
 *  `BlockExcerptRunes`). */
const BLOCK_EXCERPT_RUNES = 480;

// SLOW(>=2s): the reading world, a comment for each group of forms and two cut inside a block
// form, and the cited issue's page drawn with its header's backlink panel open.
test("referenced-by-excerpt: a backlink's excerpt draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  // Each comment cites the issue its text names by address, so it is one of that issue's
  // backlinks, and the panel lists it by the stored excerpt of the top-level block that cites, its
  // first 480 runes. Each comment's text is one block quote, the one block that cites, holding
  // every math form: one comment for each group of forms whose whole quote that excerpt holds,
  // and two whose excerpt ends inside a block form.
  const groups = formGroups(
    world,
    (forms) => [...quotedReadingText(world, forms)].length <= BLOCK_EXCERPT_RUNES,
    ["address"]
  );
  for (const forms of groups) {
    await createComment(world.host.key, { body: quotedReadingText(world, forms) }, referenceAgent);
  }
  const cuts = excerptCutRecords(
    `dispatch://${world.addressed.key}`,
    world.addressed.key,
    BLOCK_EXCERPT_RUNES
  );
  for (const { text } of cuts) {
    await createComment(world.host.key, { body: text }, referenceAgent);
  }
  await createIssueArtifact(
    world.host.key,
    { content: readingText(world, ["address"]), name: "cited-reading.md" },
    referenceAgent
  );

  await page.goto(`/issues/${world.addressed.key}`);
  // What references the issue is a row of the header's Details (dispatch://INFRA-5200).
  await openIssueDetails(page);
  const header = page.getByTestId("issue-header");
  await header.getByRole("button", { name: /^Referenced by/ }).click();
  const panel = header.getByRole("region", { name: "Referenced by" });
  await expect(panel).toContainText(`Comment · ${world.host.key}`);
  // The excerpts the renderer draws here: the issue's other backlink is its own spec document,
  // which is listed by its name, a line of text.
  const excerpts = panel.locator(".dispatch-markdown");
  await expect(excerpts).toHaveCount(groups.length + cuts.length + 1);
  for (const forms of groups) {
    // Every group holds the address, so a group's excerpt is found by a link of its own.
    const own = formReadings(world, forms).find(({ form }) => form !== "address");
    if (own === undefined) throw new Error("a fitting excerpt group has no reference of its own");
    const excerpt = excerpts.filter({
      has: page.getByRole("link", { exact: true, name: own.label ?? own.reads }),
    });
    await expectReadsReferences(excerpt, world, "link", forms);
  }
  // A document's backlink is the stored excerpt of the textblock that cites, read in its
  // version's grammar: the first paragraph, which holds the inline formula and no block form.
  await expectReadsReferences(
    panel
      .getByRole("listitem")
      .filter({ has: page.getByRole("link", { name: `Artifact · ${world.host.key}` }) })
      .locator(".dispatch-markdown"),
    { ...world, math: ["inline-formula"] },
    "link",
    ["address"]
  );
  const places = ["the display formula", "the fenced block", "the inline formula"];
  for (const [index, { cut, text }] of cuts.entries()) {
    const word = /\s(([dfi])\2+)[\s.]/u.exec(text)?.[1];
    if (word === undefined) throw new Error("an excerpt cut record has no identifying word");
    await expectCutReads(
      excerpts.filter({ hasText: word }),
      `the excerpt cut inside ${places[index]}`,
      cut
    );
  }
});
