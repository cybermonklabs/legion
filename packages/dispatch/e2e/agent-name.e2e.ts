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
import { type AgentOrderSeed, seedAgentOrder } from "./agent-order";
import { setLiveSessions, setSessionLive } from "./agents";
import { openSurface } from "./ask-card";
import { askCard } from "./inbox-pane";
import { settledValue } from "./settled";
import { devices, expect, type Locator, test } from "./test";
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

    // Inbox ask cards: the asker's control, which opens its popover of copy handles and Reaches,
    // stays, and the live link sits beside it, never inside it. The card is the pane's, beside
    // the list from 1280 px and in place of it below, so
    // each question is read on the card its row opens.
    await page.goto("/");
    for (const [askId, id, name, running] of [
      [seeded.runAsk, runId, runCurrent, true],
      [seeded.stopAsk, stopId, stopStamped, false],
    ] as const) {
      const card = await askCard(page, askId);
      await expectAgent(card, id, { name, running });
      const live = card.getByRole("link", {
        exact: true,
        name: `Open live conversation with ${name}`,
      });
      await expect(live).toHaveAttribute("href", livePath(id));
      expect(await live.evaluate((link) => link.closest("button") === null)).toBe(true);
      await expect(
        card.getByRole("button", {
          expanded: false,
          name: new RegExp(name.replace(/[\\^$.*+?()[\]{}|]/g, "\\$&")),
        })
      ).toBeVisible();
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

test("the page reads the agent list once, asks nothing per agent, and shows a rename and a stop without a reload", async ({
  browser,
}) => {
  // The open page learns of a rename and then of a stop only from the shell's 15 s registry
  // poll, which this row's page clock fires: no row-level timeout is needed for it.
  const seeded = await seed();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const registryReads: string[] = [];
    const perAgentReads: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (path === "/api/v1/agents") {
        registryReads.push(path);
      } else if (path.startsWith("/api/v1/agents/")) {
        perAgentReads.push(path);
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
    expect(registryReads).toHaveLength(1);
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
    expect(perAgentReads).toEqual([]);
  } finally {
    await alice.close();
  }
});

// The ask card's provenance line holds the asker's control, which opens the asker's popover, with
// the live link beside it, and the time. On a phone the live link's 44 px touch box leaves the
// asker's name a few letters ("Le…") unless the asker gets a line of its own. The turn is named
// under the question only where it is not the reader's own, so the reader's own
// question names none.
//
// It stayed on the real stack after a measurement, not by the exclusion rules: moved to the
// stubbed layer it read `scrollWidth` 144 against `clientWidth` 116 and failed, because the
// claim is a text measurement and a stubbed page paints before its web fonts have loaded, where
// the real stack's server round trips give them the time. A row whose claim is a width needs a
// settled font, and this layer is faster than that.
test("on a phone the ask card's asker reads its whole name beside the live link, and names no turn of the reader's own @phone", async ({
  browser,
}) => {
  const seeded = await seed();
  const alice = await asUser(browser, "alice", devices["iPhone 13"]);
  try {
    const page = await alice.newPage();
    await page.goto("/");
    // The card of the row the reader opens: below 1280 px it is read in place of the list.
    const card = await askCard(page, seeded.runAsk);
    await expect(card.getByTestId(`turn-${seeded.runAsk}`)).toHaveCount(0);
    await expect(
      card.getByRole("link", { exact: true, name: `Open live conversation with ${runCurrent}` })
    ).toBeVisible();
    const trigger = card.getByRole("button", {
      expanded: false,
      name: /Running agent \(current\)/,
    });
    const name = trigger.locator("[data-ask-asker-name]");
    await expect(name).toHaveText(runCurrent);
    // The asker's whole label, the session's full id with it, is the name's tooltip (a native
    // `title` before the foundation's Tooltip).
    await trigger.hover();
    await expect(page.getByRole("tooltip")).toHaveText(`${runCurrent} · ${runId}`);
    const fits = await name.evaluate((element) => ({
      client: element.clientWidth,
      scroll: element.scrollWidth,
    }));
    expect(fits.scroll, "the asker's name is not cut short").toBeLessThanOrEqual(fits.client);
  } finally {
    await alice.close();
  }
});

/** Read the typed person's own rendered parts, not their DOM order. Soft geometry failures let
 *  the same reversal fault report all three hosts before the row ends. */
async function expectRenderedAgentOrder(
  host: Locator,
  hostName: string,
  seeded: AgentOrderSeed,
  ask: boolean
): Promise<void> {
  const page = host.page();
  const who = host.locator('[data-place="who"]');
  await expect(who, `${hostName}: exactly one shared who place`).toHaveCount(1);
  const agent = who.locator(`[data-agent-name="${seeded.sessionId}"]`);
  await expect(agent, `${hostName}: exactly one typed agent`).toHaveCount(1);
  await expect(agent, `${hostName}: the seeded session stays live`).toHaveAttribute(
    "data-agent-state",
    "running"
  );
  await expect(agent).not.toContainText(seeded.stampedName);
  await agent.scrollIntoViewIfNeeded();
  await page.evaluate(async () => {
    await document.fonts.ready;
  });

  const mark = agent.locator("svg[data-status-mark]");
  const name = ask
    ? agent.getByText(seeded.currentName, { exact: true })
    : agent.getByRole("link", { exact: true, name: seeded.currentName });
  const attribution = agent.getByText("(for alice)", { exact: true });
  await expect(mark, `${hostName}: the running mark keeps its name`).toHaveAccessibleName(
    "Running"
  );
  await expect(mark).toHaveAttribute("data-status-mark", "agent-running");
  await expect(name).toHaveText(seeded.currentName);
  await expect(attribution).toHaveText(" (for alice)");
  const parts: [string, Locator][] = [
    ["state mark", mark],
    ["name", name],
    ["attribution", attribution],
  ];
  if (ask) {
    const live = agent.getByRole("link", {
      exact: true,
      name: `Open live conversation with ${seeded.currentName} (for alice)`,
    });
    await expect(live).toHaveAttribute("href", livePath(seeded.sessionId));
    await expect(
      agent.getByRole("button", { exact: true, name: seeded.currentName }).getByRole("link")
    ).toHaveCount(0);
    parts.push(["live link", live]);
  } else {
    await expect(name).toHaveAttribute("href", livePath(seeded.sessionId));
  }
  for (const [part, element] of parts) {
    await expect(element, `${hostName}: ${part} is visible`).toBeVisible();
  }
  const boxes = await settledValue(`${hostName}: agent boxes`, () =>
    Promise.all(
      parts.map(async ([part, element]) => ({
        part,
        ...(await element.evaluate(
          (node, text) => {
            const box = node.getBoundingClientRect();
            const range = document.createRange();
            range.selectNodeContents(node);
            const fragments = Array.from(
              text ? range.getClientRects() : node.getClientRects(),
              (rect) => ({ bottom: rect.bottom, top: rect.top })
            ).filter((rect) => rect.bottom > rect.top);
            return {
              bottom: box.bottom,
              fragments,
              height: box.height,
              left: box.left,
              right: box.right,
              top: box.top,
              width: box.width,
            };
          },
          part === "name" || part === "attribution"
        )),
      }))
    )
  );
  const failures: string[] = [];
  for (const [index, box] of boxes.entries()) {
    if (box.width <= 0 || box.height <= 0) failures.push(`${box.part} has no rendered area`);
    if (
      box.fragments.length === 0 ||
      Math.max(...box.fragments.map((rect) => rect.top)) >=
        Math.min(...box.fragments.map((rect) => rect.bottom))
    ) {
      failures.push(`${box.part} does not occupy one rendered line band`);
    }
    const previous = boxes[index - 1];
    if (previous !== undefined && box.left <= previous.left) {
      failures.push(`${box.part} is not to the right of ${previous.part}`);
    }
  }
  if (Math.max(...boxes.map((box) => box.top)) >= Math.min(...boxes.map((box) => box.bottom))) {
    failures.push("the agent's parts do not share one rendered line band");
  }
  expect.soft(failures, `${hostName}: observed boxes ${JSON.stringify(boxes)}`).toEqual([]);

  if (ask) {
    const disclosure = agent.getByRole("button", { exact: true, name: seeded.currentName });
    await expect(disclosure, `${hostName}: the name is the closed disclosure`).toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await disclosure.click();
    const copyName = `Copy session ID ${seeded.sessionId}`;
    const handles = page
      .getByRole("dialog")
      .filter({ has: page.getByRole("button", { exact: true, name: copyName }) });
    await expect(
      handles.getByRole("button", { exact: true, name: copyName }),
      `${hostName}: pressing the name opens the session-copy control`
    ).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(handles).toHaveCount(0);
    await expect(disclosure).toHaveAttribute("aria-expanded", "false");
  }
}

// SLOW(>=2s): one attributed seed, three real page views and both askers' copy-handle disclosures.
test("shared agent identities read state, name, attribution and live link in full and compact asks and margin comments", async ({
  browser,
}) => {
  const seeded = await seedAgentOrder();
  expect(seeded.approvalAsk).toMatchObject({ kind: "approval", state: "open" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await test.step("default full blocking AskCard in the Inbox drawer", async () => {
      const { card } = await openSurface(page, "inbox row", {
        artifactId: seeded.artifactId,
        askId: seeded.blockingAsk.id,
        issueKey: seeded.issueKey,
      });
      await expect(card).toHaveAccessibleName("Urgency: Blocking");
      await expectRenderedAgentOrder(card, "full blocking Inbox AskCard", seeded, true);
    });
    await test.step("compact open approval AskCard in Conversation", async () => {
      await page.goto(`/issues/${seeded.issueKey}/conversation`);
      const card = page
        .locator("#issue-conversation-panel")
        .getByTestId(`ask-${seeded.approvalAsk.id}`);
      await expect(card).toHaveAttribute("data-ask-card", seeded.approvalAsk.id);
      await expect(
        card.getByRole("link", { exact: true, name: "spec.md, version 1" })
      ).toBeVisible();
      await expectRenderedAgentOrder(
        card,
        "compact open approval Conversation AskCard",
        seeded,
        true
      );
    });
    await test.step("independent margin comment header", async () => {
      await page.goto(`/issues/${seeded.issueKey}/spec`);
      const thread = await openMarginThread(page, seeded.commentId);
      await expectRenderedAgentOrder(thread, "margin comment ThreadCard header", seeded, false);
    });
  } finally {
    await alice.close();
  }
});
