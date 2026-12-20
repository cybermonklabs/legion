/** The full lane's selection, read from the config the lane runs.
 *
 *  `.github/scripts/dispatch-browser-shard-suite.sh` runs each spec group in the full lane's
 *  projects with no `--grep`. This lists the config exactly that way and holds the spec groups
 *  (packages/dispatch/BUILD.bazel) and the step targets (e2e/browser-step-specs.bzl) to it, so a
 *  spec no group runs, or a group spec the lane does not select, fails here rather than on the
 *  day a merge group runs without it. The full lane runs for every merge group (`ci.yaml`) and
 *  daily (`.github/workflows/dispatch-browser-nightly.yaml`).
 */
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { fullLaneProjects } from "../../web/src/__tests__/shard-lanes";
import {
  clockSpecNames,
  type ListedRow,
  nestingLayoutProjectName,
  nestingLayoutSpecs,
  rowsOfListing,
} from "../configurations";
import { rowLimit } from "./bounded-subprocess";
import { listing, projectArguments, retained } from "./playwright-listing";

/** Three listings read one config: the default selection, the full lane's actual projects, and
 *  the native ask-card command's selection. Start them here so collection runs concurrently. */
const defaultSelection = retained(listing(import.meta.url, "e2e/playwright.config.ts", {}));

// Hold the lane to the projects the script names, not a second list that can miss a script change.
const fullProjects = fullLaneProjects();
const fullSelection = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {}, projectArguments(fullProjects))
);
const manifest = JSON.parse(
  readFileSync(new URL("../../package.json", import.meta.url), "utf8")
) as { scripts: Record<string, string> };
const askCardCommand = manifest.scripts["e2e:ask-card:run"].split(/\s+/u);
const askCardSelection = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {}, askCardCommand.slice(4))
);
const rowKey = (row: Pick<ListedRow, "project" | "file" | "title">) =>
  JSON.stringify([row.project, row.file, row.title]);

test("the script names the full lane's projects", () => {
  expect(new Set(fullProjects).size).toBe(fullProjects.length);
});

test(
  "the full lane covers all four ask-card specs across Chromium and iPhone",
  async () => {
    expect(askCardCommand.slice(0, 4)).toEqual([
      "playwright",
      "test",
      "--config",
      "e2e/playwright.config.ts",
    ]);
    const files = [
      "ask-card-rewrite.e2e.ts",
      "ask-card-define.e2e.ts",
      "ask-card-menu.e2e.ts",
      "ask-card-quote.e2e.ts",
    ];
    const projects = ["chromium", "iphone"];
    const askCard = rowsOfListing(await askCardSelection);
    expect([...new Set(askCard.map((row) => row.project))].sort()).toEqual([...projects].sort());
    expect([...new Set(askCard.map((row) => row.file))].sort()).toEqual([...files].sort());
    const full = rowsOfListing(await fullSelection);
    for (const project of projects) {
      for (const file of files) {
        const expected = askCard.filter((row) => row.project === project && row.file === file);
        expect(
          full
            .filter((row) => row.project === project && row.file === file)
            .map(rowKey)
            .sort()
        ).toEqual(expected.map(rowKey).sort());
      }
    }
  },
  rowLimit("listing")
);

/** A list of strings that a Starlark file assigns to `name`, read as JSON once its comment lines
 *  and trailing commas are dropped. */
function starlarkList(text: string, name: string): string[] {
  const start = text.indexOf(`${name} = [`);
  if (start < 0) throw new Error(`the file assigns no ${name}`);
  const body = text.slice(text.indexOf("[", start));
  const literal = body
    .slice(0, body.indexOf("\n]") + 2)
    .split("\n")
    .filter((line) => !line.trim().startsWith("#"))
    .join("\n")
    .replace(/,(\s*\])/gu, "$1");
  const parsed: unknown = JSON.parse(literal);
  if (!Array.isArray(parsed) || !parsed.every((item): item is string => typeof item === "string")) {
    throw new Error(`the file's ${name} is not a list of strings`);
  }
  return parsed;
}

/** Each difference between the files the lane's projects select and the spec groups' union, a
 *  sentence apiece: a selected file no group runs loses its rows, and a grouped file the lane does
 *  not select fails its group's target ("selected no full-lane rows"). */
function groupLaneFaults(selected: ReadonlySet<string>, groups: readonly string[]): string[] {
  const grouped = new Set(groups);
  return [
    ...[...selected]
      .filter((file) => !grouped.has(file))
      .sort()
      .map((file) => `the lane selects ${file}, which no spec group runs`),
    ...groups
      .filter((file) => !selected.has(file))
      .sort()
      .map((file) => `a spec group holds ${file}, which the lane's projects do not select`),
  ];
}

const stepSpecs = readFileSync(new URL("../browser-step-specs.bzl", import.meta.url), "utf8");
const clockSpecs = starlarkList(stepSpecs, "E2E_CLOCK_SPECS");
const otherStepSpecs = starlarkList(stepSpecs, "E2E_OTHER_STEP_SPECS");
const e2eDir = fileURLToPath(new URL("..", import.meta.url));
const specFiles = [...new Bun.Glob("**/*.e2e.ts").scanSync({ cwd: e2eDir })].map(
  (path) => `e2e/${path}`
);
/** The spec groups' union, as packages/dispatch/BUILD.bazel globs it: every spec file but the
 *  step targets' (e2e/browser-step-specs.bzl) and the two-process files. */
const groupedSpecs = specFiles
  .filter(
    (path) =>
      !path.endsWith(".multiprocess.e2e.ts") &&
      !clockSpecs.includes(path) &&
      !otherStepSpecs.includes(path)
  )
  .sort();
const filesOf = (rows: readonly ListedRow[]) =>
  new Set(rows.map((row) => (row.file.startsWith("e2e/") ? row.file : `e2e/${row.file}`)));

test("the clock specs the spec groups leave to the alone targets are configurations.ts's", () => {
  expect([...clockSpecs].sort()).toEqual(clockSpecNames.map((name) => `e2e/${name}.e2e.ts`).sort());
});

test(
  "the spec groups hold exactly the files the full lane's projects select",
  async () => {
    expect(groupedSpecs.length).toBeGreaterThan(300);
    expect(groupLaneFaults(filesOf(rowsOfListing(await fullSelection)), groupedSpecs)).toEqual([]);
  },
  rowLimit("listing")
);

test("a file one side holds and the other lacks is named, and equal sides have no fault", () => {
  const selected = new Set(["e2e/a.e2e.ts", "e2e/b.e2e.ts"]);
  expect(groupLaneFaults(selected, ["e2e/a.e2e.ts", "e2e/c.e2e.ts"])).toEqual([
    "the lane selects e2e/b.e2e.ts, which no spec group runs",
    "a spec group holds e2e/c.e2e.ts, which the lane's projects do not select",
  ]);
  expect(groupLaneFaults(selected, ["e2e/a.e2e.ts", "e2e/b.e2e.ts"])).toEqual([]);
});

const layoutSpecs = starlarkList(stepSpecs, "E2E_LAYOUT_SPECS");

test("the layout target's specs are the files chromium-layout owns, and no spec group's", () => {
  expect(specFiles.filter((path) => nestingLayoutSpecs.test(path)).sort()).toEqual(
    [...layoutSpecs].sort()
  );
  expect(layoutSpecs.filter((path) => !otherStepSpecs.includes(path))).toEqual([]);
});

const buildText = readFileSync(new URL("../../BUILD.bazel", import.meta.url), "utf8");

test("the layout target runs the project that owns the layout specs", () => {
  expect(/^_LAYOUT_PROJECT = "([^"]+)"$/mu.exec(buildText)?.[1]).toBe(nestingLayoutProjectName);
});

// The layout target runs its project whole (dispatch-browser-alone-suite.sh <project> 4), and the
// project is in the default selection, so the default listing holds every row the target runs.
test(
  "the full lane's projects hold no nesting-layout row, and the layout target lists each once",
  async () => {
    const project = nestingLayoutProjectName;
    const listed = rowsOfListing(await defaultSelection);
    const layout = listed.filter((row) => row.project === project);
    const inLayoutFile = (row: Pick<ListedRow, "file">) => nestingLayoutSpecs.test(row.file);
    expect(layout.filter((row) => !inLayoutFile(row)).map(rowKey)).toEqual([]);
    expect([...filesOf(layout)].sort(), "the files the layout target's rows are in").toEqual(
      [...layoutSpecs].sort()
    );
    expect(new Set(layout.map(rowKey)).size).toBe(layout.length);
    expect(
      listed.filter(inLayoutFile).map(rowKey).sort(),
      "the layout target's rows against every row of its specs in the default selection"
    ).toEqual(layout.map(rowKey).sort());
    expect(
      rowsOfListing(await fullSelection)
        .filter((row) => inLayoutFile(row) || row.project === project)
        .map(rowKey),
      "the full lane's rows that belong to the layout target"
    ).toEqual([]);
  },
  rowLimit("listing")
);
