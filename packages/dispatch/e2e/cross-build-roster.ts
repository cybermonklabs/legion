import { mkdir, mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  crossBuildSpec,
  type Listing,
  rowsOfListing,
  sameBuildStoreSuffix,
} from "./configurations";
import type { Row } from "./shard-split";

type Selection = readonly [label: string, rows: readonly Row[]];

export function assertCasePartition(
  fleet: string,
  declared: readonly Row[],
  selections: readonly Selection[]
): void {
  if (declared.length === 0) throw new Error(`${fleet}: Playwright listed no cross-build cases`);
  const problems: string[] = [];
  const remaining = new Set<string>();
  for (const { title, runs } of declared) {
    if (remaining.has(title)) problems.push(`Unfiltered listing repeated case: ${title}`);
    if (!runs) problems.push(`Unfiltered listing marks case as skipped: ${title}`);
    remaining.add(title);
  }
  const owners = new Map<string, string[]>();
  for (const [label, rows] of selections) {
    for (const { title, runs } of rows) {
      if (!runs) {
        problems.push(`${label} selected a skipped case: ${title}`);
        continue;
      }
      const labels = owners.get(title) ?? [];
      labels.push(label);
      owners.set(title, labels);
    }
  }

  for (const [title, labels] of owners) {
    if (!remaining.delete(title)) {
      problems.push(`Undeclared: ${title}`);
    } else if (labels.length > 1) {
      problems.push(`Selected more than once: ${title} (${labels.join(", ")})`);
    }
  }
  for (const title of remaining) problems.push(`No runnable selection: ${title}`);
  if (problems.length > 0) throw new Error(`${fleet}:\n${problems.join("\n")}`);

  for (const [label, rows] of selections) {
    console.log(`${label}: ${rows.length} cases listed as runnable`);
    for (const { title } of rows) console.log(`  ${title}`);
  }
  console.log(`${fleet}: ${declared.length} cases each listed as runnable by exactly one label`);
}

type Phase = readonly [label: string, flag: "--grep" | "--grep-invert", pattern: string];

async function list(
  label: string,
  args: readonly string[],
  env: NodeJS.ProcessEnv = {}
): Promise<string> {
  const subprocess = Bun.spawn(
    [
      "bunx",
      "--no-install",
      "playwright",
      "test",
      "--config",
      "e2e/playwright.config.ts",
      "--project=chromium",
      "--list",
      ...args,
    ],
    {
      env: {
        ...process.env,
        DISPATCH_E2E_PROCESSES: "2",
        DISPATCH_E2E_EMBEDDER: "1",
        DISPATCH_E2E_DASHBOARD_SHARD: "",
        DISPATCH_E2E_BINARY_B: "",
        DISPATCH_E2E_WEB_DIST_B: "",
        TEST_UNDECLARED_OUTPUTS_DIR: undefined,
        XML_OUTPUT_FILE: undefined,
        ...env,
      },
      stderr: "pipe",
      stdout: "pipe",
    }
  );
  const [stdout, stderr, code] = await Promise.all([
    new Response(subprocess.stdout).text(),
    new Response(subprocess.stderr).text(),
    subprocess.exited,
  ]);
  if (code !== 0)
    throw new Error(`${label}: Playwright listing exited ${code}\n${stderr}\n${stdout}`);
  return stdout;
}

async function listCrossBuild(
  label: string,
  filters: readonly string[],
  listingBinaryB: string
): Promise<Row[]> {
  const stdout = await list(label, ["--reporter=json", `e2e/${crossBuildSpec}`, ...filters], {
    DISPATCH_E2E_BINARY_B: listingBinaryB,
  });
  const rows = rowsOfListing(JSON.parse(stdout) as Listing);
  if (rows.length === 0) throw new Error(`${label} selected no cases`);
  return rows.map(({ expectedStatus, ...row }) => ({ ...row, runs: expectedStatus !== "skipped" }));
}

async function listDashboardShards(total: number, assignmentFile: string): Promise<Selection[]> {
  await list("regular dashboard shards", [`--shard=1/${total}`], {
    DISPATCH_E2E_DASHBOARD_SHARD: "1",
    DISPATCH_E2E_SHARD_ASSIGNMENT_FILE: assignmentFile,
  });
  const assignments = JSON.parse(await readFile(assignmentFile, "utf8")) as (Row & {
    shard: number;
  })[];
  const runnableShards = new Set(assignments.filter(({ runs }) => runs).map(({ shard }) => shard));
  if (runnableShards.size !== total) {
    throw new Error(
      `Playwright did not list runnable rows across all ${total} regular dashboard shards`
    );
  }
  const crossBuild = assignments.filter(({ file }) => file === crossBuildSpec);
  return Array.from({ length: total }, (_, index) => {
    const shard = index + 1;
    return [
      `e2e_multiprocess_dashboard_${shard}`,
      crossBuild.filter((assignment) => assignment.shard === shard),
    ];
  });
}

if (import.meta.main) {
  const phases = JSON.parse(process.env.DISPATCH_E2E_CROSS_BUILD_PHASES ?? "null") as
    | readonly Phase[]
    | null;
  const shards = Number(process.env.DISPATCH_E2E_DASHBOARD_SHARDS);
  if (!phases?.length || !Number.isInteger(shards) || shards < 2)
    throw new Error("Bazel must supply the cross-build selectors and dashboard shard count");

  const fixture = await mkdtemp(join(tmpdir(), "dispatch-cross-build-roster-"));
  try {
    await mkdir(join(fixture, "web", "assets"), { recursive: true });
    const listingBinaryB = join(fixture, "envoy-dispatch");
    const mixed = await listCrossBuild(
      "unfiltered previous-release cross-build spec",
      [],
      listingBinaryB
    );
    const sameTree = await listCrossBuild("unfiltered same-tree cross-build spec", [], "");
    const sameTreeStore = sameTree.filter(({ title }) => title.endsWith(sameBuildStoreSuffix));
    if (sameTreeStore.length !== 2) {
      throw new Error(
        `Playwright listed ${sameTreeStore.length} store cases with both servers from this tree, expected 2`
      );
    }

    const assignments = join(
      process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? fixture,
      "dashboard-shards.json"
    );
    const regular = await listDashboardShards(shards, assignments);
    assertCasePartition("Same-tree dashboard shards", sameTree, regular);
    const release = await Promise.all(
      phases.map(
        async ([label, flag, pattern]): Promise<Selection> => [
          label,
          await listCrossBuild(label, [flag, pattern], listingBinaryB),
        ]
      )
    );
    assertCasePartition("Previous-release labels", mixed, release);
    const previousStore = release.find(([label]) => label === "e2e_cross_build_previous_store");
    const previousStoreTitles = new Set(previousStore?.[1].map(({ title }) => title));
    const missingRefusals = sameTreeStore
      .map(({ title }) => title.slice(0, -sameBuildStoreSuffix.length))
      .filter((title) => !previousStoreTitles.has(title));
    if (missingRefusals.length > 0) {
      throw new Error(
        `Previous-release store lacks mixed refusal cases:\n${missingRefusals.join("\n")}`
      );
    }
    console.log(
      "Listing checks declarations and shard assignment. Runtime skips require a browser run."
    );
  } finally {
    await rm(fixture, { recursive: true, force: true });
  }
}
