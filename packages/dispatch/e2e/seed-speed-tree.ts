import { MAX_ISSUE_BLOCKERS } from "@legion/contracts/dispatch-api-constants";
import { mkdir, writeFile } from "node:fs/promises";
import { dirname, isAbsolute } from "node:path";

import { ISSUE_LIST_PAGE_LIMIT } from "../web/src/api/issue-list";
import { type Json200, type Op, type Query, routeUrl } from "../web/src/api/paths";
import {
  acrossParams,
  readIssuesAcrossAddress,
} from "../web/src/features/issues-across/issues-across-address";
import { issueProject } from "../web/src/lib/issue-key";
import { baseUrl, createIssue, patchIssue, userHeaders } from "./api";
import { speedHead } from "./issues-list-speed";

type IssueListV2Page = Json200<Op<"/api/v2/issues", "get">>;
type DeliveryRankAnswer = Json200<Op<"/api/v2/delivery-rank", "post">>;

/** Counts read from the server, not estimates derived from dispatch-seed's input. The subtree
 *  route excludes t0; treeIssues includes it. scale sizes only this API-written addition. */
export interface SpeedTreeManifest {
  readonly head: string;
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
const PAGE = ISSUE_LIST_PAGE_LIMIT;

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
  query: Query<"/api/v2/issues", "get">
): Promise<IssueListV2Page & { total: number }> {
  const path = routeUrl("/api/v2/issues", {}, query);
  const response = await fetch(new URL(path, baseUrl), { headers: await userHeaders() });
  requireSeed(response.status === 200, `${path} answered ${response.status}`);
  const answer = (await response.json()) as IssueListV2Page;
  const { total } = answer;
  requireSeed(
    typeof total === "number" && Number.isSafeInteger(total) && total >= 0,
    `${path} has no total`
  );
  return { ...answer, total };
}

async function visibleProjects(login: string) {
  const response = await fetch(new URL("/api/v1/projects", baseUrl), { headers: await userHeaders(login) });
  requireSeed(response.status === 200, `${login}'s project list answered ${response.status}`);
  const projects = (await response.json()) as Json200<Op<"/api/v1/projects", "get">>;
  requireSeed(Array.isArray(projects), `${login}'s project list is not an array`);
  return projects.map(({ key }) => key);
}

async function existingProjects(scale: 1 | 10) {
  const rootQuery = { roots: true, sort: "rank", limit: 1, offset: 0 } as const;
  const [initial, allRoots, openRoots, alice, bob] = await Promise.all([
    listIssuesV2({ limit: 1, offset: 0, sort: "rank" }),
    listIssuesV2(rootQuery),
    listIssuesV2({ ...rootQuery, open: true }),
    visibleProjects("alice"),
    visibleProjects("bob"),
  ]);
  requireSeed(initial.total === 22_123 * scale, "start with the exact dispatch-seed issue count");
  const seeded = new Set(Array.from({ length: 24 }, (_, index) => `SEED${index + 1}`));
  requireSeed(
    alice.length === seeded.size && new Set(alice).size === seeded.size && alice.every((key) => seeded.has(key)),
    "alice must see all 24 seed projects"
  );
  const publicKeys = new Set(bob);
  const projects = alice.filter((key) => publicKeys.has(key)).slice(0, 3);
  requireSeed(
    projects.length === 3,
    "the seed needs at least three public projects alice can read"
  );
  return { initial, allRoots: allRoots.total, openRoots: openRoots.total, projects };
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
  const head = speedHead();
  const { initial, allRoots, openRoots, projects } = await existingProjects(scale);
  const firstSeedKey = initial.items?.[0]?.key;
  requireSeed(firstSeedKey !== undefined, "the initial board page has no first key");
  const root = await createIssue({ project: projects[0]!, title: "Speed tree t0" });
  const donorsRoot = await createIssue({ project: projects[1]!, title: "Speed rank donors" });
  const rootCount = 490 * scale;
  const roots = await batches(rootCount, (index) =>
    createIssue({ project: projects[index % 3]!, title: `Speedprerequisite${index}` })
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
        title: `Speeddescendant${start + index}`,
      });
      return { depth, key: issue.key, parent, project };
    });
    tree.push(...level);
    parents = level.map((issue) => issue.key);
  }

  const prerequisites = [...roots, ...tree.slice(0, 1_500 * scale - rootCount)];
  const groups = projects.flatMap((project) => {
    const keys = prerequisites
      .filter((issue) => issue.project === project)
      .map((issue) => issue.key);
    return Array.from({ length: Math.ceil(keys.length / MAX_ISSUE_BLOCKERS) }, (_, index) => ({
      keys: keys.slice(index * MAX_ISSUE_BLOCKERS, (index + 1) * MAX_ISSUE_BLOCKERS),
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
      title: `Speeddonor${index}`,
    });
    for (const key of group.keys) sources.set(key, donor.key);
    return donor.key;
  });
  const padding = 2_600 * scale - (2 + roots.length + tree.length + donors.length);
  requireSeed(padding >= 0, "the planned addition exceeds its size");
  await batches(padding, (index) =>
    createIssue({ project: projects[index % 3]!, title: `Speedpadding${index}` })
  );

  for (const key of donors) await patchIssue(key, { rank: { before: firstSeedKey } });
  const witnesses = {
    roots: roots.slice(0, PAGE).map((issue) => issue.key),
    subtree: tree.slice(0, PAGE).map((issue) => issue.key),
  };
  for (const keys of [witnesses.roots, witnesses.subtree]) {
    for (const [index, key] of keys.entries()) {
      await patchIssue(key, {
        rank: { before: firstSeedKey },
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
  const addedRoots = 2 + roots.length + padding;
  requireSeed(rootsRead.total === allRoots + addedRoots, "the signed unfiltered roots count differs from the seed addition");
  requireSeed(browserRoots.total === openRoots + addedRoots, "the browser's open roots count differs from the seed addition");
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
    head,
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
