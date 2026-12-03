/** Dispatch stores unread replies and read marks while the browser is open.
 * The state check drives those writes from two visible panes and leaves a sleeping pane unread. */

import {
  agentLink,
  composer,
  expectPane,
  liveAddress,
  openAtSide,
  openColumn,
  openRow,
  pane,
  seedWorkspaceAgents,
} from "./agent-workspace";
import { seedUnreadReply } from "./agents";
import { getAgentStates, publishAgentStreamFrame, putAgentState } from "./api";
import { drawnLiveViews } from "./live-views";
import { openAgentFromRail } from "./rail";
import { expect, type Locator, type Page, test } from "./test";

const TURNS = 48;

function topTurn(thread: Locator): Promise<{ id: string; offset: number } | null> {
  return thread.evaluate((element) => {
    const top = element.getBoundingClientRect().top;
    for (const turn of element.querySelectorAll("[data-message-id]")) {
      const box = turn.getBoundingClientRect();
      const id = turn.getAttribute("data-message-id");
      if (id !== null && box.bottom > top && box.top < top + element.clientHeight) {
        return { id, offset: box.top - top };
      }
    }
    return null;
  });
}

async function readBack(page: Page, view: Locator, wheel: number) {
  const thread = view.getByTestId("agent-thread");
  await expect(thread.locator("[data-message-id]")).toHaveCount(TURNS);
  await expect
    .poll(() =>
      thread.evaluate((element) => element.scrollHeight - element.scrollTop - element.clientHeight)
    )
    .toBeLessThan(8);
  const latest = await topTurn(thread);
  if (latest === null) throw new Error("The transcript must draw a turn at the live end");
  await thread.hover();
  await page.mouse.wheel(0, -wheel);
  await expect(view.getByRole("button", { name: /^Jump to latest/ })).toBeVisible();
  await expect.poll(async () => (await topTurn(thread))?.id).not.toBe(latest.id);
  const place = await topTurn(thread);
  if (place === null) throw new Error("Scrolling back must leave a turn in view");
  return place;
}

async function expectDraftAndPlace(
  view: Locator,
  draft: string,
  place: { id: string; offset: number }
) {
  await expect(composer(view)).toHaveValue(draft);
  await expect(view.getByRole("button", { name: /^Jump to latest/ })).toBeVisible();
  await expect
    .poll(() => topTurn(view.getByTestId("agent-thread")))
    .toEqual({ id: place.id, offset: expect.closeTo(place.offset, 0) });
}

// SLOW(>=2s): scroll two replays, replace and wake a pane, store real replies, reload, and go Back.
test("c5 each pane keeps its draft and reading place, marks its replies, and follows the address", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  const agents = await seedWorkspaceAgents(4);
  const [first, second, replacement, sleeping] = agents;
  await Promise.all(
    agents.map(({ id, name }) =>
      publishAgentStreamFrame(
        id,
        {
          frames: Array.from({ length: TURNS }, (_, index) => ({
            kind: "message",
            message: {
              at: 1_000 + index * 1_000,
              id: `m${index}`,
              parts: [{ text: `${name}, turn ${index}.`, type: "text" }],
              role: index % 2 === 0 ? "user" : "assistant",
              streaming: false,
            },
            seq: index + 1,
            v: 1,
          })),
          session_id: id,
          v: 1,
        },
        "replay"
      )
    )
  );
  for (const { id } of agents) await putAgentState(id, { pinned: true });

  const left = pane(page, "left");
  const right = pane(page, "right");
  const column = openColumn(page);
  await page.goto("/");
  await openAgentFromRail(page, first.id);
  await expect(column, "The live route must list the agents needed for a split").toBeVisible();
  for (const agent of [second, replacement, sleeping, first]) {
    await openAgentFromRail(page, agent.id);
    await expectPane(left, agent);
  }

  const firstDraft = "Check the first change before sending.";
  const secondDraft = "Compare the second result before sending.";
  await composer(left).fill(firstDraft);
  const firstPlace = await readBack(page, left, 700);
  await openAtSide(column, second).click();
  await expectPane(right, second);
  await composer(right).fill(secondDraft);
  const secondPlace = await readBack(page, right, 1_300);
  expect(firstPlace.id, "the two readers stopped at different turns").not.toBe(secondPlace.id);
  await expectDraftAndPlace(left, firstDraft, firstPlace);
  await expectDraftAndPlace(right, secondDraft, secondPlace);
  await expect(page).toHaveURL(liveAddress(first, second));
  await expect(page).toHaveTitle(second.name);
  await left.focus();
  await expect(page).toHaveTitle(first.name);
  await right.focus();
  await expect(page).toHaveTitle(second.name);

  await right.getByRole("button", { name: "Move to left pane" }).click();
  await expect(page).toHaveURL(liveAddress(second, first));
  await expectDraftAndPlace(left, secondDraft, secondPlace);
  await expectDraftAndPlace(right, firstDraft, firstPlace);

  await left.focus();
  await openAtSide(column, replacement).click();
  await expectPane(right, replacement);
  await expect(openRow(column, first).getByText("asleep", { exact: true })).toBeVisible();
  await expect(
    drawnLiveViews(page).and(page.locator(`[data-session-id="${first.id}"]`))
  ).toHaveCount(0);
  await agentLink(openRow(column, first), first).click();
  await expectPane(right, first);
  await expectDraftAndPlace(right, firstDraft, firstPlace);
  await expectDraftAndPlace(left, secondDraft, secondPlace);

  const jumpRight = right.getByRole("button", { name: /^Jump to latest/ });
  await jumpRight.click();
  await expect(jumpRight).toHaveCount(0);
  await expect(
    right.getByTestId("agent-thread").locator("[data-message-id]").last()
  ).toBeInViewport();
  await expectDraftAndPlace(left, secondDraft, secondPlace);

  // Both panes mark replies read, even though only the left pane holds the keyboard.
  await left.focus();
  await expect(page).toHaveTitle(second.name);
  const firstReply = "First pane's stored reply.";
  const secondReply = "Second pane's stored reply.";
  await seedUnreadReply(first.id, firstReply);
  await seedUnreadReply(second.id, secondReply);
  await seedUnreadReply(sleeping.id, "The sleeping agent's stored reply.");
  await expect(right.getByTestId("agent-dispatch-reply")).toContainText(firstReply);
  await expect(left.getByTestId("agent-dispatch-reply")).toContainText(secondReply);
  await expect(openRow(column, sleeping).getByTitle("New reply 1")).toHaveText("1");
  await expect
    .poll(async () => {
      const states = await getAgentStates();
      return [first, second, sleeping].map(({ id }) => states[id]?.unread_replies);
    })
    .toEqual([0, 0, 1]);

  await expect(page).toHaveURL(liveAddress(second, first));
  await page.reload();
  await expectPane(left, second);
  await expectPane(right, first);
  await expect(page).toHaveURL(liveAddress(second, first));
  await page.goBack();
  // The Inbox can select a new reply and update its query once Back returns there.
  await expect(page).toHaveURL((url) => url.pathname === "/");
  await expect(column).toHaveCount(0);

  await openAgentFromRail(page, second.id);
  await expectPane(left, second);
  await openAgentFromRail(page, first.id);
  await expectPane(left, first);
  await expect(openRow(column, second).getByText("live 30s", { exact: true })).toBeVisible();
  await expect(openRow(column, sleeping).getByText("asleep", { exact: true })).toBeVisible();
  await seedUnreadReply(second.id, "The lingering agent's stored reply.");
  await expect(openRow(column, second).getByTitle("New reply 1")).toHaveText("1");
  await agentLink(openRow(column, sleeping), sleeping).click();
  await expectPane(left, sleeping);
  await expect(left.getByTestId("agent-dispatch-reply")).toContainText(
    "The sleeping agent's stored reply."
  );
  await expect
    .poll(async () => {
      const states = await getAgentStates();
      return [states[second.id]?.unread_replies, states[sleeping.id]?.unread_replies];
    })
    .toEqual([1, 0]);
});
