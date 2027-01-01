/** @stack real each row writes a record through the API and reads it on another record's surface: a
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
import { asUser } from "./users";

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
  browser,
}) => {
  const world = await seedReadingWorld();
  const target = await createMessage(
    world.host.key,
    { body: `The window opens at 2026-03-08T06:30:00Z. ${readingText(world)}` },
    referenceAgent
  );
  const referring = await createMessage(world.host.key, {
    body: `dispatch://${world.host.key}/message/${target.id}`,
  });
  const prefix = "x".repeat(39);
  const longTarget = await createMessage(
    world.host.key,
    { body: `${prefix} 2026-03-08T06:30:00Z (UTC)` },
    referenceAgent
  );
  const longReferring = await createMessage(world.host.key, {
    body: `dispatch://${world.host.key}/message/${longTarget.id}`,
  });

  const reader = await asUser(browser, "alice", {
    locale: "en-US",
    timezoneId: "America/New_York",
  });
  try {
    const page = await reader.newPage();
    await page.goto(`/issues/${world.host.key}/conversation`);
    const card = conversationTurn(page, "message", referring.id)
      .getByRole("region", { name: "References" })
      .getByRole("link");
    await expect(card).toHaveCount(1);
    const stamp = 'time[datetime="2026-03-08T06:30:00Z"]';
    const preview = card.locator("[data-markdown-preview]");
    await expectReadsReferences(preview, world, "inert");
    await expect(card.locator("[data-reference-card-heading]").locator(stamp)).toHaveText(
      "3/8/2026, 1:30:00 AM EST"
    );
    await expect(preview.locator(stamp)).toHaveText("3/8/2026, 1:30:00 AM EST");

    const longCard = conversationTurn(page, "message", longReferring.id).getByRole("region", {
      name: "References",
    });
    await expect(longCard.locator("[data-reference-card-heading]")).toHaveText(`${prefix}…`);
    await expect(longCard.locator("[data-markdown-preview]").locator(stamp)).toHaveText(
      "3/8/2026, 1:30:00 AM EST"
    );
  } finally {
    await reader.close();
  }
});

// SLOW(>=2s): the reading world, a comment and a message, and the host's Conversation drawn
test("reference-hover-card: the hover card over a reference to a comment draws every form of its stored references as names that link nothing", async ({
  browser,
  page,
}) => {
  const world = await seedReadingWorld();
  const comment = await createComment(
    world.host.key,
    { body: `The window opens at 2026-03-08T06:30:00Z. ${readingText(world)}` },
    referenceAgent
  );
  const card = await hoverCard(page, world, `dispatch://${world.host.key}/comment/${comment.id}`);
  await expectReadsReferences(card, world, "inert");
  await expect(card).toContainText("2026-03-08T06:30:00Z");
  await expect(card.locator('time[datetime="2026-03-08T06:30:00Z"]')).toHaveCount(0);

  const message = await createMessage(
    world.host.key,
    { body: "The window opens at 2026-03-08T06:30:00Z." },
    referenceAgent
  );
  const context = await asUser(browser, "alice", {
    locale: "en-US",
    timezoneId: "America/New_York",
  });
  try {
    const reader = await context.newPage();
    const messageCard = await hoverCard(
      reader,
      world,
      `dispatch://${world.host.key}/message/${message.id}`
    );
    const stamp = messageCard.locator('time[datetime="2026-03-08T06:30:00Z"]');
    await expect(stamp).toBeVisible();
    await expect(stamp).toHaveText("3/8/2026, 1:30:00 AM EST");
  } finally {
    await context.close();
  }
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

// SLOW(>=2s): the reading world, three posts, and the palette's search answered by Postgres
test("search-result: a result row's snippet draws every form of a stored reference as a name that links nothing", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const comment = await createComment(world.host.key, { body: readingText(world) }, referenceAgent);
  const agent = await createMessage(
    world.host.key,
    { body: `${READING_LEAD} The agent opens at 2026-03-08T06:30:00Z.` },
    referenceAgent
  );
  const human = await createMessage(world.host.key, {
    body: `${READING_LEAD} The human opens at 2026-03-08T06:30:00Z.`,
  });
  await searchable(READING_LEAD, "comment", comment.id);
  await searchable(READING_LEAD, "message", agent.id);
  await searchable(READING_LEAD, "message", human.id);

  const dialog = await searchPalette(page);
  const hit = dialog.locator(`#search-option-comment-${comment.id}`);
  await expect(hit).toBeVisible();
  await expectReadsReferences(hit.locator("[data-markdown-preview]"), world, "inert");
  const stamp = 'time[datetime="2026-03-08T06:30:00Z"]';
  await expect(dialog.locator(`#search-option-message-${agent.id}`).locator(stamp)).toBeVisible();
  const humanHit = dialog.locator(`#search-option-message-${human.id}`);
  await expect(humanHit).toContainText("2026-03-08T06:30:00Z");
  await expect(humanHit.locator(stamp)).toHaveCount(0);
});

// SLOW(>=2s): the reading world, a comment, and the cited issue's page drawn with its header's
test("referenced-by-excerpt: a backlink's excerpt draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await createComment(world.host.key, { body: readingText(world) }, referenceAgent);
  await createMessage(
    world.host.key,
    { body: `The backlog opens at 2026-03-08T06:30:00Z. See ${world.addressed.key}.` },
    referenceAgent
  );
  await createMessage(world.host.key, {
    body: `The dashboard opens at 2026-03-08T06:30:00Z. See ${world.addressed.key}.`,
  });

  await page.goto(`/issues/${world.addressed.key}`);
  await openIssueDetails(page);
  const header = page.getByTestId("issue-header");
  await header.getByRole("button", { name: /^Referenced by/ }).click();
  const panel = header.getByRole("region", { name: "Referenced by" });
  await expect(panel).toContainText(`Comment · ${world.host.key}`);
  const commentExcerpt = panel.locator(".dispatch-markdown").filter({ hasText: READING_LEAD });
  await expectReadsReferences(commentExcerpt, world, "link");
  const bodies = panel.locator(".dispatch-markdown, [data-markdown-preview]");
  const agentExcerpt = bodies.filter({ hasText: "The backlog opens at" });
  await expect(agentExcerpt.locator('time[datetime="2026-03-08T06:30:00Z"]')).toBeVisible();
  const humanExcerpt = bodies.filter({ hasText: "The dashboard opens at" });
  await expect(humanExcerpt).toContainText("2026-03-08T06:30:00Z");
  await expect(humanExcerpt.locator('time[datetime="2026-03-08T06:30:00Z"]')).toHaveCount(0);
});
