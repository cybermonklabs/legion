/** @stack real the tree's own keys at 1280 x 900, over posts the server stores and draws: o folds
 *  and unfolds the focused row, z unfolds every row the reader folded, f goes from link to link in
 *  the row's words, and Escape goes back from a link to its row, and from the row out of the tree
 *  to the next stop after it, also after a caret in the row was left; and, at 1440 x 900 and at
 *  390 x 844, a fold the reader makes stays over a reload, in a later tab and over the Loading
 *  frame of a move in the page, Fold all under it folds the rows under a row with 30 children
 *  among 400 rows within 200 ms, and an address to a row under a fold opens its path for that
 *  visit */

import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { nextFrames, withAnimationFramesHeld } from "./frames";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "FOLDK";

const DESKTOP = { height: 900, width: 1280 };

const WIDTHS = [
  ["1440", { height: 900, width: 1440 }],
  ["390", { height: 844, width: 390 }],
] as const;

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

function rowsAtLevel(page: Page, level: number): Locator {
  return treeOf(page).locator(`[role="treeitem"][aria-level="${level}"]`);
}

function foldMarkOf(page: Page, id: string): Locator {
  return rowOf(page, id).locator("[data-fold-mark]");
}

async function neverDrawn(page: Page, ids: readonly string[]): Promise<void> {
  await page.addInitScript((rows: readonly string[]) => {
    const drawn: string[] = [];
    Reflect.set(window, "treeRowsDrawn", drawn);
    const selectors = rows.map((id) => `[data-tree-row="comment/${id}"]`);
    const look = (node: Node) => {
      if (!(node instanceof Element)) return;
      for (const [index, selector] of selectors.entries()) {
        const row = rows[index];
        if (row === undefined || drawn.includes(row)) continue;
        if (node.matches(selector) || node.querySelector(selector) !== null) drawn.push(row);
      }
    };
    new MutationObserver((records) => {
      for (const record of records) {
        for (const node of [...record.addedNodes, ...record.removedNodes]) look(node);
      }
    }).observe(document, { childList: true, subtree: true });
  }, ids);
}

async function rowsDrawn(page: Page): Promise<readonly string[]> {
  return page.evaluate(() => Reflect.get(window, "treeRowsDrawn") as readonly string[]);
}

for (const [width, size] of WIDTHS) {
  // SLOW(>=2s): five posts written, then three page loads.
  test(`tree-folds-stay-${width}: a folded project stays folded over a reload with no frame of its milestones while the other project stays open, and its unfold stays too`, async ({
    page,
  }) => {
    await page.setViewportSize(size);
    const key = await newIssue(`Folds that stay at ${width}`);
    const top = `dispatch://${key}`;
    const one = await comment(key, top, "Project one: the store");
    const oneFirst = await comment(key, `${top}/comment/${one}`, "Milestone: readers agree");
    const oneSecond = await comment(key, `${top}/comment/${one}`, "Milestone: the log keeps order");
    const two = await comment(key, top, "Project two: the page");
    const twoFirst = await comment(key, `${top}/comment/${two}`, "Milestone: nothing moves");
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    await expect(rowOf(page, oneSecond)).toBeVisible();
    await expect(rowOf(page, twoFirst)).toBeVisible();

    await foldMarkOf(page, one).click();
    await expect(rowOf(page, oneFirst), "the folded project's milestones go").toHaveCount(0);
    await expect(rowOf(page, oneSecond)).toHaveCount(0);
    await expect(rowOf(page, twoFirst), "the other project stays open").toBeVisible();

    await neverDrawn(page, [oneFirst, oneSecond]);
    await page.reload();
    await expect(rowOf(page, twoFirst), "the other project is open after the reload").toBeVisible();
    await expect(rowOf(page, one)).toHaveAttribute("aria-expanded", "false");
    await expect(rowOf(page, oneFirst)).toHaveCount(0);
    expect(await rowsDrawn(page), "no frame of the reload drew a folded milestone").toEqual([]);

    const later = await page.context().newPage();
    await later.goto(`/issues/${key}/conversation?conversation=tree`);
    await expect(rowOf(later, twoFirst), "the other project is open in a later tab").toBeVisible();
    await expect(rowOf(later, one), "the fold stays in a later tab").toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await expect(rowOf(later, oneFirst)).toHaveCount(0);
    await later.close();

    await foldMarkOf(page, one).click();
    await expect(rowOf(page, oneFirst), "the unfold brings the milestones back").toBeVisible();
    await expect(rowOf(page, oneSecond)).toBeVisible();
    await expect(rowOf(page, twoFirst)).toBeVisible();
    await page.reload();
    await expect(rowOf(page, oneSecond), "the unfold stays over a reload").toBeVisible();
    await expect(rowOf(page, one)).toHaveAttribute("aria-expanded", "true");
    await expect(rowOf(page, twoFirst)).toBeVisible();
  });

  // SLOW(>=2s): about 400 posts written ten at a time, then two page loads.
  test(`tree-fold-all-under-${width}: Fold all under it folds each of 30 rows under a row within 200 ms among 400 rows, it stays over a reload, and Unfold all under it opens them`, async ({
    page,
  }) => {
    await page.setViewportSize(size);
    const key = await newIssue(`Fold all under it at ${width}`);
    const top = `dispatch://${key}`;
    const list = await comment(key, top, "Priorities");
    const projects: string[] = [];
    for (let start = 0; start < 30; start += 10) {
      const batch = Array.from({ length: 10 }, (_, offset) =>
        comment(key, `${top}/comment/${list}`, `Project ${start + offset + 1}`)
      );
      projects.push(...(await Promise.all(batch)));
    }
    const milestones: string[] = [];
    for (const project of projects) {
      const batch = Array.from({ length: 12 }, (_, index) =>
        comment(key, `${top}/comment/${project}`, `Milestone ${index + 1}`)
      );
      milestones.push(...(await Promise.all(batch)));
    }
    const [first] = milestones;
    const last = milestones.at(-1);
    if (first === undefined || last === undefined) throw new Error("no milestone was written");
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    await expect(rowOf(page, first)).toBeAttached();
    await expect(rowsAtLevel(page, 2)).toHaveCount(30);
    await expect(rowsAtLevel(page, 3)).toHaveCount(360);

    await page.locator(`[data-tree-bullet="comment/${list}"]`).click();
    const foldAll = page.locator('[data-tree-menu-act="foldUnder"]');
    await expect(foldAll).toHaveText(/^Fold all under it/);
    await page.evaluate((selector) => {
      const took = new Promise<number>((resolve) => {
        document.addEventListener(
          "click",
          () => {
            const from = performance.now();
            const look = () => {
              if (document.querySelector(selector) === null) resolve(performance.now() - from);
              else requestAnimationFrame(look);
            };
            requestAnimationFrame(look);
          },
          { capture: true, once: true }
        );
      });
      Reflect.set(window, "foldTook", took);
    }, `[data-tree-row="comment/${first}"]`);
    await foldAll.click();
    await expect(rowsAtLevel(page, 3), "each project is folded").toHaveCount(0);
    await expect(rowsAtLevel(page, 2), "each project is still drawn").toHaveCount(30);
    const took = await page.evaluate(() => Reflect.get(window, "foldTook") as Promise<number>);
    expect(took, "the fold shows within 200 ms").toBeLessThanOrEqual(200);
    for (const project of [projects[0], projects[29]]) {
      await expect(rowOf(page, project ?? "")).toHaveAttribute("aria-expanded", "false");
    }
    await expect(rowOf(page, list)).toHaveAttribute("aria-expanded", "true");

    await page.reload();
    await expect(rowOf(page, projects[29] ?? "")).toBeVisible();
    await expect(rowsAtLevel(page, 2)).toHaveCount(30);
    await expect(rowsAtLevel(page, 3), "the folds stay over a reload").toHaveCount(0);

    await page.locator(`[data-tree-bullet="comment/${list}"]`).click();
    await page.locator('[data-tree-menu-act="unfoldUnder"]').click();
    await expect(rowsAtLevel(page, 3)).toHaveCount(360);
    await expect(rowOf(page, last)).toBeAttached();
  });

  // SLOW(>=2s): three posts written, then three page loads.
  test(`tree-fold-address-${width}: an address to a row under a fold opens its path with the focus on it, and the fold is back when the page opens without the address`, async ({
    page,
  }) => {
    await page.setViewportSize(size);
    const key = await newIssue(`An address under a fold at ${width}`);
    const top = `dispatch://${key}`;
    const project = await comment(key, top, "Project one: the store");
    const milestone = await comment(key, `${top}/comment/${project}`, "Milestone: readers agree");
    const task = await comment(key, `${top}/comment/${milestone}`, "Task: a lease per reader");
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    await expect(rowOf(page, task)).toBeVisible();
    await foldMarkOf(page, project).click();
    await expect(rowOf(page, task)).toHaveCount(0);

    await page.goto(`/issues/${key}/conversation?conversation=tree&row=comment%2F${task}`);
    await expect(rowOf(page, task), "the address opens the path to its row").toBeVisible();
    await expect(rowOf(page, task), "the focus stands on the row the address names").toBeFocused();
    await expect(rowOf(page, project)).toHaveAttribute("aria-expanded", "true");

    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    await expect(rowOf(page, project)).toBeVisible();
    await expect(rowOf(page, project), "the reader's fold is back").toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await expect(rowOf(page, milestone)).toHaveCount(0);
  });

  // SLOW(>=2s): four posts written, one page load and one move in the page held on its read.
  test(`tree-folds-loading-${width}: a fold stays when a move in the page to a comment's address draws the Loading frame in place of the tree, and the tree comes back with the focus on that comment`, async ({
    page,
  }) => {
    await page.setViewportSize(size);
    const key = await newIssue(`Folds over the Loading frame at ${width}`);
    const top = `dispatch://${key}`;
    const one = await comment(key, top, "Project one: the store");
    const oneFirst = await comment(key, `${top}/comment/${one}`, "Milestone: readers agree");
    const two = await comment(key, top, "Project two: the page");
    const twoFirst = await comment(key, `${top}/comment/${two}`, "Milestone: nothing moves");
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    await expect(rowOf(page, oneFirst)).toBeVisible();
    await foldMarkOf(page, one).click();
    await expect(rowOf(page, oneFirst)).toHaveCount(0);

    const read = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === `/api/v1/comments/${twoFirst}`,
      async (route) => {
        await read.promise;
        await route.continue();
      }
    );
    await navigateInApp(page, `/issues/${key}/comments/${twoFirst}?conversation=tree`);
    await expect(
      page.getByText("Loading issue…"),
      "the move draws the Loading frame"
    ).toBeVisible();
    await expect(treeOf(page), "the Loading frame takes the tree down").toHaveCount(0);
    read.resolve();

    await expect(rowOf(page, twoFirst), "the tree comes back on the comment").toBeFocused();
    await expect(rowOf(page, twoFirst)).toHaveAttribute("aria-selected", "true");
    expect(new URL(page.url()).searchParams.get("row")).toBe(`comment/${twoFirst}`);
    await expect(rowOf(page, one), "the fold stays over the Loading frame").toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await expect(rowOf(page, oneFirst)).toHaveCount(0);
  });
}
