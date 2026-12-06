import { expect, type Locator, type Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { control, openFilterPanel, rowControls } from "./filters";
import { isPhone } from "./reading-pane";
import { expandedState, settledState } from "./settled";

/**
 * The Inbox's `?assignee=` control (the Assignee field `features/inbox/Inbox.tsx` draws), one of
 * the five fields the bar's **Filter** button opens (INFRA-450; before it, the control stood in the
 * bar itself).
 * Driving it, rather than opening a filtered address, is what a test needs when the Inbox must
 * stay mounted across the change: a pick is a client-side `replace`, so the marks, drafts and
 * held responses the page is carrying survive it, where `page.goto` would lose them.
 */

/** The filter's trigger, whatever its selection reads (`Assignee · you`, `· everyone`, `· 2`);
 *  absent until the bar's **Filter** panel is open. */
export function assigneeFilter(page: Page): Locator {
  return page.getByRole("button", { name: "Filter by assignee" });
}

/** The popover's rows; absent while it is shut. */
export function assigneeOptions(page: Page): Locator {
  return page.getByRole("listbox", { name: "Assignee options" });
}

/** On a phone the Inbox page's one bar holds the row of Filter, Mark all read and View under
 *  Inbox options, which opens them in a panel over the list (`ControlRow`'s `phone`): opens it
 *  unless it is open. Nothing to do on a wider page. The drawer's row stands as it always has, so
 *  a row that drives the drawer never calls this. */
export async function showPhoneOptions(page: Page): Promise<void> {
  if (!isPhone(page)) return;
  const trigger = page.getByRole("button", { exact: true, name: "Inbox options" });
  if ((await expandedState("the Inbox's options", trigger)) === "shut") await trigger.click();
  await expect(page.getByRole("dialog", { name: "Inbox options" })).toBeVisible();
}

/** Shuts the panel `showPhoneOptions` opens, as a reader does, by Inbox options itself, unless it
 *  is shut. Nothing to do on a wider page. */
export async function hidePhoneOptions(page: Page): Promise<void> {
  if (!isPhone(page)) return;
  const trigger = page.getByRole("button", { exact: true, name: "Inbox options" });
  if ((await expandedState("the Inbox's options", trigger)) === "open") await trigger.click();
  await expect(page.getByRole("dialog", { name: "Inbox options" })).toHaveCount(0);
}

/** The Done control (`DoneControl`, `web/src/features/inbox/DoneControls.tsx`) inside `within`:
 *  the end of the Inbox page's header line from 768 px, the head of a phone's Inbox options
 *  panel, or the drawer's header line, before its Close. */
export function doneControl(within: Locator | Page): Locator {
  return within.locator("[data-done-control]");
}

/** Presses the Done control inside `within` - the page, or the Inbox drawer - as a reader does:
 *  into Done (`shows: "done"`) or back to the Inbox from it (`"inbox"`). The control has to stand
 *  the other way first, so a press that would toggle the view a row did not expect fails here,
 *  and the press is waited for: the control pressed or let go, and on a phone's page, where the
 *  control leads the Inbox options panel this opens first and shuts after, the bar named for the
 *  view (`PhoneInboxBar`). */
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

/** Opens the page's five filter fields unless they are open already, and hands back the panel
 *  the row's one **Filter** trigger opens. On a phone the row is under Inbox options, which this
 *  opens first (`showPhoneOptions`). */
export async function openFilterFields(page: Page): Promise<Locator> {
  await showPhoneOptions(page);
  return openFilterPanel(page);
}

/** How many rows the **Type** filter counts for one of its values, read off that option's own
 *  accessible name. `within` is the surface whose row opens the panel - the page itself, or the
 *  drawer; on a phone the page's row is under Inbox options, which the caller opens first
 *  (`showPhoneOptions`). Before this answers, the popover and then the panel are shut again, one
 *  Escape each, as `closeAssigneeFilter` shuts them. The panel can hang over the list's rows, so
 *  the next press or read of the list is not made through it. The fields themselves are portalled
 *  to the body, so they are read off the page rather than through `within`. */
export async function typeFilterCount(
  page: Page,
  name: string,
  within: Locator | Page = page
): Promise<number> {
  const panel = await openFilterPanel(page, within);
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
 *  a phone the bar's Inbox search opens the box first, unless it is open. */
export async function searchInbox(page: Page, text: string): Promise<void> {
  if (isPhone(page)) {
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
 *  innermost layer the press comes from: the popover first, then the panel. */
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
