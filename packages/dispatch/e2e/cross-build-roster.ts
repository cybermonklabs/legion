import { mkdir, mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type Listing, rowsOfListing } from "./configurations";
import type { Row } from "./shard-split";

type Selection = readonly [label: string, titles: readonly string[]];

export function assertCasePartition(
  declared: readonly string[],
  selections: readonly Selection[]
): void {
  if (declared.length === 0) throw new Error("Playwright listed no cross-build cases");
  const owners = new Map<string, string[]>();
  for (const [label, titles] of selections) {
    for (const title of titles) {
      const labels = owners.get(title) ?? [];
      labels.push(label);
      owners.set(title, labels);
    }
  }

  const remaining = new Set(declared);
  const problems: string[] = [];
  if (remaining.size !== declared.length) problems.push("Playwright listed repeated case titles");
  let single = 0;
  let multiple = 0;
  for (const [title, labels] of owners) {
    if (!remaining.delete(title)) {
      problems.push(`Undeclared: ${title}`);
    } else if (labels.length === 1) {
      single++;
    } else {
      multiple++;
      problems.push(`Selected more than once: ${title} (${labels.join(", ")})`);
    }
  }
  for (const title of remaining) problems.push(`Unselected: ${title}`);
  console.log(
    `Cross-build titles by owner count: ${remaining.size} zero, ${single} one, ${multiple} multiple`
  );
  if (problems.length > 0) throw new Error(problems.join("\n"));
}

type Phase = readonly [label: string, flag: "--grep" | "--grep-invert", pattern: string];

const spec = "cross-build.multiprocess.e2e.ts";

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
  listingBinaryB = ""
): Promise<readonly string[]> {
  const stdout = await list(label, ["--reporter=json", `e2e/${spec}`, ...filters], {
    DISPATCH_E2E_BINARY_B: listingBinaryB,
  });
  const titles = rowsOfListing(JSON.parse(stdout) as Listing).map(({ title }) => title);
  if (titles.length === 0) throw new Error(`${label} selected no cases`);
  return titles;
}

async function listDashboardShards(
  total: number,
  excluded: string,
  assignmentFile: string
): Promise<Selection[]> {
  await list("regular dashboard shards", [`--shard=1/${total}`, "--grep-invert", excluded], {
    DISPATCH_E2E_DASHBOARD_SHARD: "1",
    DISPATCH_E2E_SHARD_ASSIGNMENT_FILE: assignmentFile,
  });
  const assignments = JSON.parse(await readFile(assignmentFile, "utf8")) as (Row & {
    shard: number;
  })[];
  if (new Set(assignments.map(({ shard }) => shard)).size !== total)
    throw new Error(`Playwright did not list rows across all ${total} regular dashboard shards`);
  const crossBuild = assignments.filter(({ file }) => file === spec);
  return Array.from({ length: total }, (_, index) => {
    const shard = index + 1;
    return [
      `e2e_multiprocess_dashboard_${shard}`,
      crossBuild
        .filter((assignment) => assignment.shard === shard)
        .map(({ title }) =>
          title.replaceAll("this tree's build (Dispatch B)", "the previous build (Dispatch B)")
        ),
    ];
  });
}

if (import.meta.main) {
  const phases = JSON.parse(process.env.DISPATCH_E2E_CROSS_BUILD_PHASES ?? "null") as
    | readonly Phase[]
    | null;
  const dashboardPattern = process.env.DISPATCH_E2E_DASHBOARD_ONLY;
  const dashboardLabel = process.env.DISPATCH_E2E_DASHBOARD_TARGET;
  const dashboardExcluded = process.env.DISPATCH_E2E_DASHBOARD_EXCLUDED;
  const shards = Number(process.env.DISPATCH_E2E_DASHBOARD_SHARDS);
  if (!phases || !dashboardPattern || !dashboardLabel || !dashboardExcluded || !(shards > 0))
    throw new Error("Bazel must supply the cross-build selectors and the dashboard target");

  const fixture = await mkdtemp(join(tmpdir(), "dispatch-cross-build-roster-"));
  try {
    await mkdir(join(fixture, "web", "assets"), { recursive: true });
    const listingBinaryB = join(fixture, "envoy-dispatch");
    const declared = await listCrossBuild("unfiltered cross-build spec", [], listingBinaryB);
    const dashboard = await listCrossBuild(dashboardLabel, ["--grep", dashboardPattern]);
    if (dashboard.length !== 1) throw new Error("the dashboard must select the newer-content case");

    const assignments = join(
      process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? fixture,
      "dashboard-shards.json"
    );
    const regular = await listDashboardShards(shards, dashboardExcluded, assignments);
    const release = await Promise.all(
      phases.map(
        async ([label, flag, pattern]): Promise<Selection> => [
          label,
          await listCrossBuild(label, [flag, pattern], listingBinaryB),
        ]
      )
    );
    const selections: Selection[] = [...release, [dashboardLabel, dashboard], ...regular];
    assertCasePartition(declared, selections);
    for (const [label, titles] of selections) console.log(`${label}: ${titles.length}`);
    console.log(
      `${declared.length} cases each selected once across ${release.length} release labels and the dedicated dashboard, with ${regular.length} regular dashboard shards checked`
    );
  } finally {
    await rm(fixture, { recursive: true, force: true });
  }
}
