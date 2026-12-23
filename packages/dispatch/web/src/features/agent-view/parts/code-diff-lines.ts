import type { AgentStreamDiffHunk, AgentStreamDiffLine } from "@legion/contracts";
import { useEffect, useState } from "react";

import { changedWords } from "../../doc/change-set";
import { requestCodeHighlighting } from "../../refs/code-highlighting";
import type { HighlightToken } from "../../refs/code-highlighting.worker";
import type { CodeLanguage } from "../../refs/code-languages";

interface Span {
  readonly from: number;
  readonly to: number;
}

interface TokenRun extends Span {
  readonly light: string;
  readonly dark: string;
}

export interface DrawnLine {
  readonly kind: AgentStreamDiffLine["kind"];
  readonly text: string;
  readonly key: string;
  readonly tokens: readonly TokenRun[];
  readonly changed: readonly Span[];
}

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

export type DiffSide = "before" | "after";

function ownSide(line: AgentStreamDiffLine): DiffSide {
  return line.kind === "removed" ? "before" : "after";
}

/** Each side of each hunk is read apart, so a comment or a string a removed line or a hunk opens
 *  colours no line of the other side or of the next hunk. */
export function sideSource(hunk: AgentStreamDiffHunk, side: DiffSide): string {
  return hunk.lines
    .flatMap((line) => (line.kind === "context" || ownSide(line) === side ? [line.text] : []))
    .join("\n");
}

export function useCodeTokens(
  source: string,
  language: CodeLanguage | undefined
): readonly HighlightToken[] | undefined {
  const [drawn, setDrawn] = useState<{ source: string; tokens: readonly HighlightToken[] }>();
  useEffect(() => {
    if (language === undefined) return;
    return requestCodeHighlighting(source, language, (tokens) => {
      if (tokens !== undefined) setDrawn({ source, tokens });
    });
  }, [language, source]);
  return drawn?.source === source ? drawn.tokens : undefined;
}

export function drawnHunk(
  hunk: AgentStreamDiffHunk,
  tokens: Readonly<Record<DiffSide, readonly HighlightToken[] | undefined>>
): DrawnLine[] {
  const at: Record<DiffSide, { start: number; next: number }> = {
    after: { next: 0, start: 0 },
    before: { next: 0, start: 0 },
  };
  let oldLine = hunk.oldStart;
  let newLine = hunk.newStart;
  const lines = hunk.lines.map((line): DrawnLine => {
    const side = ownSide(line);
    const all = tokens[side] ?? [];
    const place = at[side];
    const from = place.start;
    const end = from + line.text.length;
    for (const other of line.kind === "context" ? (["before", "after"] as const) : [side]) {
      at[other].start += line.text.length + 1;
    }
    const key =
      line.kind === "added" ? `+${newLine}` : `${line.kind === "removed" ? "-" : " "}${oldLine}`;
    if (line.kind !== "added") oldLine += 1;
    if (line.kind !== "removed") newLine += 1;
    while ((all[place.next]?.to ?? Number.POSITIVE_INFINITY) <= from) place.next += 1;
    const inLine: TokenRun[] = [];
    for (let index = place.next; index < all.length; index += 1) {
      const token = all[index];
      if (token === undefined || token.from >= end) break;
      inLine.push({
        dark: token.dark,
        from: Math.max(token.from - from, 0),
        light: token.light,
        to: Math.min(token.to, end) - from,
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
}
