/*
 * The code-diff element, copied from assistant-ui's `code-diff.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/code-diff.tsx
 * It draws one file of an edit's `AgentStreamDiff`, a line of each hunk's starts above its lines,
 * and says each line's kind in words for a screen reader; its lines wrap rather than scroll, its
 * colours are Dispatch's theme tokens, its syntax colours and the words a removed line and the
 * added line paired with it change come from Dispatch's own rules (`./code-diff-lines`), and its
 * entrance animation, which Dispatch does not draw, is dropped.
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

import type {
  AgentStreamDiffFile,
  AgentStreamDiffHunk,
  AgentStreamDiffLine,
} from "@legion/contracts";
import { type CSSProperties, type ReactNode, useMemo } from "react";

import {
  diffAddedBg,
  diffAddedText,
  diffRemovedBg,
  diffRemovedText,
  textMutedOnCanvas,
} from "../../../theme/classes";
import { borderDefault, surfaceBg } from "../../../theme/shell-classes";
import { type CodeLanguage, codeLanguage, fileLanguage } from "../../refs/code-languages";
import { type DrawnLine, drawnHunk, sideSource, useCodeTokens } from "./code-diff-lines";

const GUTTER: Readonly<Record<AgentStreamDiffLine["kind"], string>> = {
  added: "+",
  context: "",
  removed: "−",
};

const SPOKEN: Readonly<Record<AgentStreamDiffLine["kind"], string>> = {
  added: "added: ",
  context: "",
  removed: "removed: ",
};

const TONE: Readonly<Record<AgentStreamDiffLine["kind"], string>> = {
  added: `${diffAddedBg} ${diffAddedText}`,
  context: textMutedOnCanvas,
  removed: `${diffRemovedBg} ${diffRemovedText}`,
};

/** A line's characters, cut where a token or a changed run starts or ends, each run in its
 *  token's colours and marked where its paired line does not hold it. The colours are the ones
 *  the app's stylesheet gives a highlighted token of inline code (`.proof-code-token` in a
 *  `.dispatch-markdown` `code[data-language]`), light or dark as the reader's scheme is. */
function LineText({ line }: { line: DrawnLine }): ReactNode {
  const cuts = new Set([0, line.text.length]);
  for (const span of [...line.tokens, ...line.changed]) {
    cuts.add(span.from);
    cuts.add(span.to);
  }
  const edges = [...cuts].sort((left, right) => left - right);
  return edges.slice(1).map((to, index) => {
    const from = edges[index] ?? 0;
    const token = line.tokens.find((span) => span.from <= from && span.to >= to);
    const changed = line.changed.some((span) => span.from <= from && span.to >= to);
    const text = line.text.slice(from, to);
    if (token === undefined && !changed) return text;
    return (
      <span
        className={`${token === undefined ? "" : "proof-code-token"}${changed ? " underline decoration-2 underline-offset-2" : ""}`}
        data-changed={changed ? "" : undefined}
        // A line's runs are cut by offset from its fixed text, so a run's start names it.
        key={from}
        // design-allow styleProp: the two custom properties a token's colours set need the cast React's `CSSProperties` asks of a custom key; the literal holds only them.
        style={{ "--code-dark": token?.dark, "--code-light": token?.light } as CSSProperties}
      >
        {text}
      </span>
    );
  });
}

function DiffHunk({
  hunk,
  language,
}: {
  hunk: AgentStreamDiffHunk;
  language: CodeLanguage | undefined;
}): ReactNode {
  const sources = useMemo(
    () => ({ after: sideSource(hunk, "after"), before: sideSource(hunk, "before") }),
    [hunk]
  );
  const before = useCodeTokens(sources.before, language);
  const after = useCodeTokens(sources.after, language);
  const lines = useMemo(() => drawnHunk(hunk, { after, before }), [after, before, hunk]);
  return (
    <div className="pt-2">
      <div className={`px-3 ${textMutedOnCanvas}`}>
        @@ −{hunk.oldStart} +{hunk.newStart} @@
      </div>
      {lines.map((line) => (
        <div
          className={`flex px-3 break-words whitespace-pre-wrap ${TONE[line.kind]}`}
          data-kind={line.kind}
          key={line.key}
        >
          <span aria-hidden="true" className="w-4 shrink-0 select-none">
            {GUTTER[line.kind]}
          </span>
          <code className="min-w-0" data-language={language}>
            <span className="sr-only">{SPOKEN[line.kind]}</span>
            <LineText line={line} />
          </code>
        </div>
      ))}
    </div>
  );
}

export function CodeDiff({ file }: { file: AgentStreamDiffFile }): ReactNode {
  let additions = 0;
  let deletions = 0;
  for (const hunk of file.hunks) {
    for (const line of hunk.lines) {
      if (line.kind === "added") additions += 1;
      else if (line.kind === "removed") deletions += 1;
    }
  }
  const language = codeLanguage(fileLanguage(file.path));
  const { path } = file;
  return (
    <div
      className={`dispatch-markdown w-full overflow-hidden rounded-md border pb-2 font-mono text-xs ${surfaceBg} ${borderDefault}`}
      data-slot="code-diff"
      data-testid="agent-diff"
    >
      <div className="flex items-center justify-between gap-3 px-3 pt-2">
        <span className="min-w-0 break-words">{path}</span>
        <span className={`shrink-0 tabular-nums ${textMutedOnCanvas}`}>
          +{additions} −{deletions}
        </span>
      </div>
      {file.hunks.map((hunk) => (
        <DiffHunk hunk={hunk} key={`${hunk.oldStart}:${hunk.newStart}`} language={language} />
      ))}
    </div>
  );
}
