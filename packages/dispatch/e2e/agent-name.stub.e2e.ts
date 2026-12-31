/** @stack stub
 *  The agent component as the page draws one fixed answer: the ask card's asker on a phone,
 *  the width a claimed Conversation keeps, the keys and taps that open a claimed issue or its
 *  agent, and a name with no space in it.
 *
 *  Each reads what the browser does - a box, a width, an address - so each runs against a
 *  recording rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed
 *  layer"). The rows that read the margin on the live document, that count the registry's reads,
 *  and that watch a rename and a stop arrive stayed in `agent-name.e2e.ts`.
 */
import { expect } from "@playwright/test";
import { agentIn, livePath, messageTurn, runCurrent, runId, seed, writer } from "./agent-name";
import { setLiveSessions } from "./agents";
import { createComment, createIssue, createProject } from "./api";
import { openedTurnThread } from "./editor";
import { askCard } from "./inbox-pane";
import { knownMisses } from "./stub/known-misses";
import { markIssuesRead } from "./stub/read-issues";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    request: "GET //stub/api/v2/agents/e2e-run-agent/comments",
    row: "a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent",
  },
  {
    project: "stub",
    request:
      "GET //stub/api/v1/reference-reads?read=%2Fapi%2Fv1%2Fasks%2Fb0bf3d57-fbd9-491f-913a-1423018d9713&read=%2Fapi%2Fv1%2Fasks%2Fa076235d-143a-4a4c-a325-5bf2fc6ddd5a",
    row: "a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent",
  },
  {
    project: "stub",
    request:
      "PUT //stub/api/v1/me/documents/b77c2741-66a1-4ecd-be1e-de6f53df8774/read body:2430f1a2ad2982d0067885488a4c89e21ad1d7c83b115ba8f1b20acc88dfaea8",
    row: "a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent",
  },
  {
    project: "stub-phone",
    request: "GET //stub/api/v2/agents/e2e-run-agent/comments",
    row: "a tap on a board card's agent link opens the agent rather than dragging the card @phone @phone-only",
  },
  {
    project: "stub-phone",
    request: "GET //stub/api/v1/issues?open=true&project=AGT",
    row: "a tap on a board card's agent link opens the agent rather than dragging the card @phone @phone-only",
  },
  {
    project: "stub-phone",
    request: "GET //stub/api/v2/agents/e2e-run-agent/comments",
    row: "on a phone the ask card's More opens the asker's copy handles, and the asker's name opens the agent's live page @phone @phone-only",
  },
  {
    project: "stub",
    request:
      "PUT //stub/api/v1/me/issues/AGT-1/state body:c67889f562dd9540d8fb615c1e9f970cdf981f82d0ec457764278528e97543d8",
    row: "a long agent name with no space never widens the Conversation tab",
  }
);

const test = stubbed(seed);

test.use({ abortsUnanswered });

const longNameTest = stubbed(async () => {
  const title = "INFRA_440_implementer_round_2_resumed_ok";
  await createProject({ key: "AGT", name: "Agents" });
  const issue = await createIssue({ project: "AGT", title: "Long agent name" });
  await setLiveSessions([{ session_id: runId, title }]);
  const root = await createComment(issue.key, { body: "Root turn" }, writer(runId, title));
  const reply = await createComment(
    issue.key,
    { body: "Reply turn", reply_to: root.id },
    writer(runId, title)
  );
  await markIssuesRead([issue.key]);
  return { issue: issue.key, reply: reply.id, root: root.id, title };
});

longNameTest.use({ abortsUnanswered });

// If this test fails because it is brittle, delete it.
test("on a phone the ask card's More opens the asker's copy handles, and the asker's name opens the agent's live page @phone @phone-only", async ({
  page,
  scene,
}) => {
  await page.goto("/");
  const card = await askCard(page, scene.runAsk);
  const live = card
    .locator("[data-ask-byline] [data-byline-name]")
    .getByRole("link", { exact: true, name: runCurrent });
  const more = card.locator("[data-ask-card-head] [data-ask-more]");
  await expect(live).toBeVisible();
  await expect(more).toBeVisible();
  await expect(more).toHaveAttribute("aria-expanded", "false");
  const [moreBox, liveBox] = await Promise.all([more.boundingBox(), live.boundingBox()]);
  if (moreBox === null || liveBox === null) {
    throw new Error("the head's More or the asker's live link has no box");
  }
  const overlaps =
    moreBox.x < liveBox.x + liveBox.width &&
    liveBox.x < moreBox.x + moreBox.width &&
    moreBox.y < liveBox.y + liveBox.height &&
    liveBox.y < moreBox.y + moreBox.height;
  expect(overlaps).toBe(false);
  expect(liveBox.height).toBeGreaterThanOrEqual(44);
  const widths = await page.evaluate(() => ({
    client: document.documentElement.clientWidth,
    scroll: document.documentElement.scrollWidth,
  }));
  expect(widths.scroll).toBe(widths.client);

  await more.tap();
  await expect(more).toHaveAttribute("aria-expanded", "true");
  const handles = card.locator("[data-ask-card-head] [data-ask-more-menu]");
  await expect(
    handles.getByRole("menuitem", { name: `Copy session ID ${runId}`, exact: true })
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(handles).toBeHidden();
  await live.tap();
  await expect(page).toHaveURL(new RegExp(`${livePath(runId)}$`));
});

// If this test fails because it is brittle, delete it.
test("a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1920 });
  await page.goto("/projects/AGT");
  await page.getByRole("button", { name: "Board" }).click();
  const card = page.locator(`[data-board-card="${scene.runIssue}"]`);
  const cardAgent = agentIn(card, runId);
  await expect(cardAgent).toHaveAttribute("data-agent-state", "running");
  const cardLink = cardAgent.locator(`a[href="${livePath(runId)}"]`);
  await card.focus();
  await page.keyboard.press("o");
  await expect(page).toHaveURL(new RegExp(`/issues/${scene.runIssue}$`));
  await page.goBack();
  await card.focus();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(new RegExp(`/issues/${scene.runIssue}$`));
  await page.goBack();
  await cardLink.click();
  await expect(page).toHaveURL(new RegExp(`${livePath(runId)}$`));

  await page.goto("/projects/AGT");
  await page.getByRole("button", { name: "List" }).click();
  const row = page
    .getByRole("table", { name: "Project issues table" })
    .locator(`[data-issue-row="${scene.runIssue}"]`);
  await expect(agentIn(row, runId)).toHaveAttribute("data-agent-state", "running");
  await row.focus();
  await page.keyboard.press("o");
  await expect(page).toHaveURL(new RegExp(`/issues/${scene.runIssue}$`));
  await page.goBack();
  await row.focus();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(new RegExp(`/issues/${scene.runIssue}$`));
  await page.goBack();
  await agentIn(row, runId)
    .locator(`a[href="${livePath(runId)}"]`)
    .click();
  await expect(page).toHaveURL(new RegExp(`${livePath(runId)}$`));
});

// If this test fails because it is brittle, delete it.
test("a tap on a board card's agent link opens the agent rather than dragging the card @phone @phone-only", async ({
  page,
  scene,
}) => {
  await page.goto("/projects/AGT");
  await page.getByRole("button", { name: "Board" }).click();
  const card = page.locator(`[data-board-card="${scene.runIssue}"]`);
  const cardLink = agentIn(card, runId).locator(`a[href="${livePath(runId)}"]`);
  await expect(cardLink).toBeVisible();
  await cardLink.tap();
  await expect(page).toHaveURL(new RegExp(`${livePath(runId)}$`));
});

// If this test fails because it is brittle, delete it.
longNameTest(
  "a long agent name with no space never widens the Conversation tab",
  async ({ page, scene }) => {
    for (const { height, width } of [
      { height: 844, width: 390 },
      { height: 900, width: 1280 },
    ]) {
      await page.setViewportSize({ height, width });
      await page.goto(`/issues/${scene.issue}/conversation`);
      const thread = await openedTurnThread(page, messageTurn(page, scene.root));
      const authors = [agentIn(thread, runId), agentIn(thread.locator("li[data-reply]"), runId)];
      for (const agent of authors) {
        await expect(agent).toHaveAttribute("data-agent-state", "running");
        await expect(agent.getByRole("link", { name: scene.title })).toBeVisible();
      }
      const widths = await page.evaluate(() => ({
        clientWidth: document.documentElement.clientWidth,
        scrollWidth: document.documentElement.scrollWidth,
      }));
      expect(widths.scrollWidth, `page width at ${width}px`).toBe(widths.clientWidth);
      expect(widths.clientWidth, `layout viewport at ${width}px`).toBeLessThanOrEqual(width);
    }
  }
);
