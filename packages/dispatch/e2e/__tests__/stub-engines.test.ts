/** The stubbed layer in WebKit and Firefox: `stub-webkit`, `stub-webkit-iphone` and
 *  `stub-firefox` (e2e/playwright.config.ts) each run the rows their real-stack twin's `grep`
 *  selects, a run of them alone is a stubbed run, and each replays its Chromium twin's recording.
 *
 *  The listing names one spec, `e2e/stub-engines.stub.e2e.ts`, whose rows are one `@webkit` row,
 *  one `@firefox` row and one phone row of the WebKit-iPhone list, each of which its Chromium twin
 *  runs as well: so a project that took every stub row, or none, lists other rows than its own. */
import { expect, test } from "bun:test";

import { rowsOfListing, stubProjectNames, tagged } from "../configurations";
import { recordingFor } from "../stub/recordings";
import { stubOnlyVariable, stubSelection } from "../stub/selection";
import { rowLimit } from "./bounded-subprocess";
import { listing, projectArguments, retained } from "./playwright-listing";

const spec = "stub-engines.stub.e2e.ts";
const engineProjects = ["stub-webkit", "stub-webkit-iphone", "stub-firefox"];

const rows = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {}, [
    ...projectArguments(["stub", "stub-phone", ...engineProjects]),
    `e2e/${spec}`,
  ]).then(rowsOfListing)
);

const titlesIn = async (project: string): Promise<string[]> =>
  (await rows).filter((row) => row.project === project && row.file === spec).map((row) => row.title);

test(
  "stub-webkit lists the spec's one @webkit row and stub-firefox its one @firefox row, and no other",
  async () => {
    const desktop = await titlesIn("stub");
    expect(desktop.length, `stub lists ${desktop.join(" | ")}`).toBeGreaterThan(1);
    for (const [project, tag] of [
      ["stub-webkit", "webkit"],
      ["stub-firefox", "firefox"],
    ] as const) {
      const own = desktop.filter((title) => tagged(tag).test(title));
      expect(own.length, `the spec holds one @${tag} row among ${desktop.join(" | ")}`).toBe(1);
      expect(await titlesIn(project)).toEqual(own);
    }
  },
  rowLimit("listing")
);

test(
  "stub-webkit-iphone lists the spec's phone row that stub-phone runs, and no desktop row",
  async () => {
    const phone = await titlesIn("stub-phone");
    expect(phone.length, "stub-phone lists the spec's phone row").toBe(1);
    expect(await titlesIn("stub-webkit-iphone")).toEqual(phone);
    expect(await titlesIn("stub")).not.toContain(phone[0]);
  },
  rowLimit("listing")
);

test("a run of only stub-webkit is a stubbed run, which starts no stack", () => {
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
  const row = (project: string) =>
    recordingFor({ file: spec, project, title: "a row @webkit @pr" }, ".har");
  expect(row("stub-webkit")).toBe(row("stub"));
  expect(row("stub-firefox")).toBe(row("stub"));
  expect(row("stub-webkit-iphone")).toBe(row("stub-phone"));
  expect(row("stub-phone")).not.toBe(row("stub"));
  expect(row("stub-layout")).toBe("stub-layout/stub-engines/a-row-webkit-pr.har");
});
