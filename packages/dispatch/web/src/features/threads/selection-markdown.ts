import { REFERENCE_TITLE_CLASS } from "@legion/proof-editor/reference-titles";

const MARKDOWN_SELECTOR = ".dispatch-markdown, [data-proof-block-content]";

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
const INLINE_WRAPPERS: Record<string, string> = {
  B: "**",
  DEL: "~~",
  EM: "*",
  I: "*",
  S: "~~",
  STRIKE: "~~",
  STRONG: "**",
};

export function escapeMarkdownText(text: string): string {
  const word = /[\p{L}\p{N}]/u;
  let out = "";
  for (let index = 0; index < text.length; index += 1) {
    const char = text.charAt(index);
    if (char === "_") {
      const intraword = word.test(text.charAt(index - 1)) && word.test(text.charAt(index + 1));
      out += intraword ? "_" : "\\_";
    } else if ("\\`*[]~".includes(char)) {
      out += `\\${char}`;
    } else if (char === "<" && /[A-Za-z/!?]/.test(text.charAt(index + 1))) {
      out += "\\<";
    } else if (char === "&" && /^#?[A-Za-z0-9]+;/.test(text.slice(index + 1))) {
      out += "\\&";
    } else {
      out += char;
    }
  }
  return out;
}

export function escapeLineStart(text: string): string {
  if (/^(-{3,}|=+)\s*$/.test(text)) return `\\${text}`;
  return text
    .replace(/^(#{1,6}(?=\s|$)|>|[-+](?=\s|$)|:::)/, "\\$1")
    .replace(/^(\d{1,9})([.)])(?=\s|$)/, "$1\\$2");
}

function codeSpan(text: string): string {
  const longest = Math.max(0, ...[...text.matchAll(/`+/g)].map((run) => run[0].length));
  const fence = "`".repeat(longest + 1);
  const edgeSpaces = text.startsWith(" ") && text.endsWith(" ") && /[^ ]/.test(text);
  const pad = text.startsWith("`") || text.endsWith("`") || edgeSpaces ? " " : "";
  return `${fence}${pad}${text}${pad}${fence}`;
}

function destination(href: string): string {
  return /[\s()<>]/.test(href) ? `<${href.replace(/[<>]/g, encodeURIComponent)}>` : href;
}

const LINKED_PICTURE = "img[data-link], [data-dispatch-picture], [data-dispatch-doc-picture]";

function readerAddress(address: string, node: Element): string {
  if (address === "" || URL.canParse(address)) return address;
  return URL.canParse(address, node.baseURI) ? new URL(address, node.baseURI).href : address;
}

interface Context {
  readonly prefix: string;
  readonly keepsLines: boolean;
  readonly markdown: boolean;
}

function beforeLink(text: string): string {
  return text.endsWith("!") ? `${text.slice(0, -1)}\\!` : text;
}

class Writer {
  readonly blocks: string[] = [];
  firstContentNode: Node | undefined;
  lastContentNode: Node | undefined;
  private source: { first: Node; last: Node } | undefined;
  private text = "";
  private prefix = "";
  private first = "";
  private pending: { prefix: string; first: string } | undefined;

  open(prefix: string, first: string): void {
    this.flush();
    this.pending = { first, prefix };
  }

  close(): void {
    this.flush();
    this.pending = undefined;
  }

  get atLineStart(): boolean {
    return this.text === "" || this.text.endsWith("\n");
  }

  append(markdown: string, ctx: Context, source?: Node): void {
    let next = markdown;
    if (this.atLineStart) next = next.trimStart();
    if (next === "") return;
    if (this.text === "") {
      this.prefix = this.pending?.prefix ?? ctx.prefix;
      this.first = this.pending?.first ?? "";
      this.pending = undefined;
    }
    if (this.text.endsWith(" ") && next.startsWith(" ")) next = next.slice(1);
    if (next.startsWith("[")) this.text = beforeLink(this.text);
    if (source !== undefined && next.trim() !== "") {
      if (this.source === undefined) this.source = { first: source, last: source };
      else this.source.last = source;
    }
    this.text += next;
  }

  wrapSince(start: { length: number; blocks: number }, open: string, close = open): void {
    if (this.blocks.length !== start.blocks || this.text.length <= start.length) return;
    const inner = this.text.slice(start.length);
    const lead = /^\s*/.exec(inner)?.[0] ?? "";
    const trail = /(\\\n|\s)*$/.exec(inner.slice(lead.length))?.[0] ?? "";
    const core = inner.slice(lead.length, inner.length - trail.length);
    if (core === "") return;
    const before = this.text.slice(0, start.length) + lead;
    this.text = `${open === "[" ? beforeLink(before) : before}${open}${core}${close}${trail}`;
  }

  replaceSince(start: { length: number; blocks: number }, markdown: string, source: Node): void {
    if (this.blocks.length !== start.blocks) return;
    this.source ??= { first: source, last: source };
    this.text = this.text.slice(0, start.length) + markdown;
  }

  mark(): { length: number; blocks: number } {
    return { blocks: this.blocks.length, length: this.text.length };
  }

  block(lines: string, ctx: Context, source: Node): void {
    this.flush();
    this.firstContentNode ??= source;
    this.lastContentNode = source;
    const prefix = this.pending?.prefix ?? ctx.prefix;
    const first = this.pending?.first ?? "";
    this.pending = undefined;
    this.blocks.push(
      lines
        .split("\n")
        .map((line, index) => `${prefix}${index === 0 ? first : " ".repeat(first.length)}${line}`)
        .join("\n")
    );
  }

  flush(): void {
    const body = this.text.replace(/(\\\n|\s)+$/, "");
    this.text = "";
    const source = this.source;
    this.source = undefined;
    if (body === "") return;
    if (source !== undefined) {
      this.firstContentNode ??= source.first;
      this.lastContentNode = source.last;
    }
    const indent = " ".repeat(this.first.length);
    this.blocks.push(
      body
        .split("\n")
        .map((line, index) => `${this.prefix}${index === 0 ? this.first : indent}${line}`)
        .join("\n")
    );
  }
}

export function selectionMarkdown(range: Range, root: Node): string[] {
  return readSelectionMarkdown(range, root).blocks;
}

export function readSelectionMarkdown(range: Range, root: Node) {
  const writer = new Writer();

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

  const text = (node: Text, ctx: Context): void => {
    const raw = selectedText(node);
    if (raw === "") return;
    if (ctx.keepsLines) {
      raw.split("\n").forEach((line, index) => {
        if (index > 0) writer.flush();
        appendText(line.replace(/[\t ]+/g, " "), ctx, node);
      });
      return;
    }
    appendText(raw.replace(/[\t\n\r\f ]+/g, " ").replace(/\u00a0/g, " "), ctx, node);
  };

  const appendText = (value: string, ctx: Context, node: Text): void => {
    const escaped = escapeMarkdownText(value);
    writer.append(writer.atLineStart ? escapeLineStart(escaped.trimStart()) : escaped, ctx, node);
  };

  const listItem = (item: Element, ctx: Context): void => {
    const list = item.parentElement;
    const tag = list?.tagName.toUpperCase();
    let bullet = "- ";
    if (tag === "OL" && list !== null) {
      const start = Number(list.getAttribute("start") ?? "1");
      const place = [...list.children].filter((one) => one.tagName === item.tagName).indexOf(item);
      bullet = `${(Number.isFinite(start) ? start : 1) + Math.max(0, place)}. `;
    }
    const checkbox = item.querySelector(
      ":scope > input[type=checkbox], :scope > * > input[type=checkbox]"
    );
    const checked = item.getAttribute("data-checked");
    if (checkbox instanceof HTMLInputElement) {
      bullet += checkbox.checked ? "[x] " : "[ ] ";
    } else if (checked === "true" || checked === "false") {
      bullet += checked === "true" ? "[x] " : "[ ] ";
    }
    writer.open(ctx.prefix, bullet);
    children(item, { ...ctx, prefix: ctx.prefix + " ".repeat(bullet.length) });
    writer.close();
  };

  const codeBlock = (pre: Element, ctx: Context): void => {
    const code = selectedText(pre).replace(/\n+$/, "");
    if (code.trim() === "") return;
    const language =
      pre.getAttribute("data-language") ??
      /(?:^|\s)language-(\S+)/.exec(pre.querySelector("code")?.className ?? "")?.[1] ??
      "";
    const longest = Math.max(0, ...[...code.matchAll(/`{3,}/g)].map((run) => run[0].length));
    const fence = "`".repeat(Math.max(3, longest + 1));
    writer.block(`${fence}${language}\n${code}\n${fence}`, ctx, pre);
  };

  const link = (anchor: Element, ctx: Context): void => {
    const authored = anchor.getAttribute("data-dispatch-authored-link");
    const chip = authored === null ? null : anchor.querySelector(".dispatch-reference");
    const reference =
      anchor.getAttribute("data-dispatch-ref") ??
      (anchor.classList.contains(REFERENCE_TITLE_CLASS)
        ? anchor.getAttribute("data-dispatch-href")
        : null);
    const linked = anchor.matches(LINKED_PICTURE) ? anchor : anchor.querySelector(LINKED_PICTURE);
    if (
      reference !== null &&
      linked === null &&
      anchor.hasAttribute("href") &&
      (authored === null || (chip !== null && range.intersectsNode(chip)))
    ) {
      writer.append(reference, ctx, anchor);
      return;
    }
    const address =
      anchor.getAttribute("data-dispatch-href") ??
      (authored || anchor.getAttribute("href") || reference || "");
    const target = linked !== null && authored === null ? (reference ?? address) : address;
    const href = linked === null && target.startsWith("/") ? target : readerAddress(target, anchor);
    const image =
      linked?.querySelector("img") ??
      (linked === anchor || !linked?.hasChildNodes() ? linked : null);
    if (linked !== null && image !== null && range.intersectsNode(image)) {
      const source =
        linked.getAttribute("data-dispatch-picture") ??
        linked.getAttribute("data-dispatch-doc-picture") ??
        linked.getAttribute("src") ??
        "";
      const alt = escapeMarkdownText(
        image.getAttribute("alt") ?? linked.getAttribute("data-picture-caption") ?? ""
      );
      const picture = `![${alt}](${destination(readerAddress(source, image))})`;
      writer.append(
        linked === anchor || href === "" ? picture : `[${picture}](${destination(href)})`,
        ctx,
        anchor
      );
      return;
    }
    const picture = anchor.querySelector("img");
    if (picture !== null && href !== "" && range.intersectsNode(picture)) {
      writer.append(
        `![${escapeMarkdownText(picture.getAttribute("alt") ?? "")}](${destination(href)})`,
        ctx,
        anchor
      );
      return;
    }
    const start = writer.mark();
    children(anchor, ctx);
    if (href === "") return;
    const plain = selectedText(anchor).trim();
    if (authored === null && plain === href && /^(https?:|mailto:|dispatch:)/.test(href)) {
      writer.replaceSince(start, href, anchor);
      return;
    }
    writer.wrapSince(start, "[", `](${destination(href)})`);
  };

  const marked = (node: Element, tag: string, ctx: Context, inner: Context): boolean => {
    if (tag === "PRE") {
      codeBlock(node, ctx);
      return true;
    }
    if (CODE_TAGS[tag] === true) {
      const code = selectedText(node).replace(/\s*\n\s*/g, " ");
      if (code !== "") writer.append(codeSpan(code), ctx, node);
      return true;
    }
    if (tag === "IMG") {
      const src = node.getAttribute("src") ?? "";
      if (src !== "") {
        const alt = escapeMarkdownText(node.getAttribute("alt") ?? "");
        writer.append(`![${alt}](${destination(src)})`, ctx, node);
      }
      return true;
    }
    if (tag === "A") {
      link(node, ctx);
      return true;
    }
    if (tag === "LI") {
      listItem(node, inner);
      return true;
    }
    if (tag === "HR") {
      writer.block("---", ctx, node);
      return true;
    }
    if (tag === "BLOCKQUOTE") {
      writer.flush();
      children(node, { ...inner, prefix: `${ctx.prefix}> ` });
      writer.flush();
      return true;
    }
    const heading = /^H([1-6])$/.exec(tag);
    if (heading !== null) {
      writer.open(ctx.prefix, `${"#".repeat(Number(heading[1]))} `);
      children(node, inner);
      writer.close();
      return true;
    }
    if (tag === "TD" || tag === "TH") {
      if (!writer.atLineStart) writer.append(" | ", ctx);
      children(node, inner);
      return true;
    }
    const wrapper = INLINE_WRAPPERS[tag];
    if (wrapper === undefined) return false;
    const start = writer.mark();
    children(node, inner);
    writer.wrapSince(start, wrapper);
    return true;
  };

  function walk(node: Node, ctx: Context): void {
    if (!range.intersectsNode(node)) return;
    if (node.nodeType === Node.TEXT_NODE) {
      text(node as Text, ctx);
      return;
    }
    if (!(node instanceof Element)) return;
    const computed = style(node);
    if (unseen(node, computed)) return;
    const tag = node.tagName.toUpperCase();
    const keepsLines = ctx.keepsLines || (computed?.whiteSpace ?? "").startsWith("pre");
    const markdown = ctx.markdown || node.matches(MARKDOWN_SELECTOR);
    const inner: Context =
      keepsLines === ctx.keepsLines && markdown === ctx.markdown
        ? ctx
        : { ...ctx, keepsLines, markdown };
    if (tag === "BR") {
      if (ctx.keepsLines) writer.flush();
      else if (!writer.atLineStart) writer.append("\\\n", ctx);
      return;
    }
    if (ctx.markdown && marked(node, tag, ctx, inner)) return;
    if (isBlock(node, computed)) {
      writer.flush();
      children(node, inner);
      writer.flush();
      return;
    }
    children(node, inner);
  }

  const within = root instanceof Element ? root : root.parentElement;
  walk(root, {
    keepsLines: false,
    markdown: within?.closest(`${MARKDOWN_SELECTOR}, .ProseMirror`) != null,
    prefix: "",
  });
  writer.flush();
  return {
    blocks: writer.blocks,
    firstContentNode: writer.firstContentNode,
    lastContentNode: writer.lastContentNode,
  };
}
