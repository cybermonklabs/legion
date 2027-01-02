/** @stack real the outline's own acts at 800 px: a row zooms with its breadcrumb and comes back,
 *  the bullet opens the row's menu, words a reader selects are quoted into a row under the one she
 *  read, also after a session has moved another row above it, Tab and Shift+Tab move a requirement,
 *  and Delete takes away her own post while Ctrl+Z writes it again */

import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { selectWords } from "./ask-card";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { FIELD_STATES, topOf, wordsPlace, writeUntilTwoLines } from "./tree-words-place";

const PROJECT = "OUTL";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

interface Written {
  readonly address: string;
  readonly revision: string;
}

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly state: string;
  readonly parent?: { readonly kind: string; readonly id: string };
  readonly responds_to?: string;
  readonly text?: string;
}

let made = false;

test.beforeEach(() => {
  made = false;
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "The outline's own acts" });
    made = true;
  }
  return (await createIssue({ project: PROJECT, title })).key;
}

async function send(path: string, body: object, as: "session" | string): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function comment(key: string, under: string, body: string, as = "alice"): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, as);
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function operate(key: string, op: object, as: "session" | string): Promise<Written> {
  const response = await send(`/api/v2/issues/${key}/node-operations`, { ops: [op] }, as);
  expect(response.status, `a node operation: ${await response.clone().text()}`).toBe(200);
  const [written] = ((await response.json()) as { readonly nodes: readonly Written[] }).nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written;
}

async function ask(key: string, under: string, question: string): Promise<string> {
  const response = await send(
    `/api/v2/issues/${key}/asks`,
    { options: [{ label: "Yes" }, { label: "No" }], question, under },
    "session"
  );
  expect(response.status, `a session's question: ${await response.clone().text()}`).toBe(201);
  return ((await response.json()) as { readonly id: string }).id;
}

async function answer(id: string): Promise<void> {
  const response = await send(
    `/api/v1/asks/${id}/answer`,
    { expected_edited_at: null, selected: [], text: "The first, for now." },
    "alice"
  );
  expect(response.ok, `an answer: ${await response.clone().text()}`).toBe(true);
}

function propose(key: string, under: string, text: string): Promise<Written> {
  return operate(key, { kind: "requirement", op: "create", text, under }, "session");
}

async function readNodes(key: string): Promise<readonly ReadNode[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  return ((await response.json()) as { readonly nodes: readonly ReadNode[] }).nodes;
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

function nodeRow(address: string): string {
  return address.replace(/^dispatch:\/\//, "");
}

function crumbs(page: Page): Locator {
  return page.locator("[data-tree-crumbs] button");
}

async function drawnRows(page: Page): Promise<readonly string[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll("[data-tree-row]")].map(
      (each) => each.getAttribute("data-tree-row") ?? ""
    )
  );
}

// SLOW(>=2s): one page load; a zoom in and out by key, by breadcrumb, and from the row's menu.
test("tree-zoom: . zooms the tree to the row, the breadcrumb says where it stands, , and the crumb come back out, and the menu's Zoom in does the same", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Zoom into a row");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const under = `dispatch://${key}/comment/${post}`;
  const rule = await propose(key, under, "Each reader reads its own lease.");
  const check = await operate(
    key,
    {
      fields: { negative_control: "A reader with no lease is let in and the run fails." },
      kind: "check",
      op: "create",
      serves: [rule.address],
      text: "A reader without a lease is refused.",
      under: rule.address,
    },
    "session"
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const ruleRow = rowOf(page, nodeRow(rule.address));
  await expect(ruleRow).toBeVisible();
  await expect(crumbs(page)).toHaveCount(0);

  await ruleRow.click();
  await expect(ruleRow).toHaveAttribute("aria-selected", "true");
  await ruleRow.press(".");
  await expect(rowOf(page, `comment/${post}`)).toHaveCount(0);
  await expect(ruleRow).toHaveAttribute("aria-level", "1");
  await expect(rowOf(page, nodeRow(check.address))).toBeVisible();
  await expect(crumbs(page).first()).toHaveText("Whole tree");

  await ruleRow.press(",");
  await expect(rowOf(page, `comment/${post}`)).toBeVisible();
  await expect(crumbs(page).first()).toHaveText("Whole tree");
  await crumbs(page).first().click();
  await expect(crumbs(page)).toHaveCount(0);

  await ruleRow.locator("[data-tree-bullet]").click();
  await page.getByRole("menuitem", { name: /^Zoom in/ }).click();
  await expect(rowOf(page, `comment/${post}`)).toHaveCount(0);
  await crumbs(page).first().click();
  await expect(rowOf(page, `comment/${post}`)).toBeVisible();
  expect(await drawnRows(page)).toContain(nodeRow(check.address));
});

// SLOW(>=2s): one page load; the menu opened three times, and a fold that hides a row.
test("tree-menu: a press on the bullet opens the row's menu at 800 px, Fold hides what stands under the row, Unfold brings it back, and Escape closes the menu with the focus on its row", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("The row's menu");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const under = `dispatch://${key}/comment/${post}`;
  const rule = await propose(key, under, "Each reader reads its own lease.");
  const check = await operate(
    key,
    {
      fields: { negative_control: "A reader with no lease is let in and the run fails." },
      kind: "check",
      op: "create",
      serves: [rule.address],
      text: "A reader without a lease is refused.",
      under: rule.address,
    },
    "session"
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const ruleRow = rowOf(page, nodeRow(rule.address));
  await expect(ruleRow).toBeVisible();

  await ruleRow.locator("[data-tree-bullet]").click();
  const menu = page.getByRole("menu");
  await expect(menu).toBeVisible();
  const box = await menu.boundingBox();
  expect(box, "the menu stands on the page").not.toBeNull();
  expect(box?.x ?? -1, "the menu stands inside an 800 px page").toBeGreaterThanOrEqual(0);
  expect((box?.x ?? 0) + (box?.width ?? 0)).toBeLessThanOrEqual(800);
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  await expect(ruleRow).toBeFocused();

  await ruleRow.locator("[data-tree-bullet]").click();
  await page.getByRole("menuitem", { name: /^Fold/ }).click();
  await expect(rowOf(page, nodeRow(check.address))).toHaveCount(0);
  await ruleRow.locator("[data-tree-bullet]").click();
  await page.getByRole("menuitem", { name: /^Unfold/ }).click();
  await expect(rowOf(page, nodeRow(check.address))).toBeVisible();
});

// SLOW(>=2s): one page load; a selection, the words bar, and a row written from the quote.
test("tree-quote: words a reader selects in a row offer the bar, and Quote opens a row under it holding the quote", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Quote the words of a row");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const postRow = rowOf(page, `comment/${post}`);
  await expect(postRow).toBeVisible();
  await selectWords(postRow, "readers agree");
  const bar = page.locator("[data-selection-bar]");
  await expect(bar).toBeVisible();
  await bar.locator('[data-selection-action="Quote reply"]').click();
  const line = page.locator("[data-tree-line]");
  await expect(line).toBeVisible();
  await expect(line).toHaveAttribute("data-tree-parent", `comment/${post}`);
  await expect(line.getByRole("textbox").first()).toHaveValue("> readers agree\n\n");
});

for (const [how, moved, places] of [
  ["their own line moves down", "read", ["next", "read", "last"]],
  ["a line from below moves above them", "last", ["last", "read", "next"]],
] as const) {
  // SLOW(>=2s): one page load; a selection, a move by a session, and a row written from the quote.
  test(`tree-quote: words a reader has selected in a requirement stay selected for Quote reply when ${how}`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: 800 });
    const key = await newIssue("Quote a requirement that moves");
    const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
    const under = `dispatch://${key}/comment/${post}`;
    const rules = {
      read: await propose(key, under, "Each reader reads its own lease."),
      next: await propose(key, under, "A reader that lags says so."),
      last: await propose(key, under, "A lease that ran out reads nothing."),
    };
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const readRow = rowOf(page, nodeRow(rules.read.address));
    await expect(rowOf(page, nodeRow(rules.last.address))).toBeVisible();
    await selectWords(readRow, "its own lease");
    const bar = page.locator("[data-selection-bar]");
    await expect(bar).toBeVisible();

    const after = moved === "read" ? rules.next.address : under;
    await operate(key, { after, node: rules[moved].address, op: "move", under }, "session");
    await expect
      .poll(() => drawnRows(page), "the page draws the line at its new place")
      .toEqual([`comment/${post}`, ...places.map((rule) => nodeRow(rules[rule].address))]);
    expect(
      await page.evaluate(() => document.getSelection()?.toString()),
      "the words are still selected"
    ).toBe("its own lease");
    await expect(bar).toBeVisible();
    await page.keyboard.press("q");
    const line = page.locator("[data-tree-line]");
    await expect(line).toHaveAttribute("data-tree-parent", nodeRow(rules.read.address));
    await expect(line.getByRole("textbox").first()).toHaveValue("> its own lease\n\n");
  });
}

// SLOW(>=2s): two page loads; two quotes written through the server and read back from it.
test("tree-quote-link: a quote of a link to a requirement is stored with the words the reader selected, and reads as them outside the tree", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Quote a link to a requirement");
  const source = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const rule = await propose(
    key,
    `dispatch://${key}/comment/${source}`,
    "Each reader reads its own lease."
  );
  const worded = await comment(
    key,
    `dispatch://${key}`,
    `This follows [the lease rule](${rule.address}) as it stands.`
  );
  const bare = await comment(key, `dispatch://${key}`, `Compare ${rule.address} with it.`);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const replyTo = async (post: string) =>
    (await readNodes(key)).find((node) => node.parent?.id === post)?.text;
  const quoted = [
    [worded, "the lease rule"],
    [bare, "Each reader reads its own lease."],
  ] as const;
  for (const [post, words] of quoted) {
    const postRow = rowOf(page, `comment/${post}`);
    await expect(postRow.locator(`[data-dispatch-ref="${rule.address}"]`)).toHaveText(words);
    await selectWords(postRow, words);
    await page.locator(`[data-selection-bar] [data-selection-action="Quote reply"]`).click();
    const field = page.locator("[data-tree-line]").getByRole("textbox").first();
    await expect(field).toHaveValue(`> [${words}](${rule.address})\n\n`);
    await field.pressSequentially("Agreed.");
    await field.press("Control+Enter");
    await expect.poll(() => replyTo(post)).toBe(`> [${words}](${rule.address})\n\nAgreed.`);
    await expect(field, "the save opens the next row").toHaveValue("");
    await page.keyboard.press("Escape");
    await expect(page.locator("[data-tree-line]")).toHaveCount(0);
  }

  await page.goto(`/issues/${key}/conversation?conversation=today`);
  for (const [post, words] of quoted) {
    const turn = page.locator(`[data-turn="comment:${post}"]`);
    await turn.getByRole("button", { name: "Expand thread" }).click();
    await expect(turn.locator("blockquote")).toHaveText(words);
  }
});

// SLOW(>=2s): one page load; two moves through the server and a read that holds where they landed.
test("tree-move: Shift+Tab takes a requirement out from under the question it stands in, and Tab puts it back under it, each kept by the server", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Move a requirement");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const question = await ask(key, `dispatch://${key}/comment/${post}`, "Which way first?");
  await answer(question);
  const rule = await propose(
    key,
    `dispatch://${key}/ask/${question}`,
    "Each reader reads its own lease."
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const moved = rowOf(page, nodeRow(rule.address));
  await expect(moved).toBeVisible();
  const level = async (): Promise<number> => Number(await moved.getAttribute("aria-level"));
  expect(await level(), "the requirement stands inside the question").toBeGreaterThan(2);
  const parentOf = async (): Promise<string | undefined> =>
    (await readNodes(key)).find((node) => `dispatch://${node.kind}/${node.id}` === rule.address)
      ?.parent?.id;

  await moved.click();
  await expect(moved).toHaveAttribute("aria-selected", "true");
  await moved.press("Shift+Tab");
  const said = await moved.locator("[role=status]").first().textContent();
  await expect(moved, `the row says: ${said}`).toHaveAttribute("aria-level", "2");
  await expect.poll(parentOf, { message: "the server keeps the way out" }).toBe(post);

  await moved.press("Tab");
  await expect
    .poll(level, { message: "the row stands under the question again" })
    .toBeGreaterThan(2);
  await expect.poll(parentOf, { message: "the server keeps the way back" }).toBe(question);
});

// SLOW(>=2s): one page load; a post deleted from the menu and written again by Ctrl+Z.
test("tree-delete: Delete in the menu takes away the reader's own post, and Ctrl+Z writes it again where it stood", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Delete your own row");
  const kept = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const post = await comment(key, `dispatch://${key}`, "A reader that lags says so.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = rowOf(page, `comment/${post}`);
  await expect(row).toBeVisible();
  await expect(rowOf(page, `comment/${kept}`)).toBeVisible();

  await row.locator("[data-tree-bullet]").click();
  await page.getByRole("menuitem", { name: /^Delete/ }).click();
  await expect(rowOf(page, `comment/${post}`)).toHaveCount(0);

  await expect(
    rowOf(page, `comment/${kept}`),
    "the row above takes the selection while the post is away"
  ).toHaveAttribute("aria-selected", "true");

  await page.keyboard.press("Control+z");
  const back = page.locator("[data-tree-row]").filter({ hasText: "A reader that lags says so." });
  await expect(back).toHaveCount(1);
  const words = (await readNodes(key)).filter((node) => node.kind === "comment");
  expect(words.length, "the post stands again beside the one that was kept").toBeGreaterThan(1);
  await expect(back, "the post Ctrl+Z wrote again is the selected row").toHaveAttribute(
    "aria-selected",
    "true"
  );
  await expect(back, "and it holds the focus, so the keys act on it").toBeFocused();
  await expect(rowOf(page, `comment/${kept}`)).toHaveAttribute("aria-selected", "false");
});

async function rowTops(page: Page): Promise<Record<string, number>> {
  return page.evaluate(() =>
    Object.fromEntries(
      [...document.querySelectorAll<HTMLElement>('[role="treeitem"]')].map((each) => [
        each.getAttribute("data-tree-row") ?? each.id,
        Math.round(each.getBoundingClientRect().top * 10) / 10,
      ])
    )
  );
}

async function listBeside(field: Locator): Promise<string> {
  return field.evaluate((line) => {
    const list = document.querySelector('[data-ref-picker-float] [role="listbox"]');
    if (list === null) return "no list";
    const at = line.getBoundingClientRect();
    const box = list.getBoundingClientRect();
    const where = `list ${box.top}..${box.bottom}, line ${at.top}..${at.bottom}`;
    const inWindow =
      box.left >= 0 &&
      box.right <= window.innerWidth &&
      box.top >= 0 &&
      box.bottom <= window.innerHeight;
    if (!inWindow) return `out of the window: ${where}`;
    if (box.bottom <= at.top && box.bottom >= at.top - 8) return "above";
    if (box.top >= at.bottom && box.top <= at.bottom + 8) return "under";
    return `apart from the line: ${where}`;
  });
}

async function openPickUnder(
  page: Page,
  width: number,
  height: number,
  above = 0,
  rules = 1,
  word = "lease"
) {
  await page.setViewportSize({ height, width });
  const key = await newIssue(`A list over the rows at ${width} px`);
  for (let at = 0; at < above; at += 1) {
    await comment(key, `dispatch://${key}`, `A thought above the one written under, ${at + 1}.`);
  }
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  for (let at = 1; at < rules; at += 1) {
    await propose(key, `dispatch://${key}/comment/${post}`, `A ${word} runs out, the ${at} way.`);
  }
  const rule = await propose(
    key,
    `dispatch://${key}/comment/${post}`,
    "Each reader reads its own lease."
  );
  for (let at = 0; at < 4; at += 1) {
    await comment(key, `dispatch://${key}`, `A thought below the one written under, ${at + 1}.`);
  }
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const ruleRow = rowOf(page, nodeRow(rule.address));
  await expect(ruleRow).toBeVisible();
  await ruleRow.click();
  await ruleRow.press("Enter");
  const field = page.locator("[data-tree-line]").getByRole("textbox").first();
  await expect(field).toBeVisible();
  return field;
}

for (const [width, height] of [
  [390, 800],
  [800, 900],
  [1440, 900],
] as const) {
  // SLOW(>=2s): one page load; a line written under a requirement, with the [[ list opened in it.
  test(`tree-pick-float at ${width} px: the [[ list stands over the rows beside the line, above or under it, moves none of them, and stays in the window`, async ({
    page,
  }) => {
    const field = await openPickUnder(page, width, height);
    await field.pressSequentially("It follows ");
    const before = await rowTops(page);
    await field.pressSequentially("[[lease");
    await expect(page.getByRole("option"), "the one requirement that holds the word").toHaveCount(
      1
    );
    await expect
      .poll(() => listBeside(field), "the list stands against the line, above or under it")
      .toMatch(/^(above|under)$/);
    expect(await rowTops(page), "no row moved when the list opened").toEqual(before);
  });
}

// SLOW(>=2s): one page load; a line near the window's foot, with the [[ list opened in it.
test("tree-pick-float-above: where the window has no room under the line, the [[ list stands above it, in the window", async ({
  page,
}) => {
  const field = await openPickUnder(page, 800, 600, 20, 5);
  const at = await field.boundingBox();
  expect(at, "the line is drawn").not.toBeNull();
  if (at === null) return;
  await page.evaluate((by) => window.scrollBy(0, by), at.y + at.height - (600 - 100));
  const placed = await field.boundingBox();
  expect(
    placed === null ? 0 : 600 - (placed.y + placed.height),
    "the line stands near the window's foot"
  ).toBeLessThan(120);
  const before = await rowTops(page);
  await field.pressSequentially("[[lease");
  await expect(page.getByRole("option"), "every requirement that holds the word").toHaveCount(5);
  expect(await rowTops(page), "no row moved when the list opened").toEqual(before);
  const box = await page.getByRole("listbox").boundingBox();
  const now = await field.boundingBox();
  expect(box, "the list is drawn").not.toBeNull();
  if (box === null || now === null) return;
  expect(box.y, "the list's top stands in the window").toBeGreaterThanOrEqual(0);
  expect(box.y + box.height, "the list stands above the line").toBeLessThanOrEqual(now.y);
});

// SLOW(>=2s): one page load; a line near the window's foot, with a long [[ list opened in it and then narrowed to one row.
test("tree-pick-float-keeps-side: a [[ list that stands above the line for want of room under it stays above it when its rows narrow to one that would fit under it", async ({
  page,
}) => {
  const field = await openPickUnder(page, 800, 600, 20, 5, "lead");
  const at = await field.boundingBox();
  expect(at, "the line is drawn").not.toBeNull();
  if (at === null) return;
  await page.evaluate((by) => window.scrollBy(0, by), at.y + at.height - (600 - 100));
  const before = await rowTops(page);
  const fitsUnder = () =>
    field.evaluate((line) => {
      const list = document.querySelector('[data-ref-picker-float] [role="listbox"]');
      const height = list?.getBoundingClientRect().height ?? Number.POSITIVE_INFINITY;
      return line.getBoundingClientRect().bottom + 4 + height <= window.innerHeight - 4;
    });
  await field.pressSequentially("[[lea");
  const options = page.getByRole("option");
  await expect
    .poll(() => options.count(), "every requirement that holds the letters")
    .toBeGreaterThanOrEqual(5);
  await expect.poll(() => listBeside(field), "the long list stands above the line").toBe("above");
  expect(await fitsUnder(), "the long list has no room under the line").toBe(false);
  await field.pressSequentially("se");
  await expect(options, "the one requirement that holds the word").toHaveCount(1);
  await expect
    .poll(() => listBeside(field), "the narrowed list stays above the line")
    .toBe("above");
  expect(await fitsUnder(), "the narrowed list would fit under the line").toBe(true);
  expect(await rowTops(page), "no row moved while the list stood open").toEqual(before);
});

// SLOW(>=2s): one page load; a check written under a requirement, with a Fails when of three lines.
test("tree-fails-when-grows: the Fails when field wraps and grows with its words, Shift+Enter writes a new line in it, and Enter saves the check", async ({
  page,
}) => {
  const field = await openPickUnder(page, 800, 900);
  await field.pressSequentially("#check ");
  await expect(page.locator("[data-tree-line]")).toHaveAttribute("data-tree-kind", "check");
  await field.pressSequentially("The store refuses a read without a lease.");
  await field.press("Enter");
  const fails = page.locator("[data-tree-negative]");
  await expect(fails).toBeFocused();
  await fails.pressSequentially("A read");
  const one = await fails.evaluate((box) => box.getBoundingClientRect().height);
  await fails.pressSequentially(
    " without a lease that the store answers anyway, with words it holds from before the lease ran out, and a reader that takes them as the store's own."
  );
  const sizes = await fails.evaluate((box) => ({
    client: box.clientHeight,
    height: box.getBoundingClientRect().height,
    scroll: box.scrollHeight,
    scrollWidth: box.scrollWidth,
    width: box.clientWidth,
  }));
  expect(sizes.height, "the field grew to more than one line").toBeGreaterThan(one * 1.5);
  expect(sizes.scroll, "and shows all its words, with nothing hidden below").toBeLessThanOrEqual(
    sizes.client + 1
  );
  expect(sizes.scrollWidth, "and nothing hidden to the side").toBeLessThanOrEqual(sizes.width + 1);

  await fails.press("Shift+Enter");
  await fails.pressSequentially("The run fails on such a read.");
  await expect(fails, "Shift+Enter wrote a new line and kept the field").toBeFocused();
  await expect(fails).toHaveValue(/\nThe run fails on such a read\.$/u);
  const grown = await fails.evaluate((box) => box.getBoundingClientRect().height);
  expect(grown, "the new line grew the field again").toBeGreaterThan(sizes.height);

  await fails.press("Enter");
  await expect
    .poll(
      async () =>
        (await readNodes(page.url().split("/issues/")[1]?.split("/")[0] ?? "")).some(
          (node) => node.kind === "check"
        ),
      { message: "Enter saved the check" }
    )
    .toBe(true);
});

// SLOW(>=2s): one page load; a check written under a check and saved.
test("tree-check-after-check: #check typed in a row opened under a check makes it a check that stands right after that check, under the same requirement", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("A check written after a check");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const rule = await propose(
    key,
    `dispatch://${key}/comment/${post}`,
    "Each reader reads its own lease."
  );
  const first = await operate(
    key,
    {
      fields: { negative_control: "Swap the two reads." },
      kind: "check",
      op: "create",
      serves: [rule.address],
      text: "Two reads come back in the order they were made.",
      under: rule.address,
    },
    "session"
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const firstRow = rowOf(page, nodeRow(first.address));
  await expect(firstRow).toBeVisible();
  const level = await firstRow.getAttribute("aria-level");
  await firstRow.click();
  await firstRow.press("Enter");
  const line = page.locator("[data-tree-line]");
  const field = line.getByRole("textbox").first();
  await expect(field).toBeFocused();
  await expect(line, "the row opens under the check").toHaveAttribute(
    "aria-level",
    String(Number(level) + 1)
  );
  await field.pressSequentially("#check ");
  await expect(line, "the tag makes the row a check").toHaveAttribute("data-tree-kind", "check");
  await expect(line, "the check stands at the first check's depth").toHaveAttribute(
    "aria-level",
    level ?? ""
  );
  await expect(field, "the caret stays in the row").toBeFocused();
  const words = "A read after the lease ran out is refused.";
  await field.pressSequentially(words);
  await expect(field, "the words stay as typed, with no tag in them").toHaveValue(words);
  const order = () =>
    page.evaluate(() =>
      [...document.querySelectorAll<HTMLElement>('[role="treeitem"]')].map((row) => [
        row.getAttribute("data-tree-kind") ?? "",
        row.getAttribute("aria-level") ?? "",
        row.querySelector("textarea")?.value ?? row.textContent ?? "",
      ])
    );
  const standing = await order();
  const at = standing.findIndex(([, , text]) => text.includes("Two reads come back"));
  expect(standing[at + 1], "the new check stands right after the first").toEqual([
    "check",
    level ?? "",
    expect.stringContaining(words),
  ]);
  await field.press("Enter");
  const fails = page.locator("[data-tree-negative]");
  await expect(fails).toBeFocused();
  await fails.pressSequentially("Let the store answer the late read.");
  await fails.press("Enter");
  const ruleId = nodeRow(rule.address).split("/")[1];
  await expect
    .poll(
      async () => {
        const nodes = await readNodes(key);
        return {
          checks: nodes.filter((node) => node.kind === "check" && node.parent?.id === ruleId)
            .length,
          comments: nodes.filter((node) => node.kind === "comment").length,
        };
      },
      { message: "the check saved under the requirement, and no post holds the tag" }
    )
    .toEqual({ checks: 2, comments: 1 });
  const saved = await order();
  const after = saved.findIndex(([, , text]) => text.includes("Two reads come back"));
  expect(saved[after + 1], "the saved check still stands right after the first").toEqual([
    "check",
    level ?? "",
    expect.stringContaining(words),
  ]);
});

// SLOW(>=2s): one page load; a row written under another, with the picker opened and pressed.
test("tree-pick: [[ in a row offers this tree's own rows, and a press on one with the pointer writes its reference", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Point at a row of this tree");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const rule = await propose(
    key,
    `dispatch://${key}/comment/${post}`,
    "Each reader reads its own lease."
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const ruleRow = rowOf(page, nodeRow(rule.address));
  await expect(ruleRow).toBeVisible();
  await ruleRow.click();
  await ruleRow.press("Enter");
  const field = page.locator("[data-tree-line]").getByRole("textbox").first();
  await expect(field).toBeVisible();
  await field.pressSequentially("[[lease");
  const option = page.getByRole("option").first();
  await expect(option).toBeVisible();
  await option.click();
  await expect(field, "the line stays open with the row's address in it").toHaveValue(
    /dispatch:\/\/requirement\//
  );
});

test.describe("with a finger", () => {
  test.use({ hasTouch: true });

  // SLOW(>=2s): one page load; a row written and saved, measured before and after.
  test("tree-write-still: the words a reader types stand in the same column as the row they become", async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: 800 });
    const key = await newIssue("Write a row between two");
    const above = await comment(
      key,
      `dispatch://${key}`,
      "A thought the new row is written after."
    );
    await comment(key, `dispatch://${key}`, "A thought that stands under the one being written.");
    const long =
      "A store whose readers agree, each reading its own lease, and giving it back when the lease runs out, so that no reader is left holding one.";
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const first = rowOf(page, `comment/${above}`);
    await expect(first).toBeVisible();
    await first.click();
    await first.press("Enter");
    const line = page.locator("[data-tree-line]").getByRole("textbox").first();
    await expect(line).toBeVisible();
    await line.fill(long);
    const writing = await line.boundingBox();
    const size = await line.evaluate((element) => getComputedStyle(element).fontSize);
    const below = await page
      .locator("[data-tree-row]")
      .filter({ hasText: "A thought that stands under the one being written." })
      .first()
      .boundingBox();
    await line.press("Escape");
    const words = page
      .locator("[data-tree-row] [data-tree-words] .dispatch-markdown")
      .filter({ hasText: long })
      .first();
    await expect(words).toBeVisible();
    const saved = await words.boundingBox();
    const savedSize = await words.evaluate((element) => getComputedStyle(element).fontSize);
    const movedBelow = await page
      .locator("[data-tree-row]")
      .filter({ hasText: "A thought that stands under the one being written." })
      .first()
      .boundingBox();
    expect(writing, "the line draws a field").not.toBeNull();
    expect(saved, "the row draws the words").not.toBeNull();
    expect(savedSize, "the words are drawn at the size the field is drawn at").toBe(size);
    expect(saved?.x, "the words start where the field stood").toBe(writing?.x);
    expect(saved?.width, "and they are as wide").toBe(writing?.width);
    expect(saved?.height, "and as tall, so the lines wrap the same way").toBe(writing?.height);
    expect(movedBelow?.y, "the row below stands where it stood").toBe(below?.y);
  });

  // SLOW(>=2s): one page load of a tree long enough to scroll, and a menu opened at its foot.
  test("tree-menu-place: a bullet pressed on a scrolled page keeps the page where it stands and draws the menu in the window", async ({
    page,
  }) => {
    const key = await newIssue("A tree longer than the window");
    for (let at = 0; at < 24; at += 1) {
      await comment(key, `dispatch://${key}`, `A thought of its own, the ${at + 1} one.`);
    }
    const last = await comment(key, `dispatch://${key}`, "The thought at the foot of the tree.");
    await page.setViewportSize({ height: 600, width: 800 });
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const row = rowOf(page, `comment/${last}`);
    await row.scrollIntoViewIfNeeded();
    const scrolled = await page.evaluate(() => window.scrollY);
    expect(scrolled, "the page scrolled down to the foot of the tree").toBeGreaterThan(100);

    await row.locator("[data-tree-bullet]").click();
    const menu = page.locator("[data-tree-menu]");
    await expect(menu).toBeVisible();
    expect(await page.evaluate(() => window.scrollY), "the page stands where it stood").toBe(
      scrolled
    );
    const box = await menu.boundingBox();
    const bullet = await row.locator("[data-tree-bullet]").boundingBox();
    const room = await page.evaluate(() => window.innerHeight);
    expect(box, "the menu is drawn").not.toBeNull();
    if (box !== null && bullet !== null) {
      const gap = Math.max(box.y - (bullet.y + bullet.height), bullet.y - (box.y + box.height));
      expect(gap, "the menu stands just over or under its bullet").toBeGreaterThanOrEqual(0);
      expect(gap, "the menu stands just over or under its bullet").toBeLessThanOrEqual(8);
      expect(
        Math.abs(box.x - bullet.x),
        "the menu starts where its bullet starts"
      ).toBeLessThanOrEqual(8);
    }
    expect(box === null ? -1 : box.y, "the menu's top stands in the window").toBeGreaterThanOrEqual(
      0
    );
    expect(
      box === null ? room + 1 : box.y + box.height,
      "the menu's foot stands in the window"
    ).toBeLessThanOrEqual(room);
  });
});

for (const { height, line, touch, width } of FIELD_STATES) {
  test.describe(`${touch ? "with a finger" : "with a mouse"} at ${width} px`, () => {
    test.use({ hasTouch: touch, viewport: { height, width } });

    // SLOW(>=2s): one page load; a row opened, grown, refused, opened again and saved.
    test("tree-line-still: the line a reader writes opens as high as one line of a row, grows by one line, and keeps its words in their place when the server refuses them and when it saves them", async ({
      page,
    }) => {
      const key = await newIssue(`A line that stays put at ${width} px`);
      const first = await comment(key, `dispatch://${key}`, "A thought above the line.");
      const last = await comment(key, `dispatch://${key}`, "A thought below the line.");
      await page.route("**/api/v2/issues/*/comments", (route) =>
        route.request().method() === "POST"
          ? route.fulfill({
              json: { code: "COMMENT_INPUT", error: "Dispatch refused the words" },
              status: 400,
            })
          : route.fallback()
      );
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const above = rowOf(page, `comment/${first}`);
      const below = rowOf(page, `comment/${last}`);
      await expect(below).toBeVisible();
      await above.click();
      const aboveTop = await topOf(above);
      const oneLine = (await wordsPlace(above.locator(".dispatch-markdown"))).height;

      await above.press("Enter");
      const row = page.locator("[data-tree-line]");
      const field = row.getByRole("textbox", { name: "Row words" });
      await expect(field).toBeFocused();
      const open = await wordsPlace(field);
      const belowTop = await topOf(below);
      expect(open.line, "the height of a line of text").toBe(line);
      expect(open.height, "the open line is as high as one line of a row").toBe(oneLine);
      expect(await topOf(above), "opening the line moved the row above").toBe(aboveTop);

      const words = await writeUntilTwoLines(field);
      const grown = { ...open, height: open.height + line };
      expect(await wordsPlace(field), "the field grew by one line, downwards").toEqual(grown);
      expect(await topOf(above), "the second line moved the row above").toBe(aboveTop);
      expect(await topOf(below), "the row below went down by one line").toBe(belowTop + line);

      await field.press("Escape");
      await expect(row.locator("[data-tree-unsaved]")).toHaveText("Dispatch refused the words");
      const refused = row.locator("[data-tree-words] > span").first();
      await expect(refused).toHaveText(words);
      expect(await wordsPlace(refused), "the refusal moved the words").toEqual(grown);
      expect(await topOf(above), "the refusal moved the row above").toBe(aboveTop);
      expect(await topOf(below), "the refusal's own line moves the row below").toBe(
        belowTop + line + 20
      );
      await page.keyboard.press("Enter");
      await expect(field, "Enter opens the refused line again").toBeFocused();
      expect(await wordsPlace(field), "opening the line again moved the words").toEqual(grown);

      await page.unroute("**/api/v2/issues/*/comments");
      await field.press("Escape");
      await expect(row).toHaveCount(0);
      const saved = page.locator("[data-tree-row] .dispatch-markdown").filter({ hasText: words });
      await expect(saved).toHaveCount(1);
      expect(await wordsPlace(saved), "the save moved the words").toEqual(grown);
      expect(await topOf(above), "the save moved the row above").toBe(aboveTop);
      expect(
        await topOf(below),
        "the saved row is as high as the line it takes the place of: no name or time stands under its words"
      ).toBe(belowTop + line);
    });
  });
}

// SLOW(>=2s): one page load; a row deleted from the menu and written again by Ctrl+Z.
test("tree-undelete-place: Ctrl+Z puts a deleted first row back at the top of its parent, not after its siblings", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Put a deleted row back where it stood");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const rule = await propose(
    key,
    `dispatch://${key}/comment/${post}`,
    "Each reader reads its own lease."
  );
  const first = await comment(key, rule.address, "The first thought under the requirement.");
  const second = await comment(key, rule.address, "The second thought under the requirement.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = rowOf(page, `comment/${first}`);
  await expect(row).toBeVisible();
  const order = await drawnRows(page);
  expect(order.indexOf(`comment/${first}`)).toBeLessThan(order.indexOf(`comment/${second}`));

  await row.locator("[data-tree-bullet]").click();
  await page.getByRole("menuitem", { name: /^Delete/ }).click();
  await expect(rowOf(page, `comment/${first}`)).toHaveCount(0);
  await page.keyboard.press("Control+z");
  const again = page
    .locator("[data-tree-row]")
    .filter({ hasText: "The first thought under the requirement." });
  await expect(again).toHaveCount(1);

  const places = await page.evaluate(() => {
    const rows = [...document.querySelectorAll("[data-tree-row]")];
    const at = (words: string) =>
      rows.findIndex((each) => (each.textContent ?? "").includes(words));
    return {
      back: at("The first thought under the requirement."),
      kept: at("The second thought under the requirement."),
    };
  });
  expect(places.back, "the row stands again above the sibling it stood above").toBeLessThan(
    places.kept
  );
});

interface FieldNames {
  readonly status: readonly string[];
  readonly broken: readonly string[];
  readonly apart: readonly string[];
}

async function fieldNames(page: Page, rows: readonly string[]): Promise<FieldNames> {
  return page.evaluate((ids) => {
    const nameOf = (id: string, field: string) =>
      document.querySelector(`[data-tree-row="${id}"] [data-tree-field="${field}"] > span`);
    const boxes = (node: Node) => {
      const range = document.createRange();
      range.selectNodeContents(node);
      return [...range.getClientRects()].filter((rect) => rect.width > 0);
    };
    const status: string[] = [];
    const broken: string[] = [];
    const apart: string[] = [];
    for (const id of ids) {
      const name = nameOf(id, "Status");
      if (name !== null && name.getBoundingClientRect().width > 0) status.push(id);
      const fails = nameOf(id, "Fails when");
      const words = fails?.nextElementSibling;
      const text = fails?.lastChild;
      if (words == null || text == null) continue;
      const own = boxes(text);
      if (new Set(own.map((rect) => Math.round(rect.top))).size > 1) broken.push(id);
      const end = own.at(-1);
      const [start] = boxes(words);
      if (
        end === undefined ||
        start === undefined ||
        Math.abs(start.top - end.top) > 2 ||
        start.left < end.right
      ) {
        apart.push(id);
      }
    }
    return { apart, broken, status };
  }, rows);
}

// SLOW(>=2s): one issue with requirements and checks at five depths, a page load at each of three widths.
test("tree-field-names: no row shows a Status name at any width, as its state stands in its label, and Fails when stands on one line before its words", async ({
  page,
}) => {
  const key = await newIssue("Field names at every depth");
  let under = `dispatch://${key}`;
  const rows: string[] = [];
  for (let level = 1; level <= 5; level += 1) {
    under = `dispatch://${key}/comment/${await comment(key, under, `Level ${level}.`)}`;
    const rule = await propose(key, under, `The rule of level ${level} holds.`);
    if (level % 2 === 1) await operate(key, { node: rule.address, op: "settle" }, "alice");
    const check = await operate(
      key,
      {
        fields: { negative_control: "Break the rule and the run fails at once." },
        kind: "check",
        op: "create",
        serves: [rule.address],
        text: `A run proves the rule of level ${level}.`,
        under: rule.address,
      },
      "session"
    );
    rows.push(nodeRow(rule.address), nodeRow(check.address));
  }
  const last = rows.at(-1);
  if (last === undefined) throw new Error("no rows");
  for (const width of [390, 800, 1440] as const) {
    await page.setViewportSize({ height: 900, width });
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    await expect(rowOf(page, last)).toBeVisible();
    const names = await fieldNames(page, rows);
    expect.soft(names.status, `${width} px: the rows that show the Status name`).toEqual([]);
    expect.soft(names.broken, `${width} px: Fails when breaks over two lines`).toEqual([]);
    expect.soft(names.apart, `${width} px: Fails when's words stand apart from it`).toEqual([]);
  }
});

interface StillWatch {
  readonly changes: string[];
  frames: number;
  stopped: boolean;
}

async function watchStill(page: Page, ids: readonly string[]): Promise<void> {
  await page.evaluate((watched) => {
    const read = () =>
      Object.fromEntries(
        watched.map((id) => {
          const row = document.querySelector<HTMLElement>(`[data-tree-row="${id}"]`);
          return [
            id,
            row === null
              ? null
              : {
                  top: row.getBoundingClientRect().top,
                  words: row.querySelector("[data-tree-words]")?.textContent ?? "",
                },
          ];
        })
      );
    const base = read();
    const watch: StillWatch = { changes: [], frames: 0, stopped: false };
    const note = (change: string) => {
      if (watch.changes.length < 20 && !watch.changes.includes(change)) watch.changes.push(change);
    };
    const frame = () => {
      if (watch.stopped) return;
      watch.frames += 1;
      const now = read();
      for (const id of watched) {
        const was = base[id];
        const is = now[id];
        if (was === null || was === undefined || is === null || is === undefined) {
          note(`${id} is not drawn`);
          continue;
        }
        if (Math.abs(is.top - was.top) > 0.5) note(`${id} moved from ${was.top} to ${is.top}`);
        if (is.words !== was.words) note(`${id}'s words changed to ${JSON.stringify(is.words)}`);
      }
      requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
    Object.assign(window, { treeStillWatch: watch });
  }, ids);
}

async function expectStill(page: Page, what: string): Promise<void> {
  const watch = await page.evaluate(() => {
    const held = (window as unknown as { treeStillWatch?: StillWatch }).treeStillWatch;
    if (held === undefined) return undefined;
    held.stopped = true;
    return { changes: held.changes, frames: held.frames };
  });
  expect(watch, `the watch of ${what} ran`).toBeDefined();
  expect(watch?.frames ?? 0, `the frames the watch of ${what} read`).toBeGreaterThan(2);
  expect(watch?.changes, `what moved or changed on ${what}`).toEqual([]);
}

async function levelsAndWords(
  page: Page,
  ids: readonly string[]
): Promise<readonly (readonly [string, string])[]> {
  return Promise.all(
    ids.map(
      async (id) =>
        [
          (await rowOf(page, id).getAttribute("aria-level")) ?? "",
          (await rowOf(page, id).locator("[data-tree-words]").first().textContent()) ?? "",
        ] as const
    )
  );
}

// SLOW(>=2s): one page load, a session's question that arrives under the reader's own, and a reload.
test("tree-nested-question: a session's question asked under the reader's own question stands one level under it, and the unrelated posts beside it keep their places and words", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("A question under the reader's question");
  const above = await comment(key, `dispatch://${key}`, "An unrelated post above the question.");
  const own = await send(
    `/api/v2/issues/${key}/asks`,
    { options: [], question: "Which store keeps the order?", under: `dispatch://${key}` },
    "alice"
  );
  expect(own.status, `the reader's own question: ${await own.clone().text()}`).toBe(201);
  const question = ((await own.json()) as { readonly id: string }).id;
  const after = await comment(key, `dispatch://${key}`, "An unrelated post after the question.");
  const rows = [`comment/${above}`, `ask/${question}`, `comment/${after}`];
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, rows[2] ?? "")).toBeVisible();
  expect(await drawnRows(page)).toEqual(rows);
  const level = (await rowOf(page, `ask/${question}`).getAttribute("aria-level")) ?? "";
  const before = await levelsAndWords(page, [rows[0] ?? "", rows[2] ?? ""]);

  await rowOf(page, rows[0] ?? "")
    .getByText("An unrelated post above the question.")
    .click();
  await expect(rowOf(page, rows[0] ?? "")).toBeFocused();
  await watchStill(page, [rows[0] ?? ""]);
  const nested = await ask(key, `dispatch://${key}/ask/${question}`, "Kept on which disk?");
  const nestedRow = rowOf(page, `ask/${nested}`);
  await expect(nestedRow, "the session's question arrives with no reload").toBeVisible();
  await expect(nestedRow).toHaveAttribute("aria-level", String(Number(level) + 1));
  await expectStill(page, "the question's arrival");
  const nestedOrder = [rows[0], rows[1], `ask/${nested}`, rows[2]];
  expect(await drawnRows(page), "the new question stands under the reader's own").toEqual(
    nestedOrder
  );
  expect(
    await levelsAndWords(page, [rows[0] ?? "", rows[2] ?? ""]),
    "the unrelated posts keep their levels and their words"
  ).toEqual(before);

  await page.reload();
  await expect(nestedRow).toBeVisible();
  expect(await drawnRows(page), "nothing moved on the reload").toEqual(nestedOrder);
  await expect(nestedRow).toHaveAttribute("aria-level", String(Number(level) + 1));
});

// SLOW(>=2s): one page load, a reply saved beside a post, and a reload.
test("tree-beside-still: a reply written beside a post stands at the post's level right after it, and the unrelated posts beside it keep their places and words", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("A reply beside a post");
  const above = await comment(
    key,
    `dispatch://${key}`,
    "An unrelated post above the answered one."
  );
  const answered = await comment(key, `dispatch://${key}`, "A post the reader answers.");
  const after = await comment(
    key,
    `dispatch://${key}`,
    "An unrelated post after the answered one."
  );
  const rows = [`comment/${above}`, `comment/${answered}`, `comment/${after}`];
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, rows[2] ?? "")).toBeVisible();
  expect(await drawnRows(page)).toEqual(rows);
  const post = rowOf(page, rows[1] ?? "");
  const level = (await post.getAttribute("aria-level")) ?? "";
  const before = await levelsAndWords(page, [rows[0] ?? "", rows[2] ?? ""]);

  await post.focus();
  await watchStill(page, [rows[0] ?? ""]);
  await page.keyboard.press("Enter");
  const line = page.locator("[data-tree-line]");
  await expect(line).toHaveAttribute("aria-level", level);
  const words = "A reply at the post's own level.";
  await page.keyboard.type(words);
  await page.keyboard.press("Escape");
  await expect(line).toHaveCount(0);
  let reply = "";
  await expect
    .poll(async () => {
      const node = (await readNodes(key)).find(
        (each) => each.kind === "comment" && !rows.includes(`comment/${each.id}`)
      );
      reply = node === undefined ? "" : `comment/${node.id}`;
      return reply;
    })
    .not.toBe("");
  await expect(rowOf(page, reply)).toHaveAttribute("aria-level", level);
  await expect(rowOf(page, reply)).toContainText(words);
  await expectStill(page, "the reply written beside the post");
  const replied = [rows[0], rows[1], reply, rows[2]];
  expect(await drawnRows(page), "the reply stands right after the post").toEqual(replied);
  expect(
    await levelsAndWords(page, [rows[0] ?? "", rows[2] ?? ""]),
    "the unrelated posts keep their levels and their words"
  ).toEqual(before);

  await page.reload();
  await expect(rowOf(page, reply)).toBeVisible();
  expect(await drawnRows(page), "nothing moved on the reload").toEqual(replied);
  await expect(rowOf(page, reply)).toHaveAttribute("aria-level", level);
});

async function answeredBy(key: string, id: string): Promise<string | null> {
  const node = (await readNodes(key)).find((each) => `${each.kind}/${each.id}` === id);
  expect(node, `${id} is in the conversation read`).toBeDefined();
  return node?.responds_to?.replace(`dispatch://${key}/`, "") ?? null;
}

// SLOW(>=2s): one page load, two replies typed and stored, and a reload.
test("tree-beside-link: Enter on each of two adjacent posts stores the post the reply answers, at the post's own level, and the posts beside them answer nothing", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Two replies beside two posts");
  const root = `dispatch://${key}`;
  const above = `comment/${await comment(key, root, "An unrelated post above.")}`;
  const first = `comment/${await comment(key, root, "The first post the reader answers.")}`;
  const second = `comment/${await comment(key, root, "The second post the reader answers.")}`;
  const after = `comment/${await comment(key, root, "An unrelated post after.")}`;
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, after)).toBeVisible();
  const level = (await rowOf(page, first).getAttribute("aria-level")) ?? "";
  const before = await levelsAndWords(page, [above, first, second, after]);
  const line = page.locator("[data-tree-line]");
  const replyTo = async (row: string, words: string): Promise<string> => {
    await rowOf(page, row).focus();
    await page.keyboard.press("Enter");
    await expect(line).toHaveAttribute("aria-level", level);
    await page.keyboard.type(words);
    await page.keyboard.press("Escape");
    await expect(line).toHaveCount(0);
    let reply = "";
    await expect
      .poll(async () => {
        const node = (await readNodes(key)).find((each) => each.text === words);
        reply = node === undefined ? "" : `${node.kind}/${node.id}`;
        return reply;
      })
      .not.toBe("");
    return reply;
  };
  const toFirst = await replyTo(first, "A reply to the first post.");
  const toSecond = await replyTo(second, "A reply to the second post.");
  const toReply = await replyTo(toFirst, "A reply to the first reply.");

  await page.reload();
  await expect(rowOf(page, toReply)).toBeVisible();
  expect(await drawnRows(page)).toEqual([above, first, toFirst, toReply, second, toSecond, after]);
  for (const reply of [toFirst, toSecond, toReply]) {
    await expect(rowOf(page, reply)).toHaveAttribute("aria-level", level);
  }
  expect(await answeredBy(key, toFirst)).toBe(first);
  expect(await answeredBy(key, toSecond)).toBe(second);
  expect(await answeredBy(key, toReply)).toBe(toFirst);
  for (const row of [above, first, second, after]) expect(await answeredBy(key, row)).toBeNull();
  expect(
    await levelsAndWords(page, [above, first, second, after]),
    "the posts keep their levels and their words"
  ).toEqual(before);
});

// SLOW(>=2s): one page load, a save that hangs, sixty letters typed at 50 ms a key, and a pause.
test("tree-type-on: a new post opened again before its save is answered and typed on is edited once for all its letters, and the server holds the last words", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Typing on in a new post");
  const beside = await comment(key, `dispatch://${key}`, "A post that stands first.");
  const sent: string[] = [];
  const opened = Promise.withResolvers<void>();
  await page.route(/\/api\/v\d\/(issues\/[^/]+\/comments|comments\/[^/]+)$/u, async (route) => {
    const method = route.request().method();
    if (method !== "POST" && method !== "PATCH") return route.continue();
    sent.push(method);
    if (method === "POST") await opened.promise;
    return route.continue();
  });
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await rowOf(page, `comment/${beside}`).focus();
  await page.keyboard.press("Enter");
  const field = page.getByRole("textbox", { name: "Row words" });
  await expect(field).toBeFocused();
  const begun = "The first words.";
  await page.keyboard.type(begun);
  await page.keyboard.press("Escape");
  await expect(field).toHaveCount(0);
  await expect.poll(() => sent).toEqual(["POST"]);
  await expect(page.locator("[data-tree-row]").filter({ hasText: begun })).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(field).toHaveValue(begun);
  const rest = " Then sixty more letters, typed while each answer comes back.";
  setTimeout(() => opened.resolve(), 500);
  await page.keyboard.type(rest, { delay: 50 });
  await expect(field).toHaveValue(begun + rest);
  expect(sent, "no edit goes out while the person types").toEqual(["POST"]);
  await page.keyboard.press("Escape");
  await expect
    .poll(async () => (await readNodes(key)).map((node) => node.text))
    .toContain(begun + rest);
  await page.waitForTimeout(1_000);
  expect(sent, "one edit carries all the later words").toEqual(["POST", "PATCH"]);
});

const LONG_POST =
  "A reader on a slow line keeps the words they typed, and the page keeps its place while the rest arrives, so nothing they read moves away from them. The writer flushes on every append, and the reader waits for that flush before it trusts the order of what it reads back from the log.";
const LONG_QUESTION =
  "When the compactor finds two copies of the same record after a crash, which copy should recovery keep: the one in the newer segment or the one in the older segment?";
const LONG_RULE =
  "Recovery keeps exactly one copy of each record after a crash during compaction, and the copy it keeps is the one the last synced index names.";

interface Box {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

async function boxIn(row: Locator, part: string): Promise<Box> {
  return row.evaluate((element, selector) => {
    const own = element.querySelector(`:scope > ${selector}`)?.getBoundingClientRect();
    const frame = element.getBoundingClientRect();
    if (own === undefined) throw new Error(`the row draws no ${selector}`);
    return {
      height: Math.round(own.height),
      width: Math.round(own.width),
      x: Math.round(own.x - frame.x),
      y: Math.round(own.y - frame.y),
    };
  }, part);
}

async function wordsRight(row: Locator): Promise<number> {
  return row.evaluate((element) => {
    const words = element.querySelector(":scope > [data-tree-words]");
    if (words === null) throw new Error("the row draws no words");
    const range = document.createRange();
    range.selectNodeContents(words);
    const rights = [...range.getClientRects()].map((rect) => rect.right);
    return Math.round(Math.max(...rights) - element.getBoundingClientRect().x);
  });
}

async function threeRows(title: string) {
  const key = await newIssue(title);
  const post = await comment(key, `dispatch://${key}`, LONG_POST);
  const under = `dispatch://${key}/comment/${post}`;
  const question = await ask(key, under, LONG_QUESTION);
  const rule = await propose(key, under, LONG_RULE);
  return { key, post: `comment/${post}`, question, rule };
}

// SLOW(>=2s): one issue at three widths, an answer and a refusal on it, then one issue at each of two widths answered and accepted.
test("tree-label-place: long words keep their label at the right of the first line at 1440 px and under the words at 800 and 390 px, never flow under it, a post draws none, a phone keeps the state beside Answer, a row's name says its label once and a refusal whole, and answering or accepting moves neither words nor label", async ({
  page,
}) => {
  const seeded = await threeRows("Labels beside long words");
  const ids = [`ask/${seeded.question}`, nodeRow(seeded.rule.address)];
  for (const width of [1440, 800, 390] as const) {
    await test.step(`${width} px: where the label stands`, async () => {
      await page.setViewportSize({ height: 900, width });
      await page.goto(`/issues/${seeded.key}/conversation?conversation=tree`);
      for (const id of ids) {
        const row = rowOf(page, id);
        await expect(row.locator(":scope > [data-tree-label]")).toBeVisible();
        const words = await boxIn(row, "[data-tree-words]");
        const label = await boxIn(row, "[data-tree-label]");
        if (width === 1440) {
          expect(
            label.x,
            `${id}: no line of the words runs under the label`
          ).toBeGreaterThanOrEqual(await wordsRight(row));
          expect(Math.abs(label.y - words.y), `${id}: the label is on the first line`).toBeLessThan(
            3
          );
        } else {
          expect(label.y, `${id}: the label stands under the words`).toBeGreaterThanOrEqual(
            words.y + words.height - 1
          );
          const ends = await row.evaluate((element) => {
            const end = (part: string) =>
              element.querySelector(`[data-tree-label] ${part}`)?.getBoundingClientRect().right;
            return { act: end('[data-tree-act="reject"]'), kind: end("[data-node-tag]") };
          });
          if (ends.act !== undefined) {
            expect(ends.act, `${id}: its buttons end the label`).toBeGreaterThanOrEqual(
              ends.kind ?? Number.POSITIVE_INFINITY
            );
          }
        }
      }
      const postRow = rowOf(page, seeded.post);
      await expect(postRow.locator("[data-tree-label]"), "a post draws no label").toHaveCount(0);
      const post = await boxIn(postRow, "[data-tree-words]");
      expect(post.height, "the long post takes more than one line").toBeGreaterThan(30);
    });
  }
  await test.step("390 px: the state stands beside Answer, and a refusal is in its row's name", async () => {
    const question = rowOf(page, `ask/${seeded.question}`);
    const rule = rowOf(page, nodeRow(seeded.rule.address));
    await expect(question).toHaveAccessibleName(/ question Open/);
    await expect(rule).toHaveAccessibleName(/(?<! statement) requirement Accept/);
    const within = (part: Locator) =>
      part.evaluate((element) => {
        const own = element.getBoundingClientRect();
        const frame = element.closest("[data-tree-row]")?.getBoundingClientRect() ?? new DOMRect();
        return {
          left: own.left - frame.left,
          right: own.right - frame.left,
          top: own.top - frame.top,
        };
      });
    const state = question.locator("[data-node-state]");
    const before = await within(state);
    await question.locator("[data-ask-answer]").click();
    const button = question.locator('[data-control="split-button"]');
    await expect(button).toBeVisible();
    await expect(state).toBeVisible();
    expect(await within(state), "the state did not move").toEqual(before);
    expect(
      (await within(button)).left,
      "the Answer button stands clear of the state"
    ).toBeGreaterThan(before.right);

    const refusal =
      "Dispatch refused the change, since somebody changed the same words before you.";
    await page.route("**/node-operations", (route) =>
      route.fulfill({ json: { code: "COMMENT_INPUT", error: refusal }, status: 400 })
    );
    await rule.getByRole("button", { exact: true, name: "Accept" }).click();
    await expect(rule.locator("[data-tree-refusal]")).toContainText(refusal);
    await expect(rule).toHaveAccessibleName(new RegExp(refusal));
    await page.unroute("**/node-operations");
  });
  for (const width of [1440, 800] as const) {
    await test.step(`${width} px: answering and accepting move nothing`, async () => {
      const fresh = await threeRows(`Nothing moves at ${width} px`);
      await page.setViewportSize({ height: 900, width });
      await page.goto(`/issues/${fresh.key}/conversation?conversation=tree`);
      const question = rowOf(page, `ask/${fresh.question}`);
      const rule = rowOf(page, nodeRow(fresh.rule.address));
      await expect(rule.locator("[data-tree-label] [data-tree-act]")).toHaveCount(3);
      const read = async () => ({
        questionLabel: await boxIn(question, "[data-tree-label]"),
        questionWords: await boxIn(question, "[data-tree-words]"),
        ruleLabel: await boxIn(rule, "[data-tree-label]"),
        ruleWords: await boxIn(rule, "[data-tree-words]"),
      });
      const before = await read();
      await answer(fresh.question);
      await expect(question.locator("[data-tree-label] [data-node-state]")).toHaveText("Answered");
      await rule.getByRole("button", { exact: true, name: "Accept" }).click();
      await expect(rule.locator("[data-tree-label] [data-node-state]")).toHaveText("Accepted");
      await page.waitForTimeout(300);
      const after = await read();
      expect(after.questionWords, "the question's words did not move").toEqual(
        before.questionWords
      );
      expect(after.ruleWords, "the requirement's words did not move").toEqual(before.ruleWords);
      const corner = ({ x, y }: Box) => ({ x, y });
      expect(corner(after.questionLabel), "the question's label did not move").toEqual(
        corner(before.questionLabel)
      );
      expect(corner(after.ruleLabel), "the requirement's label did not move").toEqual(
        corner(before.ruleLabel)
      );
      if (width === 1440) {
        expect(after.questionLabel.width, "the label column kept its width").toBe(
          before.questionLabel.width
        );
        expect(after.ruleLabel.width, "the label column kept its width").toBe(
          before.ruleLabel.width
        );
      }
    });
  }
});
