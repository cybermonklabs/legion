import type { DataMessagePartComponent } from "@assistant-ui/react";
import { SHELL_COMMAND_REPORT_SEPARATOR } from "@legion/contracts/agent-stream";
import { type ReactNode, useMemo } from "react";

import { TerminalBlock } from "./terminal-block";

/** The name of the data part a person's `!command` report becomes in their row
 *  (`AgentRuntimeThread`'s `shellContent`). */
export const SHELL_OUTPUT_PART = "shell-output";

/** A completed report as `completedShellOutput` reads it: everything after the person's line and
 *  the separator, the fenced output and the sentences after it. */
export interface ShellOutputData {
  readonly report: string;
}

export function shellOutputPart(report: string) {
  return {
    data: { report } satisfies ShellOutputData,
    name: SHELL_OUTPUT_PART,
    type: "data" as const,
  };
}

/** The report a row's part holds where it is a `shellOutputPart`. */
export function shellReportOf(part: {
  readonly type: string;
  readonly name?: string;
  readonly data?: unknown;
}): string | undefined {
  if (part.type !== "data" || part.name !== SHELL_OUTPUT_PART) return undefined;
  const { data } = part;
  if (typeof data !== "object" || data === null || !("report" in data)) return undefined;
  return typeof data.report === "string" ? data.report : undefined;
}

const FENCE = /^(`{3,})\n/u;

/** A completed report's output, the text inside its fence where it has one, and the sentences
 *  after it (`SHELL_COMMAND_REPORT_TEXT`), each a note. The writer picks a fence longer than any
 *  run of backticks in the output, so the fence's first return on a line of its own closes it. */
export function readShellReport(report: string): {
  readonly output?: string;
  readonly notes: readonly string[];
} {
  const fence = FENCE.exec(report)?.[1];
  let output: string | undefined;
  let tail = report;
  if (fence !== undefined) {
    const close = report.indexOf(`\n${fence}`, fence.length);
    if (close === -1) return { notes: [], output: report };
    output = report.slice(fence.length + 1, close);
    tail = report.slice(close + 1 + fence.length);
  }
  const notes = tail.split(SHELL_COMMAND_REPORT_SEPARATOR).filter((note) => note !== "");
  return output === undefined ? { notes } : { notes, output };
}

/** A person's `!command` output, in the row that holds their line: what it printed, and how it
 *  ended in the session's own words. */
export const ShellOutputPart: DataMessagePartComponent<ShellOutputData> = ({ data }): ReactNode => {
  const { notes, output } = useMemo(() => readShellReport(data.report), [data.report]);
  return (
    <div className="mt-2">
      <TerminalBlock done notes={notes} output={output} />
    </div>
  );
};
