import { basename } from "node:path";
import type { FullResult, Reporter, TestCase, TestResult } from "@playwright/test/reporter";

import { recordError, recordRow } from "./run-outcome";

const caseTiming = "legion.case-timing";

export default class FailureReporter implements Reporter {
  private timingSkipped = false;
  private timingRan = false;
  private readonly timings = new WeakMap<
    TestCase,
    { retry: number; timeout: number; duration: number }[]
  >();

  onError(): void {
    recordError();
  }

  onTestEnd(test: TestCase, result: TestResult): void {
    recordRow(test.outcome() === "unexpected" || result.status === "interrupted");
    if (basename(test.location.file) === "outliner-timing.multiprocess.e2e.ts") {
      if (result.status === "skipped") this.timingSkipped = true;
      else this.timingRan = true;
    }
    if (!process.env.XML_OUTPUT_FILE || (result.status === "skipped" && result.duration <= 0))
      return;
    const timings = this.timings.get(test) ?? [];
    timings.push({ retry: result.retry, timeout: test.timeout, duration: result.duration });
    this.timings.set(test, timings);
    const previous = test.annotations.findIndex((annotation) => annotation.type === caseTiming);
    if (previous >= 0) test.annotations.splice(previous, 1);
    test.annotations.push({ type: caseTiming, description: JSON.stringify(timings) });
  }

  async onEnd(result: FullResult): Promise<{ status: "failed" } | undefined> {
    if (result.status !== "passed" || !this.timingSkipped || this.timingRan) return undefined;
    process.stderr.write("UNKNOWN: all outline timing cases were skipped.\n");
    return { status: "failed" };
  }
}
