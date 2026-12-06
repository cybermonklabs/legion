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
import {
  agentIn,
  livePath,
  messageTurn,
  runCurrent,
  runId,
  seed,
  stopId,
  writer,
} from "./agent-name";
import { setLiveSessions } from "./agents";
import { createIssue, createMessage, createProject } from "./api";
import { askCard } from "./inbox-pane";
import { stubbed } from "./stub/stub-test";

/** The file's own three sessions: one running, one stopped, one untitled. */
const test = stubbed(seed);

/** One session whose title has no space in it, on an issue of two turns. */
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

test("on a phone the ask card's ⋯ opens the asker's copy handles, and the asker's name opens its live conversation @phone @phone-only @pr", async ({
  page,
  scene,
}) => {
  await page.goto("/");
  // The card of the row the reader opens, read in place of the list on a phone.
  const card = await askCard(page, scene.runAsk);
  // On `main` a button on the asker's name opened its copy handles, with the live link beside
  // it. In this part the handles stand in the head's "⋯" menu (`AskMoreMenu`), and the asker's
  // name is itself the link to its live view (the design's Part 2, 9.2 rows 2 and 4), as
  // `agent-name.e2e.ts`'s phone row reads the name: so the opener is "⋯", and the live link the
  // name.
  const asker = card.locator("[data-ask-more]").first();
  const live = card.getByRole("link", { exact: true, name: runCurrent }).first();
  await expect(asker).toBeVisible();
  await expect(asker).toHaveAttribute("aria-expanded", "false");
  await expect(live).toBeVisible();
  const [askerBox, liveBox] = await Promise.all([asker.boundingBox(), live.boundingBox()]);
  if (askerBox === null || liveBox === null) {
    throw new Error("the asker's ⋯ or the live link has no box");
  }
  const overlaps =
    askerBox.x < liveBox.x + liveBox.width &&
    liveBox.x < askerBox.x + askerBox.width &&
    askerBox.y < liveBox.y + liveBox.height &&
    liveBox.y < askerBox.y + askerBox.height;
  expect(overlaps).toBe(false);
  // The live link's 44 px press square under a finger: the box `styles.css` draws around the
  // name, which takes no room in the line (`data-byline-name`), read as the press-square audit
  // of `header-ask-card.e2e.ts` reads one, and pressed 21 px above and below the name's middle,
  // where a press lands on the link only if nothing cuts the square.
  const square = await live.evaluate((link) => {
    const box = link.getBoundingClientRect();
    // A drawn box's computed height is its used height, in px.
    const after = getComputedStyle(link, "::after");
    const drawn = after.content !== "none" && after.position === "absolute";
    const middle = { x: box.left + box.width / 2, y: box.top + box.height / 2 };
    const lands = (y: number) => document.elementFromPoint(middle.x, y)?.closest("a") === link;
    return {
      height: Math.max(box.height, drawn ? Number.parseFloat(after.height) : 0),
      landsAbove: lands(middle.y - 21),
      landsBelow: lands(middle.y + 21),
    };
  });
  expect(square.height, "the live link's press square").toBeGreaterThanOrEqual(44);
  expect(
    { above: square.landsAbove, below: square.landsBelow },
    "a press 21 px above or below the live link's middle misses it"
  ).toEqual({ above: true, below: true });
  const widths = await page.evaluate(() => ({
    client: document.documentElement.clientWidth,
    scroll: document.documentElement.scrollWidth,
  }));
  expect(widths.scroll).toBe(widths.client);

  await asker.tap();
  await expect(
    card.getByRole("button", { name: `Copy session ID ${runId}`, exact: true })
  ).toBeVisible();
  // The open menu stands over the card under "⋯"; Escape shuts it, as a reader shuts it, so the
  // name's press reaches the name.
  await page.keyboard.press("Escape");
  await expect(asker).toHaveAttribute("aria-expanded", "false");
  await live.tap();
  await expect(page).toHaveURL(new RegExp(`${livePath(runId)}$`));
});

// The narrow-screen half of the registry walk in `agent-name.e2e.ts`: the claim chip and the
// agent turns carry a session's whole name, and on a phone that name is the widest thing the
// Conversation draws, so this is where one that cannot wrap would widen the page.
test("a claimed issue's Conversation fits a phone screen with its agent turns @phone @phone-only @pr", async ({
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.runIssue}/conversation`);
  await expect(agentIn(page.getByTestId("issue-claim"), runId)).toHaveAttribute(
    "data-agent-state",
    "running"
  );
  await expect(agentIn(messageTurn(page, scene.stopMessage), stopId)).toBeVisible();
  const widths = await page.evaluate(() => ({
    client: document.documentElement.clientWidth,
    scroll: document.documentElement.scrollWidth,
  }));
  expect(widths.scroll).toBe(widths.client);
});

test("a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent @pr", async ({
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

// A board card is itself a drag handle, so the agent link inside it has to navigate under a
// finger rather than lifting the card. The keyboard walk above cannot see that; only a real tap
// can, so it is a phone row of its own.
test("a tap on a board card's agent link opens the agent rather than dragging the card @phone @phone-only @pr", async ({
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

// A session title is free text (claim.e2e.ts), and a title with no space in it - an id, a
// snake_case name - is common. Where the component draws the author of a Conversation turn or
// reply, such a name must wrap or shorten inside the turn and never widen the page, as the claim
// chip, the Inbox ask card and the margin already hold at both widths.
longNameTest(
  "a long agent name with no space never widens the Conversation tab @pr",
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
