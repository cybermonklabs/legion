import type { DataMessagePartComponent } from "@assistant-ui/react";
import {
  readShellCommandReport,
  type ShellCommandReport,
  shellCommandFrom,
} from "@legion/contracts/agent-stream";
import type { ReactNode } from "react";

import { borderDefault, canvasText } from "../../theme/shell-classes";
import { TerminalBlock } from "./assistant-ui/terminal-block";
import type { KeyedMessage } from "./dispatch-marks";

export const SHELL_OUTPUT_PART = "shell-output";

interface ShellOutputData extends ShellCommandReport {
  readonly command: string;
  readonly report: string;
}

type Part = Exclude<KeyedMessage["content"], string>[number];

interface ShellOutput {
  readonly data: ShellOutputData;
  readonly name: typeof SHELL_OUTPUT_PART;
  readonly type: "data";
}

function isShellOutput(part: Part): part is Part & ShellOutput {
  return part.type === "data" && part.name === SHELL_OUTPUT_PART;
}

function outputPart(command: string, report: string): Part {
  const read = readShellCommandReport(report);
  if (read === undefined) return { text: report, type: "text" };
  const output: ShellOutput = {
    data: { ...read, command, report },
    name: SHELL_OUTPUT_PART,
    type: "data",
  };
  return output;
}

function samePart(before: Part, part: Part): boolean {
  if (before.type === "text" && part.type === "text") return before.text === part.text;
  return (
    isShellOutput(before) &&
    isShellOutput(part) &&
    before.data.report === part.data.report &&
    before.data.command === part.data.command
  );
}

export function shellCommandContent(
  body: string,
  reports: Iterable<string>,
  previous: KeyedMessage["content"] | undefined
): KeyedMessage["content"] {
  const command = shellCommandFrom(body) ?? body;
  const content: Part[] = [{ text: body, type: "text" }];
  for (const report of reports) content.push(outputPart(command, report));
  if (previous === undefined || typeof previous === "string") return content;
  let unchanged = previous.length === content.length;
  for (const [index, part] of content.entries()) {
    const before = previous[index];
    if (before !== undefined && samePart(before, part)) content[index] = before;
    else unchanged = false;
  }
  return unchanged ? previous : content;
}

export const ShellOutputPart: DataMessagePartComponent<ShellOutputData> = ({ data }): ReactNode => (
  <div className={`mt-2 rounded-lg border px-3 py-2 ${canvasText} ${borderDefault}`}>
    <TerminalBlock
      command={data.command}
      exitCode={data.exitCode}
      notes={data.notes}
      output={data.output ?? ""}
    />
  </div>
);
