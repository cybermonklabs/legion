/** The scope of the four Biome rules of INFRA-7727 (R1): `suspicious/noDeprecatedImports`,
 *  `correctness/noNestedComponentDefinitions` and `correctness/noUnusedFunctionParameters` at
 *  error over `packages/dispatch` and `packages/proof-editor`, and `style/noExcessiveLinesPerFile`
 *  at 400 lines for a production file and 1,000 for a test file, with a per-file ceiling from
 *  `packages/dispatch/biome-lengths.json`.
 *
 *  Each row builds a tree of its own: the repository's root `biome.json` and
 *  `packages/dispatch/biome-lengths.json`, which that file extends, an ignore file for the root's
 *  `vcs.useIgnoreFile`, and the files the row plants. It runs the repository's pinned Biome there
 *  and reads each planted file's diagnostics from Biome's JSON report. A line count is a count as
 *  Biome prints it: each planted file holds one statement a line, so its Biome length is its line
 *  count. A row that plants a deprecated import copies the `@types/react` the dashboard installs
 *  into the tree, below a package manifest: Biome reads the deprecation from that package, only
 *  under a manifest, and follows no link out of the tree it lints.
 */

import { expect, test } from "bun:test";
import { cpSync, mkdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../../", import.meta.url));
const repositoryRoot = fileURLToPath(new URL("../../../../", import.meta.url));
const biome = join(repositoryRoot, "node_modules/.bin/biome");
const scratch = temporaryDirectories("lint-biome-config");

const lengthRule = "lint/style/noExcessiveLinesPerFile";
const deprecatedRule = "lint/suspicious/noDeprecatedImports";
const nestedRule = "lint/correctness/noNestedComponentDefinitions";
const unusedRule = "lint/correctness/noUnusedFunctionParameters";

/** One diagnostic Biome reported on a file. */
interface Verdict {
  readonly severity: string;
  readonly category: string;
  readonly message: string;
}

interface BiomeReport {
  readonly diagnostics: readonly {
    readonly severity: string;
    readonly category: string;
    readonly message: string;
    readonly location?: { readonly path?: string };
  }[];
}

/** One ceiling of the length file: `path` may be `maxLines` long. */
interface Ceiling {
  readonly path: string;
  readonly maxLines: number;
}

/** The text of a file of `count` Biome lines, one statement each, numbered from `from`. */
function linesOf(count: number, from = 1): string {
  return Array.from(
    { length: count },
    (_, index) => `export const line${from + index} = ${from + index};\n`
  ).join("");
}

/** One breach of each of the three other rules, each a module of its own. */
const deprecatedImport = `import type { FormEvent } from "react";

export function stopSubmit(event: FormEvent<HTMLFormElement>): void {
  event.preventDefault();
}
`;
const nestedComponent = `export function Outer() {
  function Inner() {
    return <p>inner</p>;
  }
  return <Inner />;
}
`;
const unusedParameter = `export function first(kept: number, dropped: number): number {
  return kept;
}
`;

/** The head of a module that breaks each of the three rules once. Its nested component calls
 *  `createElement`, which Biome reads as it reads JSX, so the module needs no `.tsx` name and can
 *  stand at a path the root `biome.json` names. */
const everyBreachHead = `import { createElement, type FormEvent } from "react";

export function stopSubmit(event: FormEvent<HTMLFormElement>): void {
  event.preventDefault();
}

export function Outer() {
  function Inner() {
    return createElement("p", null, "inner");
  }
  return createElement(Inner);
}

export function first(kept: number, dropped: number): number {
  return kept;
}
`;

/** A module that breaks each of the three rules once and is `total` Biome lines long. */
function everyBreach(total: number): string {
  const headLines = everyBreachHead.split("\n").length - 1;
  return everyBreachHead + linesOf(total - headLines, headLines + 1);
}

/** What the length rule reports on a file of `lines` Biome lines under a cap of `cap`. */
function tooLong(lines: number, cap: number): Verdict {
  return {
    severity: "error",
    category: lengthRule,
    message: `This file has too many lines (${lines}). Maximum allowed is ${cap}.`,
  };
}

/** What one of the three other rules reports, at error, whatever its words. */
function breach(category: string): Verdict {
  return { severity: "error", category, message: expect.any(String) };
}

/** A tree that lints as the repository does, holding `files` (path from the tree's root, text),
 *  with each of `ceilings` added to its length file after the entries it already holds, as the
 *  generator writes them. */
function treeOf(
  files: Readonly<Record<string, string>>,
  {
    ceilings = [],
    reactTypes = false,
  }: { ceilings?: readonly Ceiling[]; reactTypes?: boolean } = {}
): string {
  const tree = realpathSync(scratch());
  writeFileSync(join(tree, ".gitignore"), "node_modules/\n");
  cpSync(join(repositoryRoot, "biome.json"), join(tree, "biome.json"));
  const lengthsFile = join(tree, "packages/dispatch/biome-lengths.json");
  mkdirSync(dirname(lengthsFile), { recursive: true });
  cpSync(join(dispatchPackage, "biome-lengths.json"), lengthsFile);
  if (ceilings.length > 0) {
    const lengths = JSON.parse(readFileSync(lengthsFile, "utf8")) as { overrides: unknown[] };
    for (const { path, maxLines } of ceilings) {
      lengths.overrides.push({
        includes: [path],
        linter: {
          rules: { style: { noExcessiveLinesPerFile: { level: "error", options: { maxLines } } } },
        },
      });
    }
    writeFileSync(lengthsFile, `${JSON.stringify(lengths, null, 2)}\n`);
  }
  if (reactTypes) {
    // Biome reads an import's types only below a package manifest.
    writeFileSync(join(tree, "package.json"), `${JSON.stringify({ private: true })}\n`);
    cpSync(
      realpathSync(join(dispatchPackage, "node_modules/@types/react")),
      join(tree, "node_modules/@types/react"),
      { recursive: true }
    );
  }
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(tree, path)), { recursive: true });
    writeFileSync(join(tree, path), text);
  }
  return tree;
}

/** Every diagnostic Biome's linter reports on each of `paths` in `tree`, by path and sorted by
 *  rule, under the flags the package's `lint` script gives `biome check`. */
async function verdicts(
  tree: string,
  paths: readonly string[]
): Promise<Record<string, Verdict[]>> {
  const run = await runBounded({
    argv: [
      biome,
      "lint",
      "--error-on-warnings",
      "--diagnostic-level=warn",
      "--max-diagnostics=none",
      "--reporter=json",
      ...paths,
    ],
    bound: "short",
    cwd: tree,
    from: import.meta.url,
  });
  let report: BiomeReport;
  try {
    report = JSON.parse(run.stdout) as BiomeReport;
  } catch {
    throw new Error(`${run.named} printed no JSON report (exit ${run.code}):\n${run.stderr}`);
  }
  const found: Record<string, Verdict[]> = Object.fromEntries(paths.map((path) => [path, []]));
  for (const { category, location, message, severity } of report.diagnostics) {
    const path = location?.path ?? "(no path)";
    found[path] = [...(found[path] ?? []), { severity, category, message }];
  }
  for (const list of Object.values(found)) list.sort(byCategory);
  return found;
}

/** Plants the first file of each pair at `cap` Biome lines and the second at one line more, and
 *  holds Biome to passing the first and failing the second on the length rule alone. */
async function expectCap(
  cap: number,
  pairs: readonly (readonly [string, string])[]
): Promise<void> {
  const files = Object.fromEntries(
    pairs.flatMap(([at, over]) => [
      [at, linesOf(cap)],
      [over, linesOf(cap + 1)],
    ])
  );
  const expected = Object.fromEntries(
    pairs.flatMap(([at, over]) => [
      [at, []],
      [over, [tooLong(cap + 1, cap)]],
    ])
  );
  expect(await verdicts(treeOf(files), Object.keys(files))).toEqual(expected);
}

/** A production file of `packages/proof-editor/src` that Legion owns: one the root `biome.json`'s
 *  override for the editor's copied files names as an exception, so the linter runs on it. */
function legionOwnedEditorFile(): string {
  const root = JSON.parse(readFileSync(join(repositoryRoot, "biome.json"), "utf8")) as {
    overrides: { includes?: string[] }[];
  };
  const copied = root.overrides.find((override) =>
    override.includes?.includes("packages/proof-editor/src/**")
  );
  const owned = copied?.includes
    ?.filter((include) => /^!packages\/proof-editor\/src\/[^/]+\.ts$/.test(include))
    .map((include) => include.slice(1));
  if (owned === undefined || owned.length === 0) {
    throw new Error("the root biome.json names no Legion-owned file of packages/proof-editor/src");
  }
  return owned[0];
}

test(
  "a production file of web/src passes at 400 Biome lines and fails at 401",
  async () => {
    await expectCap(400, [
      [
        "packages/dispatch/web/src/features/lengths/at-cap.tsx",
        "packages/dispatch/web/src/features/lengths/over-cap.tsx",
      ],
    ]);
  },
  rowLimit("short")
);

test(
  "a production file of e2e passes at 400 Biome lines and fails at 401",
  async () => {
    await expectCap(400, [
      ["packages/dispatch/e2e/at-cap.ts", "packages/dispatch/e2e/over-cap.ts"],
    ]);
  },
  rowLimit("short")
);

test(
  "a legion-owned production file of proof-editor/src passes at 400 Biome lines and fails at 401",
  async () => {
    const owned = legionOwnedEditorFile();
    const files = { [owned]: linesOf(401), "packages/proof-editor/tests/at-cap.ts": linesOf(400) };
    expect(await verdicts(treeOf(files), Object.keys(files))).toEqual({
      [owned]: [tooLong(401, 400)],
      "packages/proof-editor/tests/at-cap.ts": [],
    });
    const atCap = { [owned]: linesOf(400) };
    expect(await verdicts(treeOf(atCap), [owned])).toEqual({ [owned]: [] });
  },
  rowLimit("short", "short")
);

test(
  "a file whose name holds .test. passes at 1000 Biome lines and fails at 1001",
  async () => {
    await expectCap(1000, [
      [
        "packages/dispatch/web/src/features/lengths/at-cap.test.tsx",
        "packages/dispatch/web/src/features/lengths/over-cap.test.tsx",
      ],
      [
        "packages/proof-editor/tests/at-cap.test.ts",
        "packages/proof-editor/tests/over-cap.test.ts",
      ],
    ]);
  },
  rowLimit("short")
);

test(
  "a file whose name holds .spec. passes at 1000 Biome lines and fails at 1001",
  async () => {
    await expectCap(1000, [
      ["packages/dispatch/e2e/at-cap.spec.ts", "packages/dispatch/e2e/over-cap.spec.ts"],
      [
        "packages/proof-editor/tests/at-cap.spec.ts",
        "packages/proof-editor/tests/over-cap.spec.ts",
      ],
    ]);
  },
  rowLimit("short")
);

test(
  "a file whose name holds .e2e. passes at 1000 Biome lines and fails at 1001",
  async () => {
    await expectCap(1000, [
      ["packages/dispatch/e2e/at-cap.e2e.ts", "packages/dispatch/e2e/over-cap.e2e.ts"],
      ["packages/proof-editor/tests/at-cap.e2e.ts", "packages/proof-editor/tests/over-cap.e2e.ts"],
    ]);
  },
  rowLimit("short")
);

test(
  "a file whose name holds fixture passes at 1000 Biome lines and fails at 1001",
  async () => {
    await expectCap(1000, [
      [
        "packages/dispatch/web/src/features/lengths/at-cap.fixture.ts",
        "packages/dispatch/web/src/features/lengths/over-cap-fixture.ts",
      ],
      [
        "packages/proof-editor/tests/at-cap-fixture.ts",
        "packages/proof-editor/tests/over-cap.fixture.ts",
      ],
    ]);
  },
  rowLimit("short")
);

test(
  "a file whose name holds .coverage. passes at 1000 Biome lines and fails at 1001",
  async () => {
    await expectCap(1000, [
      [
        "packages/dispatch/web/src/features/lengths/at-cap.coverage.ts",
        "packages/dispatch/web/src/features/lengths/over-cap.coverage.ts",
      ],
      [
        "packages/proof-editor/tests/at-cap.coverage.ts",
        "packages/proof-editor/tests/over-cap.coverage.ts",
      ],
    ]);
  },
  rowLimit("short")
);

test(
  "a file under __tests__ passes at 1000 Biome lines and fails at 1001",
  async () => {
    await expectCap(1000, [
      [
        "packages/dispatch/web/src/features/lengths/__tests__/at-cap.ts",
        "packages/dispatch/web/src/features/lengths/__tests__/over-cap.ts",
      ],
      [
        "packages/proof-editor/tests/__tests__/at-cap.ts",
        "packages/proof-editor/tests/__tests__/over-cap.ts",
      ],
    ]);
  },
  rowLimit("short")
);

test(
  "a file under a fixtures directory whose name holds no test word is a production file and fails at 401",
  async () => {
    await expectCap(400, [
      [
        "packages/dispatch/web/src/features/lengths/fixtures/at-cap.ts",
        "packages/dispatch/web/src/features/lengths/fixtures/over-cap.ts",
      ],
      [
        "packages/proof-editor/tests/fixtures/at-cap.ts",
        "packages/proof-editor/tests/fixtures/over-cap.ts",
      ],
    ]);
  },
  rowLimit("short")
);

test(
  "a copied proof-editor file stays outside every lint rule",
  async () => {
    // The Legion-owned file beside it takes the same text and all four rules, so the copied file's
    // empty verdict is the editor's override at work and not a plant Biome cannot read.
    const owned = legionOwnedEditorFile();
    const copied = "packages/proof-editor/src/copied-module.ts";
    const files = { [copied]: everyBreach(401), [owned]: everyBreach(401) };
    expect(await verdicts(treeOf(files, { reactTypes: true }), Object.keys(files))).toEqual({
      [copied]: [],
      [owned]: [
        tooLong(401, 400),
        breach(deprecatedRule),
        breach(nestedRule),
        breach(unusedRule),
      ].sort(byCategory),
    });
  },
  rowLimit("short")
);

test(
  "a file outside the two packages takes none of the four rules",
  async () => {
    const inside = "packages/dispatch/web/src/features/lengths/every-breach.ts";
    const outside = ["packages/contracts/src/every-breach.ts", "scripts/every-breach.ts"];
    const files = Object.fromEntries([inside, ...outside].map((path) => [path, everyBreach(1001)]));
    const found = await verdicts(treeOf(files, { reactTypes: true }), Object.keys(files));
    // The recommended preset warns on an unused parameter in every file; what R1 adds is the error
    // level and the other three rules, inside the two packages alone.
    const fourRules = new Set([lengthRule, deprecatedRule, nestedRule, unusedRule]);
    const ofTheFour = Object.fromEntries(
      Object.entries(found).map(([path, list]) => [
        path,
        list.filter(({ category, severity }) => fourRules.has(category) && severity === "error"),
      ])
    );
    expect(ofTheFour).toEqual({
      [inside]: [
        tooLong(1001, 400),
        breach(deprecatedRule),
        breach(nestedRule),
        breach(unusedRule),
      ].sort(byCategory),
      [outside[0]]: [],
      [outside[1]]: [],
    });
  },
  rowLimit("short")
);

test(
  "a deprecated import, a nested component and an unused parameter each fail at error",
  async () => {
    const files: Record<string, string> = {};
    const expected: Record<string, Verdict[]> = {};
    for (const directory of [
      "packages/dispatch/web/src/features/lengths",
      "packages/dispatch/e2e",
      "packages/proof-editor/tests",
    ]) {
      for (const [name, text, category] of [
        ["deprecated-import.ts", deprecatedImport, deprecatedRule],
        ["nested-component.tsx", nestedComponent, nestedRule],
        ["unused-parameter.ts", unusedParameter, unusedRule],
      ] as const) {
        files[`${directory}/${name}`] = text;
        expected[`${directory}/${name}`] = [breach(category)];
      }
    }
    expect(await verdicts(treeOf(files, { reactTypes: true }), Object.keys(files))).toEqual(
      expected
    );
  },
  rowLimit("short")
);

test(
  "a per-file entry allows its ceiling and fails one line over it",
  async () => {
    const files = {
      "packages/dispatch/web/src/features/lengths/known-long.tsx": linesOf(450),
      "packages/dispatch/web/src/features/lengths/grown-long.tsx": linesOf(451),
      "packages/proof-editor/tests/known-long.test.ts": linesOf(1200),
      "packages/proof-editor/tests/grown-long.test.ts": linesOf(1201),
    };
    const ceilings = [
      { path: "packages/dispatch/web/src/features/lengths/known-long.tsx", maxLines: 450 },
      { path: "packages/dispatch/web/src/features/lengths/grown-long.tsx", maxLines: 450 },
      { path: "packages/proof-editor/tests/known-long.test.ts", maxLines: 1200 },
      { path: "packages/proof-editor/tests/grown-long.test.ts", maxLines: 1200 },
    ];
    expect(await verdicts(treeOf(files, { ceilings }), Object.keys(files))).toEqual({
      "packages/dispatch/web/src/features/lengths/known-long.tsx": [],
      "packages/dispatch/web/src/features/lengths/grown-long.tsx": [tooLong(451, 450)],
      "packages/proof-editor/tests/known-long.test.ts": [],
      "packages/proof-editor/tests/grown-long.test.ts": [tooLong(1201, 1200)],
    });
  },
  rowLimit("short")
);

function byCategory(one: Verdict, other: Verdict): number {
  return one.category < other.category ? -1 : one.category > other.category ? 1 : 0;
}
