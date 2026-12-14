/** The scope of `packages/dispatch/eslint.config.js` and the runner `web/scripts/lint-eslint.ts`
 *  (INFRA-7727's R2).
 *
 *  The configuration rows read the rules ESLint gives a file, as `eslint --print-config` prints
 *  them: a rule's level is a number array, `[2]` error and `[0]` off, and the complexity rule is
 *  `[2, 15]`. They read the package's own configuration from `packages/dispatch`, where ESLint
 *  finds it, and from the repository root with `--config`, where the runner starts ESLint. They
 *  type-check nothing.
 *
 *  A typed lint of one file under the package's own `tsconfig.json` builds the whole program, so
 *  each row that lints builds a tree of its own: the package's `eslint.config.js` at
 *  `packages/dispatch/`, a `tsconfig.json` beside it that holds only the planted files of
 *  `web/src`, a suppressions file, links named `node_modules` at the tree's root and at
 *  `packages/dispatch/` to the workspace's own (so the configuration's imports resolve), a clean
 *  file in each of the runner's four roots (ESLint refuses a root that holds no file it lints),
 *  and the row's own files. It runs the runner with `--root <tree>` and reads what it printed.
 */

import { expect, test } from "bun:test";
import { cpSync, mkdirSync, readFileSync, realpathSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../../", import.meta.url));
const repositoryRoot = fileURLToPath(new URL("../../../../", import.meta.url));
/** The bin of the package's own ESLint devDependency. */
const eslint = join(dispatchPackage, "node_modules/.bin/eslint");
const runner = join(dispatchPackage, "web/scripts/lint-eslint.ts");
const biome = join(repositoryRoot, "node_modules/.bin/biome");
const fixtures = fileURLToPath(new URL("fixtures/lint/", import.meta.url));
const scratch = temporaryDirectories("lint-eslint-config");

const complexityRule = "sonarjs/cognitive-complexity";
const refsRule = "react-hooks/refs";
const switchRule = "@typescript-eslint/switch-exhaustiveness-check";
const fromRoot = ["--config", "packages/dispatch/eslint.config.js"];
const everySource = ["ts", "tsx", "mts", "cts", "js", "jsx", "mjs", "cjs"];

/** The compiler options of `packages/dispatch/tsconfig.json` that decide how a planted file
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

/** One clean file in each root the runner lints. */
const cleanRoots: Readonly<Record<string, string>> = {
  "packages/dispatch/web/src/clean.ts": "export const clean = 1;\n",
  "packages/dispatch/e2e/clean.ts": "export const clean = 1;\n",
  "packages/proof-editor/src/clean.ts": "export const clean = 1;\n",
  "packages/proof-editor/tests/clean.ts": "export const clean = 1;\n",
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

/** A function named on line 1 whose cognitive complexity is `ifs`: each `if` at the top of its
 *  body adds one, and nothing else adds any. */
function weighing(ifs: number, typed: boolean): string {
  const branches = Array.from(
    { length: ifs },
    (_, index) => `  if (n > ${index + 1}) {\n    total += ${index + 1};\n  }\n`
  ).join("");
  const signature = typed ? "weight(n: number): number" : "weight(n)";
  return `export function ${signature} {\n  let total = 0;\n${branches}  return total;\n}\n`;
}

/** The rules ESLint gives `file`, as `eslint --print-config` prints them, run at `cwd` with
 *  `args` before the flag. */
async function printedRules(
  cwd: string,
  args: readonly string[],
  file: string
): Promise<Record<string, unknown>> {
  const run = await runBounded({
    argv: [eslint, ...args, "--print-config", file],
    bound: "short",
    cwd,
    from: import.meta.url,
  });
  if (run.code !== 0) throw new Error(`${run.named} exited ${run.code}:\n${run.stderr}`);
  const printed: { rules: Record<string, unknown> } = JSON.parse(run.stdout);
  return printed.rules;
}

/** The rules ESLint gives each of `files`, by file, from ESLint's `calculateConfigForFile`, the
 *  lookup `--print-config` prints, all in one Node process: the flag takes one file a run, and
 *  each run loads the configuration again, about two seconds in a pod. `configFile` is the run's
 *  `--config`, or undefined where ESLint finds the configuration from `cwd`. */
async function rulesOfEach(
  cwd: string,
  configFile: string | undefined,
  files: readonly string[]
): Promise<Record<string, unknown>> {
  const api = pathToFileURL(Bun.resolveSync("eslint", dispatchPackage)).href;
  const options = configFile === undefined ? {} : { overrideConfigFile: configFile };
  const script = [
    `const { ESLint } = await import(${JSON.stringify(api)});`,
    `const eslint = new ESLint(${JSON.stringify(options)});`,
    "const printed = {};",
    `for (const file of ${JSON.stringify(files)}) {`,
    "  printed[file] = (await eslint.calculateConfigForFile(file))?.rules ?? null;",
    "}",
    "process.stdout.write(JSON.stringify(printed));",
  ].join("\n");
  const run = await runBounded({
    argv: ["node", "--input-type=module", "--eval", script],
    bound: "short",
    cwd,
    from: import.meta.url,
  });
  if (run.code !== 0) throw new Error(`${run.named} exited ${run.code}:\n${run.stderr}`);
  return JSON.parse(run.stdout);
}

/** The rules R2 gives a file of `web/src`: each rule of the React hook plugin's `recommended`
 *  flat set at error, `exhaustive-deps` among them, but `rules-of-hooks`, which Biome holds, and
 *  `incompatible-library` off; the switch rule at error; and the complexity rule at 15. */
async function webRules(): Promise<Record<string, unknown>> {
  // Loaded here, not at the top of the file: the package is a devDependency INFRA-7727 adds, and a
  // missing one must fail the two rows that read it, not every row of the file at its load.
  const { default: reactHooks } = await import("eslint-plugin-react-hooks");
  const recommended = Object.keys(reactHooks.configs.flat.recommended.rules);
  const off = ["react-hooks/rules-of-hooks", "react-hooks/incompatible-library"];
  // Each rule the expectation turns off or relies on is one of the set, so none of it is vacuous.
  expect(recommended).toEqual(
    expect.arrayContaining([
      ...off,
      refsRule,
      "react-hooks/exhaustive-deps",
      "react-hooks/unsupported-syntax",
    ])
  );
  return {
    ...Object.fromEntries(recommended.map((rule) => [rule, off.includes(rule) ? [0] : [2]])),
    [switchRule]: [2],
    [complexityRule]: [2, 15],
  };
}

/** A tree the runner lints: the package's configuration and the clean root files, then `files`
 *  (path from the tree's root, text), with `suppressions` as its suppressions file. Its
 *  `tsconfig.json` holds the planted files of `web/src` by name, or `include` where given. */
function lintTree(
  files: Readonly<Record<string, string>>,
  { include, suppressions = {} }: { include?: readonly string[]; suppressions?: object } = {}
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
  const planted = { ...cleanRoots, ...files };
  const webSources = Object.keys(planted)
    .filter((path) => /^packages\/dispatch\/web\/src\/.*\.tsx?$/.test(path))
    .map((path) => path.slice("packages/dispatch/".length));
  writeFileSync(
    join(dispatch, "tsconfig.json"),
    `${JSON.stringify({ compilerOptions, include: include ?? webSources }, null, 2)}\n`
  );
  symlinkSync(join(repositoryRoot, "node_modules"), join(tree, "node_modules"));
  symlinkSync(join(dispatchPackage, "node_modules"), join(dispatch, "node_modules"));
  for (const [path, text] of Object.entries(planted)) {
    mkdirSync(dirname(join(tree, path)), { recursive: true });
    writeFileSync(join(tree, path), text);
  }
  return tree;
}

/** What one run of the runner over `tree` did: its exit status, everything it printed, and each
 *  problem it printed on a line that names one of `paths`, as `<path>:<line> <rule>`, on either
 *  stream. */
async function lint(
  tree: string,
  paths: readonly string[]
): Promise<{ code: number; output: string; problems: string[] }> {
  const run = await runBounded({
    argv: [process.execPath, runner, "--root", tree],
    bound: "short",
    cwd: dispatchPackage,
    from: import.meta.url,
  });
  return {
    code: run.code,
    output: `${run.named}\n${run.stdout}${run.stderr}`,
    problems: problemsIn(`${run.stdout}\n${run.stderr}`, paths),
  };
}

/** Each problem a line of `printed` names, as `<path>:<line> <rule>`, whatever order the line
 *  writes them in: the one of `paths` the line holds as a word, the first line number after it,
 *  and the first word shaped like a rule id, or `(no rule)` where the line names none. */
function problemsIn(printed: string, paths: readonly string[]): string[] {
  const problems: string[] = [];
  for (const text of printed.split("\n")) {
    const words = text.split(/[\s:(),[\]]+/);
    const at = words.findIndex((word) => paths.includes(word));
    if (at === -1) continue;
    const line = words.slice(at + 1).find((word) => /^\d+$/.test(word));
    const rule = words.find((word) => /^@?[\w-]+\/[\w-]+$/.test(word)) ?? "(no rule)";
    problems.push(`${words[at]}:${line ?? "?"} ${rule}`);
  }
  return problems.sort();
}

test(
  "a web/src file takes the recommended react-hooks rules with rules-of-hooks and incompatible-library off, exhaustive-deps and unsupported-syntax at error, switch-exhaustiveness-check at error and cognitive-complexity at 15, from packages/dispatch",
  async () => {
    const printed = await printedRules(dispatchPackage, [], "web/src/app.tsx");
    expect(printed).toEqual(await webRules());
  },
  rowLimit("short")
);

test(
  "a web/src file takes the same rules when ESLint starts at the repository root",
  async () => {
    const printed = await printedRules(
      repositoryRoot,
      fromRoot,
      "packages/dispatch/web/src/app.tsx"
    );
    expect(printed).toEqual(await webRules());
  },
  rowLimit("short")
);

test(
  "an e2e .ts, .tsx, .mts, .cts, .js, .jsx, .mjs or .cjs file takes cognitive-complexity at 15 and no other rule",
  async () => {
    const complexityAlone = { [complexityRule]: [2, 15] };
    const inPackage = everySource.map((extension) => `e2e/planted.${extension}`);
    expect(await rulesOfEach(dispatchPackage, undefined, inPackage)).toEqual(
      Object.fromEntries(inPackage.map((file) => [file, complexityAlone]))
    );
    const inRoot = everySource.map(
      (extension) => `packages/dispatch/e2e/__tests__/planted.${extension}`
    );
    expect(await rulesOfEach(repositoryRoot, fromRoot[1], inRoot)).toEqual(
      Object.fromEntries(inRoot.map((file) => [file, complexityAlone]))
    );
  },
  rowLimit("short", "short")
);

test(
  "a proof-editor src or tests file, of each of those extensions, takes cognitive-complexity at 15 and no other rule",
  async () => {
    const files = ["packages/proof-editor/src/editor", "packages/proof-editor/tests"].flatMap(
      (directory) => everySource.map((extension) => `${directory}/planted.${extension}`)
    );
    expect(await rulesOfEach(repositoryRoot, fromRoot[1], files)).toEqual(
      Object.fromEntries(files.map((file) => [file, { [complexityRule]: [2, 15] }]))
    );
  },
  rowLimit("short")
);

test(
  "a web/src file lints with type information from the program that holds it, and no parser error",
  async () => {
    // The package's tsconfig.json lists no file and references its programs, so the type
    // information of a web/src file comes from the referenced program that holds it. The switch
    // rule, which needs a type, reports in each file where a parser error would stand in its place.
    const planted = [
      "packages/dispatch/web/src/features/margin/MentionComposer.margin.test.tsx",
      "packages/dispatch/web/src/features/margin/margin-sides.ts",
    ];
    const tree = lintTree(Object.fromEntries(planted.map((path) => [path, unmatchedSide])));
    const dispatch = join(tree, "packages/dispatch");
    const program = {
      ...compilerOptions,
      noEmit: false,
      composite: true,
      emitDeclarationOnly: true,
    };
    writeFileSync(
      join(dispatch, "web/tsconfig.app.json"),
      `${JSON.stringify({ compilerOptions: program, include: ["src/**/*.ts", "src/**/*.tsx"] }, null, 2)}\n`
    );
    writeFileSync(
      join(dispatch, "tsconfig.json"),
      `${JSON.stringify({ files: [], references: [{ path: "web/tsconfig.app.json" }] }, null, 2)}\n`
    );
    const { code, output, problems } = await lint(tree, planted);
    expect({ code, problems }, output).toEqual({
      code: 1,
      problems: planted.map((path) => `${path}:4 ${switchRule}`).sort(),
    });
  },
  rowLimit("short")
);

test(
  "the runner prints the count of files ESLint linted and exits 0 on a clean tree",
  async () => {
    const clean = lintTree({
      "packages/dispatch/web/src/features/margin/Clean.tsx":
        "export function Clean() {\n  return <p>clean</p>;\n}\n",
      "packages/dispatch/e2e/clean-step.mjs": "export const step = 1;\n",
      "packages/proof-editor/tests/clean-step.js": "export const step = 1;\n",
      // Neither is a file the runner lints: one is outside its roots, one is no source.
      "packages/dispatch/web/scripts/clean-tool.ts": "export const tool = 1;\n",
      "packages/dispatch/web/src/clean.css": "p {\n  margin: 0;\n}\n",
    });
    const linted = await lint(clean, []);
    expect(
      { code: linted.code, counted: linted.output.includes("ESLint checked 7 files.") },
      linted.output
    ).toEqual({ code: 0, counted: true });

    // ESLint's results as they were captured (fixtures/lint/eslint-results.json): a clean file,
    // suppressed messages in seven files, one error and one warning, in a tree whose suppressions
    // file is the one they were read with. A stand-in ESLint at the tree's root prints them and
    // exits 1, as ESLint did; the count is of every file in them, and only the two messages that
    // were not suppressed are problems.
    const standIn = realpathSync(scratch());
    const results = readFileSync(join(fixtures, "eslint-results.json"), "utf8").replaceAll(
      "/repo/",
      `${standIn}/`
    );
    const resultFiles: { filePath: string }[] = JSON.parse(results);
    const resultPaths = resultFiles.map(({ filePath }) => filePath.slice(standIn.length + 1));
    mkdirSync(join(standIn, "packages/dispatch"), { recursive: true });
    cpSync(
      join(dispatchPackage, "eslint.config.js"),
      join(standIn, "packages/dispatch/eslint.config.js")
    );
    cpSync(
      join(fixtures, "eslint-suppressions-sample.json"),
      join(standIn, "packages/dispatch/eslint-suppressions.json")
    );
    mkdirSync(join(standIn, "node_modules/.bin"), { recursive: true });
    writeFileSync(
      join(standIn, "node_modules/.bin/eslint"),
      `#!/usr/bin/env node\nprocess.stdout.write(${JSON.stringify(results)});\nprocess.exitCode = 1;\n`,
      { mode: 0o755 }
    );
    const captured = await lint(standIn, resultPaths);
    expect(
      {
        code: captured.code,
        counted: captured.output.includes(`ESLint checked ${resultPaths.length} files.`),
        problems: captured.problems,
      },
      captured.output
    ).toEqual({
      code: 1,
      counted: true,
      problems: [
        "packages/dispatch/web/src/features/margin/margin-gap.ts:1 (no rule)",
        `packages/dispatch/web/src/features/margin/useMarginWidth.ts:5 ${refsRule}`,
      ],
    });
  },
  rowLimit("short", "short")
);

test(
  "the runner fails a function of cognitive complexity 16 and passes one of 15, in web/src and in a .js file under proof-editor/tests",
  async () => {
    const files = {
      "packages/dispatch/web/src/features/margin/weight-15.ts": weighing(15, true),
      "packages/dispatch/web/src/features/margin/weight-16.ts": weighing(16, true),
      "packages/proof-editor/tests/weight-15.js": weighing(15, false),
      "packages/proof-editor/tests/weight-16.js": weighing(16, false),
    };
    const { code, output, problems } = await lint(lintTree(files), Object.keys(files));
    expect({ code, problems }, output).toEqual({
      code: 1,
      problems: [
        `packages/dispatch/web/src/features/margin/weight-16.ts:1 ${complexityRule}`,
        `packages/proof-editor/tests/weight-16.js:1 ${complexityRule}`,
      ],
    });
  },
  rowLimit("short")
);

test(
  "the runner fails a render-time ref write and names react-hooks/refs",
  async () => {
    const path = "packages/dispatch/web/src/features/margin/useLatest.ts";
    const { code, output, problems } = await lint(lintTree({ [path]: renderTimeRefWrite }), [path]);
    expect({ code, problems }, output).toEqual({ code: 1, problems: [`${path}:5 ${refsRule}`] });
  },
  rowLimit("short")
);

test(
  "the runner fails a switch that misses a member of a union and names the rule",
  async () => {
    const files = {
      "packages/dispatch/web/src/features/margin/edge.ts": unmatchedSide,
      // The same switch with both members, which the rule passes.
      "packages/dispatch/web/src/features/margin/edge-whole.ts": unmatchedSide.replace(
        "      return 0;\n",
        '      return 0;\n    case "right":\n      return 1;\n'
      ),
    };
    const { code, output, problems } = await lint(lintTree(files), Object.keys(files));
    expect({ code, problems }, output).toEqual({
      code: 1,
      problems: [`packages/dispatch/web/src/features/margin/edge.ts:4 ${switchRule}`],
    });
  },
  rowLimit("short")
);

test(
  "the runner fails an entry that counts more breaches than a linted file has",
  async () => {
    const path = "packages/dispatch/web/src/features/margin/weight-16.ts";
    const files = { [path]: weighing(16, true) };

    const held = await lint(
      lintTree(files, { suppressions: { [path]: { [complexityRule]: { count: 1 } } } }),
      [path]
    );
    expect({ code: held.code, problems: held.problems }, held.output).toEqual({
      code: 0,
      problems: [],
    });

    const surplus = await lint(
      lintTree(files, { suppressions: { [path]: { [complexityRule]: { count: 2 } } } }),
      [path]
    );
    expect(
      {
        code: surplus.code,
        named: surplus.output.includes("There are suppressions left that do not occur anymore"),
      },
      surplus.output
    ).toEqual({ code: 2, named: true });
  },
  rowLimit("short", "short")
);

test(
  "the runner fails an entry for a path that it does not lint, and names the path",
  async () => {
    const linted = "packages/dispatch/web/src/features/margin/weight-16.ts";
    const deleted = "packages/dispatch/web/src/features/margin/Deleted.tsx";
    const outsideRoots = "packages/dispatch/web/scripts/weight-16.ts";
    const tree = lintTree(
      { [linted]: weighing(16, true), [outsideRoots]: weighing(16, true) },
      {
        suppressions: {
          [linted]: { [complexityRule]: { count: 1 } },
          [deleted]: { [refsRule]: { count: 1 } },
          [outsideRoots]: { [complexityRule]: { count: 1 } },
        },
      }
    );
    const { code, output } = await lint(tree, [linted]);
    const named = output.slice(output.indexOf("\n") + 1);
    expect(
      {
        failed: code !== 0,
        deleted: named.includes(deleted),
        outsideRoots: named.includes(outsideRoots),
        linted: named.includes(linted),
      },
      output
    ).toEqual({ failed: true, deleted: true, outsideRoots: true, linted: false });
  },
  rowLimit("short")
);

test(
  "the runner fails an eslint-disable comment on a line with no breach, which Biome passes, as a warning under --max-warnings 0",
  async () => {
    const path = "packages/dispatch/web/src/features/margin/quiet.ts";
    const tree = lintTree({
      [path]: "// eslint-disable-next-line sonarjs/cognitive-complexity\nexport const quiet = 1;\n",
    });
    writeFileSync(join(tree, ".gitignore"), "node_modules/\n");
    cpSync(join(repositoryRoot, "biome.json"), join(tree, "biome.json"));
    cpSync(
      join(dispatchPackage, "biome-lengths.json"),
      join(tree, "packages/dispatch/biome-lengths.json")
    );
    const checked = await runBounded({
      argv: [biome, "check", "--error-on-warnings", "--diagnostic-level=warn", path],
      bound: "short",
      cwd: tree,
      from: import.meta.url,
    });
    expect(checked.code, `${checked.stdout}${checked.stderr}`).toBe(0);

    const { code, output, problems } = await lint(tree, [path]);
    expect({ code, problems }, output).toEqual({ code: 1, problems: [`${path}:1 (no rule)`] });
  },
  rowLimit("short", "short")
);
