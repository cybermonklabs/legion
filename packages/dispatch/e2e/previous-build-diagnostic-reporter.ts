import type { FullConfig, FullResult, Reporter, Suite, TestCase, TestResult, TestStep } from "@playwright/test/reporter";
import { listsRows } from "./playwright-argv";
import { previousBuildRecord } from "./previous-build-diagnostic";

export default class PreviousBuildDiagnosticReporter implements Reporter {
  printsToStdio(): boolean {
    return false;
  }

  onBegin(config: FullConfig, suite: Suite): void {
    previousBuildRecord("discovery.end", {
      list: listsRows(process.argv),
      workers: config.workers,
      shard: config.shard,
      rows: suite.allTests().map((row) => ({
        id: row.id,
        titlePath: row.titlePath(),
        location: row.location,
        expectedStatus: row.expectedStatus,
        annotations: row.annotations,
      })),
    });
  }

  onTestBegin(row: TestCase, result: TestResult): void {
    previousBuildRecord("row.begin", { id: row.id, titlePath: row.titlePath(), retry: result.retry, workerIndex: result.workerIndex });
  }

  onStepBegin(row: TestCase, _result: TestResult, step: TestStep): void {
    previousBuildRecord("step.begin", { row: row.id, category: step.category, titlePath: step.titlePath(), location: step.location });
  }

  onStepEnd(row: TestCase, _result: TestResult, step: TestStep): void {
    previousBuildRecord("step.end", { row: row.id, category: step.category, titlePath: step.titlePath(), durationMs: step.duration, error: step.error });
  }

  onTestEnd(row: TestCase, result: TestResult): void {
    previousBuildRecord("row.end", { id: row.id, titlePath: row.titlePath(), status: result.status, durationMs: result.duration, annotations: row.annotations, errors: result.errors });
  }

  onError(error: unknown): void {
    previousBuildRecord("runner.error", { error });
  }

  onEnd(result: FullResult): void {
    previousBuildRecord("runner.end", { status: result.status, durationMs: result.duration });
  }
}
