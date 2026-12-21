// packages/envoy-client/test/stack-binaries.test.ts
//
// The stack helpers under LEGION_ENVOY_STACK_BIN (test/envoy-stack.ts, test/dispatch-stack.ts): a
// stack of this checkout starts each command it names from that directory and runs no `go`; a
// relative value names a directory under TEST_SRCDIR, as a Bazel target sets it to its bundle's
// rlocationpath, and fails by name where TEST_SRCDIR is unset; a command the directory lacks, or
// one STACK_COMMANDS does not name, fails by name before anything runs; without the variable, and
// for another checkout, the command is built with `go`. Each case runs in a child bun, since
// envoy-stack.ts reads the variable once, when it loads.

import { expect, test } from "bun:test";
import { chmodSync, existsSync, mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("stack-binaries", { root: bunModuleRoot() });

/** The child's bound: bun's start, the helpers' load and one call. */
const CHILD_BOUND_MS = 30_000;

interface Run {
  /** What the child printed: `answered <path>` or `threw: <message>`. */
  readonly output: string;
  /** Whether the stand-in `go` ran. */
  readonly ranGo: boolean;
  /** The absolute directory LEGION_ENVOY_STACK_BIN named, when it was set. */
  readonly stack: string;
  /** The `bin` the call was given. */
  readonly bin: string;
}

/**
 * How the child's LEGION_ENVOY_STACK_BIN names the stack's directory: by its absolute path; as
 * `stack-bin`, the path from the child's own directory, which is also its TEST_SRCDIR, as a Bazel
 * test's runfiles root; or as `stack-bin` with no TEST_SRCDIR.
 */
type Naming = "absolute" | "runfiles" | "relative";

/**
 * Runs `call`, a TypeScript expression over `checkoutBinaries`, `buildDispatchServer` and `bin`,
 * in a child with `prebuilt` (name to contents) in the directory LEGION_ENVOY_STACK_BIN names as
 * `naming` says (unset when `prebuilt` is undefined), and a `go` first on PATH that records its
 * run and fails.
 */
function run(
  name: string,
  prebuilt: Record<string, string> | undefined,
  call: string,
  naming: Naming = "absolute"
): Run {
  const work = makeDirectory(name);
  const stack = join(work, "stack-bin");
  const fakeGo = join(work, "fake-go");
  const bin = join(work, "bin");
  const ran = join(work, "go-ran");
  mkdirSync(stack);
  mkdirSync(fakeGo);
  for (const [binary, contents] of Object.entries(prebuilt ?? {})) {
    writeFileSync(join(stack, binary), contents);
    chmodSync(join(stack, binary), 0o755);
  }
  writeFileSync(join(fakeGo, "go"), `#!/bin/sh\necho "$@" > ${JSON.stringify(ran)}\nexit 3\n`);
  chmodSync(join(fakeGo, "go"), 0o755);
  const helper = (file: string) => JSON.stringify(join(import.meta.dir, file));
  writeFileSync(
    join(work, "child.ts"),
    `import { checkoutBinaries } from ${helper("envoy-stack.ts")};
import { buildDispatchServer } from ${helper("dispatch-stack.ts")};

const bin = ${JSON.stringify(bin)};
try {
  console.log(\`answered \${await (${call})}\`);
} catch (error) {
  console.log(\`threw: \${error instanceof Error ? error.message : String(error)}\`);
}
`
  );
  const env: Record<string, string> = { PATH: `${fakeGo}:/usr/bin:/bin`, HOME: work };
  if (prebuilt !== undefined) {
    env.LEGION_ENVOY_STACK_BIN = naming === "absolute" ? stack : "stack-bin";
    if (naming === "runfiles") env.TEST_SRCDIR = work;
  }
  const child = spawnWithin(
    { part: "the child bun", boundMs: CHILD_BOUND_MS },
    [process.execPath, "run", "./child.ts"],
    { cwd: work, env }
  );
  expect(child.exitCode).toBe(0);
  return { output: child.stdout.toString().trim(), ranGo: existsSync(ran), stack, bin };
}

/** A checkoutBinaries call for `packages`. */
function checkout(packages: string[]): string {
  return `checkoutBinaries({ bin, packages: ${JSON.stringify(packages)}, stack: "test", binaries: "test" })`;
}

test("a stack of this checkout starts its commands from LEGION_ENVOY_STACK_BIN and runs no go", () => {
  const { output, ranGo, stack } = run(
    "prebuilt",
    { dispatch: "prebuilt", cipherd: "prebuilt" },
    checkout(["./cmd/dispatch", "./cmd/cipherd"])
  );

  expect(output).toBe(`answered ${stack}`);
  expect(ranGo).toBe(false);
});

test("a command LEGION_ENVOY_STACK_BIN does not hold fails the stack, naming it, and runs no go", () => {
  const { output, ranGo, stack } = run(
    "missing",
    { dispatch: "prebuilt" },
    checkout(["./cmd/dispatch", "./internal/testnats/cmd/calloutd"])
  );

  expect(output).toBe(
    `threw: LEGION_ENVOY_STACK_BIN=${JSON.stringify(stack)} holds no calloutd as a regular file`
  );
  expect(ranGo).toBe(false);
});

test("a relative LEGION_ENVOY_STACK_BIN names a directory under TEST_SRCDIR, whose commands the stack starts, running no go", () => {
  const { output, ranGo, stack } = run(
    "runfiles",
    { listener: "prebuilt" },
    checkout(["./cmd/listener"]),
    "runfiles"
  );

  expect(output).toBe(`answered ${stack}`);
  expect(ranGo).toBe(false);
});

test("a relative LEGION_ENVOY_STACK_BIN under TEST_SRCDIR that lacks a command fails the stack, naming both paths, and runs no go", () => {
  const { output, ranGo, stack } = run(
    "runfiles-missing",
    { listener: "prebuilt" },
    checkout(["./cmd/listener", "./internal/testnats/cmd/natsd"]),
    "runfiles"
  );

  expect(output).toBe(
    `threw: LEGION_ENVOY_STACK_BIN="stack-bin" (${stack}) holds no natsd as a regular file`
  );
  expect(ranGo).toBe(false);
});

// The child runs in the directory that holds stack-bin, so a helper that read the value from its
// own directory would answer it here: the refusal shows it does not.
test("without TEST_SRCDIR a relative LEGION_ENVOY_STACK_BIN fails the stack, naming it, and runs no go", () => {
  const { output, ranGo } = run(
    "relative",
    { listener: "prebuilt" },
    checkout(["./cmd/listener"]),
    "relative"
  );

  expect(output).toBe(`threw: LEGION_ENVOY_STACK_BIN="stack-bin" names no absolute directory`);
  expect(ranGo).toBe(false);
});

// One child per row: test:main's --timeout 45000 holds one child's 30 s bound, not two.
for (const [label, prebuilt] of [
  ["set", { dispatch: "prebuilt", "not-a-stack-command": "prebuilt" }],
  ["unset", undefined],
] as const) {
  test(`a command STACK_COMMANDS does not name fails the stack, naming it, and runs no go (LEGION_ENVOY_STACK_BIN ${label})`, () => {
    const { output, ranGo } = run(
      `unlisted-${label}`,
      prebuilt,
      checkout(["./cmd/dispatch", "./cmd/not-a-stack-command"])
    );

    expect(output).toStartWith("threw: STACK_COMMANDS ");
    expect(output).toContain("names no ./cmd/not-a-stack-command:");
    expect(ranGo).toBe(false);
  });
}

test("without LEGION_ENVOY_STACK_BIN a stack builds its commands with go", () => {
  const { output, ranGo } = run("unset", undefined, checkout(["./cmd/dispatch"]));

  expect(ranGo).toBe(true);
  expect(output).toContain("exited 3");
});

test("a Dispatch server of another checkout is built with go, whatever LEGION_ENVOY_STACK_BIN holds", () => {
  const other = makeDirectory("other-checkout");
  mkdirSync(join(other, "packages", "envoy"), { recursive: true });
  const { output, ranGo } = run(
    "other-checkout",
    { dispatch: "prebuilt" },
    `buildDispatchServer({ bin, checkout: ${JSON.stringify(other)} })`
  );

  expect(ranGo).toBe(true);
  expect(output).toContain("exited 3");
});
