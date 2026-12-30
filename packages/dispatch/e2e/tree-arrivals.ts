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

export type ProbeHow = "observe" | "render" | "scroll";

interface ProbeShape {
  readonly label: string;
  readonly moved: readonly (number | "gone")[];
  readonly log: readonly unknown[][];
}

async function probeOn(
  page: Page,
  tree: FarTree,
  project: string,
  how: ProbeHow,
  round: number
): Promise<readonly ProbeShape[]> {
  await page.goto(`/issues/${tree.key}/conversation?conversation=tree`);
  const deep = page.locator(`[data-tree-row="comment/${tree.deep}"]`);
  await expect(deep).toBeAttached();
  await deep.evaluate((row) => row.scrollIntoView({ block: "center" }));
  await page.waitForTimeout(400);
  if (how === "scroll") {
    await page.evaluate(() => {
      const box = document.createElement("div");
      box.setAttribute("data-probe-box", "");
      box.style.cssText =
        "position:fixed;right:0;bottom:0;width:24px;height:24px;overflow:auto;z-index:99";
      const inner = document.createElement("div");
      inner.style.height = "400px";
      box.append(inner);
      document.body.append(box);
    });
  }
  const far = `dispatch://${tree.key}/comment/${tree.far}`;
  const token = await mintAgentToken(`tree-probe-${project.toLowerCase()}-${round}`, "alice");
  const shapes: ProbeShape[] = [];
  for (const [shape, words] of [
    ["one-line", "A short word from the architect."],
    ["several-lines", `${LONG} ${LONG}`],
    ["another-one-line", "One more short word."],
  ] as const) {
    const before = await topsInView(page);
    await page.evaluate((mode) => {
      const probe = window as Window & { __treeLog?: unknown[][]; __treeRender?: () => void };
      probe.__treeLog = [];
      const log = probe.__treeLog;
      const tree = document.querySelector('[role="tree"]');
      if (tree === null) return;
      const grown = tree.querySelector<HTMLElement>('[role="treeitem"]');
      const where = (node: Node | null): string => {
        if (!(node instanceof Element)) return node?.nodeName ?? "none";
        const row = node.closest("[data-tree-row]");
        const mark = row === null ? node.tagName : (row.getAttribute("data-tree-row") ?? "");
        return `${mark.slice(0, 16)}${node === row ? ":row" : `>${node.tagName}`}`;
      };
      const watch = new MutationObserver((records) => {
        watch.disconnect();
        const page = document.scrollingElement?.scrollTop ?? -1;
        log.push([
          Math.round(performance.now() * 10) / 10,
          "pad",
          records.length,
          records
            .slice(0, 3)
            .map(
              (record) =>
                `${where(record.target)}+${record.addedNodes.length}${where(record.addedNodes[0] ?? null)}-${record.removedNodes.length}`
            ),
          page,
        ]);
        if (grown !== null) {
          grown.style.paddingBottom = `${(Number.parseFloat(grown.style.paddingBottom) || 0) + 24}px`;
        }
        if (mode === "render") probe.__treeRender?.();
        if (mode === "scroll") {
          const box = document.querySelector<HTMLElement>("[data-probe-box]");
          if (box !== null) box.scrollTop += 1;
        }
        let frames = 0;
        const tick = () => {
          log.push([
            Math.round(performance.now() * 10) / 10,
            "frame",
            document.scrollingElement?.scrollTop ?? -1,
          ]);
          frames += 1;
          if (frames < 3) requestAnimationFrame(tick);
        };
        requestAnimationFrame(tick);
      });
      watch.observe(tree, { childList: true, subtree: true });
    }, how);
    const id = await ownedComment(token, tree.key, far, words);
    const arrived = page.locator(`[data-tree-row="comment/${id}"]`);
    await expect(arrived).toBeAttached();
    await expect(arrived).toContainText(words.slice(0, 20));
    await page.waitForTimeout(800);
    const after = await topsNow(page, [...before.keys()]);
    const moved = [...before.values()]
      .map((top, at) => {
        const now = after[at] ?? null;
        return now === null ? ("gone" as const) : Math.round((now - top) * 10) / 10;
      })
      .filter((by) => by === "gone" || Math.abs(by) >= 1);
    const log = await page.evaluate(
      () => (window as Window & { __treeLog?: unknown[][] }).__treeLog ?? []
    );
    shapes.push({ label: `${project} ${how} round ${round} ${shape}`, log, moved });
  }
  return shapes;
}

export async function probeArrivals(
  page: Page,
  how: ProbeHow,
  projects: readonly string[],
  rounds: number
): Promise<void> {
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const size = page.viewportSize();
  const others = await Promise.all(projects.slice(1).map(() => page.context().newPage()));
  const pages = [page, ...others];
  const results: ProbeShape[] = [];
  const ran = await Promise.allSettled(
    projects.map(async (project, at) => {
      const own = pages[at];
      if (own === undefined) throw new Error(`${project}: no page`);
      if (size !== null) await own.setViewportSize(size);
      for (let round = 0; round < rounds; round += 1) {
        const tree = await farTree(`${project}${round}`);
        results.push(...(await probeOn(own, tree, project, how, round)));
      }
    })
  );
  await Promise.all(others.map((other) => other.close()));
  for (const one of results) {
    console.log(
      `PROBE ${one.label} moved=${JSON.stringify(one.moved)} log=${JSON.stringify(one.log)}`
    );
  }
  const failed = ran.flatMap((one) => (one.status === "rejected" ? [one.reason] : []));
  if (failed.length > 0) throw new Error(failed.map(String).join("\n\n"));
  const movedShapes = results.filter((one) => one.moved.length > 0);
  console.log(`PROBE ${how}: ${movedShapes.length} of ${results.length} shapes moved`);
  if (how !== "observe") {
    expect(
      results.map((one) => `${one.label}: ${JSON.stringify(one.moved)}`),
      `${how}: the rows in the window moved`
    ).toEqual(results.map((one) => `${one.label}: []`));
  }
}
