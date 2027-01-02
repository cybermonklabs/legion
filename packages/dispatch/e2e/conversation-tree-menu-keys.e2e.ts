/** @stack real the menu of a row of the conversation tree at 1280 x 900, by the keyboard alone, over
 *  posts the server stores and draws: Shift+F10 and the Menu key on a focused row open its menu
 *  with the focus on its first item, Escape gives the focus back to the row, and Copy reference
 *  reached from there puts the row's reference on the clipboard */

import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "MENUK";

const DESKTOP = { height: 900, width: 1280 };

let made = false;

test.beforeEach(() => {
  made = false;
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "The row menu by key" });
    made = true;
  }
  return (await createIssue({ project: PROJECT, title })).key;
}

async function comment(key: string, under: string, body: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="comment/${id}"]`);
}

async function twoPosts(
  page: Page,
  title: string
): Promise<{ readonly key: string; readonly reply: string; readonly top: string }> {
  await page.setViewportSize(DESKTOP);
  const key = await newIssue(title);
  const top = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const reply = await comment(
    key,
    `dispatch://${key}/comment/${top}`,
    "Each reader holds a lease."
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, reply)).toBeVisible();
  return { key, reply, top };
}

for (const [name, key] of [
  ["shift-f10", "Shift+F10"],
  ["menu", "ContextMenu"],
] as const) {
  // SLOW(>=2s): one page load; a row's menu opened by key and closed again.
  test(`tree-menu-key-${name}: ${key} on a focused row opens the row's menu with the focus on its first item, and Escape gives the focus back to the row`, async ({
    page,
  }) => {
    const { top } = await twoPosts(page, `The row menu by ${key}`);
    const row = rowOf(page, top);
    await row.focus();
    await expect(row).toHaveAttribute("aria-selected", "true");
    await page.keyboard.press(key);
    const menu = page.getByRole("menu");
    await expect(menu, `${key} opens the row's menu`).toBeVisible();
    await expect(row.locator("[data-tree-bullet]")).toHaveAttribute("aria-expanded", "true");
    await expect(
      menu.getByRole("menuitem").first(),
      "the focus goes to the first item"
    ).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(menu).toHaveCount(0);
    await expect(row, "Escape gives the focus back to the row").toBeFocused();
  });
}

// SLOW(>=2s): one page load; a row's reference copied from the menu Shift+F10 opened.
test("tree-menu-key-copy: from the menu Shift+F10 opened, Copy reference puts the row's reference on the clipboard, says Copied and gives the focus back to the row", async ({
  page,
}) => {
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  const { key, reply } = await twoPosts(page, "Copy a row's reference by key");
  const row = rowOf(page, reply);
  await row.focus();
  await page.keyboard.press("Shift+F10");
  const copy = page.getByRole("menu").getByRole("menuitem", { name: "Copy reference" });
  await expect(copy).toBeVisible();
  await copy.press("Enter");
  await expect(page.getByRole("menu")).toHaveCount(0);
  await expect(row, "the focus goes back to the row").toBeFocused();
  await expect(page.locator("[data-tree-copied]")).toHaveText("Copied");
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
    `dispatch://${key}/comment/${reply}`
  );
});
