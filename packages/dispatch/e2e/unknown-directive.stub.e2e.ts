/** @stack stub
 *  A directive the schema does not know, drawn wherever the page draws a body: what the renderer
 *  does with one fixed answer, so it runs against a recording
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 */
import { expect } from "@playwright/test";

import { createAsk, createComment, createIssue, createMessage, createProject } from "./api";
import { seedDecisionMessage } from "./decision-bodies";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    row: "Conversation draws an unknown or broken block as formatted markdown with its fence lines as text, in a comment, a message and an ask, after a lone carriage return and after a byte-order mark",
    request: "GET /api/v1/issues/CORE-1/asks?document={uuid}&include_issue_open=1&state=all",
  },
  {
    project: "stub",
    row: "Conversation draws an unknown or broken block as formatted markdown with its fence lines as text, in a comment, a message and an ask, after a lone carriage return and after a byte-order mark",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  }
);

const agent = {
  actor: { id: "e2e-directive-agent", kind: "session" as const },
  as: "agent" as const,
};

const unknownContainer = "Some **bold** text\n\n:::note\nA note with **inner** words\n:::\n";

const brokenTypedBlocks = {
  ask: {
    body: "Lead **bold**\n\n:::ask{#a1}\n# A heading\n\nBody text\n:::\n",
    lines: [":::ask{#a1}", "A heading", "Body text"],
  },
  message: {
    body: "Lead **bold**\n\n::::ask\nWhich option?\n\n- first\n\n:::note\nA note line\n:::\n::::\n",
    lines: ["::::ask", "Which option?", "first", ":::note", "A note line"],
  },
};

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Unknown directive" });
  const container = {
    ask: (await createAsk(issue.key, { question: unknownContainer }, agent)).id,
    comment: (await createComment(issue.key, { body: unknownContainer }, agent)).id,
    message: (await createMessage(issue.key, { body: unknownContainer }, agent)).id,
  };
  const brokenAsk = await createAsk(issue.key, { question: brokenTypedBlocks.ask.body }, agent);
  const brokenMessage = await seedDecisionMessage({
    author: agent.actor,
    body: brokenTypedBlocks.message.body,
    issueKey: issue.key,
  });
  const loneCarriageReturn = await createMessage(
    issue.key,
    { body: "Lead **bold**\n\n:::a\rbody words\r:::\n\nAfter" },
    agent
  );
  const byteOrderMark = await createMessage(
    issue.key,
    { body: "\ufeffLead **bold**\n\n:::a\nbody words\n:::\n\nAfter" },
    agent
  );
  return {
    broken: [
      { lines: brokenTypedBlocks.ask.lines, turn: `ask:${brokenAsk.id}` },
      { lines: brokenTypedBlocks.message.lines, turn: `message:${brokenMessage}` },
    ],
    container,
    issue: issue.key,
    stored: [loneCarriageReturn.id, byteOrderMark.id],
  };
});

test.use({ abortsUnanswered });

// SLOW(>=2s): 2.7 s on replay - seven cards are read behind one page load: a comment, a message
test("Conversation draws an unknown or broken block as formatted markdown with its fence lines as text, in a comment, a message and an ask, after a lone carriage return and after a byte-order mark", async ({
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.issue}/conversation`);

  for (const [kind, id] of Object.entries(scene.container)) {
    const card = page.locator(`[data-turn="${kind}:${id}"]`);
    await expect(card).toHaveCount(1);
    await expect(card.locator("strong").filter({ hasText: /^bold$/ })).toBeVisible();
    await expect(card.locator("strong").filter({ hasText: /^inner$/ })).toBeVisible();
    await expect(card).toContainText(":::note");
    await expect(card).toContainText(/words\s*:::/);
    await expect(card).not.toContainText("**");
    await expect(card.locator("[data-markdown-fallback]")).toHaveCount(0);
  }

  for (const { lines, turn } of scene.broken) {
    const card = page.locator(`[data-turn="${turn}"]`);
    await expect(card).toHaveCount(1);
    await expect(card.locator("strong").filter({ hasText: /^bold$/ })).toBeVisible();
    for (const line of lines) {
      await expect(card).toContainText(line);
    }
    await expect(card.locator("[data-markdown-fallback]")).toHaveCount(0);
  }

  for (const message of scene.stored) {
    const card = page.locator(`[data-turn="message:${message}"]`);
    await expect(card).toHaveCount(1);
    await expect(card.locator("strong").filter({ hasText: /^bold$/ })).toBeVisible();
    for (const line of [":::a", "body words", ":::", "After"]) {
      await expect(card.locator("p").filter({ hasText: new RegExp(`^${line}$`) })).toHaveCount(1);
    }
    await expect(card.locator("[data-markdown-fallback]")).toHaveCount(0);
  }
});
