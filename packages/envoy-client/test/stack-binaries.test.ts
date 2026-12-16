// packages/envoy-client/test/stack-binaries.test.ts
//
// The stack helpers under ENVOY_STACK_BINARIES (test/envoy-stack.ts, test/dispatch-stack.ts): a
// stack of this checkout starts each command it names from the bundle at that runfile path under
// TEST_SRCDIR and runs no `go`; a command the bundle lacks, or one STACK_COMMANDS does not name,
// fails by name before anything runs; without the variable, and for another checkout, the command
// is built with `go`. Each case runs in a child bun, since envoy-stack.ts reads the variables once,
// when it loads.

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
  /** The bundle's directory, `$TEST_SRCDIR/$ENVOY_STACK_BINARIES`, when they were set. */
  readonly stack: string;
  /** The `bin` the call was given. */
  readonly bin: string;
}

/**
 * Runs `call`, a TypeScript expression over `checkoutBinaries`, `buildDispatchServer` and `bin`,
 * in a child with `prebuilt` (name to contents) in a stand-in bundle, and a `go` first on PATH that
 * records its run and fails. `vars` says which of ENVOY_STACK_BINARIES (naming the bundle) and
 * TEST_SRCDIR (its runfiles directory) the child gets: both where `prebuilt` is given, else neither.
 */
function run(
  name: string,
  prebuilt: Record<string, string> | undefined,
  call: string,
  vars = { binaries: prebuilt !== undefined, srcdir: prebuilt !== undefined }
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
  if (vars.binaries) env.ENVOY_STACK_BINARIES = "stack-bin";
  if (vars.srcdir) env.TEST_SRCDIR = work;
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

test("a stack of this checkout starts its commands from the bundle ENVOY_STACK_BINARIES names and runs no go", () => {
  const { output, ranGo, stack } = run(
    "prebuilt",
    { dispatch: "prebuilt", cipherd: "prebuilt" },
    checkout(["./cmd/dispatch", "./cmd/cipherd"])
  );

  expect(output).toBe(`answered ${stack}`);
  expect(ranGo).toBe(false);
});

test("a command the bundle does not hold fails the stack, naming it, and runs no go", () => {
  const { output, ranGo, stack } = run(
    "missing",
    { dispatch: "prebuilt" },
    checkout(["./cmd/dispatch", "./internal/testnats/cmd/calloutd"])
  );

  expect(output).toBe(
    `threw: the stack bundle ${JSON.stringify(stack)} (ENVOY_STACK_BINARIES) holds no calloutd as a regular file`
  );
  expect(ranGo).toBe(false);
});

test("ENVOY_STACK_BINARIES with no TEST_SRCDIR fails the stack, naming both, and runs no go", () => {
  const { output, ranGo } = run(
    "no-srcdir",
    { dispatch: "prebuilt" },
    checkout(["./cmd/dispatch"]),
    {
      binaries: true,
      srcdir: false,
    }
  );

  expect(output).toBe(
    `threw: ENVOY_STACK_BINARIES="stack-bin" is a runfile path, and TEST_SRCDIR, the runfiles directory Bazel sets, is unset`
  );
  expect(ranGo).toBe(false);
});

test("under Bazel (TEST_SRCDIR set) with no ENVOY_STACK_BINARIES a stack refuses to build with go", () => {
  const { output, ranGo } = run("no-bundle", undefined, checkout(["./cmd/dispatch"]), {
    binaries: false,
    srcdir: true,
  });

  expect(output).toBe(
    "threw: TEST_SRCDIR is set, so this runs under Bazel, and ENVOY_STACK_BINARIES is unset: the target takes //packages/envoy:envoy_stack_binaries and ENVOY_STACK_BINARIES from ENVOY_STACK (bazel/bun/envoy_stack.bzl)"
  );
  expect(ranGo).toBe(false);
});

// One child per row: test:main's --timeout 45000 holds one child's 30 s bound, not two.
for (const [label, prebuilt] of [
  ["set", { dispatch: "prebuilt", "not-a-stack-command": "prebuilt" }],
  ["unset", undefined],
] as const) {
  test(`a command STACK_COMMANDS does not name fails the stack, naming it, and runs no go (ENVOY_STACK_BINARIES ${label})`, () => {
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

test("without ENVOY_STACK_BINARIES a stack builds its commands with go", () => {
  const { output, ranGo } = run("unset", undefined, checkout(["./cmd/dispatch"]));

  expect(ranGo).toBe(true);
  expect(output).toContain("exited 3");
});

test("a Dispatch server of another checkout is built with go, whatever the bundle holds", () => {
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
