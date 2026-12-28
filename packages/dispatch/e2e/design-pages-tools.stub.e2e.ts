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
  const parent = await api.createIssue({ project: "CORE", title: "Parent of the focus case" });
  await api.patchIssue(issue.key, { advances: [priority.id], parent: parent.key, status: "in_progress" });
  return { id: priority.id, issue: issue.key, parent: parent.key };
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
  const row = page.getByRole("row").filter({ hasText: "Check the next focus stop" });
  await expect(row).toBeVisible();
  const issue = row.getByRole("link", { name: scene.issue, exact: true });
  const title = row.getByRole("link", { name: `${scene.issue} Check the next focus stop` });
  const parent = row.getByRole("link", { name: scene.parent, exact: true });
  await expect(issue).toHaveAttribute("href", `/issues/${scene.issue}`);
  await expect(title).toHaveAttribute("href", `/issues/${scene.issue}`);
  await expect(parent).toHaveAttribute("href", `/issues/${scene.parent}`);
  const before = await editor.innerText();
  const result = await walkFocus(page, {
    name: "Priority tools",
    path,
    focusRoots: [
      ".dispatch-description",
      'a[title="Open in CORE"]',
      '[aria-label="Issues by status"] button',
      'input[aria-label="Search issues"]',
      'input[aria-label="Select every row on this page"]',
      "[data-issue-row]",
    ],
  });
  expect(result.editor).toBeGreaterThan(0);
  expect(result.editorChecked, "Description was not audited").toBe(true);
  expect(result.nextAfterEditor).toBe("Open in CORE");
  const sequence = [
    editor,
    page.getByRole("link", { name: "Open in CORE", exact: true }),
    page.getByRole("button", { name: "In progress 1", exact: true }),
    page.getByRole("searchbox", { name: "Search issues" }),
    page.getByRole("checkbox", { name: "Select every row on this page" }),
    row.getByRole("checkbox", { name: `Select ${scene.issue}` }),
    issue,
    title,
    parent,
  ];
  const indices = await Promise.all(sequence.map(stop =>
    stop.evaluate(node => [...window.__walkSeen].indexOf(node))
  ));
  console.log("PRIORITY_TAB_ORDER", indices);
  expect(indices[0]).toBeGreaterThanOrEqual(0);
  expect(indices.slice(1, 4), "Tab after Description must reach the project, status, then search")
    .toEqual([indices[0] + 1, indices[0] + 2, indices[0] + 3]);
  for (let index = 4; index < indices.length; index++) {
    expect(indices[index], `Tab order at ${sequence[index]}`).toBeGreaterThan(indices[index - 1]);
  }
  await expect(editor).not.toBeFocused();
  expect(await editor.innerText()).toBe(before);
});
