import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import {
  busProjectNames,
  busSpecPattern,
  clockProjectNames,
  clockSpecNames,
  duplicateRows,
  type ListedRow,
  largeDocumentCostProject,
  listedProjects,
  outOfDefaultProjectNames,
  projectConfigurations,
  projectsOnCommandLine,
  rowsOfListing,
  verifiedGithubSpecs,
  viewAckTimingProjectNames,
  viewAckTimingSpecPattern,
} from "../configurations";
import { harnessProcessCount } from "../harness-processes";
import realConfig from "../playwright.config";
import { rowLimit } from "./bounded-subprocess";
import doubledConfig, { doubledProject, doubledSpec } from "./fixtures/doubled-project.config";
import { listing, projectArguments, retained } from "./playwright-listing";

// This file reads e2e/playwright.config.ts for its projects' `use` and starts nothing. Importing
// it costs nothing but the read: the config starts no server of its own and refuses no run for
// the harness's sake - `globalSetup` starts the stacks, and nothing here runs it
// (e2e/global-setup.ts).

// The process count reaches the listings below: that is what chooses the project list (the
// config's `projects:`, e2e/playwright.config.ts), and the configurations below are read from
// the config this process imported with the same environment. Nothing else of this shell's
// environment reaches them.
const ambientProcessCount: Record<string, string> =
  process.env.DISPATCH_E2E_PROCESSES === undefined
    ? {}
    : { DISPATCH_E2E_PROCESSES: process.env.DISPATCH_E2E_PROCESSES };

// The three listings are read-only subprocesses, so they start here rather than in their tests:
// the second and third collect while the first does, which is most of this file's cost on a
// two-core runner.
//
// A listing that names no project omits the rows of `outOfDefaultProjectNames`, so the third
// accounts for the clock, view-switch timing, bus and large-document cost projects together.
// A listing of the full config uses 300 to 500 MiB
// (e2e/__tests__/shard-split.test.ts).
//
// It is taken only where the run has one Dispatch process, because the ambient count reaches
// these listings and two-process mode declares one project, the multiprocess one: measured at
// this head, `--project=chromium-alone --project=firefox-alone --project=webkit-alone
// --project=chromium-bus --list` under DISPATCH_E2E_PROCESSES=2 exits 1 with `Error: Project(s)
// "chromium-alone", "firefox-alone", "webkit-alone", "chromium-bus" not found. Available
// projects: "chromium"`. Each test that reads it holds in that mode without it: the one project
// that mode declares owns rows of the real listing and has no out-of-default projects.
const realListing = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", ambientProcessCount)
);
const doubledListing = retained(
  listing(import.meta.url, "e2e/__tests__/fixtures/doubled-project.config.ts", ambientProcessCount)
);
const outOfDefaultListing =
  harnessProcessCount === 1
    ? retained(
        listing(
          import.meta.url,
          "e2e/playwright.config.ts",
          ambientProcessCount,
          projectArguments(outOfDefaultProjectNames)
        )
      )
    : undefined;

// The verified OIDC two-process profile's own listing, which only the verified GitHub specs' row
// reads. It names that profile itself rather than taking the ambient count, so it holds the same
// rows in either mode.
const verifiedListing = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {
    DISPATCH_E2E_PROCESSES: "2",
    DISPATCH_E2E_SIGNIN: "oidc",
  })
);

/** The configuration each row runs in. A project the map holds no key for gets a configuration of
 *  its own, so its rows are never read as repeats of another project's; the assertion on
 *  `listedProjects` is what names such a project. */
function keyOfRow(configurations: Map<string, string>): (row: ListedRow) => string {
  return (row) => configurations.get(row.project) ?? `no configuration for project ${row.project}`;
}

/** Whether a project's own `testMatch` selects a wall-clock spec file, which is what makes a
 *  project a wall-clock one: these projects select by file, where `webkit` and `firefox` select
 *  by an engine tag (e2e/README.md, "The Playwright configuration", the paragraph of
 *  `aloneProjects`). The question is asked of the config rather than of `clockProjectNames`,
 *  because whether a project is named in that list is exactly what the test below reads this
 *  answer to check.
 *
 *  Every `testMatch` of the config is a RegExp, read at this head. A `string` is a glob, which
 *  this cannot expand and which holds no spec's own name: a glob of two stars, a slash and
 *  `*.e2e.ts` selects every wall-clock file and holds neither `heavy-bodies` nor
 *  `nested-directive`, so answering such a pattern at all would answer false for one that does
 *  select the file, and drop its project out of every assertion below. It throws instead,
 *  naming the project a glob was written for. */
function selectsAClockSpec(
  testMatch: string | RegExp | (string | RegExp)[] | undefined,
  project: string
): boolean {
  if (testMatch === undefined) return false;
  const patterns = Array.isArray(testMatch) ? testMatch : [testMatch];
  const expressions = patterns.map((pattern) => {
    if (typeof pattern === "string") {
      throw new Error(
        `${project} writes a \`testMatch\` of ${JSON.stringify(pattern)}, a glob, and this ` +
          "file reads a project's selection as a RegExp: a glob holds no spec's own name, so " +
          "whether it selects a wall-clock file cannot be read from its text. Write the " +
          "pattern as a RegExp, as every project of e2e/playwright.config.ts does, or teach " +
          "this reader to expand a glob."
      );
    }
    return pattern;
  });
  return clockSpecNames.some((name) =>
    expressions.some((pattern) => pattern.test(`${name}.e2e.ts`))
  );
}

test(
  "no row runs twice in one configuration, and every project has a configuration and rows",
  async () => {
    const report = await realListing;
    // The rows of the projects out of the default selection are read beside the default
    // listing's, because the two together are the suite: a listing that names no project holds
    // no row of those projects.
    const rows = [
      ...rowsOfListing(report),
      ...(outOfDefaultListing === undefined ? [] : rowsOfListing(await outOfDefaultListing)),
    ];
    expect(rows.length).toBeGreaterThan(0);
    const configurations = projectConfigurations(realConfig, harnessProcessCount);

    // A project whose configuration cannot be read fails here rather than passing quietly: its
    // rows would be compared against no other project's.
    expect(listedProjects(report).filter((name) => !configurations.has(name))).toEqual([]);

    // Every project of the configuration owns at least one row of those listings. The question
    // is asked of the rows and never of `listedProjects(report)`: Playwright reports every
    // project of the resolved configuration whatever the command selected. An assertion over
    // the project list alone would pass even with the wall-clock listing missing.
    const projectsWithRows = new Set(rows.map((row) => row.project));
    const namedProjects = (realConfig.projects ?? [])
      .map((project) => project.name)
      .filter((name): name is string => name !== undefined);
    expect(
      namedProjects.filter((name) => !projectsWithRows.has(name)),
      "These projects of the configuration own no row of the listings this file reads, so " +
        "nothing here accounts for what they run. A project out of the default selection " +
        "(`default: false`) is listed only where a command names it, and the names this file " +
        "passes are `outOfDefaultProjectNames` (e2e/configurations.ts). Otherwise its selectors " +
        "match no file."
    ).toEqual([]);

    if (harnessProcessCount === 1) {
      expect(
        rows
          .filter((row) => row.file.endsWith("inbox-dismissed-timing.e2e.ts"))
          .map((row) => row.project),
        "the Dismissed timing runs once, only in Chromium on its own worker"
      ).toEqual(["chromium-alone"]);
    }

    // The config as it stands has no repeat - that is what this run found when it was first
    // written - so this assertion proves nothing about the change that brought it. It is the
    // guard for the project someone adds later in a configuration that already runs the same
    // file: `e2e/__tests__/fixtures/doubled-project.config.ts` is that project, and the test
    // below shows this assertion catches it.
    expect(duplicateRows(rows, keyOfRow(configurations))).toEqual([]);
  },
  rowLimit({ atOnce: ["listing", "listing"] })
);

test(
  "a project that repeats another's rows in its configuration is caught",
  async () => {
    const report = await doubledListing;
    const rows = rowsOfListing(report);
    const configurations = projectConfigurations(doubledConfig, harnessProcessCount);
    expect(configurations.get(doubledProject)).toBe(configurations.get("chromium"));

    const repeated = rows.filter((row) => row.file === doubledSpec && row.project === "chromium");
    if (repeated.length === 0) {
      throw new Error(
        `The listing holds no \`chromium\` row of ${doubledSpec}, so the added project repeats ` +
          "nothing and this control shows nothing. DISPATCH_E2E_PROCESSES is " +
          `${process.env.DISPATCH_E2E_PROCESSES ?? "unset"}: at 2 the config selects the ` +
          "two-process project list, whose one project runs the multiprocess specs alone, not " +
          `${doubledSpec}. Unset DISPATCH_E2E_PROCESSES to run this test.`
      );
    }
    const duplicates = duplicateRows(rows, keyOfRow(configurations));
    expect(duplicates.map((duplicate) => `${duplicate.file} ${duplicate.title}`).sort()).toEqual(
      repeated.map((row) => `${row.file} ${row.title}`).sort()
    );
    for (const duplicate of duplicates) {
      expect([...duplicate.projects].sort()).toEqual(["chromium", doubledProject].sort());
    }
  },
  rowLimit("listing")
);

// The four fields that give a wall-clock row its quiet machine and keep it out of a bare run,
// and the list that is how every accounting of this suite finds those rows at all. Nothing else
// in the suite reads them: `workers: 1` and `retries: 0` are what make a reading the page's own
// work rather than the other workers', `default: false` is what keeps clock rows out of a run that
// names no project, and a `dependencies` is what pulled the whole suite in behind a file filter
// until dispatch://INFRA-1280 (e2e/README.md, "The Playwright configuration", the paragraph of
// `aloneProjects`).
//
// This reads the imported configuration and no listing, so it holds in two-process mode as it
// stands: that mode declares one project, which selects the multiprocess specs and is no
// wall-clock project, so the loop runs over nothing there and the equality before it is read
// where the project list holds those projects at all, as the wall-clock listing above is.
test("the wall-clock projects are the one list, in its order, and run their rows alone", () => {
  const clockProjects = (realConfig.projects ?? []).filter((project) =>
    selectsAClockSpec(project.testMatch, project.name ?? "a project with no name")
  );
  if (harnessProcessCount === 1) {
    expect(
      clockProjects.map((project) => project.name),
      "The wall-clock projects of e2e/playwright.config.ts and `clockProjectNames` " +
        "(e2e/configurations.ts) are one list written twice, so they hold the same names in " +
        "the same order - the config's. Every reader of that list passes over a name it does " +
        "not hold: no listing would name that project and no accounting of this suite would " +
        "see its rows. Write the names there as this config declares them."
    ).toEqual([...clockProjectNames]);
  }
  for (const project of clockProjects) {
    const named = project.name ?? "a wall-clock project with no name";
    expect(
      project.workers,
      `${named} sets \`workers: ${JSON.stringify(project.workers)}\`, and a wall-clock project ` +
        "runs one row at a time: its rows claim a wall-clock time, which two of them drawing at " +
        "once on one machine makes a reading of the other's work. Set `workers: 1`."
    ).toBe(1);
    expect(
      project.retries,
      `${named} sets \`retries: ${JSON.stringify(project.retries)}\`, and a wall-clock project ` +
        "takes no retry: a threshold a regression misses half the time would fail the first " +
        "attempt, pass the retry, be reported `flaky` and leave the run green. Set `retries: 0`."
    ).toBe(0);
    expect(
      project.default,
      `${named} sets \`default: ${JSON.stringify(project.default)}\`, and a wall-clock project ` +
        "is out of the default selection: a run that names no project would otherwise schedule " +
        "its rows beside three other lanes, which is the contention their readings cannot " +
        "survive. Set `default: false`."
    ).toBe(false);
    expect(
      project.dependencies ?? [],
      `${named} names \`dependencies\`, which a wall-clock project has none of: a dependency is ` +
        "a project selected to run before it, and a file filter narrows the project it selects " +
        "and never one pulled in that way, so dispatch://INFRA-1280 deleted them. Delete this " +
        "one too; `--project` is how one of these projects is run."
    ).toEqual([]);
  }
});

test(
  "only the dedicated cost project runs the large-document row, and it runs nothing else",
  async () => {
    const project = realConfig.projects?.find(({ name }) => name === largeDocumentCostProject);
    if (outOfDefaultListing === undefined) {
      expect(project).toBeUndefined();
      return;
    }
    expect(project).toMatchObject({
      default: false,
      workers: 1,
      retries: 0,
      use: { defaultBrowserType: "chromium" },
    });
    expect(scriptProjects("e2e:clock")).not.toContain(largeDocumentCostProject);
    expect(project?.dependencies ?? []).toEqual([]);
    const defaultRows = rowsOfListing(await realListing);
    const nonDefaultRows = rowsOfListing(await outOfDefaultListing);
    const file = "large-document-cost.e2e.ts";
    expect(defaultRows.filter((row) => row.file === file)).toEqual([]);
    expect(nonDefaultRows.filter((row) => row.file === file).map((row) => row.project)).toEqual([
      largeDocumentCostProject,
    ]);
    expect(
      nonDefaultRows
        .filter((row) => row.project === largeDocumentCostProject)
        .map((row) => row.file)
    ).toEqual([file]);
  },
  rowLimit({ atOnce: ["listing", "listing"] })
);

/** The projects the packages/dispatch/package.json script `name` names on its command line, read
 *  with the config's own reader of `--project` (`projectsOnCommandLine`, e2e/configurations.ts). */
function scriptProjects(name: string): string[] {
  const manifestPath = fileURLToPath(new URL("../../package.json", import.meta.url));
  const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as {
    scripts: Record<string, string>;
  };
  return projectsOnCommandLine(manifest.scripts[name]?.split(" ") ?? []);
}

// `bun run e2e:clock` is the one command that runs every wall-clock row, and it spells the
// projects out on its own command line, where no test above reaches: the config and the list
// could take a fourth wall-clock project and leave that script running three of four, green at
// every assertion of this file. This reads the script with the config's own reader of
// `--project` (`projectsOnCommandLine`, e2e/configurations.ts), so both spellings of the option
// are read as Playwright reads them.
test("`bun run e2e:clock` names every wall-clock project, in the list's order", () => {
  const named = scriptProjects("e2e:clock");
  expect(
    named,
    `\`e2e:clock\` names ${JSON.stringify(named)} and \`clockProjectNames\` ` +
      `(e2e/configurations.ts) holds ${JSON.stringify([...clockProjectNames])}. That script is ` +
      "the whole wall-clock run, so a project the list and the config hold and it does not is " +
      "a project whose rows nothing measures, under a command that reports a green wall-clock " +
      "run. Write each name of the list in packages/dispatch/package.json as " +
      "`--project=<name>`, in the list's order."
  ).toEqual([...clockProjectNames]);
});

// What a bus row's verdict rests on: that it runs where its stack has a bus, and nowhere else.
// A project of the default selection that listed one would run it on a stack with no bus, where
// the fake listener refuses the read of the frames and the row fails; and a bus project that
// listed a row of any other file would run that row against a server whose outbox publishes,
// which no other row is written for. Read of the listings rather than of the config's
// `testIgnore`, so a project added later with selectors of its own is caught by the rows it
// lists.
test(
  "the bus project runs the rows of the bus files, and no other project runs one",
  async () => {
    const inABusFile = (row: ListedRow) => busSpecPattern.test(row.file);
    const named = (rows: readonly ListedRow[]) =>
      rows.map((row) => `${row.project} runs ${row.file} › ${row.title}`).sort();
    const listed = rowsOfListing(await realListing);
    expect(listed.length, "the default selection's listing holds no row").toBeGreaterThan(0);
    expect(
      named(listed.filter(inABusFile)),
      "A project of the default selection lists a row of a bus file (`busSpecPattern`, " +
        "e2e/configurations.ts). Those rows read the frames a stack's bus carried, and only a " +
        "bus project's stack has one: name `busSpecPattern` in that project's `testIgnore`."
    ).toEqual([]);
    if (outOfDefaultListing === undefined) return;
    const outOfDefault = rowsOfListing(await outOfDefaultListing);
    const busRows = outOfDefault.filter((row) => busProjectNames.includes(row.project));
    expect(busRows.length, "the bus projects' rows in their own listing").toBeGreaterThan(0);
    expect(
      named(busRows.filter((row) => !inABusFile(row))),
      "A bus project lists a row of a file that is no bus file: it would run against a server " +
        "whose outbox publishes, which that row is not written for."
    ).toEqual([]);
    expect(
      named(
        outOfDefault.filter((row) => inABusFile(row) && !busProjectNames.includes(row.project))
      ),
      "A project out of the default selection that is no bus project lists a row of a bus file."
    ).toEqual([]);
  },
  rowLimit({ atOnce: ["listing", "listing"] })
);

// The fields that keep the bus project's rows on a stack of their own and out of a bare run:
// `default: false`, since a bus run is one the hook refuses to mix with any other project
// (`busRunOf`, e2e/configurations.ts); `workers: 1`, one stack and one bus; and `retries: 0`, so
// a copy the outbox lost once is a failure and not a flake (e2e/README.md, "The Playwright
// configuration", the paragraph of `busProjects`). Two-process mode declares the multiprocess
// project alone, and so no bus project.
test("each bus project is out of the default selection and runs one row at a time", () => {
  for (const name of busProjectNames) {
    const project = (realConfig.projects ?? []).find((candidate) => candidate.name === name);
    if (harnessProcessCount !== 1) {
      expect(project, `${name} in two-process mode`).toBeUndefined();
      continue;
    }
    expect(project, `${name} is no project of e2e/playwright.config.ts`).toBeDefined();
    expect(project?.default, `${name}'s \`default\``).toBe(false);
    expect(project?.workers, `${name}'s \`workers\``).toBe(1);
    expect(project?.retries, `${name}'s \`retries\``).toBe(0);
  }
});

// `bun run e2e:bus` is the command that runs every bus row, and it spells the projects out on its
// own command line, read here as the `e2e:clock` row above reads that script.
test("`bun run e2e:bus` names every bus project", () => {
  const named = scriptProjects("e2e:bus");
  expect(
    named,
    `\`e2e:bus\` names ${JSON.stringify(named)} and \`busProjectNames\` (e2e/configurations.ts) ` +
      `holds ${JSON.stringify([...busProjectNames])}. Write each name of the list in ` +
      "packages/dispatch/package.json as `--project=<name>`, in the list's order."
  ).toEqual([...busProjectNames]);
});

// The verified GitHub specs (UI, ACCOUNT and CACHE) run in the OIDC two-process run's one project
// and nowhere else: an ordinary listing holds none of their rows, rather than holding them
// skipped, and the OIDC listing holds rows of each, none of them skipped.
test(
  "the verified GitHub specs list only in the OIDC two-process run, with no row skipped",
  async () => {
    const ordinary = rowsOfListing(await realListing);
    expect(
      ordinary
        .filter((row) => verifiedGithubSpecs.test(`/${row.file}`))
        .map((row) => `${row.project} ${row.file}`),
      "rows of a verified GitHub spec in an ordinary listing"
    ).toEqual([]);
    const verified = rowsOfListing(await verifiedListing);
    expect(new Set(verified.map((row) => row.file.replace(/^.*\//, "")))).toEqual(
      new Set([
        "signin.multiprocess.e2e.ts",
        "github-line-snippets.e2e.ts",
        "github-account-link.multiprocess.e2e.ts",
        "github-snippet-cache.multiprocess.e2e.ts",
      ])
    );
    expect(
      verified
        .filter((row) => row.expectedStatus !== "passed")
        .map((row) => `${row.file} ${row.title}`),
      "rows the OIDC listing holds skipped or expected to fail"
    ).toEqual([]);
  },
  rowLimit({ atOnce: ["listing", "listing"] })
);

// What a view-switch timing row's reading rests on: that it runs only where a command names its
// project, never in CI or in `bun run e2e:clock`, one row at a time with no retry and no trace,
// with no other project pulled in before it, and that no other project runs its file
// (e2e/README.md, "The Playwright configuration", the paragraph of `viewAckTimingProjects`). The
// rows are read of the listings rather than of the config's `testIgnore`, so a project added later
// with selectors of its own is caught by the rows it lists. Two-process mode declares the
// multiprocess project alone, and so no timing project.
test(
  "view-switch timing runs alone on demand, outside default and CI clock selections",
  async () => {
    const clockScript = scriptProjects("e2e:clock");
    for (const name of viewAckTimingProjectNames) {
      expect(
        clockScript,
        `\`e2e:clock\` names ${name}, whose rows are a measurement taken by hand and add no ` +
          "time to CI or to the wall-clock run. Delete its `--project=` from that script in " +
          "packages/dispatch/package.json."
      ).not.toContain(name);
      const project = (realConfig.projects ?? []).find((candidate) => candidate.name === name);
      if (harnessProcessCount !== 1) {
        expect(
          project,
          `${name} is declared in two-process mode, which runs the multiprocess project alone. ` +
            "Declare it only in the one-process project list, beside `aloneProjects`."
        ).toBeUndefined();
        continue;
      }
      expect(
        project,
        `\`viewAckTimingProjectNames\` (e2e/configurations.ts) names ${name}, which is no ` +
          "project of e2e/playwright.config.ts. Declare it in `viewAckTimingProjects` there, or " +
          "take the name out of the list."
      ).toBeDefined();
      expect(
        project?.default,
        `${name} sets \`default: ${JSON.stringify(project?.default)}\`, so a run that names no ` +
          "project, CI's among them, would run its rows beside other lanes. Set `default: false`."
      ).toBe(false);
      expect(
        project?.workers,
        `${name} sets \`workers: ${JSON.stringify(project?.workers)}\`, and each of its rows ` +
          "reads a view switch against a wall-clock bound, which a second row drawing at once " +
          "makes a reading of the other's work. Set `workers: 1`."
      ).toBe(1);
      expect(
        project?.retries,
        `${name} sets \`retries: ${JSON.stringify(project?.retries)}\`, and a switch that ` +
          "misses its bound on the first attempt and meets it on a retry is reported flaky and " +
          "leaves the run green. Set `retries: 0`."
      ).toBe(0);
      expect(
        project?.use?.trace,
        `${name} sets \`use.trace\` to ${JSON.stringify(project?.use?.trace)}, and a trace ` +
          "records DOM snapshots on the page's main thread around each action and `expect`, " +
          'inside the interaction a row times. Set `trace: "off"` in its `use`.'
      ).toBe("off");
      expect(
        project?.dependencies ?? [],
        `${name} names \`dependencies\`: a file filter narrows the project it selects and never ` +
          "one selected to run before it, so a dependency pulls the rest of the suite in behind " +
          "any command that names the timing file. Delete them; `--project` runs this project."
      ).toEqual([]);
    }
    const named = (rows: readonly ListedRow[]) =>
      rows.map((row) => `${row.project} runs ${row.file} › ${row.title}`).sort();
    expect(
      named(
        rowsOfListing(await realListing).filter((row) => viewAckTimingSpecPattern.test(row.file))
      ),
      "A project of the default selection lists a row of the view-switch timing file " +
        "(`viewAckTimingSpecPattern`, e2e/configurations.ts), so a run that names no project, " +
        "CI's among them, would run it beside other rows. Name `viewAckTimingSpecPattern` in " +
        "that project's `testIgnore`."
    ).toEqual([]);
    if (outOfDefaultListing === undefined) return;
    expect(
      named(
        rowsOfListing(await outOfDefaultListing).filter(
          (row) =>
            viewAckTimingSpecPattern.test(row.file) &&
            !viewAckTimingProjectNames.includes(row.project)
        )
      ),
      "A project out of the default selection that is no view-switch timing project lists a row " +
        "of the timing file (`viewAckTimingSpecPattern`, e2e/configurations.ts), where it runs " +
        "without that project's settings. Name `viewAckTimingSpecPattern` in that project's " +
        "`testIgnore`."
    ).toEqual([]);
  },
  rowLimit({ atOnce: ["listing", "listing"] })
);
