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

// What e2e/visual-run.sh tells a reader of a failed run: where a failed row's shots are, if a row
// ran and failed; that it never says shots exist, since it cannot tell that a row ran; and that
// however the run ends, the stack it started is stopped. The script runs
// whole, as CI runs it, with `bun` and `docker` standing in on PATH: the stand-in `bun` prints
// the stack's last variable for `e2e/harness-up.ts` and holds the stack up as the real one does,
// writing its pid to `STUB_STACK_PID` where that is set, and the stand-in `docker` exits with the
// status the row asks for, which is the status the Playwright run inside the container would
// have, after writing its pid to `STUB_DOCKER_STARTED` and holding `STUB_DOCKER_HOLD` seconds
// where those are set.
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
[ -z "$STUB_DOCKER_STARTED" ] || echo $$ > "$STUB_DOCKER_STARTED"
[ -z "$STUB_DOCKER_ARGS" ] || printf '%s\\n' "$@" > "$STUB_DOCKER_ARGS"
[ -z "$STUB_DOCKER_HOLD" ] || sleep "$STUB_DOCKER_HOLD"
exit "$STUB_DOCKER_STATUS"
`
);
chmodSync(join(stubs, "bun"), 0o755);
chmodSync(join(stubs, "docker"), 0o755);

/** One run of the script with the stand-ins and the container's status. */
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
  "a Bazel web dist outside the checkout is visible in the browser container",
  async () => {
    const dist = join(stubs, "built-dist");
    const link = join(stubs, "runfile-dist");
    const dockerArgs = join(stubs, "docker-args");
    mkdirSync(dist);
    symlinkSync(dist, link);
    const run = await visualRun(0, [], {
      DISPATCH_E2E_WEB_DIST: link,
      STUB_DOCKER_ARGS: dockerArgs,
    });
    expect(run.code).toBe(0);
    expect(readFileSync(dockerArgs, "utf8").split("\n")).toContain(`${dist}:${dist}:ro`);
  },
  rowLimit("short")
);

// Under Bazel the test's Docker holds the pinned image under its loader's tag, which
// LEGION_TEST_PLAYWRIGHT_IMAGE names (packages/dispatch/BUILD.bazel's e2e_visual): the run starts
// that tag, and refuses one that does not end in the start of the script's own digest, before it
// starts a stack or a container. Without the variable the run starts the digest itself.
test(
  "the run starts the loaded tag LEGION_TEST_PLAYWRIGHT_IMAGE names, and refuses one of another digest",
  async () => {
    const digest = "ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a7";
    const plain = join(mkdtempSync(join(stubs, "plain-")), "docker-args");
    expect((await visualRun(0, [], { STUB_DOCKER_ARGS: plain })).code).toBe(0);
    expect(readFileSync(plain, "utf8").split("\n").some((arg) => arg.startsWith(digest))).toBe(true);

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
      LEGION_TEST_PLAYWRIGHT_IMAGE: "ghcr.io/cybermonklabs/legion/ci:playwright-v1.64.1-noble-deadbeef",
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

/** A tree of its own holding the script and the library source it builds, with its root's
 *  node_modules/.bun made by `store`, and the path of its packages/dispatch. */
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

// Bazel's copy of the declared files links node_modules/.bun to the declared install outside the
// copy (bazel/bun/runner.sh), and its sandbox's /tmp is no directory of the Docker daemon's host,
// so the files the run makes for the container go under TEST_TMPDIR, and that store is mounted at
// its own path. A store inside the root, a checkout's, is under the root's mount already.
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

/** The line a failed run ends with, naming `directory` as the run prints it: from the repository
 *  root, where a reader of a CI log and the job's upload start. */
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

test(
  "--output given as two words names its directory too, and an absolute one is printed as given",
  async () => {
    const relative = await visualRun(1, ["--output", "./e2e/elsewhere"]);
    expect(relative.code).toBe(1);
    expect(relative.stderr).toContain(shotsUnder("packages/dispatch/e2e/elsewhere"));
    const absolute = await visualRun(1, [`--output=${stubs}/results`]);
    expect(absolute.code).toBe(1);
    expect(absolute.stderr).toContain(shotsUnder(`${stubs}/results`));
  },
  rowLimit("short", "short")
);

// Playwright keeps its own directory for an empty `--output=` or `--output ""` (an unset variable
// passed as the value) and reads a word after `--` as no option, so the line names Playwright's
// directory for each rather than one Playwright never used.
test(
  "an empty --output in either form and an --output after -- leave Playwright's own directory named",
  async () => {
    for (const args of [["--output="], ["--output", ""], ["--", "--output=e2e/elsewhere"]]) {
      const run = await visualRun(1, args);
      expect(run.code).toBe(1);
      expect(run.stderr).toContain(shotsUnder("packages/dispatch/e2e/test-results"));
    }
  },
  rowLimit("short", "short", "short")
);

test(
  "the last --output names the directory, as Playwright reads the last one",
  async () => {
    const run = await visualRun(1, ["--output=e2e/a", "--output", "e2e/b"]);
    expect(run.code).toBe(1);
    expect(run.stderr).toContain(shotsUnder("packages/dispatch/e2e/b"));
  },
  rowLimit("short")
);

// The line names the directory as given: a backslash in it is printed as written, where an `echo`
// in dash would read `\t` as a tab.
test(
  "a directory with a backslash in it is printed as written",
  async () => {
    const run = await visualRun(1, ["--output=e2e/a\\tb"]);
    expect(run.code).toBe(1);
    expect(run.stderr).toContain(shotsUnder("packages/dispatch/e2e/a\\tb"));
  },
  rowLimit("short")
);

// A directory given with a trailing slash is named once with it, as `e2e/x/.`, not `e2e/x//.`.
test(
  "a directory given with a trailing slash is named with one slash before the dot",
  async () => {
    const run = await visualRun(1, ["--output=e2e/x/"]);
    expect(run.code).toBe(1);
    expect(run.stderr).toContain(shotsUnder("packages/dispatch/e2e/x"));
    expect(run.stderr).not.toContain("e2e/x//.");
  },
  rowLimit("short")
);

// Playwright reads the word after an option that takes a value as that value, whatever it looks
// like, so an `--output=` there names no directory; written as `--grep-invert=x`, or as a short
// option with its value in its cluster, the option takes no next word and the `--output` counts.
test(
  "an --output that another option takes as its value names no directory, as Playwright reads it",
  async () => {
    const value = "--output=e2e/not-output";
    for (const taken of [
      ["--grep-invert", value],
      ["-G", value],
      ["-xG", value],
    ]) {
      const run = await visualRun(1, taken);
      expect(run.code).toBe(1);
      expect(run.stderr).toContain(shotsUnder("packages/dispatch/e2e/test-results"));
    }
    for (const counted of [
      ["--grep-invert=x", "--output=e2e/is-output"],
      ["-Gx", "--output=e2e/is-output"],
    ]) {
      const run = await visualRun(1, counted);
      expect(run.code).toBe(1);
      expect(run.stderr).toContain(shotsUnder("packages/dispatch/e2e/is-output"));
    }
  },
  rowLimit("short", "short", "short", "short", "short")
);

// After a letter that takes no value, Playwright's parser reads a rest that begins with a dash
// again as a word of its own (`-<rest>`, e2e/playwright-argv.ts): `-x-output` is `-x --output`,
// and `-x-` ends the options as `--` does, so an `--output` after it is no option.
test(
  "an --output or a -- that a cluster of short options ends in is read as Playwright reads it",
  async () => {
    const twoWords = await visualRun(1, ["-x-output", "./e2e/elsewhere"]);
    expect(twoWords.code).toBe(1);
    expect(twoWords.stderr).toContain(shotsUnder("packages/dispatch/e2e/elsewhere"));
    const attached = await visualRun(1, ["-x-output=e2e/x"]);
    expect(attached.code).toBe(1);
    expect(attached.stderr).toContain(shotsUnder("packages/dispatch/e2e/x"));
    const separated = await visualRun(1, ["-x-", "--output=e2e/elsewhere"]);
    expect(separated.code).toBe(1);
    expect(separated.stderr).toContain(shotsUnder("packages/dispatch/e2e/test-results"));
  },
  rowLimit("short", "short", "short")
);

// Playwright refuses an argument it cannot read before it runs a row, and exits 1 as a failed row
// does: `-uG`, whose `G` is no `--update-snapshots` mode, and an option it does not know are two
// such lists. The script cannot tell that run from one whose rows failed, so no line it prints
// says that shots exist: the line naming the directory says what holds if a row ran and failed.
test(
  "no line of a failed run says shots exist, as when Playwright refuses its arguments and runs no row",
  async () => {
    for (const refused of [
      ["-uG", "--output=e2e/x"],
      ["--output=e2e/x", "--no-such-option"],
    ]) {
      const run = await visualRun(1, refused);
      expect(run.code).toBe(1);
      const claims = run.stderr
        .split("\n")
        .filter((line) => /shots/.test(line))
        .filter((line) => !line.includes("If a row ran and failed"));
      expect(claims).toEqual([]);
      expect(run.stderr).toContain(shotsUnder("packages/dispatch/e2e/x"));
    }
  },
  rowLimit("short", "short")
);

/** The option names of one of visual-run.sh's two lists, sorted. */
function listed(script: string, name: string): string[] {
  const line = new RegExp(`^${name}="([^"]*)"$`, "m").exec(script);
  if (line === null) throw new Error(`e2e/visual-run.sh holds no ${name}="..." line`);
  return line[1].trim().split(/\s+/).sort();
}

// The script's two lists are the value-taking options of `playwright test` at the version the run
// uses, copied from its help; a Playwright that gains or drops one makes this row fail until the
// lists follow. The help is the one Playwright prints, read here through the tree's own package.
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

test(
  "a run that passed says nothing of a failure, on either stream",
  async () => {
    const run = await visualRun(0, ["--output=e2e/x"]);
    expect(run.code).toBe(0);
    for (const stream of [run.stderr, run.stdout]) {
      expect(stream).not.toContain("the run failed");
    }
  },
  rowLimit("short")
);

// The status is the container's, and the stack stops, even when the lines cannot be written: a
// closed stderr makes the write fail, and under `set -e` an unguarded write would end the script
// with the write's status instead.
test(
  "a failed run whose stderr is closed still exits with the container's status and stops its stack",
  async () => {
    const dir = mkdtempSync(join(stubs, "closed-"));
    await runBounded({
      argv: [
        "sh",
        "-c",
        `sh e2e/visual-run.sh "$@" 2>&-; echo $? > "$TMPDIR/status"; ${stackAfter}`,
        "visual-run",
        "--output=e2e/x",
      ],
      bound: "short",
      cwd: dispatchPackage,
      env: heldRun(dir, 130, undefined),
      from: import.meta.url,
    });
    expect(read(dir, "status")).toBe("130");
    expect(read(dir, "stack-after")).toBe("down");
  },
  rowLimit("short")
);

/** The environment of a run whose stack writes its pid to `STUB_STACK_PID`, and whose container
 *  writes its own to `STUB_DOCKER_STARTED`, holds `hold` seconds and exits with `status`. */
function heldRun(dir: string, status: number, hold: string | undefined) {
  return {
    HOME: process.env.HOME,
    PATH: `${stubs}:/usr/bin:/bin`,
    STUB_DOCKER_HOLD: hold,
    STUB_DOCKER_STARTED: join(dir, "docker"),
    STUB_DOCKER_STATUS: String(status),
    STUB_STACK_PID: join(dir, "stack"),
    TMPDIR: dir,
  };
}

// Whether the stack is still up once the script has ended, read by the driver itself, in the
// moment after the script returns: `runBounded` kills whatever its child leaves behind as soon as
// the child exits, so a read from this test would find every stack gone, stopped or not. The
// script's own stop waits for the stack, so a stopped stack is reaped by then; one the script left
// behind is still asleep.
const stackAfter =
  'if kill -0 "$(cat "$STUB_STACK_PID")" 2>/dev/null; then echo up; else echo down; fi > "$TMPDIR/stack-after"';
const read = (dir: string, name: string) => readFileSync(join(dir, name), "utf8").trim();

// A reader of a failed run's output that goes before the run ends - `| head`, `| grep -m1`, a
// pager quit early - leaves stderr a pipe with no reader, and a write to it raises SIGPIPE. Were
// the signal not ignored, it would end the script before its EXIT trap stopped the stack. The
// pipe here has no reader from the start: opened read-write on a fifo, then its read end closed.
test(
  "a failed run whose stderr reader has gone exits with the container's status and stops its stack",
  async () => {
    const dir = mkdtempSync(join(stubs, "pipe-"));
    await runBounded({
      argv: [
        "sh",
        "-c",
        'mkfifo "$1/err" && exec 4<>"$1/err" && exec 2>"$1/err" && exec 4<&- && shift && ' +
          `sh e2e/visual-run.sh "$@"; echo $? > "$TMPDIR/status"; ${stackAfter}`,
        "visual-run",
        dir,
        "--output=e2e/x",
      ],
      bound: "short",
      cwd: dispatchPackage,
      env: heldRun(dir, 1, undefined),
      from: import.meta.url,
    });
    expect(read(dir, "status")).toBe("1");
    expect(read(dir, "stack-after")).toBe("down");
  },
  rowLimit("short")
);

// A Ctrl-C reaches the run's whole process group: the container stops at once, and the stand-in
// stack - a job the script started in the background, which a non-interactive shell starts with
// SIGINT ignored - does not, so the script's own INT trap must stop it. (The real harness arms no
// SIGINT listener when it is started with SIGINT ignored, as it is here, where it can read that
// from its `SigIgn` mask; where it cannot, it arms one, as on main (`armsStopListener` in
// e2e/signal-ignores.ts). Either way the script's trap stops it; this row holds that trap.) The run goes
// in a session of its own (`setsid`), so the signal reaches the run's group, read from the
// container's pid, and not this test's; it waits for the container to start. The group is
// signalled with `/usr/bin/kill -s INT -- -PGID`. The second run names an `--output` that starts
// with a dash, and that is a directory there, in a copy of the script, and of the library source
// it builds (e2e/chromium-netlink.c), under a tree of its own: a command of the script that took
// that name as an option would fail, and under `set -e` end the script with its own status in
// place of 130.
test(
  "a Ctrl-C to a running run stops its stack and exits 130, with an --output that starts with a dash too",
  async () => {
    const dashed = join(mkdtempSync(join(stubs, "tree-")), "packages/dispatch");
    mkdirSync(join(dashed, "e2e"), { recursive: true });
    mkdirSync(join(dashed, "-x"));
    copyFileSync(join(dispatchPackage, "e2e/visual-run.sh"), join(dashed, "e2e/visual-run.sh"));
    copyFileSync(
      join(dispatchPackage, "e2e/chromium-netlink.c"),
      join(dashed, "e2e/chromium-netlink.c")
    );
    for (const [cwd, args] of [
      [dispatchPackage, []],
      [dashed, ["--output=-x"]],
    ] as const) {
      const dir = mkdtempSync(join(stubs, "int-"));
      const run = await runBounded({
        argv: [
          "sh",
          "-c",
          '(until [ -s "$STUB_DOCKER_STARTED" ]; do sleep 0.05; done; ' +
            '/usr/bin/kill -s INT -- "-$(ps -o pgid= -p "$(cat "$STUB_DOCKER_STARTED")" | tr -d " ")") & ' +
            `setsid --wait sh e2e/visual-run.sh "$@"; status=$?; ${stackAfter}; exit "$status"`,
          "visual-run",
          ...args,
        ],
        bound: "short",
        cwd,
        env: heldRun(dir, 0, "30"),
        from: import.meta.url,
      });
      expect(run.code).toBe(130);
      expect(read(dir, "stack-after")).toBe("down");
    }
  },
  rowLimit("short", "short")
);

// A supervisor's stop sends SIGTERM to the script alone. The script's TERM trap runs once the
// container has returned, and its exit stops the stack.
test(
  "a SIGTERM to a running run stops its stack and exits 143",
  async () => {
    const dir = mkdtempSync(join(stubs, "term-"));
    const run = await runBounded({
      argv: [
        "sh",
        "-c",
        'sh e2e/visual-run.sh "$@" & run=$!; ' +
          '(until [ -s "$STUB_DOCKER_STARTED" ]; do sleep 0.05; done; kill -TERM "$run") & ' +
          `wait "$run"; status=$?; ${stackAfter}; exit "$status"`,
        "visual-run",
      ],
      bound: "short",
      cwd: dispatchPackage,
      env: heldRun(dir, 1, "1"),
      from: import.meta.url,
    });
    expect(run.code).toBe(143);
    expect(read(dir, "stack-after")).toBe("down");
  },
  rowLimit("short")
);
