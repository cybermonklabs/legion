import { expect, type Locator, type Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { control, openDisplayMenu, openFilterPanel, rowControls } from "./filters";
import { isPhone } from "./reading-pane";
import { clickWithRendererDiagnosis, expandedState, setExpanded, settledState } from "./settled";

export function assigneeFilter(page: Page): Locator {
  return page.getByRole("button", { name: "Filter by assignee" });
}

export function assigneeValue(page: Page): Locator {
  return assigneeFilter(page).locator(":scope > span").nth(1);
}

export function assigneeOptions(page: Page): Locator {
  return page.getByRole("listbox", { name: "Assignee options" });
}

export async function showPhoneOptions(page: Page): Promise<void> {
  if (!isPhone(page)) return;
  const trigger = page.getByRole("button", { exact: true, name: "Inbox options" });
  await setExpanded("the Inbox's options", trigger, "open");
  await expect(page.getByRole("dialog", { name: "Inbox options" })).toBeVisible();
}

export async function hidePhoneOptions(page: Page): Promise<void> {
  if (!isPhone(page)) return;
  const trigger = page.getByRole("button", { exact: true, name: "Inbox options" });
  await setExpanded("the Inbox's options", trigger, "shut");
  await expect(page.getByRole("dialog", { name: "Inbox options" })).toHaveCount(0);
}

export function doneControl(within: Locator | Page): Locator {
  return within.locator("[data-done-control]");
}

export async function pressDone(
  page: Page,
  shows: "done" | "inbox",
  within: Locator | Page = page
): Promise<void> {
  const phonePage = within === page && isPhone(page);
  if (phonePage) await showPhoneOptions(page);
  const control = doneControl(
    phonePage ? page.getByRole("dialog", { name: "Inbox options" }) : within
  );
  await expect(control).toHaveAttribute("aria-pressed", shows === "done" ? "false" : "true");
  await control.click();
  if (!phonePage) {
    await expect(control).toHaveAttribute("aria-pressed", shows === "done" ? "true" : "false");
    return;
  }
  await expect(page.locator("[data-inbox-phone-bar] h1")).toHaveText(
    shows === "done" ? /^Done$/ : /^Inbox\b/
  );
  await hidePhoneOptions(page);
}

export async function showDone(page: Page, shown: boolean): Promise<void> {
  const previous = new URL(page.url()).searchParams.get("show");
  if ((previous === "done") !== shown) await pressDone(page, shown ? "done" : "inbox");
  await expect.poll(() => new URL(page.url()).searchParams.get("show")).toBe(shown ? "done" : null);
}

export async function openViewFields(page: Page): Promise<Locator> {
  if (!isPhone(page)) return openDisplayMenu(page);
  await showPhoneOptions(page);
  return page.getByRole("dialog", { exact: true, name: "Inbox options" }).locator("[data-view-fields]");
}

export async function openFilterFields(page: Page): Promise<Locator> {
  await showPhoneOptions(page);
  return openFilterPanel(page);
}

export async function typeFilterCount(
  page: Page,
  name: string,
  within: Locator | Page = page
): Promise<number> {
  const panel = await openFilterPanel(page, within);
  const trigger = page.getByRole("button", { name: "Filter by type" });
  await setExpanded("the Type filter", trigger, "open");
  const options = page.getByRole("listbox", { name: "Type options" });
  const label =
    (await options
      .getByRole("option", { name: new RegExp(`^${name},`) })
      .getAttribute("aria-label")) ?? "";
  await page.keyboard.press("Escape");
  await expect(options).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
  return Number(label.replace(`${name}, `, "").replace(" rows", ""));
}

export async function openAssigneeFilter(page: Page): Promise<void> {
  await openFilterFields(page);
  const trigger = assigneeFilter(page);
  await setExpanded("the assignee filter", trigger, "open");
  await expect(assigneeOptions(page)).toHaveCount(1);
}

export async function pickAssignee(page: Page, option: string): Promise<void> {
  await openAssigneeFilter(page);
  await assigneeOptions(page).getByRole("option", { name: option }).click();
}

export async function clearAssigneeFilter(page: Page): Promise<void> {
  await openAssigneeFilter(page);
  await page.getByRole("button", { name: "Clear assignee" }).click();
}

export function inboxSearchBox(page: Page): Locator {
  return page.getByRole("searchbox", { name: "Search asks" });
}

export async function searchInbox(page: Page, text: string): Promise<void> {
  if (isPhone(page)) {
    const search = page
      .locator("[data-inbox-phone-bar]")
      .getByRole("button", { exact: true, name: "Inbox search" });
    const state = await settledState("the Inbox's search", [
      ["open", inboxSearchBox(page)],
      ["shut", search],
    ]);
    if (state === "shut") await clickWithRendererDiagnosis("the Inbox's search", search);
  }
  await inboxSearchBox(page).fill(text);
}

export async function closeAssigneeFilter(page: Page): Promise<void> {
  await page.keyboard.press("Escape");
  await expect(assigneeOptions(page)).toHaveCount(0);
  const panel = page.getByRole("dialog", { name: "Filter" });
  const panelTrigger = control(rowControls(page), CONTROL.panelTrigger);
  if ((await expandedState("the row's filter trigger", panelTrigger)) === "open") {
    await page.keyboard.press("Escape");
    await expect(panel).toHaveCount(0);
  }
}
