import { typedBlockOpeners, typedBlockOpening } from "@legion/contracts/dispatch-block-ref";

import { compiledBlockSchema } from "./schema";

const OPENING_FENCE = /^((?:[ \t]*>)*[ \t]*)((?:[-*+]|\d+[.)])[ \t]+)?(:{3,})ask\{/;

const CODE_FENCE =
  /^((?:[ \t]*>)*[ \t]*)((?:[-*+]|\d+[.)])[ \t]+|\[\^[^\]]+\]:[ \t]+)?(`{3,}|~{3,})/;

const FOOTNOTE_INDENT = 4;

export const BLANK_LINE = /^[ \t>]*$/;

const HEADING = /^ {0,3}#{1,6}(?:[ \t]|$)/;

const QUOTE = /^ {0,3}>/;

const LIST_ITEM = /^ {0,3}(?:[-*+]|\d{1,9}[.)])(?:[ \t]|$)/;

const TABLE_DELIMITER = /^ {0,3}\|?(?:[ \t]*:?-+:?[ \t]*\|)+(?:[ \t]*:?-+:?[ \t]*)?$/;

const OTHER_OPENING = /^ {0,3}(?::{3,}|-{3,}[ \t]*$|\*{3,}[ \t]*$|_{3,}[ \t]*$|<)/;

export function closingFenceAfter(lines: readonly string[], start: number): number | undefined {
  const opening = OPENING_FENCE.exec(lines[start]);
  if (opening === null) return undefined;
  const [, quotePrefix, listMarker = "", colons] = opening;
  const prefix = quotePrefix + " ".repeat(listMarker.length);
  for (let i = start + 1; i < lines.length; i += 1) {
    const line = lines[i];
    if (line.startsWith(prefix) && line.slice(prefix.length).trimEnd() === colons) return i;
  }
  return undefined;
}

export function codeFenceEnd(lines: readonly string[], start: number): number | undefined {
  const opening = CODE_FENCE.exec(lines[start]);
  if (opening === null) return undefined;
  const [, quotePrefix, marker = "", fence] = opening;
  const prefix =
    quotePrefix + " ".repeat(marker.startsWith("[^") ? FOOTNOTE_INDENT : marker.length);
  const closing = new RegExp(`^ {0,3}${fence[0] === "`" ? "`" : "~"}{${fence.length},}[ \\t]*$`);
  for (let i = start + 1; i < lines.length; i += 1) {
    const line = lines[i];
    if (line.startsWith(prefix) && closing.test(line.slice(prefix.length))) return i;
  }
  return lines.length - 1;
}

const ASK_SERVER_ATTRIBUTES: ReadonlySet<string> = new Set(
  compiledBlockSchema.types
    .filter((type) => type.name === "ask")
    .flatMap((type) => Object.entries(type.attributes))
    .filter(([, attribute]) => attribute.server === true)
    .map(([name]) => name)
);

function authoredOpening(opener: string): string {
  const opening = typedBlockOpening(opener);
  if (opening === undefined) return opener;
  const authored = opening.attributes.flatMap(({ name, text }, index) =>
    ASK_SERVER_ATTRIBUTES.has(name) ? [] : [{ gap: opening.gaps[index], text }]
  );
  if (authored.length === opening.attributes.length) return opener;
  const attributes = authored.map(({ gap, text }, index) => (index === 0 ? text : gap + text));
  return `${":".repeat(opening.colons)}${opening.type}{${attributes.join("")}}`;
}

export function withoutAskServerAttributes(markdown: string): string {
  const lines = markdown.split("\n");
  for (const { type, opener, line } of typedBlockOpeners(markdown)) {
    if (type !== "ask") continue;
    const at = lines[line].lastIndexOf(opener);
    lines[line] =
      lines[line].slice(0, at) + authoredOpening(opener) + lines[line].slice(at + opener.length);
  }
  return lines.join("\n");
}

export type BlockKind = "heading" | "paragraph" | "list" | "table" | "code" | "ask" | "other";

export interface DocumentBlock {
  source: string;
  kind: BlockKind;
}

function describeBlock(lines: readonly string[]): DocumentBlock {
  const source = lines.join("\n");
  if (HEADING.test(lines[0])) return { source, kind: "heading" };
  if (QUOTE.test(lines[0])) return { source, kind: "other" };
  if (lines.length > 1 && lines[0].includes("|") && TABLE_DELIMITER.test(lines[1])) {
    return { source, kind: "table" };
  }
  if (LIST_ITEM.test(lines[0])) return { source, kind: "list" };
  if (OTHER_OPENING.test(lines[0])) return { source, kind: "other" };
  return { source, kind: "paragraph" };
}

function plainBlockEnd(lines: readonly string[], start: number): number {
  let i = start;
  while (i < lines.length && !BLANK_LINE.test(lines[i])) {
    const fenced = codeFenceEnd(lines, i) ?? closingFenceAfter(lines, i);
    i = (fenced ?? i) + 1;
  }
  return i;
}

export function splitBlocks(markdown: string): DocumentBlock[] {
  const endsWithNewline = markdown.endsWith("\n");
  const lines = (endsWithNewline ? markdown.slice(0, -1) : markdown).split("\n");
  const blocks: DocumentBlock[] = [];
  let i = 0;
  while (i < lines.length) {
    if (BLANK_LINE.test(lines[i])) {
      i += 1;
      continue;
    }
    const codeEnd = codeFenceEnd(lines, i);
    if (codeEnd !== undefined) {
      blocks.push({ source: lines.slice(i, codeEnd + 1).join("\n"), kind: "code" });
      i = codeEnd + 1;
      continue;
    }
    const askEnd = closingFenceAfter(lines, i);
    if (askEnd !== undefined) {
      blocks.push({ source: lines.slice(i, askEnd + 1).join("\n"), kind: "ask" });
      i = askEnd + 1;
      continue;
    }
    const end = plainBlockEnd(lines, i);
    blocks.push(describeBlock(lines.slice(i, end)));
    i = end;
  }
  return blocks;
}
