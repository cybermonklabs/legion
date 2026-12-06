import { expect, type Locator, type Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { control, openDisplayMenu, openFilterPanel, rowControls } from "./filters";
import { hasReadingPane } from "./reading-pane";
import { expandedState, settledState } from "./settled";

/**
 * The Inbox's `?assignee=` control (the Assignee field `features/inbox/Inbox.tsx` draws), one of
 * the five fields the bar's **Filter** button opens (INFRA-450; before it, the control stood in the
 * bar itself).
 * Driving it, rather than opening a filtered address, is what a test needs when the Inbox must
 * stay mounted across the change: a pick is a client-side `replace`, so the marks, drafts and
 * held responses the page is carrying survive it, where `page.goto` would lose them.
 */

/** The filter's row in the Filter fields (the field list's Assignee row), whatever its value
 *  reads; absent until the bar's **Filter** panel, or a phone's Inbox options, is open. */
export function assigneeFilter(page: Page): Locator {
  return page.getByRole("button", { name: "Filter by assignee" });
}

/** What the Assignee row says it holds, on its value track (the panels design, 4.3): "You" for
 *  the reader's own list, "Everyone" for the cleared filter, else the people picked - joined
 *  while they fit, "You +1" or a count ("3 people") where they do not, the whole list its
 *  `title`. */
export function assigneeValue(page: Page): Locator {
  return assigneeFilter(page).locator(":scope > span").nth(1);
}

/** The popover's rows; absent while it is shut. */
export function assigneeOptions(page: Page): Locator {
  return page.getByRole("listbox", { name: "Assignee options" });
}

/** On the phone layout the Inbox page's one bar holds the row of Filter, Mark all read and View
 *  under Inbox options, which opens them in a panel over the list (`ControlRow`'s `phone`):
 *  opens it unless it is open. Nothing to do beside the reading column. The drawer's row stands
 *  as it always has, so a row that drives the drawer never calls this. */
export async function showPhoneOptions(page: Page): Promise<void> {
  if (hasReadingPane(page)) return;
  const trigger = page.getByRole("button", { exact: true, name: "Inbox options" });
  if ((await expandedState("the Inbox's options", trigger)) === "shut") await trigger.click();
  await expect(page.getByRole("dialog", { name: "Inbox options" })).toBeVisible();
}

/** Shuts the panel `showPhoneOptions` opens, as a reader does, by Inbox options itself, unless it
 *  is shut. Nothing to do on a wider page. */
export async function hidePhoneOptions(page: Page): Promise<void> {
  if (hasReadingPane(page)) return;
  const trigger = page.getByRole("button", { exact: true, name: "Inbox options" });
  if ((await expandedState("the Inbox's options", trigger)) === "open") await trigger.click();
  await expect(page.getByRole("dialog", { name: "Inbox options" })).toHaveCount(0);
}

/** Where the Inbox page's phone layout draws its controls: the Inbox options sheet, which holds
 *  Done, the switch, the five filter fields and View's sections themselves, as one field list
 *  (`ControlRow`'s `phone.fields`; the panels design, 9), with no Filter or View trigger. */
export function phoneOptions(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: "Inbox options" });
}

/** Whether `within` is the Inbox page's phone layout, whose controls stand in the Inbox options
 *  sheet (`phoneOptions`): below the split width, where no reading column is drawn. The drawer
 *  keeps its own row. */
export function onPhonePage(page: Page, within: Locator | Page): boolean {
  return within === page && !hasReadingPane(page);
}

/** Opens the five filter fields of the surface `within` unless they are open already, and hands
 *  back what holds them: the panel the row's one **Filter** trigger opens, or on the page's phone
 *  layout the Inbox options sheet, which this opens and which draws the fields itself. */
export async function openFilterFields(
  page: Page,
  within: Locator | Page = page
): Promise<Locator> {
  if (!onPhonePage(page, within)) return openFilterPanel(page, within);
  await showPhoneOptions(page);
  return phoneOptions(page);
}

/** Opens the **View** sections of the surface `within`, and hands back what holds them: the
 *  View panel, or on the page's phone layout the Inbox options sheet, which draws them itself.
 *  Each section is a row there (`openViewField`, `chooseViewField`). */
export async function openViewFields(page: Page, within: Locator | Page = page): Promise<Locator> {
  if (!onPhonePage(page, within)) return openDisplayMenu(page, "View", within);
  await showPhoneOptions(page);
  return phoneOptions(page);
}

/**
 * Shows Done (`shown`) or the Inbox on the surface `within` - the page, or the Inbox drawer - by
 * its one **Done** control (the panels design, 6.2), pressed unless it already says so
 * (`aria-pressed`): at the end of the head's line, or of the drawer's, or on the page's phone
 * layout the first row of the Inbox options sheet, which this opens and shuts again (a press of
 * Done there shuts it itself). Waits until the page's address names the view.
 */
export async function showDone(
  page: Page,
  shown: boolean,
  within: Locator | Page = page
): Promise<void> {
  const phone = onPhonePage(page, within);
  if (phone) await showPhoneOptions(page);
  const done = (phone ? phoneOptions(page) : within).locator("[data-done-control]");
  await expect(done).toHaveCount(1);
  // The Done control was counted above; its pressed state follows the loaded address.
  if ((await done.getAttribute("aria-pressed")) === String(shown)) {
    if (phone) await hidePhoneOptions(page);
  } else {
    await done.click();
    if (phone) await expect(phoneOptions(page)).toHaveCount(0);
    else await expect(done).toHaveAttribute("aria-pressed", String(shown));
  }
  if (within === page) {
    await expect
      .poll(() => new URL(page.url()).searchParams.get("show"))
      .toBe(shown ? "done" : null);
  }
}

/** How many rows the **Type** filter counts for one of its values, read off that option's own
 *  accessible name. `within` is the surface whose row opens the panel - the page itself, or the
 *  drawer; on the page's phone layout the fields stand in the Inbox options sheet, which this
 *  opens (`openFilterFields`). Before this answers, the field's choices and then the panel are
 *  shut again, one Escape each, as `closeAssigneeFilter` shuts them. The panel can hang over the
 *  list's rows, so the next press or read of the list is not made through it. The fields
 *  themselves are portalled to the body, so they are read off the page rather than through
 *  `within`. */
export async function typeFilterCount(
  page: Page,
  name: string,
  within: Locator | Page = page
): Promise<number> {
  const panel = await openFilterFields(page, within);
  const trigger = page.getByRole("button", { name: "Filter by type" });
  if ((await expandedState("the Type filter", trigger)) === "shut") await trigger.click();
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

/** Opens the popover unless it is open already; the trigger says which it is. */
export async function openAssigneeFilter(page: Page): Promise<void> {
  await openFilterFields(page);
  const trigger = assigneeFilter(page);
  if ((await expandedState("the assignee filter", trigger)) === "shut") {
    await trigger.click();
  }
  await expect(assigneeOptions(page)).toHaveCount(1);
}

/** Ticks one of the popover's rows - a login, or `Unassigned` - and leaves the popover open, as
 *  the control does. A row's accessible name carries its detail (`alice, you`), so `option` is
 *  matched as a substring of it. */
export async function pickAssignee(page: Page, option: string): Promise<void> {
  await openAssigneeFilter(page);
  await assigneeOptions(page).getByRole("option", { name: option }).click();
}

/** The popover's own `Clear assignee`: the cleared filter, every question. */
export async function clearAssigneeFilter(page: Page): Promise<void> {
  await openAssigneeFilter(page);
  await page.getByRole("button", { name: "Clear assignee" }).click();
}

/** The Inbox's own search box, beside the assignee filter in the header: the `?q=` the list
 *  narrows itself by (`features/inbox/inbox-search.ts`), which `f` also puts the focus in. On a
 *  phone it stands in the bar's name while the bar's Search has opened it. */
export function inboxSearchBox(page: Page): Locator {
  return page.getByRole("searchbox", { name: "Search asks" });
}

/** Types `text` into that box, as a reader does: the whole field, replacing whatever it held. On
 *  the phone layout the bar's Inbox search opens the box first, unless it is open. */
export async function searchInbox(page: Page, text: string): Promise<void> {
  if (!hasReadingPane(page)) {
    const search = page
      .locator("[data-inbox-phone-bar]")
      .getByRole("button", { exact: true, name: "Inbox search" });
    const state = await settledState("the Inbox's search", [
      ["open", inboxSearchBox(page)],
      ["shut", search],
    ]);
    if (state === "shut") await search.click();
  }
  await inboxSearchBox(page).fill(text);
}

/** Closes the popover the way a reader does, and the panel it is drawn in with it, waiting
 *  until both are gone so whatever they covered is reachable again. Escape is handled by the
 *  innermost layer the press comes from: the field's choices first, then the panel - the Filter
 *  panel, or on the page's phone layout the Inbox options sheet that holds the fields. */
export async function closeAssigneeFilter(page: Page): Promise<void> {
  await page.keyboard.press("Escape");
  await expect(assigneeOptions(page)).toHaveCount(0);
  if (onPhonePage(page, page)) {
    await page.keyboard.press("Escape");
    await expect(phoneOptions(page)).toHaveCount(0);
    return;
  }
  const panel = page.getByRole("dialog", { name: "Filter" });
  const panelTrigger = control(rowControls(page), CONTROL.panelTrigger);
  if ((await expandedState("the row's filter trigger", panelTrigger)) === "open") {
    await page.keyboard.press("Escape");
    await expect(panel).toHaveCount(0);
  }
}
