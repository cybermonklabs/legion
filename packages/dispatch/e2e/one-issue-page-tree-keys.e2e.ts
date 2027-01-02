/** @stack real the one issue page's Conversation tree by its keys: a zoom into the last top-level
 *  row and back out leaves that row focused below the sticky head and on the screen; every move of
 *  j, k, Home, End and . keeps the focused row below the sticky head and inside the window, at 1280
 *  and 390 px, also after a scroll to the page's foot and on a row taller than the window; and the
 *  tree answers the WAI-ARIA tree pattern's roles and properties */
import { createIssue, createProject } from "./api";
import { expect, type Locator, type Page, test } from "./test";
import { comment, readNodes } from "./tree-store";

const WIDE = { height: 900, width: 1280 };

const PHONE = { height: 664, width: 390 };

interface Place {
  readonly id: string | null;
  readonly top: number;
  readonly bottom: number;
  readonly head: number;
  readonly floor: number;
}

async function newIssue(project: string, title: string): Promise<string> {
  await createProject({ key: project, name: "The one issue page's tree" });
  return (await createIssue({ project, title })).key;
}

async function post(key: string, under: string | null, words: string): Promise<string> {
  const parent = under === null ? `dispatch://${key}` : `dispatch://${key}/${under}`;
  return `comment/${await comment(key, parent, words, "alice")}`;
}

function treeOf(page: Page): Locator {
  return page.getByRole("tree", { name: "Conversation tree" });
}

function rowOf(page: Page, id: string): Locator {
  return treeOf(page).locator(`[data-tree-row="${id}"]`);
}

function drawnRows(page: Page): Promise<string[]> {
  return treeOf(page)
    .locator("[data-tree-row]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-tree-row") ?? ""));
}

async function openTree(page: Page, key: string, last: string): Promise<void> {
  await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
  await expect(rowOf(page, last), "the tree does not draw its last row").toBeAttached();
  await expect
    .poll(
      () =>
        page.evaluate(
          () => document.activeElement?.closest('[role="tree"] [data-tree-row]') != null
        ),
      { message: "the page opened with the focus on no row" }
    )
    .toBe(true);
}

function placeOfFocus(page: Page): Promise<Place> {
  return page.evaluate(() => {
    const row = document.activeElement?.closest<HTMLElement>('[role="tree"] [data-tree-row]');
    if (row == null) return { bottom: 0, floor: window.innerHeight, head: 0, id: null, top: 0 };
    const box = row.getBoundingClientRect();
    const tab = row.closest('[data-testid="tree-tab"]');
    const bars: DOMRect[] = [];
    for (const each of document.querySelectorAll<HTMLElement>("body *")) {
      if (tab?.contains(each) || each.contains(row)) continue;
      const { position } = getComputedStyle(each);
      if (position !== "sticky" && position !== "fixed") continue;
      const bar = each.getBoundingClientRect();
      if (bar.width === 0 || bar.height === 0 || bar.height > window.innerHeight / 2) continue;
      if (bar.right <= box.left || bar.left >= box.right) continue;
      if (!each.checkVisibility({ visibilityProperty: true })) continue;
      bars.push(bar);
    }
    let head = 0;
    for (const bar of [...bars].sort((one, other) => one.top - other.top)) {
      if (bar.top <= head + 1) head = Math.max(head, bar.bottom);
    }
    const foot = bars
      .filter((bar) => bar.top > window.innerHeight / 2 && bar.bottom >= window.innerHeight - 1)
      .map((bar) => bar.top);
    return {
      bottom: box.bottom,
      floor: Math.min(window.innerHeight, ...foot),
      head,
      id: row.getAttribute("data-tree-row"),
      top: box.top,
    };
  });
}

function misplaced(place: Place, row: string, tall: boolean): string[] {
  if (place.id === null) return ["the focus is on no row of the tree"];
  const wrong: string[] = [];
  if (place.id !== row) wrong.push(`the focus is on ${place.id}, not on ${row}`);
  if (place.top < place.head - 1) {
    wrong.push(
      `its top stands at ${Math.round(place.top)} px, under the sticky head that ends at ${Math.round(place.head)} px`
    );
  }
  const end = tall ? place.top : place.bottom;
  if (tall ? end >= place.floor : end > place.floor + 1) {
    wrong.push(
      `its ${tall ? "top" : "bottom"} stands at ${Math.round(end)} px, past the window's foot at ${Math.round(place.floor)} px`
    );
  }
  return wrong;
}

async function expectClear(page: Page, after: string, row: string, tall = false): Promise<void> {
  await expect
    .poll(async () => misplaced(await placeOfFocus(page), row, tall), {
      message: `after ${after} the focused row is not below the sticky head and inside the window`,
    })
    .toEqual([]);
}

// SLOW(>=2s): forty posts seeded, a load at 1440 px, End, then a zoom in and back out by key.
test("zooming into the last top-level row and back out keeps that row focused, below the sticky head and on the screen", async ({
  page,
}) => {
  const key = await newIssue("ZOOMBACK", "Zoom back out of the last row");
  const posts: string[] = [];
  for (let older = 1; older <= 40; older += 1) {
    posts.push(await post(key, null, `Older words, number ${older}.`));
  }
  const last = posts.at(-1) ?? "";
  await page.setViewportSize({ height: 900, width: 1440 });
  await openTree(page, key, last);

  await page.keyboard.press("End");
  await expectClear(page, "End", last);
  await page.keyboard.press(".");
  await expect
    .poll(() => drawnRows(page), {
      message: "the zoom key did not make the last row the tree's root",
    })
    .toEqual([last]);
  await page.keyboard.press(",");
  await expect
    .poll(async () => (await drawnRows(page)).length, {
      message: "the key back out did not draw the whole tree again",
    })
    .toBe(posts.length);
  await expectClear(page, "the key back out of a top-level row at 1440x900", last);
});

// SLOW(>=2s): thirty posts and their replies seeded, some fifty keys at 1280 and 390 px, a long post and a second load.
test("every move of j, k, Home, End and . keeps the focused row below the sticky head and inside the window, at 1280x900 and 390x664, after a scroll to the page's foot and on a row taller than the window", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const key = await newIssue("KEYS", "Keys that keep the row in sight");
  let last = "";
  for (let line = 1; line <= 30; line += 1) {
    const parent = await post(key, null, `Line ${line} of the log.`);
    last = await post(key, parent, `A reply to line ${line}.`);
  }
  await page.setViewportSize(WIDE);
  await openTree(page, key, last);
  const rows = await drawnRows(page);
  const at = (index: number) => rows.at(index) ?? "";

  await page.keyboard.press("Home");
  await expectClear(page, "Home at 1280x900", at(0));
  for (let step = 1; step <= 12; step += 1) {
    await page.keyboard.press("j");
    await expectClear(page, `move ${step} with j at 1280x900`, at(step));
  }
  await page.keyboard.press("End");
  await expectClear(page, "End at 1280x900", at(-1));
  await page.keyboard.press("Home");
  await expectClear(page, "Home at 1280x900", at(0));
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await expect
    .poll(() => rowOf(page, at(0)).evaluate((row) => row.getBoundingClientRect().bottom <= 0), {
      message: "the scroll to the page's foot left the first row on the screen",
    })
    .toBe(true);
  await page.keyboard.press("Home");
  await expectClear(page, "Home on the focused row, scrolled off the screen", at(0));

  await page.setViewportSize(PHONE);
  await openTree(page, key, last);
  await page.keyboard.press("Home");
  await expectClear(page, "Home at 390x664", at(0));
  await page.keyboard.press("End");
  await expectClear(page, "End at 390x664", at(-1));
  for (let step = 1; step <= 25; step += 1) {
    await page.keyboard.press("k");
    await expectClear(page, `move ${step} with k from End at 390x664`, at(-1 - step));
  }
  const root = at(-26);
  await page.keyboard.press(".");
  await expect
    .poll(async () => (await drawnRows(page))[0], {
      message: ". did not zoom the tree into the focused row",
    })
    .toBe(root);
  await expectClear(page, ". at 390x664", root);
  const under = (await drawnRows(page))[1];
  expect(under, "the row . zoomed into draws no row under it").toBeDefined();
  await page.keyboard.press("ArrowRight");
  await expectClear(page, "Right on the zoom's own row at 390x664", under ?? "");

  const long = await post(
    key,
    null,
    Array.from(
      { length: 30 },
      (_, paragraph) => `Paragraph ${paragraph + 1} of words taller than any window.`
    ).join("\n\n")
  );
  await openTree(page, key, long);
  await page.keyboard.press("End");
  await expectClear(page, "End onto a row taller than the window at 390x664", long, true);
  expect(
    await rowOf(page, long).evaluate((row) => row.getBoundingClientRect().height),
    "the long post's row is not taller than the window"
  ).toBeGreaterThan(PHONE.height);
  await page.keyboard.press(".");
  await expect
    .poll(async () => (await drawnRows(page))[0], {
      message: ". did not zoom the tree into the row taller than the window",
    })
    .toBe(long);
  await expectClear(page, ". on a row taller than the window at 390x664", long, true);
});

// SLOW(>=2s): ten posts and replies three deep seeded, a load at 1280 px and a fold by key.
test("the tree answers the WAI-ARIA tree pattern: each row is a treeitem with an aria-level, aria-expanded stands on each row that holds rows, folded or not, and on no other, and the tree is one tab stop", async ({
  page,
}) => {
  const key = await newIssue("PATTERN", "The tree pattern");
  const chain = await post(key, null, "A post with a chain under it.");
  const reply = await post(key, chain, "A reply with a reply of its own.");
  const deep = await post(key, reply, "A reply three rows deep.");
  const alone = await post(key, null, "A post with nothing under it.");
  const pair = await post(key, null, "A post with two replies.");
  const firstOfTwo = await post(key, pair, "The first of two replies.");
  const secondOfTwo = await post(key, pair, "The second of two replies.");
  const folded = await post(key, null, "A post the reader folds.");
  const hidden = await post(key, folded, "A reply the fold hides.");
  const last = await post(key, null, "A last post with nothing under it.");
  const holders = new Set(
    (await readNodes(key)).flatMap((node) =>
      node.parent?.kind === "comment" ? [`comment/${node.parent.id}`] : []
    )
  );
  expect([...holders].sort(), "the store holds rows under the four posts and the reply").toEqual(
    [chain, reply, pair, folded].sort()
  );
  await page.setViewportSize(WIDE);
  await openTree(page, key, last);
  await rowOf(page, folded).focus();
  await page.keyboard.press("ArrowLeft");
  await expect(rowOf(page, hidden), "Left did not fold the row").toHaveCount(0);

  const rows = await treeOf(page)
    .locator("[data-tree-row]")
    .evaluateAll((all) =>
      all.map((row) => ({
        expanded: row.getAttribute("aria-expanded"),
        id: row.getAttribute("data-tree-row") ?? "",
        level: row.getAttribute("aria-level"),
        role: row.getAttribute("role"),
        tabIndex: row.getAttribute("tabindex"),
      }))
    );
  expect(rows.map((row) => row.id).sort(), "the tree draws every row the fold leaves").toEqual(
    [chain, reply, deep, alone, pair, firstOfTwo, secondOfTwo, folded, last].sort()
  );
  await expect(
    treeOf(page).getByRole("treeitem"),
    "the tree holds treeitems that are no row of it"
  ).toHaveCount(rows.length);
  expect(
    rows.filter((row) => row.role !== "treeitem").map((row) => row.id),
    "these rows of the tree are no treeitem"
  ).toEqual([]);
  expect(
    rows.filter((row) => !/^[1-9]\d*$/.test(row.level ?? "")).map((row) => row.id),
    "these rows carry no aria-level"
  ).toEqual([]);
  expect(
    rows.filter((row) => holders.has(row.id) && row.expanded === null).map((row) => row.id),
    "these rows hold rows and carry no aria-expanded"
  ).toEqual([]);
  expect(
    rows.filter((row) => !holders.has(row.id) && row.expanded !== null).map((row) => row.id),
    "these rows hold no row and carry aria-expanded all the same"
  ).toEqual([]);
  expect(
    rows.find((row) => row.id === folded)?.expanded,
    "the folded row does not say it is folded"
  ).toBe("false");
  expect(
    rows.filter((row) => row.tabIndex === "0").map((row) => row.id),
    "the tree is not one tab stop: this many rows take the Tab"
  ).toHaveLength(1);
  await expect(
    treeOf(page),
    "the tree names an active descendant as well as its tab stop"
  ).not.toHaveAttribute("aria-activedescendant");
});
