/** The scope of `packages/dispatch/eslint.config.js` and its runner `web/scripts/lint-eslint.ts`.
 *
 *  The configuration rows read the rules ESLint gives a file, as `eslint --print-config` prints
 *  them: a rule's level is a number array, `[2]` error and `[0]` off. They read the package's own
 *  configuration from `packages/dispatch`, where ESLint finds it, and from the repository root
 *  with `--config`, where the runner starts ESLint. They type-check nothing.
 *
 *  A typed lint of one file under the package's own `tsconfig.json` builds the whole program, so
 *  each row that lints builds a tree of its own: the package's `eslint.config.js` at
 *  `packages/dispatch/`, a `tsconfig.json` beside it that holds only the planted files of
 *  `web/src`, a suppressions file, links named `node_modules` at the tree's root and at
 *  `packages/dispatch/` to the workspace's own (so the configuration's imports resolve), and the
 *  row's own files. It runs the runner with `--root <tree>` and reads what it printed.
 */

import { expect, test } from "bun:test";
import { cpSync, mkdirSync, readFileSync, realpathSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import reactHooks from "eslint-plugin-react-hooks";
import { LINT_ROOT, lintedFiles, type Shard, shareOf } from "../web/scripts/lint-eslint";

const dispatchPackage = fileURLToPath(new URL("../", import.meta.url));
const repositoryRoot = fileURLToPath(new URL("../../../", import.meta.url));
/** The bin of the package's own ESLint devDependency. */
const eslint = join(dispatchPackage, "node_modules/.bin/eslint");
const runner = join(dispatchPackage, "web/scripts/lint-eslint.ts");
const scratch = temporaryDirectories("lint-eslint");

const refsRule = "react-hooks/refs";
const depsRule = "react-hooks/exhaustive-deps";
const switchRule = "@typescript-eslint/switch-exhaustiveness-check";

/** The bound of one ESLint run over a planted tree or of one `--print-config`; each takes a few
 *  seconds in a pod. */
const RUN = { boundMs: 45_000, part: "ESLint" } as const;

/** The compiler options of `packages/dispatch/tsconfig.base.json` that decide how a planted file
 *  parses and resolves. No `types`: the package's own list loads Bun's and Vite's types, which no
 *  planted file reads. */
const compilerOptions = {
  target: "ES2022",
  module: "ESNext",
  moduleResolution: "Bundler",
  strict: true,
  noEmit: true,
  skipLibCheck: true,
  jsx: "react-jsx",
  lib: ["ES2022", "DOM", "DOM.Iterable"],
  types: [],
};

/** A switch over a union of two that names one: line 4 breaks the switch rule. */
const unmatchedSide = `export type Side = "left" | "right";

export function edge(side: Side): number {
  switch (side) {
    case "left":
      return 0;
  }
  return 1;
}
`;

/** A hook that writes its ref while it renders, on line 5. */
const renderTimeRefWrite = `import { useRef } from "react";

export function useLatest<T>(value: T) {
  const latest = useRef(value);
  latest.current = value;
  return latest;
}
`;

/** An effect that reads \`label\` and leaves it out of its dependencies, which the rule reports
 *  on line 7, under a comment on line 6 that turns the rule off there where ESLint reads inline
 *  configuration. */
const silencedMissingDependency = `import { useEffect } from "react";

export function useTitle(label: string): void {
  useEffect(() => {
    document.title = label;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
}
`;

/** The rules ESLint gives `file`, as `eslint --print-config` prints them, run at `cwd` with
 *  `args` before the flag; null where no block of the configuration takes the file, for which
 *  ESLint prints `undefined`. */
function printedRules(
  cwd: string,
  args: readonly string[],
  file: string
): Record<string, unknown> | null {
  const run = spawnWithin(RUN, [eslint, ...args, "--print-config", file], { cwd });
  if (run.exitCode !== 0) {
    throw new Error(`eslint --print-config exited ${run.exitCode}:\n${run.stderr.toString()}`);
  }
  const stdout = run.stdout.toString().trim();
  if (stdout === "undefined") return null;
  const printed: { rules: Record<string, unknown> } = JSON.parse(stdout);
  return printed.rules;
}

/** The rules R2 gives a file of `web/src`: each rule of the React hook plugin's `recommended`
 *  flat set at error, `exhaustive-deps` and `unsupported-syntax` among them, but `rules-of-hooks`,
 *  which Biome holds, and `incompatible-library` off; and the switch rule at error. */
function webRules(): Record<string, unknown> {
  const recommended = Object.keys(reactHooks.configs.flat.recommended.rules);
  const off = ["react-hooks/rules-of-hooks", "react-hooks/incompatible-library"];
  // Each rule the expectation turns off or relies on is one of the set, so none of it is vacuous.
  expect(recommended).toEqual(
    expect.arrayContaining([...off, refsRule, depsRule, "react-hooks/unsupported-syntax"])
  );
  return {
    ...Object.fromEntries(recommended.map((rule) => [rule, off.includes(rule) ? [0] : [2]])),
    [switchRule]: [2],
  };
}

/** A tree the runner lints: the package's configuration, then `files` (path from the tree's root,
 *  text), with `suppressions` as its suppressions file. Its `tsconfig.json` holds the planted files
 *  of `web/src` by name. */
function lintTree(
  files: Readonly<Record<string, string>>,
  { suppressions = {} }: { suppressions?: object } = {}
): string {
  const tree = realpathSync(scratch());
  const dispatch = join(tree, "packages/dispatch");
  mkdirSync(dispatch, { recursive: true });
  cpSync(join(dispatchPackage, "eslint.config.js"), join(dispatch, "eslint.config.js"));
  // The configuration is an ES module; this says so to a Node that does not detect it.
  writeFileSync(join(dispatch, "package.json"), `${JSON.stringify({ type: "module" })}\n`);
  writeFileSync(
    join(dispatch, "eslint-suppressions.json"),
    `${JSON.stringify(suppressions, null, 2)}\n`
  );
  const webSources = Object.keys(files)
    .filter((path) => /^packages\/dispatch\/web\/src\/.*\.tsx?$/.test(path))
    .map((path) => path.slice("packages/dispatch/".length));
  writeFileSync(
    join(dispatch, "tsconfig.json"),
    `${JSON.stringify({ compilerOptions, include: webSources }, null, 2)}\n`
  );
  symlinkSync(join(repositoryRoot, "node_modules"), join(tree, "node_modules"));
  symlinkSync(join(dispatchPackage, "node_modules"), join(dispatch, "node_modules"));
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(tree, path)), { recursive: true });
    writeFileSync(join(tree, path), text);
  }
  return tree;
}

/** What one run of the runner over `tree`, with `args` after `--root`, did: its exit status,
 *  everything it printed, and each problem it printed on a line that names one of `paths`, as
 *  `<path>:<line> <rule>`. */
function lint(
  tree: string,
  paths: readonly string[],
  args: readonly string[] = []
): { code: number | null; output: string; problems: string[] } {
  const run = spawnWithin(RUN, [process.execPath, runner, "--root", tree, ...args], {
    cwd: dispatchPackage,
  });
  const output = `${run.stdout.toString()}${run.stderr.toString()}`;
  return { code: run.exitCode, output, problems: problemsIn(output, paths) };
}

/** Each problem a line of `printed` names, as `<path>:<line> <rule>`: the runner prints a problem
 *  as `<path>:<line>:<column> <level> <rule> <message>`, with `(no rule)` where ESLint names none. */
function problemsIn(printed: string, paths: readonly string[]): string[] {
  const problems: string[] = [];
  for (const text of printed.split("\n")) {
    const [at, , rule] = text.split(" ");
    const [path, line] = (at ?? "").split(":");
    if (path === undefined || !paths.includes(path)) continue;
    problems.push(`${path}:${line} ${rule === "(no" ? "(no rule)" : rule}`);
  }
  return problems.sort();
}

test("a web/src file takes the recommended react-hooks rules with rules-of-hooks and incompatible-library off, exhaustive-deps and unsupported-syntax at error, and switch-exhaustiveness-check at error, from packages/dispatch", () => {
  expect(printedRules(dispatchPackage, [], "web/src/app.tsx")).toEqual(webRules());
});

test("a web/src file takes the same rules when ESLint starts at the repository root, as the runner starts it", () => {
  const printed = printedRules(
    repositoryRoot,
    ["--config", "packages/dispatch/eslint.config.js"],
    "packages/dispatch/web/src/app.tsx"
  );
  expect(printed).toEqual(webRules());
});

test("no block of the configuration takes an e2e, scripts or proof-editor file", () => {
  const files = [
    "packages/dispatch/e2e/planted.ts",
    "packages/dispatch/web/scripts/planted.ts",
    "packages/proof-editor/src/planted.ts",
  ];
  const fromRoot = ["--config", "packages/dispatch/eslint.config.js"];
  for (const file of files) expect(printedRules(repositoryRoot, fromRoot, file), file).toBeNull();
});

test("a web/src file lints with type information from the program that holds it, and no parser error", () => {
  // The package's tsconfig.json lists no file and references its programs, so the type
  // information of a web/src file comes from the referenced program that holds it. The switch
  // rule, which needs a type, reports in each file where a parser error would stand in its place.
  const planted = [
    "packages/dispatch/web/src/features/margin/MentionComposer.margin.test.tsx",
    "packages/dispatch/web/src/features/margin/margin-sides.ts",
  ];
  const tree = lintTree(Object.fromEntries(planted.map((path) => [path, unmatchedSide])));
  const dispatch = join(tree, "packages/dispatch");
  const program = { ...compilerOptions, noEmit: false, composite: true, emitDeclarationOnly: true };
  writeFileSync(
    join(dispatch, "web/tsconfig.app.json"),
    `${JSON.stringify({ compilerOptions: program, include: ["src/**/*.ts", "src/**/*.tsx"] }, null, 2)}\n`
  );
  writeFileSync(
    join(dispatch, "tsconfig.json"),
    `${JSON.stringify({ files: [], references: [{ path: "web/tsconfig.app.json" }] }, null, 2)}\n`
  );
  const { code, output, problems } = lint(tree, planted);
  expect({ code, problems }, output).toEqual({
    code: 1,
    problems: planted.map((path) => `${path}:4 ${switchRule}`).sort(),
  });
});

test("the runner prints the count of files ESLint linted and exits 0 on a clean tree", () => {
  const tree = lintTree({
    "packages/dispatch/web/src/clean.ts": "export const clean = 1;\n",
    "packages/dispatch/web/src/features/margin/Clean.tsx":
      "export function Clean() {\n  return <p>clean</p>;\n}\n",
    // None of these is a file the runner lints: two are outside its root, two are no TypeScript.
    "packages/dispatch/e2e/clean-step.ts": "export const step = 1;\n",
    "packages/dispatch/web/scripts/clean-tool.ts": "export const tool = 1;\n",
    "packages/dispatch/web/src/clean.css": "p {\n  margin: 0;\n}\n",
    "packages/dispatch/web/src/clean-asset.js": "export const asset = 1;\n",
  });
  const { code, output } = lint(tree, []);
  expect({ code, counted: output.includes("ESLint checked 2 files.") }, output).toEqual({
    code: 0,
    counted: true,
  });
});

test("the runner prints UNKNOWN and fails where web/src holds no TypeScript file to lint", () => {
  const tree = lintTree({
    "packages/dispatch/web/src/clean.css": "p {\n  margin: 0;\n}\n",
    "packages/dispatch/web/src/clean-asset.js": "export const asset = 1;\n",
  });
  const { code, output } = lint(tree, []);
  expect(
    {
      failed: code !== 0,
      counted: output.includes("ESLint checked 0 files."),
      unknown: output.includes("UNKNOWN"),
    },
    output
  ).toEqual({ failed: true, counted: true, unknown: true });
});

test("the runner fails a render-time ref write and names react-hooks/refs", () => {
  const path = "packages/dispatch/web/src/features/margin/useLatest.ts";
  const { code, output, problems } = lint(lintTree({ [path]: renderTimeRefWrite }), [path]);
  expect({ code, problems }, output).toEqual({ code: 1, problems: [`${path}:5 ${refsRule}`] });
});

test("the runner fails a switch that misses a member of a union and names the rule", () => {
  const files = {
    "packages/dispatch/web/src/features/margin/edge.ts": unmatchedSide,
    // The same switch with both members, which the rule passes.
    "packages/dispatch/web/src/features/margin/edge-whole.ts": unmatchedSide.replace(
      "      return 0;\n",
      '      return 0;\n    case "right":\n      return 1;\n'
    ),
  };
  const { code, output, problems } = lint(lintTree(files), Object.keys(files));
  expect({ code, problems }, output).toEqual({
    code: 1,
    problems: [`packages/dispatch/web/src/features/margin/edge.ts:4 ${switchRule}`],
  });
});

test("an eslint-disable comment turns no rule off: a missing effect dependency under one still fails", () => {
  const path = "packages/dispatch/web/src/features/margin/useTitle.ts";
  const { code, output, problems } = lint(lintTree({ [path]: silencedMissingDependency }), [path]);
  // ESLint also reports the comment itself, with no rule, as a warning: it has no effect.
  expect({ code, problems }, output).toEqual({
    code: 1,
    problems: [`${path}:6 (no rule)`, `${path}:7 ${depsRule}`],
  });
});

test("a suppressions entry holds its file's breaches, and one that counts more than its file has fails", () => {
  const path = "packages/dispatch/web/src/features/margin/useLatest.ts";
  const files = { [path]: renderTimeRefWrite };

  const held = lint(lintTree(files, { suppressions: { [path]: { [refsRule]: { count: 1 } } } }), [
    path,
  ]);
  expect({ code: held.code, problems: held.problems }, held.output).toEqual({
    code: 0,
    problems: [],
  });

  const surplus = lint(
    lintTree(files, { suppressions: { [path]: { [refsRule]: { count: 2 } } } }),
    [path]
  );
  expect(
    {
      code: surplus.code,
      named: surplus.output.includes("There are suppressions left that do not occur anymore"),
    },
    surplus.output
  ).toEqual({ code: 2, named: true });
});

test("the runner fails an entry for a path that it does not lint, and names the path", () => {
  const linted = "packages/dispatch/web/src/features/margin/useLatest.ts";
  const deleted = "packages/dispatch/web/src/features/margin/Deleted.tsx";
  const outsideRoot = "packages/dispatch/web/scripts/useLatest.ts";
  const tree = lintTree(
    { [linted]: renderTimeRefWrite, [outsideRoot]: renderTimeRefWrite },
    {
      suppressions: {
        [linted]: { [refsRule]: { count: 1 } },
        [deleted]: { [refsRule]: { count: 1 } },
        [outsideRoot]: { [refsRule]: { count: 1 } },
      },
    }
  );
  const { code, output } = lint(tree, [linted]);
  const stale = output.split("\n").filter((line) => line.includes("names no file under"));
  expect(
    {
      failed: code !== 0,
      deleted: stale.some((line) => line.includes(deleted)),
      outsideRoot: stale.some((line) => line.includes(outsideRoot)),
      linted: stale.some((line) => line.includes(linted)),
    },
    output
  ).toEqual({ failed: true, deleted: true, outsideRoot: true, linted: false });
});

/** What is wrong with `share` as a split of `files` into `total` shares: each file no share holds,
 *  and each file two shares hold. */
function splitFaults(
  files: readonly string[],
  total: number,
  share: (files: readonly string[], shard: Shard) => string[]
): { missing: string[]; twice: string[] } {
  const held = Array.from({ length: total }, (_, index) => share(files, { index, total })).flat();
  return {
    missing: files.filter((file) => !held.includes(file)),
    twice: files.filter((file) => held.indexOf(file) !== held.lastIndexOf(file)),
  };
}

test("the shares of the listed files hold each file once, for each count of shards up to 8", () => {
  const sources = [
    "packages/dispatch/web/src/app.tsx",
    "packages/dispatch/web/src/features/margin/edge.ts",
    "packages/dispatch/web/src/features/margin/Margin.tsx",
    "packages/dispatch/web/src/features/margin/deep/er/useLatest.ts",
    "packages/dispatch/web/src/types.d.ts",
    "packages/dispatch/web/src/z-last.ts",
    "packages/dispatch/web/src/vite-env.d.ts",
  ];
  const tree = realpathSync(scratch());
  const others = [
    "packages/dispatch/web/src/clean.css",
    "packages/dispatch/web/src/clean-asset.js",
    "packages/dispatch/web/src/node_modules/dependency/index.ts",
    "packages/dispatch/web/scripts/tool.ts",
  ];
  for (const path of [...sources, ...others]) {
    mkdirSync(dirname(join(tree, path)), { recursive: true });
    writeFileSync(join(tree, path), "export {};\n");
  }
  const files = lintedFiles(tree);
  expect(files).toEqual([...sources].sort());
  for (let total = 1; total <= 8; total += 1) {
    expect(splitFaults(files, total, shareOf), `${total} shards`).toEqual({
      missing: [],
      twice: [],
    });
  }
  // Controls: a split whose last share drops its last file, and one whose share 0 also takes the
  // first file of share 1, so that the check above can fail both ways.
  const last = { index: 2, total: 3 };
  const dropsLast = (list: readonly string[], shard: Shard) =>
    shard.index === last.index ? shareOf(list, shard).slice(0, -1) : shareOf(list, shard);
  const second = { index: 1, total: 3 };
  const doubles = (list: readonly string[], shard: Shard) =>
    shard.index === 0
      ? [...shareOf(list, shard), ...shareOf(list, second).slice(0, 1)]
      : shareOf(list, shard);
  expect(splitFaults(files, 3, dropsLast).missing).toEqual(shareOf(files, last).slice(-1));
  expect(splitFaults(files, 3, doubles).twice).toEqual(shareOf(files, second).slice(0, 1));
  expect(LINT_ROOT).toBe("packages/dispatch/web/src");
});

test("the shares put the files of one TypeScript program together: app files, then the build's, then tests", () => {
  const files = [
    "packages/dispatch/web/src/__tests__/setup.ts",
    "packages/dispatch/web/src/app.test.tsx",
    "packages/dispatch/web/src/app.tsx",
    "packages/dispatch/web/src/asset-sizes-in-build.ts",
    "packages/dispatch/web/src/features/doc/doc-fixture.ts",
    "packages/dispatch/web/src/features/doc/ProofDocument.tsx",
    "packages/dispatch/web/src/features/doc/proof.test.selection.ts",
    "packages/dispatch/web/src/lib/paths.ts",
  ];
  expect([0, 1, 2, 3].map((index) => shareOf(files, { index, total: 4 }))).toEqual([
    [
      "packages/dispatch/web/src/app.tsx",
      "packages/dispatch/web/src/features/doc/ProofDocument.tsx",
    ],
    ["packages/dispatch/web/src/lib/paths.ts", "packages/dispatch/web/src/asset-sizes-in-build.ts"],
    ["packages/dispatch/web/src/__tests__/setup.ts", "packages/dispatch/web/src/app.test.tsx"],
    [
      "packages/dispatch/web/src/features/doc/doc-fixture.ts",
      "packages/dispatch/web/src/features/doc/proof.test.selection.ts",
    ],
  ]);
});

test("each shard lints its share alone, and share 0 alone fails a key for a file that is not listed", () => {
  const paths = [
    "packages/dispatch/web/src/features/margin/a-edge.ts",
    "packages/dispatch/web/src/features/margin/b-edge.ts",
  ];
  const deleted = "packages/dispatch/web/src/features/margin/Deleted.tsx";
  const tree = lintTree(
    { [paths[0]]: unmatchedSide, [paths[1]]: unmatchedSide },
    { suppressions: { [deleted]: { [refsRule]: { count: 1 } } } }
  );
  const shares = [0, 1].map((index) => lint(tree, paths, ["--shard", `${index}/2`]));
  expect(
    shares.map(({ code, output, problems }) => ({
      code,
      problems,
      counted: output.match(/ESLint checked \d+ files \(share \d of 2\)\./)?.[0],
      stale: output.includes(`holds ${deleted}`),
    })),
    shares.map(({ output }) => output).join("\n")
  ).toEqual([
    {
      code: 1,
      problems: [`${paths[0]}:4 ${switchRule}`],
      counted: "ESLint checked 1 files (share 0 of 2).",
      stale: true,
    },
    {
      code: 1,
      problems: [`${paths[1]}:4 ${switchRule}`],
      counted: "ESLint checked 1 files (share 1 of 2).",
      stale: false,
    },
  ]);
});

test("--prune-suppressions drops the entries of a deleted file and of a file outside web/src", () => {
  const linted = "packages/dispatch/web/src/features/margin/useLatest.ts";
  const deleted = "packages/dispatch/web/src/features/margin/Deleted.tsx";
  const outsideRoot = "packages/dispatch/web/scripts/useLatest.ts";
  const tree = lintTree(
    { [linted]: renderTimeRefWrite, [outsideRoot]: renderTimeRefWrite },
    {
      suppressions: {
        [linted]: { [refsRule]: { count: 1 } },
        [deleted]: { [refsRule]: { count: 1 } },
        [outsideRoot]: { [refsRule]: { count: 1 } },
      },
    }
  );
  const { code, output } = lint(tree, [linted], ["--prune-suppressions"]);
  const written = readFileSync(join(tree, "packages/dispatch/eslint-suppressions.json"), "utf8");
  expect({ code, written }, output).toEqual({
    code: 0,
    written: `${JSON.stringify({ [linted]: { [refsRule]: { count: 1 } } }, null, 2)}\n`,
  });
});

test("the runner refuses a shard with a write of the suppressions file, and a shard it cannot read", () => {
  const tree = lintTree({ "packages/dispatch/web/src/clean.ts": "export const clean = 1;\n" });
  const refused = [
    ["--shard", "0/2", "--prune-suppressions"],
    ["--shard", "2/2"],
    ["--shard", "0/0"],
    ["--shard", "1"],
  ].map((args) => lint(tree, [], args).code);
  expect(refused).toEqual([2, 2, 2, 2]);
});

test("lint:code runs lint:biome's Biome command, then the runner, so Bazel's lint_biome checks what bun run lint checks", () => {
  const manifest: { scripts: Record<string, string> } = JSON.parse(
    readFileSync(join(dispatchPackage, "package.json"), "utf8")
  );
  const { "lint:biome": biome, "lint:code": code } = manifest.scripts;
  expect({ biome: biome?.startsWith("bunx biome check "), code }).toEqual({
    biome: true,
    code: `${biome} && bun web/scripts/lint-eslint.ts`,
  });
});
