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
import { askCard } from "./inbox-pane";
import { devices, expect, test } from "./test";
import { asUser } from "./users";

/**
 * One agent component draws every agent the app shows (dispatch://INFRA-440). What is left here
 * is the rows a recording cannot answer: the margin thread on the live document, the registry's
 * own read count, and a rename and a stop arriving while the page watches. What the component
 * draws over one fixed answer is in `agent-name.stub.e2e.ts`, and the three sessions both files
 * are read over are in `agent-name.ts`.
 */

// SLOW(>=2s): the seed's session writes and four page views - the issue, the Conversation, the
// Inbox and the margin - which are the four places the row holds the component to.
test("Claimed by, a Conversation turn, an Inbox ask card and a margin comment show the agent's current name, whether it runs, and a live link", async ({
  browser,
}) => {
  const seeded = await seed();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();

    // Claimed by: the running holder by its current title with the owner suffix, the stopped
    // holder by the title it stamped.
    await page.goto(`/issues/${seeded.runIssue}`);
    const runClaim = page.getByTestId("issue-claim");
    await expectAgent(runClaim, runId, { hidden: runStamped, name: runCurrent, running: true });
    await expect(agentIn(runClaim, runId)).toContainText(`${runCurrent} (for alice)`);
    await page.goto(`/issues/${seeded.stopIssue}`);
    await expectAgent(page.getByTestId("issue-claim"), stopId, {
      name: stopStamped,
      running: false,
    });

    // Conversation turns, the untitled agent by its short id.
    await page.goto(`/issues/${seeded.runIssue}/conversation`);
    await expectAgent(messageTurn(page, seeded.runMessage), runId, {
      hidden: runStamped,
      name: runCurrent,
      running: true,
    });
    await expectAgent(messageTurn(page, seeded.stopMessage), stopId, {
      name: stopStamped,
      running: false,
    });
    await expectAgent(messageTurn(page, seeded.untitledMessage), untitledId, {
      name: untitledShort,
      running: false,
    });

    // The framed asker's name is its live link, beside the list from 1024 px and in place below.
    await page.goto("/");
    for (const [askId, id, name, running] of [
      [seeded.runAsk, runId, runCurrent, true],
      [seeded.stopAsk, stopId, stopStamped, false],
    ] as const) {
      const byline = (await askCard(page, askId)).locator("[data-ask-byline]");
      const asker = byline.locator(`[data-agent-name="${id}"]`);
      await expect(asker).toHaveCount(1);
      await expectAgent(byline, id, { name, running });
      const live = asker.getByRole("link", { exact: true, name });
      await expect(live).toHaveAttribute("href", livePath(id));
      expect(await live.evaluate((link) => link.closest("button") === null)).toBe(true);
    }

    // Margin comments, each in its opened thread.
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
    // The live page knows only the route's id and the registry, so a stopped agent reads by its
    // short id there; the id in the URL is what says the right conversation opened.
    await expect(page.getByRole("heading", { level: 1 })).toHaveText(stopShort);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the seed's session writes, the Conversation loaded, and two polls moved on the
// page's clock.
test("the page reads its agents' states together, asks nothing per agent, and shows a rename and a stop without a reload", async ({
  browser,
}) => {
  // The open page learns of a rename and then of a stop only from the shell's 15 s registry
  // poll, which this row's page clock fires: no row-level timeout is needed for it.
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
      if (url.pathname === "/api/v1/agents/states") {
        statesReads.push(url);
      } else if (url.pathname === "/api/v1/agents") {
        listReads.push(url.pathname);
      } else if (url.pathname.startsWith("/api/v1/agents/")) {
        perAgentReads.push(url.pathname);
      }
    });
    await page.goto(`/issues/${seeded.runIssue}/conversation`);
    const claim = agentIn(page.getByTestId("issue-claim"), runId);
    await expect(claim).toHaveAttribute("data-agent-state", "running");
    await expect(agentIn(messageTurn(page, seeded.stopMessage), stopId)).toHaveAttribute(
      "data-agent-state",
      "not-running"
    );
    await expect(agentIn(messageTurn(page, seeded.untitledMessage), untitledId)).toBeVisible();
    await expect
      .poll(() => statesReads.at(-1)?.searchParams.getAll("id").sort())
      .toEqual([runId, stopId, untitledId].sort());
    expect(listReads).toEqual([]);
    expect(perAgentReads).toEqual([]);

    // The listener renames the running agent, then drops it: the open page follows both. The page
    // learns of each only on the shell's 15 s registry poll, which the clock fires rather than
    // the row waiting it out; each jump also trips the live socket's own 15 s silence check, so
    // the tab reconnects, which changes neither count below (a reconnect reads no agent).
    await setLiveSessions([{ session_id: runId, title: "Running agent (renamed)" }]);
    await page.clock.fastForward(15_000);
    // TanStack's notifyManager batches its delivery on a zero-delay page timer.
    await page.clock.runFor(1);
    await expect(claim).toContainText("Running agent (renamed)");
    await expect(agentIn(messageTurn(page, seeded.runMessage), runId)).toContainText(
      "Running agent (renamed)"
    );
    await setSessionLive(runId, false);
    await page.clock.fastForward(15_000);
    await page.clock.runFor(1);
    await expect(claim).toHaveAttribute("data-agent-state", "not-running");
    await expect(claim.getByRole("img", { exact: true, name: "Not running" })).toBeVisible();
    expect(listReads).toEqual([]);
    expect(perAgentReads).toEqual([]);
  } finally {
    await alice.close();
  }
});

// The byline draws the live asker name and time. A question waiting on the reader names no turn.
//
// It stayed on the real stack after a measurement, not by the exclusion rules: moved to the
// stubbed layer it read `scrollWidth` 144 against `clientWidth` 116 and failed, because the
// claim is a text measurement and a stubbed page paints before its web fonts have loaded, where
// the real stack's server round trips give them the time. A row whose claim is a width needs a
// settled font, and this layer is faster than that.
test("on a phone the ask card's live asker link reads its whole name and names no turn of the reader's own @phone", async ({
  browser,
}) => {
  const seeded = await seed();
  const alice = await asUser(browser, "alice", devices["iPhone 13"]);
  try {
    const page = await alice.newPage();
    await page.goto("/");
    // Below the split width the card is read in place of its list.
    const card = await askCard(page, seeded.runAsk);
    await expect(card.getByTestId(`turn-${seeded.runAsk}`)).toHaveCount(0);
    const name = card.getByRole("link", { exact: true, name: runCurrent }).first();
    await expect(name).toHaveAttribute("href", /\/agents\/.+\/live$/);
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
