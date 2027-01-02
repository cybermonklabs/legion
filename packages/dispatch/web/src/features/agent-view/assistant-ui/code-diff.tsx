/*
 * The code-diff element, copied from assistant-ui's `code-diff.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/code-diff.tsx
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

import type {
  AgentStreamDiffFile,
  AgentStreamDiffHunk,
} from "@legion/contracts/agent-stream-tools";
import type { CodeToken } from "@legion/proof-editor";
import { type CSSProperties, type ReactNode, useEffect, useState } from "react";

import { ScrollingText } from "../../../components/ScrollingText";
import { TruncatedText } from "../../../components/TruncatedText";
import { occurrenceKeys } from "../../../lib/occurrence-keys";
import {
  diffAddedBg,
  diffAddedText,
  diffRemovedBg,
  diffRemovedText,
  successText,
  textMutedOnCanvas,
} from "../../../theme/classes";
import { dangerText, textPrimaryOnCanvas } from "../../../theme/shell-classes";
import { requestCodeHighlighting } from "../../refs/code-highlighting";
import { type CodeLanguage, fileLanguage } from "../../refs/code-languages";

type DiffKind = AgentStreamDiffHunk["lines"][number]["kind"];

const GUTTER: Record<DiffKind, string> = {
  context: " ",
  added: "+",
  removed: "−",
};

const LINE_LOOK: Record<DiffKind, string> = {
  context: textMutedOnCanvas,
  added: `${diffAddedBg} ${diffAddedText}`,
  removed: `${diffRemovedBg} ${diffRemovedText}`,
};

const SPOKEN: Record<Exclude<DiffKind, "context">, string> = {
  added: "added: ",
  removed: "removed: ",
};

export const DIFF_NAME = "Changed lines";

function tokenStyle(style: string): CSSProperties {
  const properties: Record<string, string> = {};
  for (const declaration of style.split(";")) {
    const colon = declaration.indexOf(":");
    if (colon <= 0) continue;
    properties[declaration.slice(0, colon).trim()] = declaration.slice(colon + 1).trim();
  }
  return properties;
}

function useCodeTokens(text: string, language: CodeLanguage | undefined): readonly CodeToken[] {
  const key = `${language ?? ""}\n${text}`;
  const [drawn, setDrawn] = useState<{ key: string; tokens: readonly CodeToken[] }>();
  useEffect(() => {
    if (language === undefined) return;
    return requestCodeHighlighting(text, language, (tokens) => {
      if (tokens !== undefined) setDrawn({ key, tokens });
    });
  }, [key, language, text]);
  return drawn?.key === key ? drawn.tokens : [];
}

function TokenedLine({
  from,
  text,
  tokens,
}: {
  from: number;
  text: string;
  tokens: readonly CodeToken[];
}): ReactNode {
  const to = from + text.length;
  const pieces: ReactNode[] = [];
  let at = from;
  for (const token of tokens) {
    if (token.to <= at || token.from >= to) continue;
    const start = Math.max(at, token.from);
    const end = Math.min(to, token.to);
    if (start > at) pieces.push(text.slice(at - from, start - from));
    pieces.push(
      <span className="proof-code-token" key={start} style={tokenStyle(token.style)}>
        {text.slice(start - from, end - from)}
      </span>
    );
    at = end;
  }
  if (at < to) pieces.push(text.slice(at - from));
  return pieces;
}

function Hunk({
  hunk,
  language,
}: {
  hunk: AgentStreamDiffHunk;
  language: CodeLanguage | undefined;
}): ReactNode {
  const now = hunk.lines.flatMap(({ kind, text }) => (kind === "removed" ? [] : [text])).join("\n");
  const tokens = useCodeTokens(now, now === "" ? undefined : language);
  let oldLine = hunk.oldStart;
  let newLine = hunk.newStart;
  let offset = 0;
  const placed = oldLine > 0 || newLine > 0;
  const lines: (AgentStreamDiffHunk["lines"][number] & { from: number; number: number })[] = [];
  for (const line of hunk.lines) {
    const removed = line.kind === "removed";
    lines.push({ ...line, from: offset, number: removed ? oldLine : newLine });
    if (line.kind !== "added") oldLine += 1;
    if (!removed) {
      newLine += 1;
      offset += line.text.length + 1;
    }
  }
  const keys = occurrenceKeys(lines, ({ kind, number }) => `${kind}-${number}`);
  return lines.map((line, index) => {
    return (
      <span
        className={`flex ${LINE_LOOK[line.kind]}`}
        data-kind={line.kind}
        data-testid="agent-diff-line"
        key={keys[index]}
      >
        <span
          className={`w-10 shrink-0 pr-2 text-right select-none ${line.kind === "context" ? textMutedOnCanvas : ""}`}
        >
          {line.kind === "context" ? null : <span className="sr-only">{SPOKEN[line.kind]}</span>}
          {placed ? line.number : null}
        </span>
        <span className="w-4 shrink-0 select-none" aria-hidden="true">
          {GUTTER[line.kind]}
        </span>
        <span className="min-w-0 flex-1">
          {line.kind === "removed" ? (
            line.text
          ) : (
            <TokenedLine from={line.from} text={line.text} tokens={tokens} />
          )}
        </span>
      </span>
    );
  });
}

function counts(file: AgentStreamDiffFile): { added: number; removed: number } {
  let added = 0;
  let removed = 0;
  for (const hunk of file.hunks) {
    for (const line of hunk.lines) {
      if (line.kind === "added") added += 1;
      if (line.kind === "removed") removed += 1;
    }
  }
  return { added, removed };
}

export function CodeDiff({ file }: { file: AgentStreamDiffFile }): ReactNode {
  const { added, removed } = counts(file);
  const language = fileLanguage(file.path);
  const keys = occurrenceKeys(file.hunks, ({ newStart, oldStart }) => `${oldStart}-${newStart}`);
  return (
    <div
      className="agent-code-diff font-mono text-xs"
      data-slot="code-diff"
      data-testid="agent-diff-file"
    >
      <p className="flex items-center justify-between gap-3">
        <TruncatedText className={`min-w-0 ${textPrimaryOnCanvas}`} title={file.path}>
          {file.path}
        </TruncatedText>
        <span className="shrink-0 tabular-nums">
          <span className={successText}>+{added}</span>{" "}
          <span className={dangerText}>−{removed}</span>
        </span>
      </p>
      <ScrollingText className="mt-1 max-h-96 overflow-auto whitespace-pre" name={DIFF_NAME}>
        {file.hunks.map((hunk, index) => (
          <span
            className={index === 0 ? "block w-max min-w-full" : "mt-2 block w-max min-w-full"}
            key={keys[index]}
          >
            <Hunk hunk={hunk} language={language} />
          </span>
        ))}
      </ScrollingText>
    </div>
  );
}
