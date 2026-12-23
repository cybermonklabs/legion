import { CLOSE_TAG, labelKey, OPEN_TAG } from "./held-text-characters";
import { inlineWords } from "./held-text-inline";

/**
 * The words of a Markdown text as a held turn draws them (`HeldTurn`): every word its formatted
 * body shows, line breaks kept, without the marks that format them. The formatted body is
 * Dispatch's renderer (`MarkdownBody`): CommonMark with GFM's tables, strikethrough, task items,
 * footnotes and bare links, front matter, and raw HTML drawn as its own characters, a comment as
 * nothing. This reads a text by those rules without their parse, since a parse costs about 3.6 ms
 * per KB and a page of earlier turns lands two hundred messages at once: one pass over the lines
 * finds each line's blocks, inside its quotes, list items and footnotes, and then the text of each
 * paragraph, heading and table cell goes through one scan of its inline marks (`inlineWords`).
 *
 * Code, a block of HTML and front matter keep their lines as written, the HTML without its
 * comments; a fence, a rule, a heading's underline, a link's definition and a picture draw no
 * words; a footnote draws its label where it is called and beside its note; a table's cells stand a
 * space apart. A mark that opens nothing stays, as the formatted body draws it.
 */
export function heldWords(markdown: string): string {
  const lines = markdown.split(LINE_END);
  const blocks = new HeldBlocks();
  const matterEnd = frontMatterEnd(lines);
  for (let at = 0; at <= matterEnd; at += 1) blocks.push(lines[at], AS_WRITTEN);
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
 *  footnote's note by their indent. */
type Container = { kind: "quote" } | { kind: "item"; indent: number } | { kind: "note" };

const NOTE_INDENT = 4;

/** What a line of the held text is, until the inline scan reads it. */
const AS_WRITTEN = 0;
const INLINE = 1;
const ROW = 2;

/** How a block of HTML ends: on a line holding its closer, or on a blank line. */
const HTML_BLOCKS: readonly (readonly [RegExp, RegExp | undefined])[] = [
  [/^<(?:pre|script|style|textarea)(?:[ >]|$)/i, /<\/(?:pre|script|style|textarea)>/i],
  [/^<!--/, /-->/],
  [/^<\?/, /\?>/],
  [/^<![A-Za-z]/, />/],
  [/^<!\[CDATA\[/, /\]\]>/],
  [
    /^<\/?(?:address|article|aside|base|basefont|blockquote|body|caption|center|col|colgroup|dd|details|dialog|dir|div|dl|dt|fieldset|figcaption|figure|footer|form|frame|frameset|h[1-6]|head|header|hr|html|iframe|legend|li|link|main|menu|menuitem|nav|noframes|ol|optgroup|option|p|param|search|section|summary|table|tbody|td|tfoot|th|thead|title|tr|track|ul)(?:[ >]|\/>|$)/i,
    undefined,
  ],
];

/** A line of one whole tag, which opens a block of HTML where it does not interrupt a paragraph. */
const TAG_LINE = new RegExp(`^(?:${OPEN_TAG}|${CLOSE_TAG})[ \\t]*$`);

const FENCE_OPEN = /`{3,}(?=[^`]*$)|~{3,}/y;
const FENCE_CLOSE = /^ {0,3}(`{3,}|~{3,})[ \t]*$/;
const RULE = /^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/;
const SETEXT_UNDERLINE = /^ {0,3}(?:=+|-+)[ \t]*$/;
const HEADING = /#{1,6}(?=[ \t]|$)/y;
const HEADING_CLOSE = /(?:^|[ \t]+)#+[ \t]*$/;
const LIST_MARKER = /(?:[-+*]|(\d{1,9})[.)])(?=[ \t]|$)/y;
const TASK_BOX = /\[[ xX]\](?=[ \t]+\S)/y;
const NOTE_LABEL = /\[\^((?:[^\][\\\s]|\\.)+)\]:/y;
const DELIMITER_ROW = /^ {0,3}\|?[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*$/;
/** A link's definition, at the start of a paragraph: its label, its address, and a title. */
const DEFINITION =
  /[ \t]*\[((?:[^\\[\]]|\\.){1,999})\]:[ \t]*\n?[ \t]*(?:<(?:[^<>\n\\]|\\.)*>|[^\s<]\S*)(?:(?:[ \t]+|[ \t]*\n[ \t]*)(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|\((?:[^()\\]|\\.)*\)))?[ \t]*(?:\n|$)/y;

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
  private readonly kinds: number[] = [];
  private readonly containers: Container[] = [];
  private readonly links = new Set<string>();
  private readonly notes = new Set<string>();
  private leaf: "none" | "paragraph" | "fence" | "indented" | "html" | "table" = "none";
  private paragraph: string[] = [];
  private fenceMark = "";
  private fenceIndent = 0;
  private htmlEnd: RegExp | undefined;
  private inComment = false;

  push(line: string, kind: number): void {
    this.lines.push(line);
    this.kinds.push(kind);
  }

  read(line: string): void {
    let pos = 0;
    let matched = 0;
    for (; matched < this.containers.length; matched += 1) {
      const container = this.containers[matched];
      const indent = indentAt(line, pos);
      if (container.kind === "quote") {
        if (indent > 3 || line[pos + indent] !== ">") break;
        pos += indent + 1;
        if (line[pos] === " ") pos += 1;
      } else if (pos + indent < line.length) {
        const width = container.kind === "item" ? container.indent : NOTE_INDENT;
        if (indent < width) break;
        pos += width;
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
          this.push(line.slice(pos + Math.min(indent, this.fenceIndent)), AS_WRITTEN);
        }
        return;
      }
      this.leaf = "none";
    } else if (this.leaf === "html") {
      if (all) {
        if (this.htmlEnd === undefined && blank) {
          this.leaf = "none";
          this.push("", AS_WRITTEN);
        } else {
          this.html(line.slice(pos));
        }
        return;
      }
      this.leaf = "none";
    } else if (this.leaf === "indented") {
      if (all && (blank || indent >= 4)) {
        this.push(blank ? "" : line.slice(pos + 4), AS_WRITTEN);
        return;
      }
      this.leaf = "none";
      afterCode = true;
    } else if (this.leaf === "table") {
      if (all && !blank && !this.interrupts(line, pos, indent, false)) {
        this.push(line.slice(pos), ROW);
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
      this.push("", AS_WRITTEN);
      return;
    }

    let itemOpened = false;
    for (;;) {
      const at = pos + indentAt(line, pos);
      if (at - pos > 3) break;
      if (line[at] === ">") {
        this.closeParagraph();
        this.containers.push({ kind: "quote" });
        pos = at + 1;
        if (line[pos] === " ") pos += 1;
        itemOpened = false;
        afterCode = false;
        continue;
      }
      NOTE_LABEL.lastIndex = at;
      const note = NOTE_LABEL.exec(line);
      if (note !== null) {
        this.closeParagraph();
        this.containers.push({ kind: "note" });
        this.notes.add(labelKey(note[1]));
        this.push(note[1], AS_WRITTEN);
        pos = at + note[0].length;
        pos += indentAt(line, pos);
        itemOpened = false;
        afterCode = false;
        continue;
      }
      const item = this.listItem(line, at, this.leaf === "paragraph" || afterCode);
      if (item === 0) break;
      this.closeParagraph();
      this.containers.push({ kind: "item", indent: at - pos + item });
      pos = Math.min(at + item, line.length);
      itemOpened = true;
      afterCode = false;
    }
    const at = pos + indentAt(line, pos);
    if (at >= line.length) {
      this.closeParagraph();
      this.push("", AS_WRITTEN);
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
      this.push(line.slice(pos + 4), AS_WRITTEN);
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
      this.push(words, INLINE);
      return;
    }
    const first = line[at];
    if ((first === "-" || first === "*" || first === "_") && RULE.test(line.slice(pos))) {
      this.push("", AS_WRITTEN);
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
    if (itemOpened) {
      TASK_BOX.lastIndex = at;
      if (TASK_BOX.test(line)) {
        this.paragraph.push(line.slice(TASK_BOX.lastIndex));
        return;
      }
    }
    this.paragraph.push(line.slice(pos));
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
   *  past it, such an item is the next item of a list. */
  private interrupts(line: string, pos: number, indent: number, inParagraph: boolean): boolean {
    if (indent > 3) return false;
    const at = pos + indent;
    const first = line[at];
    switch (first) {
      case ">":
        return true;
      case "_":
        return RULE.test(line.slice(at));
      case "-":
      case "*":
      case "+":
        return RULE.test(line.slice(at)) || this.listItem(line, at, inParagraph) > 0;
      case "#":
        HEADING.lastIndex = at;
        return HEADING.test(line);
      case "`":
      case "~":
        FENCE_OPEN.lastIndex = at;
        return FENCE_OPEN.test(line);
      case "[":
        NOTE_LABEL.lastIndex = at;
        return NOTE_LABEL.test(line);
      case "<": {
        const rest = line.slice(at);
        return HTML_BLOCKS.some(([start]) => start.test(rest));
      }
      default:
        return first >= "0" && first <= "9" && this.listItem(line, at, inParagraph) > 0;
    }
  }

  /** Ends the open paragraph on `line`, whose text starts at `at`, where it is its heading's
   *  underline, or the paragraph's last line is a table's head row and `line` the row under it. */
  private paragraphEnds(line: string, pos: number, at: number): boolean {
    const first = line[at];
    if (first !== "=" && first !== "-" && first !== "|" && first !== ":") return false;
    const rest = line.slice(pos);
    if (SETEXT_UNDERLINE.test(rest)) {
      this.closeParagraph();
      return true;
    }
    if (!DELIMITER_ROW.test(rest) || !/[|:]/.test(rest)) return false;
    const head = this.paragraph[this.paragraph.length - 1];
    if (rowCells(head).length !== rowCells(rest).length) return false;
    this.paragraph.pop();
    this.closeParagraph();
    this.push(head, ROW);
    this.leaf = "table";
    return true;
  }

  /** A line of a block of HTML, as the renderer draws it: its characters, less each comment and
   *  all of a comment left open; the block ends where its closer stands. */
  private html(line: string): void {
    if (this.htmlEnd?.test(line)) this.leaf = "none";
    let kept = "";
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
    if (kept.trim() !== "" || line.trim() === "") this.push(kept, AS_WRITTEN);
  }

  /** Keeps the open paragraph's text for the inline scan, less the definitions it opens with. */
  private closeParagraph(): void {
    if (this.leaf !== "paragraph") return;
    this.leaf = "none";
    const text = this.paragraph.join("\n");
    this.paragraph = [];
    let from = 0;
    for (;;) {
      DEFINITION.lastIndex = from;
      const definition = DEFINITION.exec(text);
      if (definition === null || definition[1].trim() === "") break;
      this.links.add(labelKey(definition[1]));
      from = DEFINITION.lastIndex;
    }
    if (from < text.length) this.push(text.slice(from), INLINE);
  }

  words(): string {
    this.closeParagraph();
    const { kinds, lines } = this;
    for (let at = 0; at < lines.length; at += 1) {
      if (kinds[at] === INLINE) {
        lines[at] = inlineWords(lines[at], this.links, this.notes);
      } else if (kinds[at] === ROW) {
        lines[at] = rowCells(lines[at])
          .map((cell) => inlineWords(cell, this.links, this.notes))
          .join(" ");
      }
    }
    return lines.join("\n");
  }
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
