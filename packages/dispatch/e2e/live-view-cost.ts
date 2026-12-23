import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import { expect, type Locator, type Page } from "@playwright/test";

import { type FakeSession, setLiveSessions } from "./agents";
import { putAgentState, seedAgentStreamConversations } from "./api";
import { frontLiveView } from "./live-views";

export const COST_RIG_IDS = [
  "01a0e812-c057-7000-8000-000000000001",
  "01a0e812-c057-7000-8000-000000000002",
  "01a0e812-c057-7000-8000-000000000003",
  "01a0e812-c057-7000-8000-000000000004",
  "01a0e812-c057-7000-8000-000000000005",
  "01a0e812-c057-7000-8000-000000000006",
  "01a0e812-c057-7000-8000-000000000007",
  "01a0e812-c057-7000-8000-000000000008",
];

export const COST_RIG_TURNS = AGENT_STREAM_LIMITS.historyMessages;

function costRig(index: number): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: `/workspaces/cost-${index + 1}`,
    last_seen: Date.now() - 5_000,
    machine_id: "cost-host",
    roles: [],
    session_id: COST_RIG_IDS[index],
    title: `Cost ${index + 1}`,
  };
}

export async function seedPinnedRigsAtLimit(): Promise<void> {
  await setLiveSessions(COST_RIG_IDS.map((_, index) => costRig(index)));
  await seedAgentStreamConversations(COST_RIG_IDS);
  for (const sessionID of COST_RIG_IDS) {
    await putAgentState(sessionID, { pinned: true });
  }
}

export function frontTurns(page: Page): Locator {
  return frontLiveView(page).getByTestId("agent-thread").locator("[data-message-id]");
}

export async function expectConversationInFront(page: Page, sessionID: string): Promise<void> {
  await expect(frontLiveView(page)).toHaveAttribute("data-session-id", sessionID);
  await expect(frontTurns(page)).toHaveCount(COST_RIG_TURNS);
}
