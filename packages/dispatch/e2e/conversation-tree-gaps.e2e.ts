/** @stack real the Conversation outline: a question the reader asked draws no answer field and
 *  never waits on the reader, a child issue with an empty tree keeps today's Conversation, the
 *  outline takes the full width, "you are here" shows on the selected row in both themes, and
 *  while that row is folded away the drawn rows above it carry a lighter mark */

import { setLiveSessions } from "./agents";
import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { viewPanel } from "./issue-views";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "GAPS";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

async function send(path: string, body: object, as: "session" | string): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function comment(key: string, under: string, body: string): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, "alice");
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function ask(key: string, under: string, question: string, as: string): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/asks`, { options: [], question, under }, as);
  expect(response.status, `an ask: ${await response.clone().text()}`).toBe(201);
  return ((await response.json()) as { readonly id: string }).id;
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

async function newIssue(title: string, parent?: string): Promise<string> {
  return (await createIssue({ project: PROJECT, title, ...(parent ? { parent } : {}) })).key;
}

test.beforeEach(async () => {
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  await createProject({ key: PROJECT, name: "Gaps the reader found" });
});

// SLOW(>=2s): one page load with the reader's own question and a session's question.
test("tree-own-question: a question the reader asked draws no answer field and never waits on the reader", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const key = await newIssue("Questions the reader asks");
  const post = await comment(key, `dispatch://${key}`, "A store that keeps its order.");
  const asked = await ask(
    key,
    `dispatch://${key}/comment/${post}`,
    "Does the order hold after a restart?",
    "alice"
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const own = rowOf(page, `ask/${asked}`);
  await expect(own).toBeVisible();
  await expect(
    own.locator("[data-ask-answer]"),
    "no answer field under her own question"
  ).toHaveCount(0);
  await expect(
    page.locator("[data-tree-map] [role=img]"),
    "the map marks nothing as waiting"
  ).toHaveCount(0);
  await own.getByText("Does the order hold after a restart?").click();
  await page.keyboard.press("Enter");
  await expect(own.locator("[data-ask-answer]"), "Enter opens no answer field").toHaveCount(0);

  const theirs = await ask(
    key,
    `dispatch://${key}/comment/${post}`,
    "Which store first?",
    "session"
  );
  await expect(rowOf(page, `ask/${theirs}`).locator("[data-ask-answer]")).toHaveCount(1);
  await expect(page.locator("[data-tree-map] [role=img]")).not.toHaveCount(0);
  await expect(
    rowOf(page, `ask/${theirs}`),
    "where she is moves to the question that waits on her, not her own"
  ).toHaveAttribute("data-tree-here", "");
  await expect(own).not.toHaveAttribute("data-tree-here", "");
});

// SLOW(>=2s): three issue pages: a child with an empty tree, a child with a tree, a parent.
test("tree-child-issue: a child issue with an empty tree keeps today's Conversation; with a tree, or as a parent, the switch draws the tree", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const parent = await newIssue("A parent with a conversation");
  const empty = await newIssue("A child with nothing in its tree", parent);
  const held = await newIssue("A child with a post in its tree", parent);
  await comment(held, `dispatch://${held}`, "A thought written in the child's tree.");

  await page.goto(`/issues/${empty}/conversation?conversation=tree`);
  const panel = viewPanel(page, "Conversation");
  await expect(panel.getByRole("form", { name: "Comment composer" })).toBeVisible();
  await expect(panel.getByTestId("tree-tab"), "no tree on the empty child").toHaveCount(0);
  await expect(
    page.getByTestId("margin-sheet"),
    "the empty child draws its margin, as today's page does"
  ).toBeVisible();

  await page.goto(`/issues/${held}/conversation?conversation=tree`);
  await expect(page.getByTestId("tree-tab")).toBeVisible();
  await expect(page.getByTestId("tree-tab")).toContainText(
    "A thought written in the child's tree."
  );

  await page.goto(`/issues/${parent}/conversation?conversation=tree`);
  await expect(page.getByTestId("tree-tab")).toBeVisible();
  await expect(page.getByTestId("margin-sheet"), "the tree draws no margin").toHaveCount(0);
});

// SLOW(>=2s): one page load at 1440 and 1920 px.
test("tree-full-width: the outline takes the width beside the map, with no cap", async ({
  page,
}) => {
  const key = await newIssue("An outline as wide as the page");
  await comment(
    key,
    `dispatch://${key}`,
    "A post that is long enough to show the width of the outline."
  );
  for (const width of [1440, 1920]) {
    await page.setViewportSize({ height: 900, width });
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const tab = page.getByTestId("tree-tab");
    await expect(page.getByRole("tree")).toBeVisible();
    const sizes = await tab.evaluate((element) => {
      const tree = element.querySelector('[role="tree"]');
      const pane = element.querySelector("aside");
      return {
        pane: pane?.getBoundingClientRect().width ?? 0,
        tab: element.getBoundingClientRect().width,
        tree: tree?.getBoundingClientRect().width ?? 0,
      };
    });
    expect(
      sizes.tree,
      `${width} px: the outline stops short of the room beside the map`
    ).toBeGreaterThan(sizes.tab - sizes.pane - 64);
    expect(sizes.pane, `${width} px: the map pane is narrow`).toBeGreaterThanOrEqual(320);
  }
});

function luminance(colour: string): number {
  const parts = colour
    .match(/[\d.]+/g)
    ?.slice(0, 3)
    .map(Number) ?? [0, 0, 0];
  const [r, g, b] = parts.map((value) => {
    const each = value / 255;
    return each <= 0.03928 ? each / 12.92 : ((each + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * (r ?? 0) + 0.7152 * (g ?? 0) + 0.0722 * (b ?? 0);
}

function contrast(one: string, two: string): number {
  const [light, dark] = [luminance(one), luminance(two)].sort((a, b) => b - a);
  return ((light ?? 0) + 0.05) / ((dark ?? 0) + 0.05);
}

// SLOW(>=2s): one page load in each colour scheme.
test("tree-here-mark: the mark for 'you are here' stands out from the selected row in both themes", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const key = await newIssue("Where the reader is");
  const post = await comment(key, `dispatch://${key}`, "The first thought.");
  const waiting = await ask(key, `dispatch://${key}/comment/${post}`, "Which first?", "session");
  for (const scheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const here = rowOf(page, `ask/${waiting}`);
    await expect(here).toHaveAttribute("data-tree-here", "");
    await here.getByText("Which first?").click();
    await expect(here).toHaveAttribute("aria-selected", "true");
    const colours = await here.evaluate((element) => {
      const mark = element.querySelector("[data-tree-here-mark]");
      const shadow = mark === null ? "" : getComputedStyle(mark).boxShadow;
      const drawn = (shadow.match(/rgba?\([^)]*\)/g) ?? []).filter(
        (colour) => !/,\s*0\)$/.test(colour)
      );
      return { background: getComputedStyle(element).backgroundColor, mark: drawn.at(-1) ?? "" };
    });
    expect(colours.mark, `${scheme}: the here mark draws no ring`).toMatch(/rgb/);
    expect(
      contrast(colours.mark, colours.background),
      `${scheme}: the here mark (${colours.mark}) is lost on the selected row (${colours.background})`
    ).toBeGreaterThanOrEqual(3);
    await expect(
      page.locator("[data-tree-here-mark]"),
      `${scheme}: one bullet alone has the ring`
    ).toHaveCount(1);
    const current = page.locator(`[data-tree-map="ask/${waiting}"]`);
    await expect(current, `${scheme}: the map marks where she is`).toHaveAttribute(
      "aria-current",
      "true"
    );
    const paint = (entry: Locator) =>
      entry.evaluate((element) => ({
        ground: getComputedStyle(element).backgroundColor,
        shadow: getComputedStyle(element).boxShadow,
      }));
    const marked = await paint(current);
    const other = await paint(page.locator(`[data-tree-map="comment/${post}"]`));
    expect(marked.shadow, `${scheme}: no bar stands at the left of the map's entry`).toBe("none");
    expect(marked.ground, `${scheme}: the entry's ground marks it`).not.toBe(other.ground);
  }
});

for (const device of [
  { name: "at 1440 px", touch: false, use: { viewport: { height: 900, width: 1440 } } },
  {
    name: "on a phone by touch",
    touch: true,
    use: { hasTouch: true, isMobile: true, viewport: { height: 844, width: 390 } },
  },
]) {
  test.describe(device.name, () => {
    test.use(device.use);

    // SLOW(>=2s): one issue with a question under a post, a page load, a fold and an unfold.
    test("tree-here-folded: the row where the conversation stands is named the current place, and while it is folded away the row above it carries a lighter mark", async ({
      page,
    }) => {
      const key = await newIssue("See where the conversation stands");
      const post = await comment(key, `dispatch://${key}`, "A store that keeps its order.");
      const question = await ask(
        key,
        `dispatch://${key}/comment/${post}`,
        "Which store keeps it?",
        "session"
      );
      await comment(key, `dispatch://${key}`, "Another thought.");
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const tree = page.getByRole("tree", { name: "Conversation tree" });
      const point = tree.locator('[aria-current="location"]');
      const above = rowOf(page, `comment/${post}`);
      const ring = above.locator("[data-tree-here-mark]");
      const fold = above.locator("[data-fold-mark]");
      await expect(point).toHaveCount(1);
      await expect(point).toHaveAttribute("data-tree-row", `ask/${question}`);
      await expect(ring, "the row above is unmarked while the point is drawn").toHaveCount(0);

      await (device.touch ? fold.tap() : fold.click());
      await expect(rowOf(page, `ask/${question}`)).toHaveCount(0);
      await expect(point, "a row that is not the point is not named so").toHaveCount(0);
      await expect(ring).toHaveCount(1);
      await expect(ring, "the mark above is drawn").not.toHaveCSS("box-shadow", "none");
      await expect(tree.locator("[data-tree-here-mark]")).toHaveCount(1);

      await (device.touch ? fold.tap() : fold.click());
      await expect(point).toHaveAttribute("data-tree-row", `ask/${question}`);
      await expect(ring).toHaveCount(0);
    });
  });
}
