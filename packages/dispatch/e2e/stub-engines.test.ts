/** The stubbed layer in WebKit and Firefox: `stub-webkit`, `stub-webkit-iphone` and
 *  `stub-firefox` (e2e/playwright.config.ts) each run the rows their real-stack twin's `grep`
 *  selects, an `@engine-only` row runs in a twin and in no Chromium project, a run of the twins
 *  alone is a stubbed run, and each twin records and replays its own rows.
 *
 *  The listing names two specs: `e2e/stub-engines.stub.e2e.ts`, whose three rows are all
 *  `@engine-only`, and `e2e/nav.stub.e2e.ts`, whose rows carry neither `@webkit` nor `@firefox`
 *  and one of whose phone rows is in the WebKit-iPhone list. `stub` and `stub-phone` run every
 *  row of those but the `@engine-only` ones, so a project that took every stub row, or none,
 *  lists other rows than its own. */
import { expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import {
  chromiumStubProjectNames,
  type Listing,
  type ListedRow,
  projectsOnCommandLine,
  rowsOfListing,
  stubProjectNames,
  stubSpecs,
} from "./configurations";
import realConfig from "./playwright.config";
import { recordingFor } from "./stub/recordings";
import { stubOnlyVariable, stubSelection } from "./stub/selection";
import { stackDeclaration } from "./stub/stack-declaration";

const dispatch = fileURLToPath(new URL("..", import.meta.url));

function listRows(projects: readonly string[], files: readonly string[]) {
  const result = spawnSync(
    "bunx",
    [
      "playwright",
      "test",
      "--config=e2e/playwright.config.ts",
      ...projects.map((project) => `--project=${project}`),
      ...files.map((file) => `e2e/${file}`),
      "--list",
      "--reporter=json",
    ],
    {
      cwd: dispatch,
      encoding: "utf8",
      env: { HOME: process.env.HOME, PATH: process.env.PATH },
      maxBuffer: 4 * 1024 * 1024,
      timeout: 30_000,
    }
  );
  if (result.error) throw result.error;
  expect(result.status, result.stderr || result.stdout).toBe(0);
  return rowsOfListing(JSON.parse(result.stdout) as Listing);
}

const specs = ["stub-engines.stub.e2e.ts", "nav.stub.e2e.ts"];
const engineProjects = ["stub-webkit", "stub-webkit-iphone", "stub-firefox"];
const engines = "stub-engines.stub.e2e.ts › ";
const navIssue =
  "nav.stub.e2e.ts › issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes";
const safariOnly = `${engines}the issue page draws in Desktop Safari from the recording Desktop Safari made @webkit @engine-only`;
const firefoxOnly = `${engines}the issue page draws in Desktop Firefox from the recording Desktop Firefox made @firefox @engine-only`;
const phoneOnly = `${engines}on a phone the issue page a recording answers draws in WebKit on an iPhone @engine-only`;
const navBadge =
  "nav.stub.e2e.ts › the Inbox count is the same badge in the phone top bar and the drawer @phone @phone-only";

function rowsIn(rows: readonly ListedRow[], project: string): string[] {
  return rows
    .filter((row) => row.project === project)
    .map((row) => `${row.file} › ${row.title}`)
    .sort();
}

test(
  "each twin lists its own engine's rows, and no Chromium project lists an @engine-only row",
  () => {
    const rows = listRows(["stub", "stub-phone", ...engineProjects], specs);
    const desktop = rowsIn(rows, "stub");
    const rowsFor = (project: string) => rowsIn(rows, project);
    expect(new Set(desktop.map((row) => row.split(" › ")[0])), desktop.join(" | ")).toEqual(
      new Set(["nav.stub.e2e.ts"])
    );
    expect(desktop).toContain(navIssue);
    expect(rowsFor("stub-webkit")).toEqual([safariOnly]);
    expect(rowsFor("stub-firefox")).toEqual([firefoxOnly]);
    expect(rowsFor("stub-webkit-iphone")).toEqual([navBadge, phoneOnly].sort());
    expect(rowsFor("stub-phone")).toContain(navBadge);
    for (const project of ["stub", "stub-phone"]) {
      expect(
        rowsFor(project).filter((row) => row.includes("@engine-only")),
        project
      ).toEqual([]);
    }
  },
  35_000
);

/** Each `test(...)` or `test.describe(...)` title a stubbed spec gives ` @engine-only`, with its
 *  file: no listing shows such a row when no project selects it, so the source is read. */
function engineOnlyTitles(): { file: string; title: string }[] {
  const e2e = fileURLToPath(new URL(".", import.meta.url));
  return readdirSync(e2e)
    .filter((file) => stubSpecs.test(file))
    .flatMap((file) =>
      [
        ...readFileSync(join(e2e, file), "utf8").matchAll(
          /\btest(?:\.\w+)?\(\s*(["`])([^"`\n]*\s@engine-only(?=[\s"`])[^"`\n]*)\1/g
        ),
      ].map((match) => ({ file, title: match[2] ?? "" }))
    );
}

test(
  "every @engine-only row of a stubbed spec runs in a twin and in no Chromium project",
  () => {
    const tagged = engineOnlyTitles();
    // Three at this head: none would mean the scan read nothing, and the check would pass blind.
    expect(tagged.length).toBeGreaterThan(0);
    const listed = listRows(stubProjectNames, [...new Set(tagged.map((row) => row.file))]);
    for (const { file, title } of tagged) {
      const projects = listed
        .filter((row) => row.file === file && row.title.includes(title))
        .map((row) => row.project);
      expect(
        projects.filter((project) => engineProjects.includes(project)),
        `${file} › ${title}: no twin runs it`
      ).not.toEqual([]);
      expect(
        projects.filter((project) => chromiumStubProjectNames.includes(project)),
        `${file} › ${title}`
      ).toEqual([]);
    }
  },
  35_000
);

test("a moved WebKit-iPhone row keeps its engine", () => {
  const title =
    "Attach file adds a saved file to the live draft before Send delivers its reference @phone";
  for (const name of ["webkit-iphone", "stub-webkit-iphone"]) {
    const grep = realConfig.projects?.find((project) => project.name === name)?.grep;
    const patterns = grep === undefined ? [] : Array.isArray(grep) ? grep : [grep];
    expect(
      patterns.some((pattern) => pattern.test(title)),
      name
    ).toBe(true);
  }
});

test("a run of only one of the three is a stubbed run, which starts no stack", () => {
  for (const project of engineProjects) {
    const env: NodeJS.ProcessEnv = {};
    const selection = stubSelection({
      argv: [`--project=${project}`],
      env,
      processes: 1,
      projects: stubProjectNames,
    });
    expect(selection, project).toEqual({
      declared: true,
      holdsStubRow: true,
      onlyStub: true,
      recording: false,
    });
    expect(env[stubOnlyVariable], project).toBe("1");
  }
});

test("the package's stub command selects every stub project and never starts the stack", () => {
  const manifest = JSON.parse(readFileSync(join(dispatch, "package.json"), "utf8"));
  const argv = manifest.scripts["e2e:stub"].split(/\s+/);
  expect(projectsOnCommandLine(argv)).toEqual([...stubProjectNames]);
  expect(stubSelection({ argv, env: {}, processes: 1, projects: stubProjectNames }).onlyStub).toBe(
    true
  );
});

test("a real-stack declaration on a stub spec names all six stub projects", () => {
  expect(stackDeclaration(specs[0], "/** @stack real needs a server */")).toEqual({
    fault: expect.stringMatching(
      /@stack real.*projects \(stub, stub-phone, stub-layout, stub-webkit, stub-webkit-iphone, stub-firefox\)/
    ),
  });
});

test("each twin records and replays its own rows, in a directory named for it", () => {
  for (const project of ["stub-layout", ...engineProjects]) {
    expect(recordingFor({ file: specs[0], project, title: "a row @webkit" }, ".har")).toBe(
      `${project}/stub-engines/a-row-webkit.har`
    );
  }
});
