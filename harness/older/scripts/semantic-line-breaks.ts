import { existsSync } from "node:fs";
import { readFile, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";

const PARSER_MISSING =
  "semantic-line-breaks.ts: --write needs its Markdown parser (mdast-util-from-markdown, mdast-util-gfm, micromark-extension-gfm, mdast-util-frontmatter, micromark-extension-frontmatter); run `bun install` in the repository root";

const USAGE = "usage: bun scripts/semantic-line-breaks.ts [--write] <file.md>...\n";

const MAX_SCREEN_ROWS = 50;
const SCREEN_WIDTH = 100;
const MAX_LINE = 160;
const MIN_PART = 40;

const BLANK = /^[ \t]*$/;
const INDENT = /^[ \t]*/;
const HARD_BREAK = /(?: {2,}|\\)$/;
const FENCE_OPEN = /^(`{3,}|~{3,})(.*)$/;
const FENCE_CLOSE = /^[ \t]*(`{3,}|~{3,})[ \t]*$/;
const ATX_HEADING = /^#{1,6}(?:[ \t]|$)/;
const SETEXT_UNDERLINE = /^(?:=+|-+)[ \t]*$/;
const THEMATIC_BREAK = /^([-*_])(?:[ \t]*\1){2,}[ \t]*$/;
const ITEM_MARKER = /^(?:([-*+])|(\d{1,9})[.)])(?=[ \t]|$)/;
const LINK_DEFINITION = /^\[[^\]]+\]:[ \t]*(?:(<[^>]*>|[^ \t]+)[ \t]*)?(.*)$/;
const LINK_DESTINATION = /^(?:<[^>]*>|[^ \t]+)[ \t]*(.*)$/;
const TITLE_CLOSERS: Partial<Record<string, string>> = { '"': '"', "'": "'", "(": ")" };
const DELIMITER_ROW = /^\|?[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*\|?$/;
const HTML_BLOCKS: readonly (readonly [RegExp, RegExp])[] = [
  [/^<(?:script|pre|style|textarea)(?:[ \t\v\f\r>]|$)/i, /<\/(?:script|pre|style|textarea)>/i],
  [/^<!--/, /-->/],
  [/^<\?/, /\?>/],
  [/^<![A-Za-z]/, />/],
  [/^<!\[CDATA\[/, /\]\]>/],
];
const HTML_BLOCK_TAG =
  /^<\/?(?:address|article|aside|base|basefont|blockquote|body|caption|center|col|colgroup|dd|details|dialog|dir|div|dl|dt|fieldset|figcaption|figure|footer|form|frame|frameset|h[1-6]|head|header|hr|html|iframe|legend|li|link|main|menu|menuitem|nav|noframes|ol|optgroup|option|p|param|search|section|source|summary|table|tbody|td|tfoot|th|thead|title|tr|track|ul)(?:[ \t\v\f\r]|\/?>|$)/i;
const HTML_TAG_LINE =
  /^<(?!\/?(?:script|pre|style|textarea)\b)(?:[A-Za-z][A-Za-z0-9-]*(?:[ \t]+[A-Za-z_:][\w.:-]*(?:[ \t]*=[ \t]*(?:[^ \t"'=<>`]+|'[^']*'|"[^"]*"))?)*[ \t]*\/?|\/[A-Za-z][A-Za-z0-9-]*[ \t]*)>[ \t]*$/i;

const CONTINUATION_BLOCK_START =
  /^(?:[-+*](?:[ \t]|$)|\d+[.)](?:[ \t]|$)|[#>|]|`{3,}|~{3,}|\[\^|\[(?:[^\\\]]|\\.)+\]:|\[[ xX]\](?:[ \t]|$))/;
const RULE_LIKE_LINE = /^[-=*_|: \t]+$/;
const TASK_BOX_LINE = /^[ \t]*(?:(?:[-+*]|\d+[.)])[ \t]+)+\[[ xX]\][ \t]*$/;
const VERBATIM_OPEN = /<(pre|code|tt|kbd|samp|textarea|script|style)(?![A-Za-z0-9-])/i;
const TAG_SPACE = String.raw`[ \t]*(?:\r?\n[ \t]*)?`;
const OPEN_TAG = new RegExp(
  String.raw`<[A-Za-z][A-Za-z0-9-]*(?:(?=[ \t\r\n])${TAG_SPACE}[A-Za-z_:][A-Za-z0-9_.:-]*(?:${TAG_SPACE}=${TAG_SPACE}(?:[^ \t\r\n"'=<>${"`"}]+|'[^']*'|"[^"]*"))?)*${TAG_SPACE}/?>`,
  "y"
);
const INLINE_HTML: readonly RegExp[] = [
  new RegExp(`</[A-Za-z][A-Za-z0-9-]*${TAG_SPACE}>`, "y"),
  /<!--(?:-?>|[\s\S]*?-->)/y,
  /<\?[\s\S]*?\?>/y,
  /<![A-Za-z][^>]*>/y,
  /<!\[CDATA\[[\s\S]*?\]\]>/y,
  /<[A-Za-z][A-Za-z0-9+.-]{1,31}:[!-;=?-~\u0080-\uffff]*>/y,
  /<[A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*>/y,
];
const FRONT_MATTER_FENCE = /^---[ \t]*\r?$/;
const YAML_DOCUMENT_END = /^\.\.\.[ \t]*\r?$/;

const SENTENCE_MARKS = ".!?";
const SENTENCE_CLOSERS = ")]\"'*_”’";
const SENTENCE_START = /^(?:[\p{Lu}a-z0-9`["“]|\*\*|\([\p{Lu}`])/u;
const ABBREVIATIONS = [
  "e.g.",
  "E.g.",
  "i.e.",
  "I.e.",
  "etc.",
  "vs.",
  "cf.",
  "ex.",
  "eg.",
  "ie.",
  "No.",
  "Fig.",
  "Mr.",
  "Dr.",
  "U.S.",
  "incl.",
  "approx.",
  "a.k.a.",
  "resp.",
  "et al.",
  "pp.",
];
const EMPHASIS_LABEL = /(?:^|[^\p{L}\p{N}*_])(?:\*\*|__|\*|_)\(?\d{1,3}[A-Za-z]?\.$/u;
const LETTER_OR_DIGIT = /[\p{L}\p{N}]/u;
const LIST_MARKER_PREFIX = /^[ \t]*(?:#{1,6}[ \t]+)?(?:(?:[-*+]|\d{1,9}[.)])[ \t]+)*\d{1,9}\.$/;
const WHITESPACE_RUN = /[ \t\n\v\f\r]+/g;
const WHITESPACE_CHAR = /[ \t\n\v\f\r]/;

type LineKind = "blank" | "fence" | "code" | "table" | "heading" | "html" | "text" | "other";

interface Paragraph {
  first: number;
  last: number;
  continuationIndent: string;
}

interface LineInfo {
  kind: LineKind;
  itemStart: boolean;
  paragraph?: Paragraph;
  verbatim?: boolean;
}

interface ListItem {
  first: number;
  last: number;
  contentColumn: number;
}

interface VerbatimFrom {
  line: number;
  tag: string;
}

interface Blocks {
  lines: LineInfo[];
  items: ListItem[];
  verbatimFrom: VerbatimFrom | undefined;
}

interface Fence {
  char: string;
  length: number;
}

interface ItemMarker {
  bullet: boolean;
  startsAtOne: boolean;
  empty: boolean;
  contentStart: number;
  contentColumn: number;
}

type DefinitionTail = "destination" | "title" | { closer: string };

type BlockStart =
  | { type: "item"; marker: ItemMarker }
  | { type: "fence"; fence: Fence }
  | { type: "html"; end: RegExp | undefined }
  | { type: "definition"; tail: DefinitionTail | undefined }
  | { type: "code" | "table" | "heading" | "underline" | "other" };

interface Finding {
  line: number;
  column: number;
  rule: 1 | 2 | 3;
  message: string;
}

function isBlank(line: string): boolean {
  return BLANK.test(line);
}

function indentLength(line: string): number {
  return INDENT.exec(line)?.[0].length ?? 0;
}

function splitLines(text: string): { lines: string[]; trailingNewline: boolean } {
  const trailingNewline = text.endsWith("\n");
  return { lines: (trailingNewline ? text.slice(0, -1) : text).split("\n"), trailingNewline };
}

function parseItemMarker(line: string, at: number): ItemMarker | undefined {
  const match = ITEM_MARKER.exec(line.slice(at));
  if (!match) return undefined;
  const markerEnd = at + match[0].length;
  const spaces = indentLength(line.slice(markerEnd));
  const empty = markerEnd + spaces === line.length;
  const contentColumn = empty || spaces > 4 ? markerEnd + 1 : markerEnd + spaces;
  return {
    bullet: match[1] !== undefined,
    startsAtOne: match[2] === "1",
    empty,
    contentStart: empty ? line.length : contentColumn,
    contentColumn,
  };
}

function unescapedIndex(text: string, char: string, from: number): number {
  for (let at = from; at < text.length; at++) {
    if (text[at] === "\\") at++;
    else if (text[at] === char) return at;
  }
  return -1;
}

function tableCells(row: string): number {
  const text = row.trim();
  let cells = 1;
  for (let at = unescapedIndex(text, "|", 0); at !== -1; at = unescapedIndex(text, "|", at + 1)) {
    cells++;
  }
  if (text.startsWith("|")) cells--;
  if (text.length > 1 && text.endsWith("|") && !text.endsWith("\\|")) cells--;
  return cells;
}

function definitionTail(rest: string): DefinitionTail | undefined {
  if (rest === "") return "title";
  const closer = TITLE_CLOSERS[rest.charAt(0)];
  return closer !== undefined && unescapedIndex(rest, closer, 1) === -1 ? { closer } : undefined;
}

function frontMatterEnd(lines: readonly string[], closers: "micromark" | "yaml"): number {
  if (!FRONT_MATTER_FENCE.test(lines[0] ?? "")) return -1;
  return lines.findIndex(
    (line, index) =>
      index > 0 &&
      (FRONT_MATTER_FENCE.test(line) || (closers === "yaml" && YAML_DOCUMENT_END.test(line)))
  );
}

function blockStart(
  line: string,
  at: number,
  rel: number,
  inParagraph: boolean,
  interrupts: boolean,
  next: string | undefined
): BlockStart | undefined {
  const rest = line.slice(at);
  if (rel >= 4) return inParagraph ? undefined : { type: "code" };
  const fence = FENCE_OPEN.exec(rest);
  const run = fence?.[1] ?? "";
  if (fence && !(run.startsWith("`") && (fence[2] ?? "").includes("`"))) {
    return { type: "fence", fence: { char: run.charAt(0), length: run.length } };
  }
  if (ATX_HEADING.test(rest)) return { type: "heading" };
  if (interrupts && SETEXT_UNDERLINE.test(rest)) return { type: "underline" };
  if (THEMATIC_BREAK.test(rest)) return { type: "other" };
  const marker = parseItemMarker(line, at);
  if (marker && (!interrupts || (!marker.empty && (marker.bullet || marker.startsAtOne)))) {
    return { type: "item", marker };
  }
  if (rest.startsWith(">")) return { type: "other" };
  const delimiter = next?.trim() ?? "";
  if (
    delimiter.includes("|") &&
    DELIMITER_ROW.test(delimiter) &&
    tableCells(rest) === tableCells(delimiter)
  ) {
    return { type: "table" };
  }
  if (rest.startsWith("<")) {
    const kind = HTML_BLOCKS.find(([opens]) => opens.test(rest));
    if (kind) return { type: "html", end: kind[1].test(rest) ? undefined : kind[1] };
    if (HTML_BLOCK_TAG.test(rest) || (!inParagraph && HTML_TAG_LINE.test(rest))) {
      return { type: "html", end: BLANK };
    }
  }
  const definition = inParagraph ? null : LINK_DEFINITION.exec(rest);
  if (definition) {
    const destination = definition[1];
    const tail = destination === undefined ? "destination" : definitionTail(definition[2] ?? "");
    return { type: "definition", tail };
  }
  return undefined;
}

function scanBlocks(source: readonly string[]): Blocks {
  const lines: LineInfo[] = [];
  const items: ListItem[] = [];
  const open: ListItem[] = [];
  let paragraph: Paragraph | undefined;
  let fence: Fence | undefined;
  let html: RegExp | undefined;
  let definition: DefinitionTail | undefined;
  let table = false;
  const frontMatter = frontMatterEnd(source, "yaml");

  const info = (kind: LineKind, itemStart = false): LineInfo => ({ kind, itemStart });

  const startParagraph = (index: number, continuationIndent: string): LineInfo => {
    paragraph = { first: index, last: index, continuationIndent };
    return { kind: "text", itemStart: false, paragraph };
  };

  const openBlock = (start: Exclude<BlockStart, { type: "item" }>): LineInfo => {
    switch (start.type) {
      case "fence":
        fence = start.fence;
        return info("fence");
      case "html":
        html = start.end;
        return info("html");
      case "definition":
        definition = start.tail;
        return info("other");
      case "table":
        table = true;
        return info("table");
      case "code":
      case "heading":
        return info(start.type);
      default:
        return info("other");
    }
  };

  const openItems = (
    index: number,
    line: string,
    first: ItemMarker,
    next: string | undefined
  ): LineInfo => {
    let marker = first;
    for (;;) {
      const item = { first: index, last: index, contentColumn: marker.contentColumn };
      open.push(item);
      items.push(item);
      if (marker.empty) return info("other", true);
      const at = marker.contentStart + indentLength(line.slice(marker.contentStart));
      const inner = blockStart(line, at, at - marker.contentColumn, false, false, next);
      if (inner?.type === "item") {
        marker = inner.marker;
        continue;
      }
      if (inner) return { ...openBlock(inner), itemStart: true };
      return { ...startParagraph(index, " ".repeat(marker.contentColumn)), itemStart: true };
    }
  };

  const blockLine = (index: number, line: string, next: string | undefined): LineInfo => {
    const at = indentLength(line);
    let matched = 0;
    while (matched < open.length && at >= (open[matched]?.contentColumn ?? 0)) matched++;
    const container = open[matched - 1]?.contentColumn ?? 0;
    const inParagraph = paragraph !== undefined;
    const start = blockStart(
      line,
      at,
      at - container,
      inParagraph,
      inParagraph && matched === open.length,
      next
    );
    if (
      table &&
      (start === undefined || start.type === "code" || DELIMITER_ROW.test(line.trim()))
    ) {
      return info("table");
    }
    if (start === undefined) {
      if (paragraph) {
        paragraph.last = index;
        return { kind: "text", itemStart: false, paragraph };
      }
      open.length = matched;
      return startParagraph(index, open.length > 0 ? line.slice(0, at) : "");
    }
    if (start.type === "underline" && paragraph) {
      for (let n = paragraph.first; n <= paragraph.last; n++) {
        lines[n] = info("other", lines[n]?.itemStart);
      }
    }
    if (!(start.type === "table" && inParagraph)) open.length = matched;
    paragraph = undefined;
    table = false;
    return start.type === "item" ? openItems(index, line, start.marker, next) : openBlock(start);
  };

  const continuesDefinition = (tail: DefinitionTail, line: string): boolean => {
    const text = line.trim();
    definition = undefined;
    if (tail === "destination") {
      definition = definitionTail(LINK_DESTINATION.exec(text)?.[1] ?? "");
      return true;
    }
    if (tail === "title") {
      const closer = TITLE_CLOSERS[text.charAt(0)];
      if (closer === undefined) return false;
      const end = unescapedIndex(text, closer, 1);
      if (end === -1) definition = { closer };
      return end === -1 || isBlank(text.slice(end + 1));
    }
    if (unescapedIndex(text, tail.closer, 0) === -1) definition = tail;
    return true;
  };

  for (const [index, line] of source.entries()) {
    if (index <= frontMatter) {
      lines.push(info("other"));
      continue;
    }
    const innermost = open.at(-1);
    if (
      (fence || html) &&
      innermost &&
      !isBlank(line) &&
      indentLength(line) < innermost.contentColumn
    ) {
      fence = undefined;
      html = undefined;
    }
    if (fence) {
      const run = FENCE_CLOSE.exec(line)?.[1] ?? "";
      const fenceIndent = indentLength(line) - (innermost?.contentColumn ?? 0);
      if (fenceIndent <= 3 && run.startsWith(fence.char) && run.length >= fence.length) {
        fence = undefined;
      }
      lines.push(info("fence"));
    } else if (html && (html !== BLANK || !isBlank(line))) {
      if (html.test(line)) html = undefined;
      lines.push(info("html"));
    } else if (isBlank(line)) {
      paragraph = undefined;
      html = undefined;
      definition = undefined;
      table = false;
      lines.push(info("blank"));
    } else if (definition !== undefined && continuesDefinition(definition, line)) {
      lines.push(info("other"));
    } else {
      lines.push(blockLine(index, line, source[index + 1]));
    }
    if (!isBlank(line)) for (const item of open) item.last = index;
  }
  return { lines, items, verbatimFrom: markVerbatim(source, lines, frontMatter + 1) };
}

function markVerbatim(
  source: readonly string[],
  lines: LineInfo[],
  from: number
): VerbatimFrom | undefined {
  for (let first = from; first < lines.length; ) {
    const info = lines[first];
    let last = info?.paragraph?.last ?? first;
    if (info?.paragraph === undefined) {
      while (lines[last + 1]?.kind === info?.kind && lines[last + 1]?.itemStart === false) last++;
    }
    if (info?.kind !== "fence" && info?.kind !== "code") {
      const text = source.slice(first, last + 1).join("\n");
      const html: [number, number][] = [];
      if (info?.kind === "html") html.push([0, text.length]);
      else proseMask(text, html);
      for (const [start, end] of html) {
        const match = VERBATIM_OPEN.exec(text.slice(start, end));
        if (match === null) continue;
        for (const line of lines.slice(first)) line.verbatim = true;
        const at = start + match.index;
        const line = first + text.slice(0, at).split("\n").length - 1;
        const [, name = ""] = match;
        return { line, tag: `<${name.toLowerCase()}>` };
      }
    }
    first = last + 1;
  }
  return undefined;
}

function warnVerbatim(path: string, from: VerbatimFrom | undefined): void {
  if (from === undefined) return;
  process.stderr.write(
    `${path}:${from.line + 1}: warning: ${from.tag} opens a verbatim element; from this block to the end of the file, R1 and R2 are not checked and --write changes nothing\n`
  );
}

function findBacktickRun(line: string, from: number, length: number): number {
  let at = from;
  while (at < line.length) {
    if (line[at] !== "`") {
      at++;
      continue;
    }
    const run = backtickRunLength(line, at);
    if (run === length) return at;
    at += run;
  }
  return -1;
}

function backtickRunLength(line: string, at: number): number {
  let end = at;
  while (line[end] === "`") end++;
  return end - at;
}

function destinationEnd(line: string, from: number): number {
  let depth = 0;
  for (let at = from; at < line.length; at++) {
    const char = line[at];
    if (char === "\\") at++;
    else if (char === "(") depth++;
    else if (char === ")") {
      if (depth === 0) return at;
      depth--;
    }
  }
  return -1;
}

function htmlEnd(text: string, from: number): number {
  OPEN_TAG.lastIndex = from;
  if (OPEN_TAG.test(text)) return OPEN_TAG.lastIndex;
  for (const construct of INLINE_HTML) {
    construct.lastIndex = from;
    if (construct.test(text)) return construct.lastIndex;
  }
  return -1;
}

function proseMask(text: string, html?: [number, number][]): boolean[] {
  const prose = new Array<boolean>(text.length).fill(true);
  let at = 0;
  while (at < text.length) {
    const char = text[at];
    if (char === "\\") {
      at += 2;
    } else if (char === "`") {
      const run = backtickRunLength(text, at);
      const close = findBacktickRun(text, at + run, run);
      const end = close === -1 ? at + run : close + run;
      if (close !== -1) prose.fill(false, at, end);
      at = end;
    } else if (char === "<") {
      const end = htmlEnd(text, at);
      if (end === -1) {
        at++;
      } else {
        prose.fill(false, at, end);
        html?.push([at, end]);
        at = end;
      }
    } else if (char === "]" && text[at + 1] === "(") {
      const end = destinationEnd(text, at + 2);
      if (end === -1) {
        at++;
      } else {
        prose.fill(false, at + 2, end);
        at = end;
      }
    } else {
      at++;
    }
  }
  return prose;
}

interface Masked {
  text: string;
  prose: boolean[];
}

function startsBlock(text: string): boolean {
  return (
    CONTINUATION_BLOCK_START.test(text) ||
    RULE_LIKE_LINE.test(text) ||
    HTML_BLOCKS.some(([opens]) => opens.test(text)) ||
    HTML_BLOCK_TAG.test(text) ||
    HTML_TAG_LINE.test(text)
  );
}

function sentenceBreaks(line: string, prose = proseMask(line)): number[] {
  const breaks: number[] = [];
  for (let mark = 0; mark < line.length; mark++) {
    if (!prose[mark] || !SENTENCE_MARKS.includes(line.charAt(mark))) continue;
    let space = mark + 1;
    while (prose[space] && SENTENCE_CLOSERS.includes(line.charAt(space))) space++;
    if (line[space] !== " " || !prose[space]) continue;
    const tag =
      line[space + 1] === "<" && !prose[space + 1] && /[A-Za-z]/.test(line.charAt(space + 2));
    if (!tag && !SENTENCE_START.test(line.slice(space + 1, space + 3))) continue;
    const lineEnd = line.indexOf("\n", space);
    const rest = line.slice(space + 1, lineEnd === -1 ? line.length : lineEnd);
    if (startsBlock(rest)) continue;
    const sentence = line.slice(line.lastIndexOf("\n", mark) + 1, mark + 1);
    const abbreviation = ABBREVIATIONS.find((word) => sentence.endsWith(word));
    const before = sentence.charAt(sentence.length - (abbreviation?.length ?? 0) - 1);
    if (abbreviation !== undefined && !LETTER_OR_DIGIT.test(before)) continue;
    if (LIST_MARKER_PREFIX.test(sentence) || EMPHASIS_LABEL.test(sentence)) continue;
    const lowercase = /[a-z]/.test(line.charAt(space + 1));
    if (lowercase && (!/^\.[*_]*$/.test(line.slice(mark, space)) || sentence.endsWith(".."))) {
      continue;
    }
    breaks.push(space);
  }
  return breaks;
}

function longLineBreaks({ text, prose }: Masked): number[] {
  const breaks: number[] = [];
  for (let space = 1; space < text.length - 1; space++) {
    if (text[space] !== " " || !prose[space] || !prose[space - 1]) continue;
    const before = text.charAt(space - 1);
    const after = text.charAt(space + 1);
    const afterClause = (before === ";" || before === ":") && after !== " " && after !== "\t";
    const beforeDash = after === "—" && before !== " " && before !== "\t" && before !== "\\";
    if (afterClause || beforeDash) breaks.push(space);
  }
  return breaks;
}

function cutLine(line: Masked, cuts: readonly number[]): Masked[] {
  let kept = [...cuts];
  for (;;) {
    const pieces = [0, ...kept.map((cut) => cut + 1)].map((start, n) => {
      const end = kept[n] ?? line.text.length;
      return { text: line.text.slice(start, end), prose: line.prose.slice(start, end) };
    });
    const bad = pieces.findIndex((piece, n) => n > 0 && startsBlock(piece.text));
    if (bad === -1) return pieces;
    kept = kept.filter((_, n) => n !== bad - 1);
  }
}

function wrapLongLine(line: Masked, indent: string): string[] {
  const { text } = line;
  if (text.length <= MAX_LINE) return [text];
  const lead = indentLength(text);
  const cuts: number[] = [];
  let start = lead;
  for (const cut of longLineBreaks(line)) {
    if ((start === lead ? lead : indent.length) + text.length - start <= MAX_LINE) break;
    const rest = text.slice(cut + 1);
    if (cut - start >= MIN_PART && rest.length >= MIN_PART && !startsBlock(rest)) {
      cuts.push(cut);
      start = cut + 1;
    }
  }
  return cutLine(line, cuts).map((piece, n) => (n === 0 ? piece.text : indent + piece.text));
}

function joinParagraph(source: readonly string[]): Masked[] {
  const mask = proseMask(source.join("\n"));
  const logical: Masked[] = [];
  let offset = 0;
  for (const [n, line] of source.entries()) {
    const prose = mask.slice(offset, offset + line.length);
    const lineBreak = offset - 1;
    offset += line.length + 1;
    const previous = logical.at(-1);
    const indent = indentLength(line);
    const above = source[n - 1] ?? "";
    if (
      previous === undefined ||
      HARD_BREAK.test(previous.text) ||
      mask[lineBreak] !== true ||
      startsBlock(line.slice(indent)) ||
      TASK_BOX_LINE.test(above) ||
      HTML_TAG_LINE.test(above.trimStart()) ||
      RULE_LIKE_LINE.test(above)
    ) {
      logical.push({ text: line, prose });
      continue;
    }
    const kept = previous.text.replace(/[ \t]+$/, "");
    previous.text = `${kept} ${line.slice(indent)}`;
    previous.prose = [...previous.prose.slice(0, kept.length), true, ...prose.slice(indent)];
  }
  return logical;
}

function needsBlankBefore(
  lines: readonly string[],
  info: LineInfo | undefined,
  index: number
): boolean {
  return (
    info?.itemStart === true &&
    info.verbatim !== true &&
    index > 0 &&
    !isBlank(lines[index - 1] ?? "")
  );
}

interface ParagraphBreaks {
  paragraph: Paragraph;
  source: string[];
  joined: string;
  breaks: number[];
}

function paragraphBreaks(
  lines: readonly string[],
  info: LineInfo | undefined,
  index: number
): ParagraphBreaks | undefined {
  const paragraph = info?.paragraph;
  if (paragraph?.first !== index || info?.verbatim === true) return undefined;
  const source = lines.slice(paragraph.first, paragraph.last + 1);
  const joined = source.join("\n");
  return { paragraph, source, joined, breaks: sentenceBreaks(joined) };
}

function relayout(text: string, blocks: Blocks): string {
  const { lines, trailingNewline } = splitLines(text);
  const out: string[] = [];
  for (let index = 0; index < lines.length; index++) {
    const info = blocks.lines[index];
    if (needsBlankBefore(lines, info, index)) out.push("");
    const r1 = paragraphBreaks(lines, info, index);
    if (r1 !== undefined && r1.breaks.length > 0) {
      const { paragraph, source } = r1;
      const indent = paragraph.continuationIndent;
      const margin = new Array<boolean>(indent.length).fill(true);
      for (const logical of joinParagraph(source)) {
        const sentences = cutLine(logical, sentenceBreaks(logical.text, logical.prose));
        for (const [n, sentence] of sentences.entries()) {
          const line =
            n === 0
              ? sentence
              : { text: indent + sentence.text, prose: [...margin, ...sentence.prose] };
          out.push(...wrapLongLine(line, indent));
        }
      }
      index = paragraph.last;
      continue;
    }
    out.push(lines[index] ?? "");
  }
  return out.join("\n") + (trailingNewline ? "\n" : "");
}

function foldedDifference(before: string, after: string): string | undefined {
  const a = before.replace(WHITESPACE_RUN, " ");
  const b = after.replace(WHITESPACE_RUN, " ");
  if (a === b) return undefined;
  let at = 0;
  while (a[at] === b[at]) at++;
  const show = (text: string) => JSON.stringify(text.slice(Math.max(0, at - 20), at + 40));
  return `first difference at folded offset ${at}: ${show(a)} became ${show(b)}`;
}

const TEXT_PARENTS: Record<string, true> = {
  paragraph: true,
  heading: true,
  tableCell: true,
  emphasis: true,
  strong: true,
  delete: true,
  link: true,
  linkReference: true,
};

interface ParsedNode {
  type: string;
  value?: string;
  children?: ParsedNode[];
  position?: { start: { line: number } } | undefined;
}

function renderedForm(node: ParsedNode, inText: boolean, exact: boolean): unknown {
  const form: Record<string, unknown> = {};
  const childrenInText = inText || TEXT_PARENTS[node.type] === true;
  for (const [key, value] of Object.entries(node)) {
    if (key === "position") continue;
    if (key === "spread" && (node.type === "list" || node.type === "listItem")) continue;
    if (key === "children") {
      form.children = node.children?.map((child) => renderedForm(child, childrenInText, exact));
    } else if (
      ((key === "value" && node.type === "text") || key === "alt") &&
      inText &&
      !exact &&
      typeof value === "string"
    ) {
      form[key] = value.replace(WHITESPACE_RUN, " ");
    } else {
      form[key] = value;
    }
  }
  return form;
}

function exactBlocks(blocks: readonly ParsedNode[]): boolean[] {
  const opens = (node: ParsedNode): boolean =>
    (node.type === "html" && VERBATIM_OPEN.test(node.value ?? "")) ||
    (node.children ?? []).some(opens);
  const first = blocks.findIndex(opens);
  return blocks.map((_, n) => first !== -1 && n >= first);
}

type Parse = (text: string) => ParsedNode[];

async function loadParser(): Promise<Parse | undefined> {
  let installed = false;
  for (let directory = import.meta.dir; !installed; directory = dirname(directory)) {
    installed = existsSync(join(directory, "node_modules", "mdast-util-from-markdown"));
    if (dirname(directory) === directory) break;
  }
  let failure = "";
  if (installed) {
    try {
      const [markdown, gfmMarkdown, gfmSyntax, matterMarkdown, matterSyntax] = await Promise.all([
        import("mdast-util-from-markdown"),
        import("mdast-util-gfm"),
        import("micromark-extension-gfm"),
        import("mdast-util-frontmatter"),
        import("micromark-extension-frontmatter"),
      ]);
      const gfmOptions = {
        extensions: [gfmSyntax.gfm()],
        mdastExtensions: [gfmMarkdown.gfmFromMarkdown()],
      };
      const matterOptions = {
        extensions: [...gfmOptions.extensions, matterSyntax.frontmatter(["yaml"])],
        mdastExtensions: [
          ...gfmOptions.mdastExtensions,
          matterMarkdown.frontmatterFromMarkdown(["yaml"]),
        ],
      };
      return (text) =>
        markdown.fromMarkdown(
          text,
          frontMatterEnd(splitLines(text).lines, "micromark") === -1 ? gfmOptions : matterOptions
        ).children;
    } catch (error) {
      failure = `\n${error instanceof Error ? error.message : String(error)}`;
    }
  }
  process.stderr.write(`${PARSER_MISSING}${failure}\n`);
  return undefined;
}

function renderDifference(parse: Parse, before: string, after: string): string | undefined {
  const blocksBefore = parse(before);
  const blocksAfter = parse(after);
  const exactBefore = exactBlocks(blocksBefore);
  const exactAfter = exactBlocks(blocksAfter);
  for (let n = 0; n < Math.max(blocksBefore.length, blocksAfter.length); n++) {
    const was = blocksBefore[n];
    const now = blocksAfter[n];
    const exact = exactBefore[n] === true || exactAfter[n] === true;
    if (
      was !== undefined &&
      now !== undefined &&
      JSON.stringify(renderedForm(was, false, exact)) ===
        JSON.stringify(renderedForm(now, false, exact))
    ) {
      continue;
    }
    const where = was?.position
      ? `the block at line ${was.position.start.line}`
      : `a block past the end, at line ${now?.position?.start.line} of the rewrite`;
    return `${where} would render differently (a ${was?.type ?? "nothing"} became a ${now?.type ?? "nothing"})`;
  }
  return undefined;
}

function lineBefore(before: string, after: string, at: number): number {
  let skip = 0;
  for (let n = 0; n < at; n++) if (!WHITESPACE_CHAR.test(after.charAt(n))) skip++;
  let line = 0;
  for (let n = 0; n < before.length; n++) {
    const char = before.charAt(n);
    if (char === "\n") line++;
    else if (!WHITESPACE_CHAR.test(char) && skip-- === 0) break;
  }
  return line;
}

function writeRefusals(parse: Parse, text: string, blocks: Blocks, next: string): string[] {
  const refusals: string[] = [];
  if (next !== text) {
    const difference = foldedDifference(text, next);
    if (difference !== undefined) {
      return [`the re-layout would change more than whitespace (${difference})`];
    }
    const rendering = renderDifference(parse, text, next);
    if (rendering !== undefined) refusals.push(rendering);
  }
  const { lines } = splitLines(next);
  const starts = [0];
  for (const line of lines) starts.push((starts.at(-1) ?? 0) + line.length + 1);
  for (const { line, column, rule, message } of check(
    next,
    next === text ? blocks : scanBlocks(lines)
  )) {
    const onDisk = next === text ? line : lineBefore(text, next, (starts[line] ?? 0) + column);
    refusals.push(`line ${onDisk + 1} would fail R${rule}: ${message}`);
  }
  return refusals;
}

function screenRows(lines: readonly string[]): number {
  return lines.reduce((rows, line) => rows + Math.max(1, Math.ceil(line.length / SCREEN_WIDTH)), 0);
}

function excerpt(line: string, at: number): string {
  const start = Math.max(0, at - 40);
  const end = Math.min(line.length, start + 80);
  return `${start > 0 ? "…" : ""}${line.slice(start, end).trim()}${end < line.length ? "…" : ""}`;
}

function check(text: string, blocks: Blocks): Finding[] {
  const { lines } = splitLines(text);
  const findings: Finding[] = [];
  for (const [index, line] of lines.entries()) {
    const info = blocks.lines[index];
    if (info === undefined) continue;
    if (needsBlankBefore(lines, info, index)) {
      findings.push({ line: index, column: 0, rule: 2, message: excerpt(line, 0) });
    }
    if (info.kind === "fence" || info.kind === "code") continue;
    const paragraph = info.paragraph;
    const read = info.verbatim !== true;
    const r1 = paragraphBreaks(lines, info, index);
    if (paragraph === undefined) {
      const prose = read && info.kind === "heading";
      for (const space of prose ? sentenceBreaks(line) : []) {
        findings.push({ line: index, column: space - 1, rule: 1, message: excerpt(line, space) });
      }
    } else if (r1 !== undefined) {
      const { source, joined, breaks } = r1;
      for (const space of breaks) {
        const row = joined.slice(0, space).split("\n").length - 1;
        const column = space - (joined.lastIndexOf("\n", space) + 1);
        const message = excerpt(source[row] ?? "", column);
        findings.push({ line: index + row, column: column - 1, rule: 1, message });
      }
    }
    if (info.kind === "table") {
      const rows = screenRows([line]);
      if (rows > MAX_SCREEN_ROWS) {
        findings.push({
          line: index,
          column: 0,
          rule: 3,
          message: `${rows} screen rows: ${excerpt(line, 0)}`,
        });
      }
    }
  }
  const owners = new Array<ListItem | undefined>(lines.length).fill(undefined);
  for (const item of blocks.items) owners.fill(item, item.first, item.last + 1);
  for (const item of blocks.items) {
    for (let index = item.first - 1; index >= 0 && isBlank(lines[index] ?? ""); index--) {
      owners[index] = undefined;
    }
  }
  const own = new Map<ListItem, number>();
  for (const [index, line] of lines.entries()) {
    const owner = owners[index];
    if (owner) own.set(owner, (own.get(owner) ?? 0) + screenRows([line]));
  }
  for (const [item, rows] of own) {
    if (rows > MAX_SCREEN_ROWS) {
      const message = `${rows} screen rows: ${excerpt(lines[item.first] ?? "", 0)}`;
      findings.push({ line: item.first, column: 0, rule: 3, message });
    }
  }
  return findings.sort((a, b) => a.line - b.line || a.rule - b.rule);
}

async function readBytes(path: string): Promise<Uint8Array | undefined> {
  try {
    return await readFile(path);
  } catch (error) {
    process.stderr.write(`${path}: ${error instanceof Error ? error.message : String(error)}\n`);
    return undefined;
  }
}

const LENIENT_UTF8 = new TextDecoder("utf-8");
const STRICT_UTF8 = new TextDecoder("utf-8", { fatal: true });
const BYTE_ORDER_MARK = "\uFEFF";

function hasByteOrderMark(bytes: Uint8Array): boolean {
  return bytes[0] === 0xef && bytes[1] === 0xbb && bytes[2] === 0xbf;
}

async function readText(path: string): Promise<string | undefined> {
  const bytes = await readBytes(path);
  return bytes === undefined ? undefined : LENIENT_UTF8.decode(bytes);
}

async function checkFiles(paths: readonly string[]): Promise<number> {
  let status = 0;
  for (const path of paths) {
    const text = await readText(path);
    if (text === undefined) {
      status = 2;
      continue;
    }
    const blocks = scanBlocks(splitLines(text).lines);
    warnVerbatim(path, blocks.verbatimFrom);
    for (const finding of check(text, blocks)) {
      process.stdout.write(`${path}:${finding.line + 1}: R${finding.rule}: ${finding.message}\n`);
      status = Math.max(status, 1);
    }
  }
  return status;
}

const ODD_WHITESPACE = /[\v\f\r\uFEFF]/;

async function writeFiles(paths: readonly string[]): Promise<number> {
  const parse = await loadParser();
  if (parse === undefined) return 2;
  let status = 0;
  for (const path of paths) {
    const bytes = await readBytes(path);
    if (bytes === undefined) {
      status = 2;
      continue;
    }
    let text: string;
    try {
      text = STRICT_UTF8.decode(bytes);
    } catch {
      process.stderr.write(`${path}: refusing to write: the file is not valid UTF-8\n`);
      status = 2;
      continue;
    }
    const odd = ODD_WHITESPACE.exec(text);
    if (odd !== null) {
      const line = text.slice(0, odd.index).split("\n").length;
      process.stderr.write(
        `${path}: refusing to write: line ${line} holds a vertical tab, a form feed, a carriage return or a byte order mark\n`
      );
      status = 2;
      continue;
    }
    const blocks = scanBlocks(splitLines(text).lines);
    const next = relayout(text, blocks);
    warnVerbatim(path, blocks.verbatimFrom);
    const refusals = writeRefusals(parse, text, blocks, next);
    for (const refusal of refusals) {
      process.stderr.write(`${path}: refusing to write: ${refusal}\n`);
      status = 2;
    }
    if (refusals.length === 0 && next !== text) {
      await writeFile(path, hasByteOrderMark(bytes) ? BYTE_ORDER_MARK + next : next);
    }
  }
  return status;
}

if (import.meta.main) {
  for (const stream of [process.stdout, process.stderr]) {
    stream.on("error", (error: NodeJS.ErrnoException) => {
      if (error.code !== "EPIPE") throw error;
    });
  }
  const args = process.argv.slice(2);
  const write = args[0] === "--write";
  const paths = write ? args.slice(1) : args;
  if (paths.length === 0 || paths.some((path) => path.startsWith("-"))) {
    process.stderr.write(USAGE);
    process.exitCode = 2;
  } else {
    process.exitCode = write ? await writeFiles(paths) : await checkFiles(paths);
  }
}
