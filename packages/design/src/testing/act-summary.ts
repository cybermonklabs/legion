import { expect } from "bun:test";

/** What a fixture's child left: its exit code and all it wrote to stderr. */
export interface ChildRun {
  exitCode: number;
  output: string;
}

/** The counts a child's summary prints, as the text it prints them in. */
export interface SummaryCounts {
  fail: string;
  pass: string;
}
/** Expects the child to have exited 1 with these counts, and prints all it wrote when not. */
export function expectFailedSummary(run: ChildRun, counts: SummaryCounts): void {
  const summary = {
    exitCode: run.exitCode,
    fail: /^ *(\d+) fail$/m.exec(run.output)?.[1],
    pass: /^ *(\d+) pass$/m.exec(run.output)?.[1],
  };
  expect(summary, `the child exited ${run.exitCode} and wrote:\n${run.output}`).toEqual({
    exitCode: 1,
    ...counts,
  });
}

/** A row's name in its `(fail)` line, without the time Bun prints after it. */
const FAILED_ROW = /^\(fail\) (.+?)(?: \[[^\]]*\])?$/;

/**
 * Each failed row's report by the row's name: the lines from the last one starting `error: ` above
 * the row's `(fail)` line down to that line. The rows are read by name, since the run may order
 * them at random. A line starting `error: ` restarts the report and a `(fail)` line ends it, after
 * which nothing is kept until the next `error: ` line, so one row cannot be read with another's
 * message; the `(pass)` line Bun prints for a passing row when AGENT and CLAUDECODE are unset needs
 * no reset of its own, since every report restarts at its own `error: ` line. A line must start
 * with `error: `: in CI Bun also prints a `::error ...` line whose title holds `error: ` too,
 * between the message and the `(fail)` line.
 */
export function failedRows(output: string): Map<string, string> {
  const reports = new Map<string, string>();
  let report: string[] = [];
  for (const line of output.split("\n")) {
    if (line.startsWith("error: ")) report = [line];
    else if (report.length > 0) report.push(line);
    const failed = FAILED_ROW.exec(line);
    if (failed !== null) {
      reports.set(failed[1], report.join("\n"));
      report = [];
    }
  }
  return reports;
}
