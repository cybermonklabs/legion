/** @stack real the Contents column of the Conversation outline as a navigator: a press on an entry
 *  opens that node, the page shows only it and what stands under it, with the way back above it,
 *  on screen at every width; while a node is open Contents marks it */

import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "NAVIGATOR";

async function send(path: string, body: object): Promise<string> {
  const response = await fetch(new URL(path, baseUrl), {
    body: JSON.stringify(body),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `${path}: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

function comment(key: string, under: string, body: string): Promise<string> {
  return send(`/api/v2/issues/${key}/comments`, { body, under });
}

function rowOf(page: Page, id: string): Locator {
  return page.getByTestId("tree-tab").locator(`[data-tree-row="${id}"]`);
}

async function contentsOf(page: Page, width: number): Promise<Locator> {
  const tab = page.getByTestId("tree-tab");
  if (width >= 600) return tab.locator("aside").getByRole("navigation", { name: "Contents" });
  const toggle = tab.getByRole("button", { exact: true, name: "Contents" });
  if ((await toggle.getAttribute("aria-expanded")) !== "true") await toggle.click();
  return tab.getByRole("navigation", { name: "Contents" });
}

const SIZES = [
  { height: 900, width: 1440 },
  { height: 900, width: 800 },
  { height: 844, width: 390 },
] as const;

test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "A navigator for the tree" });
});

for (const size of SIZES) {
  // SLOW(>=2s): a tree of seventeen posts, a page load and four presses.
  test(`tree-contents-opens (check 4db132e2) at ${size.width} px: a press on the entry of a node at the third level shows that node and the nodes under it, not the nodes beside it, with the way back to the nodes above it, on screen, also from inside another zoom`, async ({
    page,
  }) => {
    const key = (await createIssue({ project: PROJECT, title: "Nodes that open from Contents" }))
      .key;
    const first = await comment(
      key,
      `dispatch://${key}`,
      "The first post: a log that keeps order."
    );
    const second = await comment(
      key,
      `dispatch://${key}/comment/${first}`,
      "The second level: one writer at a time."
    );
    const third = await send(`/api/v2/issues/${key}/asks`, {
      options: [],
      question: "The third level: which store keeps the order?",
      under: `dispatch://${key}/comment/${second}`,
    });
    const under = await comment(
      key,
      `dispatch://${key}/ask/${third}`,
      "A reply under the third level."
    );
    const beside = await comment(
      key,
      `dispatch://${key}/comment/${second}`,
      "A post beside the third level."
    );
    for (let index = 1; index <= 12; index += 1) {
      await comment(
        key,
        `dispatch://${key}`,
        `A root post that makes the tree long, number ${index}.`
      );
    }
    const last = await comment(key, `dispatch://${key}`, "The last post: another branch.");
    const opened = rowOf(page, `ask/${third}`);

    await page.setViewportSize(size);
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const rows = page.getByTestId("tree-tab").locator("[data-tree-row]");
    await expect(rowOf(page, `comment/${last}`)).toBeVisible();
    const whole = await rows.count();
    const contents = await contentsOf(page, size.width);
    const marked = contents.locator('[data-tree-map][aria-current="true"]');
    const here = await marked.getAttribute("data-tree-map");
    const way = page.locator("[data-tree-crumbs]");

    await contents.locator(`[data-tree-map="ask/${third}"]`).click();
    await expect(
      rowOf(page, `comment/${under}`),
      `${size.width} px: the node under it`
    ).toBeVisible();
    await expect(opened).toBeVisible();
    for (const gone of [`comment/${beside}`, `comment/${second}`, `comment/${first}`]) {
      await expect(rowOf(page, gone), `${size.width} px: ${gone} is still drawn`).toHaveCount(0);
    }
    await expect(rows).toHaveCount(2);
    for (const name of [
      "Whole tree",
      "The first post: a log that keeps order.",
      "The second level: one writer at a time.",
    ]) {
      await expect(way.getByRole("button", { exact: true, name })).toBeVisible();
    }
    const wayBottom = await way.evaluate((each) => each.getBoundingClientRect().bottom);
    const nodeTop = await opened.evaluate((each) => each.getBoundingClientRect().top);
    expect(wayBottom, `${size.width} px: the way back stands below the node`).toBeLessThanOrEqual(
      nodeTop
    );
    await expect(way, `${size.width} px: the way back is off the screen`).toBeInViewport();
    await expect(opened, `${size.width} px: the node is off the screen`).toBeInViewport();
    await expect(opened).toBeFocused();
    await expect(marked).toHaveAttribute("data-tree-map", `ask/${third}`);

    await page.keyboard.press("j");
    await expect(rowOf(page, `comment/${under}`)).toBeFocused();
    await page.keyboard.press(".");
    await expect(rows).toHaveCount(1);
    await contents.locator(`[data-tree-map="comment/${last}"]`).click();
    await expect(
      rows.first(),
      `${size.width} px: a press outside the open branch opened nothing`
    ).toHaveAttribute("data-tree-row", `comment/${last}`);
    await expect(rows).toHaveCount(1);
    await expect(rowOf(page, `comment/${last}`)).toBeInViewport();
    await expect(marked).toHaveAttribute("data-tree-map", `comment/${last}`);

    await way.getByRole("button", { exact: true, name: "Whole tree" }).click();
    await expect(rows).toHaveCount(whole);
    await expect(way).toHaveCount(0);
    if (here === null) await expect(marked).toHaveCount(0);
    else await expect(marked).toHaveAttribute("data-tree-map", here);
  });
}

// SLOW(>=2s): two posts, a page load, two stored replies and a reload.
test("tree-zoom-write: with a post open alone, Enter writes a reply that shows under it, Shift+Tab leaves the reply there, and the whole tree holds it in that place after a reload", async ({
  page,
}) => {
  const key = (await createIssue({ project: PROJECT, title: "A reply inside a zoom" })).key;
  const post = await comment(key, `dispatch://${key}`, "The post that is open alone.");
  await comment(key, `dispatch://${key}`, "Another post at the top.");
  await page.setViewportSize({ height: 900, width: 800 });
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const rows = page.getByTestId("tree-tab").locator("[data-tree-row]");
  await expect(rows).toHaveCount(2);

  await rowOf(page, `comment/${post}`).focus();
  await page.keyboard.press(".");
  await expect(rows).toHaveCount(1);
  await page.keyboard.press("Enter");
  const line = page.locator("[data-tree-line]");
  await expect(line, "Enter opened no row that shows").toHaveCount(1);
  await expect(line.locator("textarea")).toBeFocused();
  await expect(line).toHaveAttribute("aria-level", "2");
  await page.keyboard.press("Shift+Tab");
  await expect(line, "Shift+Tab took the row out of sight").toHaveAttribute("aria-level", "2");
  const words = "A reply written inside the zoom.";
  await page.keyboard.type(words);
  await page.keyboard.press("Escape");
  const reply = page.locator('[data-tree-row^="comment/"]').filter({ hasText: words });
  await expect(reply).toHaveCount(1);
  await reply.focus();
  await page.keyboard.press("Shift+Tab");
  await expect(reply).toHaveAttribute("aria-level", "2");

  await page.reload();
  await expect(rows).toHaveCount(3);
  await expect(reply).toHaveAttribute("aria-level", "2");
  await expect(rows.nth(1)).toContainText(words);
});
