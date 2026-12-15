// packages/envoy-client/test/stack-commands-bundle.ts
//
// The drift check of //packages/envoy:envoy_stack_binaries, the directory a CI leg exports as
// LEGION_ENVOY_STACK_BIN: it must hold each command STACK_COMMANDS (test/envoy-stack.ts) names,
// since buildGoBinaries builds no other and copies each from that directory. Its control takes one
// command out of a copy of the bundle and shows both this check and buildGoBinaries refusing it by
// name. //packages/envoy-client:stack_commands_bundle runs it, with the bundle in its data; its
// name holds no .test, so bun_test's glob leaves it out and the target runs it by path.

import { expect, test } from "bun:test";
import { mkdirSync, readdirSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { STACK_COMMANDS } from "./envoy-stack";

const makeDirectory = temporaryDirectories("stack-commands-bundle", { root: bunModuleRoot() });

/** The child's bound: bun's start, envoy-stack.ts's load and one refused build. */
const CHILD_BOUND_MS = 30_000;

/** The bundle: its runfile under Bazel, else the directory LEGION_ENVOY_STACK_BIN names. */
function bundleDirectory(): string {
  const { TEST_SRCDIR, LEGION_ENVOY_STACK_BIN } = process.env;
  if (TEST_SRCDIR) return join(TEST_SRCDIR, "_main", "packages", "envoy", "envoy_stack_binaries");
  if (LEGION_ENVOY_STACK_BIN) return LEGION_ENVOY_STACK_BIN;
  throw new Error(
    "run it as //packages/envoy-client:stack_commands_bundle, or with LEGION_ENVOY_STACK_BIN naming the bundle's directory"
  );
}

/** The names of STACK_COMMANDS that `directory` does not hold as an executable regular file. */
function lacking(directory: string): string[] {
  return Object.keys(STACK_COMMANDS).filter((name) => {
    const entry = statSync(join(directory, name), { throwIfNoEntry: false });
    return entry?.isFile() !== true || (entry.mode & 0o111) === 0;
  });
}

test("the bundle holds each command STACK_COMMANDS names, as an executable file", () => {
  const bundle = bundleDirectory();

  expect(Object.keys(STACK_COMMANDS).length).toBeGreaterThan(0);
  expect(readdirSync(bundle).length).toBeGreaterThan(0);
  expect(lacking(bundle)).toEqual([]);
});

test("control: a bundle without calloutd fails this check and buildGoBinaries, each naming calloutd", () => {
  const bundle = bundleDirectory();
  const work = makeDirectory("control");
  const planted = join(work, "stack-bin");
  mkdirSync(planted);
  for (const name of readdirSync(bundle)) {
    if (name !== "calloutd") symlinkSync(join(bundle, name), join(planted, name));
  }
  writeFileSync(
    join(work, "child.ts"),
    `import { buildGoBinaries } from ${JSON.stringify(join(import.meta.dir, "envoy-stack.ts"))};
try {
  await buildGoBinaries({
    bin: ${JSON.stringify(join(work, "bin"))},
    packages: [${JSON.stringify(STACK_COMMANDS.natsd)}, ${JSON.stringify(STACK_COMMANDS.calloutd)}],
    stack: "control",
    binaries: "natsd and calloutd",
  });
  console.log("built");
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

  expect(lacking(planted)).toEqual(["calloutd"]);
  expect(child.exitCode).toBe(0);
  expect(child.stdout.toString().trim()).toBe(
    `threw: LEGION_ENVOY_STACK_BIN=${JSON.stringify(planted)} holds no calloutd as a regular file`
  );
});
