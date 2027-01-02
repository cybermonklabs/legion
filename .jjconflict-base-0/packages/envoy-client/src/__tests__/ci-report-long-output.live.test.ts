import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { SPEC_CHECK_OBSERVED_CUT_NOTE } from "@legion/contracts";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { commitSpec, DISPATCH_CLI, outcomes, runStep } from "../../test/ci-report-step";
import {
  type CIResultsStack,
  startCIResultsStack,
  useCIResultsStackDirectory,
} from "../../test/ci-results-stack";
import { dispatchStackEnabled } from "../../test/dispatch-stack";
import { checkoutBinaries } from "../../test/envoy-stack";

const FIXTURES = join(import.meta.dir, "..", "..", "test", "fixtures", "ci-report-long-output");
const stackDirectory = useCIResultsStackDirectory();
const work = temporaryDirectory("ci-report-long-output");

function saysWhereItStarts(stored: string, firstLine: string, bodyChar: string): boolean {
  if (stored.startsWith(firstLine)) return true;
  const body = stored.indexOf(bodyChar.repeat(20));
  return body > 0 && stored.slice(0, body).includes(SPEC_CHECK_OBSERVED_CUT_NOTE);
}

describe.skipIf(!dispatchStackEnabled)("a long output of a test, as Dispatch keeps it", () => {
  let stack: CIResultsStack | undefined;
  let ciReport = "";
  const cliState = join(work, "cli-state");

  beforeAll(async () => {
    useRowGuard(600_000);
    mkdirSync(cliState, { recursive: true });
    const bin = await checkoutBinaries({
      bin: join(work, "bin"),
      packages: ["./cmd/ci-report"],
      stack: "long output of a test",
      binaries: "./cmd/ci-report",
    });
    ciReport = join(bin, "ci-report");
    stack = await startCIResultsStack({ work: stackDirectory });
  }, 600_000);
  afterAll(async () => {
    await stack?.stop();
  }, 60_000);

  test("the stored text of an output over 64 KiB starts at the output's start, or says that its start was cut", async () => {
    useRowGuard(180_000);
    if (stack === undefined) throw new Error("the CI results stack did not start");
    const dir = join(work, "checkout");
    const sha = commitSpec(work, dir, join(FIXTURES, "spec"), "long output");
    stack.setFiles(sha, join(dir, ".dispatch", "spec"));
    const reported = await runStep(stack, {
      ciReport,
      dir,
      run: {
        sha,
        ref: "refs/heads/topic/long-output",
        job: "go-checks",
        runAttempt: 1,
        checkRunId: 4201,
      },
      report: join(FIXTURES, "go-test-long-output.jsonl"),
      job: "go-checks",
      dispatchCli: DISPATCH_CLI,
      cliState,
    });
    expect({ code: reported.code, lines: outcomes(reported) }).toEqual({
      code: 0,
      lines: ["seventy-k-output fail exit 0", "three-k-output fail exit 0"],
    });

    const rows = await stack.results(sha);
    const kept = Object.fromEntries(
      rows.map(({ attestation: { predicate } }) => [predicate.check, predicate])
    );
    expect({
      verdicts: rows.map(({ attestation: { predicate } }) => predicate.verdict),
      "three-k-output": saysWhereItStarts(
        kept["three-k-output"]?.observed ?? "",
        "=== RUN   TestThreeK\nSTART-MARKER",
        "k"
      ),
      "seventy-k-output": saysWhereItStarts(
        kept["seventy-k-output"]?.observed ?? "",
        "=== RUN   TestSeventyK\nSTART-MARKER",
        "s"
      ),
    }).toEqual({ verdicts: ["fail", "fail"], "three-k-output": true, "seventy-k-output": true });
  }, 180_000);
});
