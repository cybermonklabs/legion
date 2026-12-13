// Quote reply's Markdown: the words a reader selected, read from the elements the page draws them
// with into the document tree that draws them again, and written by the one serializer, as
// GitHub's Quote reply turns the selected HTML into Markdown. Inside a text the page drew from
// Markdown (`MarkdownBody`, `.dispatch-markdown`), bold, italics, strikethrough, code spans, code
// blocks, links, pictures, headings, quotes, list items and table rows stay those nodes and marks;
// outside one - an author's name, a list the page lays its replies out in - the same elements are
// the page's own and are their words. No escape and no delimiter is written here: the serializer
// writes the tree (`selectionMarkdown`).
import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";

import type { MarkdownEngine } from "../refs/markdown-engine";

/** The class every text the page draws from Markdown carries (`markdownClassName`). */
const MARKDOWN_CLASS = "dispatch-markdown";

/** The elements that open a block of their own whatever their style says. */
const BLOCK_TAGS: Record<string, true> = {
  ADDRESS: true,
  ARTICLE: true,
  ASIDE: true,
  BLOCKQUOTE: true,
  DD: true,
  DETAILS: true,
  DIV: true,
  DL: true,
  DT: true,
  FIELDSET: true,
  FIGCAPTION: true,
  FIGURE: true,
  FOOTER: true,
  FORM: true,
  H1: true,
  H2: true,
  H3: true,
  H4: true,
  H5: true,
  H6: true,
  HEADER: true,
  HR: true,
  LI: true,
  MAIN: true,
  NAV: true,
  OL: true,
  P: true,
  PRE: true,
  SECTION: true,
  SUMMARY: true,
  TABLE: true,
  TBODY: true,
  TFOOT: true,
  THEAD: true,
  TR: true,
  UL: true,
};

/** Controls and media: what a reader selects across them is the words around them. */
const SKIPPED_TAGS: Record<string, true> = {
  AUDIO: true,
  BUTTON: true,
  CANVAS: true,
  IFRAME: true,
  INPUT: true,
  NOSCRIPT: true,
  OPTION: true,
  SCRIPT: true,
  SELECT: true,
  STYLE: true,
  SVG: true,
  TEMPLATE: true,
  TEXTAREA: true,
  VIDEO: true,
};

const CODE_TAGS: Record<string, true> = { CODE: true, KBD: true, SAMP: true };

/** The mark each inline element of a rendered body draws. */
const INLINE_MARKS: Record<string, string> = {
  B: "strong",
  DEL: "strike_through",
  EM: "emphasis",
  I: "emphasis",
  S: "strike_through",
  STRIKE: "strike_through",
  STRONG: "strong",
};

/** One node of a selection's tree: a node of the engine's schema as `toJSON` writes one. */
type SelectedNode = DocumentJSON;
type SelectedMark = NonNullable<DocumentJSON["marks"]>[number];

interface Context {
  /** Inside an element that keeps its text's own line breaks (`white-space: pre*`). */
  readonly keepsLines: boolean;
  /** Inside a text the page drew from Markdown, whose elements are that Markdown's nodes. */
  readonly markdown: boolean;
}

/** Where the inline content of the block being built stood when an element opened, and how many
 *  blocks had ended by then: a mark is the content's only where no block ended inside it. */
interface InlineMark {
  readonly index: number;
  readonly blocks: number;
}

/** The tree being built: the container blocks land in (the document, a quote or a list item), the
 *  inline content of the block being built, and that block's type. */
class Builder {
  private container: SelectedNode[] = [];
  private inline: SelectedNode[] = [];
  private block: SelectedNode = { type: "paragraph" };
  private ended = 0;

  get atLineStart(): boolean {
    return this.inline.length === 0 || this.inline.at(-1)?.type === "hardbreak";
  }

  /** Appends words; at the start of a line their leading spaces go, and a space after a space
   *  is one space, as the page draws them. */
  text(value: string): void {
    let text = this.atLineStart ? value.trimStart() : value;
    if (this.inline.at(-1)?.text?.endsWith(" ") && text.startsWith(" ")) text = text.slice(1);
    if (text !== "") this.inline.push({ text, type: "text" });
  }

  /** Appends an inline node: a code span's text, a picture, a hard break. */
  leaf(node: SelectedNode): void {
    this.inline.push(node);
  }

  mark(): InlineMark {
    return { blocks: this.ended, index: this.inline.length };
  }

  /** Puts `mark` on the words appended since `start`, outside the spaces at their edges and the
   *  hard breaks that end them, where they hold words and no block ended inside them. */
  markSince(start: InlineMark, mark: SelectedMark): void {
    if (start.blocks !== this.ended) return;
    const added = this.inline.slice(start.index);
    const worded = (node: SelectedNode | undefined) =>
      node !== undefined && node.type !== "hardbreak" && (node.text ?? " ").trim() !== "";
    const first = added.findIndex(worded);
    let last = added.length - 1;
    while (last >= 0 && !worded(added[last])) last -= 1;
    if (first < 0) return;
    const marked: SelectedNode[] = [];
    for (const [at, node] of added.entries()) {
      if (at < first || at > last) {
        marked.push(node);
        continue;
      }
      const text = node.text;
      const lead = at === first && text !== undefined ? text.length - text.trimStart().length : 0;
      const end = at === last && text !== undefined ? text.trimEnd().length : (text?.length ?? 0);
      if (text !== undefined && lead > 0) marked.push({ ...node, text: text.slice(0, lead) });
      const core = text === undefined ? node : { ...node, text: text.slice(lead, end) };
      const marks = (node.marks ?? []).filter((held) => held.type !== mark.type);
      marked.push({ ...core, marks: [...marks, mark] });
      if (text !== undefined && end < text.length) marked.push({ ...node, text: text.slice(end) });
    }
    this.inline.splice(start.index, added.length, ...marked);
  }

  /** Ends the block being built; one that holds no words is dropped. */
  flush(): void {
    let last = this.inline.at(-1);
    while (last !== undefined && (last.type === "hardbreak" || last.text?.trimEnd() === "")) {
      this.inline.pop();
      last = this.inline.at(-1);
    }
    if (last?.text !== undefined) {
      this.inline[this.inline.length - 1] = { ...last, text: last.text.trimEnd() };
    }
    if (this.inline.length > 0) this.container.push({ ...this.block, content: this.inline });
    this.inline = [];
    this.block = { type: "paragraph" };
    this.ended += 1;
  }

  /** A whole block of its own: a code block, a rule, a list. */
  push(node: SelectedNode): void {
    this.flush();
    this.container.push(node);
  }

  /** Builds `children` as a heading of `level`. */
  heading(level: number, children: () => void): void {
    this.flush();
    this.block = { attrs: { level }, type: "heading" };
    children();
    this.flush();
  }

  /** The blocks `children` builds, in a container of their own. */
  within(children: () => void): SelectedNode[] {
    this.flush();
    const outer = this.container;
    this.container = [];
    children();
    this.flush();
    const inner = this.container;
    this.container = outer;
    return inner;
  }

  /** The blocks built at the top. */
  blocks(): SelectedNode[] {
    this.flush();
    return this.container;
  }
}

/**
 * The tree of the words `range` selects under `root`, as blocks of a document of the engine's
 * schema - a paragraph, a list, a quote, a code block - in the order they read. Text the page does
 * not show as words (controls, icons, text only a screen reader hears, a host's chrome marked
 * `data-quote-skip`) is left out. Nothing here needs the engine: its serializer writes the tree
 * once it has loaded (`selectionMarkdown`).
 */
export function selectionTree(range: Range, root: Node): SelectedNode[] {
  const builder = new Builder();

  /** The selected part of every text under `node`, as the characters it holds. */
  const selectedText = (node: Node): string => {
    if (node.nodeType === Node.TEXT_NODE) {
      const data = (node as Text).data;
      const start = node === range.startContainer ? range.startOffset : 0;
      const end = node === range.endContainer ? range.endOffset : data.length;
      return data.slice(start, end);
    }
    let text = "";
    for (const child of node.childNodes) {
      if (range.intersectsNode(child)) text += selectedText(child);
    }
    return text;
  };

  const style = (element: Element): CSSStyleDeclaration | undefined => {
    try {
      return getComputedStyle(element);
    } catch {
      return undefined;
    }
  };

  const unseen = (element: Element, computed: CSSStyleDeclaration | undefined): boolean =>
    SKIPPED_TAGS[element.tagName.toUpperCase()] === true ||
    element.hasAttribute("hidden") ||
    element.hasAttribute("data-quote-skip") ||
    element.getAttribute("aria-hidden") === "true" ||
    element.getAttribute("role") === "img" ||
    element.classList.contains("sr-only") ||
    computed?.display === "none" ||
    computed?.visibility === "hidden";

  const isBlock = (element: Element, computed: CSSStyleDeclaration | undefined): boolean => {
    const display = computed?.display ?? "";
    if (display === "contents") return false;
    if (BLOCK_TAGS[element.tagName.toUpperCase()] === true) return true;
    return display !== "" && !display.startsWith("inline");
  };

  const children = (node: Node, ctx: Context): void => {
    for (const child of node.childNodes) walk(child, ctx);
  };

  /** A list the selection reaches: each item it crosses, numbered from the place the page numbers
   *  its first one, with its task box where it has one. */
  const list = (element: Element, ctx: Context): void => {
    const ordered = element.tagName.toUpperCase() === "OL";
    const start = Number(element.getAttribute("start") ?? "1");
    const items: SelectedNode[] = [];
    let order: number | undefined;
    for (const [place, item] of [...element.children].entries()) {
      if (item.tagName.toUpperCase() !== "LI" || !range.intersectsNode(item)) continue;
      const content = builder.within(() => children(item, ctx));
      if (content.length === 0) continue;
      order ??= (Number.isFinite(start) ? start : 1) + place;
      const checkbox = item.querySelector(
        ":scope > input[type=checkbox], :scope > * > input[type=checkbox]"
      );
      const checked =
        checkbox instanceof HTMLInputElement
          ? checkbox.checked
          : item.getAttribute("data-checked") === "true"
            ? true
            : item.getAttribute("data-checked") === "false"
              ? false
              : null;
      items.push({
        attrs: { checked, listType: ordered ? "ordered" : "bullet", spread: content.length > 1 },
        content,
        type: "list_item",
      });
    }
    if (items.length === 0) return;
    // In a quote, a nested list owns the blank line after the item that ends in it.
    const spread = items.slice(0, -1).some((item) => {
      const last = item.content?.at(-1)?.type;
      return last !== "bullet_list" && last !== "ordered_list";
    });
    builder.push({
      attrs: ordered ? { order, spread } : { spread },
      content: items,
      type: ordered ? "ordered_list" : "bullet_list",
    });
  };

  const link = (anchor: Element, ctx: Context): void => {
    // A Dispatch reference the page draws as a chip is the reference it is.
    const reference = anchor.getAttribute("data-dispatch-ref");
    if (reference !== null) {
      builder.text(reference);
      return;
    }
    const href = anchor.getAttribute("data-dispatch-href") ?? anchor.getAttribute("href") ?? "";
    const picture = anchor.querySelector("img");
    if (picture !== null && href !== "") {
      builder.leaf({ attrs: { alt: picture.getAttribute("alt") ?? "", src: href }, type: "image" });
      return;
    }
    const start = builder.mark();
    children(anchor, ctx);
    if (href !== "") builder.markSince(start, { attrs: { href }, type: "link" });
  };

  /** Builds `node` as the node or mark of a rendered body it is, and says whether it is one. */
  const marked = (node: Element, tag: string, inner: Context): boolean => {
    if (tag === "PRE") {
      const code = selectedText(node).replace(/\n+$/, "");
      if (code.trim() === "") return true;
      const language =
        node.getAttribute("data-language") ??
        /(?:^|\s)language-(\S+)/.exec(node.querySelector("code")?.className ?? "")?.[1] ??
        "";
      builder.push({
        attrs: { language },
        content: [{ text: code, type: "text" }],
        type: "code_block",
      });
      return true;
    }
    if (CODE_TAGS[tag] === true) {
      const code = selectedText(node).replace(/\s*\n\s*/g, " ");
      if (code !== "") builder.leaf({ marks: [{ type: "inlineCode" }], text: code, type: "text" });
      return true;
    }
    if (tag === "IMG") {
      const src = node.getAttribute("src") ?? "";
      if (src !== "") {
        builder.leaf({ attrs: { alt: node.getAttribute("alt") ?? "", src }, type: "image" });
      }
      return true;
    }
    if (tag === "A") {
      link(node, inner);
      return true;
    }
    if (tag === "UL" || tag === "OL") {
      list(node, inner);
      return true;
    }
    if (tag === "HR") {
      builder.push({ type: "hr" });
      return true;
    }
    if (tag === "BLOCKQUOTE") {
      const content = builder.within(() => children(node, inner));
      if (content.length > 0) builder.push({ content, type: "blockquote" });
      return true;
    }
    const heading = /^H([1-6])$/.exec(tag);
    if (heading !== null) {
      builder.heading(Number(heading[1]), () => children(node, inner));
      return true;
    }
    if (tag === "TD" || tag === "TH") {
      if (!builder.atLineStart) builder.text(" | ");
      children(node, inner);
      return true;
    }
    const mark = INLINE_MARKS[tag];
    if (mark === undefined) return false;
    const start = builder.mark();
    children(node, inner);
    builder.markSince(start, { type: mark });
    return true;
  };

  function walk(node: Node, ctx: Context): void {
    if (!range.intersectsNode(node)) return;
    if (node.nodeType === Node.TEXT_NODE) {
      const raw = selectedText(node);
      if (raw === "") return;
      if (ctx.keepsLines) {
        // Text that keeps its own line breaks reads one block a line.
        raw.split("\n").forEach((line, index) => {
          if (index > 0) builder.flush();
          builder.text(line.replace(/[\t ]+/g, " "));
        });
        return;
      }
      builder.text(raw.replace(/[\t\n\r\f ]+/g, " ").replace(/\u00a0/g, " "));
      return;
    }
    if (!(node instanceof Element)) return;
    const computed = style(node);
    if (unseen(node, computed)) return;
    const tag = node.tagName.toUpperCase();
    const keepsLines = ctx.keepsLines || (computed?.whiteSpace ?? "").startsWith("pre");
    const markdown = ctx.markdown || node.classList.contains(MARKDOWN_CLASS);
    const inner: Context =
      keepsLines === ctx.keepsLines && markdown === ctx.markdown ? ctx : { keepsLines, markdown };
    if (tag === "BR") {
      if (ctx.keepsLines) builder.flush();
      else if (!builder.atLineStart) builder.leaf({ type: "hardbreak" });
      return;
    }
    if (ctx.markdown && marked(node, tag, inner)) return;
    if (isBlock(node, computed)) {
      builder.flush();
      children(node, inner);
      builder.flush();
      return;
    }
    children(node, inner);
  }

  const within = root instanceof Element ? root : root.parentElement;
  walk(root, { keepsLines: false, markdown: within?.closest(`.${MARKDOWN_CLASS}`) != null });
  return builder.blocks();
}

/** What the one serializer writes for a document of `blocks` (`selectionTree`); `""` for none. */
export function selectionMarkdown(engine: MarkdownEngine, blocks: readonly SelectedNode[]): string {
  if (blocks.length === 0) return "";
  const doc = documentFromJSON(engine.schema, { content: [...blocks], type: "doc" });
  return engine.serialize(doc).replace(/\n+$/, "");
}
