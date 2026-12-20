/** The judge of `e2e/tools/planted-fault.ts`: what a run's records say of each test a planted fault
 *  is expected to fail.
 *
 *  `fixtures/planted-fault/run/` is a records directory in the layout `browser-job.sh --out`
 *  writes: `bazel-exit`, the BEP and `testlogs/<package>/<target>/test.xml`, with the merged
 *  report of the one browser target beside them as `report.json`. The BEP is kept as `bep.jsonl`,
 *  since it is JSON Lines, and each test reads a copy of the directory where it is `bep.json`, as
 *  `browser-job.sh` names it. Its report is five rows of
 *  `pipeline.e2e.ts` cut from run 50040966273's `e2e_full_shard_11`, with their results set to the
 *  cases below: one row failed twice with the assertion the fault plants, one failed twice another
 *  way, one failed and then passed, one passed and one skipped. Its Bun `test.xml` is the output of
 *  `bun test --reporter=junit` over a five-case file; its Go `test.xml` is written in rules_go's
 *  format (`<failure message="Failed">` holding the test's output, `<error>` for a test with no
 *  ending event). `fixtures/planted-fault/unstarted/` is the records of a run whose target failed
 *  analysis: Bazel exited 1, and its BEP holds no test result. */
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { cpSync, mkdtempSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

import {
  type Destination,
  exitCodeOf,
  judgeRecords,
  outcomeLines,
  parseExpectations,
} from "../tools/planted-fault";

const fixtures = fileURLToPath(new URL("./fixtures/planted-fault/", import.meta.url));
const packageDirectory = fileURLToPath(new URL("../../", import.meta.url));
const tool = fileURLToPath(new URL("../tools/planted-fault.ts", import.meta.url));

const scratch = mkdtempSync(join(tmpdir(), "planted-fault-"));
afterAll(() => rmSync(scratch, { force: true, recursive: true }), 60_000);

/** A copy of a fixture's records, its BEP named as `browser-job.sh` names it. */
function recordsOf(name: string): string {
  const copy = mkdtempSync(join(scratch, `${name}-`));
  cpSync(join(fixtures, name), copy, { recursive: true });
  renameSync(join(copy, "bep.jsonl"), join(copy, "bep.json"));
  return copy;
}
const run = recordsOf("run");

const browser = "//packages/dispatch:e2e_full_shard_11";
const bun = "//packages/dispatch:bun_test";
const go = "//packages/envoy/internal/dispatch/model:model_test";
const reports = new Map([[browser, join(run, "report.json")]]);

const row = (title: string, project = "chromium"): string =>
  `e2e/pipeline.e2e.ts › ${title} › ${project} › `;
const stageTiming = row("the Pipeline page shows each stage's timing and the failing jobs @pr");
const railEntry = row("the Pipeline rail entry opens the page");
const noStaging = row("a pipeline with no staging end-to-end gate omits its card");
const pipelineApi = row("the pipeline API gives an agent the same numbers");
const phoneColumn = row(
  "the Pipeline page stacks its cards in one column on a phone @phone @phone-only",
  "iphone"
);
const planted = 'Expected: "3 failing jobs"';

const playwright = (...tests: [string, string][]): Destination => ({
  runner: "playwright",
  target: browser,
  tests: tests.map(([id, assertion]) => ({ assertion, id })),
});

function judged(destinations: readonly Destination[], dir = run, reportsOf = reports) {
  const outcomes = judgeRecords(destinations, dir, reportsOf);
  return { code: exitCodeOf(outcomes), outcomes, text: outcomeLines(outcomes).join("\n") };
}

/** A copy of the run's records with one file replaced. */
function runWith(file: string, body: string): string {
  const copy = mkdtempSync(join(scratch, "run-"));
  cpSync(run, copy, { recursive: true });
  writeFileSync(join(copy, file), body);
  return copy;
}

describe("a Playwright destination", () => {
  test("a row that failed every attempt with the planted assertion is a pass, colours and all", () => {
    const { code, outcomes, text } = judged([playwright([stageTiming, planted])]);
    expect(outcomes[0].tests).toEqual([
      {
        detail: "2 attempts, each failed with the declared assertion",
        id: stageTiming,
        verdict: "failed-as-expected",
      },
    ]);
    expect(text).toContain(`failed as expected: ${stageTiming}`);
    expect(code).toBe(0);
  });

  test("control: a row the fault does not touch passes, and the tool exits 1 naming it", () => {
    const { code, text } = judged([playwright([stageTiming, planted], [railEntry, planted])]);
    expect(text).toContain(`passed: ${railEntry}`);
    expect(code).toBe(1);
  });

  test("control: an expectation naming a row that does not exist matched nothing, and exits 1", () => {
    const nowhere = row("a row nobody wrote");
    const { code, text } = judged([playwright([stageTiming, planted], [nowhere, planted])]);
    expect(text).toContain(`matched nothing: ${nowhere}`);
    expect(code).toBe(1);
  });

  test("a row that failed another way is named with its own first error line", () => {
    const { code, outcomes, text } = judged([playwright([phoneColumn, planted])]);
    expect(outcomes[0].tests[0].verdict).toBe("failed-otherwise");
    expect(text).toContain(`failed some other way: ${phoneColumn}`);
    expect(text).toContain("attempt 0: Error: page.goto: net::ERR_CONNECTION_REFUSED");
    expect(code).toBe(1);
  });

  test("a row that failed and then passed on retry passed", () => {
    const { code, outcomes } = judged([playwright([noStaging, planted])]);
    expect(outcomes[0].tests[0]).toEqual({
      detail: "failed on attempt 0, then passed on attempt 1",
      id: noStaging,
      verdict: "passed",
    });
    expect(code).toBe(1);
  });

  test("a skipped row is a setup failure, not a verdict", () => {
    const { code, outcomes } = judged([playwright([pipelineApi, planted])]);
    expect(outcomes[0].setup).toEqual([`${pipelineApi} was skipped, so the run did not test it`]);
    expect(code).toBe(2);
  });

  test("a report with an error outside every row is a setup failure", () => {
    const report = JSON.parse(readFileSync(join(run, "report.json"), "utf8"));
    report.errors = [
      { message: "Error: e2e/global-setup.ts: the preflight failed: stack 2 did not answer" },
    ];
    const dir = runWith("report.json", JSON.stringify(report));
    const { code, text } = judged(
      [playwright([stageTiming, planted])],
      dir,
      new Map([[browser, join(dir, "report.json")]])
    );
    expect(text).toContain(
      "the run reported an error outside any row: Error: e2e/global-setup.ts: the preflight failed"
    );
    expect(code).toBe(2);
  });

  test("a report of no row prints UNKNOWN as a setup failure", () => {
    const dir = runWith(
      "report.json",
      JSON.stringify({ config: { rootDir: "/w/packages/dispatch/e2e" }, suites: [] })
    );
    const { code, text } = judged(
      [playwright([stageTiming, planted])],
      dir,
      new Map([[browser, join(dir, "report.json")]])
    );
    expect(text).toContain(`UNKNOWN: the merged report of ${browser} holds no row`);
    expect(code).toBe(2);
  });

  test("a browser target with no merged report is a setup failure", () => {
    const { code, text } = judged([playwright([stageTiming, planted])], run, new Map());
    expect(text).toContain(`${browser} left no blob report to merge`);
    expect(code).toBe(2);
  });
});

describe("a Bun destination", () => {
  const file = "web/src/features/inbox/drawer.test.tsx";
  const bunTests = (...tests: [string, string][]): Destination => ({
    runner: "bun",
    target: bun,
    tests: tests.map(([id, assertion]) => ({ assertion, id })),
  });

  test("a JUnit case that failed with the declared assertion is a pass", () => {
    const { code, text } = judged([
      bunTests(
        [`${file} › keeps its rows after Mark all read`, 'Expected: "rows: 4"'],
        [`${file} › the list › counts what waits`, "(reading 'count')"]
      ),
    ]);
    expect(text).toContain(`failed as expected: ${file} › keeps its rows after Mark all read`);
    expect(text).toContain(`failed as expected: ${file} › the list › counts what waits`);
    expect(code).toBe(0);
  });

  test("a name two describe blocks share must fail in both", () => {
    const { code, outcomes } = judged([
      bunTests([`${file} › counts what waits`, "(reading 'count')"]),
    ]);
    expect(outcomes[0].tests[0]).toEqual({
      detail: "1 of its 2 cases passed: the drawer › counts what waits",
      id: `${file} › counts what waits`,
      verdict: "passed",
    });
    expect(code).toBe(1);
  });

  test("the file may be named from the repository root", () => {
    const { code } = judged([
      bunTests([
        `packages/dispatch/${file} › keeps its rows after Mark all read`,
        'Expected: "rows: 4"',
      ]),
    ]);
    expect(code).toBe(0);
  });

  test("a skipped case is a setup failure", () => {
    const { code, outcomes } = judged([bunTests([`${file} › names its owner`, "owner"])]);
    expect(outcomes[0].setup).toEqual([
      `${file} › names its owner was skipped, so the run did not test it`,
    ]);
    expect(code).toBe(2);
  });

  test("a test.xml that is Bazel's own summary, not Bun's JUnit report, is a setup failure", () => {
    const { code, text } = judged([
      {
        runner: "bun",
        target: browser,
        tests: [{ assertion: "x", id: `${file} › keeps its rows after Mark all read` }],
      },
    ]);
    expect(text).toContain("is Bazel's own summary of the target, not a JUnit case for each test");
    expect(code).toBe(2);
  });
});

describe("a Go destination", () => {
  const subtest =
    "TestAnActorsProvenMarkRoundTrips/a_person_whose_agent's_session_its_credential_proved";
  const goTests = (...tests: [string, string][]): Destination => ({
    runner: "go",
    target: go,
    tests: tests.map(([id, assertion]) => ({ assertion, id })),
  });

  test("a subtest that failed with the declared assertion is a pass", () => {
    const { code, text } = judged([goTests([subtest, "the proven mark did not round-trip"])]);
    expect(text).toContain(`failed as expected: ${subtest}`);
    expect(code).toBe(0);
  });

  test("a subtest that passed, and a test with no ending event, are each named", () => {
    const { code, text } = judged([
      goTests(
        ["TestAnActorsProvenMarkRoundTrips/a_session_a_request_only_named", "round-trip"],
        ["TestModelReadsItsSchema", "schema"]
      ),
    ]);
    expect(text).toContain(
      "passed: TestAnActorsProvenMarkRoundTrips/a_session_a_request_only_named"
    );
    expect(text).toContain("failed some other way: TestModelReadsItsSchema");
    expect(text).toContain("No pass/skip/fail event found for test");
    expect(code).toBe(1);
  });

  test("a skipped Go test is a setup failure", () => {
    const { code } = judged([goTests(["TestModelSkipsWithoutPostgres", "Postgres"])]);
    expect(code).toBe(2);
  });
});

describe("the run around the destinations", () => {
  test("control: a target that failed to start exits 2 and names it, with Bazel's exit and the cause", () => {
    const { code, outcomes, text } = judged(
      [playwright([stageTiming, planted])],
      recordsOf("unstarted")
    );
    expect(outcomes[0].setup[0]).toBe(
      `${browser} has no test result in the BEP: Bazel exited 1 (ANALYSIS_FAILURE: Analysis of target '${browser}' failed)`
    );
    expect(text).toContain("setup failure");
    expect(code).toBe(2);
  });

  test("a target Bazel ended in a timeout is a setup failure", () => {
    const bep = readFileSync(join(run, "bep.json"), "utf8").replaceAll('"FAILED"', '"TIMEOUT"');
    const { code, text } = judged([playwright([stageTiming, planted])], runWith("bep.json", bep));
    expect(text).toContain(`${browser} ended TIMEOUT in Bazel`);
    expect(code).toBe(2);
  });

  test("a setup failure in one destination outranks an unmet expectation in another", () => {
    const { code } = judged([
      playwright([railEntry, planted]),
      {
        runner: "go",
        target: go,
        tests: [{ assertion: "Postgres", id: "TestModelSkipsWithoutPostgres" }],
      },
    ]);
    expect(code).toBe(2);
  });

  test("records with no bep.json say so", () => {
    const empty = mkdtempSync(join(scratch, "empty-"));
    const { code, text } = judged([playwright([stageTiming, planted])], empty);
    expect(text).toContain(`UNKNOWN: no bep.json in ${empty}`);
    expect(code).toBe(2);
  });
});

describe("the expectations", () => {
  test("one destination or a list of them", () => {
    const one: Destination = {
      runner: "go",
      target: go,
      tests: [{ assertion: "a", id: "TestA/b" }],
    };
    expect(parseExpectations(one)).toEqual([one]);
    expect(parseExpectations([one, one])).toHaveLength(2);
  });

  test.each([
    [{ runner: "jest", target: go, tests: [{ assertion: "a", id: "x" }] }, /runner/],
    [{ runner: "go", target: "model_test", tests: [{ assertion: "a", id: "x" }] }, /Bazel label/],
    [{ runner: "go", target: go, tests: [] }, /no test/],
    [{ runner: "go", target: go, tests: [{ assertion: "", id: "TestA" }] }, /assertion/],
    [
      {
        runner: "playwright",
        target: browser,
        tests: [{ assertion: "a", id: "e2e/x.e2e.ts › t" }],
      },
      /four parts/,
    ],
    [
      { runner: "bun", target: bun, tests: [{ assertion: "a", id: "drawer.test.tsx" }] },
      /test file/,
    ],
  ])("%j is refused", (value, message) => {
    expect(() => parseExpectations(value)).toThrow(message);
  });
});

describe("the command line", () => {
  const cli = (...args: string[]) => {
    const spawned = Bun.spawnSync([process.execPath, tool, ...args], {
      cwd: packageDirectory,
      stderr: "pipe",
      stdout: "pipe",
    });
    return { code: spawned.exitCode, out: `${spawned.stdout}${spawned.stderr}` };
  };

  test("no --expect prints the usage and exits 2", () => {
    const { code, out } = cli("--patch", "x.patch");
    expect(out).toContain("usage: bun e2e/tools/planted-fault.ts");
    expect(code).toBe(2);
  });

  test("both --patch and --transplant exit 2", () => {
    const { code, out } = cli("--patch", "x.patch", "--transplant", "abc", "--expect", "{}");
    expect(out).toContain("exactly one of --patch and --transplant");
    expect(code).toBe(2);
  });

  test("an expectation that names no row exits 2 before anything runs", () => {
    const expectation = JSON.stringify(playwright(["e2e/pipeline.e2e.ts", planted]));
    const { code, out } = cli("--patch", "x.patch", "--expect", expectation, "--via", "local");
    expect(out).toContain("four parts");
    expect(code).toBe(2);
  });
});

// A run that plants nothing tests the base and can only pass, so the tool refuses one before any
// Job: a change the base already holds, and a change that does not apply to it. Each case runs the
// tool in a repository of four commits: `file.txt` reads `a`, then `b`; then `other.txt` is added,
// so the third commit still holds the second's change; then `file.txt` reads `c`. The tool starts a
// Job as `bash e2e/tools/browser-job.sh`, so a stand-in `bash` first on PATH says, at once, that a
// run went on to a Job; the real script would wait on a cluster.
const hostGit = hostTool("git");
describe.skipIf(skipWithout("git"))("a change planted in a repository", () => {
  const repository = join(scratch, "repository");
  const commits: string[] = [];
  // The host's git configuration stays out: a global commit.gpgsign signs each commit, which takes
  // seconds a commit on a loaded box and outlasts the hook's bound.
  const isolated = versionControlEnvironment(join(scratch, "home"));
  const git = (...args: string[]): string => {
    const spawned = Bun.spawnSync([hostGit as string, ...args], {
      cwd: repository,
      env: { PATH: process.env.PATH ?? "", ...isolated },
      stderr: "pipe",
      stdout: "pipe",
    });
    if (spawned.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${spawned.stderr}`);
    return spawned.stdout.toString().trim();
  };
  const standIns = join(scratch, "stand-ins");
  beforeAll(() => {
    Bun.spawnSync(["mkdir", "-p", repository, standIns]);
    writeFileSync(
      join(standIns, "bash"),
      '#!/bin/sh\necho "stand-in bash: a Job was started: $*" >&2\nexit 2\n',
      { mode: 0o755 }
    );
    git("init", "--quiet");
    for (const [file, line] of [
      ["file.txt", "a"],
      ["file.txt", "b"],
      ["other.txt", "x"],
      ["file.txt", "c"],
    ]) {
      writeFileSync(join(repository, file), `${line}\n`);
      git("add", file);
      git(
        "-c",
        "user.name=t",
        "-c",
        "user.email=t@example.invalid",
        "commit",
        "--quiet",
        "-m",
        `${file} ${line}`
      );
      commits.push(git("rev-parse", "HEAD"));
    }
  }, 60_000);
  const plant = (...args: string[]) => {
    const spawned = Bun.spawnSync(
      [
        process.execPath,
        tool,
        ...args,
        "--expect",
        JSON.stringify(playwright([stageTiming, planted])),
        "--via",
        "job",
      ],
      {
        cwd: repository,
        env: {
          ...process.env,
          ...isolated,
          PATH: [standIns, dirname(hostGit as string), process.env.PATH].join(delimiter),
          TMPDIR: scratch,
        },
        stderr: "pipe",
        stdout: "pipe",
      }
    );
    return { code: spawned.exitCode, out: `${spawned.stdout}${spawned.stderr}` };
  };

  test("a transplant the base already holds plants nothing, and exits 2 before any Job", () => {
    const { code, out } = plant("--transplant", commits[1], "--base", commits[2]);
    expect(out).toContain(
      "changes nothing there, since the base already holds it, so it plants nothing"
    );
    expect(out).toContain("e2e/planted-faults/defects/<pr>.patch");
    expect(out).not.toContain("a Job was started");
    expect(code).toBe(2);
  }, 60_000);

  test("a transplant that does not apply exits 2 and names the file", () => {
    const { code, out } = plant("--transplant", commits[3], "--base", commits[0]);
    expect(out).toContain(`does not apply to ${commits[0]}`);
    expect(out).toContain("file.txt");
    expect(out).not.toContain("Performing three-way merge");
    expect(code).toBe(2);
  }, 60_000);

  test("each refused run leaves no worktree behind", () => {
    expect(git("worktree", "list").split("\n")).toHaveLength(1);
  }, 60_000);
});
