import { relative } from "node:path";
import type { Reporter, TestCase, TestResult, TestStep } from "@playwright/test/reporter";

import { recordError, recordRow } from "./run-outcome";

export default class FailureReporter implements Reporter {
  readonly #counts = new Map<TestResult, number>();
  readonly #sites = new Map<TestResult, Record<string, number>>();

  onError(): void {
    recordError();
  }

  onStepBegin(_test: TestCase, result: TestResult, step: TestStep): void {
    if (step.category !== "expect") return;
    for (let at = step.parent; at !== undefined; at = at.parent) if (at.category === "expect") return;
    this.#counts.set(result, (this.#counts.get(result) ?? 0) + 1);
    const sites = this.#sites.get(result) ?? {};
    const site =
      step.location === undefined
        ? "unknown"
        : `${relative(process.cwd(), step.location.file)}:${step.location.line}`;
    sites[site] = (sites[site] ?? 0) + 1;
    this.#sites.set(result, sites);
  }

  onTestEnd(test: TestCase, result: TestResult): void {
    process.stdout.write(
      `\nKEPT\t${JSON.stringify([
        test.titlePath()[1],
        relative(process.cwd(), test.location.file),
        test.titlePath().slice(3).join(" > "),
        result.status,
        this.#counts.get(result) ?? 0,
        this.#sites.get(result) ?? {},
      ])}\n`
    );
    recordRow(test.outcome() === "unexpected" || result.status === "interrupted");
  }
}
