import { parseBlockPointerValue } from "@legion/contracts/dispatch-block-ref";
import { typedBlockRefusal } from "@legion/proof-editor/typed-block-attributes";
import { contentFits } from "@legion/proof-editor/typed-block-content";
import { htmlBlockNames, htmlRawNames } from "micromark-util-html-tag-name";

import { compiledBlockSchema } from "../doc/schema";
import { NAMED_BY_IDENTITY, pointerWords } from "../doc/typed-block-drawing";
import { CLOSE_TAG, characterReference, labelKey, OPEN_TAG } from "./held-text-characters";
import { inlineWords } from "./held-text-inline";
import type { ReferenceNameLookup, ReferenceNaming } from "./markdown-engine";
import { isMermaidLanguage, MERMAID_SOURCE_SUMMARY } from "./mermaid-diagrams";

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
 * words; a Mermaid fence draws its figure's summary above its code, as the renderer draws a
 * closed one; a footnote draws its label where it is called and beside its note; a table's cells
 * stand a space apart; a typed block the renderer draws typed draws its header in place of its
 * fence lines, and any other directive's block its fence lines as written. A mark that opens
 * nothing stays, as the formatted body draws it.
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
  const naming = names === undefined ? undefined : { names };
  const blocks = new HeldBlocks(naming, containers);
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
 *  the renderer may draw its block typed, its fence lines no words, which it does once its
 *  `children` fit its type's content rule and it stands where its type may (`placed`); it keeps
 *  its `opening` line as written and the index of the held line that stands for it (`line`), the
 *  blocks it holds directly, in order, as the renderer's parse makes them (`children`), and the
 *  marker of the list they end with (`list`), whose next item is no child of its own. */
type Container =
  | { kind: "quote" }
  | { kind: "item"; indent: number; bare: boolean; ended: boolean }
  | { kind: "note" }
  | {
      kind: "directive";
      fence: number;
      indent: number;
      name: string;
      drawn: boolean;
      opening: string;
      line: number;
      children: Child[];
      list: string | undefined;
    };

/** A block a directive's block holds: its node type, or a typed block the renderer keeps typed
 *  there, with the held lines of its header (`line`) and closing fence (`close`, none where the
 *  text leaves it open), the lines as written they stand for (`opening`, `fence`) and the blocks
 *  it holds, so that where it comes to stand in a block its type does not name it can draw as
 *  text after all (`placed`). */
type Child = string | TypedChild;

type TypedChild = {
  name: string;
  line: number;
  opening: string;
  close: number | undefined;
  fence: string;
  children: Child[];
};

function childType(child: Child): string {
  return typeof child === "string" ? child : child.name;
}

const NOTE_INDENT = 4;

/** What a line of the held text is until the inline scan reads it: its words as written, the
 *  text of a paragraph or a heading, or a table row. */
type LineKind = "written" | "inline" | "row";

/** The leaf block open at the line last read, with what each kind keeps while it is open. A
 *  paragraph keeps its lines, and whether it opens its list item, where a task's box may start it
 *  (`boxed`). A fence keeps its mark and its indent, and a Mermaid fence the line its figure's
 *  summary stands on (`summary`, -1 for any other fence), which one still open at the text's end
 *  draws none of: the renderer draws such a fence as code. Indented code keeps whether it opened
 *  on a line some container did not reach and no line of its own has gone on in it (`lazy`): the
 *  renderer's parser then holds the line that ends it to no rule for interrupting it. A block of
 *  HTML keeps the closer that ends it, whether a comment is open in it, and its words before that
 *  comment (`head`), which the words after the comment join, the comment and its line ends drawn
 *  as nothing. */
type Leaf =
  | { readonly kind: "none" }
  | { readonly kind: "paragraph"; readonly lines: string[]; readonly boxed: boolean }
  | {
      readonly kind: "fence";
      readonly mark: string;
      readonly indent: number;
      readonly summary: number;
    }
  | { readonly kind: "indented"; lazy: boolean }
  | { readonly kind: "html"; readonly end: RegExp | undefined; inComment: boolean; head: string }
  | { readonly kind: "table" };

const NO_LEAF: Leaf = { kind: "none" };
const TABLE: Leaf = { kind: "table" };

/** What the open leaf block does with a line (`continueLeaf`): takes it, or leaves it to be read
 *  on, `after code` where the line ended indented code that was not `lazy`, which holds the
 *  containers the line opens to the rule for interrupting a paragraph. */
type LeafStep = "took" | "on" | "after code";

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
/** A fence's language: the first word of its info string. */
const FENCE_LANGUAGE = /[^ \t]+/;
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
 *  which waits for every definition and footnote the text holds, wherever they are. A line is
 *  read in phases: into the open containers (`reachContainers`), on in the open leaf block
 *  (`continueLeaf`), past the containers it does not reach, into the containers it opens
 *  (`openContainers`), and then as its text (`readText`). */
class HeldBlocks {
  private readonly lines: string[] = [];
  private readonly kinds: LineKind[] = [];
  private readonly containers: Container[] = [];
  private readonly links = new Set<string>();
  private readonly notes = new Set<string>();
  private leaf: Leaf = NO_LEAF;
  /** Whether the last line opened an item with nothing after its marker, so this line may hold
   *  the item's first words. */
  private bareItem = false;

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
    const reached = this.reachContainers(line);
    if (reached === undefined) return;
    const { matched, pos } = reached;
    const all = matched === this.containers.length;
    const indent = indentAt(line, pos);
    const blank = pos + indent >= line.length;
    const step = this.continueLeaf(line, all, pos, indent, blank);
    if (step === "took") return;
    if (!all) {
      const leaf = this.leaf;
      if (leaf.kind === "paragraph" && !blank && !this.interrupts(line, pos, indent, false)) {
        leaf.lines.push(line.slice(pos));
        return;
      }
      this.closeParagraph();
      for (let at = this.containers.length - 1; at >= matched; at -= 1)
        this.endDirective(at, undefined);
      this.containers.length = matched;
    }
    if (blank) {
      this.closeParagraph();
      this.push("", "written");
      return;
    }
    // The renderer's parser holds every container a line opens to the rule for one that interrupts
    // what was open before the line, however many it opens.
    const opened = this.openContainers(
      line,
      pos,
      this.leaf.kind === "paragraph" || step === "after code"
    );
    if (opened === undefined) return;
    // A task's box stands at the start of its item's first content, which an item opened bare
    // holds on the line after its marker.
    this.readText(
      line,
      opened.pos,
      all,
      opened.item,
      opened.item || (bareItem && all && !opened.any)
    );
  }

  /** How far `line` reaches into the open containers: how many it goes on in, and where its text
   *  starts past their markers; undefined where it is a directive's closing fence, which closes
   *  that directive's block. */
  private reachContainers(line: string): { matched: number; pos: number } | undefined {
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
          return undefined;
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
    return { matched, pos };
  }

  /** `line` read on in the open leaf block, which takes it where it goes on there: `all` says the
   *  line reached every open container, `pos` where its text starts past their markers, `indent`
   *  its spaces there, and `blank` that nothing follows them. A fence, a block of HTML, indented
   *  code or a table the line does not go on in ends before it. */
  private continueLeaf(
    line: string,
    all: boolean,
    pos: number,
    indent: number,
    blank: boolean
  ): LeafStep {
    const leaf = this.leaf;
    switch (leaf.kind) {
      case "fence": {
        if (!all) break;
        const close = FENCE_CLOSE.exec(line.slice(pos))?.[1];
        if (close !== undefined && close[0] === leaf.mark[0] && close.length >= leaf.mark.length) {
          this.leaf = NO_LEAF;
        } else {
          this.push(line.slice(pos + Math.min(indent, leaf.indent)), "written");
        }
        return "took";
      }
      case "html":
        if (!all) {
          this.endHtml(leaf);
          return "on";
        }
        if (leaf.end === undefined && blank) {
          this.endHtml(leaf);
          this.push("", "written");
        } else {
          this.html(line.slice(pos), leaf);
        }
        return "took";
      case "indented":
        if (all && (blank || indent >= 4)) {
          if (!blank) leaf.lazy = false;
          this.push(blank ? "" : line.slice(pos + 4), "written");
          return "took";
        }
        // The renderer's parser holds indented code open past blank lines, so a list item that
        // ends it is held to the rule for one that interrupts a paragraph.
        this.leaf = NO_LEAF;
        return leaf.lazy ? "on" : "after code";
      case "table":
        if (all && !blank && !this.interrupts(line, pos, indent, false)) {
          this.push(line.slice(pos), "row");
          return "took";
        }
        break;
      default:
        return "on";
    }
    this.leaf = NO_LEAF;
    return "on";
  }

  /** Opens each container `line` opens from `pos`, `interrupting` where they interrupt what was
   *  open before the line: where its text starts past their markers, whether the last it opened
   *  is a list item, and whether it opened any; undefined where it opened a directive's block,
   *  whose opening fence holds nothing more. */
  private openContainers(
    line: string,
    from: number,
    interrupting: boolean
  ): { pos: number; item: boolean; any: boolean } | undefined {
    let pos = from;
    let item = false;
    let any = false;
    while (this.opensContainers) {
      const at = pos + indentAt(line, pos);
      if (at - pos > 3) break;
      if (line[at] === ">") {
        this.closeParagraph();
        this.child("blockquote");
        this.containers.push({ kind: "quote" });
        pos = at + 1;
        if (line[pos] === " ") pos += 1;
        item = false;
        any = true;
        continue;
      }
      NOTE_LABEL.lastIndex = at;
      const note = NOTE_LABEL.exec(line);
      if (note !== null) {
        this.closeParagraph();
        this.child("footnote_definition");
        this.containers.push({ kind: "note" });
        this.notes.add(labelKey(note[1]));
        this.push(note[1], "written");
        pos = at + note[0].length;
        pos += indentAt(line, pos);
        item = false;
        any = true;
        continue;
      }
      DIRECTIVE_OPEN.lastIndex = at;
      const directive = line[at] === ":" ? DIRECTIVE_OPEN.exec(line) : null;
      if (directive !== null) {
        this.openDirective(directive, at - pos, line.slice(at));
        return undefined;
      }
      const width = this.listItem(line, at, interrupting);
      if (width === 0) break;
      this.closeParagraph();
      // The marker `listItem` read: a bullet's character, or an ordered item's delimiter, names
      // the list, which another marker ends.
      LIST_MARKER.lastIndex = at;
      const marker = LIST_MARKER.exec(line)?.[0] ?? "";
      this.child(marker.length > 1 ? "ordered_list" : "bullet_list", marker.at(-1));
      const indent = at - pos + width;
      pos = Math.min(at + width, line.length);
      const bare = pos + indentAt(line, pos) >= line.length;
      this.containers.push({ kind: "item", indent, bare, ended: false });
      item = true;
      any = true;
    }
    return { any, item, pos };
  }

  /** `line`'s text from `pos`, past every container's marker it carries: a blank rest, a line of
   *  the open paragraph or what ends it, or the leaf block it opens. `all` says the line reached
   *  every container open before it, `item` that it opened a list item, and `boxed` that a
   *  paragraph it opens may start with a task's box. */
  private readText(line: string, pos: number, all: boolean, item: boolean, boxed: boolean): void {
    const at = pos + indentAt(line, pos);
    if (at >= line.length) {
      this.closeParagraph();
      this.push("", "written");
      this.bareItem = item;
      return;
    }
    const leaf = this.leaf;
    if (leaf.kind === "paragraph") {
      if (at - pos <= 3 && this.paragraphEnds(line, pos, at)) return;
      if (!this.interrupts(line, pos, at - pos, true)) {
        leaf.lines.push(line.slice(pos));
        return;
      }
      this.closeParagraph();
    }
    if (at - pos >= 4) {
      this.leaf = { kind: "indented", lazy: !all };
      this.child("code_block");
      this.push(line.slice(pos + 4), "written");
      return;
    }
    FENCE_OPEN.lastIndex = at;
    const fence = FENCE_OPEN.exec(line);
    if (fence !== null) {
      this.openFence(fence[0], at - pos, line.slice(FENCE_OPEN.lastIndex));
      return;
    }
    HEADING.lastIndex = at;
    const heading = HEADING.exec(line);
    if (heading !== null) {
      const words = line
        .slice(at + heading[0].length)
        .trim()
        .replace(HEADING_CLOSE, "");
      this.child("heading");
      this.push(words, "inline");
      return;
    }
    const first = line[at];
    if ((first === "-" || first === "*" || first === "_") && RULE.test(line.slice(pos))) {
      this.child("hr");
      this.push("", "written");
      return;
    }
    if (first === "<") {
      const rest = line.slice(at);
      const html = HTML_BLOCKS.find(([start]) => start.test(rest));
      if (html !== undefined || TAG_LINE.test(rest)) {
        // The renderer's parse wraps a block of HTML in a paragraph (`remarkHtmlBlockParagraphs`).
        const block: Leaf = { end: html?.[1], head: "", inComment: false, kind: "html" };
        this.child("paragraph");
        this.leaf = block;
        this.html(line.slice(pos), block);
        return;
      }
    }
    this.leaf = { boxed, kind: "paragraph", lines: [line.slice(pos)] };
  }

  /** Opens a fence of `mark`, `indent` spaces in, whose info string is `info`: a Mermaid one,
   *  whose language is the info string's first word, draws its figure's summary first. */
  private openFence(mark: string, indent: number, info: string): void {
    const language = FENCE_LANGUAGE.exec(info)?.[0];
    const summary = isMermaidLanguage(language) ? this.lines.length : -1;
    if (summary >= 0) this.push(MERMAID_SOURCE_SUMMARY, "written");
    this.child("code_block");
    this.leaf = { indent, kind: "fence", mark, summary };
  }

  /** Opens the directive block `open` reads, `indent` spaces in, on its opening fence `opening`:
   *  drawn as a typed block, by its header, or none for an ask, whose card draws only its words,
   *  where the schema takes its opener (`typedBlockRefusal`), until its content proves to break
   *  its rule (`endDirective`); otherwise as its fence lines around its words, as the renderer
   *  draws a block the schema refuses. Where it stands is decided as it ends (`endDirective`).
   *  A label is a paragraph the block holds first. */
  private openDirective(open: RegExpExecArray, indent: number, opening: string): void {
    this.closeParagraph();
    const name = open[2];
    const type = BLOCK_TYPES.get(name);
    const attributes = directiveAttributes(open[4] ?? "");
    const drawn =
      type !== undefined &&
      typedBlockRefusal(compiledBlockSchema, { attributes, name }) === undefined;
    this.containers.push({
      children: open[3] === undefined ? [] : ["paragraph"],
      drawn,
      fence: open[1].length,
      indent,
      kind: "directive",
      line: this.lines.length,
      list: undefined,
      name,
      opening,
    });
    const words = !drawn ? opening : type.name === "ask" ? "" : typedHeader(type, attributes);
    this.push(words, "written");
  }

  /** Ends the directive block at `index` in the containers, and each block inside it, on its
   *  closing fence `fence`. */
  private closeDirective(index: number, fence: string): void {
    if (this.leaf.kind === "html") this.endHtml(this.leaf);
    this.closeParagraph();
    this.leaf = NO_LEAF;
    for (let at = this.containers.length - 1; at > index; at -= 1) this.endDirective(at, undefined);
    this.endDirective(index, fence);
    this.containers.length = index;
  }

  /** Ends the directive block at `index` in the containers, on its closing fence `fence` or with
   *  none, as one the text leaves open ends: one drawn as a typed block stays so where the blocks
   *  it holds fit its type's content rule (`contentFits`), as the renderer checks a block before
   *  it builds it, and draws its fence lines as written otherwise (`drawnAsText`). Where it
   *  stands then decides it, and the typed blocks it held where it draws as text (`placed`): a
   *  directive block it stands in directly, or none. Such a block then holds it, or the
   *  paragraphs of its fence lines around the blocks it held. */
  private endDirective(index: number, fence: string | undefined): void {
    const directive = this.containers[index];
    if (directive.kind !== "directive") return;
    const block: TypedChild = {
      children: directive.children,
      close: fence === undefined ? undefined : this.lines.length,
      fence: fence ?? "",
      line: directive.line,
      name: directive.name,
      opening: directive.opening,
    };
    if (fence !== undefined) this.push("", "written");
    const typed =
      directive.drawn &&
      contentFits(compiledBlockSchema, directive.name, directive.children.map(childType));
    const parent = this.containers[index - 1];
    const holder = parent?.kind === "directive" ? parent.name : undefined;
    const standing = this.placed(typed ? [block] : this.drawnAsText(block), holder);
    if (parent?.kind !== "directive") return;
    parent.list = undefined;
    parent.children.push(...standing);
  }

  /** `children`, standing directly in a directive block named `holder` (undefined for anything
   *  else), each typed block among them whose type names its parents and not `holder` drawn as
   *  text, as the renderer's read-only parse draws one: it can build such a block nowhere else.
   *  The blocks one drawn so held then stand where it stood, so they are placed there in turn. */
  private placed(children: Child[], holder: string | undefined): Child[] {
    return children.flatMap((child) => {
      if (typeof child === "string") return [child];
      const parents = BLOCK_TYPES.get(child.name)?.parents ?? [];
      if (parents.length === 0 || (holder !== undefined && parents.includes(holder))) {
        return [child];
      }
      return this.placed(this.drawnAsText(child), holder);
    });
  }

  /** Draws the directive block `block` as its fence lines as written, its opening line in place
   *  of its header, as the renderer draws a block it does not build, and gives the blocks that
   *  then stand in its place: the paragraphs of its fence lines around the blocks it held. */
  private drawnAsText(block: TypedChild): Child[] {
    this.lines[block.line] = block.opening;
    if (block.close === undefined) return ["paragraph", ...block.children];
    this.lines[block.close] = block.fence;
    return ["paragraph", ...block.children, "paragraph"];
  }

  /** Notes a block of the node type `type` as the next the directive block it stands in directly
   *  holds, where it stands in one; an item of the list `marker` names that list once. */
  private child(type: string, marker?: string): void {
    const parent = this.containers.at(-1);
    if (parent?.kind !== "directive" || (marker !== undefined && parent.list === marker)) return;
    parent.children.push(type);
    parent.list = marker;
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
    const leaf = this.leaf;
    if (leaf.kind !== "paragraph" || !DELIMITER_ROW.test(rest) || !/[|:]/.test(rest)) return false;
    const head = leaf.lines[leaf.lines.length - 1];
    if (rowCells(head).length !== rowCells(rest).length) return false;
    leaf.lines.pop();
    this.closeParagraph();
    this.child("table");
    this.push(head, "row");
    this.leaf = TABLE;
    return true;
  }

  /** A line of the block of HTML `block`, as the renderer draws it: its characters, less each
   *  comment and all of a comment left open, the words on either side of a comment one; the block
   *  ends where its closer stands. */
  private html(line: string, block: Extract<Leaf, { kind: "html" }>): void {
    if (block.end?.test(line)) this.leaf = NO_LEAF;
    let kept = block.head;
    block.head = "";
    let from = 0;
    for (;;) {
      if (block.inComment) {
        const close = commentClose(line, from);
        if (close < 0) break;
        from = close;
        block.inComment = false;
      }
      const open = line.indexOf("<!--", from);
      if (open < 0) {
        kept += line.slice(from);
        break;
      }
      kept += line.slice(from, open);
      from = open + 4;
      block.inComment = true;
      if (line[from] === ">") {
        from += 1;
        block.inComment = false;
      } else if (line.startsWith("->", from)) {
        from += 2;
        block.inComment = false;
      }
    }
    if (block.inComment && this.leaf === block) {
      block.head = kept;
    } else if (kept.trim() !== "" || line.trim() === "") {
      this.push(kept, "written");
    }
  }

  /** Ends the block of HTML `block`, with its words before a comment it leaves open. */
  private endHtml(block: Extract<Leaf, { kind: "html" }>): void {
    if (block.head !== "") this.push(block.head, "written");
    block.head = "";
    this.leaf = NO_LEAF;
  }

  /** Keeps the open paragraph's text for the inline scan, less the definitions it opens with and
   *  a task's box it opens with, which no `heading` it underlines opens with. */
  private closeParagraph(heading = false): void {
    const leaf = this.leaf;
    if (leaf.kind !== "paragraph") return;
    this.leaf = NO_LEAF;
    const text = leaf.lines.join("\n");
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
    if (leaf.boxed && !heading && from === 0) from = TASK_BOX.exec(text)?.[0].length ?? 0;
    if (from < text.length) {
      this.child(heading ? "heading" : "paragraph");
      this.push(text.slice(from), "inline");
    }
  }

  /** The held text's words. */
  words(): string {
    const leaf = this.leaf;
    if (leaf.kind === "html") this.endHtml(leaf);
    this.closeParagraph();
    for (let at = this.containers.length - 1; at >= 0; at -= 1) this.endDirective(at, undefined);
    const { kinds, lines } = this;
    if (leaf.kind === "fence" && leaf.summary >= 0) {
      lines.splice(leaf.summary, 1);
      kinds.splice(leaf.summary, 1);
    }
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

/** The attributes a directive's opener writes between its braces, as the renderer's parser reads
 *  them (`mdast-util-directive`): each name to its value, its character references decoded, its
 *  last `#` as `id`, and its `.` classes joined as `class`. */
function directiveAttributes(written: string): Record<string, string> {
  const attributes: Record<string, string> = {};
  for (const [, prefix, name, double, single, bare] of written.matchAll(DIRECTIVE_ATTRIBUTE)) {
    if (prefix === "#") attributes.id = decoded(name);
    else if (prefix === ".") {
      attributes.class =
        attributes.class === undefined ? decoded(name) : `${attributes.class} ${decoded(name)}`;
    } else attributes[name] = decoded(double ?? single ?? bare ?? "");
  }
  return attributes;
}

/** `text` with each character reference it holds as the character it names. */
function decoded(text: string): string {
  if (!text.includes("&")) return text;
  let words = "";
  let from = 0;
  for (let at = text.indexOf("&"); at >= 0; at = text.indexOf("&", at + 1)) {
    const reference = characterReference(text, at);
    if (reference === undefined) continue;
    words += text.slice(from, at) + reference[0];
    from = reference[1];
    at = from - 1;
  }
  return words + text.slice(from);
}

/** The words a typed block's header draws (`renderTypedBlock`) for the `attributes` its opener
 *  writes (`directiveAttributes`): its name, with its id against it where its type is named by its
 *  id (`NAMED_BY_IDENTITY`), then its kind and its title, then each other attribute's name and
 *  value in the schema's order, the schema's default where the opener writes none, and an
 *  attribute that points at blocks by the words of each pointer (`pointerWords`), never one the
 *  server owns, and nothing for an empty one. */
function typedHeader(
  type: (typeof compiledBlockSchema.types)[number],
  attributes: Readonly<Record<string, string>>
): string {
  let kind = "";
  let title = "";
  const others: string[] = [];
  for (const [name, attribute] of Object.entries(type.attributes)) {
    const fallback = attribute.default;
    const value =
      attributes[name] ??
      (fallback === undefined
        ? ""
        : Array.isArray(fallback)
          ? JSON.stringify(fallback)
          : String(fallback));
    if (attribute.server === true || value === "") continue;
    if (attribute.kind === "block[]") {
      const pointers = parseBlockPointerValue(value) ?? [];
      if (pointers.length > 0) {
        others.push(`${name} ${pointers.map((pointer) => pointerWords(pointer)).join(" ")}`);
      }
    } else if (name === "kind") kind = value;
    else if (name === "title") title = value;
    else others.push(`${name} ${value}`);
  }
  const naming = NAMED_BY_IDENTITY[type.name] === true ? (attributes.id ?? "") : "";
  return [`${type.name.replaceAll("_", " ")}${naming}${kind}${title}`, ...others].join(" ");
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
