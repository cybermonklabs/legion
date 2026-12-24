import { appendFileSync, mkdirSync, writeFileSync } from "node:fs";
import { dirname, relative } from "node:path";
import { fileURLToPath } from "node:url";
import type { Reporter, TestCase, TestResult, TestStep } from "@playwright/test/reporter";

import { type MeasuredPart, measureFile } from "./measure";

export interface MeasureRecord {
  workerIndex: number;
  project: string;
  file: string;
  line: number;
  title: string;
  resetSqlMs: number;
  resetFakesMs: number;
  signInMs: number;
  firstPageLoadMs: number;
}

type MeasuredField = "resetSqlMs" | "resetFakesMs" | "signInMs";

const measuredFields: Record<MeasuredPart, MeasuredField> = {
  "reset-sql": "resetSqlMs",
  "reset-fakes": "resetFakesMs",
  "sign-in": "signInMs",
};

const fieldsByStepTitle: Record<string, MeasuredField | undefined> = Object.fromEntries(
  Object.entries(measuredFields).map(([part, field]) => [`measure:${part}`, field])
);

const packageRoot = fileURLToPath(new URL("..", import.meta.url));

const navigationStep = /^Navigate\b/;

function walkSteps(
  steps: readonly TestStep[],
  visit: (step: TestStep, measuredAbove: boolean) => void,
  measuredAbove = false
): void {
  for (const step of steps) {
    visit(step, measuredAbove);
    walkSteps(step.steps, visit, measuredAbove || fieldsByStepTitle[step.title] !== undefined);
  }
}

export default class MeasureReporter implements Reporter {
  onBegin(): void {
    mkdirSync(dirname(measureFile), { recursive: true });
    writeFileSync(measureFile, "");
  }

  onTestEnd(test: TestCase, result: TestResult): void {
    const record: MeasureRecord = {
      workerIndex: result.workerIndex,
      project: test.parent.project()?.name ?? "",
      file: relative(packageRoot, test.location.file),
      line: test.location.line,
      title: test.title,
      resetSqlMs: 0,
      resetFakesMs: 0,
      signInMs: 0,
      firstPageLoadMs: 0,
    };
    let firstNavigation: TestStep | undefined;
    walkSteps(result.steps, (step, measuredAbove) => {
      const field = fieldsByStepTitle[step.title];
      if (field !== undefined) record[field] += step.duration;
      if (step.category !== "pw:api" || !navigationStep.test(step.title)) return;
      if (measuredAbove) return;
      if (firstNavigation === undefined || step.startTime < firstNavigation.startTime) {
        firstNavigation = step;
      }
    });
    record.firstPageLoadMs = firstNavigation?.duration ?? 0;
    appendFileSync(measureFile, `${JSON.stringify(record)}\n`);
  }
}
