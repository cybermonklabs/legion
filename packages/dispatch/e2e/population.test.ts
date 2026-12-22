// The population index (//packages/dispatch:e2e_population) is what every check of the browser
// suite counts targets from, so a spec that no target runs, or a target whose projects are not
// the ones its runner selects, is a check reading a population that is not the suite. These tests
// hold the index to this package's spec files, to the lane projects of
// .github/scripts/dispatch-browser-shard-suite.sh, and to the projects each step target's own
// runner names. Playwright's listings also hold the layout shards to the rows they partition.
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { rowLimit } from "./__tests__/bounded-subprocess";
import { listing, projectArguments } from "./__tests__/playwright-listing";
import {
  type ListedRow,
  nestingLayoutProjectName,
  nestingLayoutSpecs,
  rowsOfListing,
  verifiedGithubSpecs,
} from "./configurations";
import { specFiles } from "./no-browser-rows";

/** packages/dispatch, the directory the index names paths from. */
const packageDir = fileURLToPath(new URL("..", import.meta.url));

/** The index as the rule writes it, beside this package in the target's copy. */
type Population = {
  readonly targets: readonly {
    readonly label: string;
    readonly projects: readonly string[];
    readonly specs: readonly string[];
    readonly stack: string;
    readonly tags: readonly string[];
  }[];
  readonly specs: readonly {
    readonly reason: string | null;
    readonly spec: string;
    readonly targets: readonly string[];
  }[];
};

/** The step targets the index gives projects that no command of theirs names, each with the
 *  runner that selects them: a package.json script, or a script of this package. The index's
 *  projects for such a target are the `--project=` names of that runner, and a target the index
 *  holds that is missing here fails the test rather than going unchecked. */
const stepRunners: Record<string, string> = {
  "//packages/dispatch:e2e_cross_build_previous": "script:e2e:multiprocess:run",
  "//packages/dispatch:e2e_embedder": "script:e2e:embedder:run",
  "//packages/dispatch:e2e_multiprocess": "script:e2e:multiprocess:run",
  "//packages/dispatch:e2e_multiprocess_witness": "script:e2e:multiprocess:run",
  "//packages/dispatch:e2e_verified_github": "file:e2e/verified-github-run.sh",
  "//packages/dispatch:e2e_visual": "file:e2e/visual-run.sh",
};

/** The projects a two-process run takes, which its runner names in no `--project`: the config's
 *  `multiprocessProjects`. A run under DISPATCH_E2E_PROCESSES=2 selects these alone; a runner that
 *  names no project and is no two-process run selects projects this test does not know. */
const twoProcessProjects = ["chromium"];

/** The spec files e2e/playwright.config.ts runs only under an environment variable, each with the
 *  assignments that admit it and the text of the config's gate. A target whose data names such a
 *  spec and whose own command sets none of them never runs it, and an index that placed the spec
 *  under it would give the spec a target no run has. */
const gatedSpecs: readonly {
  readonly matches: (spec: string) => boolean;
  readonly gate: string;
  readonly admits: readonly string[];
}[] = [
  {
    admits: ["DISPATCH_E2E_TWO_PROCESS_WITNESS=1", "DISPATCH_E2E_WITNESS=1"],
    gate: 'process.env.DISPATCH_E2E_TWO_PROCESS_WITNESS === "1" || process.env.DISPATCH_E2E_WITNESS === "1"',
    matches: (spec) => spec === "e2e/concurrent-witness.multiprocess.e2e.ts",
  },
  {
    admits: ["DISPATCH_E2E_SIGNIN=oidc"],
    gate: 'testMatch: harnessSignIn === "oidc" ? [signInSpecs, verifiedGithubSpecs]',
    matches: (spec) => verifiedGithubSpecs.test(`/${spec}`),
  },
];

/** Every project `text` names with `--project=<name>`, once each, in the order it first names
 *  them: a command that runs Playwright several times names its project in each run. */
function projectsNamed(text: string): string[] {
  return [
    ...new Set([...text.matchAll(/--project=([a-z][a-z0-9-]*)/gu)].map((match) => match[1] ?? "")),
  ];
}

/** The text of the BUILD rule named `target`, from the line that names it to the line that closes
 *  the rule: what the target's own command names is in it. A target the file does not hold is a
 *  reading of nothing, so it answers undefined and the caller fails rather than passing. */
function buildBlock(build: string, target: string): string | undefined {
  const start = build.indexOf(`name = "${target}"`);
  if (start < 0) return undefined;
  const end = build.indexOf("\n)\n", start);
  return end < 0 ? undefined : build.slice(start, end);
}

/** The text of what the target named `target` runs: its BUILD rule, and each script of this
 *  package that its `command` names, since a command that hands its run to a script
 *  (e2e/verified-github-run.sh) sets the run's environment there. A named script this package
 *  does not hold throws rather than reading as a command that sets nothing. */
function commandText(target: string): string {
  const block = buildBlock(buildFile, target) ?? "";
  const command = /\n {4}command = ([\s\S]*?)(?:\n {4}[a-z_]+ = |$)/u.exec(block)?.[1] ?? "";
  const named = [...command.matchAll(/"(e2e\/[\w./-]+\.sh)"/gu)];
  const scripts = named.map(([, script]) => readFileSync(join(packageDir, script ?? ""), "utf8"));
  return [block, ...scripts].join("\n");
}

/** The index at `path`, refused where it is not the two lists the rule writes: a test that read
 *  a shape of its own would count over nothing and pass. */
function readPopulation(path: string): Population {
  const value: unknown = JSON.parse(readFileSync(path, "utf8"));
  if (
    typeof value !== "object" ||
    value === null ||
    !("targets" in value) ||
    !("specs" in value) ||
    !Array.isArray(value.targets) ||
    !Array.isArray(value.specs)
  ) {
    throw new Error(`${path} is no population index: it holds no targets list and specs list`);
  }
  return value as Population;
}

/** This package's scripts, which name the projects of a target that runs one of them. */
function readScripts(path: string): Record<string, string> {
  const value: unknown = JSON.parse(readFileSync(path, "utf8"));
  if (typeof value !== "object" || value === null || !("scripts" in value)) {
    throw new Error(`${path} holds no scripts, so this test read no runner`);
  }
  return value.scripts as Record<string, string>;
}

/** The projects `.github/scripts/dispatch-browser-shard-suite.sh` runs for `lane` and `stack`:
 *  the `--project` names of its one `projects="..."` assignment, the full lane's, split by the
 *  script's own rule that a `stub*` project is the stub stack's and every other project the real
 *  stack's. The script runs the full lane alone, so another lane, an assignment the script does not
 *  make exactly once, or one that names no project is a reading of nothing, and it throws rather
 *  than answering an empty list. */
function suiteProjects(script: string, lane: string, stack: string): string[] {
  if (lane !== "full") {
    throw new Error(
      `dispatch-browser-shard-suite.sh runs the full lane alone, so it holds no projects for the ${lane} lane`
    );
  }
  const assignments = [...script.matchAll(/^projects="([^"]*)"/gmu)];
  if (assignments.length !== 1) {
    throw new Error(
      `dispatch-browser-shard-suite.sh assigns projects="..." ${assignments.length} times, not ` +
        "once, so this test read no project for the full lane"
    );
  }
  const named = projectsNamed(assignments[0]?.[1] ?? "");
  if (named.length === 0) {
    throw new Error("the full lane's projects assignment names no project, so this test read none");
  }
  return named.filter((project) =>
    stack === "stub" ? project.startsWith("stub") : !project.startsWith("stub")
  );
}

const population = readPopulation(join(packageDir, "e2e_population.json"));
const suiteScript = readFileSync(
  join(packageDir, "../../.github/scripts/dispatch-browser-shard-suite.sh"),
  "utf8"
);
const scripts = readScripts(join(packageDir, "package.json"));
const buildFile = readFileSync(join(packageDir, "BUILD.bazel"), "utf8");
const layoutProject = /^_LAYOUT_PROJECT = "([^"]+)"$/mu.exec(buildFile)?.[1];
const layoutParts = Number(/^_LAYOUT_PARTS = ([1-9][0-9]*)$/mu.exec(buildFile)?.[1]);

test("the index holds targets and specs, so a count over it counts something", () => {
  expect(
    population.targets.length,
    "the index holds no target: a check that counted its targets counted nothing"
  ).toBeGreaterThan(0);
  expect(
    population.specs.length,
    "the index holds no spec file: a check that counted its specs counted nothing"
  ).toBeGreaterThan(0);
});

test("every browser spec file of this package is in the index, with a target or a reason", () => {
  const onDisk = specFiles(join(packageDir, "e2e")).map((spec) => `e2e/${spec}`);
  expect(
    onDisk.length,
    "this package holds no e2e/**/*.e2e.ts, so this test read nothing"
  ).toBeGreaterThan(0);
  const indexed = new Map(population.specs.map((entry) => [entry.spec, entry]));
  const missing = onDisk.filter((spec) => !indexed.has(spec));
  expect(
    missing,
    "each of these spec files is in no entry of the population index: add it to a target of " +
      "packages/dispatch/BUILD.bazel, or to its _ON_DEMAND_SPECS with the reason no CI target runs it"
  ).toEqual([]);
  const stray = [...indexed.keys()].filter((spec) => !onDisk.includes(spec));
  expect(stray, "the index names these spec files, which this package does not hold").toEqual([]);
  const unrun = population.specs
    .filter((entry) => entry.targets.length === 0 && !entry.reason)
    .map((entry) => entry.spec);
  expect(
    unrun,
    "no CI target runs each of these spec files and the index gives no reason: add the spec to a " +
      "target of packages/dispatch/BUILD.bazel, or its reason to _ON_DEMAND_SPECS there"
  ).toEqual([]);
  const bothWays = population.specs
    .filter((entry) => entry.targets.length > 0 && entry.reason)
    .map((entry) => entry.spec);
  expect(bothWays, "these spec files have both a target and an on-demand reason").toEqual([]);
});

test("every target of the index runs a spec the index holds, both ways", () => {
  const specs = new Map(population.specs.map((entry) => [entry.spec, entry.targets]));
  const empty = population.targets
    .filter((target) => target.specs.length === 0)
    .map((t) => t.label);
  expect(
    empty,
    "these targets of the index run no spec file: a target that runs none belongs in no population"
  ).toEqual([]);
  const unpaired: string[] = [];
  for (const target of population.targets) {
    for (const spec of target.specs) {
      const targets = specs.get(spec);
      if (targets === undefined)
        unpaired.push(`${target.label} runs ${spec}, which is in no spec entry`);
      else if (!targets.includes(target.label)) {
        unpaired.push(`${target.label} runs ${spec}, whose entry does not name it`);
      }
    }
  }
  for (const entry of population.specs) {
    for (const label of entry.targets) {
      const target = population.targets.find((candidate) => candidate.label === label);
      if (target === undefined)
        unpaired.push(`${entry.spec} names ${label}, which is in no target entry`);
      else if (!target.specs.includes(entry.spec)) {
        unpaired.push(`${entry.spec} names ${label}, whose entry does not run it`);
      }
    }
  }
  expect(unpaired, "the index's two sides disagree").toEqual([]);
});

test("each target carries one identity, as the CI selection reads it", () => {
  const faults: string[] = [];
  for (const target of population.targets) {
    const lanes = target.tags.filter((tag) => tag.startsWith("e2e-lane:"));
    const shards = target.tags.filter((tag) => tag.startsWith("e2e-shard:"));
    const projects = target.tags.filter((tag) => tag.startsWith("e2e-project:"));
    if (projects.length > 0 && (lanes.length > 0 || shards.length > 0)) {
      faults.push(`${target.label} carries both a project identity and a lane identity`);
    }
    if (lanes.length !== shards.length || lanes.length > 1 || projects.length > 1) {
      faults.push(`${target.label} carries ${target.tags.join(" ")}, which is no single identity`);
    }
    if (!["real", "stub"].includes(target.stack)) {
      faults.push(`${target.label} has stack ${target.stack}, which is neither real nor stub`);
    }
    if (target.projects.length === 0) faults.push(`${target.label} names no Playwright project`);
  }
  expect(faults, "the identity tags targets.py reads must be one per target").toEqual([]);
});

test("each target's projects are the ones its runner selects", () => {
  const faults: string[] = [];
  for (const target of population.targets) {
    const lane = target.tags.find((tag) => tag.startsWith("e2e-lane:"))?.slice("e2e-lane:".length);
    const project = target.tags.find((tag) => tag.startsWith("e2e-project:"));
    let expected: string[];
    // The layout lane's project is explicit in its Bazel target's command.
    if (lane === "layout") {
      expected = [nestingLayoutProjectName];
      if (target.stack !== "real") faults.push(`${target.label} must run a real stack`);
    } else if (lane !== undefined) expected = suiteProjects(suiteScript, lane, target.stack);
    else if (project !== undefined) expected = [project.slice("e2e-project:".length)];
    else {
      const block = buildBlock(buildFile, target.label.split(":")[1] ?? "");
      const own = block === undefined ? [] : projectsNamed(block);
      const runner = stepRunners[target.label];
      if (own.length > 0) {
        expected = own;
      } else if (runner === undefined) {
        faults.push(
          `${target.label} has no identity tag, its own command in BUILD.bazel names no project, ` +
            "and this test's stepRunners holds no runner for it: name the script that selects its " +
            "projects there, so its index entry is checked"
        );
        continue;
      } else {
        const text = runner.startsWith("script:")
          ? (scripts[runner.slice("script:".length)] ?? "")
          : readFileSync(join(packageDir, runner.slice("file:".length)), "utf8");
        if (text === "") {
          faults.push(
            `${target.label}'s runner ${runner} is empty or missing, so this test read no project`
          );
          continue;
        }
        const named = projectsNamed(text);
        if (named.length > 0) expected = named;
        else if (text.includes("DISPATCH_E2E_PROCESSES=2")) expected = twoProcessProjects;
        else {
          faults.push(
            `${target.label}'s runner ${runner} names no project and is no two-process run, so this test cannot tell its projects`
          );
          continue;
        }
      }
    }
    if (JSON.stringify([...target.projects].sort()) !== JSON.stringify([...expected].sort())) {
      faults.push(
        `${target.label} runs ${expected.join(", ") || "no project"} and the index says ` +
          `${target.projects.join(", ")}`
      );
    }
  }
  expect(
    faults,
    "the index's projects come from _LANE_PROJECTS and _STEP_PROJECTS of e2e/population.bzl: " +
      "change them there to match the runner"
  ).toEqual([]);
});

test(
  "the layout shards together list every nesting-layout row once, and no other group lists one",
  async () => {
    expect(layoutProject).toBe(nestingLayoutProjectName);
    expect(layoutParts).toBeGreaterThan(1);
    const parts = Array.from({ length: layoutParts }, (_, index) => index + 1);
    const layoutTargets = population.targets.filter((target) =>
      target.tags.includes("e2e-lane:layout")
    );
    expect(layoutTargets.map((target) => target.label).sort()).toEqual(
      parts.map((part) => `//packages/dispatch:e2e_layout_shard_${part}`).sort()
    );

    const fileOf = (row: ListedRow) => (row.file.startsWith("e2e/") ? row.file : `e2e/${row.file}`);
    const rowKey = (row: ListedRow) => JSON.stringify([row.project, fileOf(row), row.title]);
    const inLayoutFile = (row: ListedRow) => nestingLayoutSpecs.test(row.file);
    const list = (args: string[] = [], reporters: string[] = []) =>
      listing(import.meta.url, "e2e/playwright.config.ts", {}, args, reporters);
    const [defaultListing, fullListing, shards] = await Promise.all([
      list(),
      list(
        projectArguments([
          ...suiteProjects(suiteScript, "full", "real"),
          ...suiteProjects(suiteScript, "full", "stub"),
        ])
      ),
      Promise.all(
        parts.map((part) => {
          const target = layoutTargets.find(
            (target) => target.label === `//packages/dispatch:e2e_layout_shard_${part}`
          );
          if (target === undefined) throw new Error(`no layout shard ${part} in the population`);
          return list(
            [
              ...projectArguments(target.projects),
              `--shard=${part}/${layoutParts}`,
              ...target.specs,
            ],
            ["./e2e/shard-reporter.ts"]
          ).then(rowsOfListing);
        })
      ),
    ]);
    const rows = rowsOfListing(defaultListing);
    const layout = rows.filter((row) => row.project === nestingLayoutProjectName);
    expect(layout.length).toBeGreaterThan(0);
    expect(layout.filter((row) => !inLayoutFile(row)).map(rowKey)).toEqual([]);
    const files = [...new Set(layout.map(fileOf))].sort();
    for (const target of layoutTargets)
      expect([...target.specs].sort(), target.label).toEqual(files);
    const expected = layout.map(rowKey).sort();
    expect(new Set(expected).size).toBe(expected.length);
    expect(rows.filter(inLayoutFile).map(rowKey).sort()).toEqual(expected);
    for (const shard of shards) expect(shard.length).toBeGreaterThan(0);
    expect(shards.flat().map(rowKey).sort()).toEqual(expected);
    expect(
      rowsOfListing(fullListing)
        .filter((row) => inLayoutFile(row) || row.project === nestingLayoutProjectName)
        .map(rowKey)
    ).toEqual([]);
  },
  rowLimit("listing")
);

// A target whose data names a spec the config runs only under an environment variable, and whose
// command never sets it, never runs that spec: the index would still give the spec that target, so
// "every spec has a target" could not fail when the target that does run it drops it.
test("a spec the config runs only under an environment variable is in the index only under targets whose command sets it", () => {
  const config = readFileSync(join(packageDir, "e2e/playwright.config.ts"), "utf8");
  const faults: string[] = [];
  for (const { admits, gate, matches } of gatedSpecs) {
    if (!config.includes(gate)) {
      faults.push(
        `e2e/playwright.config.ts no longer holds the gate ${JSON.stringify(gate)}: update gatedSpecs`
      );
    }
    const gated = population.specs.filter((entry) => matches(entry.spec));
    if (gated.length === 0)
      faults.push(`no spec of the index matches the gate admitted by ${admits.join(" or ")}`);
    for (const entry of gated) {
      if (entry.targets.length === 0) faults.push(`${entry.spec} has no target in the index`);
      for (const label of entry.targets) {
        const block = commandText(label.split(":")[1] ?? "");
        if (!admits.some((assignment) => block.includes(assignment))) {
          faults.push(
            `the index places ${entry.spec} under ${label}, whose command in BUILD.bazel, with the scripts it runs, sets none of ${admits.join(", ")}, so it never runs the spec`
          );
        }
      }
    }
  }
  expect(faults).toEqual([]);
});
