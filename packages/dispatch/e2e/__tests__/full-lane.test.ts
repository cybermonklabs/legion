/** The full browser lane's spec groups, held to the files its projects select.
 *
 *  Each spec group of packages/dispatch/BUILD.bazel is a target `e2e_full_shard_<n>` that runs
 *  `.github/scripts/dispatch-browser-shard-suite.sh`, which runs the group's files in the projects
 *  its one `projects="..."` assignment names. A file those projects select that no group holds
 *  loses its rows, and a file a group holds that the projects do not select fails that group's
 *  target ("selected no full-lane rows"), so the groups' union must be exactly the files the
 *  projects select. This lists the config with the script's own projects, so a project added to
 *  the script or the config is read here too.
 *
 *  The ask-card command (`bun run e2e:ask-card:run`) has no CI target of its own: CI runs its rows
 *  in the full lane, so the full lane must select every row the command does.
 */
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { clockSpecNames, type ListedRow, rowsOfListing } from "../configurations";
import { rowLimit } from "./bounded-subprocess";
import { listing, projectArguments, retained } from "./playwright-listing";

/** The `--project=` names of the runner's `projects="..."` assignment. The runner must make
 *  exactly one: with a second, this would read a selection the runner may not run. */
function suiteProjects(script: string): string[] {
  const assignments = [...script.matchAll(/^\s*projects="([^"]*)"/gmu)];
  if (assignments.length !== 1) {
    throw new Error(
      `dispatch-browser-shard-suite.sh makes ${assignments.length} projects="..." assignments, not one`
    );
  }
  return [...assignments[0][1].matchAll(/--project=(\S+)/gu)].map((match) => match[1]);
}

const fullProjects = suiteProjects(
  readFileSync(
    new URL("../../../../.github/scripts/dispatch-browser-shard-suite.sh", import.meta.url),
    "utf8"
  )
);
/** Started here, so the listing runs while the tests that need none do. */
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
  return JSON.parse(literal) as string[];
}

/** Each difference between the files the lane's projects select and the spec groups' union, a
 *  sentence apiece: a selected file no group runs loses its rows, and a grouped file the lane does
 *  not select fails its group's target. */
function groupFaults(selected: ReadonlySet<string>, groups: readonly string[]): string[] {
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
/** The spec groups' union, as packages/dispatch/BUILD.bazel globs it: every spec file but the
 *  step targets' (e2e/browser-step-specs.bzl) and the two-process files. */
const groupedSpecs = [...new Bun.Glob("**/*.e2e.ts").scanSync({ cwd: e2eDir })]
  .map((path) => `e2e/${path}`)
  .filter(
    (path) =>
      !path.endsWith(".multiprocess.e2e.ts") &&
      !clockSpecs.includes(path) &&
      !otherStepSpecs.includes(path)
  )
  .sort();

test("the runner's projects are its one assignment's, and a script with none or two is refused", () => {
  expect(suiteProjects('lane=x\n  projects="--project=a\n  --project=b-c"\n')).toEqual([
    "a",
    "b-c",
  ]);
  expect(() => suiteProjects('projects="--project=a"\nprojects="--project=b"\n')).toThrow(
    "makes 2 projects="
  );
  expect(() => suiteProjects("projects=$stack\n")).toThrow("makes 0 projects=");
});

test("the clock specs the spec groups leave to the alone targets are configurations.ts's", () => {
  expect([...clockSpecs].sort()).toEqual(clockSpecNames.map((name) => `e2e/${name}.e2e.ts`).sort());
});

test(
  "the spec groups hold exactly the files the full lane's projects select",
  async () => {
    expect(fullProjects.length).toBeGreaterThan(0);
    expect(groupedSpecs.length).toBeGreaterThan(300);
    const rows = rowsOfListing(await fullSelection);
    const selected = new Set(
      rows.map((row) => (row.file.startsWith("e2e/") ? row.file : `e2e/${row.file}`))
    );
    expect(groupFaults(selected, groupedSpecs)).toEqual([]);
  },
  rowLimit("listing")
);

test(
  "the full lane runs every row of the ask-card command, all four of its specs in Chromium and iPhone",
  async () => {
    expect(askCardCommand.slice(0, 4)).toEqual([
      "playwright",
      "test",
      "--config",
      "e2e/playwright.config.ts",
    ]);
    const files = [
      "ask-card-define.e2e.ts",
      "ask-card-menu.e2e.ts",
      "ask-card-quote.e2e.ts",
      "ask-card-rewrite.e2e.ts",
    ];
    const projects = ["chromium", "iphone"];
    const askCard = rowsOfListing(await askCardSelection);
    expect([...new Set(askCard.map((row) => row.project))].sort()).toEqual(projects);
    expect([...new Set(askCard.map((row) => row.file))].sort()).toEqual(files);
    const full = new Set(rowsOfListing(await fullSelection).map(rowKey));
    expect(askCard.filter((row) => !full.has(rowKey(row))).map(rowKey)).toEqual([]);
  },
  rowLimit("listing")
);

test("a file one side holds and the other lacks is named, and equal sides have no fault", () => {
  const selected = new Set(["e2e/a.e2e.ts", "e2e/b.e2e.ts"]);
  expect(groupFaults(selected, ["e2e/a.e2e.ts", "e2e/c.e2e.ts"])).toEqual([
    "the lane selects e2e/b.e2e.ts, which no spec group runs",
    "a spec group holds e2e/c.e2e.ts, which the lane's projects do not select",
  ]);
  expect(groupFaults(selected, ["e2e/a.e2e.ts", "e2e/b.e2e.ts"])).toEqual([]);
});
