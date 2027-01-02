/** @stack real margin comment on the live document, plus the fake registry; lands on the live view,
 *  whose frames come from the relay; a registry change after load must reach the open page */
import {
  agentIn,
  expectAgent,
  livePath,
  messageTurn,
  openMarginThread,
  runCurrent,
  runId,
  runStamped,
  seed,
  stopId,
  stopShort,
  stopStamped,
  untitledId,
  untitledShort,
} from "./agent-name";
import { setLiveSessions, setSessionLive } from "./agents";
import { apiPath } from "./api-path";
import { openedTurnThread } from "./editor";
import { askCard, openCardMore } from "./inbox-pane";
import { devices, expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): the seed's session writes and four page views - the issue, the Conversation, the
test("Claimed by, a Conversation turn, an Inbox ask card and a margin comment show the agent's current name, whether it runs, and a live link", async ({
  browser,
}) => {
  const seeded = await seed();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();

    await page.goto(`/issues/${seeded.runIssue}`);
    const runClaim = page.getByTestId("issue-claim");
    await expectAgent(runClaim, runId, { hidden: runStamped, name: runCurrent, running: true });
    await expect(agentIn(runClaim, runId)).toContainText(`${runCurrent} (for alice)`);
    await page.goto(`/issues/${seeded.stopIssue}`);
    await expectAgent(page.getByTestId("issue-claim"), stopId, {
      name: stopStamped,
      running: false,
    });

    await page.goto(`/issues/${seeded.runIssue}/conversation`);
    await expectAgent(await openedTurnThread(page, messageTurn(page, seeded.runMessage)), runId, {
      hidden: runStamped,
      name: runCurrent,
      running: true,
    });
    await expectAgent(await openedTurnThread(page, messageTurn(page, seeded.stopMessage)), stopId, {
      name: stopStamped,
      running: false,
    });
    await expectAgent(
      await openedTurnThread(page, messageTurn(page, seeded.untitledMessage)),
      untitledId,
      { name: untitledShort, running: false }
    );

    await page.goto("/");
    for (const [askId, id, name, running] of [
      [seeded.runAsk, runId, runCurrent, true],
      [seeded.stopAsk, stopId, stopStamped, false],
    ] as const) {
      const card = await askCard(page, askId);
      await expectAgent(card, id, { name, running });
      const live = card
        .locator("[data-ask-byline] [data-byline-name]")
        .getByRole("link", { exact: true, name });
      await expect(live).toBeVisible();
      await expect(live).toHaveAttribute("href", livePath(id));
      expect(await live.evaluate((link) => link.closest("button") === null)).toBe(true);
      const more = card.locator("[data-ask-card-head] [data-ask-more]");
      await expect(more).toHaveAttribute("aria-expanded", "false");
      const handles = await openCardMore(card);
      await expect(
        handles.getByRole("menuitem", { exact: true, name: `Copy session ID ${id}` })
      ).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(handles).toBeHidden();
    }

    await page.goto(`/issues/${seeded.runIssue}/spec`);
    const runThread = await openMarginThread(page, seeded.runComment);
    await expectAgent(runThread, runId, { hidden: runStamped, name: runCurrent, running: true });
    const stopThread = await openMarginThread(page, seeded.stopComment);
    await expectAgent(stopThread, stopId, { name: stopStamped, running: false });
  } finally {
    await alice.close();
  }
});

test("the live link opens that agent's conversation, running or not", async ({ browser }) => {
  const seeded = await seed();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${seeded.runIssue}`);
    const runLink = agentIn(page.getByTestId("issue-claim"), runId).locator(
      `a[href="${livePath(runId)}"]`
    );
    await expect(runLink).toBeVisible();
    await runLink.click();
    await expect(page).toHaveURL(new RegExp(`${livePath(runId)}$`));
    await expect(page.getByRole("heading", { level: 1 })).toHaveText(runCurrent);

    await page.goto(`/issues/${seeded.runIssue}/spec`);
    const stopThread = await openMarginThread(page, seeded.stopComment);
    const stopLink = agentIn(stopThread, stopId).locator(`a[href="${livePath(stopId)}"]`);
    await expect(stopLink).toBeVisible();
    await stopLink.click();
    await expect(page).toHaveURL(new RegExp(`${livePath(stopId)}$`));
    await expect(page.getByRole("heading", { level: 1 })).toHaveText(stopShort);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the seed's session writes, the Conversation loaded, and two polls moved on the
test("the page reads its agents' states together, asks nothing per agent, and shows a rename and a stop without a reload", async ({
  browser,
}) => {
  const seeded = await seed();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const statesReads: URL[] = [];
    const listReads: string[] = [];
    const perAgentReads: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      const path = apiPath(url.pathname);
      if (path === "agents/states") {
        statesReads.push(url);
      } else if (path === "agents") {
        listReads.push(url.pathname);
      } else if (path === "known-sessions" || path?.startsWith("agents/")) {
        perAgentReads.push(url.pathname);
      }
    });
    await page.goto(`/issues/${seeded.runIssue}/conversation`);
    const claim = agentIn(page.getByTestId("issue-claim"), runId);
    await expect(claim).toHaveAttribute("data-agent-state", "running");
    const runTurn = await openedTurnThread(page, messageTurn(page, seeded.runMessage));
    const stopTurn = await openedTurnThread(page, messageTurn(page, seeded.stopMessage));
    const untitledTurn = await openedTurnThread(page, messageTurn(page, seeded.untitledMessage));
    await expect(agentIn(stopTurn, stopId)).toHaveAttribute("data-agent-state", "not-running");
    await expect(agentIn(untitledTurn, untitledId)).toBeVisible();
    await expect
      .poll(() => statesReads.at(-1)?.searchParams.getAll("id").sort())
      .toEqual([runId, stopId, untitledId].sort());
    expect(listReads).toEqual([]);
    expect(perAgentReads).toEqual([]);

    await setLiveSessions([{ session_id: runId, title: "Running agent (renamed)" }]);
    await page.clock.fastForward(15_000);
    await page.clock.runFor(1);
    await expect(claim).toContainText("Running agent (renamed)");
    await expect(agentIn(runTurn, runId)).toContainText("Running agent (renamed)");
    await setSessionLive(runId, false);
    await page.clock.fastForward(15_000);
    await page.clock.runFor(1);
    const stopped = agentIn(messageTurn(page, seeded.runMessage), runId);
    await expect(stopped).toHaveAttribute("data-agent-state", "not-running");
    await expect(stopped.getByRole("img", { exact: true, name: "Not running" })).toBeVisible();
    expect(listReads).toEqual([]);
    expect(perAgentReads).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("on a phone the ask card's asker reads its whole name beside the live link, and names no turn of the reader's own @phone", async ({
  browser,
}) => {
  const seeded = await seed();
  const alice = await asUser(browser, "alice", devices["iPhone 13"]);
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const card = await askCard(page, seeded.runAsk);
    await expect(card.getByTestId(`turn-${seeded.runAsk}`)).toHaveCount(0);
    const name = card
      .locator("[data-ask-byline] [data-byline-name]")
      .getByRole("link", { exact: true, name: runCurrent });
    await expect(name).toBeVisible();
    await expect(name).toHaveAttribute("href", livePath(runId));
    await expect(name).toHaveText(runCurrent);
    const fits = await name.evaluate((element) => ({
      client: element.clientWidth,
      scroll: element.scrollWidth,
    }));
    expect(fits.scroll, "the asker's name is not cut short").toBeLessThanOrEqual(fits.client);
  } finally {
    await alice.close();
  }
});
