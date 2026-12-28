import { expect, type Locator, type Page } from "@playwright/test";

import {
  createAsk,
  createIssue,
  createProject,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { askControls, paneScroller, selectRow } from "./inbox-pane";
import { hasReadingPane } from "./reading-pane";

export const session = {
  actor: { kind: "session" as const, id: "e2e-keyboard-inbox" },
  as: "agent" as const,
};

export async function seedInbox(): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  for (const title of ["First", "Second", "Third"]) {
    const issue = await createIssue({ project: "CORE", title });
    await createAsk(issue.key, { question: `${title} decision` }, session);
  }
}

export async function openInbox(page: Page, rows = 3): Promise<void> {
  await page.goto("/");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(rows);
  await page.locator("body").focus();
}

export async function askIdOf(page: Page, index: number): Promise<string> {
  const id = await page.locator("[data-inbox-row]").nth(index).getAttribute("data-inbox-row");
  expect(id).not.toBeNull();
  return id as string;
}

export async function markFromKeyboard(page: Page, count: number): Promise<void> {
  for (let index = 0; index < count; index += 1) {
    if (index > 0 || !hasReadingPane(page)) await page.keyboard.press("j");
    await page.keyboard.press("x");
  }
}

export async function goToRow(page: Page, index: number): Promise<void> {
  const row = page.locator("[data-inbox-row]").nth(index);
  await selectRow(page, await askIdOf(page, index));
  await row.focus();
}

export async function rowSnooze(page: Page, askId: string): Promise<Locator> {
  return (await askControls(page, askId)).locator("[data-inbox-snooze]");
}

const handoverLines = Array.from(
  { length: 80 },
  (_, index) =>
    `Handover note ${index + 1}: the ledger and the mirror each keep a clock of their own.`
);
const handoverSpec = ["# Ledger handover", "", ...handoverLines.flatMap((line) => [line, ""])].join(
  "\n"
);
export const RETRY_QUESTION = "Should the mirror keep retrying after a refused lease?";

export interface PaneSeed {
  approvalAskId: string;
  cardAskId: string;
}

export async function seedPane(): Promise<PaneSeed> {
  await createProject({ key: "PANE", name: "Pane keyboard" });
  const handover = await createIssue({
    project: "PANE",
    spec: handoverSpec,
    title: "Ledger handover",
  });
  await patchIssue(handover.key, { priority: 0 });
  const approval = withOpenedAsk(
    await requestApproval(handover.primary_artifact_id, { summary: "The handover draft." }, session)
  );
  const retry = await createIssue({ project: "PANE", title: "Retry budget" });
  await patchIssue(retry.key, { priority: 1 });
  const card = await createAsk(
    retry.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: RETRY_QUESTION },
    session
  );
  return { approvalAskId: approval.ask.id, cardAskId: card.id };
}

export async function openPane(page: Page, seed: PaneSeed): Promise<void> {
  await page.goto("/?assignee=everyone");
  const rows = page.locator("[data-inbox-row]");
  await expect(rows).toHaveCount(2);
  await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", seed.approvalAskId);
  await expect(rows.nth(1)).toHaveAttribute("data-inbox-row", seed.cardAskId);
  await expect(paneScroller(page)).toBeVisible();
  await page.locator("body").focus();
}
