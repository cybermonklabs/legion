/** `e2e/multiprocess-run.sh`, the command of //packages/dispatch:e2e_multiprocess, run as the
 *  target runs it, from this package, with a `bun` and a `bunx` of the row's own first on PATH.
 *  Each stand-in records its name, its arguments and the variables the runs read, and starts
 *  nothing, so a row reads which Playwright runs the script makes and what each is given.
 *
 *  The script makes exactly two runs: the dashboard against two server processes, then the
 *  sign-in across them, which names its one spec under DISPATCH_E2E_PROCESSES=2 and
 *  DISPATCH_E2E_SIGNIN=oidc. Each writes under an `--output` of its own. The stall row of the
 *  dashboard run reads DISPATCH_E2E_PG_STALL_DIR: where RUNNER_TEMP is set, the CI job made the
 *  directory and passes it; otherwise the script names one under TEST_TMPDIR. */

import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { masked, rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

const scratch = temporaryDirectories("multiprocess-run");

/** What a stand-in writes for a variable the caller left unset. */
const unset = "<unset>";

/** One call of a stand-in: which one, the variables the runs read, and its arguments. */
interface Recorded {
  readonly tool: string;
  readonly stallDir: string;
  readonly processes: string;
  readonly signIn: string;
  readonly webDistB: string;
  readonly args: readonly string[];
}

/** A stand-in that appends one tab-separated line per call to `$RECORD`, its arguments joined by
 *  the unit separator, and exits 0. */
const standIn = [
  "#!/usr/bin/env bash",
  "args=$(IFS=$'\\x1f'; printf '%s' \"$*\")",
  `printf '%s\\t%s\\t%s\\t%s\\t%s\\t%s\\n' "\${0##*/}" "\${DISPATCH_E2E_PG_STALL_DIR-${unset}}" \\`,
  `  "\${DISPATCH_E2E_PROCESSES-${unset}}" "\${DISPATCH_E2E_SIGNIN-${unset}}" \\`,
  `  "\${DISPATCH_E2E_WEB_DIST_B-${unset}}" "$args" >> "$RECORD"`,
  "",
].join("\n");

/** Runs the script with the stand-ins first on PATH and `env` beside them, refuses any exit but 0,
 *  and answers each call the stand-ins recorded, in order. */
async function launch(env: Record<string, string>): Promise<readonly Recorded[]> {
  const directory = scratch();
  const bin = join(directory, "bin");
  await Bun.$`mkdir -p ${bin}`.quiet();
  for (const tool of ["bun", "bunx"]) {
    writeFileSync(join(bin, tool), standIn, { mode: 0o755 });
  }
  const record = join(directory, "record");
  writeFileSync(record, "");
  const { code, stderr } = await runBounded({
    argv: ["bash", "e2e/multiprocess-run.sh"],
    bound: "short",
    cwd: dispatchPackage,
    env: {
      HOME: process.env.HOME ?? "",
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      RECORD: record,
      ...env,
    },
    from: import.meta.url,
  });
  expect(
    code,
    `e2e/multiprocess-run.sh exited ${code}, and its stderr read:\n${masked(stderr) || "(nothing)"}`
  ).toBe(0);
  return readFileSync(record, "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => {
      const [tool = "", stallDir = "", processes = "", signIn = "", webDistB = "", args = ""] =
        line.split("\t");
      return { args: args.split("\x1f"), processes, signIn, stallDir, tool, webDistB };
    });
}

/** The value after `--output` in `args`, or undefined where it names none. */
function outputOf(args: readonly string[]): string | undefined {
  const at = args.indexOf("--output");
  return at === -1 ? undefined : args[at + 1];
}

/** Holds the two runs every launch makes: the dashboard run, then the sign-in run, each with an
 *  output of its own, and no run of a build B. Answers the dashboard run. */
function expectTwoRuns(calls: readonly Recorded[]): Recorded {
  expect(
    calls.map(({ args, tool }) => [tool, ...args].join(" ")),
    "the script makes the dashboard run, then the sign-in run, and no other"
  ).toEqual([
    "bun run e2e:multiprocess:run -- --output e2e/test-results/e2e_multiprocess/two-processes",
    "bunx playwright test --config e2e/playwright.config.ts --output " +
      "e2e/test-results/e2e_multiprocess/sign-in e2e/signin.multiprocess.e2e.ts",
  ]);
  const [dashboard, signIn] = calls as [Recorded, Recorded];
  expect(outputOf(dashboard.args)).not.toBe(outputOf(signIn.args));
  expect(dashboard.processes, "the dashboard run's process count is e2e:multiprocess:run's").toBe(
    unset
  );
  expect(dashboard.signIn).toBe(unset);
  expect([signIn.processes, signIn.signIn], "the sign-in run's profile").toEqual(["2", "oidc"]);
  expect(
    calls.filter((call) => call.webDistB !== unset || call.args.join(" ").includes("two-builds")),
    "no run is given a build B or names the two-builds spec"
  ).toEqual([]);
  return dashboard;
}

test(
  "without RUNNER_TEMP the dashboard run gets a stall directory under TEST_TMPDIR",
  async () => {
    const testTmpdir = scratch();
    const dashboard = expectTwoRuns(await launch({ TEST_TMPDIR: testTmpdir }));
    expect(dashboard.stallDir).toBe(join(testTmpdir, "pg-stall"));
  },
  rowLimit("short")
);

test(
  "with RUNNER_TEMP the stall directory the CI job passes reaches the dashboard run",
  async () => {
    const jobStall = join(scratch(), "job-stall");
    const dashboard = expectTwoRuns(
      await launch({ DISPATCH_E2E_PG_STALL_DIR: jobStall, RUNNER_TEMP: scratch() })
    );
    expect(dashboard.stallDir).toBe(jobStall);
  },
  rowLimit("short")
);
