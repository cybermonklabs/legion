import { expect } from "@playwright/test";
import {
  canonicalFixture,
  openView,
  parentOf,
  press,
  recordInput,
  requireCapability,
  root,
  row,
  rows,
  wholeText,
  words,
} from "./page";
import type { Scenario, ScenarioCase } from "./scenario-types";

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

export const gv07: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const absent = fixture.statements[1];
  if (absent === undefined)
    throw new Error("Graph integrity fixture has no provenance-free statement");
  await openView(page, fixture, "graph");
  for (const node of [
    ...fixture.statements,
    ...fixture.decisions,
    ...fixture.asks,
    ...fixture.comments,
    ...fixture.checks,
    ...(fixture.plan?.tasks.slice(0, 5) ?? []),
  ]) {
    await expect(
      row(page, node.id).first(),
      `Graph retains canonical node ${node.id}`
    ).toBeVisible();
  }
  await expect(
    row(page, absent.id).locator("[data-spec-because] a, [data-decision-card]"),
    "Graph invents no provenance for a provenance-free statement"
  ).toHaveCount(0);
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
    base: "fails on retaining all canonical nodes without invented provenance",
  },
  {
    id: "GV-08",
    run: gv08,
    base: "fails on Graph drawing admitted rows while excluding artifacts",
  },
];
