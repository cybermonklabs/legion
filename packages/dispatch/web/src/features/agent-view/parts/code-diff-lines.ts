import type { AgentStreamDiffFile, AgentStreamDiffLine } from "@legion/contracts";
import type { CodeToken } from "@legion/proof-editor";
import { useEffect, useState } from "react";

import { changedWords } from "../../doc/change-set";
import { requestCodeHighlighting } from "../../refs/code-highlighting";
import type { CodeLanguage } from "../../refs/code-languages";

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
export interface DrawnLine {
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
export function fileSource(file: AgentStreamDiffFile): string {
  return file.hunks.flatMap((hunk) => hunk.lines.map((line) => line.text)).join("\n");
}

/** The syntax colours of `source` in `language`, once the app's highlighter answers. */
export function useCodeTokens(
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
export function drawnHunks(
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
