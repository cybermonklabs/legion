import { expect, test } from "bun:test";
import { mkdirSync, readdirSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { STACK_COMMANDS } from "./envoy-stack";

const makeDirectory = temporaryDirectories("stack-commands-bundle", { root: bunModuleRoot() });

const CHILD_BOUND_MS = 30_000;

function bundleDirectory(): string {
  const { TEST_SRCDIR, STACK_COMMANDS_BUNDLE, LEGION_ENVOY_STACK_BIN } = process.env;
  if (TEST_SRCDIR && STACK_COMMANDS_BUNDLE) return join(TEST_SRCDIR, STACK_COMMANDS_BUNDLE);
  if (LEGION_ENVOY_STACK_BIN) return LEGION_ENVOY_STACK_BIN;
  throw new Error(
    "run it as //packages/envoy-client:stack_commands_bundle, or with LEGION_ENVOY_STACK_BIN naming the bundle's directory"
  );
}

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
