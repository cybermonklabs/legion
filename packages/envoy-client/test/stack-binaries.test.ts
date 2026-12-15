// packages/envoy-client/test/stack-binaries.test.ts
//
// buildGoBinaries (test/envoy-stack.ts) under LEGION_ENVOY_STACK_BIN: a build of this checkout's
// commands takes each binary from that directory and runs no `go`, so a Bazel target, whose copy
// of the tree is at a directory of its own, compiles nothing. A build of another checkout, or with
// a build environment of its own, still runs `go`. Each case runs in a child bun, since
// envoy-stack.ts reads the variable once, when it loads.

import { expect, test } from "bun:test";
import { chmodSync, existsSync, mkdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("stack-binaries", { root: bunModuleRoot() });

/** The child's bound: bun's start, envoy-stack.ts's load and one build. */
const CHILD_BOUND_MS = 30_000;

/** The child: one buildGoBinaries call from its arguments, printing what it threw. `ownEnv` gives
 *  the build an environment of its own: the child's PATH alone. */
function childSource(): string {
  const helper = JSON.stringify(join(import.meta.dir, "envoy-stack.ts"));
  return `import { buildGoBinaries } from ${helper};

const { ownEnv, ...build } = JSON.parse(process.argv[2] ?? "{}");
try {
  await buildGoBinaries({
    stack: "test",
    binaries: build.packages.join(", "),
    ...build,
    ...(ownEnv ? { env: { PATH: process.env.PATH } } : {}),
  });
  console.log("built");
} catch (error) {
  console.log(\`threw: \${error instanceof Error ? error.message : String(error)}\`);
}
`;
}

interface Run {
  readonly output: string;
  /** Whether the stand-in `go` ran. */
  readonly ranGo: boolean;
  readonly bin: string;
}

/**
 * Calls buildGoBinaries in a child with `prebuilt` (binary name to contents) in the directory
 * LEGION_ENVOY_STACK_BIN names, and a `go` first on PATH that records its run and fails.
 */
function run(
  name: string,
  prebuilt: Record<string, string>,
  build: { packages: string[]; module?: string; ownEnv?: boolean }
): Run {
  const work = makeDirectory(name);
  const stack = join(work, "stack-bin");
  const fakeGo = join(work, "fake-go");
  const bin = join(work, "bin");
  const ran = join(work, "go-ran");
  mkdirSync(stack);
  mkdirSync(fakeGo);
  for (const [binary, contents] of Object.entries(prebuilt)) {
    writeFileSync(join(stack, binary), contents);
    chmodSync(join(stack, binary), 0o755);
  }
  writeFileSync(join(fakeGo, "go"), `#!/bin/sh\necho "$@" > ${JSON.stringify(ran)}\nexit 3\n`);
  chmodSync(join(fakeGo, "go"), 0o755);
  writeFileSync(join(work, "child.ts"), childSource());
  const env = { PATH: `${fakeGo}:/usr/bin:/bin`, HOME: work, LEGION_ENVOY_STACK_BIN: stack };
  const child = spawnWithin(
    { part: "the child bun", boundMs: CHILD_BOUND_MS },
    [process.execPath, "run", "./child.ts", JSON.stringify({ bin, ...build })],
    { cwd: work, env }
  );
  expect(child.exitCode).toBe(0);
  return { output: child.stdout.toString().trim(), ranGo: existsSync(ran), bin };
}

test("a build of this checkout's commands takes each from LEGION_ENVOY_STACK_BIN and runs no go", () => {
  const { output, ranGo, bin } = run(
    "this-checkout",
    { dispatch: "prebuilt dispatch", cipherd: "prebuilt cipherd" },
    { packages: ["./cmd/dispatch", "./cmd/cipherd"] }
  );

  expect(output).toBe("built");
  expect(ranGo).toBe(false);
  expect(readFileSync(join(bin, "dispatch"), "utf8")).toBe("prebuilt dispatch");
  expect(readFileSync(join(bin, "cipherd"), "utf8")).toBe("prebuilt cipherd");
  expect(statSync(join(bin, "dispatch")).mode & 0o111).toBe(0o111);
});

test("a command LEGION_ENVOY_STACK_BIN does not hold fails the build, naming it, and runs no go", () => {
  const { output, ranGo } = run(
    "missing",
    { dispatch: "prebuilt dispatch" },
    { packages: ["./cmd/dispatch", "./internal/testnats/cmd/calloutd"] }
  );

  expect(output).toStartWith("threw: ");
  expect(output).toContain("calloutd");
  expect(output).not.toContain("dispatch as");
  expect(ranGo).toBe(false);
});

test("a command STACK_COMMANDS does not name fails the build, naming it, and runs no go", () => {
  const { output, ranGo } = run(
    "unlisted",
    { dispatch: "prebuilt dispatch", "not-a-stack-command": "prebuilt" },
    { packages: ["./cmd/dispatch", "./cmd/not-a-stack-command"] }
  );

  expect(output).toStartWith("threw: STACK_COMMANDS ");
  expect(output).toContain("names no ./cmd/not-a-stack-command:");
  expect(ranGo).toBe(false);
});

test("a build of another checkout's module runs go, whatever LEGION_ENVOY_STACK_BIN holds", () => {
  const other = makeDirectory("other-checkout");
  const { output, ranGo } = run(
    "other-module",
    { dispatch: "prebuilt dispatch" },
    { packages: ["./cmd/dispatch"], module: other }
  );

  expect(ranGo).toBe(true);
  expect(output).toContain("exited 3");
});

test("a build with an environment of its own runs go, whatever LEGION_ENVOY_STACK_BIN holds", () => {
  const { output, ranGo } = run(
    "own-env",
    { dispatch: "prebuilt dispatch" },
    { packages: ["./cmd/dispatch"], ownEnv: true }
  );

  expect(ranGo).toBe(true);
  expect(output).toContain("exited 3");
});
