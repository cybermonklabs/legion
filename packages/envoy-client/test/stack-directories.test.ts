// packages/envoy-client/test/stack-directories.test.ts
//
// The directories the stack helpers reserve (useEnvoyStackDirectory, useDispatchStackDirectory,
// useCIResultsStackDirectory and useDispatchServerBuild) are gone when the `bun test` process that
// reserved them ends. A Bazel target's runner lists that process's TMPDIR as soon as it exits
// (bazel/bun/runner.sh, --tmpdir-left-empty) and fails the target on anything left there.

import { expect, test } from "bun:test";
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeModules = temporaryDirectories("stack-directories", { root: bunModuleRoot() });
const makeDirectory = temporaryDirectories("stack-directories-tmp");

/** How late the child below starts each removal's process, in seconds. */
const LATE_S = 0.5;

/**
 * The child's bound: its start, which loads the four helpers' modules, and four removals that each
 * start LATE_S late. Past it the child is killed and the row fails naming it.
 */
const CHILD_BOUND_MS = 30_000;

/**
 * A test file that reserves a directory through each helper and writes into each stack's, as a
 * stack's natsd store does. Each removal's process starts LATE_S late: the file wraps `Bun.spawn`,
 * which the fixture's removal reads when it starts the process, so `sh` sleeps and then execs the
 * removal. A removal nothing waits for is then still to come when the process ends.
 */
function stacksSource(): string {
  const helper = (name: string) => JSON.stringify(join(import.meta.dir, name));
  return `import { test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { useCIResultsStackDirectory } from ${helper("ci-results-stack.ts")};
import { useDispatchServerBuild, useDispatchStackDirectory } from ${helper("dispatch-stack.ts")};
import { useEnvoyStackDirectory } from ${helper("envoy-stack.ts")};

const spawn = Bun.spawn;
Bun.spawn = ((command, options) =>
  spawn(
    Array.isArray(command) && String(command[1]).endsWith("remove-trees.ts")
      ? ["sh", "-c", 'sleep ${LATE_S} && exec "$0" "$@"', ...command]
      : command,
    options
  )) as typeof Bun.spawn;

const stacks = [useEnvoyStackDirectory(), useDispatchStackDirectory(), useCIResultsStackDirectory()];
useDispatchServerBuild();

test("writes into each stack's directory", () => {
  for (const directory of stacks) writeFileSync(join(directory, "store"), "x");
  console.log(\`made \${stacks.join(" ")}\`);
});
`;
}

test("each stack's directory is gone when the bun test process that reserved it ends, though its removal starts late", () => {
  const work = makeModules("run");
  writeFileSync(join(work, "stacks.test.ts"), stacksSource());
  // A one-row file runs after the stacks' file, so the run ends a moment after that file's
  // `afterAll`, not with it.
  writeFileSync(
    join(work, "after.test.ts"),
    `import { test } from "bun:test";\n\ntest("a file after the stacks", () => {});\n`
  );
  const tmp = makeDirectory("tmp");
  // The child writes to a file, as runner.sh's child writes to the target's log: a removal's
  // process inherits the child's stderr, and a pipe there would hold the wait below until that
  // process ended, so a removal nothing waits for would still end before the read.
  const child = spawnWithin(
    { part: "the child bun test", boundMs: CHILD_BOUND_MS },
    [
      "sh",
      "-c",
      'exec "$0" "$@" >output 2>&1',
      process.execPath,
      "test",
      "./stacks.test.ts",
      "./after.test.ts",
    ],
    { cwd: work, env: { ...process.env, TMPDIR: tmp } }
  );
  // Read at once, as runner.sh reads it.
  const left = readdirSync(tmp);
  const output = readFileSync(join(work, "output"), "utf8");

  expect(output).toMatch(/^made /m);
  expect(output).toMatch(/^ 2 pass$/m);
  expect(left).toEqual([]);
  expect(child.exitCode).toBe(0);
});
