import { expect, type Locator, type Page, type TestInfo } from "@playwright/test";

import { createAsk, createIssue, createProject } from "./api";
import { COMPACT_VIEWPORT_WIDTH } from "./inbox-threads";
import { settledState } from "./settled";

export const session = {
  actor: { id: "e2e-inbox-drawer", kind: "session" as const },
  as: "agent" as const,
};

export async function seedAsk(question: string): Promise<{ askId: string; issueKey: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Drawer issue" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question },
    session
  );
  return { askId: ask.id, issueKey: issue.key };
}

export function drawer(page: Page) {
  return page.getByRole("dialog", { name: "Inbox" });
}

export async function openDrawerRow(page: Page, rowId: string): Promise<void> {
  const row = drawer(page).locator(`[data-inbox-row="${rowId}"]`).first();
  const card = row.locator("[data-ask-card], [data-inbox-thread-body]").first();
  const age = row.locator("time").first();
  const state = await settledState(`the drawer's row ${rowId}`, [
    ["open", card],
    ["closed", age],
  ]);
  if (state === "closed") await age.click();
  await expect(card, `the drawer's row ${rowId}, opened as its card`).toBeVisible();
}

export function peekTrigger(page: Page): Locator {
  const name = "Peek at the inbox without leaving this page";
  if ((page.viewportSize()?.width ?? 0) >= COMPACT_VIEWPORT_WIDTH) {
    return page.getByRole("navigation", { name: "Navigation" }).getByRole("button", { name });
  }
  return page.locator("header").first().getByRole("button", { name });
}

export async function attachShot(page: Page, testInfo: TestInfo, name: string): Promise<string> {
  const path = testInfo.outputPath(`${name}-${testInfo.project.name}.png`);
  await page.screenshot({ path });
  await testInfo.attach(`${name} (${testInfo.project.name})`, { contentType: "image/png", path });
  return path;
}
