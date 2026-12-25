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
import { createIssue, createMessage, createProject } from "./api";
import { askCard } from "./inbox-pane";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    row: "a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent",
    request: "GET /api/v1/agents/e2e-run-agent/messages",
  },
  {
    project: "stub",
    row: "a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent",
    request: "GET /api/v1/issues/AGT-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent",
    request: "GET /api/v1/me/replies?issue=AGT-1&state=unread",
  },
  {
    project: "stub",
    row: "a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent",
    request:
      "GET /api/v1/reference-reads?read=%2Fapi%2Fv1%2Fasks%2F{uuid}&read=%2Fapi%2Fv1%2Fasks%2F{uuid}",
  },
  {
    project: "stub",
    row: "a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent",
    request: "GET /api/v1/references?kind=part_of&to=dispatch%3A%2F%2FAGT-1%2Fspec",
  },
  {
    project: "stub",
    row: "a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent",
    request: "GET /api/v2/projects/AGT/issues?limit=50&offset=0&status=needs_review",
  },
  {
    project: "stub",
    row: "a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent",
    request: "GET /api/v2/projects/AGT/issues?limit=50&offset=0&status=retro",
  },
  {
    project: "stub",
    row: "a long agent name with no space never widens the Conversation tab",
    request: "GET /api/v1/issues/AGT-1/asks?document={uuid}&include_issue_open=1&state=all",
  },
  {
    project: "stub",
    row: "a long agent name with no space never widens the Conversation tab",
    request: "GET /api/v1/issues/AGT-1/asks?limit=25&order=conversation&state=all&thread=1",
  },
  {
    project: "stub",
    row: "a long agent name with no space never widens the Conversation tab",
    request: "GET /api/v1/issues/AGT-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "a long agent name with no space never widens the Conversation tab",
    request: "GET /api/v1/issues/AGT-1/comments?limit=25&order=conversation",
  },
  {
    project: "stub",
    row: "a long agent name with no space never widens the Conversation tab",
    request: "GET /api/v1/me/replies?issue=AGT-1&state=unread",
  },
  {
    project: "stub",
    row: "a long agent name with no space never widens the Conversation tab",
    request: "PUT /api/v1/me/issues/AGT-1/state",
  },
  {
    project: "stub-phone",
    row: "a tap on a board card's agent link opens the agent rather than dragging the card @phone @phone-only",
    request: "GET /api/v1/agents/e2e-run-agent/messages",
  },
  {
    project: "stub-phone",
    row: "a tap on a board card's agent link opens the agent rather than dragging the card @phone @phone-only",
    request: "GET /api/v1/issues?open=true&project=AGT",
  },
  {
    project: "stub-phone",
    row: "on a phone the ask card's asker still opens its copy handles, and the live link beside it opens the conversation @phone @phone-only",
    request: "GET /api/v1/agents/e2e-run-agent/messages",
  }
);

const test = stubbed(seed);

test.use({ abortsUnanswered });

const longNameTest = stubbed(async () => {
  const title = "INFRA_440_implementer_round_2_resumed_ok";
  await createProject({ key: "AGT", name: "Agents" });
  const issue = await createIssue({ project: "AGT", title: "Long agent name" });
  await setLiveSessions([{ session_id: runId, title }]);
  const root = await createMessage(issue.key, { body: "Root turn" }, writer(runId, title));
  const reply = await createMessage(
    issue.key,
    { body: "Reply turn", in_reply_to: root.id },
    writer(runId, title)
  );
  return { issue: issue.key, reply: reply.id, root: root.id, title };
});

// If this test fails because it is brittle, delete it.
test("on a phone the ask card's asker still opens its copy handles, and the live link beside it opens the conversation @phone @phone-only", async ({
  page,
  scene,
}) => {
  await page.goto("/");
  const card = await askCard(page, scene.runAsk);
  const asker = card.getByRole("button", { expanded: false, name: /Running agent \(current\)/ });
  const live = card.getByRole("link", {
    exact: true,
    name: `Open live conversation with ${runCurrent}`,
  });
  await expect(asker).toBeVisible();
  await expect(live).toBeVisible();
  const [askerBox, liveBox] = await Promise.all([asker.boundingBox(), live.boundingBox()]);
  if (askerBox === null || liveBox === null) {
    throw new Error("the asker button or the live link has no box");
  }
  const overlaps =
    askerBox.x < liveBox.x + liveBox.width &&
    liveBox.x < askerBox.x + askerBox.width &&
    askerBox.y < liveBox.y + liveBox.height &&
    liveBox.y < askerBox.y + askerBox.height;
  expect(overlaps).toBe(false);
  expect(liveBox.height).toBeGreaterThanOrEqual(44);
  const widths = await page.evaluate(() => ({
    client: document.documentElement.clientWidth,
    scroll: document.documentElement.scrollWidth,
  }));
  expect(widths.scroll).toBe(widths.client);

  await asker.tap();
  const handles = page.getByRole("dialog");
  await expect(
    handles.getByRole("button", { name: `Copy session ID ${runId}`, exact: true })
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(handles).toHaveCount(0);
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
      for (const id of [scene.root, scene.reply]) {
        const agent = agentIn(messageTurn(page, id), runId);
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
