/** The stubbed layer in WebKit and Firefox: `stub-webkit`, `stub-webkit-iphone` and
 *  `stub-firefox` (e2e/playwright.config.ts) each run the rows their real-stack twin's `grep`
 *  selects, an `@engine-only` row runs in a twin and in no Chromium project, a run of the twins
 *  alone is a stubbed run, and each twin records and replays its own rows.
 *
 *  The listing names two specs: `e2e/stub-engines.stub.e2e.ts`, whose first row carries `@webkit`
 *  and `@firefox` and whose other three are `@engine-only`, and `e2e/nav.stub.e2e.ts`, whose rows
 *  carry neither tag and one of whose phone rows is in the WebKit-iPhone list. `stub` and
 *  `stub-phone` run every row of those but the `@engine-only` ones, so a project that took every
 *  stub row, or none, lists other rows than its own. */
import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import {
  chromiumStubProjectNames,
  rowsOfListing,
  stubProjectNames,
  stubSpecs,
} from "../configurations";
import realConfig from "../playwright.config";
import { recordingFor } from "../stub/recordings";
import { stubOnlyVariable, stubSelection } from "../stub/selection";
import { rowLimit } from "./bounded-subprocess";
import { listing, projectArguments, retained } from "./playwright-listing";

const specs = ["stub-engines.stub.e2e.ts", "nav.stub.e2e.ts"];
const engineProjects = ["stub-webkit", "stub-webkit-iphone", "stub-firefox"];
const engines = "stub-engines.stub.e2e.ts › ";
const both = `${engines}the issue page a recording answers draws in WebKit and Firefox as in Chromium @webkit @firefox @pr`;
const safariOnly = `${engines}the issue page draws in Desktop Safari from the recording Desktop Safari made @webkit @engine-only @pr`;
const firefoxOnly = `${engines}the issue page draws in Desktop Firefox from the recording Desktop Firefox made @firefox @engine-only @pr`;
const phoneOnly = `${engines}on a phone the issue page a recording answers draws in WebKit on an iPhone @engine-only @pr`;
const navBadge =
  "nav.stub.e2e.ts › the Inbox count is the same badge in the phone top bar and the drawer @phone @phone-only @pr";

const rows = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {}, [
    ...projectArguments(["stub", "stub-phone", ...engineProjects]),
    ...specs.map((spec) => `e2e/${spec}`),
  ]).then(rowsOfListing)
);

const rowsIn = async (project: string): Promise<string[]> =>
  (await rows)
    .filter((row) => row.project === project)
    .map((row) => `${row.file} › ${row.title}`)
    .sort();

test(
  "each twin lists its own engine's rows, and no Chromium project lists an @engine-only row",
  async () => {
    const desktop = await rowsIn("stub");
    expect(new Set(desktop.map((row) => row.split(" › ")[0])), desktop.join(" | ")).toEqual(
      new Set(specs)
    );
    expect(desktop).toContain(both);
    expect(await rowsIn("stub-webkit")).toEqual([both, safariOnly].sort());
    expect(await rowsIn("stub-firefox")).toEqual([both, firefoxOnly].sort());
    expect(await rowsIn("stub-webkit-iphone")).toEqual([navBadge, phoneOnly].sort());
    expect(await rowsIn("stub-phone")).toContain(navBadge);
    for (const project of ["stub", "stub-phone"]) {
      expect(
        (await rowsIn(project)).filter((row) => row.includes("@engine-only")),
        project
      ).toEqual([]);
    }
  },
  rowLimit("listing")
);

/** Each `test(...)` or `test.describe(...)` title a stubbed spec gives ` @engine-only`, with its
 *  file: no listing shows such a row when no project selects it, so the source is read. */
function engineOnlyTitles(): { file: string; title: string }[] {
  const e2e = fileURLToPath(new URL("..", import.meta.url));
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
  async () => {
    const tagged = engineOnlyTitles();
    // Three at this head: none would mean the scan read nothing, and the check would pass blind.
    expect(tagged.length).toBeGreaterThan(0);
    const listed = rowsOfListing(
      await listing(import.meta.url, "e2e/playwright.config.ts", {}, [
        ...projectArguments(stubProjectNames),
        ...[...new Set(tagged.map((row) => row.file))].map((file) => `e2e/${file}`),
      ])
    );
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
  rowLimit("listing")
);

test("a moved WebKit-iPhone row keeps its engine with the `@pr` a stubbed row carries", () => {
  const title =
    "Attach file adds a saved file to the live draft before Send delivers its reference @phone @pr";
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

test("each twin records and replays its own rows, in a directory named for it", () => {
  for (const project of ["stub-layout", ...engineProjects]) {
    expect(recordingFor({ file: specs[0], project, title: "a row @webkit @pr" }, ".har")).toBe(
      `${project}/stub-engines/a-row-webkit-pr.har`
    );
  }
});
