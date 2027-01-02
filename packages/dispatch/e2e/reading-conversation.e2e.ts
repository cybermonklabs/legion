/** @stack real each row writes a record and then reads its own write, as the server resolves it:
 *  the bare key and the address read as the titles of issues the server holds, the party as the
 *  name of a session in the fake registry, and the decision as the person's answer to an ask in
 *  the document; an event pinned in Details' Pinned tab and a history event's line draw through the
 *  renderer */
import { eventItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import { issueProject } from "../web/src/lib/issue-key";
import {
  answerAsk,
  createAsk,
  createComment,
  createHandoff,
  createIssueArtifact,
  getIssueEvents,
  putIssueState,
} from "./api";
import { documentEditor, indexedBlockAsk } from "./editor";
import { marginShell } from "./issue-page";
import {
  daemonOf,
  historyEntries,
  historyItem,
  historyPanel,
  openWholeHistory,
} from "./issue-page-m";
import {
  expectReadsReferences,
  formReadings,
  READING_LEAD,
  readingQuestionBlock,
  readingText,
  scopedTo,
  seedReadingWorld,
} from "./reading-rows";
import { RENDERED_BODY } from "./reference-surfaces";
import { expect, test } from "./test";
import { comment } from "./tree-arrivals";

const readingAgent = {
  actor: { id: "e2e-reading-agent", kind: "session" as const },
  as: "agent" as const,
};

const DECISION = "Which references does the reading name?";
const DECISION_BLOCK = "d-read";

// SLOW(>=2s): seeds the reading world and two comments pinned as events, then loads the spec and opens Details' Pinned tab.
test("pinned-event-body: an event pinned in Details' Pinned tab draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const agentComment = await createComment(
    world.host.key,
    { body: `The agent says 2026-03-08T06:30:00Z. ${readingText(world)}` },
    readingAgent
  );
  const humanComment = await createComment(world.host.key, {
    body: "The human says 2026-03-08T06:30:00Z.",
  });
  const events = (await getIssueEvents(world.host.key)).filter(
    (event) => event.type === "comment.created"
  );
  const agentEvent = events.find((event) => event.payload.id === agentComment.id);
  const humanEvent = events.find((event) => event.payload.id === humanComment.id);
  if (agentEvent === undefined || humanEvent === undefined) {
    throw new Error("the event log did not return both stored comment events");
  }
  expect(agentEvent.actor).toMatchObject(readingAgent.actor);
  expect(humanEvent.actor.kind).toBe("user");
  await putIssueState(
    world.host.key,
    { dismissed: [agentEvent, humanEvent].map((event) => pinnedItemMarker(eventItemId(event))) },
    { login: "alice" }
  );

  await page.goto(`/issues/${world.host.key}/spec`);
  await expect(documentEditor(page)).toBeVisible();
  const margin = marginShell(page).getByTestId("margin-sheet");
  await margin.getByRole("tab", { name: "Pinned" }).click();

  const utc = 'time[datetime="2026-03-08T06:30:00Z"]';
  const pinnedAgent = margin.locator("article").filter({ hasText: "The agent says" });
  await expectReadsReferences(pinnedAgent.locator(RENDERED_BODY), world, "link");
  await expect(pinnedAgent.locator(utc)).toBeVisible();
  const pinnedHuman = margin.locator("article").filter({ hasText: "The human says" });
  await expect(pinnedHuman).toContainText("2026-03-08T06:30:00Z");
  await expect(pinnedHuman.locator(utc)).toHaveCount(0);
});

// SLOW(>=2s): the reading world's seeding and an ask, then one cold load of the history.
test("event-line: a history event's line draws every form of the record's text it quotes through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await createAsk(world.host.key, { question: readingText(world) }, readingAgent);

  await page.goto(`/issues/${world.host.key}/activity`);
  const line = historyEntries(page).filter({ hasText: `asked “${READING_LEAD}` });
  await expect(line).toHaveCount(1);

  await expectReadsReferences(line.locator(".dispatch-markdown"), world, "link");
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
  const placed = await comment(
    world.host.key,
    `dispatch://${world.host.key}`,
    readingText(world),
    false
  );
  const askedAlone: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname === "/api/v1/references") askedAlone.push(url.searchParams.get("to") ?? "");
  });

  await page.goto(`/issues/${world.host.key}/conversation?conversation=tree`);

  const row = page.getByTestId("tree-tab").locator(`[data-tree-row="comment/${placed}"]`);
  await expectReadsReferences(row.locator(`[data-tree-words] ${RENDERED_BODY}`), world, "link");
  const batched = formReadings(world)
    .filter(({ form }) => form === "bare-key" || form === "address")
    .map(({ reference }) => reference);
  expect(
    askedAlone.filter((to) => batched.includes(to)),
    "a reference the page's batched read names was read on its own"
  ).toEqual([]);
});

// SLOW(>=2s): seeds the reading world and a Legion daemon's message, then loads the new issue
test("issue-page-history-turn: an agents' thread turn in the new page's history draws a stored key, an address and a party through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const turn = await createComment(
    world.host.key,
    { body: `${readingText(world)}\n\nThe window opens at 2026-03-08T06:30:00Z.` },
    daemonOf(issueProject(world.host.key))
  );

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

  await page.goto(`/issues/${world.host.key}/conversation`);
  await openWholeHistory(page);

  await expectReadsReferences(
    historyPanel(page).locator('[data-handoff-field="summary"] .dispatch-markdown'),
    world,
    "link"
  );
});
