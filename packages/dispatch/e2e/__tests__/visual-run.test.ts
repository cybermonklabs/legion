import { afterAll, afterEach, expect, test } from "bun:test";
import { spawn } from "node:child_process";
import {
  chmodSync,
  copyFileSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

// What e2e/visual-run.sh tells a reader of a failed run: where a failed row's shots are, if a row
// ran and failed; that it never says shots exist, since it cannot tell that a row ran; that a zero
// exit which left no fresh run record of Playwright's fails (a --list needs none); and however the run ends, the stack it
// started is stopped. The script runs whole, as CI runs it, with `bun` and `docker` standing in on
// PATH: the stand-in `bun` prints the stack's last variable for `e2e/harness-up.ts` and holds the
// stack up as the real one does, writing its pid to `STUB_STACK_PID` where that is set, and
// answers `e2e/visual-relay.ts` with the relay's ready line and holds it up too; the stand-in
// `docker` exits with the status the row asks for, which is the status the Playwright run inside
// the container would have, after writing its pid to `STUB_DOCKER_STARTED`, holding
// `STUB_DOCKER_HOLD` seconds and writing the run record `STUB_DOCKER_RECORD` names, where those
// are set.
//
// Each run is of a copy of the script in a package tree of its own, which the script works in:
// the records and output belong to that run alone. A run must keep the previous record intact
// for --last-failed, then require LastRunReporter to rewrite it, even if its contents stay equal.
//
// The last row runs the script with the real `docker`, and holds a navigation of the container's
// own browser while the host adds and removes a network (its comment says how).
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
/** The host's own docker, read before any directory of this file's goes first on a PATH. */
const docker = hostTool("docker");
const stubs = mkdtempSync(join(tmpdir(), "visual-run-"));
afterAll(() => rmSync(stubs, { force: true, recursive: true }));
const rowCleanup: (() => void)[] = [];
afterEach(() => {
  for (const cleanup of rowCleanup.splice(0).reverse()) cleanup();
});

writeFileSync(
  join(stubs, "bun"),
  `#!/bin/sh
case "$1" in
  e2e/harness-up.ts)
    [ -z "$STUB_STACK_PID" ] || echo $$ > "$STUB_STACK_PID"
    echo 'export DISPATCH_E2E_REUSE_SERVERS=1'
    exec sleep 60 2>/dev/null ;;
  e2e/visual-relay.ts)
    echo 'visual-relay: ready'
    exec sleep 60 2>/dev/null ;;
  *) exit 0 ;;
esac
`
);
writeFileSync(
  join(stubs, "docker"),
  `#!/bin/sh
[ -z "$STUB_DOCKER_STARTED" ] || echo $$ > "$STUB_DOCKER_STARTED"
[ -z "$STUB_DOCKER_HOLD" ] || sleep "$STUB_DOCKER_HOLD"
if [ -n "$STUB_DOCKER_INPUT" ]; then
  [ "$(cat "$STUB_DOCKER_INPUT")" = '{"status":"failed","failedTests":["previous-row"]}' ] || exit 91
fi
if [ "$STUB_DOCKER_STATUS" = 0 ] && [ -n "$STUB_DOCKER_RECORD" ]; then
  mkdir -p "$(dirname "$STUB_DOCKER_RECORD")" && echo '{"status":"passed","failedTests":[]}' > "$STUB_DOCKER_RECORD"
fi
exit "$STUB_DOCKER_STATUS"
`
);
chmodSync(join(stubs, "bun"), 0o755);
chmodSync(join(stubs, "docker"), 0o755);

/** A package tree of its own under the stand-ins' directory, holding a copy of the script. */
function scriptTree(): string {
  const tree = join(mkdtempSync(join(stubs, "tree-")), "packages/dispatch");
  mkdirSync(join(tree, "e2e"), { recursive: true });
  copyFileSync(join(dispatchPackage, "e2e/visual-run.sh"), join(tree, "e2e/visual-run.sh"));
  return tree;
}

/** One run of the script with the stand-ins and the container's status, in `tree` (a new one
 *  unless given), the container writing the run record `record` names, a path from the tree,
 *  where it is given. */
function visualRun(
  status: number,
  args: readonly string[],
  {
    record,
    input,
    tree = scriptTree(),
  }: {
    readonly record?: string;
    readonly input?: string;
    readonly tree?: string;
  } = {}
) {
  return runBounded({
    argv: ["sh", "e2e/visual-run.sh", ...args],
    bound: "short",
    cwd: tree,
    env: {
      HOME: process.env.HOME,
      PATH: `${stubs}:/usr/bin:/bin`,
      STUB_DOCKER_RECORD: record,
      STUB_DOCKER_INPUT: input,
      STUB_DOCKER_STATUS: String(status),
      TMPDIR: stubs,
    },
    from: import.meta.url,
  });
}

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
    const tree = scriptTree();
    const absolute = await visualRun(1, [`--output=${tree}/results`], { tree });
    expect(absolute.code).toBe(1);
    expect(absolute.stderr).toContain(shotsUnder(`${tree}/results`));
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
    const run = await visualRun(0, ["--output=e2e/x"], { record: "e2e/x/.last-run.json" });
    expect(run.code).toBe(0);
    for (const stream of [run.stderr, run.stdout]) {
      expect(stream).not.toContain("the run failed");
    }
  },
  rowLimit("short")
);

// With no `--output`, Playwright writes its record under the config's own output directory,
// `e2e/test-results` (e2e/playwright.config.ts's `outputDir` is read from the config's directory),
// which is where the script must look: a record looked for anywhere else fails every run that
// passed, as CI's visual step runs.
test(
  "a run that passed with Playwright's own output directory passes",
  async () => {
    const run = await visualRun(0, [], { record: "e2e/test-results/.last-run.json" });
    expect(run.stderr).not.toContain("without writing");
    expect(run.code).toBe(0);
  },
  rowLimit("short")
);

// Playwright writes its run record (`.last-run.json`, in the first project's output directory)
// only once it has run, so a zero exit that left none compared nothing: a container whose
// command ended before Playwright started passed the whole review that way.
test(
  "a zero exit that left no run record fails, naming the record it looked for",
  async () => {
    const named = await visualRun(0, ["--output=e2e/test-results-no-record"]);
    expect(named.code).toBe(1);
    expect(named.stderr).toContain(
      "e2e/visual-run.sh: Playwright exited 0 without writing e2e/test-results-no-record/.last-run.json."
    );
    const own = await visualRun(0, []);
    expect(own.code).toBe(1);
    expect(own.stderr).toContain(
      "e2e/visual-run.sh: Playwright exited 0 without writing e2e/test-results/.last-run.json."
    );
  },
  rowLimit("short", "short")
);

// A record an earlier run left is that run's: without a rewrite after the container started,
// it must pass no run, but stays available as input for a later --last-failed.
test(
  "a run record an earlier run left passes no run that wrote none",
  async () => {
    const tree = scriptTree();
    mkdirSync(join(tree, "e2e/test-results"), { recursive: true });
    writeFileSync(
      join(tree, "e2e/test-results/.last-run.json"),
      '{"status":"passed","failedTests":[]}'
    );
    const run = await visualRun(0, [], { tree });
    expect(run.code).toBe(1);
    expect(run.stderr).toContain("without writing e2e/test-results/.last-run.json.");
    expect(readFileSync(join(tree, "e2e/test-results/.last-run.json"), "utf8")).toBe(
      '{"status":"passed","failedTests":[]}'
    );
  },
  rowLimit("short")
);

test(
  "--last-failed keeps its input and accepts a fresh record at the default or either explicit file spelling",
  async () => {
    for (const args of [
      ["--last-failed"],
      ["--last-failed", "--last-failed-file", "e2e/previous.json"],
      ["--last-failed", "--last-failed-file=e2e/previous.json"],
    ]) {
      const tree = scriptTree();
      const record = args.length === 1 ? "e2e/test-results/.last-run.json" : "e2e/previous.json";
      mkdirSync(dirname(join(tree, record)), { recursive: true });
      writeFileSync(join(tree, record), '{"status":"failed","failedTests":["previous-row"]}');
      const run = await visualRun(0, args, { tree, record, input: record });
      expect({ code: run.code, stderr: run.stderr }).toEqual({ code: 0, stderr: "" });
    }
  },
  rowLimit("short", "short", "short")
);

test(
  "a --list needs no run record, but --list taken as another option's value still does",
  async () => {
    expect((await visualRun(0, ["--list"])).code).toBe(0);
    expect((await visualRun(0, ["--grep", "--list"])).code).toBe(1);
  },
  rowLimit("short", "short")
);

test(
  "an output or last-failed file outside the mounted repository is refused explicitly",
  async () => {
    for (const args of [
      [`--output=${stubs}/outside`],
      ["--last-failed-file", `${stubs}/outside.json`],
      ["--output=../../../outside"],
    ]) {
      const run = await visualRun(0, args);
      expect(run.code).toBe(2);
      expect(run.stderr).toContain("resolves outside the mounted repository");
      expect(run.stderr).toContain("choose a path inside it");
    }
  },
  rowLimit("short", "short", "short")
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
      cwd: scriptTree(),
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
      cwd: scriptTree(),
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
// with a dash, and that is a directory there, in a copy of the script under a tree of its own: a
// command of the script that took that name as an option would fail, and under `set -e` end the
// script with its own status in place of 130.
test(
  "a Ctrl-C to a running run stops its stack and exits 130, with an --output that starts with a dash too",
  async () => {
    const dashed = scriptTree();
    mkdirSync(join(dashed, "-x"));
    for (const [cwd, args] of [
      [scriptTree(), []],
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
      cwd: scriptTree(),
      env: heldRun(dir, 1, "1"),
      from: import.meta.url,
    });
    expect(run.code).toBe(143);
    expect(read(dir, "stack-after")).toBe("down");
  },
  rowLimit("short")
);

/** The probe the network row has e2e/visual-run.sh run in the container in Playwright's place. */
const probe = fileURLToPath(new URL("./visual-network-probe.ts", import.meta.url));

/** How many requests the network row's page holds: every connection Chromium opens to one origin,
 *  so the navigation after them waits for a connection. */
const heldConnections = 6;

/** How long the network row keeps the page's requests held once the host has added and removed
 *  its network: the time the browser is given to see the change while its navigation still waits
 *  for a connection. It is the forcing's own hold, not a wait for anything. */
const heldAfterChangeMs = 1_000;

/** The text of the page the probe's navigation opens. */
const pageText = "the page outlived the host's network change";

/** The visual review's pinned image, as e2e/visual-run.sh names it, once. */
function pinnedImage(): string {
  const script = readFileSync(join(dispatchPackage, "e2e/visual-run.sh"), "utf8");
  const named = /ghcr\.io\/cybermonklabs\/legion\/ci@sha256:[0-9a-f]{64}/.exec(script);
  if (named === null) throw new Error("e2e/visual-run.sh names no pinned image");
  return named[0];
}

/** An HTML answer holding `body`, with an icon of its own, so no favicon request takes a
 *  connection the row counts. */
function page(body: string): Response {
  return new Response(`<!doctype html><link rel="icon" href="data:,">${body}`, {
    headers: { "content-type": "text/html" },
  });
}

// Chromium fails every request that is waiting for a connection with `net::ERR_NETWORK_CHANGED`
// when the network namespace it runs in gains or loses an address, and a page waits for one
// whenever it holds six to one origin already. This row starts the review's own container through
// e2e/visual-run.sh, with the real `docker` and the seam `VISUAL_RUN_PROBE`, so every `docker run`
// argument is the script's, and stands in for the stack with a `bun` whose one port is the row's
// server. The probe there (`visual-network-probe.ts`) opens six requests the server holds, then
// navigates on the same origin; once that navigation is sent, the row adds a network on the host
// and removes it, holds on a moment, and answers the six. The navigation must end with the page's
// text: on the host's own network (`--network host`) it ends with `net::ERR_NETWORK_CHANGED`.
// The script is a process this row drives rather than waits for, and is stopped in the `finally`.
// It needs docker, so outside GitHub Actions a host without it skips the row, and under GitHub
// Actions the row fails by name there (`hostGate`).
hostGate({ programs: ["docker"] }).describe("the visual harness's own network", () => {
  const networkRun = temporaryDirectories("visual-run-network");

  test(
    "a navigation of the visual harness's browser outlives the host adding and removing a network",
    async () => {
      const dockerPath = docker ?? "docker";
      const pulled = await runBounded({
        argv: [dockerPath, "pull", pinnedImage()],
        bound: "imagePull",
        from: import.meta.url,
      });
      expect({ code: pulled.code, stderr: pulled.stderr }).toEqual({
        code: 0,
        stderr: pulled.stderr,
      });

      const asked: string[] = [];
      let held = 0;
      const allHeld = Promise.withResolvers<void>();
      const navigating = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      const server = Bun.serve({
        hostname: "127.0.0.1",
        // The held answers outlast Bun's 10 s default for an idle connection on a slow runner.
        idleTimeout: 0,
        port: 0,
        async fetch(request) {
          const { pathname } = new URL(request.url);
          asked.push(pathname);
          if (pathname === "/start") {
            return page(
              `<script>for (let at = 0; at < ${heldConnections}; at += 1) fetch("/hold/" + at);</script>`
            );
          }
          if (pathname.startsWith("/hold/")) {
            held += 1;
            if (held === heldConnections) allHeld.resolve();
            await release.promise;
            return new Response("held");
          }
          if (pathname === "/held") {
            await allHeld.promise;
            return new Response("held");
          }
          if (pathname === "/navigating") {
            navigating.resolve();
            await release.promise;
            return new Response("released");
          }
          if (pathname === "/target") return page(`<p>${pageText}</p>`);
          return new Response("", { status: 404 });
        },
      });
      const stopServer = () => {
        release.resolve();
        server.stop(true);
      };
      rowCleanup.push(stopServer);

      const directory = networkRun();
      const bin = join(directory, "bin");
      mkdirSync(bin);
      writeFileSync(
        join(bin, "bun"),
        `#!/bin/sh
case "$1" in
  e2e/harness-up.ts)
    echo "export DISPATCH_E2E_PORT=${server.port}"
    echo 'export DISPATCH_E2E_REUSE_SERVERS=1'
    exec sleep 600 ;;
  e2e/visual-seed.ts) echo '{}' > "$2" ;;
  *) exec "$NETWORK_ROW_BUN" "$@" ;;
esac
`
      );
      chmodSync(join(bin, "bun"), 0o755);
      const script = spawn("sh", ["e2e/visual-run.sh"], {
        cwd: dispatchPackage,
        detached: true,
        env: {
          ...Object.fromEntries(
            Object.entries(process.env).filter(([name]) => name.startsWith("DOCKER_"))
          ),
          HOME: process.env.HOME,
          NETWORK_ROW_BUN: process.execPath,
          PATH: `${bin}:${dirname(dockerPath)}:/usr/bin:/bin`,
          TMPDIR: directory,
          VISUAL_RUN_PROBE: probe,
        },
        stdio: ["ignore", "pipe", "pipe"],
      });
      const stopScript = () => {
        if (script.exitCode === null && script.signalCode === null && script.pid !== undefined) {
          try {
            process.kill(-script.pid, "SIGTERM");
          } catch {
            // Its group has gone already.
          }
        }
      };
      rowCleanup.push(stopScript);
      let stdout = "";
      let stderr = "";
      script.stdout.setEncoding("utf8").on("data", (chunk: string) => {
        stdout += chunk;
      });
      script.stderr.setEncoding("utf8").on("data", (chunk: string) => {
        stderr += chunk;
      });
      const closed = Promise.withResolvers<number | null>();
      script.on("close", (code) => closed.resolve(code));
      let network: string | undefined;
      try {
        const first = await Promise.race([
          navigating.promise.then(() => "navigating" as const),
          closed.promise.then(() => "ended" as const),
        ]);
        if (first === "ended") {
          throw new Error(
            `e2e/visual-run.sh ended before the probe's navigation was sent; the server was ` +
              `asked for ${asked.join(", ") || "nothing"}.\n${stderr}`
          );
        }
        // The forcing: the host gains a network and loses it while the navigation waits.
        network = `dispatch-visual-network-${process.pid}-${server.port}`;
        for (const step of ["create", "rm"] as const) {
          const changed = await runBounded({
            argv: [dockerPath, "network", step, network],
            bound: "short",
            from: import.meta.url,
          });
          expect({ code: changed.code, step, stderr: changed.stderr }).toEqual({
            code: 0,
            step,
            stderr: changed.stderr,
          });
        }
        network = undefined;
        await Bun.sleep(heldAfterChangeMs);
        release.resolve();
        const code = await closed.promise;
        expect(stdout).not.toContain("ERR_NETWORK_CHANGED");
        expect({ code, navigation: stdout.trim().split("\n").at(-1), stderr }).toEqual({
          code: 0,
          navigation: JSON.stringify({ text: pageText }),
          stderr,
        });
      } finally {
        release.resolve();
        stopScript();
        if (network !== undefined) {
          await runBounded({
            argv: [dockerPath, "network", "rm", network],
            bound: "short",
            from: import.meta.url,
          });
        }
        stopServer();
      }
    },
    rowLimit("imagePull", "short", "short", "short", "short")
  );
});
