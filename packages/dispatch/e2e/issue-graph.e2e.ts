/** @stack real Graph, the whole graph of an issue as one outline: the reader opens it by its key,
 *  by the row of Issue actions and by an address, reads more than fifty children page by page,
 *  folds, zooms, follows the address of one node and comes back */

import { createComment, createIssue, createProject } from "./api";
import { actionsControl, actionsMenu } from "./issue-page-p";
import { expect, type Locator, type Page, test } from "./test";
import { comment, operate } from "./tree-store";

const PROJECT = "GRAPHS";

const REPLIES = 52;

const FIRST_PAGE = 50;

const WORDS = {
  check: "Two writes read back in the order they were made.",
  child: "Read the log back after a restart",
  control: "A writer that skips the lease makes the run fail.",
  other: "Where does a reader start?",
  post: "A log that keeps each write in its place.",
  rule: "A read sees the writes in the order they were made.",
} as const;

interface Seed {
  readonly check: string;
  readonly child: string;
  readonly key: string;
  readonly other: string;
  readonly post: string;
  readonly replies: readonly string[];
  readonly rule: string;
}

function idOf(address: string): string {
  return address.replace(/^dispatch:\/\/[a-z]+\//u, "");
}

async function seedGraph(count: number): Promise<Seed> {
  await createProject({ key: PROJECT, name: "The whole graph of an issue" });
  const { key } = await createIssue({ project: PROJECT, title: "Keep the log in order" });
  const post = await comment(key, `dispatch://${key}`, WORDS.post, "alice");
  const rule = await operate(key, {
    kind: "requirement",
    op: "create",
    text: WORDS.rule,
    under: `dispatch://${key}/comment/${post}`,
  });
  const check = await operate(key, {
    fields: { negative_control: WORDS.control },
    kind: "check",
    op: "create",
    serves: [rule.address],
    text: WORDS.check,
    under: rule.address,
  });
  const { id: other } = await createComment(key, { body: WORDS.other });
  const replies: string[] = [];
  for (let n = 1; n <= count; n += 1) {
    const { id } = await createComment(key, { body: `Reply ${n}.`, reply_to: other });
    replies.push(id);
  }
  const child = await createIssue({ parent: key, project: PROJECT, title: WORDS.child });
  return {
    check: idOf(check.address),
    child: child.key,
    key,
    other,
    post,
    replies,
    rule: idOf(rule.address),
  };
}

function graphOf(page: Page): Locator {
  return page.getByTestId("graph-tab");
}

function rowOf(page: Page, id: string): Locator {
  return graphOf(page).locator(`[data-tree-row$="${id}"]`);
}

function crumbs(page: Page): Locator {
  return graphOf(page).locator("[data-tree-crumbs] button");
}

function atGraph(key: string, node?: string): (url: URL) => boolean {
  const place = node === undefined ? "" : `/${encodeURIComponent(node)}`;
  return (url) => url.pathname === `/issues/${key}/graph${place}`;
}

// SLOW(>=2s): an issue of 57 nodes and two page loads; the view opened by its key and by the menu, and one more page read.
test("issue-graph-open: t g and the Graph row of Issue actions open the whole graph, each kind of node has its row, and Show more reads the children past the first fifty", async ({
  page,
}) => {
  const seed = await seedGraph(REPLIES);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${seed.key}/conversation?issue_page=new`);
  await expect(actionsControl(page)).toBeVisible();
  await page.keyboard.press("t");
  await page.keyboard.press("g");
  await expect(page).toHaveURL(atGraph(seed.key));
  await expect(graphOf(page).getByRole("tree", { name: "Graph" })).toBeVisible();

  for (const [id, words, level] of [
    [`comment/${seed.post}`, WORDS.post, "1"],
    [seed.rule, WORDS.rule, "2"],
    [seed.check, WORDS.check, "3"],
    [`comment/${seed.other}`, WORDS.other, "1"],
    [seed.child, WORDS.child, "1"],
  ] as const) {
    const row = rowOf(page, id);
    await expect(row, `${words}: no row`).toContainText(words);
    await expect(row, `${words}: another level`).toHaveAttribute("aria-level", level);
  }

  const fiftieth = seed.replies[FIRST_PAGE - 1] ?? "";
  const next = seed.replies[FIRST_PAGE] ?? "";
  await expect(rowOf(page, fiftieth)).toBeVisible();
  await expect(rowOf(page, next)).toHaveCount(0);
  const more = graphOf(page).getByRole("button", { name: /^Show more/u });
  await expect(more).toHaveCount(1);
  await expect(more).toContainText(`${REPLIES - FIRST_PAGE} left`);
  await rowOf(page, fiftieth).focus();
  await page.keyboard.press("j");
  await expect(more, "j does not reach the line after the fiftieth reply").toBeFocused();
  await page.keyboard.press("Enter");
  await expect(rowOf(page, next), "the focus is not on the first new row").toBeFocused();
  await expect(rowOf(page, seed.replies.at(-1) ?? "")).toBeVisible();
  await expect(more).toHaveCount(0);

  await page.goto(`/issues/${seed.key}/conversation?issue_page=new`);
  await actionsControl(page).click();
  const entry = actionsMenu(page).getByRole("menuitem", { name: /^Graph/u });
  await expect(entry).toBeVisible();
  await entry.click();
  await expect(page).toHaveURL(atGraph(seed.key));
  await expect(rowOf(page, seed.rule)).toBeVisible();
});

// SLOW(>=2s): one issue and one page load; a fold, a zoom by key, two steps of Back and a zoom out.
test("issue-graph-place: the arrows fold a row and open it, . zooms into it at an address of its own, Back returns to the whole graph with the row still selected, and the first step of the way back is the issue", async ({
  page,
}) => {
  const seed = await seedGraph(2);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${seed.key}/graph?conversation=tree&issue_page=new`);
  const rule = rowOf(page, seed.rule);
  const check = rowOf(page, seed.check);
  await expect(check).toBeVisible();

  await rule.focus();
  await page.keyboard.press("ArrowLeft");
  await expect(check, "← does not fold the row").toHaveCount(0);
  await expect(rule).toHaveAttribute("aria-expanded", "false");
  await page.keyboard.press("ArrowRight");
  await expect(check, "→ does not open the row").toBeVisible();

  await expect(crumbs(page)).toHaveCount(0);
  await page.keyboard.press(".");
  await expect(page).toHaveURL(atGraph(seed.key, seed.rule));
  await expect(rule).toHaveAttribute("aria-level", "1");
  await expect(check).toBeVisible();
  await expect(rowOf(page, `comment/${seed.post}`)).toHaveCount(0);
  await expect(crumbs(page).first()).toHaveText(seed.key);

  await page.goBack();
  await expect(page).toHaveURL(atGraph(seed.key));
  await expect(rowOf(page, `comment/${seed.other}`)).toBeVisible();
  await expect(rule).toBeFocused();
  await expect(rule).toHaveAttribute("aria-selected", "true");

  await page.goForward();
  await expect(page).toHaveURL(atGraph(seed.key, seed.rule));
  await page.keyboard.press(",");
  await expect(page).toHaveURL(atGraph(seed.key, seed.post));
  await crumbs(page).first().click();
  await expect(page).toHaveURL(atGraph(seed.key));

  await page.keyboard.press("t");
  await page.keyboard.press("c");
  const conversation = page.getByTestId("tree-tab");
  const talked = conversation.locator(`[data-tree-row$="${seed.rule}"]`);
  await expect(talked).toBeVisible();
  await talked.focus();
  await page.keyboard.press("ArrowLeft");
  await expect(
    conversation.locator(`[data-tree-row$="${seed.check}"]`),
    "the keys of Conversation do not reach it after Graph was open"
  ).toHaveCount(0);
  await page.keyboard.press("t");
  await page.keyboard.press("g");
  await expect(check, "a fold in Conversation folds the row in Graph too").toBeVisible();

  await page.setViewportSize({ height: 844, width: 390 });
  const views = page.getByTestId("issue-tabs").locator("[data-tabs-menu]");
  await expect(views, "the one control of the views does not name Graph").toHaveText("Graph");
  await expect(views).toHaveAccessibleName("Graph");
  await views.click();
  await page.getByRole("menuitemradio", { name: /^Conversation/u }).click();
  await expect(views).toHaveText(/^Conversation/u);
});

// SLOW(>=2s): an issue of 57 nodes and three page loads by address, one of them for a node on the second page.
test("issue-graph-address: the address of a node opens the graph at it, past the first fifty children too, and an address of no node says so above the whole graph", async ({
  page,
}) => {
  const seed = await seedGraph(REPLIES);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${seed.key}/graph/${encodeURIComponent(seed.rule)}?issue_page=new`);
  await expect(rowOf(page, seed.rule)).toBeFocused();
  await expect(rowOf(page, seed.check)).toBeVisible();
  await expect(graphOf(page).locator("[data-tree-row]")).toHaveCount(2);

  const last = seed.replies.at(-1) ?? "";
  await page.goto(`/issues/${seed.key}/graph/${last}?issue_page=new`);
  await expect(rowOf(page, last)).toBeFocused();
  await expect(rowOf(page, last)).toContainText(`Reply ${REPLIES}.`);
  await expect(graphOf(page).locator("[data-tree-row]")).toHaveCount(1);

  await page.goto(`/issues/${seed.key}/graph/no-such-node?issue_page=new`);
  await expect(graphOf(page).locator("[data-graph-absent]")).toBeVisible();
  await expect(rowOf(page, `comment/${seed.post}`)).toBeVisible();
});

// SLOW(>=2s): an issue with a document, and two page loads; what the document holds, and the address of one block.
test("issue-graph-document: each block of a document has one row with its words once, a question written there is drawn as the question, and the address of a block opens the graph at it", async ({
  page,
}) => {
  await createProject({ key: PROJECT, name: "The whole graph of an issue" });
  const words = {
    inner: "A lease lasts one minute.",
    lease: "A lease ends by itself when its writer goes away.",
    question: "Which disk holds the log?",
    rule: "A read sees each write once.",
  } as const;
  const { key } = await createIssue({
    project: PROJECT,
    spec: `The log keeps each write.

:::requirement{#r-once}
${words.rule}
:::

::::callout{#n-lease kind="note" title="Leases"}
${words.lease}

:::requirement{#r-lease}
${words.inner}
:::
::::

:::ask{#q-disk urgency="med" multiple="false"}
${words.question}

- The first: it is the fast one
- The second: it is the large one
:::
`,
    title: "Keep the log in order",
  });
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${key}/graph?issue_page=new`);
  for (const each of Object.values(words)) {
    await expect(
      graphOf(page).getByText(each, { exact: true }).filter({ visible: true }),
      `${each}: not drawn once`
    ).toHaveCount(1);
  }
  const lease = rowOf(page, `${key}/spec#n-lease`);
  await expect(lease).toContainText("Leases");
  await expect(rowOf(page, `${key}/spec#r-lease`)).toHaveAttribute("aria-level", "2");
  await expect(rowOf(page, `${key}/spec#q-disk`)).toHaveCount(0);
  await expect(graphOf(page).locator('[data-tree-row^="graph/ask/"]')).toContainText(
    words.question
  );
  await expect(
    graphOf(page).locator("[data-proof-block-name]").filter({ visible: true }),
    "a block says its kind in its head and at the right"
  ).toHaveCount(0);

  await rowOf(page, `${key}/spec#r-lease`).focus();
  await page.keyboard.press(".");
  await expect(page).toHaveURL(atGraph(key, `${key}/spec#r-lease`));
  await expect(crumbs(page).nth(1)).toHaveText(/^A lease ends by itself/u);
  await page.reload();
  await expect(rowOf(page, `${key}/spec#r-lease`)).toBeFocused();
  await expect(graphOf(page).locator("[data-tree-row]")).toHaveCount(1);

  await page.goto(
    `/issues/${key}/graph/${encodeURIComponent(`${key}/spec#q-disk`)}?issue_page=new`
  );
  await expect(graphOf(page).locator("[data-tree-row]")).toHaveCount(1);
  await expect(graphOf(page).locator("[data-tree-row]")).toContainText(words.question);
});
