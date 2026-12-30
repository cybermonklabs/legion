import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { cpSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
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
  type LogMark,
  type StoredResult,
  startCIResultsStack,
  useCIResultsStackDirectory,
  WORKFLOW,
} from "../../test/ci-results-stack";
import { dispatchEntry } from "../../test/dispatch-entry";
import { dispatchStackEnabled } from "../../test/dispatch-stack";
import { checkoutBinaries } from "../../test/envoy-stack";
import { gatedStepOf } from "../../test/gated-step";
import { routeAnswer } from "../../test/route-answers";
import { probeStatesOf } from "../../test/spec-check-scenario";

const { PATH: SHELL_PATH = "" } = process.env;

const FIXTURES = join(import.meta.dir, "..", "..", "test", "fixtures", "ci-report");
const SPEC = join(FIXTURES, "spec");
const SPEC_WITHOUT_SECOND = join(FIXTURES, "spec-without-the-second-check");
const SPEC_FOUR = join(FIXTURES, "spec-four-checks");
const FOUR = ["probe-a-passes", "probe-b-passes", "probe-c-passes", "probe-d-passes"] as const;
const GATED_ROW_GUARD_MS = 180_000;

const REF = "refs/heads/topic/fixture-job";
const JOB = "go-checks";
const PROBE = "probe-passes";
const SECOND = "second-probe-passes";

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

const stackDirectory = useCIResultsStackDirectory();
const work = temporaryDirectory("ci-report-live");

describe.skipIf(!dispatchStackEnabled)(
  "the last step of a CI job writes one result for each check whose test ran",
  () => {
    let stack: CIResultsStack | undefined;
    let ciReport = "";
    let specCheck = "";
    const cliState = join(work, "cli-state");
    let maskResult:
      | ((request: Request, forward: () => Promise<Response>) => Promise<Response>)
      | undefined;

    function running(): CIResultsStack {
      if (stack === undefined) throw new Error("the CI results stack did not start");
      return stack;
    }

    function checkoutOf(name: string, spec: string, workflow?: string): Checkout {
      const dir = join(work, "checkouts", name);
      const sha = commitSpec(work, dir, spec, name);
      running().setFiles(sha, join(dir, ".dispatch", "spec"));
      if (workflow !== undefined) {
        running().github.setFile(running().repository, sha, WORKFLOW, workflow);
      }
      return { dir, sha };
    }

    function jobOf(
      checkout: Checkout,
      checkRunId: number,
      overrides: Partial<JobRun> = {}
    ): JobRun {
      return { sha: checkout.sha, ref: REF, job: JOB, runAttempt: 1, checkRunId, ...overrides };
    }

    function legOf(
      checkout: Checkout,
      checkRunId: number,
      leg: string,
      overrides: Partial<JobRun> = {}
    ): JobRun {
      return jobOf(checkout, checkRunId, { job: `${JOB} (${leg})`, ...overrides });
    }

    interface StepOptions {
      readonly job?: string;
      readonly dispatchCli?: string;
      readonly dispatchUrl?: string;
      readonly env?: Readonly<Record<string, string>>;
    }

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

    async function writeItself(
      run: JobRun,
      check: string
    ): Promise<{ code: number; printed: string; stdout: string }> {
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
            ...bunCacheOff,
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
      return { code, printed: `${stderr}${stdout}`, stdout };
    }

    async function resultStatusesSince(mark: LogMark): Promise<unknown[]> {
      const stack = running();
      await stack.accessWritten();
      const resultsPath = `/api/v1/projects/${stack.project}/results`;
      return stack
        .linesSince(mark)
        .access.filter((line) => line.method === "POST" && line.path === resultsPath)
        .map((line) => line.status);
    }

    function resultReadBack(commit: string, check: string): string {
      return `dispatch api --path "/api/v1/projects/${running().project}/results?commit=${commit}&check=${check}"`;
    }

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
      useRowGuard(600_000);
      mkdirSync(cliState, { recursive: true });
      const bin = await checkoutBinaries({
        bin: join(work, "bin"),
        packages: ["./cmd/ci-report", "./cmd/spec-check"],
        stack: "fixture CI job",
        binaries: "./cmd/ci-report and ./cmd/spec-check",
      });
      ciReport = join(bin, "ci-report");
      specCheck = join(bin, "spec-check");
      stack = await startCIResultsStack({
        work: stackDirectory,
        resultsGateway(request, origin) {
          const url = new URL(request.url);
          const headers = new Headers(request.headers);
          headers.set("Accept-Encoding", "identity");
          const forward = () =>
            fetch(new URL(url.pathname + url.search, origin), {
              method: request.method,
              headers,
              body: request.body,
              redirect: "manual",
            });
          if (
            maskResult === undefined ||
            request.method !== "POST" ||
            url.pathname !== `/api/v1/projects/${running().project}/results`
          ) {
            return forward();
          }
          return maskResult(request, forward);
        },
      });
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
      const written = await writeItself(run, SECOND);
      expect({ code: written.code, named: written.printed.includes("CHECK_NOT_IN_FILES") }).toEqual(
        { code: 1, named: true }
      );
      expect(described(await running().results(checkout.sha))).toEqual([
        `${PROBE} pass job ${JOB} leg - attempt 1 at ${checkout.sha}`,
      ]);
    }, 120_000);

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

    test("files at the commit that the graph logic refuses get no call and no result, and the step names the first problem that Dispatch names", async () => {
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
      const mark = await running().logMark();
      const reported = await lastStep(checkout, run, "go-test-all-pass.jsonl");
      const problems = reported.stderr
        .split("\n")
        .filter((line) => line.includes("/.dispatch/spec/"))
        .map((line) => line.slice(line.indexOf(".dispatch/spec/")));
      expect(await resultStatusesSince(mark)).toEqual([]);
      const written = await writeItself(run, PROBE);
      const reply = JSON.parse(written.stdout) as {
        status?: number;
        write_outcome_unknown?: string;
        detail?: string;
        read_back?: string;
      };

      expect({
        step: { code: reported.code, lines: outcomes(reported), first: problems[0] },
        dispatch: {
          code: written.code,
          status: reply.status,
          codeName: reply.write_outcome_unknown,
          first: reply.detail?.split(" The first: ")[1],
          readBack: reply.read_back,
        },
      }).toEqual({
        step: { code: 2, lines: [], first },
        dispatch: {
          code: 1,
          status: 409,
          codeName: "SPEC_FILES_REFUSED",
          first,
          readBack: resultReadBack(checkout.sha, PROBE),
        },
      });
      expect(await resultStatusesSince(mark)).toEqual([409]);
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
      const own = await lastStep(
        checkout,
        jobOf(checkout, 502, { job: "lint" }),
        "go-test-all-pass.jsonl",
        { job: "lint" }
      );
      expect({ code: own.code, lines: own.lines }).toEqual({ code: 0, lines: [] });
      const mark = await running().logMark();
      const posing = await lastStep(
        checkout,
        jobOf(checkout, 503, { job: "lint" }),
        "go-test-all-pass.jsonl"
      );
      expect({
        code: posing.code,
        lines: outcomes(posing),
        refused: posing.lines.map(({ check, result_id, why }) => ({
          statusAndCode: why.includes("HTTP 409. CHECK_NOT_THIS_JOBS."),
          usefulDetail: why.includes("submitted check belongs to a different job"),
          readBack: why.endsWith(resultReadBack(checkout.sha, check)),
          receipt: result_id ?? "",
        })),
      }).toEqual({
        code: 1,
        lines: [`${PROBE} pass exit 1`, `${SECOND} pass exit 1`],
        refused: [
          { statusAndCode: true, usefulDetail: true, readBack: true, receipt: "" },
          { statusAndCode: true, usefulDetail: true, readBack: true, receipt: "" },
        ],
      });
      expect(await resultStatusesSince(mark)).toEqual([409, 409]);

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
      specCheck: () => specCheck,
      SPEC_WITHOUT_SECOND,
      JOB,
      PROBE,
      running,
    });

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

    test("a checkout whose HEAD moved after the job's commit writes no result for either commit, and each write is refused", async () => {
      const checkout = checkoutOf("moved-head", SPEC);
      const run = jobOf(checkout, 901);
      git(work, checkout.dir, "commit", "--allow-empty", "-q", "-m", "the checkout moves");
      const moved = git(work, checkout.dir, "rev-parse", "HEAD").trim();
      expect(moved).not.toBe(checkout.sha);
      const mark = await running().logMark();

      const reported = await lastStep(checkout, run, "go-test-all-pass.jsonl");

      expect({
        code: reported.code,
        lines: outcomes(reported),
        refused: reported.lines.map(({ check, result_id, why }) => ({
          statusAndCode: why.includes("HTTP 403. COMMIT_NOT_THE_RUNS."),
          usefulDetail: why.includes("submitted commit differs from the commit the job tested"),
          readBack: why.endsWith(resultReadBack(moved, check)),
          receipt: result_id ?? "",
        })),
      }).toEqual({
        code: 1,
        lines: [`${PROBE} pass exit 1`, `${SECOND} pass exit 1`],
        refused: [
          { statusAndCode: true, usefulDetail: true, readBack: true, receipt: "" },
          { statusAndCode: true, usefulDetail: true, readBack: true, receipt: "" },
        ],
      });
      expect(await resultStatusesSince(mark)).toEqual([403, 403]);
      expect({
        tested: await running().results(checkout.sha),
        moved: await running().results(moved),
      }).toEqual({
        tested: [],
        moved: [],
      });
    }, 120_000);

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

    for (const committed of [false, true]) {
      test(`ci-report gives read-back for an invalid 201 with ${committed ? "one" : "zero"} stored results`, async () => {
        const checkout = checkoutOf(`terminal-answer-${committed}`, SPEC_WITHOUT_SECOND);
        const attempts: { path: string; key: string | null; body: string; status: number }[] = [];
        let storedId = "";
        maskResult = async (request, forward) => {
          const body = await request.clone().text();
          const path = new URL(request.url).pathname;
          const key = request.headers.get("Idempotency-Key");
          let status = 0;
          if (committed) {
            const accepted = await forward();
            status = accepted.status;
            expect(status).toBe(201);
            const originReceipt = (await accepted.json()) as StoredResult;
            const independentlyRead = await running().results(checkout.sha);
            expect(independentlyRead.map(({ id }) => id)).toEqual([originReceipt.id]);
            storedId = originReceipt.id;
          }
          attempts.push({ path, key, body, status });
          const headers = new Headers();
          if (key !== null) headers.set("Idempotency-Key", key);
          return Response.json({}, { status: 201, headers });
        };
        try {
          const reported = await lastStep(
            checkout,
            jobOf(checkout, committed ? 957 : 956),
            "go-test-all-pass.jsonl",
            { dispatchCli: `${process.execPath} ${dispatchEntry()}` }
          );
          const rows = await running().results(checkout.sha);
          expect(rows.map(({ id }) => id)).toEqual(committed ? [storedId] : []);
          expect(attempts).toEqual([
            {
              path: `/api/v1/projects/${running().project}/results`,
              key: expect.stringMatching(/^[0-9a-f-]{36}$/),
              body: expect.any(String),
              status: committed ? 201 : 0,
            },
          ]);
          expect(JSON.parse(attempts[0]?.body ?? "{}")).toMatchObject({
            commit: checkout.sha,
            check: PROBE,
          });
          const answer = stepAnswer(reported);
          expect(answer).toMatchObject({
            code: 1,
            counted: "0 results written, 1 calls failed",
            lines: [{ check: PROBE, exit: 1, result_id: "" }],
          });
          const why = answer.lines[0]?.why ?? "";
          expect(why).toContain("201");
          expect(why).toContain("ANSWER_INVALID");
          expect(why).toContain(
            `dispatch api --path "/api/v1/projects/${running().project}/results?commit=${checkout.sha}&check=${PROBE}"`
          );
          expect(why).not.toContain("the result was stored");
        } finally {
          maskResult = undefined;
        }
      }, 120_000);
    }

    test("an echoed 201 with no result gives read-back after one send", async () => {
      const checkout = checkoutOf("answer-lost", SPEC_WITHOUT_SECOND);
      const { seen, server } = answeringDispatch(true);
      try {
        const reported = await lastStep(checkout, jobOf(checkout, 951), "go-test-all-pass.jsonl", {
          dispatchUrl: `http://127.0.0.1:${server.port}`,
        });
        const answer = stepAnswer(reported);
        expect({ ...answer, posts: seen.posts }).toMatchObject({
          code: 1,
          lines: [{ check: PROBE, outcome: "pass", exit: 1, result_id: "" }],
          counted: "0 results written, 1 calls failed",
          posts: 1,
        });
        const why = answer.lines[0]?.why ?? "";
        expect(why).toContain("201");
        expect(why).toContain("ANSWER_INVALID");
        expect(why).toContain(
          `dispatch api --path "/api/v1/projects/${running().project}/results?commit=${checkout.sha}&check=${PROBE}"`
        );
        expect(seen.keys[0]).toMatch(/^\S+$/);
      } finally {
        server.stop(true);
      }
      expect(await running().results(checkout.sha)).toEqual([]);
    }, 120_000);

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
              why.includes("Dispatch may have stored the result.") &&
              why.includes("201. ANSWER_INVALID") &&
              why.includes(
                `dispatch api --path "/api/v1/projects/${running().project}/results?commit=${checkout.sha}&check=${PROBE}"`
              ),
            why,
          })),
          counted: answer.counted,
          posts: seen.posts,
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
          posts: 1,
        });
      } finally {
        server.stop(true);
      }
      expect(await running().results(checkout.sha)).toEqual([]);
    }, 120_000);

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
        const answer = stepAnswer(reported);
        expect({ ...answer, posts: seen.posts }).toEqual({
          code: 1,
          lines: [
            {
              check: PROBE,
              outcome: "pass",
              exit: 1,
              result_id: "",
              why: expect.stringContaining(
                `dispatch api --path "/api/v1/projects/${running().project}/results?commit=${checkout.sha}&check=${PROBE}"`
              ),
            },
          ],
          counted: "0 results written, 1 calls failed",
          posts: 1,
        });
        expect(answer.lines[0]?.why).toContain("201. ANSWER_INVALID");
      } finally {
        server.stop(true);
      }
      expect(await running().results(checkout.sha)).toEqual([]);
    }, 120_000);

    const gatedStep = gatedStepOf({
      work,
      SPEC_FOUR,
      FOUR,
      running,
      checkoutOf,
      jobOf,
      lastStep,
      described,
      stepAnswer,
    });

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
