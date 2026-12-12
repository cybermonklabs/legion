/** Browser selections from the retained base arguments, listed over the same source tree as the
 *  delivered selections. A changed project, file filter or title path reports its exact delta.
 *  Fixtures record source arguments, not a fixed row count, so a new spec appears on both sides.
 */
import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { type Listing, projectsOnCommandLine } from "../configurations";
import { valuesTakenAt } from "../playwright-argv";
import { rowLimit, runBounded } from "./bounded-subprocess";
import baseLanes from "./fixtures/browser-lane-arguments.json";
import { listing, projectArguments, reportedRows } from "./playwright-listing";

const shardSuite = fileURLToPath(
  new URL("../../../../.github/scripts/dispatch-browser-shard-suite.sh", import.meta.url)
);
const aloneSuite = fileURLToPath(
  new URL("../../../../.github/scripts/dispatch-browser-alone-suite.sh", import.meta.url)
);
const dispatchPackageJson = JSON.parse(
  readFileSync(fileURLToPath(new URL("../../package.json", import.meta.url)), "utf8")
) as { scripts?: Record<string, string> };

const standInBunx = [
  "#!/usr/bin/env bash",
  'printf \'%s\\0\' "$@" > "$LANE_ARGV"',
  'echo "Running 0 tests using 1 worker"',
  "",
].join("\n");

const standInSampler = ["#!/bin/sh", "exit 0", ""].join("\n");

const captureRoots = temporaryDirectories("browser-lane-coverage");

async function captureSuiteArgv(
  name: string,
  scriptPath: string,
  args: readonly string[]
): Promise<string[]> {
  const root = captureRoots(name);
  const argvFile = join(root, "argv");
  const { code, named, stderr, stdout } = await runBounded({
    argv: [
      "bash",
      "-c",
      [
        "mkdir -p bin .github/scripts packages/dispatch runner",
        'printf "%s" "$STAND_IN_BUNX" > bin/bunx',
        'printf "%s" "$STAND_IN_SAMPLER" > .github/scripts/dispatch-browser-samples.sh',
        "chmod +x bin/bunx .github/scripts/dispatch-browser-samples.sh",
        'cd packages/dispatch && exec "$SUITE_SCRIPT" "$@"',
      ].join(" && "),
      "_",
      ...args,
    ],
    bound: "short",
    cwd: root,
    env: {
      GITHUB_WORKSPACE: root,
      HOME: process.env.HOME ?? "",
      LANE_ARGV: argvFile,
      PATH: `${join(root, "bin")}:${process.env.PATH ?? ""}`,
      RUNNER_TEMP: join(root, "runner"),
      STAND_IN_BUNX: standInBunx,
      STAND_IN_SAMPLER: standInSampler,
      SUITE_SCRIPT: scriptPath,
    },
    from: import.meta.url,
  });
  if (code !== 0) {
    throw new Error(`the suite capture ${named} exited ${code}:\n${stderr}\n${stdout}`);
  }
  if (!existsSync(argvFile)) {
    throw new Error(`the suite capture ${named} ran no bunx for ${name}`);
  }
  return readFileSync(argvFile, "utf8").split("\0").slice(0, -1);
}

const runOnlyOptions: Record<string, true> = {
  "--reporter": true,
  "--shard": true,
  "--workers": true,
  "-j": true,
};
const configOptions: Record<string, true> = { "--config": true, "-c": true };

function selectionOf(argv: readonly string[]): { arguments: string[]; config: string } {
  if (argv[0] !== "playwright" || argv[1] !== "test") {
    throw new Error(`not a playwright test command line: ${JSON.stringify(argv)}`);
  }
  const words = argv.slice(2);
  const kept: string[] = [];
  let config: string | undefined;
  for (let index = 0; index < words.length; index += 1) {
    const word = words[index] ?? "";
    const attached = word.startsWith("--") ? word.indexOf("=") : -1;
    const option = attached === -1 ? word : word.slice(0, attached);
    const taken = valuesTakenAt(words, index);
    if (configOptions[option]) {
      config = attached === -1 ? words[index + 1] : word.slice(attached + 1);
    } else if (!runOnlyOptions[option]) {
      kept.push(...words.slice(index, index + taken + 1));
    }
    index += taken;
  }
  if (config === undefined) {
    throw new Error(`a playwright test command line naming no config: ${JSON.stringify(argv)}`);
  }
  return { arguments: kept, config };
}

const kinds = ["project-argument", "project", "file", "row"] as const;
type LaneSets = Record<(typeof kinds)[number], string[]>;

function laneSets(selection: readonly string[], listed: Listing): LaneSets {
  const rows = reportedRows(listed);
  return {
    "project-argument": [...new Set(projectsOnCommandLine(selection))].sort(),
    project: [...new Set(rows.map((row) => row.project))].sort(),
    file: [...new Set(rows.map((row) => row.file))].sort(),
    row: [...new Set(rows.map((row) => row.id))].sort(),
  };
}

function differences(base: LaneSets, head: LaneSets) {
  return Object.fromEntries(
    kinds.map((kind) => {
      const inBase = new Set(base[kind]);
      const inHead = new Set(head[kind]);
      return [
        kind,
        {
          "base only": base[kind].filter((entry) => !inHead.has(entry)),
          "head only": head[kind].filter((entry) => !inBase.has(entry)),
        },
      ];
    })
  );
}

const emptyDifferences = Object.fromEntries(
  kinds.map((kind) => [kind, { "base only": [], "head only": [] }])
);

test.each(Object.entries(baseLanes.shardLanes))(
  "shard lane %s selects the projects, files and rows its base lane did",
  async (lane, baseArgv) => {
    const argv = await captureSuiteArgv(`shard-${lane}`, shardSuite, ["1", lane, "100", "6"]);
    const baseSelection = selectionOf(baseArgv);
    const headSelection = selectionOf(argv);
    const environment = { CI: "true", TMPDIR: tmpdir() };
    const baseListed = listing(
      import.meta.url,
      baseSelection.config,
      environment,
      baseSelection.arguments
    );
    const [baseListing, headListing] = await Promise.all([
      baseListed,
      Bun.deepEquals(baseSelection, headSelection)
        ? baseListed
        : listing(import.meta.url, headSelection.config, environment, headSelection.arguments),
    ]);
    const baseSets = laneSets(baseSelection.arguments, baseListing);
    const headSets = laneSets(headSelection.arguments, headListing);
    expect(baseSets.row.length, `${lane} base lane lists rows`).toBeGreaterThan(0);
    expect(differences(baseSets, headSets)).toEqual(emptyDifferences);
    expect(argv, `${lane} worker count, shard count and retry arguments`).toEqual(baseArgv);
    for (const kind of kinds) {
      for (const entry of headSets[kind])
        console.log(`browser lane coverage: ${lane} ${kind} ${entry}`);
    }
  },
  rowLimit("short", { atOnce: ["listing", "listing"] })
);

test(
  "alone projects keep their one-worker selection and single-leg scripts stay intact",
  async () => {
    for (const project of baseLanes.aloneProjects) {
      const argv = await captureSuiteArgv(`alone-${project}`, aloneSuite, [project, "100"]);
      expect(argv).toEqual([
        "playwright",
        "test",
        "--config",
        "e2e/playwright.config.ts",
        ...projectArguments([project]),
        "--workers=1",
        "--reporter=list,blob,./e2e/failure-reporter.ts",
      ]);
    }
    const aloneArgs = projectArguments(baseLanes.aloneProjects);
    const aloneListing = await listing(
      import.meta.url,
      "e2e/playwright.config.ts",
      { TMPDIR: tmpdir() },
      aloneArgs
    );
    const aloneSets = laneSets(aloneArgs, aloneListing);
    expect(aloneSets.project).toEqual([...baseLanes.aloneProjects].sort());
    expect(aloneSets.row.length).toBeGreaterThan(0);

    for (const [scriptName, expected] of Object.entries(baseLanes.singleLegScripts)) {
      expect(dispatchPackageJson.scripts?.[scriptName]).toBe(expected);
    }
  },
  rowLimit("short", { atOnce: ["listing"] })
);

type SingleLeg = {
  name: string;
  arguments: string[];
  environment: Record<string, string>;
};

const singleLegs: SingleLeg[] = [
  {
    name: "embedder",
    arguments: [...projectArguments(["chromium"]), "search-tiers"],
    environment: { DISPATCH_E2E_EMBEDDER: "fake" },
  },
  {
    name: "ask-card",
    arguments: baseLanes.singleLegScripts["e2e:ask-card:run"].split(" ").slice(4),
    environment: {},
  },
  {
    name: "multiprocess",
    arguments: [],
    environment: { DISPATCH_E2E_PROCESSES: "2", DISPATCH_E2E_EMBEDDER: "1" },
  },
  {
    name: "multiprocess-two-builds",
    arguments: ["two-builds.multiprocess"],
    environment: {
      DISPATCH_E2E_PROCESSES: "2",
      DISPATCH_E2E_EMBEDDER: "1",
      DISPATCH_E2E_WEB_DIST_B: "/listing-only-previous-build",
    },
  },
  {
    name: "multiprocess-signin",
    arguments: [],
    environment: { DISPATCH_E2E_PROCESSES: "2", DISPATCH_E2E_SIGNIN: "oidc" },
  },
  {
    name: "visual",
    arguments: projectArguments(["visual", "visual-phone"]),
    environment: {},
  },
];

test.each(singleLegs)(
  "$name lists its exact projects, files, title paths and retry policy",
  async (leg) => {
    const report = await listing(
      import.meta.url,
      "e2e/playwright.config.ts",
      { ...leg.environment, CI: "true", TMPDIR: tmpdir() },
      leg.arguments
    );
    const rows = reportedRows(report);
    expect(rows.length).toBeGreaterThan(0);
    const configuration = report.config as {
      projects?: { name?: string; retries?: number }[];
      workers?: number;
    };
    expect(configuration.workers).toBe(1);
    for (const project of configuration.projects ?? []) {
      if (!rows.some((row) => row.project === project.name)) continue;
      const zeroRetries = leg.name.startsWith("multiprocess") || leg.name === "visual";
      expect(project.retries, `${leg.name} ${project.name} retries`).toBe(zeroRetries ? 0 : 1);
    }
    for (const row of rows) console.log(`browser lane coverage: ${leg.name} row ${row.id}`);
  },
  rowLimit("listing")
);
