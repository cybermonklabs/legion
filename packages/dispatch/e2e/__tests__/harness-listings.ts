/** Job: the table of listings that `test:harness` fills before Bun starts its rows. Callers read
 * these specs, so the warm step and rows run the same command under the same bound.
 *
 * Two raw listings run each time instead, each named by its file and the text of its config
 * argument: the `row-keys.config.ts` call in `shard-split-fixtures.test.ts`, whose reporter
 * writes to a new scratch path on each run, so a cached report would not write the companion
 * file; and the report gate's listing of the config of the tree it gates, which is not this one.
 */
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { laneArm, laneProjects } from "../../web/src/__tests__/reference-lane";
import { outOfDefaultProjectNames, pullRequestLaneProjects, tagged } from "../configurations";
import { harnessProcessCount } from "../harness-processes";
import type { BoundName } from "./bounded-subprocess";
import type { CacheLog } from "./listing-cache";
import { listing } from "./playwright-listing";

export const runtimeListingExceptions = [
  {
    file: "e2e/__tests__/shard-split-fixtures.test.ts",
    config: '"e2e/__tests__/fixtures/row-keys.config.ts"',
  },
  { file: "e2e/tools/report-gate.ts", config: "config" },
] as const;

const browserWorkflowPath = fileURLToPath(
  new URL("../../../../.github/workflows/dispatch-browser.yaml", import.meta.url)
);

type BrowserWorkflow = {
  jobs?: { shard?: { strategy?: { matrix?: Record<string, unknown> | null } } };
} | null;

/** A matrix with any other key, or with a hole in 1 to N, does not run these N shard legs. */
export function shardLegs(workflow: BrowserWorkflow): number {
  const matrix = workflow?.jobs?.shard?.strategy?.matrix;
  if (typeof matrix !== "object" || matrix === null) {
    throw new Error(`no jobs.shard.strategy.matrix in ${browserWorkflowPath}`);
  }
  const keys = Object.keys(matrix);
  if (keys.length !== 1 || keys[0] !== "shard") {
    throw new Error(
      `the shard job's matrix in ${browserWorkflowPath} holds ${keys.join(", ")}, not the one key shard`
    );
  }
  const listed = matrix.shard;
  if (
    !Array.isArray(listed) ||
    listed.length === 0 ||
    listed.some((leg, index) => leg !== index + 1)
  ) {
    throw new Error(
      `the shard matrix of ${browserWorkflowPath} is ${JSON.stringify(listed)}, not 1 to N`
    );
  }
  return listed.length;
}

export const browserWorkflow = Bun.YAML.parse(
  readFileSync(browserWorkflowPath, "utf8")
) as BrowserWorkflow;
export const legs = shardLegs(browserWorkflow);
export const fullArm = laneArm("full");
export const fullProjects = laneProjects(fullArm);

/** The attached spelling prevents Playwright's variadic `--project` from eating the next arg. */
function projectArguments(projects: readonly string[]): string[] {
  return projects.map((project) => `--project=${project}`);
}

type Command = {
  readonly configPath: string;
  readonly environment: Readonly<Record<string, string>>;
  readonly extra: readonly string[];
  readonly reporters: readonly string[];
  readonly bound: BoundName;
};

export type HarnessListing = Command & {
  readonly name: string;
  readonly readers: readonly string[];
};

const defaults: Command = {
  configPath: "e2e/playwright.config.ts",
  environment: {},
  extra: [],
  reporters: [],
  bound: "listing",
};

const specs: HarnessListing[] = [];
function define(
  name: string,
  readers: readonly string[],
  command?: Partial<Command>
): HarnessListing {
  const spec = { ...defaults, ...command, name, readers };
  specs.push(spec);
  return spec;
}

const shardReader = "e2e/__tests__/shard-split.test.ts";
const prReader = "e2e/__tests__/pull-request-lane.test.ts";
const configurationReader = "e2e/__tests__/row-configurations.test.ts";
const noBrowserReader = "e2e/__tests__/no-browser-rows.test.ts";
// The test starts the tool; both names select its listings.
const mapReaders = ["e2e/__tests__/row-map.test.ts", "e2e/tools/row-map.ts"];
const fixtureReaders = ["e2e/__tests__/shard-split-fixtures.test.ts"];

const requestedCount = process.env.DISPATCH_E2E_PROCESSES;
const ambientEnvironment: Command["environment"] =
  requestedCount === undefined ? {} : { DISPATCH_E2E_PROCESSES: requestedCount };
const ambientDefaultReaders = requestedCount === undefined ? [configurationReader] : [];
const outOfDefault = projectArguments(outOfDefaultProjectNames);
const pullRequest = [...projectArguments(pullRequestLaneProjects), "--grep", tagged("pr").source];
const twoProcesses = { DISPATCH_E2E_PROCESSES: "2" };
// A's own dist, as a path from packages/envoy (`webDistOf`, e2e/harness-processes.ts), names a B
// so the two-builds spec is listed; e2e/cross-build.multiprocess.e2e.ts refuses any other B dist
// that has no B binary beside it.
const twoProcessesWithBuildB = { ...twoProcesses, DISPATCH_E2E_WEB_DIST_B: "../dispatch/web/dist" };
const manifest = JSON.parse(
  readFileSync(new URL("../../package.json", import.meta.url), "utf8")
) as { scripts: Record<string, string> };
export const askCardCommand = manifest.scripts["e2e:ask-card:run"].split(/\s+/u);
const defaultListing = define("default", [
  shardReader,
  noBrowserReader,
  ...mapReaders,
  ...ambientDefaultReaders,
]);
const prListing = define("pull-request", [prReader, shardReader], { extra: pullRequest });
const clockListing = define(
  "clock-and-bus",
  [noBrowserReader, ...mapReaders, ...ambientDefaultReaders],
  {
    extra: outOfDefault,
  }
);
const twoProcessListing = define(
  "two-process",
  [noBrowserReader, ...(requestedCount === "2" ? [configurationReader] : [])],
  {
    environment: twoProcessesWithBuildB,
  }
);

export const listings = {
  default: defaultListing,
  pullRequest: prListing,
  clockAndBus: clockListing,
  twoProcess: twoProcessListing,
  twoProcessOidc: define("two-process-oidc", [noBrowserReader, configurationReader], {
    environment: { ...twoProcesses, DISPATCH_E2E_SIGNIN: "oidc" },
  }),
  // The shard test splits the same selection: the full arm filters by projects alone.
  full: define("full-lane", [prReader, shardReader], { extra: projectArguments(fullProjects) }),
  // The native ask-card command's selection, which the full lane must cover.
  askCard: define("ask-card", [prReader], { extra: askCardCommand.slice(4) }),
  reading: define("reading-walk", ["e2e/__tests__/reading-walk.test.ts"], {
    // The references lane's project and a path filter that does not match inbox-reading-pane.
    extra: [...projectArguments(["chromium"]), "e2e/reading-"],
  }),
  configurationDefault:
    requestedCount === undefined
      ? defaultListing
      : requestedCount === "2"
        ? twoProcessListing
        : define("configuration-default", [configurationReader], {
            environment: ambientEnvironment,
          }),
  configurationDoubled: define("configuration-doubled", [configurationReader], {
    configPath: "e2e/__tests__/fixtures/doubled-project.config.ts",
    environment: ambientEnvironment,
  }),
  configurationClockAndBus:
    harnessProcessCount !== 1
      ? undefined
      : requestedCount === undefined
        ? clockListing
        : define("configuration-clock-and-bus", [configurationReader], {
            environment: ambientEnvironment,
            extra: outOfDefault,
          }),
};

/** The report tag must change no project's listing in any job that sets it: each job's
 *  selection is listed with and without its tag. The sign-in job's untagged listing is the
 *  two-process OIDC one. */
const taggedJobs: readonly {
  name: string;
  tag: string;
  environment: Record<string, string>;
  projects: readonly string[];
  files?: readonly string[];
  untagged?: HarnessListing;
}[] = [
  { name: "visual", tag: "@job-visual", environment: {}, projects: ["visual", "visual-phone"] },
  {
    name: "embedder",
    tag: "@job-embedder",
    environment: { DISPATCH_E2E_EMBEDDER: "fake" },
    projects: ["chromium"],
    files: ["search-tiers"],
  },
  {
    name: "multiprocess",
    tag: "@job-multiprocess",
    environment: { DISPATCH_E2E_PROCESSES: "2", DISPATCH_E2E_EMBEDDER: "1" },
    projects: [],
  },
  {
    name: "multiprocess two-builds",
    tag: "@job-multiprocess",
    environment: { ...twoProcessesWithBuildB, DISPATCH_E2E_EMBEDDER: "1" },
    projects: [],
    files: ["two-builds.multiprocess"],
  },
  {
    name: "multiprocess sign-in",
    tag: "@job-multiprocess",
    environment: { ...twoProcesses, DISPATCH_E2E_SIGNIN: "oidc" },
    projects: [],
    untagged: listings.twoProcessOidc,
  },
];
export const taggedListings = taggedJobs.map(
  ({ name, tag, environment, projects, files = [], untagged }) => {
    const extra = [...projectArguments(projects), ...files];
    return {
      name,
      untagged:
        untagged ?? define(`untagged-${name}`, [configurationReader], { environment, extra }),
      tagged: define(`tagged-${name}`, [configurationReader], {
        environment: { ...environment, DISPATCH_E2E_REPORT_TAG: tag },
        extra,
      }),
    };
  }
);

function shards(
  whole: HarnessListing,
  count: number,
  readers: readonly string[]
): HarnessListing[] {
  return Array.from({ length: count }, (_, index) => {
    const leg = index + 1;
    return define(`${whole.name}-shard-${leg}`, readers, {
      configPath: whole.configPath,
      environment: whole.environment,
      extra: [...whole.extra, `--shard=${leg}/${count}`],
      reporters: ["./e2e/shard-reporter.ts"],
      bound: whole.bound,
    });
  });
}

export const shardSelections = [
  {
    name: "the default selection",
    whole: defaultListing,
    shards: shards(defaultListing, legs, [shardReader]),
  },
  {
    name: "the pull-request lane",
    whole: prListing,
    shards: shards(prListing, legs, [shardReader]),
  },
  {
    name: "the full lane",
    whole: listings.full,
    shards: shards(listings.full, legs, [shardReader]),
  },
];

const fixtureWhole = define("fixture-shard-groups", fixtureReaders, {
  configPath: "e2e/__tests__/fixtures/shard-groups.config.ts",
  bound: "fixturePlaywright",
});
export const fixtureSelection = {
  whole: fixtureWhole,
  shards: shards(fixtureWhole, 6, fixtureReaders),
};
export const harnessListings: readonly HarnessListing[] = specs;

export function readHarnessListing(from: string, spec: HarnessListing, log?: CacheLog) {
  return listing(from, spec.configPath, spec.environment, spec.extra, spec.reporters, spec.bound, {
    name: spec.name,
    log,
  });
}
