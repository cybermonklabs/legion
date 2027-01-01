/** The planted trees and runs that `eslint-config.test.ts` and `lint-eslint.test.ts` share.
 *
 *  A typed lint of one file under the package's own `tsconfig.json` builds the whole program, so
 *  each row that lints builds a tree of its own: the package's `eslint.config.js` at
 *  `packages/dispatch/`, a `tsconfig.json` beside it that holds only the planted files of
 *  `web/src`, a suppressions file, links named `node_modules` at the tree's root and at
 *  `packages/dispatch/` to the workspace's own (so the configuration's imports resolve), and the
 *  row's own files. It runs the runner `web/scripts/lint-eslint.ts` with `--root <tree>` and reads
 *  what it printed.
 */

import { cpSync, mkdirSync, realpathSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import type { TemporaryDirectoryMaker } from "@legion/test-fixtures/temporary-directories";

export const dispatchPackage = fileURLToPath(new URL("../", import.meta.url));
export const repositoryRoot = fileURLToPath(new URL("../../../", import.meta.url));
/** The bin of the package's own ESLint devDependency. */
export const eslint = join(dispatchPackage, "node_modules/.bin/eslint");
const runner = join(dispatchPackage, "web/scripts/lint-eslint.ts");

export const refsRule = "react-hooks/refs";
export const depsRule = "react-hooks/exhaustive-deps";
export const switchRule = "@typescript-eslint/switch-exhaustiveness-check";

/** The bound of one ESLint run over a planted tree or of one `--print-config`; each takes a few
 *  seconds in a pod. */
export const RUN = { boundMs: 45_000, part: "ESLint" } as const;

/** The compiler options of `packages/dispatch/tsconfig.base.json` that decide how a planted file
 *  parses and resolves. No `types`: the package's own list loads Bun's and Vite's types, which no
 *  planted file reads. */
export const compilerOptions = {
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
export const unmatchedSide = `export type Side = "left" | "right";

export function edge(side: Side): number {
  switch (side) {
    case "left":
      return 0;
  }
  return 1;
}
`;

/** A hook that writes its ref while it renders, on line 5. */
export const renderTimeRefWrite = `import { useRef } from "react";

export function useLatest<T>(value: T) {
  const latest = useRef(value);
  latest.current = value;
  return latest;
}
`;

/** An effect that reads \`label\` and leaves it out of its dependencies, which the rule reports
 *  on line 7, under a comment on line 6 that turns the rule off there where ESLint reads inline
 *  configuration. */
export const silencedMissingDependency = `import { useEffect } from "react";

export function useTitle(label: string): void {
  useEffect(() => {
    document.title = label;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
}
`;

/** The maker of trees the runner lints, each in a directory of `scratch`: the package's
 *  configuration, then `files` (path from the tree's root, text), with `suppressions` as its
 *  suppressions file. Its `tsconfig.json` holds the planted files of `web/src` by name. */
export function lintTrees(scratch: TemporaryDirectoryMaker) {
  return (
    files: Readonly<Record<string, string>>,
    { suppressions = {} }: { suppressions?: object } = {}
  ): string => {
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
  };
}

/** What one run of the runner over `tree`, with `args` after `--root`, did: its exit status,
 *  everything it printed, and each problem it printed on a line that names one of `paths`, as
 *  `<path>:<line> <rule>`. */
export function lint(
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
