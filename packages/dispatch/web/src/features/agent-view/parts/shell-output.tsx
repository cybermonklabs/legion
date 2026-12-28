import type { DataMessagePartComponent } from "@assistant-ui/react";
import type { ShellCommandReport } from "@legion/contracts";
import { shellCommandFrom } from "@legion/contracts/shell-command-report";
import type { ReactNode } from "react";

import { HELD_TEXT, type Held, heldLines, XS_LINE_PX } from "../turn-frames";
import { TerminalBlock, terminalWords } from "./terminal-block";

export const SHELL_OUTPUT_PART = "shell-output";

export interface ShellOutputData extends ShellCommandReport {
  readonly command: string | undefined;
}

export function shellOutputPart(report: ShellCommandReport, line: string) {
  return {
    data: { ...report, command: shellCommandFrom(line) } satisfies ShellOutputData,
    name: SHELL_OUTPUT_PART,
    type: "data" as const,
  };
}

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

export const SHELL_OUTPUT_GAP = { className: "mt-2", down: 8 } as const;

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
    children: (
      <pre className={`${SHELL_OUTPUT_GAP.className} font-mono text-xs ${HELD_TEXT}`}>{words}</pre>
    ),
  };
}
