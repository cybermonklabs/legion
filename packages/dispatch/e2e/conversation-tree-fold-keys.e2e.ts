/** @stack real the tree's own keys at 1280 x 900, over posts the server stores and draws: o folds
 *  and unfolds the focused row, z unfolds every row the reader folded, f goes from link to link in
 *  the row's words, and Escape goes back from a link to its row, and from the row out of the tree
 *  to the next stop after it, also after a caret in the row was left */

import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { nextFrames, withAnimationFramesHeld } from "./frames";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "FOLDK";

const DESKTOP = { height: 900, width: 1280 };

let made = false;

test.beforeEach(() => {
  made = false;
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "The tree's own keys" });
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

function treeOf(page: Page): Locator {
  return page.getByRole("tree", { name: "Conversation tree" });
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="comment/${id}"]`);
}

async function twoBranches(
  page: Page,
  title: string
): Promise<{
  readonly deeper: string;
  readonly other: string;
  readonly reply: string;
  readonly top: string;
  readonly under: string;
}> {
  await page.setViewportSize(DESKTOP);
  const key = await newIssue(title);
  const top = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const reply = await comment(
    key,
    `dispatch://${key}/comment/${top}`,
    "Each reader holds a lease."
  );
  const deeper = await comment(key, `dispatch://${key}/comment/${reply}`, "A lease runs out.");
  const other = await comment(key, `dispatch://${key}`, "The log keeps its order.");
  const under = await comment(key, `dispatch://${key}/comment/${other}`, "Each write is numbered.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, deeper)).toBeVisible();
  await expect(rowOf(page, under)).toBeVisible();
  return { deeper, other, reply, top, under };
}

// SLOW(>=2s): one page load; a row folded and unfolded by key.
test("tree-fold-key: o folds the focused row and unfolds it, and the focus stays on it", async ({
  page,
}) => {
  const { deeper, reply, top } = await twoBranches(page, "Fold a row by key");
  const first = rowOf(page, top);
  await first.focus();
  await expect(first).toHaveAttribute("aria-selected", "true");
  await page.keyboard.press("o");
  await expect(rowOf(page, reply), "o on a row folds what stands under it").toHaveCount(0);
  await expect(rowOf(page, deeper)).toHaveCount(0);
  await expect(first).toHaveAttribute("aria-expanded", "false");
  await expect(first, "o leaves the focus on the row it folded").toBeFocused();
  await page.keyboard.press("o");
  await expect(rowOf(page, deeper), "o on a folded row unfolds it").toBeVisible();
  await expect(first).toHaveAttribute("aria-expanded", "true");
  await expect(first, "o leaves the focus on the row it unfolded").toBeFocused();
});

// SLOW(>=2s): one page load; two rows folded, then unfolded by one key.
test("tree-unfold-all-key: z unfolds every row the reader folded, and the focus stays on its row", async ({
  page,
}) => {
  const { deeper, other, reply, top, under } = await twoBranches(page, "Unfold the tree by key");
  await rowOf(page, top).focus();
  await page.keyboard.press("ArrowLeft");
  await expect(rowOf(page, reply)).toHaveCount(0);
  const second = rowOf(page, other);
  await second.focus();
  await page.keyboard.press("ArrowLeft");
  await expect(rowOf(page, under)).toHaveCount(0);
  await page.keyboard.press("z");
  await expect(rowOf(page, deeper), "z unfolds the first row the reader folded").toBeVisible();
  await expect(rowOf(page, under), "z unfolds the second row the reader folded").toBeVisible();
  await expect(second, "z leaves the focus on its row").toBeFocused();
});

// SLOW(>=2s): one page load; a row's two links reached by key, round and round.
test("tree-link-key: f goes to the next link in the focused row's words, from the last back to the first, and stops on no other anchor of a link", async ({
  page,
}) => {
  await page.setViewportSize(DESKTOP);
  const key = await newIssue("Links in a row");
  const post = await comment(
    key,
    `dispatch://${key}`,
    `Read [the **spec** rule](dispatch://${key}/spec) and [the guide](https://example.com/guide) first.`
  );
  await comment(key, `dispatch://${key}`, "A post with no link.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = rowOf(page, post);
  await row.focus();
  await expect(row).toHaveAttribute("aria-selected", "true");
  const spec = row.getByRole("link", { name: "the spec rule" });
  const guide = row.getByRole("link", { name: /^the guide/ });
  await expect(spec).toHaveCount(1);
  await expect(guide).toHaveCount(1);

  for (const [press, link, name] of [
    [1, spec, "the spec rule"],
    [2, guide, "the guide"],
    [3, spec, "the spec rule again"],
  ] as const) {
    await page.keyboard.press("f");
    await expect(link, `f press ${press} reached ${name}`).toBeFocused();
    expect(
      await page.evaluate(() => document.activeElement?.closest("[data-tree-words]") !== null),
      `f press ${press} left the row's words`
    ).toBe(true);
  }
});

// SLOW(>=2s): one page load; the way out of the tree from a link, from a row, and from a new row's caret.
test("tree-escape: Escape on a row's link gives the row back, Escape on the row leaves the tree for the next stop after it, and after Enter's caret Escape gives the row back and a second leaves the tree", async ({
  page,
}) => {
  await page.setViewportSize(DESKTOP);
  const key = await newIssue("The way out of the tree");
  const post = await comment(
    key,
    `dispatch://${key}`,
    "Keep [the guide](https://example.com/guide) in mind."
  );
  await comment(key, `dispatch://${key}`, "The last post of the tree.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const tree = treeOf(page);
  const row = rowOf(page, post);
  const after = page.locator("[data-tree-blank]");
  await expect(after).toBeVisible();
  await row.focus();
  await expect(row).toHaveAttribute("aria-selected", "true");

  const link = row.getByRole("link", { name: /^the guide/ });
  await link.focus();
  await expect(link).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(row, "Escape on the row's link gives the row back").toBeFocused();
  await page.keyboard.press("Escape");
  await expect(after, "Escape on the row goes to the next stop after the tree").toBeFocused();
  await expect(tree.locator(":focus"), "no part of the tree holds the focus").toHaveCount(0);

  await row.focus();
  await page.keyboard.press("Enter");
  const field = tree.getByRole("textbox", { name: "Row words" });
  await expect(field, "Enter puts the caret in a new row beside the post").toBeFocused();
  await withAnimationFramesHeld(page, async () => {
    await page.keyboard.press("Escape");
    await expect(field).toHaveCount(0);
    await expect(row, "Escape in the caret gives the row back").toBeFocused();
    await page.keyboard.press("Escape");
    await expect(after, "a second Escape leaves the tree").toBeFocused();
  });
  await nextFrames(page);
  await expect(after, "focus stays outside the tree after the next frame").toBeFocused();
  await expect(page.locator("[data-tree-row]:focus")).toHaveCount(0);
});
