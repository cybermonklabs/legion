import { mkdir, mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  crossBuildPageCapabilitySpec,
  crossBuildSafeDeleteSpec,
  crossBuildSpec,
  type Listing,
  rowsOfListing,
  sameBuildStoreTitle,
  titleSeparator,
} from "./configurations";
import type { Row } from "./shard-split";

type Selection = readonly [label: string, cases: readonly string[]];

function caseOf(file: string, title: string): string {
  return `${file}${titleSeparator}${title}`;
}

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

// The cross-build spec files the runners must cover, each with the environment it needs to list
// every row it holds. The census reads this list and not the phase list, so a phase family
// dropped from BUILD.bazel leaves its rows unselected here instead of leaving them uncounted.
const expectedSpecGroups: readonly SpecGroup[] = [
  [[crossBuildSpec, crossBuildSafeDeleteSpec], {}],
  [[crossBuildPageCapabilitySpec], { DISPATCH_E2E_PAGE_COMPATIBILITY: "1" }],
];

function envKey(env: Readonly<Record<string, string>>): string {
  return JSON.stringify(Object.entries(env).sort(([left], [right]) => left.localeCompare(right)));
}

// Every phase must list a subset of one expected group, in that group's environment, so that the
// rows a phase selects are rows the census declared.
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
        DISPATCH_E2E_BINARY_B: "",
        DISPATCH_E2E_WEB_DIST_B: "",
        DISPATCH_E2E_DASHBOARD_SHARD: undefined,
        DISPATCH_E2E_PAGE_COMPATIBILITY: undefined,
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
): Promise<readonly string[]> {
  const stdout = await list(
    label,
    ["--reporter=json", ...specs.map((spec) => `e2e/${spec}`), ...filters],
    env
  );
  const rows = rowsOfListing(JSON.parse(stdout) as Listing);
  const strays = rows.filter(({ file }) => !specs.includes(file));
  if (strays.length > 0) {
    throw new Error(
      `${label} listed rows of files it was not given: ${strays.map(({ file, title }) => caseOf(file, title)).join("; ")}`
    );
  }
  if (rows.length === 0) throw new Error(`${label} selected no cases`);
  return rows.map(({ file, title }) => caseOf(file, title));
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
  if (new Set(assignments.map(({ shard }) => shard)).size !== total)
    throw new Error(`Playwright did not list rows across all ${total} regular dashboard shards`);
  const crossBuild = assignments.filter(({ file }) => specs.includes(file));
  return Array.from({ length: total }, (_, index) => {
    const shard = index + 1;
    return [
      `e2e_multiprocess_dashboard_${shard}`,
      crossBuild
        .filter((assignment) => assignment.shard === shard)
        .map(({ file, title }) =>
          caseOf(
            file,
            title.replaceAll("this tree's build (Dispatch B)", "the previous build (Dispatch B)")
          )
        ),
    ];
  });
}

if (import.meta.main) {
  const phases = readPhases(process.env.DISPATCH_E2E_CROSS_BUILD_PHASES);
  const shards = Number(process.env.DISPATCH_E2E_DASHBOARD_SHARDS);
  if (!Number.isInteger(shards) || shards < 2)
    throw new Error("Bazel must supply the dashboard shard count");
  // The census covers the cross-build spec files themselves, whatever phases Bazel supplies.
  assertPhasesWithinSpecGroups(phases);
  const specs = [...new Set(expectedSpecGroups.flatMap(([groupSpecs]) => groupSpecs))].sort();

  const fixture = await mkdtemp(join(tmpdir(), "dispatch-cross-build-roster-"));
  try {
    await mkdir(join(fixture, "web", "assets"), { recursive: true });
    const listingBinaryB = join(fixture, "envoy-dispatch");
    const withBuildB = (env: Readonly<Record<string, string>>) => ({
      ...env,
      DISPATCH_E2E_BINARY_B: listingBinaryB,
    });
    const declared = (
      await Promise.all(
        expectedSpecGroups.map(([groupSpecs, env]) =>
          listCrossBuild(`unfiltered ${groupSpecs.join(" ")}`, groupSpecs, [], withBuildB(env))
        )
      )
    ).flat();
    const sameBuild = await listCrossBuild(
      "store cases with both servers from this tree",
      specs,
      ["--grep", sameBuildStoreTitle.source],
      {}
    );
    if (sameBuild.length !== 2) {
      throw new Error(
        `Playwright listed ${sameBuild.length} store cases with both servers from this tree, expected 2: ${sameBuild.join("; ")}`
      );
    }

    const assignments = join(
      process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? fixture,
      "dashboard-shards.json"
    );
    const regular = await listDashboardShards(shards, assignments, specs);
    const release = await Promise.all(
      phases.map(
        async ([label, flag, pattern, phaseSpecs, env]): Promise<Selection> => [
          label,
          await listCrossBuild(label, phaseSpecs, [flag, pattern], withBuildB(env)),
        ]
      )
    );
    const selections: Selection[] = [...release, ...regular];
    assertCasePartition([...declared, ...sameBuild], selections);
    for (const [label, cases] of selections) console.log(`${label}: ${cases.length}`);
    console.log(
      `${declared.length + sameBuild.length} cases of ${specs.join(", ")} each selected once across ${release.length} release labels and ${regular.length} regular dashboard shards`
    );
  } finally {
    await rm(fixture, { recursive: true, force: true });
  }
}
