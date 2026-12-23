/*
 * The terminal-block element, copied from assistant-ui's `terminal-block.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/terminal-block.tsx
 * Its ANSI reader is kept whole. The block takes the whole output rather than lines revealed one
 * by one, its lines fold behind the shared fold control, its colours are Dispatch's theme tokens,
 * and the ink variant, the copy button, stderr and the running cursor, which Dispatch does not
 * draw, are dropped. It adds the notes under the output a person's `!command` report ends with.
 *
 * Under assistant-ui's MIT License (its `LICENSE` file):
 *
 * MIT License
 *
 * Copyright (c) 2026 AgentbaseAI Inc.
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in all
 * copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
 * IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
 * FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
 * AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
 * LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
 * OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
 * SOFTWARE.
 */

import { Fragment, type ReactNode, useId, useState } from "react";

import { DisclosureToggle } from "../../../components/DisclosureToggle";
import { inlineWarningText, successText } from "../../../theme/classes";
import {
  borderDefault,
  dangerText,
  linkText,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";

export type AnsiColor =
  | 30
  | 31
  | 32
  | 33
  | 34
  | 35
  | 36
  | 37
  | 90
  | 91
  | 92
  | 93
  | 94
  | 95
  | 96
  | 97;

export type AnsiSegment = {
  text: string;
  color?: AnsiColor | undefined;
  bold: boolean;
  dim: boolean;
};

const ANSI_COLORS = new Set<AnsiColor>([
  30, 31, 32, 33, 34, 35, 36, 37, 90, 91, 92, 93, 94, 95, 96, 97,
]);

const findCsiEnd = (line: string, start: number) => {
  for (let index = start; index < line.length; index += 1) {
    const code = line.charCodeAt(index);
    if (code >= 0x40 && code <= 0x7e) return index;
  }
  return line.length;
};

const findStringEnd = (line: string, start: number, bell: boolean) => {
  for (let index = start; index < line.length; index += 1) {
    if (bell && line[index] === "\u0007") return index + 1;
    if (line[index] === "\u001b" && line[index + 1] === "\\") {
      return index + 2;
    }
  }
  return line.length;
};

const applySgr = (value: string, state: Omit<AnsiSegment, "text">) => {
  const parts = value.split(";");
  for (let index = 0; index < parts.length; index += 1) {
    const part = parts[index];
    const code = part === "" ? 0 : Number(part);
    if (code === 38 || code === 48) {
      index += parts[index + 1] === "2" ? 4 : parts[index + 1] === "5" ? 2 : 1;
    } else if (code === 0) {
      state.color = undefined;
      state.bold = false;
      state.dim = false;
    } else if (code === 1) {
      state.bold = true;
    } else if (code === 2) {
      state.dim = true;
    } else if (code === 22) {
      state.bold = false;
      state.dim = false;
    } else if (code === 39) {
      state.color = undefined;
    } else if (ANSI_COLORS.has(code as AnsiColor)) {
      state.color = code as AnsiColor;
    }
  }
};

export function parseAnsi(line: string): AnsiSegment[] {
  const state: Omit<AnsiSegment, "text"> = {
    bold: false,
    color: undefined,
    dim: false,
  };
  const segments: AnsiSegment[] = [];
  let index = 0;

  const append = (text: string) => {
    if (text === "") return;
    const previous = segments[segments.length - 1];
    if (
      previous &&
      previous.color === state.color &&
      previous.bold === state.bold &&
      previous.dim === state.dim
    ) {
      previous.text += text;
      return;
    }
    segments.push({ text, ...state });
  };

  while (index < line.length) {
    const esc = line.indexOf("\u001b", index);
    const c1Offset = line.slice(index).search(/[\u009b\u009d]/);
    const c1 = c1Offset === -1 ? -1 : index + c1Offset;
    const next = esc === -1 ? c1 : c1 === -1 ? esc : Math.min(esc, c1);

    if (next === -1) {
      append(line.slice(index));
      break;
    }

    append(line.slice(index, next));
    const csi = line[next] === "\u009b" || line[next + 1] === "[";
    const osc = line[next] === "\u009d" || line[next + 1] === "]";

    if (csi) {
      const start = next + (line[next] === "\u001b" ? 2 : 1);
      const end = findCsiEnd(line, start);
      if (end === line.length) break;
      if (line[end] === "m") applySgr(line.slice(start, end), state);
      index = end + 1;
    } else if (osc) {
      index = findStringEnd(line, next + (line[next] === "\u001b" ? 2 : 1), true);
    } else if (line[next] === "\u001b" && ["P", "^", "_"].includes(line[next + 1] ?? "")) {
      index = findStringEnd(line, next + 2, false);
    } else {
      index =
        line[next] === "\u001b" &&
        ["(", ")", "*", "+", "-", ".", "/"].includes(line[next + 1] ?? "")
          ? next + 3
          : next + 2;
    }
  }

  return segments;
}

/** The theme's tone for each ANSI colour a tool prints in; the rest draw in the block's own. */
const ANSI_TONES: Partial<Record<AnsiColor, string>> = {
  31: dangerText,
  32: successText,
  33: inlineWarningText,
  34: linkText,
  36: linkText,
  91: dangerText,
  92: successText,
  93: inlineWarningText,
  94: linkText,
  96: linkText,
};

/** A line's runs, each in its tone, keyed by where its text starts among the line's printed
 *  characters; a line with no escape is its own text. */
function AnsiLine({ line }: { line: string }): ReactNode {
  const segments = parseAnsi(line);
  const [only] = segments;
  if (only !== undefined && segments.length === 1) {
    if (only.color === undefined && !only.bold && !only.dim) return only.text;
  }
  let printed = 0;
  return segments.map((segment) => {
    const start = printed;
    printed += segment.text.length;
    return (
      <span
        className={[
          segment.color === undefined ? "" : (ANSI_TONES[segment.color] ?? ""),
          segment.bold ? "font-semibold" : "",
          segment.dim ? "opacity-60" : "",
        ].join(" ")}
        key={start}
      >
        {segment.text}
      </span>
    );
  });
}

/** The lines a block shows before its fold. */
const COLLAPSED_LINES = 20;

/** A command and what it printed, as a block draws it. */
interface Terminal {
  command?: string | undefined;
  cwd?: string | undefined;
  done: boolean;
  exitCode?: number | undefined;
  notes?: readonly string[];
  output: string | undefined;
}

/** What a command printed, a line each; a final line break draws no line of its own. */
function outputLines(output: string | undefined): string[] {
  const lines = output === undefined || output === "" ? [] : output.split("\n");
  if (lines.at(-1) === "") lines.pop();
  return lines;
}

/** The prompt line of `command`, after `cwd` where the call names one. */
function promptLine(command: string, cwd: string | undefined): string {
  return `${cwd === undefined ? "" : `${cwd} `}$ ${command}`;
}

/** The words a block shows of a command before a press opens more: its prompt line and its exit
 *  once it ended, the lines it printed up to its fold without their colour codes, and its notes,
 *  a line each. */
export function terminalWords({
  command,
  cwd,
  done,
  exitCode,
  notes = [],
  output,
}: Terminal): string {
  const head = [
    ...(command === undefined ? [] : [promptLine(command, cwd)]),
    ...(done && exitCode !== undefined ? [`exit ${exitCode}`] : []),
  ].join(" ");
  const shown = outputLines(output)
    .slice(0, COLLAPSED_LINES)
    .map((line) =>
      parseAnsi(line)
        .map((segment) => segment.text)
        .join("")
    );
  return [...(head === "" ? [] : [head]), ...shown, ...notes].join("\n");
}

/**
 * A command and what it printed: `command` at a `$` prompt (after `cwd`, where the call names
 * one), the exit code once it ended, the output in a `<pre>`, folded past `COLLAPSED_LINES`
 * lines, and `notes`, the sentences a report ends with, each a line of its own.
 */
export function TerminalBlock({
  command,
  cwd,
  done,
  exitCode,
  notes = [],
  output,
}: Terminal): ReactNode {
  const lines = outputLines(output);
  const canCollapse = lines.length > COLLAPSED_LINES;
  const [expanded, setExpanded] = useState(false);
  const shown = canCollapse && !expanded ? lines.slice(0, COLLAPSED_LINES) : lines;
  const outputId = useId();
  const failed = done && exitCode !== undefined && exitCode !== 0;
  const showExit = done && exitCode !== undefined;
  return (
    <div
      className={`w-full overflow-hidden rounded-md border pb-2 font-mono text-xs ${surfaceMutedBg} ${borderDefault} ${textMutedOnSurfaceMuted}`}
      data-slot="terminal-block"
      data-state={!done ? "running" : failed ? "failed" : "done"}
      data-testid="agent-terminal"
    >
      {command === undefined && !showExit ? null : (
        <div className="flex items-start justify-between gap-3 px-3 pt-2">
          <span className="min-w-0 break-words whitespace-pre-wrap">
            {command === undefined ? null : promptLine(command, cwd)}
          </span>
          {showExit ? (
            <span className={`shrink-0 ${failed ? dangerText : ""}`}>exit {exitCode}</span>
          ) : null}
        </div>
      )}
      {shown.length === 0 ? null : (
        <pre className="px-3 pt-2 break-words whitespace-pre-wrap" id={outputId}>
          <code>
            {shown.map((line, index) => (
              // biome-ignore lint/suspicious/noArrayIndexKey: a line of output has no id but its number, and lines repeat one another's text.
              <Fragment key={index}>
                {index === 0 ? null : "\n"}
                <AnsiLine line={line} />
              </Fragment>
            ))}
          </code>
        </pre>
      )}
      {canCollapse ? (
        <div className="px-3">
          <DisclosureToggle
            controls={outputId}
            expanded={expanded}
            label={expanded ? "Show fewer lines" : `Show all ${lines.length} lines`}
            onToggle={() => setExpanded((open) => !open)}
            textClassName={textSecondaryOnSurface}
          />
        </div>
      ) : null}
      {notes.map((note, index) => (
        // biome-ignore lint/suspicious/noArrayIndexKey: a note is a sentence of the session's report with no id, in the report's fixed order.
        <p className="px-3 pt-2 break-words whitespace-pre-wrap" key={index}>
          {note}
        </p>
      ))}
    </div>
  );
}
