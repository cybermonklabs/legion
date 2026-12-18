/*
 * The code-diff element, copied from assistant-ui's `code-diff.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/code-diff.tsx
 * It draws one file of an edit's `AgentStreamDiff`, a line of each hunk's starts above its lines,
 * and says each line's kind in words for a screen reader; its lines wrap rather than scroll, its
 * colours are Dispatch's theme tokens, its syntax colours come from the app's own highlighter
 * (shiki, `features/refs/code-highlighting.ts`) by the file's extension, the words a removed line
 * and the added line paired with it change are marked by the app's word diff (`diff`,
 * `changedWords`), and its entrance animation, which Dispatch does not draw, is dropped.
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

import type { AgentStreamDiffFile, AgentStreamDiffLine } from "@legion/contracts";
import type { CodeToken } from "@legion/proof-editor";
import { type CSSProperties, type ReactNode, useEffect, useMemo, useState } from "react";

import {
  diffAddedBg,
  diffAddedText,
  diffRemovedBg,
  diffRemovedText,
  textMutedOnCanvas,
} from "../../../theme/classes";
import { borderDefault, surfaceBg } from "../../../theme/shell-classes";
import { changedWords } from "../../doc/change-set";
import { requestCodeHighlighting } from "../../refs/code-highlighting";
import { type CodeLanguage, codeLanguage } from "../../refs/code-languages";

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

/** A run of one line's characters, from `from` up to `to`. */
interface Span {
  readonly from: number;
  readonly to: number;
}

/** A run a token colours: the light and dark colours the highlighter gives it. */
interface TokenRun extends Span {
  readonly light: string;
  readonly dark: string;
}

/** A line as the diff draws it: its kind, its text, its syntax colours and the words its paired
 *  line does not share, each as a run of its own characters. */
interface DrawnLine {
  readonly kind: AgentStreamDiffLine["kind"];
  readonly text: string;
  readonly key: string;
  readonly tokens: readonly TokenRun[];
  readonly changed: readonly Span[];
}

/** A token's colours, from the `--code-light` and `--code-dark` the highlighter writes. */
function tokenColours(style: string): { light: string; dark: string } {
  const colours = { dark: "", light: "" };
  for (const declaration of style.split(";")) {
    const [name, value = ""] = declaration.split(":");
    if (name === "--code-light") colours.light = value;
    else if (name === "--code-dark") colours.dark = value;
  }
  return colours;
}

/** The runs a removed line and the added line paired with it each hold that the other does not. */
function wordChanges(removed: string, added: string): { removed: Span[]; added: Span[] } {
  const changes = { added: [] as Span[], removed: [] as Span[] };
  let inRemoved = 0;
  let inAdded = 0;
  for (const part of changedWords(removed, added)) {
    const length = part.value.length;
    if (part.kind === "removed") {
      changes.removed.push({ from: inRemoved, to: inRemoved + length });
      inRemoved += length;
    } else if (part.kind === "added") {
      changes.added.push({ from: inAdded, to: inAdded + length });
      inAdded += length;
    } else {
      inRemoved += length;
      inAdded += length;
    }
  }
  return changes;
}

/** The file's source as the highlighter reads it: every line of every hunk, one per line. */
function fileSource(file: AgentStreamDiffFile): string {
  return file.hunks.flatMap((hunk) => hunk.lines.map((line) => line.text)).join("\n");
}

/** The syntax colours of `source` in `language`, once the app's highlighter answers. */
function useCodeTokens(
  source: string,
  language: CodeLanguage | undefined
): readonly CodeToken[] | undefined {
  const [drawn, setDrawn] = useState<{ source: string; tokens: readonly CodeToken[] }>();
  useEffect(() => {
    if (language === undefined) return;
    return requestCodeHighlighting(source, language, (tokens) => {
      if (tokens !== undefined) setDrawn({ source, tokens });
    });
  }, [language, source]);
  return drawn?.source === source ? drawn.tokens : undefined;
}

/** Each hunk's lines as drawn: each keyed by its line number on the side it stands on, the tokens
 *  that fall in it moved to its own offsets, and the words each removed line of a run and the
 *  added line at its place in the run after it change. */
function drawnHunks(
  file: AgentStreamDiffFile,
  tokens: readonly CodeToken[] | undefined
): DrawnLine[][] {
  const all = tokens ?? [];
  let start = 0;
  let next = 0;
  return file.hunks.map((hunk) => {
    let oldLine = hunk.oldStart;
    let newLine = hunk.newStart;
    const lines = hunk.lines.map((line): DrawnLine => {
      const from = start;
      const end = from + line.text.length;
      start = end + 1;
      const key =
        line.kind === "added" ? `+${newLine}` : `${line.kind === "removed" ? "-" : " "}${oldLine}`;
      if (line.kind !== "added") oldLine += 1;
      if (line.kind !== "removed") newLine += 1;
      while ((all[next]?.to ?? Number.POSITIVE_INFINITY) <= from) next += 1;
      const inLine: TokenRun[] = [];
      for (let at = next; at < all.length; at += 1) {
        const token = all[at];
        if (token === undefined || token.from >= end) break;
        inLine.push({
          from: Math.max(token.from - from, 0),
          to: Math.min(token.to, end) - from,
          ...tokenColours(token.style),
        });
      }
      return { ...line, changed: [], key, tokens: inLine };
    });
    for (let index = 0; index < lines.length; ) {
      let removedEnd = index;
      while (lines[removedEnd]?.kind === "removed") removedEnd += 1;
      let addedEnd = removedEnd;
      while (lines[addedEnd]?.kind === "added") addedEnd += 1;
      const pairs = Math.min(removedEnd - index, addedEnd - removedEnd);
      for (let pair = 0; pair < pairs; pair += 1) {
        const removed = lines[index + pair];
        const added = lines[removedEnd + pair];
        if (removed === undefined || added === undefined) continue;
        const changes = wordChanges(removed.text, added.text);
        lines[index + pair] = { ...removed, changed: changes.removed };
        lines[removedEnd + pair] = { ...added, changed: changes.added };
      }
      index = Math.max(addedEnd, index + 1);
    }
    return lines;
  });
}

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

export function CodeDiff({ file }: { file: AgentStreamDiffFile }): ReactNode {
  let additions = 0;
  let deletions = 0;
  for (const hunk of file.hunks) {
    for (const line of hunk.lines) {
      if (line.kind === "added") additions += 1;
      else if (line.kind === "removed") deletions += 1;
    }
  }
  const { path } = file;
  const language = codeLanguage(path.includes(".") ? path.slice(path.lastIndexOf(".") + 1) : "");
  const source = useMemo(() => fileSource(file), [file]);
  const tokens = useCodeTokens(source, language);
  const hunks = useMemo(() => drawnHunks(file, tokens), [file, tokens]);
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
      {file.hunks.map((hunk, at) => (
        <div className="pt-2" key={`${hunk.oldStart}:${hunk.newStart}`}>
          <div className={`px-3 ${textMutedOnCanvas}`}>
            @@ −{hunk.oldStart} +{hunk.newStart} @@
          </div>
          {hunks[at]?.map((line) => (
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
      ))}
    </div>
  );
}
