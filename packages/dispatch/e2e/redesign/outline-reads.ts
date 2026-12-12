import { expect, type Page, type Request, type Route } from "@playwright/test";
import { decodeOutlineResponse } from "../../web/src/features/issue-page/outline/outline-source";
import {
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  GRAPH_WORDS,
} from "../../web/src/features/issue-page/page-words";
import { DWELL_MS } from "../../web/src/features/shell/useDwell";
import { watchStoredPuts } from "../keyed-writes";
import { settledValue } from "../settled";
import {
  canonicalFixture,
  drawnIds,
  holdRequest,
  keepPlaces,
  legacyBaseRenderer,
  onScreen,
  openView,
  outlinePattern,
  parentOf,
  press,
  readOutline,
  readOutlineWalk,
  readOutlineWindows,
  recordInput,
  requireCapability,
  root,
  row,
  rowPlaces,
  rows,
  viewPath,
  watchRequests,
  wholeText,
  words,
} from "./page";
import type {
  OutlineNode,
  OutlineRead,
  Scenario,
  ScenarioCase,
  ScenarioFixture,
  ScenarioSource,
  View,
} from "./scenario-types";

const FILTERS = ["spec", "verification", "decisions", "plan"] as const;
const FILTER_KINDS: Readonly<Record<(typeof FILTERS)[number], readonly string[]>> = {
  spec: ["requirement", "criterion"],
  verification: ["check"],
  decisions: ["ask", "decision"],
  plan: ["plan_task"],
};
const NO_ROW: Readonly<Record<string, true>> = {
  artifact: true,
  interaction: true,
  lens_kind: true,
  person: true,
  plan_role: true,
  session: true,
};

function members(answer: OutlineRead) {
  return answer.nodes.filter(
    (node) => node.role !== "context" && !node.memo && !NO_ROW[node.supertag]
  );
}

function nextPage(page: Page) {
  return root(page)
    .getByRole("button", { name: /(?:next 50|50 more).*?(?:left|remain)/i })
    .first();
}

function readLog(page: Page, key: string) {
  return watchRequests(
    page,
    (request, url) => request.method() === "GET" && outlinePattern(key).test(url.href)
  );
}

export const or01: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  for (const view of ["conversation", "graph"] as const) {
    const answer = await readOutline(source, fixture.key, view);
    expect(answer.nodes.length).toBeGreaterThan(0);
    await openView(page, fixture, view);
    await recordInput(page, source);
    const ordered = await drawnIds(page);
    let previous = -1;
    for (const node of members(answer)) {
      const packet = row(page, node.id).first();
      await expect(packet).toHaveAttribute("data-node-type", node.supertag);
      await expect(packet).toHaveAttribute("data-node-state", node.state);
      await expect(packet).toHaveAttribute("data-node-visibility", node.visibility);
      const expected = canonical.members.find((item) => item.id === node.id);
      if (expected === undefined) {
        throw new Error(`canonical fixture has no independent displayed words for ${node.id}`);
      }
      await wholeText(words(packet), expected.words);
      if (node.supertag !== "issue") {
        for (const author of node.author) {
          await expect(packet.locator("[data-node-author]")).toContainText(
            expected.author ?? author.id
          );
        }
      }
      if (node.made_at !== null) {
        await expect(packet.locator("time").first()).toHaveAttribute("datetime", node.made_at);
      }
      for (const key of [
        "run",
        "surface",
        "when",
        "size",
        "title",
        "standard",
        "measurement",
        "taken_where",
        "early_warning",
        "prevention",
        "uncertainty_reason",
      ]) {
        const value = node.attributes[key];
        if (typeof value === "string" && value !== "") {
          const displayed = value.replaceAll("_", " ").replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
          await expect(packet, `${node.id} draws canonical ${key}`).toContainText(
            new RegExp(displayed, "i")
          );
        }
      }
      const position = ordered.indexOf(node.id);
      expect(position, `${node.id} retains server order`).toBeGreaterThan(previous);
      previous = position;
      if (!["check", "plan_task"].includes(node.supertag)) {
        await expect
          .poll(() => parentOf(page, node.id))
          .toBe(node.parent?.id === fixture.key ? null : (node.parent?.id ?? null));
      }
      for (const tuple of answer.tuples.filter(
        (item) =>
          item.from.id === node.id &&
          ["serves", "needs", "shaped", "constrained_by", "prevented_by", "triggered_by"].includes(
            item.kind
          )
      )) {
        await expect(packet.locator(`[data-to=${JSON.stringify(tuple.to.id)}]`)).not.toHaveCount(0);
      }
    }
    await source.record(`canonical-facts-${view}`, answer);
  }
};

export const or02: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const placements = [...fixture.checks, ...canonical.childChecks, ...canonical.childTasks];
  expect(placements.some((node) => node.serves.length > 1)).toBe(true);
  await openView(page, fixture, "graph");
  for (const node of placements) {
    const parents = [...new Set(node.serves)];
    await expect(row(page, node.id)).toHaveCount(parents.length);
    for (const parent of parents) {
      await expect(
        row(page, node.id).filter({
          has: page.locator(`[data-node-parent-line] [data-to=${JSON.stringify(parent)}]`),
        })
      ).toHaveCount(1);
    }
    const first = row(page, node.id).first();
    await first.focus();
    await page.keyboard.press("ArrowLeft");
    for (let index = 0; index < parents.length; index += 1) {
      await expect(row(page, node.id).nth(index)).toHaveAttribute("aria-expanded", "false");
    }
    await page.keyboard.press("ArrowRight");
  }
  for (const child of canonical.childChecks) {
    await expect(
      root(page)
        .locator(`[data-child-row=${JSON.stringify(child.issue)}]`)
        .locator(`[data-node-id=${JSON.stringify(child.id)}]`)
    ).toHaveCount(0);
  }
};

export const or03: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const produced = fixture.produced;
  if (produced === undefined)
    throw new Error("native capture must contain X and exchanges A and B");
  expect(fixture.mode).toBe("node");
  expect(produced.node.words).toContain(produced.b);
  const canonical = canonicalFixture(fixture);
  const y = canonical.members.find((node) => node.variant === "case-y");
  if (y === undefined)
    throw new Error("native capture must independently identify producer-less Y");
  for (const view of ["conversation", "graph"] as const) {
    const answer = await readOutline(source, fixture.key, view);
    expect(answer.nodes.find((node) => node.id === produced.node.id)?.parent?.id).toBe(produced.a);
    await openView(page, fixture, view);
    await expect(row(page, produced.node.id)).toHaveCount(1);
    await expect.poll(() => parentOf(page, produced.node.id)).toBe(produced.a);
    if (view === "graph") {
      expect(answer.nodes.find((node) => node.id === y.id)?.parent?.id).toBe(fixture.key);
      await expect.poll(() => parentOf(page, y.id)).toBe(null);
    } else await expect(row(page, y.id)).toHaveCount(0);
  }
};

export const or04: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const roles = canonicalFixture(fixture).members.filter((node) => node.kind === "plan_role");
  expect(roles.length, "capture includes no-row plan-role data").toBeGreaterThan(0);
  await openView(page, fixture, "plan");
  for (const role of roles) {
    await expect(row(page, role.id)).toHaveCount(0);
    await expect(
      root(page).locator("[data-plan-step]").filter({ hasText: role.words })
    ).not.toHaveCount(0);
  }
};

// Wire artifacts use supertag "document"; both names describe data, not rows.
const GRAPH_DATA_ONLY_KINDS: Readonly<Record<string, string>> = {
  artifact: "artifact metadata has no outline row",
  document: "artifact metadata has wire supertag document and no outline row",
  lens_kind: "lens-kind catalogue data has no outline row",
  person: "author context has no outline row",
  plan_role: "plan-role data has no outline row",
  session: "agent-session context has no outline row",
};

// Captures use both "block" and "finding" for lens_block supertags.
// Criterion is recognized by outline-source.ts and still awaits its native capture.
const GRAPH_ROW_KINDS: Readonly<Record<string, true>> = {
  ask: true,
  block: true,
  callout: true,
  check: true,
  comment: true,
  constraint: true,
  criterion: true,
  decision: true,
  finding: true,
  issue: true,
  lens: true,
  lens_block: true,
  message: true,
  plan_task: true,
  reading: true,
  requirement: true,
  result: true,
  risk: true,
};

export function graphMembership(fixture: ScenarioFixture, nodes: readonly OutlineNode[]) {
  const canonical = fixture.canonical;
  const universe = new Set(nodes.map((node) => node.id));
  const directChildren = new Set(
    canonical === undefined
      ? fixture.plan === undefined
        ? []
        : [fixture.plan.descendant.issue]
      : canonical.members.filter((node) => node.kind === "issue").map((node) => node.id)
  );
  const knownExcluded = new Map([
    [fixture.key, "owner issue has no outline row"],
    [fixture.anchored.id, "comment on text is hosted in the margin"],
  ]);
  const surfaces = new Set([fixture.anchored.id]);
  if (canonical !== undefined) {
    knownExcluded.set(canonical.memo.id, "fixture memo is hosted on the memo surface");
    surfaces.add(canonical.memo.id);
  }
  const margin = fixture.margin;
  if (margin !== undefined) {
    const threads = [
      margin.deep,
      ...margin.records,
      ...Object.values(margin.views),
      margin.agent,
      margin.suggestion,
    ];
    const marginNodes = [
      ...threads.flatMap((thread) => [thread.root, ...thread.replies]),
      margin.reply.root,
      margin.reply.quoted,
      margin.message.reply,
    ];
    for (const node of marginNodes) {
      knownExcluded.set(node.id, "margin-thread root or reply has no outline row");
      surfaces.add(node.id);
    }
  }
  for (const node of canonical?.members ?? []) {
    if (node.variant === "restating-block") {
      knownExcluded.set(node.id, "decision restates an answered ask");
    }
  }
  if (fixture.decisionNodes !== undefined) {
    knownExcluded.set(fixture.decisionNodes.restating.id, "decision restates an answered ask");
  }
  const childrenByParent = new Map<string, Set<string>>();
  for (const node of nodes) {
    if (node.memo === true) {
      knownExcluded.set(node.id, "wire-marked memo is hosted on the memo surface");
      surfaces.add(node.id);
    }
    if (node.parent !== null) {
      const children = childrenByParent.get(node.parent.id) ?? new Set<string>();
      children.add(node.id);
      childrenByParent.set(node.parent.id, children);
    }
  }
  const exempt = new Set<string>();
  // Set iteration visits added descendants even when their pages precede their parents.
  for (const parent of surfaces) {
    for (const id of childrenByParent.get(parent) ?? []) {
      surfaces.add(id);
      exempt.add(id);
      if (!knownExcluded.has(id)) {
        knownExcluded.set(id, `parent closure reaches a memo or margin thread via ${parent}`);
      }
    }
  }
  const excluded = new Map<string, string>();
  for (const node of nodes) {
    const kind = node.supertag || node.kind;
    if (
      (node.kind === "issue" || kind === "issue") &&
      node.id !== fixture.key &&
      !directChildren.has(node.id)
    ) {
      throw new Error(
        `unclassified outline node ${node.id}: supertag=${node.supertag}, kind=${node.kind}; ` +
          "issue is neither the owner nor a seeded direct child"
      );
    }
    const reason =
      knownExcluded.get(node.id) ??
      (Object.hasOwn(GRAPH_DATA_ONLY_KINDS, kind) ? GRAPH_DATA_ONLY_KINDS[kind] : undefined);
    if (reason !== undefined) {
      excluded.set(node.id, reason);
    } else if (!Object.hasOwn(GRAPH_ROW_KINDS, kind)) {
      throw new Error(
        `unclassified outline node ${node.id}: supertag=${node.supertag}, kind=${node.kind}`
      );
    }
  }
  const expected = new Set([...universe].filter((id) => !excluded.has(id)));
  return { universe, expected, excluded, exempt };
}

/** Load the browser's canonical continuations and local pages against the independent walk. */
export async function loadOutlinePages(
  page: Page,
  source: ScenarioSource,
  key: string,
  view: View,
  walk: readonly OutlineRead[]
) {
  const pattern = outlinePattern(key);
  const scope =
    view === "conversation"
      ? root(page).locator("[data-issue-body]")
      : root(page).locator(`[data-${view}-body]`).locator("..");
  const canonicalMore =
    view === "graph"
      ? root(page).locator("[data-graph-next-page]")
      : scope.getByRole("button", { name: /^Show more(?: · [\d,]+ left)?$/ });
  const older = scope.getByRole("button", {
    exact: true,
    name: CONTROL_LABELS.canonical_load_older,
  });
  const cursors: string[] = [];
  const windows: string[] = [];
  let currentWindow: string | null = null;
  for (const [index, answer] of walk.entries()) {
    if (answer.cursor === null && answer.comments_before === null) break;
    const olderWindow = answer.cursor === null;
    const more =
      view === "graph"
        ? canonicalMore
        : scope.getByRole("button", {
            exact: true,
            name:
              answer.remaining === null
                ? CONTROL_LABELS.show_more
                : `${CONTROL_LABELS.show_more} · ${answer.remaining} ${CONTROL_LABELS.show_more_left}`,
          });
    const control = olderWindow ? older : more;
    if (olderWindow) {
      await expect(
        canonicalMore,
        `${view} drains a window before loading older comments`
      ).toHaveCount(0);
    } else if (view === "graph") {
      await expect(control).toHaveText(
        answer.remaining === null
          ? GRAPH_WORDS.more
          : `${GRAPH_WORDS.more} · ${answer.remaining.toLocaleString()} ${GRAPH_WORDS.left}`
      );
    }
    await expect(control, `${view} offers canonical page ${index + 2}`).toBeVisible();
    await expect(control).toBeEnabled();
    const answered = page.waitForResponse((response) => {
      const url = new URL(response.url());
      return (
        response.request().method() === "GET" &&
        pattern.test(url.href) &&
        url.searchParams.get("view") === view &&
        (olderWindow
          ? url.searchParams.has("comments_before") && !url.searchParams.has("cursor")
          : url.searchParams.has("cursor"))
      );
    });
    await press(source, control);
    const response = await answered;
    expect(response.ok(), `${view} canonical page ${index + 2} succeeds`).toBe(true);
    expect(await response.finished()).toBeNull();
    const query = new URL(response.url()).searchParams;
    const cursor = query.get("cursor");
    const commentsBefore = query.get("comments_before");
    expect(query.get("frame"), `${view} canonical paging requests the browser's frame`).toBe("1");
    expect(cursor, `${view} requests the independent continuation cursor`).toBe(answer.cursor);
    expect(commentsBefore, `${view} requests the independent comment window`).toBe(
      olderWindow ? answer.comments_before : currentWindow
    );
    if (olderWindow) {
      if (commentsBefore === null) throw new Error(`${view} older window has no comments_before`);
      expect(windows, `${view} older-comment windows make progress`).not.toContain(commentsBefore);
      windows.push(commentsBefore);
      currentWindow = commentsBefore;
    } else {
      if (cursor === null) throw new Error(`${view} later page has no cursor`);
      expect(cursors, `${view} canonical pages advance their cursors`).not.toContain(cursor);
      expect(commentsBefore, `${view} cursor stays in its comment window`).toBe(currentWindow);
      cursors.push(cursor);
    }
    await settledValue(`${view} canonical page ${index + 2} rows`, () => drawnIds(page));
  }
  await expect(canonicalMore, `${view} has loaded every canonical page`).toHaveCount(0);
  await expect(older, `${view} has loaded every older-comment window`).toHaveCount(0);
  const localMore = root(page)
    .locator("[data-graph-more], [data-verification-more-checks], [data-verification-earlier]")
    .or(
      root(page)
        .locator("[data-decisions-part]")
        .getByRole("button", { name: /^Show the next 20 · [\d,]+ left$/ })
    );
  let localPagesLoaded = 0;
  for (;;) {
    const before = await settledValue(`${view} local paging state`, async () => ({
      controls: await localMore.count(),
      rows: await rows(page).count(),
    }));
    if (before.controls === 0) break;
    await press(source, localMore.first());
    await expect
      .poll(() => rows(page).count(), { message: `${view} local paging adds rows` })
      .toBeGreaterThan(before.rows);
    localPagesLoaded += 1;
  }
  return {
    canonicalPagesLoaded: cursors.length + windows.length + 1,
    cursors,
    commentWindowsLoaded: windows.length + 1,
    commentsBefore: windows,
    localPagesLoaded,
  };
}

export const or05: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const earlierWalks: { view: View; pages: OutlineRead[] }[] = [];
  for (const view of ["conversation", "spec", "verification", "decisions"] as const) {
    earlierWalks.push({ view, pages: await readOutlineWindows(source, fixture.key, view) });
  }
  const { universe, expected, excluded, exempt } = graphMembership(
    fixture,
    earlierWalks.flatMap(({ pages }) => pages.flatMap((answer) => answer.nodes))
  );
  const witnesses = {
    readings: canonical.readings.map((node) => node.id),
    childChecks: canonical.childChecks.map((check) => ({
      id: check.id,
      results: check.results.map((result) => result.id),
    })),
    callout: canonical.callout.id,
    daemonMessage: canonical.daemonMessage.id,
  };
  await source.record("graph-membership-oracle", {
    U: [...universe],
    E: [...expected],
    X: [...excluded].map(([id, reason]) => ({ id, reason })),
    exemptIds: [...exempt],
    witnesses,
  });
  expect(expected.size).toBeGreaterThan(0);
  expect(witnesses.readings.length, "native manifest names at least one reading").toBeGreaterThan(
    0
  );
  expect(
    witnesses.childChecks.length,
    "native manifest names at least one child check"
  ).toBeGreaterThan(0);
  expect(
    witnesses.childChecks.flatMap((check) => check.results).length,
    "native manifest names at least one child-check result"
  ).toBeGreaterThan(0);
  for (const id of [
    ...witnesses.readings,
    ...witnesses.childChecks.flatMap((check) => [check.id, ...check.results]),
    witnesses.callout,
    witnesses.daemonMessage,
  ]) {
    expect(expected.has(id), `required witness ${id} belongs to E`).toBe(true);
  }
  for (const { view, pages: walk } of earlierWalks) {
    await openView(page, fixture, view);
    const paging = await loadOutlinePages(page, source, fixture.key, view, walk);
    const dom = new Set(
      (await settledValue(`${view} fully loaded row identities`, () => drawnIds(page))).filter(
        (id): id is string => id !== null
      )
    );
    await source.record(`graph-earlier-${view}`, {
      drawnIds: [...dom],
      serverPagesWalked: walk.length,
      serverPages: walk.map(({ cursor, comments_before, remaining }) => ({
        cursor,
        comments_before,
        remaining,
      })),
      ...paging,
    });
    expect(
      [...dom].filter((id) => !expected.has(id) && id !== fixture.key),
      `${view} draws only expected rows or the owner`
    ).toEqual([]);
  }
  const graphWalk = await readOutlineWindows(source, fixture.key, "graph");
  const graphIds = new Set(graphWalk.flatMap((answer) => answer.nodes.map((node) => node.id)));
  await source.record("graph-retained-server", {
    ids: [...graphIds],
    serverPagesWalked: graphWalk.length,
    serverPages: graphWalk.map(({ cursor, comments_before, remaining }) => ({
      cursor,
      comments_before,
      remaining,
    })),
  });
  expect(
    [...expected].filter((id) => !graphIds.has(id)),
    "Graph's server walk retains every expected row"
  ).toEqual([]);
  expect(
    [...exempt].filter((id) => !graphIds.has(id)),
    "Graph's server walk retains every surface-hosted node"
  ).toEqual([]);
  await openView(page, fixture, "graph");
  const paging = await loadOutlinePages(page, source, fixture.key, "graph", graphWalk);
  await source.record("graph-retained-pages", paging);
  await expect
    .poll(
      async () => {
        const drawn = new Set(await drawnIds(page));
        return [...expected].filter((id) => !drawn.has(id));
      },
      { message: "Graph's loaded rows retain every expected identity outside the hosted surfaces" }
    )
    .toEqual([]);
};

export const or06: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  await openView(page, fixture, "conversation");
  for (const node of [
    canonical.memo,
    fixture.anchored,
    canonical.daemonMessage,
    ...canonical.members.filter((node) => node.variant === "restating-block"),
  ]) {
    await expect(row(page, node.id)).toHaveCount(0);
  }
  await expect(page.locator("[data-memo-surface]")).toHaveAttribute(
    "data-memo-node-id",
    canonical.memo.id
  );
  await openView(page, fixture, "graph");
  await expect(row(page, canonical.daemonMessage.id)).toHaveCount(1);
  await expect(row(page, canonical.memo.id)).toHaveCount(0);
  await expect(row(page, fixture.anchored.id)).toHaveCount(0);
};

export const or07: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const children = canonicalFixture(fixture).members.filter((node) => node.kind === "issue");
  expect(children.length).toBeGreaterThan(0);
  await openView(page, fixture, "graph");
  for (const child of children) {
    await expect(row(page, child.id)).toHaveCount(1);
    await expect(row(page, child.id).locator("[data-node-author]")).toHaveCount(0);
    await expect(row(page, child.id)).not.toContainText("Author unknown");
  }
  await expect(root(page)).not.toContainText("Sources disagree");
};

/** Each cold filter owns its counts and memo before Contents has ever mounted. */
export async function coldFilterFrames(
  page: Page,
  source: ScenarioSource,
  fixture: ScenarioFixture,
  observe?: (cold: Page, view: View, answer: OutlineRead) => Promise<void>
): Promise<void> {
  const spec = await readOutline(source, fixture.key, "spec", { frame: "1" });
  expect(spec.counts).toBeDefined();
  const served = FILTERS.filter((view) => view !== "plan" || spec.counts?.plan != null);
  const browser = page.context().browser();
  if (browser === null) throw new Error("cold-filter proof requires an isolated browser context");
  for (const view of served) {
    const context = await browser.newContext({
      baseURL: new URL(page.url()).origin,
      viewport: { width: 390, height: 844 },
      hasTouch: true,
      isMobile: true,
      storageState: { cookies: await page.context().cookies(), origins: [] },
    });
    try {
      const cold = await context.newPage();
      const reads = readLog(cold, fixture.key);
      await openView(cold, fixture, view);
      const first =
        view === "spec" ? spec : await readOutline(source, fixture.key, view, { frame: "1" });
      const walk = await readOutlineWalk(source, fixture.key, view);
      const kinds = FILTER_KINDS[view];
      const independent = new Set(
        walk
          .flatMap((answer) => answer.nodes)
          .filter((node) => node.role === "query" && kinds.includes(node.supertag) && !node.memo)
          .map((node) => node.id)
      ).size;
      expect(first.counts?.[view]).toBe(independent);
      if (fixture.outlineTotals && view !== "plan") {
        expect(first.counts?.[view]).toBe(fixture.outlineTotals[view]);
      }
      await expect(cold.locator(`[data-filter-count=${JSON.stringify(view)}]`)).toHaveText(
        String(independent)
      );
      await expect(cold.getByTestId("issue-outline-sheet")).toHaveCount(0);
      expect(reads).toHaveLength(1);
      expect(new URL(reads[0]?.url() ?? "http://invalid").searchParams.get("frame")).toBe("1");
      expect(reads.map((request) => new URL(request.url()).searchParams.get("view"))).toEqual([
        view,
      ]);
      if (spec.counts?.plan == null) {
        await expect(root(cold).getByRole("button", { name: /^Plan(?: |$)/ })).toHaveCount(0);
        await expect(cold.locator('[data-filter-count="plan"]')).toHaveText(/unavailable/i);
      }
      if (observe) await observe(cold, view, first);
      await source.record(`cold-${view}-frame`, {
        requests: reads.map((request) => request.url()),
        first,
      });
    } finally {
      await context.close();
    }
  }
}

export const or08: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("outline");
  await page.goto(viewPath(fixture.key, "spec"));
  const pageCounts = async (cold: Page, view: View, first: OutlineRead) => {
    const before = await cold.locator(`[data-filter-count=${JSON.stringify(view)}]`).innerText();
    const control = nextPage(cold);
    await expect(
      control,
      "the controlled filter exposes more than fifty main-kind rows"
    ).toBeVisible();
    const coldSource: ScenarioSource = {
      ...source,
      surface: { width: 390, height: 844, hasTouch: true },
    };
    await press(coldSource, control);
    await expect(cold.locator(`[data-filter-count=${JSON.stringify(view)}]`)).toHaveText(before);
    await expect(cold.locator(`[data-filter-count=${JSON.stringify(view)}]`)).toHaveText(
      String(first.counts?.[view])
    );
  };
  await coldFilterFrames(page, source, fixture, pageCounts);
  await source.request("POST", `/api/v1/artifacts/${fixture.spec.id}/edits`, {
    ops: [
      {
        after: "end",
        op: "insert",
        markdown: "\n:::requirement{#after-write}\nZinnia changes the exact Spec total.\n:::\n",
      },
    ],
  });
  await coldFilterFrames(
    page,
    source,
    {
      ...fixture,
      outlineTotals: fixture.outlineTotals && { ...fixture.outlineTotals, spec: 66 },
    },
    pageCounts
  );
};

export const or09: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const tasks = canonicalFixture(fixture).childTasks;
  expect(tasks.length).toBeGreaterThan(1);
  expect(new Set(tasks.map((task) => task.block)).size).toBeLessThan(tasks.length);
  const answer = await readOutline(source, fixture.key, "plan");
  await openView(page, fixture, "plan");
  const expected = answer.nodes.filter((node) => tasks.some((task) => task.id === node.id));
  const ids = await drawnIds(page);
  expect(ids.filter((id) => expected.some((node) => node.id === id))).toEqual(
    expected.map((node) => node.id)
  );
  for (const task of tasks) await expect(row(page, task.id)).toContainText(task.issue);
};

export const or10: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("ordinary");
  const statement = fixture.statements[0];
  if (statement === undefined) throw new Error("historical fixture has no statement");
  const document = await source.request<{ versions: { number: number }[] }>(
    "GET",
    `/api/v1/artifacts/${fixture.spec.id}`
  );
  const version = document.versions.at(-1)?.number;
  if (version === undefined) throw new Error("historical fixture has no version");
  await source.request("POST", `/api/v1/artifacts/${fixture.spec.id}/edits`, {
    ops: [{ op: "replace", find: statement.words, with: "Zinnia current version words." }],
  });
  for (const view of ["spec", "verification", "decisions"] as const) {
    const answer = await readOutline(source, fixture.key, view, { v: String(version), frame: "1" });
    await page.goto(`${viewPath(fixture.key, view)}&v=${version}`);
    await expect(root(page).locator('[contenteditable="true"]')).toHaveCount(0);
    await expect(root(page)).not.toContainText("Zinnia current version words.");
    if (view === "spec") await wholeText(words(row(page, statement.id)), statement.words);
    await source.record(`historical-${view}`, answer);
  }
};

export const or11: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("ordinary");
  const reads = readLog(page, fixture.key);
  const extraNodeReads = watchRequests(
    page,
    (request, url) =>
      request.method() === "GET" && url.pathname.includes(`/issues/${fixture.key}/nodes/`)
  );
  const commentReads = watchRequests(
    page,
    (request, url) =>
      request.method() === "GET" && url.pathname.endsWith(`/issues/${fixture.key}/comments`)
  );
  for (const view of ["conversation", "graph", "spec", "verification", "decisions"] as const) {
    reads.length = 0;
    extraNodeReads.length = 0;
    commentReads.length = 0;
    await openView(page, fixture, view);
    await expect(rows(page).first()).toBeVisible();
    expect(reads).toHaveLength(1);
    expect(new URL(reads[0]?.url() ?? "http://invalid").searchParams.get("view")).toBe(view);
    expect(extraNodeReads, "held canonical nodes need no per-node reads").toHaveLength(0);
    expect(
      commentReads.length,
      "the newest comment page is not requested twice"
    ).toBeLessThanOrEqual(1);
  }
  for (const host of ["dashboard", "threads", "documents"]) {
    reads.length = 0;
    await page.goto(`/issues/${fixture.key}/${host}?issue_page=new`);
    await expect(root(page)).toBeVisible();
    expect(reads, `${host} owns no outline read`).toHaveLength(0);
  }
  for (const echo of [undefined, "spec"] as const) {
    const mismatch = async (route: Route) => {
      const response = await route.fetch();
      const answer = await response.json();
      if (echo === undefined) delete answer.view;
      else answer.view = echo;
      await route.fulfill({ response, json: answer });
    };
    await page.route(outlinePattern(fixture.key), mismatch);
    await openView(page, fixture, "graph");
    await expect(root(page).getByRole("button", { name: "Retry", exact: true })).toBeVisible();
    expect(reads.every((request) => new URL(request.url()).searchParams.has("view"))).toBe(true);
    await page.unroute(outlinePattern(fixture.key), mismatch);
  }
};

export const or12: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("paging");
  const branch = fixture.branch;
  if (branch === undefined) throw new Error("paging fixture has no wide branch");
  const reads = readLog(page, fixture.key);
  await openView(page, fixture, "conversation");
  await expect(nextPage(page)).toBeVisible();
  expect(reads.filter((request) => new URL(request.url()).searchParams.has("cursor"))).toHaveLength(
    0
  );
  const target = branch.children.at(-1);
  if (target === undefined) throw new Error("paging fixture has no unloaded target");
  await page.goto(`/issues/${fixture.key}/comments/${target.id}?issue_page=new`);
  await onScreen(page, row(page, target.id));
  for (const sibling of branch.children) await expect(row(page, sibling.id)).toHaveCount(1);
};

export const or13: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("paging");
  const branch = fixture.branch;
  if (branch === undefined) throw new Error("paging fixture has no wide branch");
  await openView(page, fixture, "conversation");
  for (let loaded = 50; loaded < branch.children.length; loaded += 50) {
    for (const child of branch.children.slice(0, loaded))
      await expect(row(page, child.id)).toHaveCount(1);
    const control = root(page).getByRole("button", {
      name: new RegExp(
        `(?:next 50|50 more).*${branch.children.length - loaded}.*(?:left|remain)`,
        "i"
      ),
    });
    await press(source, control);
    const first = branch.children[loaded];
    if (first === undefined) throw new Error("next child page has no first row");
    await onScreen(page, row(page, first.id));
  }
  const olderReads = watchRequests(
    page,
    (request, url) =>
      request.method() === "GET" &&
      (url.searchParams.has("comments_before") ||
        (url.pathname.endsWith("/comments") &&
          (url.searchParams.has("before") || url.searchParams.has("offset"))))
  );
  await press(
    source,
    root(page)
      .getByRole("button", { name: /older.*200/i })
      .first()
  );
  expect(olderReads).toHaveLength(1);
  if (source.surface.width === 390) {
    await press(source, root(page).getByRole("button", { name: "Outline", exact: true }));
  }
  const contents =
    source.surface.width === 390
      ? page.getByTestId("issue-outline-sheet")
      : page.getByTestId("issue-contents");
  const beforeFoot = olderReads.length;
  await press(source, contents.getByRole("button", { name: /older.*200/i }));
  await expect.poll(() => olderReads.length).toBe(beforeFoot + 1);
  const ids = await drawnIds(page);
  expect(new Set(ids).size).toBe(ids.length);
};

export const or14: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("paging");
  await openView(page, fixture, "conversation");
  await expect(nextPage(page)).toBeVisible();
  await expect(root(page).locator("[data-loaded-count]")).toContainText(/more may follow/i);
};

export const or15InitialReadFailed: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("ordinary");
  const canonical = await readOutline(source, fixture.key, "conversation");
  expect(
    canonical.nodes.length,
    "the failed browser read hides real nonempty rows"
  ).toBeGreaterThan(0);
  const pattern = outlinePattern(fixture.key);
  const failed = (route: Route) => route.abort("failed");
  const held = await holdRequest(page, pattern, "GET", failed);
  try {
    await openView(page, fixture, "conversation");
    await held.arrived;
    held.release();
    await expect(root(page).getByRole("button", { name: "Retry", exact: true })).toHaveCount(1);
    await expect(root(page)).not.toContainText(/0 (?:nodes|questions|decisions)/i);
    await expect(root(page)).not.toContainText(/no (?:nodes|questions|conversation)/i);
  } finally {
    await held.dispose();
  }
  await press(source, root(page).getByRole("button", { name: "Retry", exact: true }));
  await expect(row(page, fixture.asks[0]?.id ?? "")).toHaveCount(1);
};

export const or15LaterPageFailed: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("paging");
  await openView(page, fixture, "conversation");
  await expect(nextPage(page)).toBeVisible();
  // Visible paging confirms the initial page arrived; preserve its currently drawn identities.
  const before = await drawnIds(page);
  // The initial page is settled; capture its displayed remainder before holding the next request.
  const remainder = await nextPage(page).innerText();
  const pattern = outlinePattern(fixture.key, true);
  const failed = (route: Route) => route.abort("failed");
  let failedRead = true;
  const held = await holdRequest(page, pattern, "GET", async (route) => {
    if (failedRead) await failed(route);
    else await route.continue();
  });
  try {
    await press(source, nextPage(page));
    const request = await held.arrived;
    const url = new URL(request.url());
    const canonical = await source.request<OutlineRead>("GET", url.pathname + url.search);
    held.release();
    const retry = root(page).getByRole("button", { name: "Retry", exact: true });
    await expect(retry).toHaveCount(1);
    expect(await drawnIds(page)).toEqual(before);
    await expect(retry.locator("..")).toContainText(remainder.match(/\d+/g)?.at(-1) ?? remainder);
    failedRead = false;
    await press(source, retry);
    await expect(nextPage(page)).toBeVisible();
    const after = await drawnIds(page);
    expect(new Set(after).size).toBe(after.length);
    for (const id of before) expect(after).toContain(id);
    for (const node of members(canonical)) {
      await expect(row(page, node.id).first()).toHaveCount(1);
    }
  } finally {
    await held.dispose();
  }
};

async function laterPage(page: Page, source: ScenarioSource, success: boolean): Promise<void> {
  await requireCapability(page, source, 1);
  const fixture = await source.load("paging");
  await openView(page, fixture, "conversation");
  await nextPage(page).scrollIntoViewIfNeeded();
  const before = await rowPlaces(page);
  const held = await holdRequest(page, outlinePattern(fixture.key, true));
  try {
    await press(source, nextPage(page));
    const request = await held.arrived;
    expect(held.requests).toHaveLength(1);
    await keepPlaces(page, before);
    const answer = await source.request<OutlineRead>(
      "GET",
      new URL(request.url()).pathname + new URL(request.url()).search
    );
    held.release();
    if (success) {
      const added = members(answer).filter((node) => !before.some((item) => item.id === node.id));
      expect(added.length).toBeGreaterThan(0);
      for (const node of added) await expect(row(page, node.id).first()).toHaveCount(1);
      const ids = await drawnIds(page);
      const subset = ids.filter((id) => added.some((node) => node.id === id));
      expect(subset).toEqual(added.map((node) => node.id));
      await keepPlaces(page, before);
    }
  } finally {
    await held.dispose();
  }
}

export const or16LaterPagePending: Scenario = (page, source) => laterPage(page, source, false);
export const or13LaterPageSuccess: Scenario = (page, source) => laterPage(page, source, true);
export const or15: Scenario = or15LaterPageFailed;
export const or16: Scenario = async (page, source) => {
  await laterPage(page, source, true);
  const fixture = await source.load("paging");
  const branch = fixture.branch;
  if (branch === undefined) throw new Error("page-write fixture has no loaded branch");
  const before = await drawnIds(page);
  const reads = readLog(page, fixture.key);
  const target = row(page, branch.root);
  await target.focus();
  await press(source, target.getByRole("button", { name: "Reply", exact: true }));
  const draft = "Zinnia writes after loading a later page.";
  await root(page).getByRole("textbox").last().fill(draft);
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
    .toContain(draft);
  await expect(root(page)).toContainText(draft);
  await expect.poll(() => reads.length).toBeGreaterThan(0);
  expect(new URL(reads[0]?.url() ?? "http://invalid").searchParams.has("cursor")).toBe(false);
  await expect
    .poll(async () => (await drawnIds(page)).filter((id) => before.includes(id)))
    .toEqual(before);
  await expect(page).toHaveURL(/\/conversation(?:[?#]|$)/);
};

async function mark(source: ScenarioSource, key: string): Promise<number> {
  const state = await source.request<Record<string, { last_read_seq: number }>>(
    "GET",
    "/api/v1/me/state"
  );
  return state[key]?.last_read_seq ?? 0;
}

async function openDwellHost(page: Page, key: string, host: string): Promise<void> {
  await page.goto(`/issues/${key}/${host}?issue_page=new`);
  await expect
    .poll(async () => {
      // React Query delivers its answers on a zero-delay page timer, even with the dwell paused.
      await page.clock.runFor(1);
      return page.getByTestId("issue-column").isVisible();
    })
    .toBe(true);
}

async function dwellSetup(page: Page, source: ScenarioSource) {
  const fixture = await source.load("ordinary");
  await source.request("PUT", `/api/v1/me/issues/${fixture.key}/state`, { last_read_seq: 0 });
  const writes = watchRequests(
    page,
    (request, url) =>
      request.method() === "PUT" &&
      url.pathname === `/api/v1/me/issues/${fixture.key}/state` &&
      Object.hasOwn(request.postDataJSON() ?? {}, "last_read_seq")
  );
  await page.clock.install();
  await page.clock.pauseAt(Date.now() + 1_000);
  return { fixture, writes };
}

/** Only the positive Conversation cases require these successful browser reads. */
async function openReadDwellConversation(
  page: Page,
  source: ScenarioSource,
  fixture: ScenarioFixture
): Promise<void> {
  const issue = `/api/v1/issues/${fixture.key}`;
  const expected = [
    { path: `${issue}/asks`, query: "state=all" },
    { path: `${issue}/comments`, query: "" },
    { path: `${issue}/messages`, query: "" },
    { path: `${issue}/events`, query: "limit=1&order=desc" },
    ...(legacyBaseRenderer
      ? []
      : [
          {
            path: `/api/v2/issues/${fixture.key}/tree`,
            query: "view=conversation&frame=1",
          },
        ]),
  ].map((read) => ({ ...read, parameters: new URLSearchParams(read.query) }));
  const settlement: {
    reads?: { path: string; query: string; status: number }[];
    failure?: { error: unknown };
  } = {};
  const accepts = (request: Request, read: (typeof expected)[number]): boolean => {
    const url = new URL(request.url());
    return (
      request.method() === "GET" &&
      request.frame() === page.mainFrame() &&
      url.pathname === read.path &&
      url.searchParams.size === read.parameters.size &&
      [...read.parameters].every(([name, value]) => url.searchParams.get(name) === value)
    );
  };
  const failed = (request: Request): void => {
    if (!expected.some((read) => accepts(request, read))) return;
    settlement.failure = {
      error: new Error(
        `Conversation setup read failed: ${request.url()}: ${request.failure()?.errorText}`
      ),
    };
  };
  page.on("requestfailed", failed);
  // Page responses are the app's reads, not the fixture's APIRequestContext reads.
  void Promise.all(
    expected.map(async (read) => {
      const { path, query } = read;
      const response = await page.waitForResponse((answer) => accepts(answer.request(), read));
      expect(response.ok(), `${path}?${query} browser read succeeds`).toBe(true);
      expect(await response.finished(), `${path} browser body completes`).toBeNull();
      const body: unknown = await response.json();
      if (path.endsWith("/tree")) {
        const decoded = decodeOutlineResponse(
          body,
          {
            issue: fixture.key,
            view: "conversation",
            retry: () => {
              throw new Error("Conversation setup does not retry failed browser reads.");
            },
          },
          response.status()
        );
        expect(decoded.kind, `${path} echoes Conversation with a valid canonical body`).toBe(
          "loaded"
        );
      } else {
        // These unpaged client calls return arrays, not activity/thread pages.
        expect(Array.isArray(body), `${path} answers an unpaged array`).toBe(true);
        if (!Array.isArray(body)) throw new Error(`${path} did not answer an array`);
        if (path.endsWith("/events")) {
          expect(body[0]?.seq, "the browser head has a positive first seq").toBeGreaterThan(0);
        } else {
          const shape = path.endsWith("/messages")
            ? { message: { id: expect.any(String) } }
            : { id: expect.any(String) };
          for (const item of body) expect(item).toMatchObject(shape);
        }
      }
      return { path, query, status: response.status() };
    })
  ).then(
    (reads) => {
      settlement.reads = reads;
    },
    (error: unknown) => {
      settlement.failure = { error };
    }
  );
  try {
    await openDwellHost(page, fixture.key, "conversation");
    await expect
      .poll(
        async () => {
          // Keep delivering query answers while the dwell clock is paused.
          await page.clock.runFor(1);
          return settlement.reads !== undefined || settlement.failure !== undefined;
        },
        { message: "Conversation's actual browser reads finish" }
      )
      .toBe(true);
    if (settlement.failure !== undefined) throw settlement.failure.error;
  } finally {
    page.off("requestfailed", failed);
  }
  await expect
    .poll(
      async () => {
        await page.clock.runFor(1);
        return {
          body: await root(page).locator("[data-issue-body]").isVisible(),
          row: await rows(page).first().isVisible(),
          // expectOpeningLanded's predicate, with the timer pump it does not supply.
          opening: legacyBaseRenderer
            ? await page.evaluate(
                () => (document.activeElement?.closest("[data-node-row]") ?? null) !== null
              )
            : true,
        };
      },
      { message: "Conversation renders and the frozen base's natural opening lands" }
    )
    .toEqual({ body: true, row: true, opening: true });
  // Trusted input ends the base's continuing placement hold; it proves no read succeeded.
  // The current frontend has no natural Conversation autofocus, and none is imposed here.
  await recordInput(page, source);
  const places = await settledValue("Conversation's rendered row geometry", async () => {
    await page.clock.runFor(1);
    return rowPlaces(page);
  });
  await source.record("read-dwell-setup", { reads: settlement.reads, places });
  // None of these observations exposes the writer's private enabled effect. The PUT proves it.
}

async function showEndShare(page: Page, share: number): Promise<number> {
  return page.locator("[data-outline-end]").evaluate((element, fraction) => {
    let scroller: HTMLElement | null = element.parentElement;
    while (scroller !== null) {
      const style = getComputedStyle(scroller);
      if (
        /(auto|scroll|hidden|clip)/.test(style.overflowY) &&
        scroller.scrollHeight > scroller.clientHeight
      )
        break;
      scroller = scroller.parentElement;
    }
    const rect = element.getBoundingClientRect();
    const bottom =
      scroller === null
        ? innerHeight
        : Math.min(innerHeight, scroller.getBoundingClientRect().bottom);
    const offset = rect.top - (bottom - rect.height * fraction);
    if (scroller === null) window.scrollBy({ top: offset, behavior: "instant" });
    else scroller.scrollTop += offset;
    const next = element.getBoundingClientRect();
    const top = scroller === null ? 0 : Math.max(0, scroller.getBoundingClientRect().top);
    return Math.max(0, Math.min(next.bottom, bottom) - Math.max(next.top, top)) / next.height;
  }, share);
}

export const or17ReadDwellBoundary: Scenario = async (page, source) => {
  const { fixture, writes } = await dwellSetup(page, source);
  await openReadDwellConversation(page, source, fixture);
  const end = page.locator("[data-outline-end]");
  await expect(end).toHaveCount(1);
  // Give the real marker a measurable box; neither IntersectionObserver nor useDwell is replaced.
  await page.addStyleTag({
    content: "[data-outline-end] { height: 100px !important; margin-bottom: 200vh !important; }",
  });
  await rows(page)
    .first()
    .evaluate((element) => {
      (element as HTMLElement).style.minHeight = "200vh";
    });
  const share = await settledValue("the achieved below-threshold share", () =>
    showEndShare(page, 0.74)
  );
  expect(share).toBeGreaterThan(0);
  expect(share, "boundary setup is below the existing 0.75 rule").toBeLessThan(0.75);
  await page.clock.runFor(2 * DWELL_MS);
  expect(writes).toHaveLength(0);
  await showEndShare(page, 1);
  await expect(end).toBeInViewport({ ratio: 0.99 });
  await page.clock.runFor(DWELL_MS - 1);
  expect(writes).toHaveLength(0);
  await page.keyboard.press("ControlOrMeta+Home");
  await rows(page).first().focus();
  await expect(end).not.toBeInViewport();
  await page.clock.runFor(2 * DWELL_MS);
  expect(writes).toHaveLength(0);
  expect(await mark(source, fixture.key)).toBe(0);
};

export const or17ReadDwellSuccess: Scenario = async (page, source) => {
  const { fixture, writes } = await dwellSetup(page, source);
  const state = `**/api/v1/me/issues/${fixture.key}/state`;
  const held = await holdRequest(page, state, "PUT");
  try {
    // A PUT sends no `Idempotency-Key` (`goesUnderKey`): its key is the write store's own. The
    // watcher goes in after the hold, so it reads that key before the hold takes the request.
    const stored = await watchStoredPuts(page, state);
    await openReadDwellConversation(page, source, fixture);
    const end = page.locator("[data-outline-end]");
    await expect(end).toHaveCount(1);
    await end.scrollIntoViewIfNeeded();
    await expect(end).toBeInViewport({ ratio: 0.75 });
    await page.clock.runFor(DWELL_MS);
    await expect.poll(() => held.requests.length).toBe(1);
    const sent = await held.arrived;
    expect(writes).toHaveLength(1);
    const events = await source.request<{ seq: number }[]>(
      "GET",
      `/api/v1/issues/${fixture.key}/events?limit=1&order=desc`
    );
    const head = events[0]?.seq;
    expect(head).toBeGreaterThan(0);
    expect(sent.postDataJSON()).toEqual({ last_read_seq: head });
    expect(stored, "the read mark goes out once, under the write store's key").toEqual([
      { input: { last_read_seq: head }, key: expect.stringMatching(/\S/) },
    ]);
    held.release();
    await expect.poll(() => mark(source, fixture.key)).toBe(head);
    await page.keyboard.press("ControlOrMeta+Home");
    await end.scrollIntoViewIfNeeded();
    await page.clock.runFor(2 * DWELL_MS);
    expect(writes).toHaveLength(1);
  } finally {
    await held.dispose();
  }
};

export const or17MissingRead: Scenario = async (page, source) => {
  const { fixture, writes } = await dwellSetup(page, source);
  const path = new RegExp(`/api/v[12]/issues/${fixture.key}/(?:comments|tree)(?:\\?|$)`);
  const held = await holdRequest(page, path, "GET", (route) => route.abort("failed"));
  try {
    await openDwellHost(page, fixture.key, "conversation");
    await held.arrived;
    await page.keyboard.press("ControlOrMeta+End");
    await page.clock.runFor(2 * DWELL_MS);
    expect(writes).toHaveLength(0);
    held.release();
    await page.clock.runFor(2 * DWELL_MS);
    expect(writes).toHaveLength(0);
    expect(await mark(source, fixture.key)).toBe(0);
  } finally {
    await held.dispose();
  }
};

export const or17HostInventory: Scenario = async (page, source) => {
  const { fixture, writes } = await dwellSetup(page, source);
  for (const view of [
    "graph",
    "spec",
    "verification",
    "plan",
    "decisions",
    "documents",
    "threads",
  ]) {
    if (legacyBaseRenderer && (view === "graph" || view === "documents")) {
      await source.record(`read-mark-host-${view}`, {
        host: view,
        comparison: "no-base-surface",
        reason:
          view === "graph"
            ? "Frozen parseIssuePath and VIEW_SLOTS have no Graph; IssueOutlinePage renders NotFoundPage."
            : "Frozen parseIssuePath and VIEW_SLOTS have no Documents; /artifacts selects Conversation in issueAddress.",
      });
      continue;
    }
    await openDwellHost(page, fixture.key, view);
    let hostState: "rendered" | "read-failed" | undefined;
    await expect
      .poll(
        async () => {
          await page.clock.runFor(1);
          let rendered: boolean;
          if (view === "documents") {
            rendered = await root(page)
              .locator(
                `[data-documents-view] [data-document-row][data-document-id=${JSON.stringify(fixture.resource.id)}]`
              )
              .isVisible();
          } else if (view === "threads") {
            const list = root(page).locator("[data-thread-list]");
            if (await list.locator("[data-failed-read]").first().isVisible()) {
              hostState = "read-failed";
              return hostState;
            }
            rendered = await list.locator("ol").isVisible();
            for (const line of [
              EMPTY_STATE_LINES.threads,
              EMPTY_STATE_LINES.threads_waiting,
              EMPTY_STATE_LINES.threads_mine,
              EMPTY_STATE_LINES.threads_agents,
            ]) {
              if (rendered) break;
              rendered = await list.getByText(line, { exact: true }).isVisible();
            }
          } else if (view === "plan") {
            // CanonicalPlanSlot's failure can render before PlanViewBody mounts.
            const content = root(page).getByTestId("issue-column");
            if (await content.locator("[data-failed-read]").first().isVisible()) {
              hostState = "read-failed";
              return hostState;
            }
            rendered =
              (await content.locator("[data-plan-body] [data-plan-view]").first().isVisible()) ||
              (await content.locator("[data-plan-body] [data-plan-switch]").isVisible()) ||
              (await content.getByText(EMPTY_STATE_LINES.plan, { exact: true }).isVisible());
          } else {
            rendered = await root(page)
              .locator(`[data-${view}-body] [data-node-row]`)
              .first()
              .isVisible();
          }
          hostState = rendered ? "rendered" : undefined;
          return hostState;
        },
        { message: `${view} shows its own rendered content or failed-read line` }
      )
      .toBeDefined();
    await recordInput(page, source);
    await page.keyboard.press("ControlOrMeta+End");
    await page.clock.runFor(2 * DWELL_MS);
    expect(writes, `${view} sends no Conversation mark`).toHaveLength(0);
    await source.record(`read-mark-host-${view}-put`, {
      host: view,
      state: hostState,
      route: page.url(),
      puts: writes.length,
    });
    const marker = page.locator("[data-outline-end]");
    await expect(marker, `${view} has no Conversation marker`).toHaveCount(0);
    await source.record(`read-mark-host-${view}-marker`, {
      host: view,
      state: hostState,
      markers: await marker.count(),
    });
  }
  expect(await mark(source, fixture.key)).toBe(0);
};

export const or17: Scenario = or17ReadDwellSuccess;

export const outlineReadCases: readonly ScenarioCase[] = [
  { id: "OR-01", run: or01, base: "pending capability row 1" },
  { id: "OR-02", run: or02, base: "pending capability row 1" },
  { id: "OR-03", run: or03, base: "pending capability row 1" },
  { id: "OR-04", run: or04, base: "pending capability row 1" },
  { id: "OR-05", run: or05, base: "pending capability row 1" },
  { id: "OR-06", run: or06, base: "pending capability row 1" },
  { id: "OR-07", run: or07, base: "pending capability row 1" },
  { id: "OR-08", run: or08, base: "pending capability row 1" },
  { id: "OR-09", run: or09, base: "pending capability row 1" },
  { id: "OR-10", run: or10, base: "pending capability row 1" },
  { id: "OR-11", run: or11, base: "pending capability row 1" },
  { id: "OR-12", run: or12, base: "pending capability row 1" },
  { id: "OR-13", run: or13, base: "pending capability row 1" },
  {
    id: "OR-13",
    state: "outline/later-page-success",
    run: or13LaterPageSuccess,
    base: "pending capability row 1",
  },
  { id: "OR-14", run: or14, base: "pending capability row 1" },
  { id: "OR-15", run: or15, base: "pending capability row 1" },
  {
    id: "OR-15",
    state: "outline/initial-read-failed",
    run: or15InitialReadFailed,
    base: "pending capability row 1",
  },
  {
    id: "OR-15",
    state: "outline/later-page-failed",
    run: or15LaterPageFailed,
    base: "pending capability row 1",
  },
  { id: "OR-16", run: or16, base: "pending capability row 1" },
  {
    id: "OR-16",
    state: "outline/later-page-pending",
    run: or16LaterPagePending,
    base: "pending capability row 1",
  },
  { id: "OR-17", run: or17, base: "passes as retained dwell and keyed write" },
  {
    id: "OR-17",
    state: "outline/read-dwell-boundary",
    run: or17ReadDwellBoundary,
    base: "passes as retained dwell threshold and time",
  },
  {
    id: "OR-17",
    state: "outline/read-dwell-success",
    run: or17ReadDwellSuccess,
    base: "passes as retained dwell and keyed write",
  },
  {
    id: "OR-17",
    state: "outline/read-dwell-missing-read",
    run: or17MissingRead,
    base: "passes as retained required-read guard",
  },
  {
    id: "OR-17",
    state: "outline/read-mark-host-inventory",
    run: or17HostInventory,
    base: "retained filters and Threads; Graph and Documents have no-base-surface",
  },
];
