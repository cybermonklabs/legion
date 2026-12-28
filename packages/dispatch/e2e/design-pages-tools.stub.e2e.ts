/** @stack stub The search and priority controls use recorded answers, not mutable account data. */
import { expect, type Locator } from "@playwright/test";
import * as api from "./api";
import { walkFocus } from "./design-pages";
import { seedNavColumn } from "./nav-seed";
import { stubbed } from "./stub/stub-test";

const test = stubbed(async () => {
  await seedNavColumn(api);
  const priority = await api.createPriority({
    description: "- Parent\n- Target\n",
    owner: "alice",
    title: "Keyboard exit",
  });
  const issue = await api.createIssue({ project: "CORE", title: "Check the next focus stop" });
  await api.patchIssue(issue.key, { advances: [priority.id], status: "in_progress" });
  return { id: priority.id };
});

async function expectOutline(control: Locator, name: string) {
  const outline = await control.evaluate((node) => {
    const { outlineStyle, outlineWidth } = getComputedStyle(node);
    return { style: outlineStyle, width: Number.parseFloat(outlineWidth) };
  });
  expect.soft(outline.style, `${name} has no visible focus outline`).not.toBe("none");
  expect.soft(outline.width, `${name} needs a 2 px focus outline`).toBeGreaterThanOrEqual(2);
}

test("the search box shows focus under forced colours", async ({ page, scene }) => {
  expect(scene.id).toBeTruthy();
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.emulateMedia({ forcedColors: "active" });
  await page.goto("/");
  expect(
    await page.evaluate(() => matchMedia("(forced-colors: active)").matches),
    "UNKNOWN: forced colors not active"
  ).toBe(true);
  const inbox = page.getByRole("searchbox", { name: "Search asks" });
  await expect(inbox).toBeVisible();
  await page.keyboard.press("f");
  await expect(inbox).toBeFocused();
  await expectOutline(inbox.locator(".."), "Search asks");
  await page.keyboard.press("Escape");
  await page.keyboard.press("Tab");
  await page.keyboard.press("?");
  const shortcuts = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  const filter = shortcuts.getByRole("searchbox", { name: "Filter shortcuts" });
  await expect(filter).toBeFocused();
  await expectOutline(filter, "Filter shortcuts");
});

test("the priority Description and the next stop show focus without changing the list", async ({ page, scene }) => {
  const path = `/priorities/${scene.id}`;
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(path);
  const editor = page.getByRole("textbox", { name: "Description", exact: true });
  await expect(editor).toContainText("Target");
  await expect(page.getByRole("searchbox", { name: "Search issues" })).toBeVisible();
  await expect(page.getByRole("row").filter({ hasText: "Check the next focus stop" })).toBeVisible();
  const before = await editor.innerText();
  const result = await walkFocus(page, {
    name: "Priority tools",
    path,
    focusRoots: [".dispatch-description", 'input[aria-label="Search issues"]', "[data-issue-row]"],
  });
  expect(result.editor).toBeGreaterThan(0);
  expect(result.editorChecked, "Description was not audited").toBe(true);
  expect(result.checkedAfterEditor, "No checked stop after Description").toBe(true);
  await expect(editor).not.toBeFocused();
  expect(await editor.innerText()).toBe(before);
});
