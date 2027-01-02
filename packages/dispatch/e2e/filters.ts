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

export async function openRowMenu(
  row: Locator,
  open: (control: Locator) => Promise<void> = (control) => control.click()
): Promise<Locator> {
  await open(row.getByRole("button", { exact: true, name: "More actions" }).first());
  const menu = row.page().getByRole("menu", { name: "More actions" });
  await expect(menu).toBeVisible();
  return menu;
}

export async function rowMenuItem(
  row: Locator,
  name: string,
  open?: (control: Locator) => Promise<void>
): Promise<Locator> {
  const item = (await openRowMenu(row, open)).getByRole("menuitem", { exact: true, name });
  await expect(item).toBeVisible();
  return item;
}

/** Show the actual Key and Status cells without a sticky title covering either one. */
export async function showStatusColumns(page: Page) {
  const button = control(controlRow(page.getByTestId("main-content")), CONTROL.columnsMenu);
  await button.click();
  const panel = page.getByRole("dialog", { name: "Columns" });
  const words = (name: string) => panel.getByText(name, { exact: true });
  const hidden: string[] = [];
  for (const box of await panel.getByRole("checkbox").all()) {
    const name = await box.evaluate((input) => input.closest("label")?.textContent?.trim());
    if (!name || name === "Key" || name === "Status" || !(await box.isChecked())) continue;
    await words(name).click();
    await expect(box).not.toBeChecked();
    hidden.push(name);
  }
  await page.keyboard.press("Escape");
  return async () => {
    await button.click();
    for (const name of hidden) {
      await words(name).click();
      await expect(panel.getByRole("checkbox", { name, exact: true })).toBeChecked();
    }
    await page.keyboard.press("Escape");
  };
}

export async function revealStatusMark(mark: Locator) {
  await mark.evaluate((node) =>
    node.scrollIntoView({ block: "center", inline: "end", behavior: "instant" })
  );
  await expect(mark).toBeInViewport({ ratio: 1 });
  await expect
    .poll(
      () =>
        mark.evaluate((node) => {
          const box = node.getBoundingClientRect();
          const cell = node.closest("td");
          const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
          return cell !== null && cell === hit?.closest("td");
        }),
      { message: "The issue status is covered by another column" }
    )
    .toBe(true);
}

export function rowControls(within: Locator | Page): Locator {
  const page = "mainFrame" in within ? within : within.page();
  return controlRow(within).or(page.getByRole("dialog", { exact: true, name: "Inbox options" }));
}

export function optionsSheet(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: "Inbox options" });
}

export function sheetGroup(page: Page, name: "Filter" | "List"): Locator {
  return optionsSheet(page).getByRole("group", { exact: true, name });
}

async function openSheetFor(
  page: Page,
  within: Locator | Page,
  group: "Filter" | "List",
  shownElsewhere: Locator
): Promise<boolean> {
  const options = within.getByRole("button", { exact: true, name: "Inbox options" });
  const shown = await settledState(`the ${group} controls`, [
    ["elsewhere", shownElsewhere],
    ["sheet", sheetGroup(page, group)],
    ["options", options.and(page.locator('[aria-expanded="false"]'))],
  ]);
  if (shown === "elsewhere") return false;
  if (shown === "options") await setExpanded("the Inbox's options", options, "open");
  const inSheet = await settledState(`the ${group} controls in the Inbox's options`, [
    ["elsewhere", shownElsewhere],
    ["sheet", sheetGroup(page, group)],
  ]);
  return inSheet === "sheet";
}

export async function openFilterPanel(page: Page, within: Locator | Page = page): Promise<Locator> {
  const trigger = control(rowControls(within), CONTROL.panelTrigger);
  if (await openSheetFor(page, within, "Filter", trigger)) return sheetGroup(page, "Filter");
  await setExpanded("the row's filter trigger", trigger, "open");
  const panel = page.getByRole("dialog", { name: /^Filter$/ });
  await expect(panel).toHaveCount(1);
  return panel;
}

async function buttonOrMoreItem(bar: Locator, button: Locator, item: Locator): Promise<Locator> {
  const more = control(bar, CONTROL.moreMenu);
  await expect(button.or(more).first()).toBeVisible();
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
  if (label === "View") {
    const bar = controlRow(within);
    const inBar = control(rowControls(within), CONTROL.displayMenu)
      .or(control(bar, CONTROL.moreMenu))
      .first();
    if (await openSheetFor(page, within, "List", inBar)) return optionsSheet(page);
  }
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
    ["sheet", sheetGroup(page, "List")],
    ["shut", page.locator("body").filter({ hasNot: menu })],
  ]);
  if (after === "open") await clickWithRendererDiagnosis("the View menu", trigger);
  if (after === "sheet") {
    await setExpanded(
      "the Inbox's options",
      within.getByRole("button", { exact: true, name: "Inbox options" }),
      "shut"
    );
    await expect(optionsSheet(page)).toHaveCount(0);
  }
  await expect(menu).toHaveCount(0);
  await shutMore(within);
}

export function displayField(menu: Locator, section: string): Locator {
  return menu
    .getByRole("button", { exact: true, name: section })
    .and(menu.locator("[data-field-row]"));
}

export function displayChoice(menu: Locator, section: string, value: string): Locator {
  const radio = menu
    .getByRole("radiogroup", { name: section })
    .locator("label")
    .filter({ has: menu.page().locator(`input[type="radio"][value="${value}"]`) })
    .getByRole("radio");
  const option = displayField(menu, section).locator(
    `xpath=id(concat(@aria-controls, "-option-${encodeURIComponent(value)}"))`
  );
  return radio.or(option);
}

export async function openDisplayChoices(menu: Locator, section: string): Promise<boolean> {
  const field = displayField(menu, section);
  const shown = await settledState(`the ${section} choices`, [
    ["fields", field],
    ["radios", menu.getByRole("radiogroup", { name: section })],
  ]);
  if (shown === "fields") await setExpanded(`the ${section} row`, field, "open");
  return shown === "fields";
}

export async function pickDisplay(menu: Locator, section: string, value: string): Promise<void> {
  await openDisplayChoices(menu, section);
  await displayChoice(menu, section, value).click();
}

export async function expectDisplayChosen(
  menu: Locator,
  section: string,
  value: string
): Promise<void> {
  const choice = displayChoice(menu, section, value);
  if (!(await openDisplayChoices(menu, section))) {
    await expect(choice, `${section} is not on ${value}`).toBeChecked();
    return;
  }
  await expect(choice, `${section} is not on ${value}`).toHaveAttribute("aria-selected", "true");
  await setExpanded(`the ${section} row`, displayField(menu, section), "shut");
}

export async function chooseDisplay(
  page: Page,
  section: string,
  value: string,
  label = "View"
): Promise<void> {
  await pickDisplay(await openDisplayMenu(page, label), section, value);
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
