/** @stack real the server seeds an issue and one post of the reader's; the row reads the
 *  conversation tree of the one issue page and drives the post's menu, the clipboard and the
 *  command palette */
import { createIssue, createProject } from "./api";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-arrivals";

const NEW_PAGE = "conversation=tree&issue_page=new";

async function seedPost(): Promise<{ readonly id: string; readonly key: string }> {
  await createProject({ key: "MENU", name: "A row's menu" });
  const { key } = await createIssue({ project: "MENU", title: "A post with a menu" });
  const id = await comment(key, `dispatch://${key}`, "A post whose menu opens a dialog.", false);
  return { id, key };
}

function postRow(page: Page, id: string): Locator {
  return page.getByTestId("tree-tab").locator(`[data-tree-row="comment/${id}"]`);
}

function menuAct(page: Page, act: string): Locator {
  return page.locator(`[data-tree-menu] [data-tree-menu-act="${act}"]`);
}

// SLOW(>=2s): one issue and one post seeded, then one load of Conversation.
test("Copy reference in a post's menu copies the post's reference and gives the row the focus", async ({
  page,
}) => {
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.setViewportSize({ height: 900, width: 1440 });
  const { id, key } = await seedPost();
  await page.goto(`/issues/${key}/conversation?${NEW_PAGE}`);
  const row = postRow(page, id);
  await expect(row, "the post draws no row").toBeVisible();
  await row.locator("[data-tree-bullet]").click();
  await menuAct(page, "copy").click();
  await expect
    .poll(() => page.evaluate(() => navigator.clipboard.readText()), {
      message: "Copy reference copied another text",
    })
    .toBe(`dispatch://${key}/comment/${id}`);
  await expect(row, "Copy reference left the focus off the row").toBeFocused();
});

// SLOW(>=2s): one issue and one post seeded, then one load of Conversation and the palette.
test("a dialog opened from an act of a row's menu gives the focus back to the row", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const { id, key } = await seedPost();
  await page.goto(`/issues/${key}/conversation?${NEW_PAGE}`);
  const row = postRow(page, id);
  await expect(row, "the post draws no row").toBeVisible();
  await row.locator("[data-tree-bullet]").click();
  const copy = menuAct(page, "copy");
  await expect(copy, "the post's menu offers no Copy reference").toBeVisible();
  await copy.focus();
  await page.keyboard.press("ControlOrMeta+k");
  await expect(page.getByRole("dialog"), "Ctrl+K opens no dialog").toBeVisible();
  await expect(copy, "the act stayed drawn once the row lost the focus").toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog"), "Escape leaves the dialog open").toHaveCount(0);
  await expect(
    row,
    "the dialog's close left the focus off the row that held the act"
  ).toBeFocused();
});
