/*
 * The terminal-block element, copied from assistant-ui's `terminal-block.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/terminal-block.tsx
 *
 * Under assistant-ui's MIT License (its `LICENSE` file, copied beside this one):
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

import { Fragment, type ReactNode } from "react";

import { ScrollingText } from "../../../components/ScrollingText";
import { successText, textMutedOnCanvas } from "../../../theme/classes";
import { dangerText, textPrimaryOnCanvas } from "../../../theme/shell-classes";

type AnsiColor = 30 | 31 | 32 | 33 | 34 | 35 | 36 | 37 | 90 | 91 | 92 | 93 | 94 | 95 | 96 | 97;

interface AnsiSegment {
  text: string;
  color?: AnsiColor | undefined;
  bold: boolean;
}

const ANSI_COLORS = new Set<number>([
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
    if (line[index] === "\u009c" || (bell && line[index] === "\u0007")) return index + 1;
    if (line[index] === "\u001b" && line[index + 1] === "\\") {
      return index + 2;
    }
  }
  return line.length;
};

const isAnsiColor = (code: number): code is AnsiColor => ANSI_COLORS.has(code);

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
    } else if (code === 1) {
      state.bold = true;
    } else if (code === 22) {
      state.bold = false;
    } else if (code === 39) {
      state.color = undefined;
    } else if (isAnsiColor(code)) {
      state.color = code;
    }
  }
};

export function parseAnsi(line: string): AnsiSegment[] {
  const state: Omit<AnsiSegment, "text"> = {
    color: undefined,
    bold: false,
  };
  const segments: AnsiSegment[] = [];
  let index = 0;

  const append = (text: string) => {
    if (text === "") return;
    const previous = segments[segments.length - 1];
    if (previous && previous.color === state.color && previous.bold === state.bold) {
      previous.text += text;
      return;
    }
    segments.push({ text, ...state });
  };

  while (index < line.length) {
    const escapeAt = line.indexOf("\u001b", index);
    const c1Offset = line.slice(index).search(/[\u009b\u009d]/);
    const c1 = c1Offset === -1 ? -1 : index + c1Offset;
    const next = escapeAt === -1 ? c1 : c1 === -1 ? escapeAt : Math.min(escapeAt, c1);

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

const ansiColor = (color: AnsiColor | undefined): string => {
  if (color === 31 || color === 91) return dangerText;
  if (color === 32 || color === 92) return successText;
  if (color === 90) return textMutedOnCanvas;
  return "";
};

export const TERMINAL_OUTPUT_NAME = "Command output";

function keyedByText<T>(items: readonly T[], text: (item: T) => string) {
  const seen = new Map<string, number>();
  return items.map((item) => {
    const words = text(item);
    const repeat = seen.get(words) ?? 0;
    seen.set(words, repeat + 1);
    return { item, key: `${repeat}:${words}` };
  });
}

export function TerminalBlock({
  command,
  cwd,
  exitCode,
  notes = [],
  output,
}: {
  command: string;
  cwd?: string | undefined;
  exitCode?: number | undefined;
  notes?: readonly string[];
  output: string;
}): ReactNode {
  const lines = output === "" ? [] : output.split("\n");
  return (
    <div className="font-mono text-xs" data-slot="terminal-block" data-testid="agent-terminal">
      <div className="flex items-start justify-between gap-3">
        <p className={`min-w-0 break-words whitespace-pre-wrap ${textPrimaryOnCanvas}`}>
          {cwd ? <span className={textMutedOnCanvas}>{cwd} $ </span> : null}
          {command}
        </p>
        {exitCode === undefined ? null : (
          <span
            className={`shrink-0 ${exitCode === 0 ? textMutedOnCanvas : dangerText}`}
            data-testid="agent-terminal-exit"
          >
            exit {exitCode}
          </span>
        )}
      </div>
      {lines.length === 0 ? null : (
        <ScrollingText
          className={`mt-1 max-h-64 overflow-auto break-words whitespace-pre-wrap ${textMutedOnCanvas}`}
          name={TERMINAL_OUTPUT_NAME}
          testId="agent-terminal-output"
        >
          {keyedByText(lines, (line) => line).map(({ item: line, key }, index) => (
            <Fragment key={key}>
              {index === 0 ? null : "\n"}
              {keyedByText(parseAnsi(line), (segment) => segment.text).map(
                ({ item: segment, key: segmentKey }) => (
                  <span
                    className={[ansiColor(segment.color), segment.bold ? "font-semibold" : ""]
                      .filter((name) => name !== "")
                      .join(" ")}
                    key={segmentKey}
                  >
                    {segment.text}
                  </span>
                )
              )}
            </Fragment>
          ))}
        </ScrollingText>
      )}
      {notes.map((note) => (
        <p className={`mt-1 break-words whitespace-pre-wrap ${textMutedOnCanvas}`} key={note}>
          {note}
        </p>
      ))}
    </div>
  );
}
