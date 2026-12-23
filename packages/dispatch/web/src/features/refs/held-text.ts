import { htmlBlockNames, htmlRawNames } from "micromark-util-html-tag-name";

import { compiledBlockSchema } from "../doc/schema";
import { CLOSE_TAG, labelKey, OPEN_TAG } from "./held-text-characters";
import { inlineWords } from "./held-text-inline";
import type { ReferenceNameLookup, ReferenceNaming } from "./markdown-engine";

/**
 * The words of a Markdown text as a held turn draws them (`HeldTurn`): every word its formatted
 * body shows, line breaks kept, without the marks that format them. The formatted body is
 * Dispatch's renderer (`MarkdownBody`): CommonMark with GFM's tables, strikethrough, task items,
 * footnotes and bare links, front matter, and raw HTML drawn as its own characters, a comment as
 * nothing. This reads a text by those rules without their parse, since a parse costs about 3.6 ms
 * per KB and a page of earlier turns lands two hundred messages at once: one pass over the lines
 * finds each line's blocks, inside its quotes, list items, footnotes and directives' blocks, and
 * then the text of each paragraph, heading and table cell goes through one scan of its inline
 * marks (`inlineWords`).
 *
 * Code, a block of HTML and front matter keep their lines as written, the HTML without its
 * comments; a fence, a rule, a heading's underline, a link's definition and a picture draw no
 * words; a footnote draws its label where it is called and beside its note; a table's cells stand a
 * space apart; a typed block the renderer draws typed draws its header in place of its fence
 * lines, and any other directive's block its fence lines as written. A mark that opens nothing
 * stays, as the formatted body draws it.
 *
 * `names` names the references the text holds, as a settled turn's full form names them once
 * their reads answer (`cachedReferenceNames`): a reference it names draws as that name, and every
 * other as the words its author wrote. Left out, every reference reads as written.
 */
export function heldWords(markdown: string, names?: ReferenceNameLookup): string {
  // CommonMark reads U+0000 as U+FFFD, as the renderer's parser does.
  const text = markdown.includes("\0") ? markdown.replaceAll("\0", "\uFFFD") : markdown;
  const lines = text.split(LINE_END);
  const matterEnd = frontMatterEnd(lines);
  // The renderer's parser tries a `---` that opens a body as front matter to the body's end, and
  // opens no container while it does (`@legion/proof-editor`'s `directive-container.ts`).
  const containers = matterEnd >= 0 || !FRONT_MATTER_FENCE.test(lines[0]);
  const blocks = new HeldBlocks(names === undefined ? undefined : { names }, containers);
  for (let at = 0; at <= matterEnd; at += 1) blocks.push(lines[at], "written");
  for (let at = matterEnd + 1; at < lines.length; at += 1) blocks.read(withoutTabs(lines[at]));
  return blocks.words();
}

const LINE_END = /\r\n?|\n/;

const FRONT_MATTER_FENCE = /^---[ \t]*$/;

/** The last line of the front matter `lines` open with, or -1 where they open with none: a `---`
 *  line first and another below it. */
function frontMatterEnd(lines: readonly string[]): number {
  if (!FRONT_MATTER_FENCE.test(lines[0])) return -1;
  for (let at = 1; at < lines.length; at += 1) {
    if (FRONT_MATTER_FENCE.test(lines[at])) return at;
  }
  return -1;
}

/** `line` with each tab its spaces to the next stop of four columns: Markdown measures indents
 *  in columns, and a tab and its spaces part words alike. */
function withoutTabs(line: string): string {
  if (!line.includes("\t")) return line;
  let spaced = "";
  let from = 0;
  for (let tab = line.indexOf("\t"); tab >= 0; tab = line.indexOf("\t", tab + 1)) {
    spaced += line.slice(from, tab);
    spaced += " ".repeat(4 - (spaced.length % 4));
    from = tab + 1;
  }
  return spaced + line.slice(from);
}

/** A block that holds others, as a line continues it: a quote by its `>`, a list item and a
 *  footnote's note by their indent, and a directive's block by every line but its closing fence.
 *  An item opened with nothing after its marker is `bare` until a line goes on in it, and `ended`
 *  once a blank line follows it so: no line after that is its own. A directive is `drawn` where
 *  the renderer draws its block typed, its fence lines no words. */
type Container =
  | { kind: "quote" }
  | { kind: "item"; indent: number; bare: boolean; ended: boolean }
  | { kind: "note" }
  | { kind: "directive"; fence: number; indent: number; name: string; drawn: boolean };

const NOTE_INDENT = 4;

/** What a line of the held text is until the inline scan reads it: its words as written, the
 *  text of a paragraph or a heading, or a table row. */
type LineKind = "written" | "inline" | "row";

/** How a block of HTML ends: on a line holding its closer, or on a blank line. */
const HTML_BLOCKS: readonly (readonly [RegExp, RegExp | undefined])[] = [
  [
    new RegExp(`^<(?:${htmlRawNames.join("|")})(?:[ >]|$)`, "i"),
    new RegExp(`</(?:${htmlRawNames.join("|")})>`, "i"),
  ],
  [/^<!--/, /-->/],
  [/^<\?/, /\?>/],
  [/^<![A-Za-z]/, />/],
  [/^<!\[CDATA\[/, /\]\]>/],
  [new RegExp(`^</?(?:${htmlBlockNames.join("|")})(?:[ >]|/>|$)`, "i"), undefined],
];

/** The typed blocks of the document schema, by name. */
const BLOCK_TYPES = new Map(compiledBlockSchema.types.map((type) => [type.name, type]));
/** A directive's opening fence (`@legion/proof-editor`'s `directive-container.ts`): three colons
 *  or more, a name of no punctuation but inner `-` and `_`, then a label and attributes. */
const DIRECTIVE_OPEN =
  /(:{3,})([^\p{P}\p{S}\s](?:(?:[^\p{P}\p{S}\s]|[-_])*[^\p{P}\p{S}\s])?)(\[(?:[^[\]\\\n]|\\.|\[(?:[^[\]\\\n]|\\.)*\])*\])?(?:\{([^}\n]*)\})?[ \t]*$/uy;
const DIRECTIVE_CLOSE = / {0,3}(:{3,})[ \t]*$/y;
const DIRECTIVE_ATTRIBUTE = /([#.]?)([^\s#.="'}]+)(?:=(?:"([^"]*)"|'([^']*)'|([^\s"'}]+)))?/g;

/** A line of one whole tag, which opens a block of HTML where it does not interrupt a paragraph. */
const TAG_LINE = new RegExp(`^(?:${OPEN_TAG}|${CLOSE_TAG})[ \\t]*$`);

const FENCE_OPEN = /`{3,}(?=[^`]*$)|~{3,}/y;
const FENCE_CLOSE = /^ {0,3}(`{3,}|~{3,})[ \t]*$/;
const RULE = /^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/;
const SETEXT_UNDERLINE = /^ {0,3}(?:=+|-+)[ \t]*$/;
const HEADING = /#{1,6}(?=[ \t]|$)/y;
const HEADING_CLOSE = /(?:^|[ \t]+)#+[ \t]*$/;
const LIST_MARKER = /(?:[-+*]|(\d{1,9})[.)])(?=[ \t]|$)/y;
/** A task's box at the start of an item's first paragraph, which some text follows. */
const TASK_BOX = /^[ \t]*\[[ \t\nxX]\](?=\n|[ \t]+[^ \t])/;
const NOTE_LABEL = /\[\^((?:[^\][\\\s]|\\.)+)\]:/y;
const DELIMITER_ROW = /^ {0,3}\|?[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*$/;
/** A link's definition, at the start of a paragraph: its label, its address, and a title. */
const DEFINITION =
  /[ \t]*\[((?:[^\\[\]]|\\.){1,999})\]:[ \t]*\n?[ \t]*(?:<(?:[^<>\n\\]|\\.)*>|([^\s<]\S*))(?:(?:[ \t]+|[ \t]*\n[ \t]*)(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|\((?:[^()\\]|\\.)*\)))?[ \t]*(?:\n|$)/y;

/** Whether an address written without `<>` closes each parenthesis it opens and none other, which
 *  CommonMark asks of a definition's address unless a backslash escapes it. */
function balanced(address: string): boolean {
  let depth = 0;
  for (let at = 0; at < address.length; at += 1) {
    const character = address[at];
    if (character === "\\") at += 1;
    else if (character === "(") depth += 1;
    else if (character === ")" && --depth < 0) return false;
  }
  return depth === 0;
}

/** The spaces at `from` in `line`. */
function indentAt(line: string, from: number): number {
  let at = from;
  while (line.charCodeAt(at) === 32) at += 1;
  return at - from;
}

/** The block pass: each line read inside the containers the lines above it opened, into the held
 *  text's lines, the text of each paragraph, heading and table row kept for the inline scan,
 *  which waits for every definition and footnote the text holds, wherever they are. */
class HeldBlocks {
  private readonly lines: string[] = [];
  private readonly kinds: LineKind[] = [];
  private readonly containers: Container[] = [];
  private readonly links = new Set<string>();
  private readonly notes = new Set<string>();
  private leaf: "none" | "paragraph" | "fence" | "indented" | "html" | "table" = "none";
  private paragraph: string[] = [];
  private fenceMark = "";
  private fenceIndent = 0;
  private htmlEnd: RegExp | undefined;
  private inComment = false;
  /** A line of a block of HTML before a comment it leaves open: the words after the comment
   *  closes join it, the comment and its line ends drawn as nothing. */
  private commentHead = "";
  /** Whether the open paragraph opens its list item, where a task's box may start it. */
  private boxed = false;
  /** Whether the last line opened an item with nothing after its marker, so this line may hold
   *  the item's first words. */
  private bareItem = false;
  /** Whether the open indented code opened on a line some container did not reach and no line
   *  of its own has gone on in it: the renderer's parser then holds the line that ends it to no
   *  rule for interrupting it. */
  private lazyCode = false;

  constructor(
    private readonly naming: ReferenceNaming | undefined,
    private readonly opensContainers: boolean
  ) {}

  push(line: string, kind: LineKind): void {
    this.lines.push(line);
    this.kinds.push(kind);
  }

  read(line: string): void {
    const bareItem = this.bareItem;
    this.bareItem = false;
    let pos = 0;
    let matched = 0;
    for (; matched < this.containers.length; matched += 1) {
      const container = this.containers[matched];
      const indent = indentAt(line, pos);
      if (container.kind === "quote") {
        if (indent > 3 || line[pos + indent] !== ">") break;
        pos += indent + 1;
        if (line[pos] === " ") pos += 1;
      } else if (container.kind === "directive") {
        DIRECTIVE_CLOSE.lastIndex = pos;
        const close = DIRECTIVE_CLOSE.exec(line);
        if (close !== null && close[1].length >= container.fence) {
          this.closeDirective(matched, close[1]);
          return;
        }
        pos += Math.min(indent, container.indent);
      } else if (pos + indent >= line.length) {
        if (container.kind === "item" && container.bare) container.ended = true;
      } else if (container.kind === "item") {
        if (container.ended || indent < container.indent) break;
        container.bare = false;
        pos += container.indent;
      } else {
        if (indent < NOTE_INDENT) break;
        pos += NOTE_INDENT;
      }
    }
    const all = matched === this.containers.length;
    const indent = indentAt(line, pos);
    const blank = pos + indent >= line.length;
    // The renderer's parser holds indented code open past blank lines, so a list item that ends it
    // is held to the rule for one that interrupts a paragraph.
    let afterCode = false;

    if (this.leaf === "fence") {
      if (all) {
        const close = FENCE_CLOSE.exec(line.slice(pos))?.[1];
        if (
          close !== undefined &&
          close[0] === this.fenceMark[0] &&
          close.length >= this.fenceMark.length
        ) {
          this.leaf = "none";
        } else {
          this.push(line.slice(pos + Math.min(indent, this.fenceIndent)), "written");
        }
        return;
      }
      this.leaf = "none";
    } else if (this.leaf === "html") {
      if (all) {
        if (this.htmlEnd === undefined && blank) {
          this.endHtml();
          this.push("", "written");
        } else {
          this.html(line.slice(pos));
        }
        return;
      }
      this.endHtml();
    } else if (this.leaf === "indented") {
      if (all && (blank || indent >= 4)) {
        if (!blank) this.lazyCode = false;
        this.push(blank ? "" : line.slice(pos + 4), "written");
        return;
      }
      this.leaf = "none";
      afterCode = !this.lazyCode;
    } else if (this.leaf === "table") {
      if (all && !blank && !this.interrupts(line, pos, indent, false)) {
        this.push(line.slice(pos), "row");
        return;
      }
      this.leaf = "none";
    }

    if (!all) {
      if (this.leaf === "paragraph" && !blank && !this.interrupts(line, pos, indent, false)) {
        this.paragraph.push(line.slice(pos));
        return;
      }
      this.closeParagraph();
      this.containers.length = matched;
    }
    if (blank) {
      this.closeParagraph();
      this.push("", "written");
      return;
    }

    // The renderer's parser holds every container a line opens to the rule for one that interrupts
    // what was open before the line, however many it opens.
    const interrupting = this.leaf === "paragraph" || afterCode;
    let itemOpened = false;
    let opened = false;
    while (this.opensContainers) {
      const at = pos + indentAt(line, pos);
      if (at - pos > 3) break;
      if (line[at] === ">") {
        this.closeParagraph();
        this.containers.push({ kind: "quote" });
        pos = at + 1;
        if (line[pos] === " ") pos += 1;
        itemOpened = false;
        opened = true;
        continue;
      }
      NOTE_LABEL.lastIndex = at;
      const note = NOTE_LABEL.exec(line);
      if (note !== null) {
        this.closeParagraph();
        this.containers.push({ kind: "note" });
        this.notes.add(labelKey(note[1]));
        this.push(note[1], "written");
        pos = at + note[0].length;
        pos += indentAt(line, pos);
        itemOpened = false;
        opened = true;
        continue;
      }
      DIRECTIVE_OPEN.lastIndex = at;
      const directive = line[at] === ":" ? DIRECTIVE_OPEN.exec(line) : null;
      if (directive !== null) {
        this.openDirective(directive, at - pos, line.slice(at));
        return;
      }
      const item = this.listItem(line, at, interrupting);
      if (item === 0) break;
      this.closeParagraph();
      const width = at - pos + item;
      pos = Math.min(at + item, line.length);
      const bare = pos + indentAt(line, pos) >= line.length;
      this.containers.push({ kind: "item", indent: width, bare, ended: false });
      itemOpened = true;
      opened = true;
    }
    const at = pos + indentAt(line, pos);
    if (at >= line.length) {
      this.closeParagraph();
      this.push("", "written");
      this.bareItem = itemOpened;
      return;
    }

    if (this.leaf === "paragraph") {
      if (at - pos <= 3 && this.paragraphEnds(line, pos, at)) return;
      if (!this.interrupts(line, pos, at - pos, true)) {
        this.paragraph.push(line.slice(pos));
        return;
      }
      this.closeParagraph();
    }
    if (at - pos >= 4) {
      this.leaf = "indented";
      this.lazyCode = !all;
      this.push(line.slice(pos + 4), "written");
      return;
    }
    FENCE_OPEN.lastIndex = at;
    const fence = FENCE_OPEN.exec(line);
    if (fence !== null) {
      this.leaf = "fence";
      this.fenceMark = fence[0];
      this.fenceIndent = at - pos;
      return;
    }
    HEADING.lastIndex = at;
    const heading = HEADING.exec(line);
    if (heading !== null) {
      const words = line
        .slice(at + heading[0].length)
        .trim()
        .replace(HEADING_CLOSE, "");
      this.push(words, "inline");
      return;
    }
    const first = line[at];
    if ((first === "-" || first === "*" || first === "_") && RULE.test(line.slice(pos))) {
      this.push("", "written");
      return;
    }
    if (first === "<") {
      const rest = line.slice(at);
      const html = HTML_BLOCKS.find(([start]) => start.test(rest));
      if (html !== undefined || TAG_LINE.test(rest)) {
        this.leaf = "html";
        this.htmlEnd = html?.[1];
        this.inComment = false;
        this.html(line.slice(pos));
        return;
      }
    }
    this.leaf = "paragraph";
    // A task's box stands at the start of its item's first content, which an item opened bare
    // holds on the line after its marker.
    this.boxed = itemOpened || (bareItem && all && !opened);
    this.paragraph.push(line.slice(pos));
  }

  /** Opens the directive block `open` reads, `indent` spaces in, on its opening fence `opening`:
   *  drawn as a typed block, by its header, or none for an ask, whose card draws only its words,
   *  where its type stands on its own or in the drawn block of a parent it names; otherwise as
   *  its fence lines around its words, as the renderer draws a block the schema refuses. */
  private openDirective(open: RegExpExecArray, indent: number, opening: string): void {
    this.closeParagraph();
    const name = open[2];
    const parent = this.containers.at(-1);
    const type = BLOCK_TYPES.get(name);
    const drawn =
      type !== undefined &&
      (type.parents === undefined ||
        (parent?.kind === "directive" && parent.drawn && type.parents.includes(parent.name)));
    this.containers.push({ kind: "directive", fence: open[1].length, indent, name, drawn });
    const words = !drawn ? opening : type.name === "ask" ? "" : typedHeader(type, open[4] ?? "");
    this.push(words, "written");
  }

  /** Ends the directive block at `index` in the containers, and each block inside it, on its
   *  closing fence `fence`, which draws its colons where the block draws its fence lines. */
  private closeDirective(index: number, fence: string): void {
    const directive = this.containers[index];
    if (this.leaf === "html") this.endHtml();
    this.closeParagraph();
    this.leaf = "none";
    this.containers.length = index;
    this.push(directive.kind === "directive" && !directive.drawn ? fence : "", "written");
  }

  /** The width of the list item's marker at `at` in `line` and the spaces its words stand past,
   *  or 0 where no item opens there: none on a rule, and none that would interrupt a paragraph
   *  empty or numbered from other than 1. */
  private listItem(line: string, at: number, interrupting: boolean): number {
    if ((line[at] === "-" || line[at] === "*") && RULE.test(line.slice(at))) return 0;
    LIST_MARKER.lastIndex = at;
    const marker = LIST_MARKER.exec(line);
    if (marker === null) return 0;
    const after = at + marker[0].length;
    const spaces = indentAt(line, after);
    const empty = after + spaces >= line.length;
    if (interrupting && (empty || (marker[1] !== undefined && marker[1] !== "1"))) return 0;
    return marker[0].length + (empty || spaces > 4 ? 1 : spaces);
  }

  /** Whether the line from `pos`, `indent` spaces in, opens a block that ends a paragraph or a
   *  table rather than continuing it. `inParagraph` says the line stands in the paragraph's own
   *  container, where an item that is empty or numbered from other than 1 is the paragraph's text;
   *  past it, such an item is the next item of a list. Where no container opens, none ends one. */
  private interrupts(line: string, pos: number, indent: number, inParagraph: boolean): boolean {
    if (indent > 3) return false;
    const at = pos + indent;
    const first = line[at];
    const opens = this.opensContainers;
    switch (first) {
      case ">":
        return opens;
      case "_":
        return RULE.test(line.slice(at));
      case "-":
      case "*":
      case "+":
        return RULE.test(line.slice(at)) || (opens && this.listItem(line, at, inParagraph) > 0);
      case "#":
        HEADING.lastIndex = at;
        return HEADING.test(line);
      case "`":
      case "~":
        FENCE_OPEN.lastIndex = at;
        return FENCE_OPEN.test(line);
      case ":":
        DIRECTIVE_OPEN.lastIndex = at;
        return opens && DIRECTIVE_OPEN.test(line);
      case "[":
        NOTE_LABEL.lastIndex = at;
        return opens && NOTE_LABEL.test(line);
      case "<": {
        const rest = line.slice(at);
        return HTML_BLOCKS.some(([start]) => start.test(rest));
      }
      default:
        return opens && first >= "0" && first <= "9" && this.listItem(line, at, inParagraph) > 0;
    }
  }

  /** Ends the open paragraph on `line`, whose text starts at `at`, where it is its heading's
   *  underline, or the paragraph's last line is a table's head row and `line` the row under it. */
  private paragraphEnds(line: string, pos: number, at: number): boolean {
    const first = line[at];
    if (first !== "=" && first !== "-" && first !== "|" && first !== ":") return false;
    const rest = line.slice(pos);
    if (SETEXT_UNDERLINE.test(rest)) {
      this.closeParagraph(true);
      return true;
    }
    if (!DELIMITER_ROW.test(rest) || !/[|:]/.test(rest)) return false;
    const head = this.paragraph[this.paragraph.length - 1];
    if (rowCells(head).length !== rowCells(rest).length) return false;
    this.paragraph.pop();
    this.closeParagraph();
    this.push(head, "row");
    this.leaf = "table";
    return true;
  }

  /** A line of a block of HTML, as the renderer draws it: its characters, less each comment and
   *  all of a comment left open, the words on either side of a comment one; the block ends where
   *  its closer stands. */
  private html(line: string): void {
    if (this.htmlEnd?.test(line)) this.leaf = "none";
    let kept = this.commentHead;
    this.commentHead = "";
    let from = 0;
    for (;;) {
      if (this.inComment) {
        const close = commentClose(line, from);
        if (close < 0) break;
        from = close;
        this.inComment = false;
      }
      const open = line.indexOf("<!--", from);
      if (open < 0) {
        kept += line.slice(from);
        break;
      }
      kept += line.slice(from, open);
      from = open + 4;
      this.inComment = true;
      if (line[from] === ">") {
        from += 1;
        this.inComment = false;
      } else if (line.startsWith("->", from)) {
        from += 2;
        this.inComment = false;
      }
    }
    if (this.inComment && this.leaf === "html") {
      this.commentHead = kept;
    } else if (kept.trim() !== "" || line.trim() === "") {
      this.push(kept, "written");
    }
  }

  /** Ends the open block of HTML, with the words before a comment it leaves open. */
  private endHtml(): void {
    if (this.commentHead !== "") this.push(this.commentHead, "written");
    this.commentHead = "";
    this.leaf = "none";
  }

  /** Keeps the open paragraph's text for the inline scan, less the definitions it opens with and
   *  a task's box it opens with, which no `heading` it underlines opens with. */
  private closeParagraph(heading = false): void {
    if (this.leaf !== "paragraph") return;
    this.leaf = "none";
    const text = this.paragraph.join("\n");
    this.paragraph = [];
    let from = 0;
    for (;;) {
      DEFINITION.lastIndex = from;
      const definition = DEFINITION.exec(text);
      if (
        definition === null ||
        definition[1].trim() === "" ||
        (definition[2] !== undefined && !balanced(definition[2]))
      ) {
        break;
      }
      this.links.add(labelKey(definition[1]));
      from = DEFINITION.lastIndex;
    }
    if (this.boxed && !heading && from === 0) from = TASK_BOX.exec(text)?.[0].length ?? 0;
    this.boxed = false;
    if (from < text.length) this.push(text.slice(from), "inline");
  }

  words(): string {
    if (this.leaf === "html") this.endHtml();
    this.closeParagraph();
    const { kinds, lines } = this;
    for (let at = 0; at < lines.length; at += 1) {
      if (kinds[at] === "inline") {
        lines[at] = inlineWords(lines[at], this.links, this.notes, this.naming);
      } else if (kinds[at] === "row") {
        lines[at] = rowCells(lines[at])
          .map((cell) => inlineWords(cell, this.links, this.notes, this.naming))
          .join(" ");
      }
    }
    return lines.join("\n");
  }
}

/** The words a typed block's header draws (`renderTypedBlock`): its name with its kind and its
 *  title against it, then each other attribute's name and value in the schema's order, the
 *  schema's default where the opener writes none, never one the server owns or one that points
 *  at blocks. */
function typedHeader(type: (typeof compiledBlockSchema.types)[number], written: string): string {
  const values = new Map<string, string>();
  for (const [, prefix, name, double, single, bare] of written.matchAll(DIRECTIVE_ATTRIBUTE)) {
    if (prefix === "") values.set(name, double ?? single ?? bare ?? "");
  }
  let kind = "";
  let title = "";
  const others: string[] = [];
  for (const [name, attribute] of Object.entries(type.attributes)) {
    const fallback = attribute.default;
    const value =
      values.get(name) ??
      (fallback === undefined
        ? ""
        : Array.isArray(fallback)
          ? JSON.stringify(fallback)
          : String(fallback));
    if (attribute.server === true || attribute.kind === "block[]" || value === "") continue;
    if (name === "kind") kind = value;
    else if (name === "title") title = value;
    else others.push(`${name} ${value}`);
  }
  return [`${type.name.replaceAll("_", " ")}${kind}${title}`, ...others].join(" ");
}

/** Where the HTML comment open before `from` in `text` ends: past its `-->`, or the `--!>` a
 *  browser also takes; -1 where it does not end there. */
function commentClose(text: string, from: number): number {
  for (
    let dashes = text.indexOf("--", from);
    dashes >= 0;
    dashes = text.indexOf("--", dashes + 1)
  ) {
    if (text[dashes + 2] === ">") return dashes + 3;
    if (text[dashes + 2] === "!" && text[dashes + 3] === ">") return dashes + 4;
  }
  return -1;
}

/** A table row's cells: its text between the pipes no backslash escapes, an escaped pipe a pipe,
 *  and no cell before a leading pipe or after a trailing one. */
function rowCells(row: string): string[] {
  const text = row.trim();
  const cells: string[] = [];
  let start = text.startsWith("|") ? 1 : 0;
  for (let at = start; at < text.length; at += 1) {
    if (text[at] === "\\") {
      at += 1;
    } else if (text[at] === "|") {
      cells.push(text.slice(start, at).replaceAll("\\|", "|").trim());
      start = at + 1;
    }
  }
  if (start < text.length) cells.push(text.slice(start).replaceAll("\\|", "|").trim());
  return cells;
}
