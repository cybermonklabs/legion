import { expect } from "@playwright/test";
import { nodeRouteFromHref } from "../../web/src/features/refs/routes";
import { settledValue } from "../settled";
import { graphMembership, loadOutlinePages } from "./outline-reads";
import {
  assertUniqueRendererIds,
  canonicalFixture,
  drawnRowPlacements,
  nodeRow,
  openView,
  parentOf,
  press,
  readOutlineWindows,
  recordInput,
  rendererNodeId,
  requireCapability,
  root,
  row,
  rows,
  wholeText,
  words,
} from "./page";
import type { OutlineNode, OutlineRead, Scenario, ScenarioCase } from "./scenario-types";

const STRUCTURAL_ACTIONS = [
  "New node below",
  "New node under",
  "Retype",
  "Indent",
  "Outdent",
  "Move up",
  "Move down",
  "Delete",
] as const;

export const gv01: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  await openView(page, fixture, "graph");
  await recordInput(page, source);
  for (const member of canonical.members) {
    await expect(row(page, member.id), `Graph draws canonical member ${member.id}`).toHaveCount(
      Math.max(1, member.parents.length)
    );
  }
  await expect(
    row(page, canonical.callout.id),
    "non-memo callout stays a whole Graph row"
  ).toHaveCount(1);
  await wholeText(words(row(page, canonical.callout.id)), canonical.callout.words);
  await expect(
    row(page, canonical.memo.id),
    "memo block produces no Graph outline row"
  ).toHaveCount(0);
  const memoSurface = page.locator("[data-memo-surface]");
  await expect(memoSurface, "memo feeds the three-sentence memo surface").toBeVisible();
  await expect(memoSurface).toHaveAttribute("data-memo-node-id", canonical.memo.id);
};

export const gv02: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const post = fixture.comments[0];
  if (post === undefined) throw new Error("Graph reply fixture has no root comment");
  const replyWords = "Juniper shared reply written through Graph.";
  await openView(page, fixture, "graph");
  await recordInput(page, source);
  const target = row(page, post.id);
  await expect(target, "Graph draws the shared comment node").toHaveCount(1);
  await press(source, target.getByRole("button", { name: "Reply", exact: true }));
  const box = root(page).getByRole("textbox").last();
  await box.fill(replyWords);
  await press(
    source,
    root(page)
      .getByRole("button", { name: /Send|Reply/i })
      .last()
  );
  await expect
    .poll(async () =>
      JSON.stringify(await source.request("GET", `/api/v1/issues/${fixture.key}/comments`))
    )
    .toContain(replyWords);
  await openView(page, fixture, "conversation");
  await expect(root(page)).toContainText(replyWords);
  await page.reload();
  await expect(root(page)).toContainText(replyWords);
};

export const gv03: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const check = fixture.checks[0];
  const result = check?.results[0];
  const task = fixture.plan?.tasks[0];
  if (result === undefined || task === undefined) {
    throw new Error("Graph inclusion fixture requires both a recorded result and a plan task");
  }
  await openView(page, fixture, "conversation");
  await expect(row(page, result.id), "Conversation excludes recorded results").toHaveCount(0);
  await expect(row(page, task.id), "Conversation excludes plan tasks").toHaveCount(0);

  await openView(page, fixture, "graph");
  await expect(row(page, result.id), "Graph draws recorded results").toHaveCount(
    check?.serves.length ?? 1
  );
  await expect(row(page, task.id), "Graph draws plan tasks").toHaveCount(1);
};

export const gv04: Scenario = async (page, source) => {
  const fixture = await source.load("paging");
  const branch = fixture.branch;
  const statement = fixture.statements[0];
  const check = fixture.checks[0];
  if (branch === undefined || statement === undefined || check === undefined) {
    throw new Error("Graph outline fixture requires statement, multi-parent check and wide branch");
  }
  await openView(page, fixture, "graph");
  await wholeText(words(row(page, statement.id)), statement.words);
  await expect(
    row(page, check.id),
    "shared check stands under every served requirement"
  ).toHaveCount(check.serves.length);
  const reply = fixture.comments[1];
  if (reply !== undefined && reply.parent !== undefined) {
    await expect.poll(() => parentOf(page, reply.id)).toBe(reply.parent);
  }
  const more = root(page).getByRole("button", {
    name: new RegExp(`(?:next 50|50 more).*${branch.children.length - 50}.*(?:left|remain)`, "i"),
  });
  await expect(more, "Graph pages wide branches 50 at a time with exact remainder").toHaveCount(1);
  await press(source, more);
  const foldToggle = row(page, branch.root)
    .getByRole("button", { name: /collapse|fold/i })
    .first();
  await expect(foldToggle, "reader can fold a branch explicitly").toBeVisible();
  await press(source, foldToggle);
  await expect(row(page, branch.children[0]?.id ?? "")).toHaveCount(0);
};

export const gv05: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const rootPost = fixture.comments[0];
  const reply = fixture.comments[1];
  const nested = fixture.comments[2];
  if (rootPost === undefined || reply === undefined || nested === undefined) {
    throw new Error("Graph zoom fixture requires a nested reply chain");
  }
  await openView(page, fixture, "graph");
  await recordInput(page, source);
  await expect(row(page, reply.id)).toHaveCount(1);
  const zoomControl = row(page, reply.id).getByRole("button", { name: /zoom/i });
  await press(source, zoomControl);
  const breadcrumbs = root(page).locator('[aria-label="Breadcrumb"], [data-zoom-breadcrumbs]');
  await expect(breadcrumbs, "zoom displays ancestor breadcrumbs").toBeVisible();
  await expect(breadcrumbs).toContainText(rootPost.words.slice(0, 12));
  await expect(row(page, nested.id), "descendant stays visible inside zoomed branch").toHaveCount(
    1
  );
  await press(source, breadcrumbs.getByRole("button").first());
  await expect(row(page, rootPost.id), "breadcrumb returns to the ancestor scope").toHaveCount(1);

  const link = row(page, nested.id).locator('a[href*="#"], [data-copy-ref] a').first();
  await expect(link).toBeVisible();
  // The node link is visible; read its current address before navigating to it.
  const href = await link.getAttribute("href");
  expect(href, "node exposes a direct node link").toBeTruthy();
  if (href !== null) {
    await page.goto(href);
    await expect(row(page, nested.id)).toBeVisible();
  }
};

export const gv06: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const writes: string[] = [];
  page.on("request", (request) => {
    if (
      !["GET", "HEAD"].includes(request.method()) &&
      /\/(nodes|operations|edits)(\/|$)/.test(new URL(request.url()).pathname)
    ) {
      writes.push(`${request.method()} ${request.url()}`);
    }
  });
  await openView(page, fixture, "graph");
  await recordInput(page, source);
  const statement = fixture.statements[0];
  if (statement === undefined) throw new Error("Graph read-only fixture has no statement");
  const target = row(page, statement.id);
  await expect(target, "Graph draws the statement before checking structural controls").toHaveCount(
    1
  );
  await target.focus();
  await page.keyboard.press("m");
  for (const name of STRUCTURAL_ACTIONS) {
    await expect(
      page
        .getByRole("menuitem", { exact: true, name })
        .and(page.locator(':not([aria-disabled="true"]):not(:disabled)')),
      `structural action ${name} stays absent or disabled before capability row 2`
    ).toHaveCount(0);
  }
  await page.keyboard.press("Tab");
  await page.keyboard.press("Alt+Shift+ArrowUp");
  expect(writes, "no structural write is sent while controls are read-only").toEqual([]);
};

/** Returned parents and serves determine every path, including descendants of shared checks.
 *  This oracle reads API facts, never the frontend's Graph projection. */
function apiGraphPaths(
  key: string,
  nodes: ReadonlyMap<string, OutlineNode>,
  tuples: OutlineRead["tuples"],
  expected: ReadonlySet<string>
): Map<string, string[][]> {
  const serves = new Map<string, Set<string>>();
  for (const tuple of tuples) {
    const target = nodes.get(tuple.to.id);
    if (
      tuple.kind !== "serves" ||
      (target?.supertag !== "requirement" && target?.supertag !== "criterion")
    )
      continue;
    const targets = serves.get(tuple.from.id) ?? new Set<string>();
    targets.add(tuple.to.id);
    serves.set(tuple.from.id, targets);
  }
  const parents = new Map<string, (string | null)[]>();
  for (const node of nodes.values()) {
    if (!expected.has(node.id)) continue;
    const kind = node.supertag || node.kind;
    const served = kind === "check" || kind === "plan_task" ? [...(serves.get(node.id) ?? [])] : [];
    const ownStatements = served.filter((id) => (nodes.get(id)?.issue ?? key) === key);
    const canonicalParents =
      kind === "check" && node.issue !== undefined && node.issue !== key && ownStatements.length > 0
        ? ownStatements
        : [node.parent?.id ?? null, ...served];
    parents.set(
      node.id,
      [...new Set(canonicalParents)].map((parent) => {
        const seen = new Set<string>();
        while (parent !== null && !expected.has(parent)) {
          if (seen.has(parent)) return null;
          seen.add(parent);
          parent = nodes.get(parent)?.parent?.id ?? null;
        }
        return parent;
      })
    );
  }
  const pathsTo = (id: string, above: readonly string[]): string[][] => {
    if (above.includes(id)) return [];
    return (parents.get(id) ?? []).flatMap((parent) => {
      if (parent === null) return [[id]];
      return pathsTo(parent, [...above, id]).map((path) => [...path, id]);
    });
  };
  return new Map([...expected].map((id) => [id, pathsTo(id, [])]));
}

/** Resolve the drawn address through actual wire block/document metadata, not an id suffix. */
function graphHrefNodes(
  href: string | null,
  origin: string,
  key: string,
  nodes: readonly OutlineNode[]
): OutlineNode[] {
  if (href === null) return [];
  const route = nodeRouteFromHref(href, [origin]);
  if (route === undefined || !("key" in route)) return [];
  return nodes.filter((node) => {
    if ((node.issue ?? key) !== route.key) return false;
    if (route.kind === "spec" || route.kind === "artifact") {
      return (
        route.block !== undefined &&
        node.block_id === route.block.id &&
        node.document?.slug === (route.kind === "spec" ? "spec" : route.slug) &&
        Boolean(node.document?.artifact_id)
      );
    }
    if ("id" in route) return route.id === node.id && route.kind === node.kind;
    return route.kind === "issue" && node.id === route.key && node.kind === "issue";
  });
}

export const gv07: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const absent = fixture.statements[1];
  if (absent === undefined)
    throw new Error("Graph integrity fixture has no provenance-free statement");
  const walk = await readOutlineWindows(source, fixture.key, "graph");
  const wireNodes = walk.flatMap((answer) => answer.nodes);
  const nodes = new Map<string, OutlineNode>();
  for (const node of wireNodes) {
    // A later context repeat is not a replacement for the walk's selected node.
    if (!nodes.has(node.id) || node.role !== "context") nodes.set(node.id, node);
  }
  const apiNodes = [...nodes.values()];
  const tuples = walk.flatMap((answer) => answer.tuples);
  const { universe, expected, excluded, exempt } = graphMembership(fixture, wireNodes);
  expect(expected.size, "Graph integrity API walk has admitted rows").toBeGreaterThan(0);
  expect(expected.has(absent.id), "provenance-free statement belongs to the API row set").toBe(
    true
  );
  const paths = apiGraphPaths(fixture.key, nodes, tuples, expected);
  const canonicalParents = new Set(apiNodes.map((node) => node.parent?.id));
  const erasureCandidate = apiNodes.find(
    (node) => expected.has(node.id) && canonicalParents.has(node.id)
  );
  expect(erasureCandidate, "Graph integrity API walk has a non-row-excluded parent").toBeDefined();
  const shaped = tuples.filter((tuple) => tuple.kind === "shaped");
  expect(shaped.length, "Graph integrity API walk records shaping provenance").toBeGreaterThan(0);
  expect(
    shaped.filter((tuple) => tuple.to.id === absent.id),
    "provenance-free statement has no recorded shaping tuple"
  ).toEqual([]);
  await source.record("gv07-api-oracle", {
    nodes: apiNodes,
    tuples,
    U: [...universe],
    E: [...expected],
    X: [...excluded].map(([id, reason]) => ({ id, reason })),
    exemptIds: [...exempt],
    placements: [...paths].map(([id, idPaths]) => ({
      id,
      parents: idPaths.map((path) => path.at(-2) ?? null),
      paths: idPaths,
    })),
    erasureCandidate: erasureCandidate?.id,
    inventionTarget: absent.id,
    serverPages: walk.map(({ cursor, comments_before, remaining }) => ({
      cursor,
      comments_before,
      remaining,
    })),
  });
  const rendererNodes = apiNodes
    .filter((node) => expected.has(node.id))
    .map((node) => ({ id: node.id, block: node.block_id, slug: node.document?.slug }));
  assertUniqueRendererIds(rendererNodes);
  const canonicalByRenderer = new Map(rendererNodes.map((node) => [rendererNodeId(node), node.id]));
  const absentNode = rendererNodes.find((node) => node.id === absent.id);
  if (absentNode === undefined)
    throw new Error("provenance-free statement has no API row metadata");
  await openView(page, fixture, "graph");
  const paging = await loadOutlinePages(page, source, fixture.key, "graph", walk);
  await source.record("gv07-loaded-pages", paging);
  for (const node of rendererNodes) {
    await expect(
      nodeRow(page, node).first(),
      `GV-07 membership: Graph retains canonical node ${node.id}`
    ).toBeVisible();
  }

  const placements = await settledValue("Graph's complete flattened topology", () =>
    drawnRowPlacements(page)
  );
  await source.record("gv07-drawn-placements", placements);
  const canonicalId = (rendererId: string): string => {
    const id = canonicalByRenderer.get(rendererId);
    if (id === undefined) {
      throw new Error(`GV-07 placement: drawn row ${rendererId} has no API-admitted identity`);
    }
    return id;
  };
  const actualPaths = new Map<string, string[][]>();
  for (const placement of placements) {
    const id = canonicalId(placement.id);
    const held = actualPaths.get(id) ?? [];
    held.push(placement.path.map(canonicalId));
    actualPaths.set(id, held);
  }
  for (const [id, expectedPaths] of paths) {
    expect(
      (actualPaths.get(id) ?? []).map((path) => JSON.stringify(path)).sort(),
      `GV-07 placement: ${id} keeps every API-derived parent path and repeated placement`
    ).toEqual(expectedPaths.map((path) => JSON.stringify(path)).sort());
  }

  // Graph draws shaping links in DecisionCard, not in Spec's because packets. Card ask links
  // and authored body links have other meanings and are not shaping relationships.
  const links = await settledValue("Graph's drawn shaping relationships", () =>
    root(page)
      .locator("[data-decision-statements] a")
      .evaluateAll((anchors) =>
        anchors.map((anchor) => ({
          from: anchor.closest("[data-node-row]")?.getAttribute("data-node-id") ?? null,
          href: anchor.getAttribute("href"),
        }))
      )
  );
  const origin = new URL(page.url()).origin;
  const provenance = links.map((link) => ({
    ...link,
    source: link.from === null ? undefined : canonicalByRenderer.get(link.from),
    targets: graphHrefNodes(link.href, origin, fixture.key, apiNodes),
  }));
  await source.record("gv07-drawn-provenance", provenance);
  // A persistent link yields a stable nonzero count. Compare that count without waiting for zero.
  const absentLinks = nodeRow(page, absentNode).locator("[data-decision-statements] a");
  const absentLinkCount = await settledValue(
    "Graph's shaping links on the provenance-free statement",
    () => absentLinks.count()
  );
  expect(
    absentLinkCount,
    "GV-07 provenance: Graph draws no shaping link on the provenance-free statement"
  ).toBe(0);
  expect(provenance.length, "GV-07 provenance: Graph draws recorded shaping links").toBeGreaterThan(
    0
  );
  for (const link of provenance) {
    expect(
      link.source,
      `GV-07 provenance: ${link.href} has an API-admitted owning row`
    ).toBeDefined();
    expect(
      link.targets.map((node) => node.id),
      `GV-07 provenance: ${link.href} resolves to one canonical API target`
    ).toHaveLength(1);
    const target = link.targets[0];
    expect(
      shaped.some(
        (tuple) =>
          tuple.from.id === link.source &&
          tuple.from.kind === nodes.get(link.source ?? "")?.kind &&
          tuple.to.id === target?.id &&
          tuple.to.kind === target?.kind
      ),
      `GV-07 provenance: ${link.source} -> ${target?.id} is a recorded shaped tuple`
    ).toBe(true);
  }
};

export const gv08: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const admitted = fixture.asks[0];
  if (admitted === undefined) throw new Error("exclusion control fixture has no admitted row");
  for (const view of ["conversation", "graph"] as const) {
    await openView(page, fixture, view);
    await expect(row(page, admitted.id), `${view} draws admitted outline rows`).toHaveCount(1);
    await expect(
      row(page, fixture.resource.id),
      `${view} never draws a document artifact as an outline row`
    ).toHaveCount(0);
    await expect(
      rows(page).and(page.locator('[data-node-type="artifact"], [data-node-origin="daemon-root"]')),
      `${view} excludes artifacts and daemon-rooted messages`
    ).toHaveCount(0);
  }
};

export const graphCases: readonly ScenarioCase[] = [
  { id: "GV-01", run: gv01, base: "pending capability row 1" },
  { id: "GV-02", run: gv02, base: "fails on shared reply written through Graph" },
  { id: "GV-03", run: gv03, base: "fails on results and plan tasks drawn in Graph" },
  { id: "GV-04", run: gv04, base: "fails on Graph parents, multi-parent checks, paging and folds" },
  { id: "GV-05", run: gv05, base: "fails on Graph zoom breadcrumbs and direct node links" },
  {
    id: "GV-06",
    run: gv06,
    base: "fails on Graph drawing statement with read-only structural controls",
  },
  {
    id: "GV-07",
    run: gv07,
    base: "missing Graph view precondition; no Graph integrity assertion is reached",
  },
  {
    id: "GV-08",
    run: gv08,
    base: "fails on Graph drawing admitted rows while excluding artifacts",
  },
];
