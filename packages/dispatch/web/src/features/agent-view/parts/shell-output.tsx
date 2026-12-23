import type { DataMessagePartComponent } from "@assistant-ui/react";
import type { ShellCommandReport } from "@legion/contracts";
import { shellCommandFrom } from "@legion/contracts/shell-command-report";
import type { ReactNode } from "react";

import { heldLines } from "../reasoning-body";
import { HELD_TEXT, type Held, XS_LINE_PX } from "../turn-frames";
import { TerminalBlock, terminalWords } from "./terminal-block";

/** The name of the data part a person's `!command` report becomes in their row
 *  (`AgentRuntimeThread`'s `shellContent`). */
export const SHELL_OUTPUT_PART = "shell-output";

/** A completed report as `readShellCommandReport` reads it, and the command the person's own line
 *  ran (`shellCommandFrom`). */
export interface ShellOutputData extends ShellCommandReport {
  readonly command: string | undefined;
}

/** The part for `report`, the report of the person's `!` line `line`. */
export function shellOutputPart(report: ShellCommandReport, line: string) {
  return {
    data: { ...report, command: shellCommandFrom(line) } satisfies ShellOutputData,
    name: SHELL_OUTPUT_PART,
    type: "data" as const,
  };
}

/** The report a row's part holds where it is a `shellOutputPart`, as the session wrote it. */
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

/** The gap above a person's `!command` output, and the px it takes. */
export const SHELL_OUTPUT_GAP = { className: "mt-2", down: 8 } as const;

/** A person's `!command` output, in the row that holds their line: the command at its prompt,
 *  what it printed, its exit code, and how else it ended in the session's own words. */
export const ShellOutputPart: DataMessagePartComponent<ShellOutputData> = ({ data }): ReactNode => (
  <div className={SHELL_OUTPUT_GAP.className}>
    <TerminalBlock
      command={data.command}
      done
      exitCode={data.exitCode}
      notes={data.notes}
      output={data.output}
    />
  </div>
);

/** A person's `!command` output in its turn's held form: the words its block shows
 *  (`terminalWords`) as plain text, in a column `width` px wide. */
export function heldShellOutput(data: ShellOutputData, width: number | null): Held {
  const words = terminalWords({
    command: data.command,
    done: true,
    exitCode: data.exitCode,
    notes: data.notes,
    output: data.output,
  });
  return {
    height: SHELL_OUTPUT_GAP.down + heldLines(words, width) * XS_LINE_PX,
    node: (
      <pre className={`${SHELL_OUTPUT_GAP.className} font-mono text-xs ${HELD_TEXT}`}>
        {/* The command's words as plain text: the reading list's `agent-turn-held`. */}
        {words}
      </pre>
    ),
  };
}
