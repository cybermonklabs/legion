import { mkdir, mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  crossBuildPageCapabilitySpec,
  crossBuildSafeDeleteSpec,
  crossBuildSpec,
  type Listing,
  rowsOfListing,
  sameBuildStoreSuffix,
  titleSeparator,
} from "./configurations";
import type { Row } from "./shard-split";

type Selection = readonly [label: string, rows: readonly Row[]];

function caseOf({ file, title }: Pick<Row, "file" | "title">): string {
  return `${file}${titleSeparator}${title}`;
}

export function assertCasePartition(
  fleet: string,
  declared: readonly Row[],
  selections: readonly Selection[]
): void {
  if (declared.length === 0) throw new Error(`${fleet}: Playwright listed no cross-build cases`);
  const problems: string[] = [];
  const remaining = new Set<string>();
  for (const row of declared) {
    const name = caseOf(row);
    if (remaining.has(name)) problems.push(`Unfiltered listing repeated case: ${name}`);
    if (!row.runs) problems.push(`Unfiltered listing marks case as skipped: ${name}`);
    remaining.add(name);
  }
  const owners = new Map<string, string[]>();
  for (const [label, rows] of selections) {
    for (const row of rows) {
      const name = caseOf(row);
      if (!row.runs) {
        problems.push(`${label} selected a skipped case: ${name}`);
        continue;
      }
      const labels = owners.get(name) ?? [];
      labels.push(label);
      owners.set(name, labels);
    }
  }

  for (const [name, labels] of owners) {
    if (!remaining.delete(name)) {
      problems.push(`Undeclared: ${name}`);
    } else if (labels.length > 1) {
      problems.push(`Selected more than once: ${name} (${labels.join(", ")})`);
    }
  }
  for (const name of remaining) problems.push(`No runnable selection: ${name}`);
  if (problems.length > 0) throw new Error(`${fleet}:\n${problems.join("\n")}`);

  for (const [label, rows] of selections) {
    console.log(`${label}: ${rows.length} cases listed as runnable`);
    for (const row of rows) console.log(`  ${caseOf(row)}`);
  }
  console.log(`${fleet}: ${declared.length} cases each listed as runnable by exactly one label`);
}

type Phase = readonly [
  label: string,
  flag: "--grep" | "--grep-invert",
  pattern: string,
  specs: readonly string[],
  env: Readonly<Record<string, string>>,
];

function readPhases(encoded: string | undefined): readonly Phase[] {
  const phases: unknown = JSON.parse(encoded ?? "null");
  if (!Array.isArray(phases) || phases.length === 0) {
    throw new Error("Bazel must supply the cross-build phases");
  }
  for (const phase of phases) {
    const [label, flag, pattern, specs, env] = Array.isArray(phase) ? phase : [];
    if (
      !Array.isArray(phase) ||
      phase.length !== 5 ||
      typeof label !== "string" ||
      (flag !== "--grep" && flag !== "--grep-invert") ||
      typeof pattern !== "string" ||
      !Array.isArray(specs) ||
      specs.length === 0 ||
      !specs.every((spec) => typeof spec === "string" && spec.endsWith(".multiprocess.e2e.ts")) ||
      typeof env !== "object" ||
      env === null ||
      Array.isArray(env) ||
      !Object.values(env).every((value) => typeof value === "string")
    ) {
      throw new Error(
        `a cross-build phase is [label, --grep or --grep-invert, pattern, spec files, env], not ${JSON.stringify(phase)}`
      );
    }
  }
  return phases as readonly Phase[];
}

type SpecGroup = readonly [specs: readonly string[], env: Readonly<Record<string, string>>];

const sameTreeSpecs: readonly string[] = [crossBuildSpec, crossBuildSafeDeleteSpec];

const sameTreeSafeDeleteCases = 4;

const expectedSpecGroups: readonly SpecGroup[] = [
  [sameTreeSpecs, {}],
  [[crossBuildPageCapabilitySpec], { DISPATCH_E2E_PAGE_COMPATIBILITY: "1" }],
];

function envKey(env: Readonly<Record<string, string>>): string {
  return JSON.stringify(Object.entries(env).sort(([left], [right]) => left.localeCompare(right)));
}

function assertPhasesWithinSpecGroups(phases: readonly Phase[]): void {
  const problems = phases.flatMap(([label, , , specs, env]) => {
    const within = expectedSpecGroups.filter(([groupSpecs]) =>
      specs.every((spec) => groupSpecs.includes(spec))
    );
    const [group] = within;
    if (group === undefined || within.length !== 1)
      return [`${label} lists ${specs.join(" ")}, which no single expected spec group covers`];
    return envKey(group[1]) === envKey(env)
      ? []
      : [
          `${label} lists ${specs.join(" ")} with env ${envKey(env)}, not with its group's ${envKey(group[1])}`,
        ];
  });
  if (problems.length === 0) return;
  const groups = expectedSpecGroups
    .map(([specs, env]) => `${specs.join(" ")} with env ${envKey(env)}`)
    .join("; ");
  throw new Error([...problems, `the expected cross-build spec groups are ${groups}`].join("\n"));
}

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
        DISPATCH_E2E_PAGE_COMPATIBILITY: "",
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
  specs: readonly string[],
  filters: readonly string[],
  env: NodeJS.ProcessEnv
): Promise<Row[]> {
  const stdout = await list(
    label,
    ["--reporter=json", ...specs.map((spec) => `e2e/${spec}`), ...filters],
    env
  );
  const rows = rowsOfListing(JSON.parse(stdout) as Listing);
  const strays = rows.filter(({ file }) => !specs.includes(file));
  if (strays.length > 0) {
    throw new Error(
      `${label} listed rows of files it was not given: ${strays.map(caseOf).join("; ")}`
    );
  }
  if (rows.length === 0) throw new Error(`${label} selected no cases`);
  return rows.map(({ expectedStatus, ...row }) => ({ ...row, runs: expectedStatus !== "skipped" }));
}

async function listDashboardShards(
  total: number,
  assignmentFile: string,
  specs: readonly string[]
): Promise<Selection[]> {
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
  const crossBuild = assignments.filter(({ file }) => specs.includes(file));
  return Array.from({ length: total }, (_, index) => {
    const shard = index + 1;
    return [
      `e2e_multiprocess_dashboard_${shard}`,
      crossBuild.filter((assignment) => assignment.shard === shard),
    ];
  });
}

if (import.meta.main) {
  const phases = readPhases(process.env.DISPATCH_E2E_CROSS_BUILD_PHASES);
  const shards = Number(process.env.DISPATCH_E2E_DASHBOARD_SHARDS);
  if (!Number.isInteger(shards) || shards < 2)
    throw new Error("Bazel must supply the dashboard shard count");
  assertPhasesWithinSpecGroups(phases);

  const fixture = await mkdtemp(join(tmpdir(), "dispatch-cross-build-roster-"));
  try {
    await mkdir(join(fixture, "web", "assets"), { recursive: true });
    const listingBinaryB = join(fixture, "envoy-dispatch");
    const withBuildB = (env: Readonly<Record<string, string>>) => ({
      ...env,
      DISPATCH_E2E_BINARY_B: listingBinaryB,
    });
    const mixed = (
      await Promise.all(
        expectedSpecGroups.map(([groupSpecs, env]) =>
          listCrossBuild(
            `unfiltered previous-release ${groupSpecs.join(" ")}`,
            groupSpecs,
            [],
            withBuildB(env)
          )
        )
      )
    ).flat();
    const sameTree = await listCrossBuild(
      `unfiltered same-tree ${sameTreeSpecs.join(" ")}`,
      sameTreeSpecs,
      [],
      {}
    );
    const sameTreeStore = sameTree.filter(({ title }) => title.endsWith(sameBuildStoreSuffix));
    if (sameTreeStore.length !== 2) {
      throw new Error(
        `Playwright listed ${sameTreeStore.length} store cases with both servers from this tree, expected 2: ${sameTreeStore.map(caseOf).join("; ")}`
      );
    }
    const sameTreeSafeDelete = sameTree.filter(({ file }) => file === crossBuildSafeDeleteSpec);
    if (sameTreeSafeDelete.length !== sameTreeSafeDeleteCases) {
      throw new Error(
        `Playwright listed ${sameTreeSafeDelete.length} ${crossBuildSafeDeleteSpec} cases with both servers from this tree, expected ${sameTreeSafeDeleteCases}: ${sameTreeSafeDelete.map(caseOf).join("; ")}`
      );
    }

    const assignments = join(
      process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? fixture,
      "dashboard-shards.json"
    );
    const regular = await listDashboardShards(shards, assignments, sameTreeSpecs);
    assertCasePartition("Same-tree dashboard shards", sameTree, regular);
    const release = await Promise.all(
      phases.map(
        async ([label, flag, pattern, phaseSpecs, env]): Promise<Selection> => [
          label,
          await listCrossBuild(label, phaseSpecs, [flag, pattern], withBuildB(env)),
        ]
      )
    );
    assertCasePartition("Previous-release labels", mixed, release);
    const previousStore = release.find(([label]) => label === "e2e_cross_build_previous_store");
    const previousStoreCases = new Set(previousStore?.[1].map(caseOf));
    const missingRefusals = sameTreeStore
      .map(({ file, title }) =>
        caseOf({ file, title: title.slice(0, -sameBuildStoreSuffix.length) })
      )
      .filter((name) => !previousStoreCases.has(name));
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
