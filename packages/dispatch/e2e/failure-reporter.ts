import type { Reporter, TestCase, TestResult } from "@playwright/test/reporter";

import { recordError, recordRow } from "./run-outcome";

const caseTiming = "legion.case-timing";

export default class FailureReporter implements Reporter {
  private readonly timings = new WeakMap<
    TestCase,
    { retry: number; timeout: number; duration: number }[]
  >();

  onError(): void {
    recordError();
  }

  onTestEnd(test: TestCase, result: TestResult): void {
    recordRow(test.outcome() === "unexpected" || result.status === "interrupted");
    if (!process.env.XML_OUTPUT_FILE || (result.status === "skipped" && result.duration <= 0))
      return;
    const timings = this.timings.get(test) ?? [];
    timings.push({ retry: result.retry, timeout: test.timeout, duration: result.duration });
    this.timings.set(test, timings);
    const previous = test.annotations.findIndex((annotation) => annotation.type === caseTiming);
    if (previous >= 0) test.annotations.splice(previous, 1);
    test.annotations.push({ type: caseTiming, description: JSON.stringify(timings) });
  }
}
