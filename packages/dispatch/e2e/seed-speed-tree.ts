/** Adds c-fast-tree's cross-project trees to dispatch-seed's database through a live harness.
 *  From packages/dispatch, with the harness exports applied:
 *  bun e2e/seed-speed-tree.ts --out /absolute/path/tree.json [--scale 1|10]
 *  Nothing resets the database or writes SQL. The manifest is written only after API readback. */
import { mkdir, writeFile } from "node:fs/promises";
import { dirname, isAbsolute } from "node:path";

import { type Json200, type Op, type Query, routeUrl } from "../web/src/api/paths";
import {
  acrossParams,
  readIssuesAcrossAddress,
} from "../web/src/features/issues-across/issues-across-address";
import { issueProject } from "../web/src/lib/issue-key";
import { baseUrl, createIssue, patchIssue, userHeaders } from "./api";

type IssueListV2Page = Json200<Op<"/api/v2/issues", "get">>;
type DeliveryRankAnswer = Json200<Op<"/api/v2/delivery-rank", "post">>;

/** Counts read from the server, not estimates derived from dispatch-seed's input. The subtree
 *  route excludes t0; treeIssues includes it. scale sizes only this API-written addition. */
export interface SpeedTreeManifest {
  readonly rootKey: string;
  readonly rootsTotal: number;
  readonly browserRootsTotal: number;
  readonly subtreeTotal: number;
  readonly treeIssues: number;
  readonly inheritedIssues: number;
  readonly projects: readonly string[];
  readonly maxDepth: 4;
  readonly scale: 1 | 10;
  readonly seedIssues: number;
  readonly totalIssues: number;
  readonly witnesses: {
    readonly roots: readonly string[];
    readonly subtree: readonly string[];
  };
}

const IN_FLIGHT = 8;
const PAGE = 100;

/** Each batch has at most eight requests out; answers retain their input order. */
async function batches<T>(count: number, send: (index: number) => Promise<T>): Promise<T[]> {
  const answers: T[] = [];
  for (let start = 0; start < count; start += IN_FLIGHT) {
    answers.push(
      ...(await Promise.all(
        Array.from({ length: Math.min(IN_FLIGHT, count - start) }, (_, at) => send(start + at))
      ))
    );
  }
  return answers;
}

function requireSeed(condition: unknown, message: string): asserts condition {
  if (!condition) throw new Error(`c-fast-tree seed: ${message}`);
}

async function listIssuesV2(
  query: Query<"/api/v2/issues", "get">,
  { login = "alice" }: { login?: string } = {}
): Promise<IssueListV2Page & { total: number }> {
  const path = routeUrl("/api/v2/issues", {}, query);
  const response = await fetch(new URL(path, baseUrl), { headers: await userHeaders(login) });
  requireSeed(response.status === 200, `${path} answered ${response.status()}`);
  const answer = (await response.json()) as IssueListV2Page;
  const { total } = answer;
  requireSeed(
    typeof total === "number" && Number.isSafeInteger(total) && total >= 0,
    `${path} has no total`
  );
  return { ...answer, total };
}

/** A fresh, non-owning reader's visible_projects contains only public projects. Intersect it
 *  with alice's read so every chosen project is public and readable by the measured reader. */
async function existingProjects(scale: 1 | 10) {
  const query = { limit: 1, offset: 0, sort: "rank" } as const;
  const initial = await listIssuesV2(query);
  const publicRead = await listIssuesV2(query, { login: "speed-tree-public-reader" });
  requireSeed(initial.total === 22_123 * scale, "start with the exact dispatch-seed issue count");
  requireSeed(Array.isArray(initial.visible_projects), "alice's page lacks visible_projects");
  requireSeed(initial.visible_projects.length === 24, "alice must see all 24 seed projects");
  requireSeed(Array.isArray(publicRead.visible_projects), "the public read lacks visible_projects");
  const publicKeys = new Set(publicRead.visible_projects);
  const projects = initial.visible_projects.filter((key) => publicKeys.has(key)).slice(0, 3);
  requireSeed(
    projects.length === 3,
    "the seed needs at least three public projects alice can read"
  );
  return { initial, projects };
}

/** Checks the actual global rank route, including each blocked_by explanation. A 404, an unread
 *  answer, a partial order or an own-rank answer is not a successful inherited-rank seed. */
async function inheritedCount(sources: ReadonlyMap<string, string>): Promise<number> {
  const keys = [...sources.keys()];
  const headers = { ...(await userHeaders()), "Content-Type": "application/json" };
  const counts = await batches(Math.ceil(keys.length / PAGE), async (at) => {
    const issues = keys.slice(at * PAGE, (at + 1) * PAGE);
    const response = await fetch(new URL("/api/v2/delivery-rank", baseUrl), {
      body: JSON.stringify({ issues }),
      cache: "no-store",
      headers,
      method: "POST",
    });
    requireSeed(response.status === 200, `rank read answered ${response.status}`);
    const answer = (await response.json()) as DeliveryRankAnswer;
    requireSeed("order" in answer && Array.isArray(answer.order), "rank read is unread or partial");
    requireSeed(answer.order.length === issues.length, "rank read lost an issue");
    const returned = new Set(answer.order.map((entry) => entry.issue));
    requireSeed(returned.size === issues.length, "rank read repeated an issue");
    requireSeed(
      issues.every((key) => returned.has(key)),
      "rank read answered another set of keys"
    );
    for (const entry of answer.order) {
      const source = sources.get(entry.issue);
      requireSeed(
        entry.inherits && entry.rank_source === source,
        `${entry.issue} inherited no rank`
      );
      requireSeed(
        entry.rank_chain.length === 1 &&
          entry.rank_chain[0]?.issue === source &&
          entry.rank_chain[0]?.blocked_by === entry.issue,
        `${entry.issue} has no explanation of its seeded blocked_by link`
      );
    }
    return answer.order.length;
  });
  return counts.reduce((sum, count) => sum + count, 0);
}

/** Writes 2,031 descendants at 1x, 20,310 at 10x, always at depths one through four.
 *  Donors live under another root: their earlier board ranks are outside both measured lists.
 *  A donor names its lower-ranked prerequisites in blocked_by, so the prerequisites inherit
 *  the donor's rank, not the other way round. No numeric priority participates in that rank. */
export async function seedSpeedTree(scale: 1 | 10): Promise<SpeedTreeManifest> {
  const origin = new URL(baseUrl);
  requireSeed(origin.protocol === "http:" && origin.hostname === "127.0.0.1", "use the loopback harness");
  const { initial, projects } = await existingProjects(scale);
  const firstSeedKey = initial.items?.[0]?.key;
  requireSeed(firstSeedKey !== undefined, "the initial board page has no first key");
  const root = await createIssue({ project: projects[0]!, title: "Speed tree t0" });
  const donorsRoot = await createIssue({ project: projects[1]!, title: "Speed rank donors" });
  const rootCount = 500 * scale;
  const roots = await batches(rootCount, (index) =>
    createIssue({ project: projects[index % 3]!, title: `Speed root prerequisite ${index}` })
  );
  const tree: { key: string; parent: string; depth: number; project: string }[] = [];
  let parents = [root.key];
  for (const [at, count] of [10, 20, 100, 1_901].entries()) {
    const depth = at + 1;
    const start = tree.length;
    const level = await batches(count * scale, async (index) => {
      const project = projects[(rootCount + start + index) % 3]!;
      const parent = parents[index % parents.length]!;
      const issue = await createIssue({
        parent,
        project,
        title: `Speed t0 depth ${depth} issue ${index}`,
      });
      return { depth, key: issue.key, parent, project };
    });
    tree.push(...level);
    parents = level.map((issue) => issue.key);
  }

  const prerequisites = [...roots, ...tree.slice(0, 1_000 * scale)];
  const groups = projects.flatMap((project) => {
    const keys = prerequisites
      .filter((issue) => issue.project === project)
      .map((issue) => issue.key);
    return Array.from({ length: Math.ceil(keys.length / 25) }, (_, index) => ({
      keys: keys.slice(index * 25, (index + 1) * 25),
      project,
    }));
  });
  const sources = new Map<string, string>();
  const donors = await batches(groups.length, async (index) => {
    const group = groups[index]!;
    const donor = await createIssue({
      blocked_by: group.keys,
      parent: donorsRoot.key,
      project: group.project,
      title: `Speed rank donor ${index}`,
    });
    for (const key of group.keys) sources.set(key, donor.key);
    return donor.key;
  });
  // Keep the API-written addition exactly 10x between sizes, including its two tree roots.
  const padding = 2_600 * scale - (2 + roots.length + tree.length + donors.length);
  requireSeed(padding >= 0, "the planned addition exceeds its size");
  await batches(padding, (index) =>
    createIssue({ project: projects[index % 3]!, title: `Speed root padding ${index}` })
  );

  // A before-only move uses the real global predecessor. Donors precede all recipients, but
  // neither target list contains donors, so each first screen starts with inherited marks.
  for (const key of donors) await patchIssue(key, { rank: { before: firstSeedKey } });
  const witnesses = {
    roots: roots.slice(0, PAGE).map((issue) => issue.key),
    subtree: tree.slice(0, PAGE).map((issue) => issue.key),
  };
  // Each entire first page has a small, known rank closure, not a legacy seed dependency hub.
  for (const keys of [witnesses.roots, witnesses.subtree]) {
    for (const [index, key] of keys.entries()) {
      await patchIssue(key, {
        rank: { before: firstSeedKey },
        // Triage must show different rows when the measured view press selects it.
        ...(index < 3 ? { status: "todo" } : {}),
      });
    }
  }

  const rootsRead = await listIssuesV2({ roots: true, sort: "rank", limit: 1, offset: 0 });
  const rootsQuery = acrossParams(readIssuesAcrossAddress(new URLSearchParams({ roots: "1" })));
  const subtreeQuery = acrossParams(
    readIssuesAcrossAddress(new URLSearchParams({ parent: root.key, subtree: "1" }))
  );
  const browserRoots = await listIssuesV2({ ...rootsQuery, limit: 1, offset: 0 });
  const subtreeRead = await listIssuesV2({ ...subtreeQuery, limit: 1, offset: 0 });
  requireSeed(subtreeRead.total === tree.length, "the subtree total differs from the planned tree");
  const planned = new Map(tree.map((issue) => [issue.key, issue]));
  const pages = await batches(Math.ceil(subtreeRead.total / PAGE), (index) =>
    listIssuesV2({ ...subtreeQuery, limit: PAGE, offset: index * PAGE })
  );
  const parentsRead = new Map<string, string>();
  for (const page of pages) {
    requireSeed(page.total === tree.length, "the subtree total changed during readback");
    for (const item of page.items ?? []) {
      const plan = planned.get(item.key);
      requireSeed(plan !== undefined && !parentsRead.has(item.key), `unexpected tree row ${item.key}`);
      requireSeed(item.parent === plan.parent, `${item.key} read back another parent`);
      requireSeed(issueProject(item.key) === plan.project, `${item.key} read back another project`);
      parentsRead.set(item.key, item.parent);
    }
  }
  requireSeed(parentsRead.size === tree.length, "subtree paging lost an issue");
  for (const issue of tree) {
    let ancestor = issue.key;
    for (let depth = 0; depth < issue.depth; depth += 1) {
      const parent = parentsRead.get(ancestor);
      requireSeed(parent !== undefined, `${issue.key} read back another depth`);
      ancestor = parent;
    }
    requireSeed(ancestor === root.key, `${issue.key} read back another root`);
  }
  for (const [name, query] of [
    ["roots", rootsQuery],
    ["subtree", subtreeQuery],
  ] as const) {
    const first = await listIssuesV2({ ...query, limit: PAGE, offset: 0 });
    requireSeed(
      witnesses[name].every((key, index) => first.items?.[index]?.key === key),
      `${name}'s first page lacks its inherited-rank witnesses`
    );
  }
  const inheritedIssues = await inheritedCount(sources);
  requireSeed(inheritedIssues >= 1_500 * scale, "fewer than 1,500 issues per scale inherit a rank");
  const total = await listIssuesV2({ sort: "rank", limit: 1, offset: 0 });
  requireSeed(total.total === initial.total + 2_600 * scale, "the total addition is not exact");
  return {
    browserRootsTotal: browserRoots.total,
    inheritedIssues,
    maxDepth: 4,
    projects,
    rootKey: root.key,
    rootsTotal: rootsRead.total,
    scale,
    seedIssues: initial.total,
    subtreeTotal: subtreeRead.total,
    totalIssues: total.total,
    treeIssues: parentsRead.size + 1,
    witnesses,
  };
}

async function main(): Promise<void> {
  const args = process.argv.slice(2);
  let out: string | undefined;
  let scale: 1 | 10 = 1;
  for (let index = 0; index < args.length; index += 2) {
    const value = args[index + 1];
    if (args[index] === "--out" && out === undefined && value !== undefined) out = value;
    else if (args[index] === "--scale" && (value === "1" || value === "10")) {
      scale = value === "1" ? 1 : 10;
    } else {
      throw new Error("usage: bun e2e/seed-speed-tree.ts --out <absolute path> [--scale 1|10]");
    }
  }
  requireSeed(out !== undefined && isAbsolute(out), "--out must name an absolute manifest path");
  const manifest = await seedSpeedTree(scale);
  await mkdir(dirname(out), { recursive: true });
  await writeFile(out, `${JSON.stringify(manifest, null, 2)}\n`, { flag: "wx" });
  console.log(JSON.stringify(manifest));
}

if (import.meta.main) await main();
