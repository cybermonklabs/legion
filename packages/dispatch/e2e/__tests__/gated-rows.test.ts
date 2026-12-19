/** The rows the default runs leave out until a command names its own run, held from outside
 *  e2e/playwright.config.ts (packages/dispatch/e2e/README.md, "The Playwright configuration",
 *  the paragraphs of `parityReopenRow` and of the two-process gates). The variables each command
 *  sets and the rows they run are written here, in `gates`, and never read from the config, so a
 *  gate the config draws wider or narrower than this table, one it keys on another variable, and a
 *  spec file it drops from a default run each fail a row below.
 *
 *  Each default run is listed as CI runs it, the full lane's projects (the `full)` arm of
 *  .github/scripts/dispatch-browser-shard-suite.sh) and the multiprocess job's two-process run,
 *  once with no gate's variable and once with every gate's. The second is what the config selects
 *  for the commands that set them; the first must be the second less the gated rows alone.
 */
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { laneArm, laneProjects } from "../../web/src/__tests__/shard-lanes";
import {
  type ListedRow,
  type Listing,
  rowsOfListing,
  verifiedGithubSpecs,
} from "../configurations";
import { rowLimit } from "./bounded-subprocess";
import { listing, projectArguments, retained } from "./playwright-listing";

type Run = "full lane" | "two processes";

type Gate = {
  readonly run: Run;
  /** The spec file, as a listing names it. */
  readonly file: string;
  /** The rows of the file the gate holds where it holds only some of them, which this gate then
   *  holds in place of the file's gate with no title. */
  readonly title?: RegExp;
  /** Each set of variables with which a command runs those rows. */
  readonly names: readonly Readonly<Record<string, string>>[];
  /** Listed on its own file alone: DISPATCH_E2E_BINARY_B makes
   *  e2e/cross-build.multiprocess.e2e.ts read B's dist as it loads, which a listing has none of. */
  readonly alone?: true;
};

const frozenBase = { DISPATCH_E2E_BINARY_B: "/gated-rows/base/envoy-dispatch" };

const gates: readonly Gate[] = [
  {
    run: "full lane",
    file: "inbox-thread-parity.e2e.ts",
    title: /^R4: a reopen in one document /,
    names: [
      { DISPATCH_E2E_THREAD_PARITY_BUILD: "base" },
      {
        DISPATCH_E2E_THREAD_PARITY_BASE_RESULTS: "/gated-rows/base-results",
        DISPATCH_E2E_THREAD_PARITY_FROZEN_BASE: "0".repeat(40),
      },
    ],
  },
  // A's own dist, as a path from packages/envoy: e2e/cross-build.multiprocess.e2e.ts refuses
  // another dist with no B binary beside it.
  {
    run: "two processes",
    file: "two-builds.multiprocess.e2e.ts",
    names: [{ DISPATCH_E2E_WEB_DIST_B: "../dispatch/web/dist" }],
  },
  {
    run: "two processes",
    file: "concurrent-witness.multiprocess.e2e.ts",
    names: [{ DISPATCH_E2E_TWO_PROCESS_WITNESS: "1" }],
  },
  {
    run: "two processes",
    file: "inbox-ask-view-moves.multiprocess.e2e.ts",
    names: [{ INBOX_ASK_MOVES: "on" }],
  },
  {
    run: "two processes",
    file: "inbox-open-forced.multiprocess.e2e.ts",
    names: [{ INBOX_OPEN_FORCED: "on" }],
  },
  {
    run: "two processes",
    file: "inbox-open-press.multiprocess.e2e.ts",
    names: [{ INBOX_OPEN_PRESS_OUT: "/gated-rows/press" }],
  },
  {
    run: "two processes",
    file: "inbox-thread-old-client.multiprocess.e2e.ts",
    names: [frozenBase],
    alone: true,
  },
  {
    run: "two processes",
    file: "inbox-thread-old-client.multiprocess.e2e.ts",
    title: /(one-pair native-paint refresh|one-add candidate\/base|one-add identical-build) probe$/,
    names: [{ ...frozenBase, DISPATCH_E2E_THREAD_PAINT_PROBE: "1" }],
    alone: true,
  },
  {
    run: "two processes",
    file: "inbox-thread-old-client.multiprocess.e2e.ts",
    title: /native-paint calibration$/,
    names: [{ ...frozenBase, DISPATCH_E2E_THREAD_PAINT_CALIBRATION: "1" }],
    alone: true,
  },
];

const runs: readonly Run[] = ["full lane", "two processes"];
const fullLaneArguments = projectArguments(laneProjects(laneArm("full")));
const runEnvironment = (run: Run): Record<string, string> =>
  run === "two processes" ? { DISPATCH_E2E_PROCESSES: "2" } : {};
const runArguments = (run: Run): string[] => (run === "full lane" ? fullLaneArguments : []);
const gatesOf = (run: Run) => gates.filter((gate) => gate.run === run);

/** The gate that holds `row`: a gate of its file whose title it matches, else the file's gate with
 *  no title, else none, for a row every run of the file lists. */
function heldBy(run: Run, row: Pick<ListedRow, "file" | "title">): Gate | undefined {
  const ofFile = gatesOf(run).filter((gate) => gate.file === row.file);
  return (
    ofFile.find((gate) => gate.title?.test(row.title)) ??
    ofFile.find((gate) => gate.title === undefined)
  );
}

/** The rows of `rows`, a selection with every gate open, that a command with `environment` runs:
 *  each row no gate holds, and each row of a gate one of whose sets of variables it holds whole. */
function listedUnder(
  run: Run,
  rows: readonly ListedRow[],
  environment: Readonly<Record<string, string>>
): ListedRow[] {
  return rows.filter((row) => {
    const gate = heldBy(run, row);
    return (
      gate === undefined ||
      gate.names.some((names) =>
        Object.entries(names).every(([name, value]) => environment[name] === value)
      )
    );
  });
}

/** The rows one side lists and the other does not, each by its key, sorted. */
function difference(listed: readonly ListedRow[], expected: readonly ListedRow[]) {
  const rowKey = (row: ListedRow) => JSON.stringify([row.project, row.file, row.title]);
  const listedKeys = new Set(listed.map(rowKey));
  const expectedKeys = new Set(expected.map(rowKey));
  return {
    missing: [...expectedKeys].filter((key) => !listedKeys.has(key)).sort(),
    unexpected: [...listedKeys].filter((key) => !expectedKeys.has(key)).sort(),
  };
}

/** Every gate's first set of variables, but those of a gate listed alone. */
function everyGateOpen(run: Run): Record<string, string> {
  return Object.assign(
    runEnvironment(run),
    ...gatesOf(run)
      .filter((gate) => gate.alone !== true)
      .map((gate) => gate.names[0])
  );
}

/** Each default run listed under the variables `environment` gives it. */
const listedRuns = (
  environment: (run: Run) => Record<string, string>
): Record<Run, Promise<Listing>> => ({
  "full lane": retained(
    listing(
      import.meta.url,
      "e2e/playwright.config.ts",
      environment("full lane"),
      fullLaneArguments
    )
  ),
  "two processes": retained(
    listing(import.meta.url, "e2e/playwright.config.ts", environment("two processes"))
  ),
});
const closed = listedRuns(runEnvironment);
const open = listedRuns(everyGateOpen);
/** Each file of a gate listed alone, with every gate of that file open. */
const aloneFiles = [
  ...new Set(gates.filter((gate) => gate.alone === true).map((gate) => gate.file)),
];
const alone = aloneFiles.map((file) => {
  const ofFile = gates.filter((gate) => gate.file === file);
  const run = ofFile[0].run;
  return {
    file,
    run,
    listed: retained(
      listing(
        import.meta.url,
        "e2e/playwright.config.ts",
        Object.assign(runEnvironment(run), ...ofFile.map((gate) => gate.names[0])),
        [...runArguments(run), `e2e/${file}`]
      )
    ),
  };
});
/** Each gate's own variables, one set at a time, on the gate's file alone. */
const byGate = gates.flatMap((gate) =>
  gate.names.map((names) => ({
    gate,
    names,
    listed: retained(
      listing(
        import.meta.url,
        "e2e/playwright.config.ts",
        { ...runEnvironment(gate.run), ...names },
        [...runArguments(gate.run), `e2e/${gate.file}`]
      )
    ),
  }))
);

/** What a run lists with every gate open, the files of the gates listed alone included. */
async function everyGateOpenRows(run: Run): Promise<ListedRow[]> {
  const listings: Listing[] = [
    await open[run],
    ...(await Promise.all(alone.filter((entry) => entry.run === run).map((entry) => entry.listed))),
  ];
  return listings.flatMap(rowsOfListing);
}

const listingCount = 2 * runs.length + alone.length + byGate.length;
const allListings = rowLimit({ atOnce: Array.from({ length: listingCount }, () => "listing") });

test(
  "with no gate's variable each default run lists what every gate open lists, less the gated rows alone",
  async () => {
    for (const run of runs) {
      const everyOpen = await everyGateOpenRows(run);
      const closedRows = rowsOfListing(await closed[run]);
      expect(closedRows.length, `${run}: rows listed with no gate's variable`).toBeGreaterThan(0);
      expect(
        difference(closedRows, listedUnder(run, everyOpen, {})),
        `${run}: the rows listed with no gate's variable, against every gate open less the gated rows`
      ).toEqual({ missing: [], unexpected: [] });
    }
  },
  allListings
);

test(
  "each gate's own variables list the rows it holds, and no row of a gate they do not name",
  async () => {
    for (const run of runs) {
      const everyOpen = await everyGateOpenRows(run);
      for (const gate of gatesOf(run)) {
        expect(
          everyOpen.filter((row) => heldBy(run, row) === gate).length,
          `${run}: rows of ${gate.file}${gate.title ? ` matching ${gate.title}` : ""} with every gate open`
        ).toBeGreaterThan(0);
      }
    }
    for (const { gate, names, listed } of byGate) {
      const everyOpen = (await everyGateOpenRows(gate.run)).filter((row) => row.file === gate.file);
      expect(
        difference(rowsOfListing(await listed), listedUnder(gate.run, everyOpen, names)),
        `${gate.run}: ${gate.file} listed with ${Object.keys(names).join(" and ")} alone`
      ).toEqual({ missing: [], unexpected: [] });
    }
  },
  allListings
);

const e2eDirectory = fileURLToPath(new URL("..", import.meta.url));
const specFiles = [...new Bun.Glob("**/*.e2e.ts").scanSync({ cwd: e2eDirectory })].sort();
/** The files the spec groups leave to the step targets (e2e/browser-step-specs.bzl), which the
 *  full lane's projects do not select. */
const stepSpecs = new Set(
  [
    ...readFileSync(new URL("../browser-step-specs.bzl", import.meta.url), "utf8").matchAll(
      /"e2e\/([^"]+\.e2e\.ts)"/gu
    ),
  ].map((match) => match[1])
);
/** The files every row of which a gate holds. */
const wholeFileGated = new Set(
  gates.flatMap((gate) => (gate.title === undefined ? [gate.file] : []))
);
/** The files each run selects with no gate's variable, read from the directory: the full lane's,
 *  every spec but the two-process files and the step targets'; the two-process run's, every
 *  two-process file but the OIDC profile's sign-in and verified GitHub specs. Both less the files
 *  every row of which a gate holds. */
const expectedFiles: Record<Run, string[]> = {
  "full lane": specFiles.filter(
    (file) =>
      !file.endsWith(".multiprocess.e2e.ts") && !stepSpecs.has(file) && !wholeFileGated.has(file)
  ),
  "two processes": specFiles.filter(
    (file) =>
      file.endsWith(".multiprocess.e2e.ts") &&
      file !== "signin.multiprocess.e2e.ts" &&
      !verifiedGithubSpecs.test(`/${file}`) &&
      !wholeFileGated.has(file)
  ),
};

test(
  "with no gate's variable each default run selects every spec file of the directory but the gated ones",
  async () => {
    expect(stepSpecs.size).toBeGreaterThan(0);
    for (const run of runs) {
      const listed = [...new Set(rowsOfListing(await closed[run]).map((row) => row.file))].sort();
      expect(expectedFiles[run].length, `${run}: spec files expected`).toBeGreaterThan(0);
      expect(listed, `${run}: the spec files listed with no gate's variable`).toEqual(
        expectedFiles[run]
      );
    }
  },
  allListings
);
