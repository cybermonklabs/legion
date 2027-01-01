/** The rules `packages/dispatch/eslint.config.js` gives a file.
 *
 *  The first rows read the rules ESLint gives a file, as `eslint --print-config` prints them: a
 *  rule's level is a number array, `[2]` error and `[0]` off. They read the package's own
 *  configuration from `packages/dispatch`, where ESLint finds it, and from the repository root with
 *  `--config`, where the runner starts ESLint. They type-check nothing. The other rows lint a
 *  planted tree with the runner (`lint-eslint-trees.ts`). `lint-eslint.test.ts` holds the runner's
 *  own rows.
 */

import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import reactHooks from "eslint-plugin-react-hooks";
import {
  compilerOptions,
  depsRule,
  dispatchPackage,
  eslint,
  lint,
  lintTrees,
  RUN,
  refsRule,
  renderTimeRefWrite,
  repositoryRoot,
  silencedMissingDependency,
  switchRule,
  unmatchedSide,
} from "./lint-eslint-trees";

const lintTree = lintTrees(temporaryDirectories("eslint-config"));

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
