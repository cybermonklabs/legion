import { expect, type Locator, type Page } from "@playwright/test";

import { clickWithRendererDiagnosis, settledState } from "./settled";

export const RAIL_AGENTS_ID = "rail-pinned-agents";

function railSheet(page: Page): Locator {
  return page.getByRole("dialog", { name: "Navigation" });
}

function railMenu(page: Page): Locator {
  return page.getByRole("button", { name: "Open navigation" });
}

function railLayout(page: Page): Promise<"open sheet" | "closed sheet" | "column"> {
  return settledState("the rail", [
    ["open sheet", railSheet(page)],
    ["closed sheet", railMenu(page)],
    ["column", page.getByRole("complementary", { name: "Navigation" })],
  ]);
}

export function railAgents(page: Page): Locator {
  return page.locator(`#${RAIL_AGENTS_ID}`);
}

export function railAgentRows(page: Page): Locator {
  return page.locator(`#${RAIL_AGENTS_ID} > li`);
}

export function railAgentRow(page: Page, sessionId: string): Locator {
  return railAgentRows(page).filter({ has: page.locator(`[data-agent-name="${sessionId}"]`) });
}

export function railAgentsFold(page: Page): Locator {
  return page.getByRole("button", { name: /^(Hide|Show) pinned agents$/ });
}

export function railAgentIds(page: Page): Promise<string[]> {
  return railAgentRows(page)
    .locator("[data-agent-name]")
    .evaluateAll((names) => names.map((name) => name.getAttribute("data-agent-name") ?? ""));
}

export async function expectRailAgents(page: Page, sessionIds: readonly string[]): Promise<void> {
  await expect(railAgentRows(page)).toHaveCount(sessionIds.length);
  await expect.poll(() => railAgentIds(page)).toEqual([...sessionIds]);
}

export async function openRail(page: Page): Promise<void> {
  if ((await railLayout(page)) !== "closed sheet") return;
  await clickWithRendererDiagnosis("the rail's Menu control", railMenu(page));
  await expect(railSheet(page)).toBeVisible();
}

export async function railIsSheet(page: Page): Promise<boolean> {
  const layout = await railLayout(page);
  return layout === "open sheet" || layout === "closed sheet";
}

export async function closeRail(page: Page): Promise<void> {
  if ((await railLayout(page)) !== "open sheet") return;
  await page.keyboard.press("Escape");
  await expect(railSheet(page)).toBeHidden();
}

export async function openAgentFromRail(page: Page, sessionId: string): Promise<void> {
  await openRail(page);
  await railAgentRow(page, sessionId).getByRole("link").click();
}

export async function openInboxFromRail(page: Page): Promise<void> {
  await openRail(page);
  await page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: "Inbox" })
    .click();
  await expect(page).toHaveURL(/\/$/);
}
