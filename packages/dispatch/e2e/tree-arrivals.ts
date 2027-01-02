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

export async function comment(
  key: string,
  under: string,
  body: string,
  agent: boolean,
  login = "alice",
  actor: { readonly id: string; readonly kind: "session" } = SESSION
): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify(agent ? { actor, body, under } : { body, under }),
    headers: agent
      ? { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" }
      : { ...(await userHeaders(login)), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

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

export async function ask(
  key: string,
  under: string,
  question: string,
  actor: { readonly id: string; readonly kind: "session" } = SESSION
): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/asks`, baseUrl), {
    body: JSON.stringify({
      actor,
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

export async function requirement(key: string, under: string, text: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({
      actor: SESSION,
      ops: [{ kind: "requirement", op: "create", text, under }],
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `a requirement under ${under}: ${await response.clone().text()}`).toBe(
    200
  );
  const answer: { readonly nodes: readonly { readonly address: string }[] } = await response.json();
  const [written] = answer.nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written.address.replace(/^dispatch:\/\//, "");
}

const LONG =
  "A reader that holds a lease reads the log in the order it was written, and a reader whose lease ran out reads nothing until it takes a new one; the store refuses a read without a lease, and says which lease it wanted.";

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

async function topsNow(page: Page, rows: readonly string[]): Promise<readonly (number | null)[]> {
  return page.evaluate((ids) => {
    const drawn = new Map(
      [...document.querySelectorAll<HTMLElement>('[role="treeitem"]')].map((row) => [
        row.getAttribute("data-tree-row") ?? row.id,
        row.getBoundingClientRect().top,
      ])
    );
    return ids.map((id) => drawn.get(id) ?? null);
  }, rows);
}

export type ArrivalCase = {
  readonly project: string;
  readonly anchorOff?: boolean;
  readonly select?: boolean;
  readonly slowReads?: boolean;
  readonly lateGrowth?: boolean;
};

type FarTree = { readonly deep: string; readonly far: string; readonly key: string };

const POSTS = 40;
const DEEP_AT = 34;

async function farTree(project: string): Promise<FarTree> {
  await createProject({ key: project, name: "Rows that arrive above" });
  const key = (await createIssue({ project, title: "A reader deep in a long tree" })).key;
  let chain = `dispatch://${key}`;
  let far = "";
  for (let level = 0; level < 7; level += 1) {
    far = await comment(key, chain, `A post of the chain, level ${level + 1}.`, level % 2 === 1);
    chain = `dispatch://${key}/comment/${far}`;
  }
  await ask(key, chain, "Does the chain keep its order?");
  let deep = "";
  for (let at = 0; at < POSTS; at += 1) {
    const words = at % 3 === 2 ? LONG : `A post of the tree, the ${at + 1} of them.`;
    const post = await comment(key, `dispatch://${key}`, words, at % 2 === 1);
    if (at === DEEP_AT) deep = post;
    if (at % 8 === 0) {
      await ask(key, `dispatch://${key}/comment/${post}`, `Does the post ${at + 1} hold?`);
    }
  }
  return { deep, far, key };
}

async function arrivalsOn(page: Page, tree: FarTree, one: ArrivalCase): Promise<void> {
  const { anchorOff = false, lateGrowth = false, project, select = true, slowReads = false } = one;
  await page.goto(`/issues/${tree.key}/conversation?conversation=tree`);
  if (anchorOff) {
    await page.addStyleTag({ content: "* { overflow-anchor: none !important; }" });
  }
  const deep = page.locator(`[data-tree-row="comment/${tree.deep}"]`);
  await expect(deep).toBeAttached();
  await expect(page.locator('[role="treeitem"]:focus'), `${project}: no first focus`).toHaveCount(
    1
  );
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
    const after = await topsNow(page, [...before.keys()]);
    const moved = [...before.values()]
      .map((top, at) => {
        const now = after[at] ?? null;
        return now === null ? "gone" : Math.round((now - top) * 10) / 10;
      })
      .filter((by) => by === "gone" || Math.abs(by) >= 1);
    expect(
      moved,
      `${project}, ${shape}${anchorOff ? ", with the browser's own anchoring off" : ""}${slowReads ? ", with late reads" : ""}${lateGrowth ? ", with a row above growing in the same frame" : ""}: the rows in the window moved by`
    ).toEqual([]);
  }
}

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
