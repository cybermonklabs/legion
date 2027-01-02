import { basename } from "node:path";
import type { FullResult, Reporter, TestCase, TestResult } from "@playwright/test/reporter";

import { recordError, recordRow } from "./run-outcome";

export default class FailureReporter implements Reporter {
  private timingSkipped = false;
  private timingRan = false;

  onError(): void {
    recordError();
  }

  onTestEnd(test: TestCase, result: TestResult): void {
    recordRow(test.outcome() === "unexpected" || result.status === "interrupted");
    if (basename(test.location.file) === "outliner-timing.multiprocess.e2e.ts") {
      if (result.status === "skipped") this.timingSkipped = true;
      else this.timingRan = true;
    }
  }

  async onEnd(result: FullResult): Promise<{ status: "failed" } | undefined> {
    if (result.status !== "passed" || !this.timingSkipped || this.timingRan) return undefined;
    process.stderr.write("UNKNOWN: all outline timing cases were skipped.\n");
    return { status: "failed" };
  }
}
