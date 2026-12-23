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
  listedProjects,
  nestingLayoutProjectName,
  nestingLayoutSpecs,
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

const ambientProcessCount: Record<string, string> =
  process.env.DISPATCH_E2E_PROCESSES === undefined
    ? {}
    : { DISPATCH_E2E_PROCESSES: process.env.DISPATCH_E2E_PROCESSES };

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

const verifiedListing = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {
    DISPATCH_E2E_PROCESSES: "2",
    DISPATCH_E2E_SIGNIN: "oidc",
  })
);

function keyOfRow(configurations: Map<string, string>): (row: ListedRow) => string {
  return (row) => configurations.get(row.project) ?? `no configuration for project ${row.project}`;
}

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
    const rows = [
      ...rowsOfListing(report),
      ...(outOfDefaultListing === undefined ? [] : rowsOfListing(await outOfDefaultListing)),
    ];
    expect(rows.length).toBeGreaterThan(0);
    const configurations = projectConfigurations(realConfig, harnessProcessCount);

    expect(listedProjects(report).filter((name) => !configurations.has(name))).toEqual([]);

    const projectsWithRows = new Set(rows.map((row) => row.project));
    const namedProjects = (realConfig.projects ?? [])
      .map((project) => project.name)
      .filter((name): name is string => name !== undefined);
    expect(
      namedProjects.filter((name) => !projectsWithRows.has(name)),
      "These projects of the configuration own no row of the listings this file reads, so " +
        "nothing here accounts for what they run. A project out of the default selection " +
        "(`default: false`) is listed only where a command names it, and the names this file " +
        "passes are `outOfDefaultProjectNames`' (e2e/configurations.ts): write the project's " +
        "name in the list its rows belong to. Otherwise its selectors match no file."
    ).toEqual([]);

    if (harnessProcessCount === 1) {
      expect(
        rows
          .filter((row) => row.file.endsWith("inbox-dismissed-timing.e2e.ts"))
          .map((row) => row.project),
        "the Dismissed timing runs once, only in Chromium on its own worker"
      ).toEqual(["chromium-alone"]);
      const layoutRows = rows.filter((row) => nestingLayoutSpecs.test(row.file));
      expect(layoutRows.length, "the nesting-layout rows").toBeGreaterThan(0);
      expect(
        [...new Set(layoutRows.map((row) => row.project))],
        "the complete nesting-layout specs run in their separate Chromium project alone"
      ).toEqual([nestingLayoutProjectName]);
    }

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

function scriptProjects(name: string): string[] {
  const manifestPath = fileURLToPath(new URL("../../package.json", import.meta.url));
  const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as {
    scripts: Record<string, string>;
  };
  return projectsOnCommandLine(manifest.scripts[name]?.split(" ") ?? []);
}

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

test("`bun run e2e:bus` names every bus project", () => {
  const named = scriptProjects("e2e:bus");
  expect(
    named,
    `\`e2e:bus\` names ${JSON.stringify(named)} and \`busProjectNames\` (e2e/configurations.ts) ` +
      `holds ${JSON.stringify([...busProjectNames])}. Write each name of the list in ` +
      "packages/dispatch/package.json as `--project=<name>`, in the list's order."
  ).toEqual([...busProjectNames]);
});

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
        "github-bodies.multiprocess.e2e.ts",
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
