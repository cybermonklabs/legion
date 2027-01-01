/** @stack real each row writes a record and then reads its own write, as the server resolves it:
 *  the bare key and the address read as the titles of issues the server holds, the party as the
 *  name of a session in the fake registry, and the decision as the person's answer to an ask in
 *  the document; the Activity row pins an event and reads it back in the margin */
import type { Locator } from "@playwright/test";

import { issueProject } from "../web/src/lib/issue-key";
import {
  answerAsk,
  createAsk,
  createComment,
  createHandoff,
  createIssueArtifact,
  createMessage,
  getIssueEvents,
} from "./api";
import { indexedBlockAsk } from "./editor";
import { nodeRow, openIssue, READER, rowWords } from "./issue-page-g";
import { daemonOf, historyItem, historyPanel, openWholeHistory } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import {
  expectReadsReferences,
  formReadings,
  READING_LEAD,
  READING_SESSION_ID,
  READING_SESSION_TITLE,
  type ReadingWorld,
  readingQuestionBlock,
  readingText,
  scopedTo,
  seedReadingWorld,
} from "./reading-rows";
import { conversationTurn, expectStatusMark, RENDERED_BODY } from "./reference-surfaces";
import { expect, test } from "./test";

const readingAgent = {
  actor: { id: "e2e-reading-agent", kind: "session" as const },
  as: "agent" as const,
};

const DECISION = "Which references does the reading name?";
const DECISION_BLOCK = "d-read";

// SLOW(>=2s): seeds the reading world and a comment, loads the Activity tab, pins the comment's
test("activity-event-body: a pinned Activity event draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await createComment(
    world.host.key,
    { body: `The comment says 2026-03-08T06:30:00Z. ${readingText(world)}` },
    readingAgent
  );
  const sessionMessage = await createMessage(
    world.host.key,
    { body: "The message says 2026-03-08T06:30:00Z." },
    readingAgent
  );
  const humanMessage = await createMessage(world.host.key, {
    body: "The human says 2026-03-08T06:30:00Z.",
  });
  const events = (await getIssueEvents(world.host.key)).filter(
    (event) => event.type === "message.created"
  );
  const sessionEvent = events.find((event) => event.payload.id === sessionMessage.id);
  const humanEvent = events.find((event) => event.payload.id === humanMessage.id);
  if (sessionEvent === undefined || humanEvent === undefined) {
    throw new Error("Activity did not return both stored message events");
  }
  expect(sessionEvent.actor).toMatchObject(readingAgent.actor);
  expect(humanEvent.actor.kind).toBe("user");

  await page.goto(`/issues/${world.host.key}/activity`);
  const row = page
    .getByRole("list", { name: "Issue activity" })
    .getByRole("listitem")
    .filter({ hasText: "commented" });
  await expect(row).toHaveCount(1);
  await row.getByRole("button", { name: "Pin" }).click();
  await expect(row.getByRole("button", { name: "Unpin" })).toBeVisible();
  const margin = page.getByTestId("margin-sheet");
  await margin.getByRole("tab", { name: "Pinned" }).click();

  await expectReadsReferences(margin.locator("article").locator(RENDERED_BODY), world, "link");
  const utc = 'time[datetime="2026-03-08T06:30:00Z"]';
  const comment = margin.locator("article").filter({ hasText: "The comment says" });
  await expect(comment).toContainText("2026-03-08T06:30:00Z");
  await expect(comment.locator(utc)).toHaveCount(0);

  const activity = page.getByRole("list", { name: "Issue activity" });
  const message = activity.locator(`li[data-event-seq="${sessionEvent.seq}"]`);
  const human = activity.locator(`li[data-event-seq="${humanEvent.seq}"]`);
  await expect(message).toBeVisible();
  await expect(human).toBeVisible();
  await message.getByRole("button", { name: "Pin" }).click();
  const pinnedMessage = margin.locator("article").filter({ hasText: "The message says" });
  await expect(pinnedMessage.locator(utc)).toBeVisible();
  await human.getByRole("button", { name: "Pin" }).click();
  const pinnedHuman = margin.locator("article").filter({ hasText: "The human says" });
  await expect(pinnedHuman).toContainText("2026-03-08T06:30:00Z");
  await expect(pinnedHuman.locator(utc)).toHaveCount(0);
});

// SLOW(>=2s): the reading world's seeding and an ask, then one cold load of the Activity tab;
test("event-line: an Activity event's line draws every form of the record's text it quotes through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await createAsk(world.host.key, { question: readingText(world) }, readingAgent);

  await page.goto(`/issues/${world.host.key}/activity`);
  const line = page
    .getByRole("list", { name: "Issue activity" })
    .getByRole("listitem")
    .filter({ hasText: `asked “${READING_LEAD}` });
  await expect(line).toHaveCount(1);

  await expectReadsReferences(line.locator(".dispatch-markdown"), world, "link");
});

// SLOW(>=2s): seeds the reading world - a project, the fake registry's session, four issues, a
test("conversation-reply: a reply turn draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const root = await createMessage(world.host.key, { body: "Where does the reading start?" });
  const reply = await createMessage(
    world.host.key,
    { body: readingText(world), in_reply_to: root.id },
    readingAgent
  );

  await page.goto(`/issues/${world.host.key}/conversation`);
  const turn = conversationTurn(page, "message", reply.id);
  await expect(turn).toHaveAttribute("data-reply", "");

  await expectReadsReferences(turn.locator(RENDERED_BODY), world, "link");
});

test("conversation-message: a message turn draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const message = await createMessage(world.host.key, { body: readingText(world) }, readingAgent);

  await page.goto(`/issues/${world.host.key}/conversation`);

  await expectReadsReferences(
    conversationTurn(page, "message", message.id).locator(RENDERED_BODY),
    world,
    "link"
  );
});

test("conversation-targeted-message: a message sent to a session draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const message = await createMessage(world.host.key, {
    body: readingText(world),
    delivery: "steer",
    target: `session:${READING_SESSION_ID}`,
  });

  await page.goto(`/issues/${world.host.key}/conversation`);
  const card = conversationTurn(page, "message", message.id);
  await expect(card).toContainText(`Sent to ${READING_SESSION_TITLE} (Send)`);

  await expectReadsReferences(card.locator(RENDERED_BODY), world, "link");
});

test("reply-quote: the quote above a reply draws every form of its parent's references as a name inside its link", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const parent = await createMessage(
    world.host.key,
    { body: `The window opens at 2026-03-08T06:30:00Z. ${readingText(world)}` },
    readingAgent
  );
  const reply = await createMessage(world.host.key, {
    body: "Reading it now.",
    in_reply_to: parent.id,
  });

  await page.goto(`/issues/${world.host.key}/conversation`);
  const quote = conversationTurn(page, "message", reply.id).locator(
    "a[href] [data-markdown-preview]"
  );

  await expectReadsReferences(quote, world, "inert");
  await expect(quote.locator('time[datetime="2026-03-08T06:30:00Z"]')).toBeVisible();
});

// SLOW(>=2s): the reading world's seeding and a handoff, then one cold load of the Conversation
test("conversation-handoff-body: a handoff card's field of words draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await createHandoff(
    world.host.key,
    "implement",
    { phase: "implement", summary: readingText(world) },
    readingAgent.actor
  );

  await page.goto(`/issues/${world.host.key}/conversation`);
  const card = page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li[data-turn]")
    .filter({ has: page.getByText("implement handoff, version 1", { exact: true }) });
  await card.getByRole("button", { name: "Show fields" }).click();

  await expectReadsReferences(
    card.locator('[data-handoff-field="summary"] .dispatch-markdown'),
    world,
    "link"
  );
});

test("issue-decision: a decision's paragraph draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const seeded = await seedReadingWorld();
  const choices = await createIssueArtifact(
    seeded.host.key,
    {
      content: `${readingQuestionBlock()}\n\n:::ask{#${DECISION_BLOCK} urgency="med"}\n${DECISION}\n:::\n`,
      name: "choices.md",
    },
    readingAgent
  );
  const world = await scopedTo(seeded, choices.artifact.id);
  const asked = await indexedBlockAsk(world.host.key, DECISION_BLOCK);
  await answerAsk(
    asked.id,
    { expected_edited_at: null, text: readingText(world) },
    { login: "bob" }
  );

  await page.goto(`/issues/${world.host.key}/decisions`);
  const card = page.getByRole("region", { name: "Your decisions" }).locator("[data-decision]");
  await expect(card.getByRole("heading", { name: DECISION })).toBeVisible();

  await expectReadsReferences(card.locator(`div${RENDERED_BODY}`), world, "link");
});

// SLOW(>=2s): seeds the reading world and the reader's comment, then one cold load of the new
test("node-row-words: a comment's row on the new issue page draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const comment = await createComment(world.host.key, { body: readingText(world) });
  const askedAlone: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname === "/api/v1/references") askedAlone.push(url.searchParams.get("to") ?? "");
  });

  await withIssuePage(page.context(), READER);
  await openIssue(page, world.host.key);

  await expectRowReadsForms(rowWords(nodeRow(page, comment.id)), world);
  const batched = formReadings(world)
    .filter(({ form }) => form === "bare-key" || form === "address" || form === "short-id")
    .flatMap(({ form, reference, written }) =>
      form === "short-id" ? [reference, written] : [reference]
    );
  expect(
    askedAlone.filter((to) => batched.includes(to)),
    "a reference the page's batched read names was read on its own"
  ).toEqual([]);
});

async function expectRowReadsForms(scope: Locator, world: ReadingWorld): Promise<void> {
  for (const { form, label, opens, reads, status, unread, written } of formReadings(world)) {
    const link = scope.getByRole("link", { exact: true, name: label ?? reads });
    await expect(link, `the ${form} is named by its node's name`).toHaveCount(1);
    await expect(link, `the ${form} reads as its node's name`).toHaveText(reads);
    const mark = link.locator("svg[data-status-glyph]");
    if (label === undefined || status === undefined) {
      await expect(mark, `the ${form} draws no status mark`).toHaveCount(0);
    } else {
      await expectStatusMark(mark, status, `the ${form}`);
    }
    const prefix = written.slice(written.lastIndexOf("/") + 1);
    await expect(link, `the ${form} opens its node`).toHaveAttribute(
      "href",
      form === "short-id" ? `/issues/${world.keyed.key}/comments/${prefix}` : opens
    );
    if (unread !== undefined) {
      await expect(scope, `the ${form} is not left as written`).not.toContainText(unread);
    }
  }
  await expect(scope).not.toContainText("dispatch://");
}

// SLOW(>=2s): seeds the reading world and a Legion daemon's message, then loads the new issue
test("issue-page-history-turn: an agents' thread turn in the new page's history draws a stored key, an address and a party through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const turn = await createMessage(
    world.host.key,
    { body: `${readingText(world)}\n\nThe window opens at 2026-03-08T06:30:00Z.` },
    daemonOf(issueProject(world.host.key))
  );

  await withIssuePage(page.context(), READER);
  await page.goto(`/issues/${world.host.key}/conversation`);
  await openWholeHistory(page);

  const body = historyItem(page, turn.id).locator(RENDERED_BODY);
  await expectReadsReferences(body, world, "link");
  await expect(body.locator('time[datetime="2026-03-08T06:30:00Z"]')).toBeVisible();
});

// SLOW(>=2s): seeds the reading world and a handoff, then loads the new issue page at `/activity`,
test("issue-page-history-handoff-body: a handoff's field of words in the new page's history draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await createHandoff(
    world.host.key,
    "implement",
    { phase: "implement", summary: readingText(world) },
    readingAgent.actor
  );

  await withIssuePage(page.context(), READER);
  await page.goto(`/issues/${world.host.key}/conversation`);
  await openWholeHistory(page);

  await expectReadsReferences(
    historyPanel(page).locator('[data-handoff-field="summary"] .dispatch-markdown'),
    world,
    "link"
  );
});
