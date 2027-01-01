/** @stack real the way back above an opened node of the Conversation outline: with more than three
 *  levels above the node it shows the first post, an ellipsis and the two levels just above the
 *  node, on one line; a press on the ellipsis shows the levels in between */

import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { pressFaults } from "./design-audits";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const PROJECT = "CRUMBS";

const LEVELS = [
  "Level one: the first post, a log.",
  "Level two: who may write to it.",
  "Level three: one writer at a time.",
  "Level four: the writer holds a lease.",
  "Level five: a lapsed lease moves on.",
  "Level six: the node the reader opens.",
  "Level seven: one more step down.",
  "Level eight: and one more again.",
  "Level nine: the deepest node here.",
] as const;

async function chain(key: string, posts: readonly string[]): Promise<readonly string[]> {
  const ids: string[] = [];
  for (const words of posts) {
    const above = ids.at(-1);
    const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
      body: JSON.stringify({
        body: words,
        under: above === undefined ? `dispatch://${key}` : `dispatch://${key}/comment/${above}`,
      }),
      headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
      method: "POST",
    });
    expect(response.ok, `${words}: ${await response.clone().text()}`).toBe(true);
    ids.push(((await response.json()) as { readonly id: string }).id);
  }
  return ids;
}

async function openNode(page: Page, id: string): Promise<void> {
  const row = page.getByTestId("tree-tab").locator(`[data-tree-row="comment/${id}"]`);
  await expect(row).toBeVisible();
  await row.focus();
  await page.keyboard.press(".");
  await expect(page.getByTestId("tree-tab").locator("[data-tree-row]")).toHaveCount(1);
}

function level(way: Locator, index: number): Locator {
  return way.getByRole("button", { exact: true, name: LEVELS[index] });
}

async function expectOneLine(way: Locator, width: number): Promise<void> {
  const line = await way.evaluate((nav) => {
    const whole = nav.querySelector('[data-tree-crumb=""]')?.getBoundingClientRect().height ?? 0;
    return {
      height: nav.getBoundingClientRect().height,
      right: nav.getBoundingClientRect().right,
      wide: document.documentElement.scrollWidth,
      whole,
      window: window.innerWidth,
    };
  });
  expect(line.whole, `${width} px: the way back has no "Whole tree"`).toBeGreaterThan(0);
  expect(line.height, `${width} px: the way back takes more than one line`).toBeLessThan(
    line.whole * 1.5
  );
  expect(line.right, `${width} px: the way back runs past the window`).toBeLessThanOrEqual(
    line.window
  );
  expect(line.wide, `${width} px: the page is wider than the window`).toBeLessThanOrEqual(
    line.window
  );
}

const SIZES = [
  { height: 900, width: 1440 },
  { height: 900, width: 800 },
  { height: 844, width: 390 },
] as const;

test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "A way back that stays short" });
});

for (const size of SIZES) {
  // SLOW(>=2s): a chain of six posts, a page load and three presses.
  test(`tree-crumbs-short (check 01a2744a) at ${size.width} px: a node opened at the sixth level shows the first post, an ellipsis and the fourth and fifth levels, not the second and third, on one line; a press on the ellipsis shows all five levels above the node`, async ({
    page,
  }) => {
    const key = (await createIssue({ project: PROJECT, title: "A node at the sixth level" })).key;
    const ids = await chain(key, LEVELS.slice(0, 6));
    await page.setViewportSize(size);
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    await openNode(page, ids[5] ?? "");
    const way = page.getByRole("navigation", { name: "Where this zoom stands" });
    const between = way.locator("[data-tree-crumbs-between]");

    await expect(way.locator("[data-tree-crumb-here]")).toHaveText(LEVELS[5]);
    await expect(level(way, 0), `${size.width} px: the first post`).toBeVisible();
    await expect(between, `${size.width} px: the ellipsis`).toBeVisible();
    for (const index of [3, 4]) {
      const near = level(way, index);
      await expect(near, `${size.width} px: level ${index + 1} is not shown`).toBeVisible();
      await expect(near).toBeInViewport();
      const box = await near.boundingBox();
      expect(
        box?.width ?? 0,
        `${size.width} px: level ${index + 1} has no words left`
      ).toBeGreaterThan(24);
    }
    for (const index of [1, 2]) {
      await expect(level(way, index), `${size.width} px: level ${index + 1} is shown`).toHaveCount(
        0
      );
    }
    await expectOneLine(way, size.width);

    await between.click();
    for (const index of [0, 1, 2, 3, 4]) {
      await expect(
        level(way, index),
        `${size.width} px: level ${index + 1} after "…"`
      ).toBeVisible();
    }
    await expect(between).toHaveCount(0);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(
      size.width
    );
  });
}

// SLOW(>=2s): a chain of nine posts, three widths, a page load and four presses each.
test("tree-crumbs-keys: with eight levels above the node the way back keeps one line at 1440, 800 and 390 px, the ellipsis takes a key press and hands the focus to the second level, and a node with three levels above it shows them all, with no ellipsis", async ({
  page,
}) => {
  const key = (await createIssue({ project: PROJECT, title: "A node at the ninth level" })).key;
  const ids = await chain(key, LEVELS);
  for (const size of SIZES) {
    await test.step(`${size.width} px`, async () => {
      await page.setViewportSize(size);
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      await openNode(page, ids[8] ?? "");
      const way = page.getByRole("navigation", { name: "Where this zoom stands" });
      const between = way.locator("[data-tree-crumbs-between]");
      await expect(level(way, 0)).toBeVisible();
      await expect(level(way, 6)).toBeVisible();
      await expect(level(way, 7)).toBeVisible();
      for (const index of [1, 2, 3, 4, 5]) await expect(level(way, index)).toHaveCount(0);
      await expect(between).toHaveAccessibleName("Show the 5 levels in between");
      await expectOneLine(way, size.width);

      await expect(between, "the ellipsis takes no focus from the keyboard").not.toHaveAttribute(
        "tabindex",
        "-1"
      );
      await between.focus();
      await page.keyboard.press("Enter");
      await expect(level(way, 1), `${size.width} px: the focus is not on level two`).toBeFocused();
      for (const index of [0, 1, 2, 3, 4, 5, 6, 7]) await expect(level(way, index)).toBeVisible();

      await level(way, 3).click();
      await expect(page.getByTestId("tree-tab").locator("[data-tree-row]")).toHaveCount(6);
      await expect(way.locator("[data-tree-crumb-here]")).toHaveText(LEVELS[3]);
      for (const index of [0, 1, 2]) await expect(level(way, index)).toBeVisible();
      await expect(between, `${size.width} px: three levels above and an ellipsis`).toHaveCount(0);
    });
  }
});

async function zoomTo(page: Page, id: string, words: string): Promise<void> {
  const row = page.getByTestId("tree-tab").locator(`[data-tree-row="comment/${id}"]`);
  await expect(row).toBeVisible();
  await row.focus();
  await page.keyboard.press(".");
  await expect(
    page
      .getByRole("navigation", { name: "Where this zoom stands" })
      .locator("[data-tree-crumb-here]")
  ).toHaveText(words);
}

// SLOW(>=2s): a chain of five posts, three widths and two zooms by key each.
test("tree-crumbs-boundary: zoomed by key, a node with three levels above it shows all three and no ellipsis; a node with four levels above it shows the first post, an ellipsis and the two nearest levels, and the ellipsis shows the one level in between, at 1440, 800 and 390 px", async ({
  page,
}) => {
  const key = (await createIssue({ project: PROJECT, title: "Three and four levels above" })).key;
  const ids = await chain(key, LEVELS.slice(0, 5));
  const way = page.getByRole("navigation", { name: "Where this zoom stands" });
  const between = way.locator("[data-tree-crumbs-between]");
  for (const size of SIZES) {
    await test.step(`${size.width} px`, async () => {
      await page.setViewportSize(size);
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      await zoomTo(page, ids[3] ?? "", LEVELS[3]);
      for (const index of [0, 1, 2]) {
        await expect(
          level(way, index),
          `${size.width} px, three above: level ${index + 1}`
        ).toBeVisible();
      }
      await expect(between, `${size.width} px: three levels above and an ellipsis`).toHaveCount(0);
      await expectOneLine(way, size.width);

      await way.getByRole("button", { exact: true, name: "Whole tree" }).click();
      await expect(way).toHaveCount(0);
      await zoomTo(page, ids[4] ?? "", LEVELS[4]);
      await expect(level(way, 0), `${size.width} px, four above: the first post`).toBeVisible();
      await expect(between, `${size.width} px: four levels above and no ellipsis`).toBeVisible();
      await expect(between).toHaveAccessibleName("Show the 1 level in between");
      await expect(level(way, 1), `${size.width} px, four above: level 2 is shown`).toHaveCount(0);
      for (const index of [2, 3]) {
        await expect(
          level(way, index),
          `${size.width} px, four above: level ${index + 1}`
        ).toBeVisible();
      }
      await expectOneLine(way, size.width);
      await between.click();
      for (const index of [0, 1, 2, 3]) {
        await expect(
          level(way, index),
          `${size.width} px: level ${index + 1} after "…"`
        ).toBeVisible();
      }
      await expect(between).toHaveCount(0);
    });
  }
});

const SHORT = ["ok", "+1", "a", "x", "Level five: a lapsed lease moves on.", "The node."] as const;

// SLOW(>=2s): a chain of six posts, two widths and a page load each.
test("tree-crumbs-touch: by touch each step of the way back and its ellipsis take a press on 44 px, also where the words are one letter, and take none from the step beside them, from the line below or from the first row of the tree and its buttons, closed and opened, at 390 and 1280 px", async ({
  browser,
}) => {
  const key = (await createIssue({ project: PROJECT, title: "Taps on the way back" })).key;
  const ids = await chain(key, SHORT);
  for (const size of [
    { height: 844, width: 390 },
    { height: 900, width: 1280 },
  ]) {
    const alice = await asUser(browser, "alice", { hasTouch: true, viewport: size });
    try {
      const page = await alice.newPage();
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      await openNode(page, ids[5] ?? "");
      const way = page.getByRole("navigation", { name: "Where this zoom stands" });
      const steps = way.getByRole("button");
      const between = way.locator("[data-tree-crumbs-between]");
      for (const state of ["closed", "opened"]) {
        if (state === "opened") await between.tap();
        await expect(steps, state).toHaveCount(state === "closed" ? 5 : 6);
        for (const step of await steps.all()) {
          expect(
            await pressFaults(step, '[data-testid="tree-tab"] button, [data-tree-row]'),
            `${size.width} px, ${state}: ${await step.textContent()}`
          ).toEqual([]);
        }
      }
    } finally {
      await alice.close();
    }
  }
});
