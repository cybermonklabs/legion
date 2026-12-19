/** @stack real
 * The Dispatch live socket answers each watch with that session's replay.
 * The budget check counts live subscriptions while panes mount, close and reopen. */

import { AGENT_STREAM_LIMITS } from "@legion/contracts/agent-stream";

import {
  agentLink,
  expectOrder,
  expectPane,
  liveAddress,
  openAtSide,
  openColumn,
  openRow,
  openRows,
  pane,
  seedWorkspaceAgents,
} from "./agent-workspace";
import { agentStreamConversationAtLimit, putAgentState, seedAgentStreamConversations } from "./api";
import { type LiveSockets, watchLiveSockets } from "./live-socket-watch";
import { drawnLiveViews, keepEveryViewAwake, readLiveViews, watchViewRestore } from "./live-views";
import { openAgentFromRail } from "./rail";
import { expect, type Locator, test } from "./test";

const LAST_TURN = AGENT_STREAM_LIMITS.historyMessages - 1;
const VIEW_WORD = /^(live|live 30s|asleep)$/;

function agentSubscriptions(sockets: LiveSockets) {
  const active = new Map<string, string>();
  let peak = 0;
  for (const frame of sockets.sent) {
    if (frame.type === "subscribe" && frame.view.kind === "agent") {
      active.set(frame.sub, frame.view.session_id);
      peak = Math.max(peak, active.size);
    } else if (frame.type === "unsubscribe") {
      active.delete(frame.sub);
    }
  }
  return { active: [...active.values()].sort(), peak };
}

async function expectFullReplay(view: Locator) {
  const turns = view.getByTestId("agent-thread").locator("[data-message-id]");
  await expect(turns).toHaveCount(AGENT_STREAM_LIMITS.historyMessages);
  await expect(turns.last()).toContainText(`Turn ${LAST_TURN}:`);
}

declare global {
  interface Window {
    __workspacePeakDrawn: number;
  }
}

// SLOW(>=2s): nine streams replay 200 turns each, including replays into both panes and a timed wake.
test("c3 the workspace never draws or subscribes to more than two conversations", async ({
  page,
}, testInfo) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  const agents = await seedWorkspaceAgents(9);
  const [first, , wake] = agents;
  const eighth = agents[7];
  const ninth = agents[8];
  const bytes = Buffer.byteLength(JSON.stringify(agentStreamConversationAtLimit(first.id)));
  expect(bytes, "The replay must exercise the byte cap as well as the message cap").toBeGreaterThan(
    AGENT_STREAM_LIMITS.historyBytes * 0.95
  );
  expect(bytes).toBeLessThanOrEqual(AGENT_STREAM_LIMITS.historyBytes);
  await seedAgentStreamConversations(agents.map(({ id }) => id));
  for (const { id } of agents) await putAgentState(id, { pinned: true });

  // This only changes the product's sleep rule. The same actions and peak assertions run either way.
  if (process.env.DISPATCH_E2E_NO_VIEW_SLEEP === "1") await keepEveryViewAwake(page);
  await page.addInitScript(() => {
    window.__workspacePeakDrawn = 0;
    new MutationObserver(() => {
      window.__workspacePeakDrawn = Math.max(
        window.__workspacePeakDrawn,
        document.querySelectorAll('[data-testid="agent-live-view"]').length
      );
    }).observe(document, { childList: true, subtree: true });
  });
  const sockets = watchLiveSockets(page);
  const left = pane(page, "left");
  const right = pane(page, "right");
  const column = openColumn(page);
  await page.goto(liveAddress(first));
  await expect(
    column,
    "The live route must list open agents before a split can be tested"
  ).toBeVisible();
  await expectPane(left, first);
  await expectFullReplay(left);
  for (const agent of agents.slice(1, 8)) {
    await openAgentFromRail(page, agent.id);
    await expectPane(left, agent);
    await expectFullReplay(left);
  }
  await expectOrder(column, agents.slice(0, 8));
  const single = await readLiveViews(page);
  const singleAgentIds = agentSubscriptions(sockets).active;
  const singleWords = await openRows(column).getByText(VIEW_WORD).allTextContents();

  await openAtSide(column, first).click();
  await expectPane(right, first);
  await expectFullReplay(right);
  const split = await readLiveViews(page);
  const splitAgentIds = agentSubscriptions(sockets).active;
  const splitWords = await openRows(column).getByText(VIEW_WORD).allTextContents();

  await expect(right).toHaveAttribute("data-active-pane", "true");
  await openAgentFromRail(page, ninth.id);
  await expect(right).toHaveAttribute("data-session-id", ninth.id);
  // Read the old pane's state before waiting for the new pane's replay.
  const afterReplace = await readLiveViews(page);
  const replacedWord = await openRow(column, first).getByText(VIEW_WORD).textContent();
  await expectPane(left, eighth);
  await expectFullReplay(right);
  await expectOrder(column, agents);
  const replacementAgentIds = agentSubscriptions(sockets).active;

  await right.getByRole("button", { name: "Close right pane" }).click();
  await expect(right).toHaveCount(0);
  await expectOrder(column, agents.slice(0, 8));
  await expect.poll(() => agentSubscriptions(sockets).active).not.toContain(ninth.id);
  const afterClose = await readLiveViews(page);
  const wire = agentSubscriptions(sockets);
  const peakDrawn = await page.evaluate(() => window.__workspacePeakDrawn);
  const budget = { peakDrawn, peakAgentSubscriptions: wire.peak };
  await testInfo.attach("workspace budget", {
    body: JSON.stringify({
      bytes,
      ...budget,
      single,
      singleWords,
      split,
      splitWords,
      afterReplace,
      replacedWord,
      afterClose,
    }),
    contentType: "application/json",
  });
  expect(budget, "Peak live-budget counts across open, split, replace and close").toEqual({
    peakDrawn: 2,
    peakAgentSubscriptions: 2,
  });
  expect(sockets.opened, "all panes must share one live socket").toHaveLength(1);
  expect(sockets.open.size).toBe(1);
  expect(single.agentSubscriptions).toBe(2);
  expect(singleWords).toEqual([...Array(6).fill("asleep"), "live 30s", "live"]);
  expect(singleAgentIds).toEqual([agents[6].id, eighth.id]);
  expect(split.agentSubscriptions).toBe(2);
  expect(splitWords).toEqual(["live", ...Array(6).fill("asleep"), "live"]);
  expect(splitAgentIds).toEqual([first.id, eighth.id]);
  expect(
    afterReplace.views[first.id]?.state,
    "The replaced pane must sleep before the new replay"
  ).toBe("asleep");
  expect(replacedWord, "The replaced row must already say asleep").toBe("asleep");
  expect(replacementAgentIds).toEqual([eighth.id, ninth.id]);
  expect(afterClose.agentSubscriptions).toBe(1);
  expect(wire.active).toEqual([eighth.id]);
  await expect(drawnLiveViews(page)).toHaveCount(1);

  await expect(openRow(column, wake).getByText("asleep", { exact: true })).toBeVisible();
  const readWake = await watchViewRestore(page, wake.id, `m${LAST_TURN}`);
  await agentLink(openRow(column, wake), wake).click();
  await expectPane(left, wake);
  await expectFullReplay(left);
  await expect(
    left.getByTestId("agent-thread").locator(`[data-message-id="m${LAST_TURN}"]`)
  ).toBeInViewport();
  const timing = await readWake();
  await testInfo.attach("sleeping conversation wake", {
    body: JSON.stringify(timing),
    contentType: "application/json",
  });
  expect(agentSubscriptions(sockets).peak).toBe(2);
  expect(await page.evaluate(() => window.__workspacePeakDrawn)).toBe(2);
  expect(
    timing.totalMs,
    "The last turn of the sleeping conversation must reappear within 500 ms"
  ).toBeLessThan(500);
});
