/** @stack real the command bar's own search reads `/api/v1/search/results`, and the inbox peek
 *  lists the asks the server holds for the reader */
import { CONTROL } from "../web/src/components/control-names";
import { createAsk, createIssue, createProject } from "./api";
import { control, openFilterPanel, rowControls } from "./filters";
import { modKey } from "./keyboard-palette";
import { expect, test } from "./test";
import { asUser } from "./users";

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

    await page.keyboard.press("Escape");
    await expect(bar).toHaveCount(0);
    await expect(options, "the bar's Escape opened the popover again").toHaveCount(0);
    expect(await page.evaluate(() => document.activeElement?.tagName)).not.toBe("BODY");
    await expect(trigger).toBeFocused();
  } finally {
    await context.close();
  }
});

test("the command bar's key over a list opened inside an open filter panel closes both, and the bar's Escape gives the focus to the filter panel's trigger", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Nested filter row" });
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

test("Escape in a filter inside the inbox peek closes the filter, not the peek", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Peek dialog row" });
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
