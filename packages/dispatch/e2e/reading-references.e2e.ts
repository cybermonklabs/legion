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
import { openIssueDetails } from "./issue-details";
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
test("body-reference-cards: a body of nothing but references draws each form inline and no card, and a body of one reference its one card", async ({
  page,
}) => {
  const world = await seedReadingWorld();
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

  const turn = conversationTurn(page, "message", message.id);
  await expectReadsForms(turn.locator(RENDERED_BODY), forms, "link");
  await expect(turn.getByRole("region", { name: "References" })).toHaveCount(0);
});

// SLOW(>=2s): the reading world, two messages, and the host's Conversation drawn with the card
test("dispatch-reference-card: a card's two lines draw every form of its target's stored references as names that link nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const target = await createMessage(world.host.key, { body: readingText(world) }, referenceAgent);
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
  await expectReadsReferences(card.locator("[data-markdown-preview]"), world, "inert");
});

// SLOW(>=2s): the reading world, a comment and a message, and the host's Conversation drawn
test("reference-hover-card: the hover card over a reference to a comment draws every form of its stored references as names that link nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const comment = await createComment(world.host.key, { body: readingText(world) }, referenceAgent);
  const card = await hoverCard(page, world, `dispatch://${world.host.key}/comment/${comment.id}`);
  await expectReadsReferences(card, world, "inert");
});

// SLOW(>=2s): the reading world, an ask and a message, and the host's Conversation drawn before
test("reference-hover-card-ask: the hover card over a reference to an ask draws every form of its stored references as names that link nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const ask = await createAsk(world.host.key, { question: readingText(world) }, referenceAgent);
  const card = await hoverCard(page, world, `dispatch://${world.host.key}/ask/${ask.id}`);
  await expectReadsReferences(card, world, "inert");
});

// SLOW(>=2s): the reading world, an ask answered by alice, and the palette's search answered by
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
  await searchable(READING_LEAD, "ask", ask.id);

  const dialog = await searchPalette(page);
  const hit = dialog.locator(`#search-option-ask-${ask.id}`);
  await expect(hit).toContainText("Answered");
  const previews = hit.locator("[data-markdown-preview]");
  await expect(previews).toHaveCount(2);
  await expectReadsReferences(previews.nth(0), world, "inert");
  await expectReadsReferences(previews.nth(1), world, "inert");
});

// SLOW(>=2s): the reading world, an ask answered by alice with one of its options, and the
test("search-ask-chosen-options: an ask hit's chosen option draws every form of a stored reference as a name that links nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const label = readingText(world);
  const ask = await createAsk(
    world.host.key,
    { options: [{ label }, { label: "Later" }], question: `${READING_LEAD} which reading first?` },
    referenceAgent
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: [label] });
  await searchable(READING_LEAD, "ask", ask.id);

  const dialog = await searchPalette(page);
  const hit = dialog.locator(`#search-option-ask-${ask.id}`);
  await expect(hit).toContainText("Chose");
  await expectReadsReferences(hit.locator(RENDERED_BODY), world, "inert");
});

// SLOW(>=2s): the reading world, a comment, and the palette's search answered by Postgres's
test("search-result: a result row's snippet draws every form of a stored reference as a name that links nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const comment = await createComment(world.host.key, { body: readingText(world) }, referenceAgent);
  await searchable(READING_LEAD, "comment", comment.id);

  const dialog = await searchPalette(page);
  const hit = dialog.locator(`#search-option-comment-${comment.id}`);
  await expect(hit).toBeVisible();
  await expectReadsReferences(hit.locator("[data-markdown-preview]"), world, "inert");
});

// SLOW(>=2s): the reading world, a comment, and the cited issue's page drawn with its header's
test("referenced-by-excerpt: a backlink's excerpt draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await createComment(world.host.key, { body: readingText(world) }, referenceAgent);

  await page.goto(`/issues/${world.addressed.key}`);
  await openIssueDetails(page);
  const header = page.getByTestId("issue-header");
  await header.getByRole("button", { name: /^Referenced by/ }).click();
  const panel = header.getByRole("region", { name: "Referenced by" });
  await expect(panel).toContainText(`Comment · ${world.host.key}`);
  await expectReadsReferences(panel.locator(".dispatch-markdown"), world, "link");
});
