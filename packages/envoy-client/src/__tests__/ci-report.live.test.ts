import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { cpSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  type Checkout,
  commitSpec,
  DISPATCH_CLI,
  DISPATCH_ENTRY,
  git,
  outcomes,
  type Reported,
  runStep,
} from "../../test/ci-report-step";
import {
  type CIResultsStack,
  DISPATCH_HOST,
  type JobRun,
  type StoredResult,
  startCIResultsStack,
  useCIResultsStackDirectory,
  WORKFLOW,
} from "../../test/ci-results-stack";
import { dispatchStackEnabled } from "../../test/dispatch-stack";
import { buildGoBinaries } from "../../test/envoy-stack";
import { gatedStepOf } from "../../test/gated-step";
import { routeAnswer } from "../../test/route-answers";
import { probeStatesOf } from "../../test/spec-check-scenario";

// The fixture CI job of v-recorder: the last step of a job, packages/envoy's ci-report, run as
// the job's own process in a checkout of the job's commit, over the job's go test report, as the
// action .github/actions/dispatch-results runs it (C3): under the real `agent-secrets
// result-grant`, which trades the job's GitHub token at the real secrets broker for the proxy
// placeholder of the run's result grant. ci-report calls this checkout's real `dispatch` CLI once
// for each check whose test ran; the CLI holds that placeholder and no Dispatch credential, and
// writes the result through the broker's airlock proxy, which puts the run's results token in its
// place, to the real Dispatch server of the CI results stack (test/ci-results-stack.ts). Each row
// reads the stored rows back as a person reads them.
//
// The reports in test/fixtures/ci-report are what `go test -json -count=1 -trimpath` wrote for a
// module example.com/acme/probe of four tests, TestProbe, TestSecondProbe, TestThirdProbe and
// TestFourthProbe: go-test-all-pass.jsonl with the first two passing, go-test-first-fails.jsonl
// with TestProbe failing, go-test-second-fails.jsonl with TestSecondProbe failing, and
// go-test-four-pass.jsonl with all four passing. go-test-job-passed.jsonl is
// go-test-first-fails.jsonl with its three package events, and those alone, changed to a passing
// package ("PASS", "ok", "pass"): a job whose own outcome is success while its named test failed,
// which go test itself never writes. test/fixtures/ci-report/make-reports.sh makes each again from
// the package of test/fixtures/ci-report/cases. test/fixtures/ci-report/spec holds the two checks
// of job go-checks that name the first two tests, and spec-without-the-second-check the first
// alone, each as one spec file, probe.yaml, in the form `spec-check print` writes.

// Destructured: claude-envoy's typecheck, which compiles this package's test files, forbids
// `process.env.X`.
const { PATH: SHELL_PATH = "" } = process.env;

/** The fixtures. They are outside src/, which every job that compiles envoy-client reads
 *  (envoy_client_dep, .github/scripts/ci_job_reads.py), so a job reads them only where its gate
 *  names test/ or the whole package. */
const FIXTURES = join(import.meta.dir, "..", "..", "test", "fixtures", "ci-report");
/** The spec files with both checks of JOB, PROBE and SECOND. */
const SPEC = join(FIXTURES, "spec");
/** The spec files of a commit that holds PROBE and not SECOND. */
const SPEC_WITHOUT_SECOND = join(FIXTURES, "spec-without-the-second-check");
/** The files of the two gated rows (gatedStep), row (b) and its control: the four checks of
 *  go-checks in FOUR, of the tests TestProbe, TestSecondProbe, TestThirdProbe and TestFourthProbe,
 *  which go-test-four-pass.jsonl, what `go test -json -count=1 -trimpath` wrote for them, holds
 *  passing. */
const SPEC_FOUR = join(FIXTURES, "spec-four-checks");
/** The four checks of SPEC_FOUR, in the order the step calls them: the order of their ids. */
const FOUR = ["probe-a-passes", "probe-b-passes", "probe-c-passes", "probe-d-passes"] as const;
/** The gate in front of each call of the step's CLI (test/gated-cli.ts): the first call runs at
 *  once, and each later one waits for the row's `release`. */
const GATED_CLI = join(import.meta.dir, "..", "..", "test", "gated-cli.ts");
/** The guard of each row that gates its calls: Bun's kill of the row (`test`'s third argument)
 *  and the deadline of its waits (`useRowGuard`). The row-deadline preload, which the stall job's
 *  command loads, counts that deadline from the row's start, so it ends the wait for the stack's
 *  log lines before Bun's kill; with no preload it counts from the wait's start, and the kill can
 *  come first. */
const GATED_ROW_GUARD_MS = 180_000;

/** The branch every run below is a push of: two segments, which the result entry's pattern
 *  `refs/heads/*` `/*` takes. */
const REF = "refs/heads/topic/fixture-job";
/** The job the two checks name. */
const JOB = "go-checks";
const PROBE = "probe-passes";
const SECOND = "second-probe-passes";

/** The result entry's workflow file ({@link WORKFLOW}) at a commit whose job go-checks has a
 *  matrix of two legs, a and b: GitHub names each leg's check run `go-checks (<leg>)`, and
 *  Dispatch takes that name as a leg of go-checks only where the file at the commit makes
 *  go-checks a matrix job. */
const MATRIX_WORKFLOW = `name: ci-results
on: push
jobs:
  go-checks:
    runs-on: ubuntu-latest
    strategy:
      matrix:
        leg: [a, b]
    steps:
      - run: go test ./...
`;

// Reserved here, at the file's module scope: the file's own `afterAll` removes each once the
// `describe` below has stopped every process writing into it.
const stackDirectory = useCIResultsStackDirectory();
const work = temporaryDirectory("ci-report-live");

describe.skipIf(!dispatchStackEnabled)(
  "the last step of a CI job writes one result for each check whose test ran",
  () => {
    let stack: CIResultsStack | undefined;
    const ciReport = join(work, "bin", "ci-report");
    /** The graph logic's own command, whose `state` derives the state of each check of a scenario
     *  of The Spec (specgraph.Derive): Dispatch stores results and derives no state. */
    const specCheck = join(work, "bin", "spec-check");
    const cliState = join(work, "cli-state");

    /** The running stack, or the error that says why no row can run. */
    function running(): CIResultsStack {
      if (stack === undefined) throw new Error("the CI results stack did not start");
      return stack;
    }

    /** A new checkout whose .dispatch/spec is a copy of `spec`, committed with the message
     *  `name`, and the stand-in of GitHub serving those files at that commit, with the stack's
     *  workflow file there, or `workflow` in its place. */
    function checkoutOf(name: string, spec: string, workflow?: string): Checkout {
      const dir = join(work, "checkouts", name);
      const sha = commitSpec(work, dir, spec, name);
      running().setFiles(sha, join(dir, ".dispatch", "spec"));
      if (workflow !== undefined) {
        running().github.setFile(running().repository, sha, WORKFLOW, workflow);
      }
      return { dir, sha };
    }

    /** A job of a push of REF at the checkout's commit, with a check run of its own. */
    function jobOf(
      checkout: Checkout,
      checkRunId: number,
      overrides: Partial<JobRun> = {}
    ): JobRun {
      return { sha: checkout.sha, ref: REF, job: JOB, runAttempt: 1, checkRunId, ...overrides };
    }

    /** The run of the leg `leg` of the matrix job JOB: GitHub names its check run `JOB (<leg>)`,
     *  and its step reports the checks of JOB. */
    function legOf(
      checkout: Checkout,
      checkRunId: number,
      leg: string,
      overrides: Partial<JobRun> = {}
    ): JobRun {
      return jobOf(checkout, checkRunId, { job: `${JOB} (${leg})`, ...overrides });
    }

    /** What a row may change of the job's last step: its `--job`, JOB by default, its
     *  `--dispatch-cli`, DISPATCH_CLI by default, a DISPATCH_URL of its own, and more variables. */
    interface StepOptions {
      readonly job?: string;
      readonly dispatchCli?: string;
      readonly dispatchUrl?: string;
      readonly env?: Readonly<Record<string, string>>;
    }

    /** The job's last step, as the action runs it (runStep), in the checkout, over the report
     *  `fixture`. */
    function lastStep(
      checkout: Checkout,
      run: JobRun,
      fixture: string,
      options: StepOptions = {}
    ): Promise<Reported> {
      return runStep(running(), {
        ciReport,
        dir: checkout.dir,
        run,
        report: join(FIXTURES, fixture),
        job: options.job ?? JOB,
        dispatchCli: options.dispatchCli ?? DISPATCH_CLI,
        cliState,
        ...(options.dispatchUrl === undefined ? {} : { dispatchUrl: options.dispatchUrl }),
        ...(options.env === undefined ? {} : { env: options.env }),
      });
    }

    /** The job `run` writing a pass of `check` at its own commit itself, with the real CLI under
     *  `agent-secrets result-grant` and not through the step: the command's exit status and what
     *  it printed on both streams. */
    async function writeItself(
      run: JobRun,
      check: string
    ): Promise<{ code: number; printed: string }> {
      const written = Bun.spawn(
        running().jobCommand([
          process.execPath,
          DISPATCH_ENTRY,
          "result",
          "--project",
          running().project,
          "--check",
          check,
          "--verdict",
          "pass",
          "--commit",
          run.sha,
        ]),
        {
          env: {
            PATH: SHELL_PATH,
            HOME: cliState,
            DISPATCH_STATE_DIR: cliState,
            ...running().jobEnv(run),
          },
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [stdout, stderr, code] = await Promise.all([
        new Response(written.stdout).text(),
        new Response(written.stderr).text(),
        written.exited,
      ]);
      return { code, printed: `${stderr}${stdout}` };
    }

    /** Each row as its check, verdict, job, leg, attempt and commit, oldest first. */
    function described(rows: readonly StoredResult[]): string[] {
      return [...rows]
        .sort((a, b) => a.seq - b.seq)
        .map(({ attestation: { subject, predicate } }) =>
          [
            predicate.check,
            predicate.verdict,
            `job ${predicate.job}`,
            `leg ${predicate.leg === "" ? "-" : predicate.leg}`,
            `attempt ${predicate.run.attempt}`,
            `at ${subject[0]?.digest.gitCommit}`,
          ].join(" ")
        );
    }

    /** Each row as its check, its check run and the member leg of its predicate as the read gives
     *  it, JSON-quoted, or "no leg" where the read leaves the member out, oldest first. A reader of
     *  the results takes a row with no leg as the leg of no matrix. */
    function legsOf(rows: readonly StoredResult[]): string[] {
      return [...rows]
        .sort((a, b) => a.seq - b.seq)
        .map(
          ({ attestation: { predicate } }) =>
            `${predicate.check} check run ${predicate.run.check_run_id}: ${
              Object.hasOwn(predicate, "leg") ? `leg ${JSON.stringify(predicate.leg)}` : "no leg"
            }`
        );
    }

    beforeAll(async () => {
      mkdirSync(cliState, { recursive: true });
      await buildGoBinaries({
        bin: join(work, "bin"),
        packages: ["./cmd/ci-report", "./cmd/spec-check"],
        stack: "fixture CI job",
        binaries: "./cmd/ci-report and ./cmd/spec-check",
      });
      stack = await startCIResultsStack({ work: stackDirectory });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    test("two checks name two tests of one job: the test that passed is a pass and the test that failed is a fail, at the job's commit", async () => {
      const checkout = checkoutOf("two-checks", SPEC);
      const reported = await lastStep(checkout, jobOf(checkout, 201), "go-test-second-fails.jsonl");

      expect({ code: reported.code, lines: outcomes(reported) }).toEqual({
        code: 0,
        lines: [`${PROBE} pass exit 0`, `${SECOND} fail exit 0`],
      });
      const rows = await running().results(checkout.sha);
      expect(described(rows)).toEqual([
        `${PROBE} pass job ${JOB} leg - attempt 1 at ${checkout.sha}`,
        `${SECOND} fail job ${JOB} leg - attempt 1 at ${checkout.sha}`,
      ]);
      expect(reported.lines.map((line) => line.result_id).sort()).toEqual(
        rows.map((row) => row.id).sort()
      );
    }, 120_000);

    test("the job passed and its named test failed: the check's result is a fail", async () => {
      const packageEnd = readFileSync(join(FIXTURES, "go-test-job-passed.jsonl"), "utf8")
        .split("\n")
        .filter((text) => text !== "")
        .map((text) => JSON.parse(text) as { Action: string; Test?: string })
        .filter((event) => event.Test === undefined && ["pass", "fail"].includes(event.Action));
      expect(packageEnd.map((event) => event.Action)).toEqual(["pass"]);

      const checkout = checkoutOf("job-passed", SPEC);
      const reported = await lastStep(checkout, jobOf(checkout, 301), "go-test-job-passed.jsonl");

      expect({ code: reported.code, lines: outcomes(reported) }).toEqual({
        code: 0,
        lines: [`${PROBE} fail exit 0`, `${SECOND} pass exit 0`],
      });
      expect(described(await running().results(checkout.sha))).toEqual([
        `${PROBE} fail job ${JOB} leg - attempt 1 at ${checkout.sha}`,
        `${SECOND} pass job ${JOB} leg - attempt 1 at ${checkout.sha}`,
      ]);
    }, 120_000);

    test("a check whose test ran and that the files at the commit do not hold gets no call, no line and no result", async () => {
      expect(readFileSync(join(SPEC, "probe.yaml"), "utf8")).toContain(`\nid: ${SECOND}\n`);
      expect(readFileSync(join(FIXTURES, "go-test-all-pass.jsonl"), "utf8")).toContain(
        '"Action":"pass","Package":"example.com/acme/probe","Test":"TestSecondProbe"'
      );

      const checkout = checkoutOf("not-in-files", SPEC_WITHOUT_SECOND);
      const run = jobOf(checkout, 401);
      const reported = await lastStep(checkout, run, "go-test-all-pass.jsonl");

      expect({ code: reported.code, lines: outcomes(reported) }).toEqual({
        code: 0,
        lines: [`${PROBE} pass exit 0`],
      });
      // The same job writing a result for the check anyway is refused by Dispatch, which reads
      // the files at the run's commit itself.
      const written = await writeItself(run, SECOND);
      expect({ code: written.code, named: written.printed.includes("CHECK_NOT_IN_FILES") }).toEqual(
        { code: 1, named: true }
      );
      expect(described(await running().results(checkout.sha))).toEqual([
        `${PROBE} pass job ${JOB} leg - attempt 1 at ${checkout.sha}`,
      ]);
    }, 120_000);

    // R12: the step reads the check nodes of the files at its commit. A step before it that
    // changes a spec file and commits nothing, here one that gives the second check to another
    // job, changes no check: the step reads the commit's files through git.
    test("a spec file that an earlier step changed and did not commit: the step reports the checks of the commit", async () => {
      const checkout = checkoutOf("changed-after-commit", SPEC);
      const file = join(checkout.dir, ".dispatch", "spec", "probe.yaml");
      const committed = readFileSync(file, "utf8");
      const changed = committed.replace(
        "selector: example.com/acme/probe TestSecondProbe\n  job: go-checks\n",
        "selector: example.com/acme/probe TestSecondProbe\n  job: lint\n"
      );
      expect(changed).not.toBe(committed);
      writeFileSync(file, changed);
      expect(git(work, checkout.dir, "status", "--porcelain")).toBe(
        " M .dispatch/spec/probe.yaml\n"
      );

      const reported = await lastStep(checkout, jobOf(checkout, 851), "go-test-second-fails.jsonl");

      expect({ code: reported.code, lines: outcomes(reported) }).toEqual({
        code: 0,
        lines: [`${PROBE} pass exit 0`, `${SECOND} fail exit 0`],
      });
      expect(described(await running().results(checkout.sha))).toEqual([
        `${PROBE} pass job ${JOB} leg - attempt 1 at ${checkout.sha}`,
        `${SECOND} fail job ${JOB} leg - attempt 1 at ${checkout.sha}`,
      ]);
    }, 120_000);

    // The step reads the files at the commit as spec-check and Dispatch read them
    // (specgraph.Judge), so one tree has one answer in both places: the step makes no call for a
    // tree that the graph logic refuses, and Dispatch refuses a write of it, naming the same first
    // problem. The first assertion holds both answers, so a failure shows which of them moved.
    test("files at the commit that the graph logic refuses get no call and no result, and the step names the first problem that Dispatch names", async () => {
      // Parse reads each node of these files, and Validate refuses the two statements that no
      // check serves.
      const spec = join(work, "specs", "statements-without-a-check");
      cpSync(SPEC, spec, { recursive: true });
      for (const [file, id] of [
        ["lonely.yaml", "a-lonely-statement"],
        ["z-lonely.yaml", "another-lonely-statement"],
      ] as const) {
        writeFileSync(
          join(spec, file),
          `---\ntype: requirement\nid: ${id}\nkind: behavior\ntext:\n  - The probe keeps one claim.\n`
        );
      }
      const leaf = "leaf-without-check: no statement is under it and no check serves it";
      const first = `.dispatch/spec/lonely.yaml:1: a-lonely-statement: ${leaf}`;

      const checkout = checkoutOf("refused-tree", spec);
      const run = jobOf(checkout, 801);
      const reported = await lastStep(checkout, run, "go-test-all-pass.jsonl");
      const problems = reported.stderr
        .split("\n")
        .filter((line) => line.includes("/.dispatch/spec/"))
        .map((line) => line.slice(line.indexOf(".dispatch/spec/")));
      const written = await writeItself(run, PROBE);

      expect({
        step: { code: reported.code, lines: outcomes(reported), first: problems[0] },
        dispatch: {
          code: written.code,
          first: /SPEC_FILES_REFUSED: .* The first: (.*)/.exec(written.printed)?.[1],
        },
      }).toEqual({ step: { code: 2, lines: [], first }, dispatch: { code: 1, first } });
      expect(problems).toEqual([
        first,
        `.dispatch/spec/z-lonely.yaml:1: another-lonely-statement: ${leaf}`,
      ]);
      expect(reported.stderr).toContain("the tree is refused, so no result is written");
      expect(await running().results(checkout.sha)).toEqual([]);
    }, 120_000);

    test("a second job runs the named test and it passes there, the named job fails it: the stored rows are the named job's, and the second job's write is refused", async () => {
      const checkout = checkoutOf("second-job", SPEC);

      const named = await lastStep(checkout, jobOf(checkout, 501), "go-test-first-fails.jsonl");
      expect({ code: named.code, lines: outcomes(named) }).toEqual({
        code: 0,
        lines: [`${PROBE} fail exit 0`, `${SECOND} pass exit 0`],
      });
      // envoy-go's own last step: no check names envoy-go, so it writes nothing.
      const own = await lastStep(
        checkout,
        jobOf(checkout, 502, { job: "envoy-go" }),
        "go-test-all-pass.jsonl",
        { job: "envoy-go" }
      );
      expect({ code: own.code, lines: own.lines }).toEqual({ code: 0, lines: [] });
      // envoy-go's step set to report go-checks' checks: Dispatch reads the job from envoy-go's
      // check run and refuses each write.
      const posing = await lastStep(
        checkout,
        jobOf(checkout, 503, { job: "envoy-go" }),
        "go-test-all-pass.jsonl"
      );
      expect({
        code: posing.code,
        lines: outcomes(posing),
        refused: posing.lines.map((line) => line.why.startsWith("CHECK_NOT_THIS_JOBS")),
      }).toEqual({
        code: 1,
        lines: [`${PROBE} pass exit 1`, `${SECOND} pass exit 1`],
        refused: [true, true],
      });

      expect(described(await running().results(checkout.sha))).toEqual([
        `${PROBE} fail job ${JOB} leg - attempt 1 at ${checkout.sha}`,
        `${SECOND} pass job ${JOB} leg - attempt 1 at ${checkout.sha}`,
      ]);
    }, 120_000);

    test("each leg of a matrix writes its own result, and a second attempt of one leg leaves the other leg's row as it was", async () => {
      const checkout = checkoutOf("matrix", SPEC, MATRIX_WORKFLOW);
      const probeRows = async (): Promise<StoredResult[]> =>
        (await running().results(checkout.sha)).filter(
          (row) => row.attestation.predicate.check === PROBE
        );

      const legA = await lastStep(checkout, legOf(checkout, 601, "a"), "go-test-all-pass.jsonl");
      const legB = await lastStep(checkout, legOf(checkout, 602, "b"), "go-test-first-fails.jsonl");
      expect([legA.code, legB.code]).toEqual([0, 0]);
      const before = (await probeRows()).find((row) => row.attestation.predicate.leg === "a");

      const again = await lastStep(
        checkout,
        legOf(checkout, 603, "b", { runAttempt: 2 }),
        "go-test-all-pass.jsonl"
      );
      expect(again.code).toBe(0);

      const rows = await probeRows();
      expect(described(rows)).toEqual([
        `${PROBE} pass job ${JOB} leg a attempt 1 at ${checkout.sha}`,
        `${PROBE} fail job ${JOB} leg b attempt 1 at ${checkout.sha}`,
        `${PROBE} pass job ${JOB} leg b attempt 2 at ${checkout.sha}`,
      ]);
      expect(new Set(rows.map((row) => row.attestation.predicate.run.run_id)).size).toBe(1);
      expect(before).toBeDefined();
      expect(rows.find((row) => row.attestation.predicate.leg === "a")).toEqual(
        before as StoredResult
      );
    }, 180_000);

    test("each stored result of a job with no matrix holds the member leg, and it is empty", async () => {
      const checkout = checkoutOf("no-matrix-leg", SPEC);
      const reported = await lastStep(checkout, jobOf(checkout, 611), "go-test-second-fails.jsonl");
      expect(reported.code).toBe(0);

      expect(legsOf(await running().results(checkout.sha))).toEqual([
        `${PROBE} check run 611: leg ""`,
        `${SECOND} check run 611: leg ""`,
      ]);
    }, 120_000);

    test("each stored result of each leg of a matrix job holds the member leg, with the values of its own leg", async () => {
      const checkout = checkoutOf("matrix-leg", SPEC, MATRIX_WORKFLOW);
      const legA = await lastStep(checkout, legOf(checkout, 612, "a"), "go-test-all-pass.jsonl");
      const legB = await lastStep(
        checkout,
        legOf(checkout, 613, "b"),
        "go-test-second-fails.jsonl"
      );
      expect([legA.code, legB.code]).toEqual([0, 0]);

      expect(legsOf(await running().results(checkout.sha))).toEqual([
        `${PROBE} check run 612: leg "a"`,
        `${SECOND} check run 612: leg "a"`,
        `${PROBE} check run 613: leg "b"`,
        `${SECOND} check run 613: leg "b"`,
      ]);
    }, 180_000);

    const probeStates = probeStatesOf({
      work,
      specCheck,
      SPEC_WITHOUT_SECOND,
      JOB,
      PROBE,
      running,
    });

    // v-recorder: "A check with no result that counts does not read true" (The Spec's R7 and R9).
    // Dispatch stores the rows and derives no state of a check of the spec files; the graph logic
    // does. So this row reads the state from that logic over the rows that Dispatch stored
    // (probeStates), and never from this file. At A and D the step wrote a pass that counts, and
    // the check reads true: that is the control that each other input of the scenario allows true.
    // At B the job ended before its last step, and Dispatch holds no row there; at C leg b ended
    // before its last step; at E no run of the job ran. A pass of the check stands at A, at C's
    // leg a and at D, so a build that lets a pass of another commit or another leg stand in for the
    // missing one, or that reads a run of the job that ended as a pass, reads B, C or E true, and
    // fails here.
    test("a check with no result that counts reads unknown and never true: the job ended before its last step, one leg did, or no job ran; where the step wrote a pass that counts, it reads true", async () => {
      const reported = checkoutOf("silence-a-reported", SPEC_WITHOUT_SECOND);
      expect(
        outcomes(await lastStep(reported, jobOf(reported, 701), "go-test-all-pass.jsonl"))
      ).toEqual([`${PROBE} pass exit 0`]);
      const cancelled = checkoutOf("silence-b-cancelled", SPEC_WITHOUT_SECOND);
      const silentLeg = checkoutOf("silence-c-silent-leg", SPEC_WITHOUT_SECOND, MATRIX_WORKFLOW);
      expect(
        outcomes(await lastStep(silentLeg, legOf(silentLeg, 703, "a"), "go-test-all-pass.jsonl"))
      ).toEqual([`${PROBE} pass exit 0`]);
      const bothLegs = checkoutOf("silence-d-both-legs", SPEC_WITHOUT_SECOND, MATRIX_WORKFLOW);
      for (const [id, leg] of [
        [704, "a"],
        [705, "b"],
      ] as const) {
        expect(
          outcomes(await lastStep(bothLegs, legOf(bothLegs, id, leg), "go-test-all-pass.jsonl"))
        ).toEqual([`${PROBE} pass exit 0`]);
      }
      const notRun = checkoutOf("silence-e-no-run", SPEC_WITHOUT_SECOND);

      const subjects = [
        { checkout: reported, ended: [""] },
        { checkout: cancelled, ended: [""] },
        { checkout: silentLeg, ended: ["a", "b"] },
        { checkout: bothLegs, ended: ["a", "b"] },
        { checkout: notRun, ended: [] },
      ] as const;
      expect(
        await Promise.all(
          subjects.map(async ({ checkout }) => described(await running().results(checkout.sha)))
        )
      ).toEqual([
        [`${PROBE} pass job ${JOB} leg - attempt 1 at ${reported.sha}`],
        [],
        [`${PROBE} pass job ${JOB} leg a attempt 1 at ${silentLeg.sha}`],
        [
          `${PROBE} pass job ${JOB} leg a attempt 1 at ${bothLegs.sha}`,
          `${PROBE} pass job ${JOB} leg b attempt 1 at ${bothLegs.sha}`,
        ],
        [],
      ]);

      const unknown = (reason: string, detail = "") => ({
        id: PROBE,
        state: "unknown",
        reason,
        detail,
        from: "",
        disagree: false,
      });
      const passed = (from: string) => ({
        id: PROBE,
        state: "true",
        reason: "passed",
        detail: "",
        from,
        disagree: false,
      });
      expect(await probeStates("silence", subjects)).toEqual({
        [reported.sha]: passed(reported.sha),
        [cancelled.sha]: unknown("ci_fault"),
        [silentLeg.sha]: unknown("ci_fault", "b"),
        [bothLegs.sha]: passed(bothLegs.sha),
        [notRun.sha]: unknown("subject_moved"),
      });
    }, 240_000);

    // v-recorder: a build that records a result for another commit than the one that the job
    // tested fails. The job's token and GITHUB_SHA name the commit that the job tested; the
    // checkout then moves to a commit of its own, and the step reads that commit with git, so
    // Dispatch refuses each write, and no row is stored at either commit.
    test("a checkout whose HEAD moved after the job's commit writes no result for either commit, and each write is refused", async () => {
      const checkout = checkoutOf("moved-head", SPEC);
      const run = jobOf(checkout, 901);
      git(work, checkout.dir, "commit", "--allow-empty", "-q", "-m", "the checkout moves");
      const moved = git(work, checkout.dir, "rev-parse", "HEAD").trim();
      expect(moved).not.toBe(checkout.sha);

      const reported = await lastStep(checkout, run, "go-test-all-pass.jsonl");

      expect({
        code: reported.code,
        lines: outcomes(reported),
        refused: reported.lines.map((line) => line.why.startsWith("COMMIT_NOT_THE_RUNS:")),
      }).toEqual({
        code: 1,
        lines: [`${PROBE} pass exit 1`, `${SECOND} pass exit 1`],
        refused: [true, true],
      });
      expect({
        tested: await running().results(checkout.sha),
        moved: await running().results(moved),
      }).toEqual({
        tested: [],
        moved: [],
      });
    }, 120_000);

    /** A stand-in of Dispatch on a raw socket, so its answer is exactly these bytes: every POST
     *  gets a 201 whose body is `body`, by default `{}`, which is not the route's row, and, with
     *  `echo`, the request's own `Idempotency-Key` back, as Dispatch's keyed layer sends it on each
     *  2xx of a keyed write. It reads each request up to the end of its headers before it answers,
     *  and counts the POSTs and the keys they carried. */
    function answeringDispatch(echo: boolean, body = "{}") {
      const seen = { posts: 0, keys: [] as string[] };
      const heads = new Map<object, string>();
      const server = Bun.listen({
        hostname: "127.0.0.1",
        port: 0,
        socket: {
          data(socket, chunk) {
            const head = (heads.get(socket) ?? "") + chunk.toString("latin1");
            heads.set(socket, head);
            const end = head.indexOf("\r\n\r\n");
            if (end < 0) return;
            heads.set(socket, "\0answered");
            if (!head.startsWith("POST ")) return;
            seen.posts += 1;
            const key = /^idempotency-key:[ \t]*(.*?)[ \t]*$/im.exec(head.slice(0, end))?.[1] ?? "";
            seen.keys.push(key);
            socket.write(
              "HTTP/1.1 201 Created\r\nContent-Type: application/json\r\n" +
                (echo ? `Idempotency-Key: ${key}\r\n` : "") +
                `Content-Length: ${Buffer.byteLength(body)}\r\n\r\n${body}`
            );
            socket.end();
          },
          close(socket) {
            heads.delete(socket);
          },
        },
      });
      return { seen, server };
    }

    /** The step's lines as their check, outcome, exit, result id and why, its count line, and
     *  its exit status. */
    function stepAnswer(reported: Reported) {
      return {
        code: reported.code,
        lines: reported.lines.map(({ check, outcome, exit, result_id, why }) => ({
          check,
          outcome,
          exit,
          result_id,
          why,
        })),
        counted: /; (\d+ results written, \d+ calls failed)$/m.exec(reported.stderr)?.[1],
      };
    }

    // A write whose 201 carries back its own Idempotency-Key and gives no stored result - here
    // the JSON {}, which is not the route's row - landed: the echoed key says Dispatch's keyed
    // layer answered, and Dispatch answers a write's 2xx only after the write committed. The CLI
    // prints {"landed_without_answer":"ANSWER_LOST"} and exits 0. The step counts that one result
    // as written, and its line says that the answer was lost, with no id. The job's token is
    // traded at the stack's real broker by the real `agent-secrets result-grant`; only Dispatch is
    // a stand-in, which the step's own DISPATCH_URL names inside the grant (StepOptions), over
    // plain HTTP, which the grant's HTTPS_PROXY does not take.
    test("a write whose 201 echoes its key and gives no stored result counts as written, and its line says that the answer was lost", async () => {
      const checkout = checkoutOf("answer-lost", SPEC_WITHOUT_SECOND);
      const { seen, server } = answeringDispatch(true);
      try {
        const reported = await lastStep(checkout, jobOf(checkout, 951), "go-test-all-pass.jsonl", {
          dispatchUrl: `http://127.0.0.1:${server.port}`,
        });
        expect({ ...stepAnswer(reported), posts: seen.posts }).toEqual({
          code: 0,
          lines: [
            {
              check: PROBE,
              outcome: "pass",
              exit: 0,
              result_id: "",
              why: "the result was stored, and its answer was lost on the way back (ANSWER_LOST), so its id is unknown",
            },
          ],
          counted: "1 results written, 0 calls failed",
          posts: 1,
        });
        // The echo is the request's own key, which the CLI sent.
        expect(seen.keys[0]).toMatch(/^\S+$/);
      } finally {
        server.stop(true);
      }
      // The write went to the stand-in alone: the stack's Dispatch holds no row at the commit.
      expect(await running().results(checkout.sha)).toEqual([]);
    }, 120_000);

    // The same 201 with no key carried back is no answer of Dispatch's keyed layer: a proxy in
    // Dispatch's place can write a 2xx while the write never reached Dispatch. Nothing says the
    // result was stored, so the CLI prints {"write_outcome_unknown":"<code>"} and exits 1, and the
    // step counts no result as written, says that the outcome is unknown, and exits 1.
    test("a write whose 201 echoes no key and gives no stored result is not counted as written, and its line says that the outcome is unknown", async () => {
      const checkout = checkoutOf("no-echo", SPEC_WITHOUT_SECOND);
      const { seen, server } = answeringDispatch(false);
      try {
        const reported = await lastStep(checkout, jobOf(checkout, 952), "go-test-all-pass.jsonl", {
          dispatchUrl: `http://127.0.0.1:${server.port}`,
        });
        const answer = stepAnswer(reported);
        expect({
          code: answer.code,
          lines: answer.lines.map(({ why, ...line }) => ({
            ...line,
            unknown:
              /^the write went out and no answer said whether Dispatch stored it \([^()\s]+\): a second run of the step is safe, since Dispatch keeps each result$/.test(
                why
              ),
            why,
          })),
          counted: answer.counted,
          posted: seen.posts > 0,
        }).toEqual({
          code: 1,
          lines: [
            {
              check: PROBE,
              outcome: "pass",
              exit: 1,
              result_id: "",
              unknown: true,
              why: expect.any(String),
            },
          ],
          counted: "0 results written, 1 calls failed",
          posted: true,
        });
      } finally {
        server.stop(true);
      }
      expect(await running().results(checkout.sha)).toEqual([]);
    }, 120_000);

    // The same 201 with no key carried back, now holding a stored result of the job's own write:
    // its project, its check, its verdict, its job and its commit. A 201 that names no key back is
    // no answer of Dispatch's to this write, whatever it holds, since a proxy or a cache can answer
    // one write with another's row. So the CLI prints {"write_outcome_unknown":"HTTP_201"} and
    // exits 1, and the step counts no result as written, says that the outcome is unknown, and
    // exits 1.
    test("a write whose 201 echoes no key and holds a stored result of its own check is not counted as written, and its line says that the outcome is unknown", async () => {
      const checkout = checkoutOf("no-echo-row", SPEC_WITHOUT_SECOND);
      const stored = routeAnswer(
        "POST /api/v1/projects/{key}/results",
        {
          attestation: {
            subject: [
              {
                name: `git+https://github.com/${running().repository}`,
                digest: { gitCommit: checkout.sha },
              },
            ],
            predicate: {
              project: running().project,
              check: PROBE,
              verdict: "pass",
              job: JOB,
              leg: "",
            },
          },
        },
        201
      );
      const { seen, server } = answeringDispatch(false, JSON.stringify(stored));
      try {
        const reported = await lastStep(checkout, jobOf(checkout, 953), "go-test-all-pass.jsonl", {
          dispatchUrl: `http://127.0.0.1:${server.port}`,
        });
        expect({ ...stepAnswer(reported), posts: seen.posts }).toEqual({
          code: 1,
          lines: [
            {
              check: PROBE,
              outcome: "pass",
              exit: 1,
              result_id: "",
              why: "the write went out and no answer said whether Dispatch stored it (HTTP_201): a second run of the step is safe, since Dispatch keeps each result",
            },
          ],
          counted: "0 results written, 1 calls failed",
          posts: 1,
        });
      } finally {
        server.stop(true);
      }
      expect(await running().results(checkout.sha)).toEqual([]);
    }, 120_000);

    const gatedStep = gatedStepOf({
      work,
      SPEC_FOUR,
      FOUR,
      GATED_CLI,
      running,
      checkoutOf,
      jobOf,
      lastStep,
      described,
      stepAnswer,
    });

    // Task 2.3, row (b): a write after the run's result grant ended. The step's first write is
    // stored; the row then ends the grant in the brokers' database, as its 15 minutes ending
    // would, and lets the step go on. The broker that takes each later CONNECT refuses it 407
    // GRANT_NOT_LIVE, nothing goes on to Dispatch, and ci-report prints the refusal on each of
    // those checks' lines, naming the grant's end, and exits 1.
    test(
      "a write after the run's result grant ended is refused at the proxy, and the step prints that refusal on its check's line",
      async () => {
        useRowGuard(GATED_ROW_GUARD_MS);
        const gated = await gatedStep("grant-ends", 961, true);
        const at = (check: string): string =>
          `${check} pass job ${JOB} leg - attempt 1 at ${gated.sha}`;
        expect({
          ...gated,
          refusals: gated.refusals.map(({ status, code, method, caller_class, host }) => ({
            status,
            code,
            method,
            caller_class,
            host,
          })),
        }).toEqual({
          sha: gated.sha,
          firstExit: "0",
          storedFirst: [at(FOUR[0])],
          grantsEnded: 1,
          code: 1,
          lines: [
            `${FOUR[0]} pass exit 0`,
            `${FOUR[1]} pass exit 1`,
            `${FOUR[2]} pass exit 1`,
            `${FOUR[3]} pass exit 1`,
          ],
          grantEnd: [false, true, true, true],
          airlockWords: [false, true, true, true],
          counted: "1 results written, 3 calls failed",
          exits: ["0", "1", "1", "1"],
          refusals: [1, 2, 3].map(() => ({
            status: 407,
            code: "GRANT_NOT_LIVE",
            method: "CONNECT",
            caller_class: "airlock",
            host: DISPATCH_HOST,
          })),
          posts: 0,
          stored: [at(FOUR[0])],
        });
      },
      GATED_ROW_GUARD_MS
    );

    // Row (b)'s control: the same gated step, and no grant ended. Each write is stored, no broker
    // refuses a CONNECT, and the step exits 0: what row (b) reads of the refusals and of the
    // stored rows comes from the grant's end, and not from the gate or the release.
    test(
      "the same gated step with its grant live writes each of its four results",
      async () => {
        useRowGuard(GATED_ROW_GUARD_MS);
        const gated = await gatedStep("grant-live", 962, false);
        const at = (check: string): string =>
          `${check} pass job ${JOB} leg - attempt 1 at ${gated.sha}`;
        expect(gated).toEqual({
          sha: gated.sha,
          firstExit: "0",
          storedFirst: [at(FOUR[0])],
          grantsEnded: 0,
          code: 0,
          lines: FOUR.map((check) => `${check} pass exit 0`),
          grantEnd: [false, false, false, false],
          airlockWords: [false, false, false, false],
          counted: "4 results written, 0 calls failed",
          exits: ["0", "0", "0", "0"],
          refusals: [],
          posts: 3,
          stored: FOUR.map(at),
        });
      },
      GATED_ROW_GUARD_MS
    );
  }
);
