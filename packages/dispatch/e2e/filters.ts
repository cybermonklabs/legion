import { expect, type Locator, type Page } from "@playwright/test";

import { CONTROL, type ControlName } from "../web/src/components/control-names";
import {
  clickExpandedControl,
  clickWithRendererDiagnosis,
  setExpanded,
  settledState,
} from "./settled";

export function control(within: Locator | Page, name: ControlName): Locator {
  return within.locator(`[data-control="${name}"]`);
}

export function controlRow(within: Locator | Page): Locator {
  return control(within, CONTROL.controlRow);
}

export function rowControls(within: Locator | Page): Locator {
  const page = "mainFrame" in within ? within : within.page();
  return controlRow(within).or(page.getByRole("dialog", { exact: true, name: "Inbox options" }));
}

export async function openFilterPanel(page: Page, within: Locator | Page = page): Promise<Locator> {
  const trigger = control(rowControls(within), CONTROL.panelTrigger);
  await setExpanded("the row's filter trigger", trigger, "open");
  const panel = page.getByRole("dialog", { name: /^Filter$/ });
  await expect(panel).toHaveCount(1);
  return panel;
}

async function buttonOrMoreItem(bar: Locator, button: Locator, item: Locator): Promise<Locator> {
  const more = control(bar, CONTROL.moreMenu);
  await expect(button.or(more).first()).toBeVisible();
  // The wait above saw the button or More, and the bar takes its layout from its own width
  // before it first paints, so whether the button is drawn is settled by the time either shows.
  if ((await button.count()) > 0) return button;
  await setExpanded("the bar's More", more, "open");
  return item;
}

export async function barAction(page: Page, label: string): Promise<Locator> {
  return buttonOrMoreItem(
    controlRow(page),
    page.getByRole("button", { exact: true, name: label }),
    page.getByRole("menuitem", { exact: true, name: label })
  );
}

export async function displayTrigger(
  page: Page,
  label = "View",
  within: Locator | Page = page
): Promise<Locator> {
  const bar = controlRow(within);
  return buttonOrMoreItem(
    bar,
    control(rowControls(within), CONTROL.displayMenu).and(
      page.getByRole("button", { exact: true, name: label })
    ),
    page.getByRole("menu", { name: "More" }).getByRole("menuitem", { exact: true, name: label })
  );
}

export async function shutMore(within: Locator | Page): Promise<void> {
  const bar = controlRow(within);
  const more = control(bar, CONTROL.moreMenu);
  const page = bar.page();
  const expanded = page.locator('[aria-expanded="true"]');
  const shown = await settledState("the bar's More", [
    ["open", more.and(expanded)],
    ["not open", bar.filter({ hasNot: control(page, CONTROL.moreMenu).and(expanded) })],
  ]);
  if (shown === "not open") return;
  await clickExpandedControl("the bar's More", more, "shut");
}

export async function openDisplayMenu(
  page: Page,
  label = "View",
  within: Locator | Page = page
): Promise<Locator> {
  const menu = page.getByRole("dialog", { name: label });
  const trigger = await displayTrigger(page, label, within);
  await setExpanded(`the ${label} menu`, trigger, "open");
  await expect(menu).toHaveCount(1);
  return menu;
}

export async function shutDisplayMenu(page: Page, within: Locator | Page = page): Promise<void> {
  const menu = page.getByRole("dialog", { name: "View" });
  const trigger = control(rowControls(within), CONTROL.displayMenu).or(
    page.getByRole("menu", { name: "More" }).getByRole("menuitem", { exact: true, name: "View" })
  );
  const after = await settledState("the View menu", [
    ["open", trigger.and(page.locator('[aria-expanded="true"]'))],
    ["shut", page.locator("body").filter({ hasNot: menu })],
  ]);
  if (after === "open") await clickWithRendererDiagnosis("the View menu", trigger);
  await expect(menu).toHaveCount(0);
  await shutMore(within);
}

export function displayChoice(menu: Locator, section: string, value: string): Locator {
  return menu
    .getByRole("group", { name: section })
    .locator(`input[type="radio"][value="${value}"]`);
}

export async function chooseDisplay(
  page: Page,
  section: string,
  value: string,
  label = "View"
): Promise<void> {
  await displayChoice(await openDisplayMenu(page, label), section, value).click();
}

export function filterPicker(page: Page, picker: "Claimed by" | "Labels" | "Status"): Locator {
  return page
    .getByRole("button", {
      name: new RegExp(`^(?:${picker}( · \\d+)?|Filter ${picker}(?:: \\d+ picked)?)$`),
    })
    .and(page.locator('[aria-haspopup="listbox"]'));
}

export async function pickFilterOption(
  page: Page,
  picker: "Claimed by" | "Labels" | "Status",
  option: string
): Promise<void> {
  const trigger = filterPicker(page, picker);
  await setExpanded(`the ${picker} picker`, trigger, "open");
  await page
    .getByRole("option", {
      name: new RegExp(
        `^${option.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}(?:, (?:\\d+ issues?|not loaded))?$`
      ),
    })
    .click();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("listbox")).toHaveCount(0);
}

export function listTrigger(scope: Locator | Page, label: string | RegExp): Locator {
  const name =
    typeof label === "string"
      ? new RegExp(`^${label.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}(?: |$)`)
      : label;
  return scope.getByRole("button", { name }).or(scope.getByRole("combobox", { name }));
}

export function listOf(trigger: Locator): Locator {
  return trigger.locator("xpath=id(./@aria-controls)");
}

export async function pickFromList(trigger: Locator, option: string | RegExp): Promise<void> {
  await clickWithRendererDiagnosis("the list trigger", trigger);
  await listOf(trigger).getByRole("option", { exact: true, name: option }).click();
}
