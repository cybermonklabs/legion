/**
 * The one Markdown engine of this process, for every reader and every writer of Markdown that the
 * Envoy hosts run: the `dispatch` command, the Oh My Pi plugins, and the Claude Code and Codex
 * plugins with their hooks. It is the assembly of `@legion/proof-editor/headless` that Dispatch's
 * server and browser read and write with, built once when this module loads and reused by every
 * call. A reader here takes its facts (where a picture, a code block or a question block stands,
 * what a block's opening line writes) from the engine's syntax tree, and a writer builds a
 * document and writes it through the engine's serializer, so no code beside the engine reads
 * Markdown grammar or writes Markdown by hand.
 *
 * The assembly is built once, holding the typed blocks of this build's block schema
 * (`pmdoc/schema/blocks.json`, the file the server of the same build embeds) as the live editor
 * holds them, so a text that holds a typed block is read into a document and written as one. Its
 * syntax reads take no typed-block step (`parseSyntax`'s `typedBlocks: "none"`), as the server's
 * reader of a document's question blocks takes none (pmdoc.QuestionBlocks): every container
 * directive stays a directive with every attribute its opening line writes.
 */
import type { BlockSchema } from "@legion/contracts";
import type { SnippetSegment } from "@legion/contracts/dispatch-snippet";
import {
  comparableLines,
  isPictureAddress,
  type TextRange,
} from "@legion/contracts/dispatch-text-rules";
import { goTrimSpace } from "@legion/contracts/go-blank";
import {
  askBlockNodes,
  createHeadlessProof,
  type DirectiveAttributesFacts,
} from "@legion/proof-editor/headless";
import manifest from "../../envoy/internal/dispatch/pmdoc/schema/blocks.json" with { type: "json" };

/** The block schema this build was made with. The JSON import is typed by its literal shape, which
 *  names an enum's choices as plain strings; the shape is `BlockSchema`, which the server holds
 *  the file to. */
const blockSchema = manifest as unknown as BlockSchema;

const documentEngine = await createHeadlessProof({
  blockId: null,
  blockSchema,
  typedBlocks: "live",
});

/** One line's prefix of one block quote, as the parse records it (`QuotePrefixFacts` of the
 *  engine's syntax facts): from its `>` to past the space or tab it takes. */
interface QuotePrefix {
  readonly start: number;
  readonly end: number;
}

/** One node of a syntax tree the engine read, as far as a reader here walks it: its mdast type,
 *  the fields of mdast's own a reader asks, the facts the parse recorded beside them (the engine's
 *  `SyntaxFacts`: `resource` on a link or picture written with its address, `fence` on a fenced
 *  code block, `quotePrefixes` on the root), and where it stands, as UTF-16 offsets into the text
 *  read. A node the parse's plugins made carries no position. */
export interface MarkdownNode {
  readonly type: string;
  readonly name?: string;
  readonly value?: string;
  readonly url?: string;
  readonly lang?: string | null;
  readonly checked?: boolean | null;
  readonly depth?: number;
  readonly attributes?: Readonly<Record<string, string | null | undefined>>;
  readonly data?: {
    readonly resource?: object;
    readonly fence?: { readonly closed: boolean };
    readonly quotePrefixes?: readonly QuotePrefix[];
    readonly directiveLabel?: boolean;
    readonly directiveAttributes?: DirectiveAttributesFacts;
  };
  readonly position?: {
    readonly start: { readonly offset: number };
    readonly end: { readonly offset: number };
  };
  readonly children?: readonly MarkdownNode[];
}

/** A text the engine read: the text its tree's offsets count into, and the tree. */
export interface MarkdownReading {
  readonly source: string;
  readonly root: MarkdownNode;
}

/**
 * `markdown` read by the one engine, a front matter it opens with read as front matter only where
 * `frontMatter` is set. For a whole text (`wholeText`), the engine drops one leading U+FEFF before
 * it counts offsets, so `source` drops that one mark while `input` keeps it and a second mark
 * stays text; for a piece (`wholeText` false), a leading U+FEFF is read behind a line feed so it
 * stays the first line's character. A read that takes no front matter reads a leading `---` behind
 * a line ending too, so it reads as it reads anywhere after a document's start, as the server
 * reads such a text (pmdoc's readMarkdown); `source` then holds that line ending.
 */
export function readMarkdown(
  markdown: string,
  frontMatter = true,
  wholeText = true
): MarkdownReading {
  const marked = markdown.startsWith("\ufeff");
  let input = marked && !wholeText ? `\n${markdown}` : markdown;
  let source = marked && wholeText ? markdown.slice(1) : input;
  if (!frontMatter && /^---[ \t]*(?:\r?\n|\r|$)/.test(source)) {
    input = `\n${source}`;
    source = input;
  }
  // `parseSyntax` answers mdast's root, whose node types this package does not depend on; a
  // reader here walks it by the fields `MarkdownNode` names.
  const root = documentEngine.parseSyntax(
    input,
    "space",
    "refuse",
    "none"
  ) as unknown as MarkdownNode;
  return { source, root };
}

/** Calls `visit` on `node` and on every node under it, in document order, with how many block
 *  quotes stand around each. */
function walk(
  node: MarkdownNode,
  visit: (node: MarkdownNode, quotes: number) => void,
  quotes = 0
): void {
  visit(node, quotes);
  const inside = node.type === "blockquote" ? quotes + 1 : quotes;
  for (const child of node.children ?? []) walk(child, visit, inside);
}

/** A picture of Dispatch a text shows: its address, and where its syntax stands in the text. */
export interface Picture extends TextRange {
  readonly address: string;
}

/**
 * Each picture of Dispatch `reading` shows, in order: an image written with its address inline
 * (its `resource` fact) whose address is a picture's (`isPictureAddress`). A picture written in
 * code is code, and an image whose address a reference definition gives is no picture line.
 */
function picturesOf(reading: MarkdownReading): Picture[] {
  const found: Picture[] = [];
  walk(reading.root, (node) => {
    const at = node.position;
    if (node.type !== "image" || node.data?.resource === undefined || at === undefined) return;
    if (node.url !== undefined && isPictureAddress(node.url)) {
      found.push({ address: node.url, start: at.start.offset, end: at.end.offset });
    }
  });
  return found;
}

/** The pictures of Dispatch `text` shows, in order (`picturesOf`), each with where it stands in
 *  `text` less a leading U+FEFF. */
export function pictures(text: string): Picture[] {
  return picturesOf(readMarkdown(text));
}

/** The lines a person's message is compared by (`comparableLines` of `@legion/contracts`), its
 *  pictures read by the engine. */
export function comparableLinesOf(text: string): string[] {
  const reading = readMarkdown(text);
  return comparableLines(reading.source, picturesOf(reading));
}

/**
 * Where the fenced code block that `markdown` opens with at `from` stands in `markdown`, as the
 * engine reads `markdown.slice(from)`: a block whose fence is backticks with no info string, whose
 * closing fence the text holds, and that holds code. Undefined where the text there opens with no
 * such block. It is the fact `completedShellOutput` (`@legion/contracts/agent-stream`) takes.
 */
export function openingFence(markdown: string, from = 0): TextRange | undefined {
  const text = markdown.slice(from);
  const reading = readMarkdown(text, false);
  const block = reading.root.children?.[0];
  const at = block?.position;
  if (reading.source !== text || block?.type !== "code" || at === undefined) return undefined;
  if (at.start.offset !== 0 || !text.startsWith("`")) return undefined;
  if (block.data?.fence?.closed !== true || (block.lang ?? null) !== null) return undefined;
  return block.value === "" ? undefined : { start: from, end: from + at.end.offset };
}

/** The attributes `node`'s opening line writes, each value as the engine read it. */
function writtenAttributes(node: MarkdownNode): Record<string, string> {
  const attributes: Record<string, string> = {};
  for (const [name, value] of Object.entries(node.attributes ?? {})) {
    if (typeof value === "string") attributes[name] = value;
  }
  return attributes;
}

/** A question block a text holds: the id its opening line names, every attribute that line
 *  writes with its character references read back, and what the block holds as written. */
export interface QuestionBlock {
  readonly id: string | undefined;
  readonly attributes: Readonly<Record<string, string>>;
  readonly text: string;
}

/**
 * Each question block of `markdown` in document order (`askBlockNodes` of the engine, the one
 * reader of which node is a question block), a front matter it opens with read as front matter
 * where `frontMatter` is set, and one leading U+FEFF dropped only for a whole text (`wholeText`).
 * A block's `text` is its source from its first child to its last, the label its opening line
 * writes left out, each later line past the containers around the block (the marker of each block
 * quote around it, `quotePrefixes`, then as many columns of its indentation as the opening line
 * stands past them), trimmed as Go's `strings.TrimSpace` trims, as the server trims a question
 * (parseAskBlock).
 */
export function questionBlocks(
  markdown: string,
  frontMatter = true,
  wholeText = true
): QuestionBlock[] {
  const reading = readMarkdown(markdown, frontMatter, wholeText);
  const prefixes = reading.root.data?.quotePrefixes ?? [];
  const quotesAround = new Map<MarkdownNode, number>();
  walk(reading.root, (node, quotes) => {
    if (node.type === "containerDirective") quotesAround.set(node, quotes);
  });
  return askBlockNodes(reading.root, blockSchema).map((node) => {
    const attributes = writtenAttributes(node);
    const { id } = attributes;
    const text = blockText(reading.source, node, prefixes, quotesAround.get(node) ?? 0);
    return {
      id: id === undefined || id === "" ? undefined : id,
      attributes,
      text: goTrimSpace(text),
    };
  });
}

/** `node`'s content as written (`questionBlocks`): `quotes` block quotes stand around it, and
 *  `prefixes` is every quote prefix of `source`, in order. */
function blockText(
  source: string,
  node: MarkdownNode,
  prefixes: readonly QuotePrefix[],
  quotes: number
): string {
  const content = (node.children ?? []).filter((child) => child.data?.directiveLabel !== true);
  const placed = content.flatMap((child) => (child.position === undefined ? [] : [child.position]));
  const from = placed[0]?.start.offset;
  const to = placed[placed.length - 1]?.end.offset;
  const opened = node.position?.start.offset;
  if (from === undefined || to === undefined || opened === undefined) return "";
  // What [start, end) of one line holds past the markers of the quotes around the block: the
  // line's first `quotes` prefixes, found by a binary search for the first one at or past `start`.
  const pastQuotes = (start: number, end: number): string => {
    let low = 0;
    let high = prefixes.length;
    while (low < high) {
      const middle = (low + high) >> 1;
      if ((prefixes[middle]?.start ?? end) < start) low = middle + 1;
      else high = middle;
    }
    let kept = "";
    let at = start;
    for (let taken = 0; taken < quotes; taken++) {
      const prefix = prefixes[low + taken];
      if (prefix === undefined || prefix.start >= end) break;
      kept += source.slice(at, prefix.start);
      at = Math.min(prefix.end, end);
    }
    return kept + source.slice(at, end);
  };
  let lineStart = opened;
  while (lineStart > 0 && !"\n\r".includes(source.charAt(lineStart - 1))) lineStart--;
  const indent = columns(pastQuotes(lineStart, opened));
  const lines: string[] = [];
  for (let start = from; ; ) {
    let end = start;
    while (end < to && !"\n\r".includes(source.charAt(end))) end++;
    lines.push(
      start === from ? source.slice(start, end) : pastIndent(pastQuotes(start, end), indent)
    );
    if (end >= to) break;
    start = end + (source.startsWith("\r\n", end) ? 2 : 1);
  }
  return lines.join("\n");
}

/** How many columns `text` spans, a tab reaching the next multiple of four. */
function columns(text: string): number {
  let column = 0;
  for (const char of text) column = char === "\t" ? column + 4 - (column % 4) : column + 1;
  return column;
}

/** `line` past at most `indent` columns of its leading spaces and tabs. */
function pastIndent(line: string, indent: number): string {
  let column = 0;
  let at = 0;
  for (; at < line.length && column < indent; at++) {
    const char = line.charAt(at);
    if (char === " ") column += 1;
    else if (char === "\t") column += 4 - (column % 4);
    else break;
  }
  return line.slice(at);
}

/** A typed block a text holds: its type, the name its opening line writes, and every attribute
 *  that line writes, each value with its character references read back. */
export interface TypedBlock {
  readonly type: string;
  readonly attributes: Readonly<Record<string, string>>;
}

/** Each typed block of `markdown` in document order, as the engine reads its blocks: a container
 *  directive, outside code and outside the front matter a document opens with. */
export function typedBlocks(markdown: string): TypedBlock[] {
  const found: TypedBlock[] = [];
  walk(readMarkdown(markdown).root, (node) => {
    if (node.type === "containerDirective" && node.name !== undefined) {
      found.push({ type: node.name, attributes: writtenAttributes(node) });
    }
  });
  return found;
}

/** One attribute as it is written, under the name the parser reads it by. */
export interface WrittenDirectiveAttribute {
  readonly name: string;
  readonly text: string;
}

/** The opening line of a typed block: the head up to its `{`, each attribute as written, the
 *  whitespace around them, and the type and id the parser read. */
export interface DirectiveOpeningLine {
  readonly head: string;
  readonly name: string;
  readonly id: string | undefined;
  readonly attributes: readonly WrittenDirectiveAttribute[];
  readonly gaps: readonly string[];
}

/** `line` as the engine reads a typed block's opening line, its attributes ending where the line
 *  ends. Every written piece comes from its `directiveAttributes` facts, not from a scan of the
 *  line. A line that is code or plain text, or that holds whitespace after its attribute block,
 *  gives undefined, so a spelling change of more than attribute order is refused by the stored
 *  spelling check. */
export function directiveOpeningLine(line: string): DirectiveOpeningLine | undefined {
  const reading = readMarkdown(line);
  if (reading.source !== line) return undefined;
  let found: DirectiveOpeningLine | undefined;
  walk(reading.root, (node) => {
    if (found !== undefined || node.type !== "containerDirective" || node.name === undefined)
      return;
    const facts = node.data?.directiveAttributes;
    if (facts === undefined || facts.end !== line.length) return;
    const attributes: WrittenDirectiveAttribute[] = [];
    const gaps: string[] = [];
    let from = facts.start + 1;
    for (const attribute of facts.attributes) {
      const start = attribute.nameSpan.start;
      const end = attribute.value?.end ?? attribute.separator?.end ?? attribute.nameSpan.end;
      gaps.push(line.slice(from, start));
      attributes.push({ name: attribute.name, text: line.slice(start, end) });
      from = end;
    }
    gaps.push(line.slice(from, facts.end - 1));
    const { id } = node.attributes ?? {};
    found = {
      head: line.slice(0, facts.start + 1),
      name: node.name,
      id: id || undefined,
      attributes,
      gaps,
    };
  });
  return found;
}

/** `markdown` up to its first line ending. */
function firstLine(markdown: string): string {
  const end = markdown.search(/[\n\r]/);
  return end < 0 ? markdown : markdown.slice(0, end);
}

/**
 * How many characters of `markdown` the block marker its first line opens with spans, as the
 * server reads it (pmdoc.LeadingBlockMarker): an ATX heading's marker up to its text, or a list's
 * first item's marker and the spaces after it, up to its text or, for a task item, up to its
 * checkbox. 0 where the line opens with neither.
 */
export function leadingBlockMarkerWidth(markdown: string): number {
  const line = firstLine(markdown);
  const { source, root } = readMarkdown(line, false);
  const block = root.children?.[0];
  if (source !== line || block?.position === undefined) return 0;
  if (block.type === "heading") {
    const text = block.children?.[0]?.position?.start.offset;
    return text !== undefined && line.charAt(block.position.start.offset) === "#" ? text : 0;
  }
  const item = block.type === "list" ? block.children?.[0] : undefined;
  const text = item?.children?.[0]?.position?.start.offset;
  if (item === undefined || text === undefined) return 0;
  if (item.checked === null || item.checked === undefined || item.position === undefined) {
    return text;
  }
  let width = item.position.start.offset;
  while (width < text && /[0-9]/.test(line.charAt(width))) width++;
  if (width < text) width++;
  while (width < text && " \t".includes(line.charAt(width))) width++;
  return width;
}

/**
 * How many characters of `markdown`, the text of a list item after its marker, the task checkbox
 * its first line opens with spans with the spaces and tabs after it, as the server reads it
 * (pmdoc.LeadingTaskCheckbox). 0 where the line opens with none.
 */
export function leadingTaskCheckboxWidth(markdown: string): number {
  const marker = "- ";
  const list = readMarkdown(marker + firstLine(markdown), false).root.children?.[0];
  const item = list?.type === "list" ? list.children?.[0] : undefined;
  const paragraph = item?.children?.[0];
  if (item === undefined || item.checked === null || item.checked === undefined) return 0;
  const text = paragraph?.type === "paragraph" ? paragraph.children?.[0]?.position : undefined;
  return text === undefined || text.start.offset < marker.length
    ? 0
    : text.start.offset - marker.length;
}

/** A node of a document as ProseMirror JSON, as far as a writer here builds or changes one. */
interface DocumentNode {
  readonly type: string;
  readonly text?: string;
  readonly marks?: readonly { readonly type: string }[];
  readonly attrs?: Readonly<Record<string, unknown>>;
  readonly content?: readonly DocumentNode[];
}

/** `content`, the blocks of a document, written by the engine's serializer, without the line
 *  ending it ends a document with. */
function written(content: readonly DocumentNode[]): string {
  const doc = documentEngine.schema.nodeFromJSON({ type: "doc", content });
  return documentEngine.serializeMarkdown(doc).replace(/\n$/, "");
}

/** `text` as a plain-text paragraph, so punctuation is not read as Markdown. */
export function paragraphMarkdown(text: string): string {
  return written([
    {
      type: "paragraph",
      ...(text === "" ? {} : { content: [{ type: "text", text }] }),
    },
  ]);
}

/** The Markdown of a picture of `address` whose caption is `caption`, as the engine writes an
 *  image. */
export function pictureMarkdown(caption: string, address: string): string {
  return written([
    { type: "paragraph", content: [{ type: "image", attrs: { src: address, alt: caption } }] },
  ]);
}

/** `text` as a fenced code block, as the engine writes one: its fence longer than any run of
 *  backticks inside it, so no fence inside it ends the block, with `language` as its info string
 *  where given. */
export function fencedCode(text: string, language?: string): string {
  return written([
    {
      type: "code_block",
      ...(language === undefined ? {} : { attrs: { language } }),
      ...(text === "" ? {} : { content: [{ type: "text", text }] }),
    },
  ]);
}

/** The characters that stand around each matched run while the engine reads a snippet, the two
 *  the server's own reading of a snippet puts there: private-use characters, which no Markdown
 *  construct reads. */
const MATCH_OPENS = "\uE000";
const MATCH_CLOSES = "\uE001";
const MATCH_ENDS = /([\uE000\uE001])/u;

/** `node` with every text between a `MATCH_OPENS` and its `MATCH_CLOSES` strong, and the two
 *  characters gone; `state` says whether a run is open, from one text to the next. */
function withStrongMatches(node: DocumentNode, state: { matched: boolean }): DocumentNode[] {
  if (node.type !== "text") {
    const content = node.content?.flatMap((child) => withStrongMatches(child, state));
    return [content === undefined ? node : { ...node, content }];
  }
  const marks = node.marks ?? [];
  const pieces: DocumentNode[] = [];
  for (const text of (node.text ?? "").split(MATCH_ENDS)) {
    if (text === MATCH_OPENS) state.matched = true;
    else if (text === MATCH_CLOSES) state.matched = false;
    else if (text !== "") {
      const strong = state.matched && !marks.some((mark) => mark.type === "strong");
      pieces.push({ ...node, text, marks: strong ? [...marks, { type: "strong" }] : marks });
    }
  }
  return pieces;
}

/**
 * A search hit's snippet as Markdown with each matched run strong. The runs of a snippet are a
 * cut of the Markdown Dispatch stores, so the engine reads them as one text, each matched run
 * between two characters no construct reads, and writes the document it read with those runs
 * strong: a link, a code span or an escape of the stored text is written as the engine writes it,
 * never escaped a second time. A snippet the engine reads as no document is written as the plain
 * words its runs hold.
 */
export function matchedMarkdown(segments: readonly SnippetSegment[]): string {
  const source = segments
    .map(({ text, mark }) => (mark ? `${MATCH_OPENS}${text}${MATCH_CLOSES}` : text))
    .join("");
  let blocks: readonly DocumentNode[];
  try {
    const read = documentEngine.parseMarkdown(source, "space", "text", false).toJSON();
    blocks = (read as DocumentNode).content ?? [];
  } catch {
    blocks = [{ type: "paragraph", content: [{ type: "text", text: source }] }];
  }
  const state = { matched: false };
  return written(blocks.flatMap((block) => withStrongMatches(block, state))).replace(
    /[\uE000\uE001]/gu,
    ""
  );
}
