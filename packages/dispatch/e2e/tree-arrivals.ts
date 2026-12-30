/** @stack real what a session writes above the rows a reader looks at moves none of them: the
 *  rows in the window keep their place to the pixel, for a one-line row and a row of several lines. */

import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createIssue,
  createProject,
  e2eAgentToken,
  mintAgentToken,
  userHeaders,
} from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Page } from "./test";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

async function comment(key: string, under: string, body: string, agent: boolean): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify(agent ? { actor: SESSION, body, under } : { body, under }),
    headers: agent
      ? { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" }
      : { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

/** A row written by an agent that writes for a person, so its by-line reads "Architect (for …)".
    The token is minted for each run: another test may revoke the person's tokens between runs. */
async function ownedComment(
  token: string,
  key: string,
  under: string,
  body: string
): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ actor: SESSION, body, under }),
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `an owned comment under ${under}: ${await response.clone().text()}`).toBe(
    true
  );
  return ((await response.json()) as { readonly id: string }).id;
}

async function ask(key: string, under: string, question: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/asks`, baseUrl), {
    body: JSON.stringify({
      actor: SESSION,
      options: [{ label: "Yes" }, { label: "No" }],
      question,
      under,
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `a question under ${under}: ${await response.clone().text()}`).toBe(201);
  return ((await response.json()) as { readonly id: string }).id;
}

const LONG =
  "A reader that holds a lease reads the log in the order it was written, and a reader whose lease ran out reads nothing until it takes a new one; the store refuses a read without a lease, and says which lease it wanted.";

/** The top of each row in the window, by its id. */
async function topsInView(page: Page): Promise<ReadonlyMap<string, number>> {
  const tops = await page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>('[role="treeitem"]')].flatMap((row) => {
      const box = row.getBoundingClientRect();
      const id = row.getAttribute("data-tree-row") ?? row.id;
      return box.bottom > 0 && box.top < window.innerHeight && id !== "" ? [[id, box.top]] : [];
    })
  );
  return new Map(tops as [string, number][]);
}

/** One way the reader's page stands while rows arrive far above her. */
export type ArrivalCase = {
  /** The key of the project that holds this case's own tree. */
  readonly project: string;
  /** The browser's own scroll anchoring is off, so only the tree keeps the rows still. */
  readonly anchorOff?: boolean;
  /** The reader has selected the row she reads. True unless a case says otherwise. */
  readonly select?: boolean;
  /** Every read but the tree's own comes late, as over a real network. */
  readonly slowReads?: boolean;
  /** A row far above grows in the same frame as an arrival, after the tree made room for it. */
  readonly lateGrowth?: boolean;
};

/** A tree taller than the window: the issue, the place the architect answers in, and the row the
    reader reads. */
type FarTree = { readonly deep: string; readonly far: string; readonly key: string };

/** The posts under the root, and the one the reader reads: enough rows that the place the
    architect answers in stands several windows above her at 800 px. */
const POSTS = 40;
const DEEP_AT = 34;

/** A person's post seven levels from the root, with an open question beside it and nothing under
    it yet: the place the architect answers in. Under the root, the posts the reader reads, every
    eighth with an open question under it. */
async function farTree(project: string): Promise<FarTree> {
  await createProject({ key: project, name: "Rows that arrive above" });
  const key = (await createIssue({ project, title: "A reader deep in a long tree" })).key;
  let chain = `dispatch://${key}`;
  let far = "";
  for (let level = 0; level < 7; level += 1) {
    far = await comment(key, chain, `A post of the chain, level ${level + 1}.`, level % 2 === 1);
    chain = `dispatch://${key}/comment/${far}`;
  }
  /** An open question beside the place the architect answers in: its answer form reads the ask. */
  await ask(key, chain, "Does the chain keep its order?");
  let deep = "";
  for (let at = 0; at < POSTS; at += 1) {
    const words = at % 3 === 2 ? LONG : `A post of the tree, the ${at + 1} of them.`;
    const post = await comment(key, `dispatch://${key}`, words, at % 2 === 1);
    if (at === DEEP_AT) deep = post;
    /** Open questions far above the reader: each draws its answer form, which reads the ask. */
    if (at % 8 === 0) {
      await ask(key, `dispatch://${key}/comment/${post}`, `Does the post ${at + 1} hold?`);
    }
  }
  return { deep, far, key };
}

/** The reader deep in her case's tree, and three rows a session writes far above: each arrival
    must leave every row in the window where it was. */
async function arrivalsOn(page: Page, tree: FarTree, one: ArrivalCase): Promise<void> {
  const { anchorOff = false, lateGrowth = false, project, select = true, slowReads = false } = one;
  await page.goto(`/issues/${tree.key}/conversation?conversation=tree`);
  if (anchorOff) {
    await page.addStyleTag({ content: "* { overflow-anchor: none !important; }" });
  }
  const deep = page.locator(`[data-tree-row="comment/${tree.deep}"]`);
  await expect(deep).toBeAttached();
  await deep.evaluate((row) => row.scrollIntoView({ block: "center" }));
  await page.waitForTimeout(400);
  if (select) {
    await deep.getByText("A post of the tree", { exact: false }).first().click();
    await expect(deep).toHaveAttribute("aria-selected", "true");
    await page.waitForTimeout(300);
  }
  expect(
    await page
      .locator(`[data-tree-row="comment/${tree.far}"]`)
      .evaluate((row) => row.getBoundingClientRect().bottom / window.innerHeight),
    `${project}: the place the architect answers in stands more than a window above the window`
  ).toBeLessThan(-1);
  if (slowReads) {
    /** Every read but the tree's own comes late, as over a real network: what a row draws from
        those reads lands after the row itself. */
    await page.route("**/api/**", async (route) => {
      const url = route.request().url();
      if (route.request().method() === "GET" && !url.includes("/tree?")) {
        await new Promise((done) => setTimeout(done, 350));
      }
      await route.fallback();
    });
  }
  const far = `dispatch://${tree.key}/comment/${tree.far}`;
  const token = await mintAgentToken(`tree-arrivals-${project.toLowerCase()}`, "alice");
  for (const [shape, words] of [
    ["a one-line row", "A short word from the architect."],
    ["a row of several lines", `${LONG} ${LONG}`],
    ["another one-line row", "One more short word."],
  ] as const) {
    const before = await topsInView(page);
    expect(before.size, `${project}, ${shape}: rows stand in the window`).toBeGreaterThan(3);
    if (lateGrowth) {
      /** A draw that lands in the same frame as the arrival, after the tree has made room for it:
          a row far above grows by a line's height, as a row holding an open question can grow after
          its first draw. */
      await page.evaluate(() => {
        const tree = document.querySelector('[role="tree"]');
        if (tree === null) return;
        const grown = tree.querySelector<HTMLElement>('[role="treeitem"]');
        const watch = new MutationObserver(() => {
          watch.disconnect();
          if (grown !== null)
            grown.style.paddingBottom = `${(Number.parseFloat(grown.style.paddingBottom) || 0) + 24}px`;
        });
        watch.observe(tree, { childList: true, subtree: true });
      });
    }
    const id = await ownedComment(token, tree.key, far, words);
    const arrived = page.locator(`[data-tree-row="comment/${id}"]`);
    await expect(arrived, `${project}, ${shape}: the row arrived`).toBeAttached();
    await expect(arrived).toContainText(words.slice(0, 20));
    await page.waitForTimeout(slowReads ? 1600 : 800);
    const after = await topsInView(page);
    const moved = [...before]
      .filter(([row]) => after.has(row))
      .map(([row, top]) => Math.round(((after.get(row) ?? top) - top) * 10) / 10)
      .filter((by) => Math.abs(by) >= 1);
    expect(
      moved,
      `${project}, ${shape}${anchorOff ? ", with the browser's own anchoring off" : ""}${slowReads ? ", with late reads" : ""}${lateGrowth ? ", with a row above growing in the same frame" : ""}: the rows in the window moved by`
    ).toEqual([]);
  }
}

/** Each case on a tree of its own. The trees are written together, then the cases run together,
    each in a page of its own at the size of the given page, so a run takes about as long as its
    slowest case. Every case runs to its end, and a failure names each case that failed. */
export async function arrivalsAboveMoveNothing(
  page: Page,
  cases: readonly ArrivalCase[]
): Promise<void> {
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const trees = await Promise.all(cases.map((one) => farTree(one.project)));
  const size = page.viewportSize();
  const others = await Promise.all(cases.slice(1).map(() => page.context().newPage()));
  const pages = [page, ...others];
  const ran = await Promise.allSettled(
    cases.map(async (one, at) => {
      const own = pages[at];
      const tree = trees[at];
      if (own === undefined || tree === undefined) throw new Error(`${one.project}: no page`);
      if (size !== null) await own.setViewportSize(size);
      await arrivalsOn(own, tree, one);
    })
  );
  await Promise.all(others.map((other) => other.close()));
  const failed = ran.flatMap((one) => (one.status === "rejected" ? [one.reason] : []));
  if (failed.length === 1) throw failed[0];
  if (failed.length > 1) {
    throw new Error(`${failed.length} cases failed:\n\n${failed.map(String).join("\n\n")}`);
  }
}
