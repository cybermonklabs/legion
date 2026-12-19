// packages/envoy-client/test/stack-commands-bundle.ts
//
// The drift check of //packages/envoy:envoy_stack_binaries, the directory each stack test names in
// LEGION_ENVOY_STACK_BIN: it must hold each command STACK_COMMANDS (test/envoy-stack.ts) names, as
// an executable file, and nothing else, since the TypeScript stack helpers start no other command
// from it. Its control takes one listed command out of a copy of the bundle and shows both this
// check and checkoutBinaries refusing it by name. //packages/envoy-client:stack_commands_bundle runs
// it with the bundle's runfile in STACK_COMMANDS_BUNDLE; its name holds no .test, so bun_test's glob
// leaves it out and the target runs it by path.

import { expect, test } from "bun:test";
import { mkdirSync, readdirSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { STACK_COMMANDS } from "./envoy-stack";

const makeDirectory = temporaryDirectories("stack-commands-bundle", { root: bunModuleRoot() });

/**
 * The child's bound: bun's start, envoy-stack.ts's load and one refused call. The target's
 * `--timeout 60000` (package.json's "//") is twice it, so the bound, not Bun's default, ends a slow
 * child.
 */
const CHILD_BOUND_MS = 30_000;

/**
 * The bundle: under Bazel its runfile, which STACK_COMMANDS_BUNDLE names as an rlocationpath (the
 * runner copies it nowhere: its BUN_RUNNER_RUNFILE_ONLY_ twin), else the directory
 * LEGION_ENVOY_STACK_BIN names.
 */
function bundleDirectory(): string {
  const { TEST_SRCDIR, STACK_COMMANDS_BUNDLE, LEGION_ENVOY_STACK_BIN } = process.env;
  if (TEST_SRCDIR && STACK_COMMANDS_BUNDLE) return join(TEST_SRCDIR, STACK_COMMANDS_BUNDLE);
  if (LEGION_ENVOY_STACK_BIN) return LEGION_ENVOY_STACK_BIN;
  throw new Error(
    "run it as //packages/envoy-client:stack_commands_bundle, or with LEGION_ENVOY_STACK_BIN naming the bundle's directory"
  );
}

/**
 * How `directory` and STACK_COMMANDS differ: each listed name it does not hold as an executable
 * regular file, and each entry it holds that the list does not name.
 */
function drift(directory: string): { lacking: string[]; unlisted: string[] } {
  const lacking = Object.keys(STACK_COMMANDS).filter((name) => {
    const entry = statSync(join(directory, name), { throwIfNoEntry: false });
    return entry?.isFile() !== true || (entry.mode & 0o111) === 0;
  });
  const unlisted = readdirSync(directory).filter((name) => !Object.hasOwn(STACK_COMMANDS, name));
  return { lacking, unlisted };
}

test("the bundle holds each command STACK_COMMANDS names, as an executable file, and nothing else", () => {
  expect(Object.keys(STACK_COMMANDS).length).toBeGreaterThan(0);
  expect(drift(bundleDirectory())).toEqual({ lacking: [], unlisted: [] });
});

test("control: a bundle without one listed command and with an entry the list lacks fails this check both ways, and checkoutBinaries refuses the missing command by name", () => {
  const bundle = bundleDirectory();
  // A command checkoutBinaries asks for by its package: one whose name is its package's directory.
  const removed = Object.entries(STACK_COMMANDS).find(([name, pkg]) => basename(pkg) === name);
  if (removed === undefined) throw new Error("STACK_COMMANDS names no command by its package");
  const [name, pkg] = removed;
  const work = makeDirectory("control");
  const planted = join(work, "stack-bin");
  mkdirSync(planted);
  for (const entry of readdirSync(bundle)) {
    if (entry !== name) symlinkSync(join(bundle, entry), join(planted, entry));
  }
  writeFileSync(join(planted, "not-a-stack-command"), "#!/bin/sh\n", { mode: 0o755 });
  writeFileSync(
    join(work, "child.ts"),
    `import { checkoutBinaries } from ${JSON.stringify(join(import.meta.dir, "envoy-stack.ts"))};
try {
  await checkoutBinaries({
    bin: ${JSON.stringify(join(work, "bin"))},
    packages: [${JSON.stringify(pkg)}],
    stack: "control",
    binaries: ${JSON.stringify(name)},
  });
  console.log("answered");
} catch (error) {
  console.log(\`threw: \${error instanceof Error ? error.message : String(error)}\`);
}
`
  );
  const child = spawnWithin(
    { part: "the child bun", boundMs: CHILD_BOUND_MS },
    [process.execPath, "run", "./child.ts"],
    { cwd: work, env: { PATH: "/usr/bin:/bin", HOME: work, LEGION_ENVOY_STACK_BIN: planted } }
  );

  expect(drift(planted)).toEqual({ lacking: [name], unlisted: ["not-a-stack-command"] });
  expect(child.exitCode).toBe(0);
  expect(child.stdout.toString().trim()).toBe(
    `threw: LEGION_ENVOY_STACK_BIN=${JSON.stringify(planted)} holds no ${name} as a regular file`
  );
});
