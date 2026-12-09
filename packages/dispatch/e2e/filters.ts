import { expect, type Locator, type Page } from "@playwright/test";

import { CONTROL, type ControlName } from "../web/src/components/control-names";
import { expandedState, settledState } from "./settled";

/**
 * One of the shared controls, found by the `data-control` value it writes
 * (`web/src/components/control-names.ts`): the one way a row names a control that carries no
 * accessible name of its own, so no row spells an attribute of its own. `within` is whatever
 * holds the control - the page, a dialog, or the Inbox drawer's own row.
 */
export function control(within: Locator | Page, name: ControlName): Locator {
  return within.locator(`[data-control="${name}"]`);
}

/** The one row a surface's search, filtering and display controls sit in. */
export function controlRow(within: Locator | Page): Locator {
  return control(within, CONTROL.controlRow);
}

/** Where the controls of the row `within` holds stand: the row, and on a phone's Inbox the panel
 *  its Inbox options opens over the page, which holds the row's filter trigger, its own controls
 *  and its display menu while it is open (`ControlRow`'s `phone`) and is no second control row.
 *  Off a phone that panel is never drawn, so this is the row alone. */
export function rowControls(within: Locator | Page): Locator {
  const page = "mainFrame" in within ? within : within.page();
  return controlRow(within).or(page.getByRole("dialog", { exact: true, name: "Inbox options" }));
}

/**
 * Opens the row's one filter panel unless it is open already, and hands back the panel.
 * `AnchoredPanel` portals it to the body, so the panel is read off the page however deep the
 * row that opened it sits; `within` is the surface whose row holds the trigger - the page, or
 * the Inbox drawer. On a phone's Inbox the trigger stands in the panel Inbox options opens
 * (`rowControls`), which the caller opens first.
 */
export async function openFilterPanel(page: Page, within: Locator | Page = page): Promise<Locator> {
  const trigger = control(rowControls(within), CONTROL.panelTrigger);
  if ((await expandedState("the row's filter trigger", trigger)) === "shut") await trigger.click();
  // `Filter` on the Inbox, the Agents page, the Delivery page and the search bar; `Filters` on
  // the project List, the Board and a priority's own page.
  const panel = page.getByRole("dialog", { name: /^Filters?$/ });
  await expect(panel).toHaveCount(1);
  return panel;
}

/** `button` where the control bar `bar` draws it in its line, else `item` among **More**'s items,
 *  which this opens. Waits until the button or **More** is drawn, so the bar has read its own
 *  width. */
async function buttonOrMoreItem(bar: Locator, button: Locator, item: Locator): Promise<Locator> {
  const more = control(bar, CONTROL.moreMenu);
  await expect(button.or(more).first()).toBeVisible();
  // The wait above saw the button or More, and the bar takes its layout from its own width
  // before it first paints, so whether the button is drawn is settled by the time either shows.
  if ((await button.count()) > 0) return button;
  if ((await expandedState("the bar's More", more)) === "shut") await more.click();
  return item;
}

/**
 * The control a page offers for the action `label`: on a page whose control bar holds it, the
 * bar's own button where the bar is 640 px wide or wider, else its item of **More**, which this
 * opens (R8, `components/ControlRow.tsx`); on a page that draws the action as a button of its
 * own, that button.
 */
export async function barAction(page: Page, label: string): Promise<Locator> {
  return buttonOrMoreItem(
    controlRow(page),
    page.getByRole("button", { exact: true, name: label }),
    page.getByRole("menuitem", { exact: true, name: label })
  );
}

/**
 * The trigger of the display menu `label` inside `within` - the page, or the Inbox drawer: the
 * bar's display menu where it stands in the bar's line, else its item of **More**, which this
 * opens. A bar that sets the narrow display rule, the Inbox's and its drawer's, holds the display
 * menu in **More** below 640 px of its width (R8, `components/ControlRow.tsx`).
 * On the phone Inbox page the trigger stands in the open Options panel (`rowControls`).
 */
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

/** Shuts the bar's **More** inside `within` where it stands open, as a reader does by pressing
 *  it again: a display menu opened from it leaves it open under that menu. Whether it stands open
 *  is read, not whether it is drawn: a wide bar draws **More** only while it holds an action, as
 *  the Inbox's holds **Mark all read** while a row is unread, so it can come or go as the list
 *  loads, while only a press opens it. */
export async function shutMore(within: Locator | Page): Promise<void> {
  const bar = controlRow(within);
  const more = control(bar, CONTROL.moreMenu);
  const page = bar.page();
  const expanded = page.locator('[aria-expanded="true"]');
  const shown = await settledState("the bar's More", [
    ["open", more.and(expanded)],
    // `hasNot` reads its locator inside each bar, so the open **More** is named from the page.
    ["not open", bar.filter({ hasNot: control(page, CONTROL.moreMenu).and(expanded) })],
  ]);
  if (shown === "not open") return;
  await more.click();
  await expect(more).toHaveAttribute("aria-expanded", "false");
}

/**
 * The display menu of the bar inside `within` - the page, or the Inbox drawer - opened unless it
 * is open already: the panel is the `dialog` named after the trigger, and `label` is what that
 * trigger reads (`View` on every page that draws one today), in the bar's line or among
 * **More**'s items (`displayTrigger`).
 */
export async function openDisplayMenu(
  page: Page,
  label = "View",
  within: Locator | Page = page
): Promise<Locator> {
  const menu = page.getByRole("dialog", { name: label });
  const trigger = await displayTrigger(page, label, within);
  if ((await expandedState(`the ${label} menu`, trigger)) === "shut") await trigger.click();
  await expect(menu).toHaveCount(1);
  return menu;
}

/** Shuts the **View** menu of the bar inside `within` - the page, or the Inbox drawer - by
 *  pressing its trigger again, in the bar's line or among **More**'s items, and then **More**,
 *  which stays open under a menu opened from it. */
export async function shutDisplayMenu(page: Page, within: Locator | Page = page): Promise<void> {
  const menu = page.getByRole("dialog", { name: "View" });
  const trigger = control(rowControls(within), CONTROL.displayMenu).or(
    page.getByRole("menu", { name: "More" }).getByRole("menuitem", { exact: true, name: "View" })
  );
  // The menu stands open on its trigger, which is pressed again to shut it, unless the trigger
  // has left the page and taken the menu with it: so the menu's state is read once the page
  // settles on one of the two, rather than the trigger's count at one instant.
  const after = await settledState("the View menu", [
    ["open", trigger.and(page.locator('[aria-expanded="true"]'))],
    ["shut", page.locator("body").filter({ hasNot: menu })],
  ]);
  if (after === "open") await trigger.click();
  await expect(menu).toHaveCount(0);
  await shutMore(within);
}

/** One choice of one display-menu section, as the radio that carries it: the sections share
 *  value words, so each is read through its own fieldset. */
export function displayChoice(menu: Locator, section: string, value: string): Locator {
  return menu
    .getByRole("group", { name: section })
    .locator(`input[type="radio"][value="${value}"]`);
}

/** Takes one choice of one display-menu section. The menu stays open, as it does for a reader
 *  who sets the order and then the banding. */
export async function chooseDisplay(
  page: Page,
  section: string,
  value: string,
  label = "View"
): Promise<void> {
  await displayChoice(await openDisplayMenu(page, label), section, value).click();
}

/** One section's row in the Inbox's **View**, a field list (`DisplayMenu`'s `layout="fields"`;
 *  the panels design, 5): the row naming the section and its taken choice, which opens the
 *  section's choices under it. `container` is what draws the rows: the View panel, or on a phone
 *  the Inbox options sheet, which draws the same rows itself. A held section (Done's Sort and
 *  Group) is no such row: it takes no press. */
export function viewFieldRow(container: Locator, section: string): Locator {
  return container
    .locator("[data-field-row][aria-expanded]")
    .filter({ has: container.page().getByText(section, { exact: true }) });
}

/** Opens one section's row of the Inbox's **View** inside `container` (`viewFieldRow`) unless it
 *  is open, and hands back its choices: the `group` named by the section, whose radios carry the
 *  values, as `displayChoice` reads them in a menu that lists every choice. */
export async function openViewField(container: Locator, section: string): Promise<Locator> {
  const row = viewFieldRow(container, section);
  if ((await expandedState(`the View's ${section} row`, row)) === "shut") await row.click();
  const choices = container.getByRole("group", { exact: true, name: section });
  await expect(choices).toHaveCount(1);
  return choices;
}

/** Takes one choice of one section of the Inbox's **View** inside `container`: opens its row,
 *  presses the choice's row (the label around its radio, which is drawn for a screen reader
 *  alone and stands under another row's label), and waits until the section closes on it, as a
 *  choice closes it; the panel itself stays open. */
export async function chooseViewField(
  container: Locator,
  section: string,
  value: string
): Promise<void> {
  const choices = await openViewField(container, section);
  await choices
    .locator("label", {
      has: container.page().locator(`input[type="radio"][value="${value}"]`),
    })
    .click();
  await expect(choices).toHaveCount(0);
}

/** Selects the retained Inbox/Dismissed list through the page's Dismissed toggle, or the
 *  drawer's Dismissed check item in its existing More menu, outside View. Each choice it makes
 *  reads what the page shows once the page has drawn one of the states it chooses between: a
 *  phone's reading view or the list, the phone's header or the wider page's bar, and whether
 *  Dismissed is on or off. */
export async function chooseShow(
  page: Page,
  label: "Inbox" | "Dismissed",
  within: Locator | Page = page
): Promise<void> {
  const wantDismissed = label === "Dismissed";
  const back = within.getByRole("button", { exact: true, name: "Back to the Inbox list" });
  const more = control(controlRow(within), CONTROL.moreMenu);
  const phoneOptionsTrigger = within.getByRole("button", { name: /^Inbox options/ });
  // The bar's own Dismissed, which a page wider than a phone's draws beside the list; a phone
  // draws it only in the sheet Inbox options opens.
  const barDismissed = within.locator("[data-dismissed-control]");
  // A phone's reading view draws Back in place of the list and its header. The list stands under
  // Inbox options on a phone, beside the bar's Dismissed on a wider page, and in the drawer
  // under its row's More.
  const shown = await settledState("the Inbox before its Show is chosen", [
    ["reading view", back],
    ["phone list", phoneOptionsTrigger],
    ["list", within === page ? barDismissed : more],
  ]);
  if (shown === "reading view") await back.click();
  if (within !== page) {
    if ((await expandedState("the drawer's More", more)) === "shut") await more.click();
    const dismissed = page
      .getByRole("menu", { exact: true, name: "More" })
      .getByRole("menuitemcheckbox", { exact: true, name: "Dismissed" });
    await expect(dismissed).toHaveCount(1);
    const checked = await settledState("the drawer's Dismissed item", [
      ["true", dismissed.and(page.locator('[aria-checked="true"]'))],
      ["false", dismissed.and(page.locator('[aria-checked="false"]'))],
    ]);
    if (checked !== String(wantDismissed)) {
      await dismissed.click();
      await expect(dismissed).toHaveAttribute("aria-checked", String(wantDismissed));
    }
    await shutMore(within);
    return;
  }
  // Read again, since a press of Back takes the reading view away and draws the header again.
  const phone =
    within === page &&
    (await settledState("the Inbox's header", [
      ["phone", phoneOptionsTrigger],
      ["bar", barDismissed],
    ])) === "phone";
  if (phone) await phoneOptionsTrigger.click();
  const sheet = page.getByRole("dialog", { name: "Inbox options" });
  const host = phone ? sheet : within;
  const dismissed = host.locator("[data-dismissed-control]");
  await expect(dismissed).toHaveCount(1);
  const pressed = await settledState("the Inbox's Dismissed", [
    ["true", dismissed.and(page.locator('[aria-pressed="true"]'))],
    ["false", dismissed.and(page.locator('[aria-pressed="false"]'))],
  ]);
  if (pressed === String(wantDismissed)) {
    if (phone) {
      await page.keyboard.press("Escape");
      await expect(sheet).toHaveCount(0);
    }
  } else {
    await dismissed.click();
    if (phone) await expect(sheet).toHaveCount(0);
    else await expect(dismissed).toHaveAttribute("aria-pressed", String(wantDismissed));
  }
}

/** A Board strip picker or the List table's header filter, by the name it carries. */
export function filterPicker(page: Page, picker: "Claimed by" | "Labels" | "Status"): Locator {
  return page
    .getByRole("button", {
      name: new RegExp(`^(?:${picker}( · \\d+)?|Filter ${picker}(?:: \\d+ picked)?)$`),
    })
    .and(page.locator('[aria-haspopup="listbox"]'));
}

/** Toggles one option in an expanded strip's `Labels` or `Status` multi-select, then closes the
 *  popover with Escape so it never covers the control the test drives next. The trigger says
 *  whether the popover is open, and is read once the page has drawn it. */
export async function pickFilterOption(
  page: Page,
  picker: "Claimed by" | "Labels" | "Status",
  option: string
): Promise<void> {
  const trigger = filterPicker(page, picker);
  if ((await expandedState(`the ${picker} picker`, trigger)) === "shut") await trigger.click();
  await page
    .getByRole("option", {
      // "Done, not loaded" while closed issues are still out: its count would be a lie.
      name: new RegExp(
        `^${option.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}(?:, (?:\\d+ issues?|not loaded))?$`
      ),
    })
    .click();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("listbox")).toHaveCount(0);
}

/** The control labelled `label` that opens a list: the list's own button. A native select, which
 *  is what several of these lists were before each held a text box, is found by the same label, so
 *  a page that still draws one fails on that list by name rather than on a trigger not found. A
 *  label finds a trigger named by it alone or by it and then what the trigger shows, as a single
 *  pick's is (`MultiSelect`); a pattern finds a trigger whose name it matches. */
export function listTrigger(scope: Locator | Page, label: string | RegExp): Locator {
  const name =
    typeof label === "string"
      ? new RegExp(`^${label.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}(?: |$)`)
      : label;
  return scope.getByRole("button", { name }).or(scope.getByRole("combobox", { name }));
}

/** The panel a list's trigger names in `aria-controls` while the list stands open: the list is
 *  portalled out of its host, so it is found from its own trigger and from nothing page-wide, as
 *  `issueListOf` (`e2e/agents.ts`) finds the composer's. */
export function listOf(trigger: Locator): Locator {
  return trigger.locator("xpath=id(./@aria-controls)");
}

/** Picks the option named `option` from the list `trigger` opens, as a reader does: a press of
 *  the trigger, then of the option in the list's own panel (`listOf`). */
export async function pickFromList(trigger: Locator, option: string | RegExp): Promise<void> {
  await trigger.click();
  await listOf(trigger).getByRole("option", { exact: true, name: option }).click();
}
