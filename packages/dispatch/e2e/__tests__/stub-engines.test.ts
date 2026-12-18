/** The stubbed layer in WebKit and Firefox: `stub-webkit`, `stub-webkit-iphone` and
 *  `stub-firefox` (e2e/playwright.config.ts) each run the rows their real-stack twin's `grep`
 *  selects, a run of them alone is a stubbed run, and each replays its Chromium twin's recording.
 *
 *  The listing names two specs: `e2e/stub-engines.stub.e2e.ts`, whose one row carries `@webkit`
 *  and `@firefox`, and `e2e/nav.stub.e2e.ts`, whose rows carry neither and one of whose phone rows
 *  is in the WebKit-iPhone list. `stub` and `stub-phone` run every one of those rows, so a project
 *  that took every stub row, or none, lists other rows than its own. */
import { expect, test } from "bun:test";

import { rowsOfListing, stubProjectNames, tagged } from "../configurations";
import { recordingFor } from "../stub/recordings";
import { stubOnlyVariable, stubSelection } from "../stub/selection";
import { rowLimit } from "./bounded-subprocess";
import { listing, projectArguments, retained } from "./playwright-listing";

const specs = ["stub-engines.stub.e2e.ts", "nav.stub.e2e.ts"];
const engineProjects = ["stub-webkit", "stub-webkit-iphone", "stub-firefox"];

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
  "stub-webkit lists the one @webkit row and stub-firefox the one @firefox row, and no other",
  async () => {
    const desktop = await rowsIn("stub");
    expect(new Set(desktop.map((row) => row.split(" › ")[0])), desktop.join(" | ")).toEqual(
      new Set(specs)
    );
    for (const [project, tag] of [
      ["stub-webkit", "webkit"],
      ["stub-firefox", "firefox"],
    ] as const) {
      const own = desktop.filter((row) => tagged(tag).test(row));
      expect(own, `the two specs hold one @${tag} row among ${desktop.join(" | ")}`).toEqual([
        "stub-engines.stub.e2e.ts › the issue page a recording answers draws in WebKit and Firefox as in Chromium @webkit @firefox @pr",
      ]);
      expect(await rowsIn(project), project).toEqual(own);
    }
  },
  rowLimit("listing")
);

test(
  "stub-webkit-iphone lists the phone row of the WebKit-iPhone list that stub-phone runs, and no other",
  async () => {
    const phone = await rowsIn("stub-phone");
    const own =
      "nav.stub.e2e.ts › the Inbox count is the same badge in the phone top bar and the drawer @phone @phone-only @pr";
    expect(phone, "stub-phone lists nav's phone row").toContain(own);
    expect(await rowsIn("stub-webkit-iphone")).toEqual([own]);
  },
  rowLimit("listing")
);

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

test("each engine's project replays the recording its Chromium twin writes", () => {
  const recording = (project: string) =>
    recordingFor({ file: specs[0], project, title: "a row @webkit @pr" }, ".har");
  expect(recording("stub-webkit")).toBe(recording("stub"));
  expect(recording("stub-firefox")).toBe(recording("stub"));
  expect(recording("stub-webkit-iphone")).toBe(recording("stub-phone"));
  expect(recording("stub-phone")).not.toBe(recording("stub"));
  expect(recording("stub-layout")).toBe("stub-layout/stub-engines/a-row-webkit-pr.har");
});
