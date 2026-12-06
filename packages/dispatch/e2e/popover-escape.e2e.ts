/** @stack real the command bar's own search reads `/api/v2/search-results`, and the inbox peek
 *  lists the asks the server holds for the reader */
import { CONTROL } from "../web/src/components/control-names";
import { createAsk, createIssue, createProject } from "./api";
import { control, openFilterPanel, rowControls } from "./filters";
import { modKey } from "./keyboard-palette";
import { expect, test } from "./test";
import { asUser } from "./users";

// Escape belongs to the layer the reader is in. Every popover in Dispatch hangs off one
// `AnchoredPanel`, which listens for Escape at the document's capture phase: without a check on
// where the press came from, a popover left open behind the command bar swallows the bar's own
// Escape, and the second press lands focus on nothing. A popover's layer stands over every
// dialog's, so the command bar that a key opens over an open popover closes the popover first,
// as a press outside it does (`closeUnderDialogs`): the bar's Escape then closes
// the bar alone, and the focus goes back to the popover's trigger.
test("the command bar's key over an open popover closes the popover first, and the bar's Escape then closes the bar alone with the focus on the popover's trigger", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Escape ownership row" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/projects/CORE/issues");
    const trigger = page
      .getByRole("columnheader", { name: /Status/ })
      .getByRole("button", { name: "Filter Status" });
    await trigger.click();
    const options = page.getByRole("listbox", { name: "Status" });
    await expect(options).toBeVisible();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const bar = page.getByRole("dialog", { name: "Search" });
    await expect(bar).toBeVisible();
    await expect(options, "the bar opened and left the popover open under it").toHaveCount(0);

    // The bar is the one layer open, so Escape closes it, and the focus goes back to the
    // trigger of the popover it closed as it opened, not to the body.
    await page.keyboard.press("Escape");
    await expect(bar).toHaveCount(0);
    await expect(options, "the bar's Escape opened the popover again").toHaveCount(0);
    expect(await page.evaluate(() => document.activeElement?.tagName)).not.toBe("BODY");
    await expect(trigger).toBeFocused();
  } finally {
    await context.close();
  }
});

// A list opened from inside a filter panel is part of that panel, which counts it. The command
// bar's key, pressed in the list, closes both, and the focus the list had goes to the filter
// panel's trigger, so the bar's Escape gives it back there, not to the list's own trigger, which
// went with the panel.
test("the command bar's key over a list opened inside an open filter panel closes both, and the bar's Escape gives the focus to the filter panel's trigger", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Nested filter row" });
  // The Inbox draws its filters only once it has a row to filter.
  await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Ship the filters?" },
    { actor: { id: "e2e-popover-escape", kind: "session" }, as: "agent" }
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    const panel = await openFilterPanel(page);
    const trigger = control(rowControls(page), CONTROL.panelTrigger);
    await page.getByRole("button", { name: "Filter by assignee" }).click();
    const options = page.getByRole("listbox", { name: "Assignee" });
    await expect(options).toBeVisible();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const bar = page.getByRole("dialog", { name: "Search" });
    await expect(bar).toBeVisible();
    await expect(options, "the bar opened and left the list open under it").toHaveCount(0);
    await expect(panel, "the bar opened and left the filter panel open under it").toHaveCount(0);

    await page.keyboard.press("Escape");
    await expect(bar).toHaveCount(0);
    await expect(trigger).toBeFocused();
  } finally {
    await context.close();
  }
});

// A panel inside a dialog closes itself and leaves the dialog open: the inbox peek is a dialog
// over the page, and its filters are the same popover.
test("Escape in a filter inside the inbox peek closes the filter, not the peek", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Peek dialog row" });
  // The peek draws its filters only once it has a row to filter.
  await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Ship the peek?" },
    { actor: { id: "e2e-popover-escape", kind: "session" }, as: "agent" }
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}`);
    await page
      .getByRole("navigation", { name: "Navigation" })
      .getByRole("button", { name: "Peek at the inbox without leaving this page" })
      .click();
    const peek = page.getByRole("dialog", { name: "Inbox" });
    await expect(peek).toBeVisible();
    // The row keeps its five fields in the panel its one **Filter** trigger opens, and that
    // panel is portalled to the body rather than drawn inside the peek.
    await openFilterPanel(page, peek);
    const trigger = page.getByRole("button", { name: "Filter by assignee" });
    await trigger.click();
    const options = page.getByRole("listbox", { name: "Assignee" });
    await expect(options).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(options).toHaveCount(0);
    await expect(peek).toBeVisible();
    await expect(trigger).toBeFocused();
  } finally {
    await context.close();
  }
});
