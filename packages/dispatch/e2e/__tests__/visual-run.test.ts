import { afterAll, expect, test } from "bun:test";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const stubs = mkdtempSync(join(tmpdir(), "visual-run-"));
afterAll(() => rmSync(stubs, { force: true, recursive: true }));

writeFileSync(
  join(stubs, "bun"),
  `#!/bin/sh
case "$1" in
  e2e/harness-up.ts)
    [ -z "$STUB_STACK_PID" ] || echo $$ > "$STUB_STACK_PID"
    echo 'export DISPATCH_E2E_REUSE_SERVERS=1'
    exec sleep 60 2>/dev/null ;;
  *) exit 0 ;;
esac
`
);
writeFileSync(
  join(stubs, "docker"),
  `#!/bin/sh
[ -z "$STUB_DOCKER_ARGS" ] || printf '%s\\n' "$@" > "$STUB_DOCKER_ARGS"
exit "$STUB_DOCKER_STATUS"
`
);
chmodSync(join(stubs, "bun"), 0o755);
chmodSync(join(stubs, "docker"), 0o755);

function visualRun(status: number, args: readonly string[], extraEnv: Record<string, string> = {}) {
  return runBounded({
    argv: ["sh", "e2e/visual-run.sh", ...args],
    bound: "short",
    cwd: dispatchPackage,
    env: {
      HOME: process.env.HOME,
      PATH: `${stubs}:/usr/bin:/bin`,
      STUB_DOCKER_STATUS: String(status),
      TMPDIR: stubs,
      ...extraEnv,
    },
    from: import.meta.url,
  });
}

test(
  "the run starts the loaded tag LEGION_TEST_PLAYWRIGHT_IMAGE names, and refuses one of another digest",
  async () => {
    const digest = "ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a7";
    const plain = join(mkdtempSync(join(stubs, "plain-")), "docker-args");
    expect((await visualRun(0, [], { STUB_DOCKER_ARGS: plain })).code).toBe(0);
    expect(
      readFileSync(plain, "utf8")
        .split("\n")
        .some((arg) => arg.startsWith(digest))
    ).toBe(true);

    const tag = "ghcr.io/cybermonklabs/legion/ci:playwright-v1.64.1-noble-2f05f8a7";
    const loaded = join(mkdtempSync(join(stubs, "loaded-")), "docker-args");
    const run = await visualRun(0, [], {
      LEGION_TEST_PLAYWRIGHT_IMAGE: tag,
      STUB_DOCKER_ARGS: loaded,
    });
    expect(run.code).toBe(0);
    const args = readFileSync(loaded, "utf8").split("\n");
    expect(args).toContain(tag);
    expect(args.some((arg) => arg.startsWith(digest))).toBe(false);

    const dir = mkdtempSync(join(stubs, "other-"));
    const other = await visualRun(0, [], {
      LEGION_TEST_PLAYWRIGHT_IMAGE:
        "ghcr.io/cybermonklabs/legion/ci:playwright-v1.64.1-noble-deadbeef",
      STUB_DOCKER_ARGS: join(dir, "docker-args"),
      STUB_STACK_PID: join(dir, "stack-pid"),
    });
    expect(other.code).toBe(1);
    expect(other.stderr).toContain("which does not end in -2f05f8a7");
    expect(existsSync(join(dir, "docker-args"))).toBe(false);
    expect(existsSync(join(dir, "stack-pid"))).toBe(false);
  },
  rowLimit("short", "short", "short")
);

function treeWithStore(store: (bun: string) => void): string {
  const root = mkdtempSync(join(stubs, "tree-"));
  const dispatch = join(root, "packages/dispatch");
  mkdirSync(join(dispatch, "e2e"), { recursive: true });
  copyFileSync(join(dispatchPackage, "e2e/visual-run.sh"), join(dispatch, "e2e/visual-run.sh"));
  copyFileSync(
    join(dispatchPackage, "e2e/chromium-netlink.c"),
    join(dispatch, "e2e/chromium-netlink.c")
  );
  mkdirSync(join(root, "node_modules"));
  store(join(root, "node_modules/.bun"));
  return dispatch;
}

test(
  "the run's mounted files are under TEST_TMPDIR, and a store outside the root is mounted read-only",
  async () => {
    const store = realpathSync(mkdtempSync(join(stubs, "store-")));
    const mounts = mkdtempSync(join(stubs, "test-tmpdir-"));
    const linked = treeWithStore((bun) => symlinkSync(store, bun));
    const linkedArgs = join(mkdtempSync(join(stubs, "linked-")), "docker-args");
    const run = await runBounded({
      argv: ["sh", "e2e/visual-run.sh"],
      bound: "short",
      cwd: linked,
      env: {
        HOME: process.env.HOME,
        PATH: `${stubs}:/usr/bin:/bin`,
        STUB_DOCKER_ARGS: linkedArgs,
        STUB_DOCKER_STATUS: "0",
        TEST_TMPDIR: mounts,
        TMPDIR: stubs,
      },
      from: import.meta.url,
    });
    expect(run.code, run.stderr).toBe(0);
    const args = readFileSync(linkedArgs, "utf8").split("\n");
    expect(args).toContain(`${store}:${store}:ro`);
    expect(args.some((arg) => arg.startsWith(`${mounts}/dispatch-visual-seed.`))).toBe(true);
    expect(args.some((arg) => arg.startsWith(`${mounts}/dispatch-e2e-chromium-netlink-`))).toBe(
      true
    );

    const inside = treeWithStore((bun) => mkdirSync(bun));
    const insideArgs = join(mkdtempSync(join(stubs, "inside-")), "docker-args");
    const local = await runBounded({
      argv: ["sh", "e2e/visual-run.sh"],
      bound: "short",
      cwd: inside,
      env: {
        HOME: process.env.HOME,
        PATH: `${stubs}:/usr/bin:/bin`,
        STUB_DOCKER_ARGS: insideArgs,
        STUB_DOCKER_STATUS: "0",
        TMPDIR: stubs,
      },
      from: import.meta.url,
    });
    expect(local.code, local.stderr).toBe(0);
    const localArgs = readFileSync(insideArgs, "utf8").split("\n");
    expect(localArgs.filter((arg) => arg.includes(".bun"))).toEqual([]);
    expect(localArgs.some((arg) => arg.startsWith(`${stubs}/dispatch-visual-seed.`))).toBe(true);
  },
  rowLimit("short", "short")
);

const shotsUnder = (directory: string) =>
  `the run failed. If a row ran and failed, its shots (-actual.png, -expected.png, -diff.png) are under ${directory}/.`;

test(
  "a failed run names Playwright's own results directory",
  async () => {
    const run = await visualRun(1, []);
    expect(run.code).toBe(1);
    expect(run.stderr).toContain(shotsUnder("packages/dispatch/e2e/test-results"));
  },
  rowLimit("short")
);

function listed(script: string, name: string): string[] {
  const line = new RegExp(`^${name}="([^"]*)"$`, "m").exec(script);
  if (line === null) throw new Error(`e2e/visual-run.sh holds no ${name}="..." line`);
  return line[1].trim().split(/\s+/).sort();
}

test(
  "the options visual-run.sh reads a value after are the pinned Playwright's",
  async () => {
    const help = await runBounded({
      argv: [process.execPath, "node_modules/@playwright/test/cli.js", "test", "--help"],
      bound: "short",
      cwd: dispatchPackage,
      from: import.meta.url,
    });
    expect(help.code).toBe(0);
    const required: string[] = [];
    const optional: string[] = [];
    for (const match of help.stdout.matchAll(/^ {2}(?:(-\w), )?(--[\w-]+|-\w)(?: ([<[]))?/gm)) {
      const [, short, name, value] = match;
      const names = short === undefined ? [name] : [short, name];
      if (value === "<") required.push(...names);
      if (value === "[") optional.push(...names);
    }
    expect(required).toContain("--output");
    const script = readFileSync(join(dispatchPackage, "e2e/visual-run.sh"), "utf8");
    expect(listed(script, "playwright_value_options")).toEqual(required.sort());
    expect(listed(script, "playwright_optional_options")).toEqual(optional.sort());
  },
  rowLimit("short")
);
