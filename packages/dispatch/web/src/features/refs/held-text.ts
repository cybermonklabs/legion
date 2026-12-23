import {
  isDispatchHtml,
  type MdastNode,
  parseDispatchHtml,
  parseDispatchSpanToken,
} from "@legion/proof-editor/dispatch-spans";
import { directiveAttrs, typedBlockRefusal } from "@legion/proof-editor/typed-block-attributes";
import { contentFits, standsIn } from "@legion/proof-editor/typed-block-content";
import { htmlBlockNames, htmlRawNames } from "micromark-util-html-tag-name";

import { compiledBlockSchema } from "../doc/schema";
import { typedBlockHeader, typedBlockHeaderWords } from "../doc/typed-block-drawing";
import { autolinkEnd, constructEnd, paragraphHTMLReader } from "./code-ranges";
import { characterReference, labelKey } from "./held-text-characters";
import { inlineWords } from "./held-text-inline";
import type { ReferenceNameLookup, ReferenceNaming } from "./markdown-engine";
import { isMermaidLanguage, mermaidFigureLines } from "./mermaid-diagrams";

// The renderer's rules read without its parse: a parse costs about 3.6 ms per KB, and a page of
// earlier turns lands two hundred messages at once.
export function heldWords(markdown: string, names?: ReferenceNameLookup): string {
  // CommonMark reads U+0000 as U+FFFD, as the renderer's parser does.
  const text = markdown.includes("\0") ? markdown.replaceAll("\0", "\uFFFD") : markdown;
  const lines = text.split(LINE_END);
  const matterEnd = frontMatterEnd(lines);
  // The renderer's parser reads a `---` that opens a body as front matter to the body's end, and
  // opens no container while it does.
  const containers = matterEnd >= 0 || !FRONT_MATTER_FENCE.test(lines[0]);
  const naming = names === undefined ? undefined : { names };
  const blocks = new HeldBlocks(naming, containers);
  for (let at = 0; at <= matterEnd; at += 1) blocks.push(lines[at], "written");
  for (let at = matterEnd + 1; at < lines.length; at += 1) blocks.read(withoutTabs(lines[at]));
  return blocks.words();
}

const LINE_END = /\r\n?|\n/;

const FRONT_MATTER_FENCE = /^---[ \t]*$/;

function frontMatterEnd(lines: readonly string[]): number {
  if (!FRONT_MATTER_FENCE.test(lines[0])) return -1;
  for (let at = 1; at < lines.length; at += 1) {
    if (FRONT_MATTER_FENCE.test(lines[at])) return at;
  }
  return -1;
}

// CommonMark measures indents in columns, a tab to the next stop of four.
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
      label: number | undefined;
      children: Child[];
      list: string | undefined;
    };

type Child = string | TypedChild;

type TypedChild = {
  name: string;
  line: number;
  label: number | undefined;
  opening: string;
  close: number | undefined;
  fence: string;
  children: Child[];
};

function childType(child: Child): string {
  return typeof child === "string" ? child : child.name;
}

const NOTE_INDENT = 4;

type LineKind = "written" | "inline" | "row";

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
  | {
      readonly kind: "html";
      readonly end: RegExp | undefined;
      inComment: boolean;
      head: string;
      shown: boolean;
      raw: string;
      readonly first: number;
    }
  | { readonly kind: "table" };

const NO_LEAF: Leaf = { kind: "none" };
const TABLE: Leaf = { kind: "table" };

type LeafStep = "took" | "on" | "after code";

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

const BLOCK_TYPES = new Map(compiledBlockSchema.types.map((type) => [type.name, type]));
// micromark-extension-directive's grammar, as proof-editor's directive-container.ts reads it.
const DIRECTIVE_OPEN =
  /(:{3,})([^\p{P}\p{S}\s](?:(?:[^\p{P}\p{S}\s]|[-_])*[^\p{P}\p{S}\s])?)(\[(?:[^[\]\\\n]|\\.|\[(?:[^[\]\\\n]|\\.)*\])*\])?/uy;
const DIRECTIVE_CLOSE = / {0,3}(:{3,})[ \t]*$/y;
const LINE_REST = /[ \t]*$/y;
const SHORTCUT_ATTRIBUTE = /([#.])([^"'<=>`#.} \t\r\n]+)(?=[#.} \t])/y;
const ATTRIBUTE_NAME = /(?:[^\p{P}\p{S}\s]|[-_])(?:[^\p{P}\p{S}\s]|[-.:_])*/uy;
const ATTRIBUTE_VALUE =
  /[ \t]*=[ \t]*(?:"([^"\r\n]*)"|'([^'\r\n]*)'|([^"'<=>`} \t\r\n]+))(?=[} \t])/y;
const SPACES = /[ \t]*/y;

const FENCE_OPEN = /`{3,}(?=[^`]*$)|~{3,}/y;
const FENCE_LANGUAGE = /[^ \t]+/;
const FENCE_CLOSE = /^ {0,3}(`{3,}|~{3,})[ \t]*$/;
const RULE = /^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/;
const SETEXT_UNDERLINE = /^ {0,3}(?:=+|-+)[ \t]*$/;
const HEADING = /#{1,6}(?=[ \t]|$)/y;
const HEADING_CLOSE = /(?:^|[ \t]+)#+[ \t]*$/;
const LIST_MARKER = /(?:[-+*]|(\d{1,9})[.)])(?=[ \t]|$)/y;
const TASK_BOX = /^[ \t]*\[[ \t\nxX]\](?=\n|[ \t]+[^ \t])/;
const NOTE_LABEL = /\[\^((?:[^\][\\\s]|\\.)+)\]:/y;
const DELIMITER_ROW = /^ {0,3}\|?[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*$/;
const DEFINITION =
  /[ \t]*\[((?:[^\\[\]]|\\.){1,999})\]:[ \t]*\n?[ \t]*(?:<(?:[^<>\n\\]|\\.)*>|([^\s<]\S*))(?:(?:[ \t]+|[ \t]*\n[ \t]*)(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|\((?:[^()\\]|\\.)*\)))?[ \t]*(?:\n|$)/y;

// CommonMark takes a bare definition address only where its parentheses balance.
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

function indentAt(line: string, from: number): number {
  let at = from;
  while (line.charCodeAt(at) === 32) at += 1;
  return at - from;
}

class HeldBlocks {
  private readonly lines: string[] = [];
  private readonly kinds: LineKind[] = [];
  private readonly containers: Container[] = [];
  private readonly links = new Set<string>();
  private readonly notes = new Set<string>();
  private leaf: Leaf = NO_LEAF;
  private bareItem = false;
  private readonly undrawn: number[] = [];
  private readonly marks = new Map<Container | undefined, number>();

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
    // An item opened bare holds its first content, where a task's box stands, on the next line.
    this.readText(
      line,
      opened.pos,
      all,
      opened.item,
      opened.item || (bareItem && all && !opened.any)
    );
  }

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
        if (!all) {
          this.endFence(leaf);
          break;
        }
        const close = FENCE_CLOSE.exec(line.slice(pos))?.[1];
        if (close !== undefined && close[0] === leaf.mark[0] && close.length >= leaf.mark.length) {
          this.endFence(leaf);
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
      const opener = line[at] === ":" ? directiveOpener(line, at) : undefined;
      if (opener !== undefined) {
        this.openDirective(opener, at - pos, line.slice(at));
        return undefined;
      }
      const width = this.listItem(line, at, interrupting);
      if (width === 0) break;
      this.closeParagraph();
      // Another bullet or delimiter starts another list.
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
      if (html !== undefined || isTagLine(rest)) {
        const block: Leaf = {
          end: html?.[1],
          first: this.lines.length,
          head: "",
          inComment: false,
          kind: "html",
          raw: "",
          shown: false,
        };
        this.leaf = block;
        this.html(line.slice(pos), block);
        return;
      }
    }
    this.leaf = { boxed, kind: "paragraph", lines: [line.slice(pos)] };
  }

  private openFence(mark: string, indent: number, info: string): void {
    const language = FENCE_LANGUAGE.exec(info)?.[0];
    const summary = isMermaidLanguage(language) ? this.lines.length : -1;
    if (summary >= 0) this.push("", "written");
    this.child("code_block");
    this.leaf = { indent, kind: "fence", mark, summary };
  }

  private endFence(leaf: Extract<Leaf, { kind: "fence" }>): void {
    if (leaf.summary < 0) return;
    const drawn = mermaidFigureLines(this.lines.slice(leaf.summary + 1).join("\n"));
    if (drawn.length === 0) this.undrawn.push(leaf.summary);
    else this.lines[leaf.summary] = drawn.join("\n");
  }

  private openDirective(opener: DirectiveOpener, indent: number, opening: string): void {
    this.closeParagraph();
    const { attributes, fence, label, name } = opener;
    const type = BLOCK_TYPES.get(name);
    const drawn =
      type !== undefined &&
      typedBlockRefusal(compiledBlockSchema, { attributes, name }) === undefined;
    const line = this.lines.length;
    if (!drawn) this.push(opening, "written");
    // An ask's card draws no header.
    else if (type.name === "ask") this.push("", "written");
    else {
      const values = directiveAttrs(type, attributes, compiledBlockSchema.version);
      this.push(typedBlockHeaderWords(typedBlockHeader(name, values, type)).join(" "), "written");
    }
    const labelLine = label === undefined ? undefined : drawn ? this.lines.length : -1;
    if (label !== undefined && drawn) this.push(label, "inline");
    this.containers.push({
      children: label === undefined ? [] : ["paragraph"],
      drawn,
      fence,
      indent,
      kind: "directive",
      label: labelLine,
      line,
      list: undefined,
      name,
      opening,
    });
  }

  private closeDirective(index: number, fence: string): void {
    if (this.leaf.kind === "html") this.endHtml(this.leaf);
    if (this.leaf.kind === "fence") this.endFence(this.leaf);
    this.closeParagraph();
    this.leaf = NO_LEAF;
    for (let at = this.containers.length - 1; at > index; at -= 1) this.endDirective(at, undefined);
    this.endDirective(index, fence);
    this.containers.length = index;
  }

  private endDirective(index: number, fence: string | undefined): void {
    const directive = this.containers[index];
    if (directive.kind !== "directive") return;
    const block: TypedChild = {
      children: directive.children,
      close: fence === undefined ? undefined : this.lines.length,
      fence: fence ?? "",
      label: directive.label,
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
    const standing = this.place(typed ? [block] : this.drawAsText(block), holder);
    if (parent?.kind !== "directive") return;
    parent.list = undefined;
    parent.children.push(...standing);
  }

  // As the renderer's read-only parse places typed blocks (placedIn).
  private place(children: Child[], holder: string | undefined): Child[] {
    return children.flatMap((child) =>
      typeof child === "string" || standsIn(compiledBlockSchema, child.name, holder)
        ? [child]
        : this.place(this.drawAsText(child), holder)
    );
  }

  // The renderer's drawn block shows its label on its opening line alone.
  private drawAsText(block: TypedChild): Child[] {
    this.lines[block.line] = block.opening;
    if (block.label !== undefined && block.label >= 0) this.lines[block.label] = "";
    const held = block.label === undefined ? block.children : block.children.slice(1);
    if (block.close === undefined) return ["paragraph", ...held];
    this.lines[block.close] = block.fence;
    return ["paragraph", ...held, "paragraph"];
  }

  private child(type: string, marker?: string): void {
    const parent = this.containers.at(-1);
    if (parent?.kind !== "directive" || (marker !== undefined && parent.list === marker)) return;
    parent.children.push(type);
    parent.list = marker;
  }

  // CommonMark lets no empty item, nor one numbered from other than 1, interrupt a paragraph.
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
        return opens && directiveOpener(line, at) !== undefined;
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

  private html(line: string, block: Extract<Leaf, { kind: "html" }>): void {
    if (block.end?.test(line)) this.leaf = NO_LEAF;
    block.raw = block.raw === "" ? line : `${block.raw}\n${line}`;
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
    if (kept.trim() !== "") block.shown = true;
    if (block.inComment && this.leaf === block) {
      block.head = kept;
    } else if (kept.trim() !== "" || line.trim() === "") {
      this.push(kept, "written");
    }
    if (this.leaf !== block) this.htmlEnded(block);
  }

  private endHtml(block: Extract<Leaf, { kind: "html" }>): void {
    if (block.head !== "") this.push(block.head, "written");
    block.head = "";
    this.leaf = NO_LEAF;
    this.htmlEnded(block);
  }

  // The renderer drops a block of nothing but comments, pairs Dispatch's mark spans into marks
  // that draw no tags, and wraps any other block in a paragraph.
  private htmlEnded(block: Extract<Leaf, { kind: "html" }>): void {
    const level = this.containers.at(-1);
    const open = this.marks.get(level) ?? 0;
    const token = parseDispatchSpanToken(block.raw);
    if (token?.type === "open" || (token?.type === "close" && open > 0)) {
      this.marks.set(level, token.type === "open" ? open + 1 : open - 1);
      this.lines.length = block.first;
      this.kinds.length = block.first;
      return;
    }
    const spans = isDispatchHtml(block.raw) ? parseDispatchHtml(block.raw) : null;
    if (spans === null) {
      if (block.shown) this.child("paragraph");
      return;
    }
    this.lines.length = block.first;
    this.kinds.length = block.first;
    const text = spanText(spans);
    for (const line of text.split("\n")) this.push(line, "written");
    if (text.trim() !== "") this.child("paragraph");
  }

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

  // A definition or a footnote anywhere in the text names links before it, so the inline scan
  // waits for the whole text; and the renderer draws a fence still open at the end as code.
  words(): string {
    const leaf = this.leaf;
    if (leaf.kind === "html") this.endHtml(leaf);
    this.closeParagraph();
    for (let at = this.containers.length - 1; at >= 0; at -= 1) this.endDirective(at, undefined);
    const { kinds, lines, undrawn } = this;
    if (leaf.kind === "fence" && leaf.summary >= 0) undrawn.push(leaf.summary);
    for (const at of undrawn.sort((one, other) => other - one)) {
      lines.splice(at, 1);
      kinds.splice(at, 1);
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

interface DirectiveOpener {
  readonly fence: number;
  readonly name: string;
  readonly label: string | undefined;
  readonly attributes: Record<string, string>;
}

function directiveOpener(line: string, at: number): DirectiveOpener | undefined {
  DIRECTIVE_OPEN.lastIndex = at;
  const open = DIRECTIVE_OPEN.exec(line);
  if (open === null) return undefined;
  let end = DIRECTIVE_OPEN.lastIndex;
  let attributes: Record<string, string> = {};
  if (line[end] === "{") {
    const read = directiveAttributes(line, end);
    if (read === undefined) return undefined;
    ({ attributes, end } = read);
  }
  LINE_REST.lastIndex = end;
  if (!LINE_REST.test(line)) return undefined;
  return { attributes, fence: open[1].length, label: open[3]?.slice(1, -1), name: open[2] };
}

// As mdast-util-directive reads them: the last `#` is `id`, and each class joins `class`.
function directiveAttributes(
  line: string,
  from: number
): { attributes: Record<string, string>; end: number } | undefined {
  const attributes: Record<string, string> = {};
  const add = (name: string, value: string): void => {
    attributes[name] =
      name === "class" && attributes.class ? `${attributes.class} ${value}` : value;
  };
  let at = from + 1;
  for (;;) {
    SPACES.lastIndex = at;
    SPACES.test(line);
    at = SPACES.lastIndex;
    if (line[at] === "}") return { attributes, end: at + 1 };
    SHORTCUT_ATTRIBUTE.lastIndex = at;
    const shortcut = SHORTCUT_ATTRIBUTE.exec(line);
    if (shortcut !== null) {
      add(shortcut[1] === "#" ? "id" : "class", decoded(shortcut[2]));
      at = SHORTCUT_ATTRIBUTE.lastIndex;
      continue;
    }
    ATTRIBUTE_NAME.lastIndex = at;
    const name = ATTRIBUTE_NAME.exec(line);
    if (name === null) return undefined;
    at = ATTRIBUTE_NAME.lastIndex;
    SPACES.lastIndex = at;
    SPACES.test(line);
    if (line[SPACES.lastIndex] !== "=") {
      add(name[0], "");
      continue;
    }
    ATTRIBUTE_VALUE.lastIndex = at;
    const value = ATTRIBUTE_VALUE.exec(line);
    if (value === null) return undefined;
    add(name[0], decoded(value[1] ?? value[2] ?? value[3]));
    at = ATTRIBUTE_VALUE.lastIndex;
  }
}

// CommonMark's seventh kind of HTML block start.
function isTagLine(rest: string): boolean {
  const tag =
    ASCII_LETTER.test(rest[1] ?? "") || (rest[1] === "/" && ASCII_LETTER.test(rest[2] ?? ""));
  if (!tag || autolinkEnd(rest, 0, rest.length) >= 0) return false;
  const end = constructEnd(paragraphHTMLReader(rest), 0, rest.length);
  if (end < 0) return false;
  LINE_REST.lastIndex = end;
  return LINE_REST.test(rest);
}

const ASCII_LETTER = /^[A-Za-z]$/;

function spanText(nodes: readonly MdastNode[]): string {
  return nodes.map((node) => node.value ?? spanText(node.children ?? [])).join("");
}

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

// A browser also ends a comment at `--!>`.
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
