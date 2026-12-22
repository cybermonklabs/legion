/** Evidence attached by each task-form row, including all independently collected failures. */
import { type TestInfo, test } from "../test";
import type { Entry } from "./readings";
export interface RowRecord {
  check: "c-task-form";
  fixture: string;
  markdown: string;
  job: string | null;
  commit: string | null;
  control: string;
  reads: Record<string, unknown>;
  bodies: Record<string, unknown>;
  published_writes: Record<string, unknown>;
  failures: Record<string, string>;
}

export function recordFor(entry: Entry): RowRecord {
  return {
    bodies: {},
    check: "c-task-form",
    commit: process.env.DISPATCH_TASK_FORM_COMMIT ?? process.env.GITHUB_SHA ?? null,
    control: process.env.DISPATCH_TASK_FORM_CONTROL ?? "head",
    failures: {},
    fixture: entry.name,
    job: process.env.DISPATCH_TASK_FORM_JOB ?? null,
    markdown: entry.markdown,
    published_writes: {},
    reads: {},
  };
}

export async function attach(info: TestInfo, record: RowRecord): Promise<void> {
  await info.attach("c-task-form", {
    body: JSON.stringify(record, null, 2),
    contentType: "application/json",
  });
}

/** Finish independent reads after a failure so a mutant records every path it changes.
 *  The row fails on the collected errors; none is converted to a passing result. */
export async function checked(
  record: RowRecord,
  name: string,
  run: () => Promise<void>
): Promise<void> {
  try {
    await test.step(name, run);
  } catch (error) {
    record.failures[name] = error instanceof Error ? error.message : String(error);
  }
}
