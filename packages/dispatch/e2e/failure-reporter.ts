import { appendFileSync, readFileSync, writeSync } from "node:fs";
import { join } from "node:path";
import type { FullResult, Reporter, TestCase, TestResult } from "@playwright/test/reporter";

import { recordError, recordRow } from "./run-outcome";

const ledgerTargets = [
  "//packages/dispatch:e2e_multiprocess_dashboard_5",
  "//packages/dispatch:e2e_multiprocess_two_builds_3",
  "//packages/dispatch:e2e_cross_build_previous",
];

const ledgerOn = ledgerTargets.some((target) => process.env.TEST_TARGET?.endsWith(target));

function ledger(event: string, details: Record<string, unknown> = {}): void {
  if (!ledgerOn) return;
  try {
    const line = JSON.stringify({
      up: readFileSync("/proc/uptime", "utf8").split(" ")[0],
      wall: (Date.now() / 1000).toFixed(3),
      pid: process.pid,
      phase: "playwright",
      event,
      ...details,
    });
    writeSync(2, `timeout-ledger ${line}\n`);
    const outputs = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
    if (outputs) appendFileSync(join(outputs, "timeout-ledger.jsonl"), `${line}\n`);
  } catch {}
}

function rowOf(test: TestCase): string {
  return `${test.location.file.split("/e2e/").at(-1)}:${test.location.line} ${test.title}`;
}

export default class FailureReporter implements Reporter {
  onBegin(): void {
    ledger("begin");
  }

  onError(): void {
    recordError();
  }

  onTestBegin(test: TestCase, result: TestResult): void {
    ledger("row-begin", { retry: result.retry, row: rowOf(test), worker: result.workerIndex });
  }

  onTestEnd(test: TestCase, result: TestResult): void {
    recordRow(test.outcome() === "unexpected" || result.status === "interrupted");
    ledger("row-end", { durationMs: result.duration, row: rowOf(test), status: result.status });
  }

  onEnd(result: FullResult): void {
    ledger("end", { status: result.status });
  }
}
