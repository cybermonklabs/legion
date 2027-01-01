// The reader of Biome's suppression comments (biome-ignore, biome-ignore-all, biome-ignore-start)
// in the tracked files of packages/dispatch and packages/proof-editor that Biome reads: scripts,
// and the JSON, CSS, GraphQL, HTML, Vue, Svelte and Astro files. Each rule a directive names is
// one entry keyed by the file, the rule and the reason, so a directive moved to another file is a
// new entry, unless its old file is gone (../ratchets.ts). lint/correctness/useExhaustiveDependencies
// is INFRA-7736's; any other rule has no owner. A tree that holds neither package gives null.
//
// The reader leaves out lint/plugin and each lint/plugin/<name> of a plain biome-ignore: the plugins
// are those of biome.design.jsonc, whose check refuses each new finding itself and takes a directive
// with a reason in place of the finding. It counts them in biome-ignore-all and biome-ignore-start,
// which also hide each later finding.
//
// The reader refuses a directive whose rule part holds `(` and names the file, the line and the
// directive: Biome 2.5 reads a rule after a parenthesized part that holds a `:`, so the reader
// could count one rule where Biome reads two.
import { readFileSync, statSync } from "node:fs";
import { extname, join } from "node:path";
import ts from "typescript";
import { PACKAGES, SCRIPT_EXTENSIONS, trackedFiles } from "../../tree-files";
import type { RatchetEntry, RatchetReader } from "../ratchets";

const IGNORE_BYTES = Buffer.from("biome-ignore");
const scriptCache = new Map<string, { text: string; records: RatchetEntry[] }>();
// The files other than scripts that Biome reads, and where each holds a comment: Biome obeys a
// directive only in a comment, so text in a string, or in a tag of an HTML file, is no directive.
interface CommentSyntax {
  line: readonly string[];
  block: readonly (readonly [string, string])[];
  strings: readonly string[];
  // An HTML tag (`<` and a letter, `/` or `!`) runs to its `>`, past quoted attribute values.
  // As Biome 2.5 reads them, a script element's content is JavaScript when its type is absent
  // or a JavaScript type, a style element's is CSS unless its lang is scss, and any other
  // script, style or textarea content holds no comment.
  tags?: boolean;
}
const CSS_SYNTAX: CommentSyntax = { line: [], block: [["/*", "*/"]], strings: ['"', "'"] };
const TEXT_SYNTAX: readonly (readonly [RegExp, CommentSyntax])[] = [
  [/\.css$/u, CSS_SYNTAX],
  [/\.jsonc?$/u, { line: ["//"], block: [["/*", "*/"]], strings: ['"'] }],
  [/\.(?:graphql|gql)$/u, { line: ["#"], block: [], strings: ['"""', '"'] }],
  [
    /\.(?:html|vue|svelte|astro)$/u,
    {
      line: [],
      block: [
        ["<!--", "-->"],
        ["/*", "*/"],
      ],
      strings: [],
      tags: true,
    },
  ],
];
const TAG_START = /<[A-Za-z/!]/y;
// HTML separates a tag name and attributes with ASCII whitespace only (tab, LF, FF, CR, space),
// and Biome compares tag names and script types without case in ASCII only: these patterns take
// the `i` flag without `u`, under which `ſ` does not match `s`.
const RAW_TEXT_START = /<(script|style|textarea)(?=[\t\n\f\r />])/iy;
const ATTRIBUTE =
  /([^\t\n\f\r "'<>/=]+)(?:[\t\n\f\r ]*=[\t\n\f\r ]*(?:"([^"]*)"|'([^']*)'|([^\t\n\f\r "'=<>`]+)))?/gu;
const JAVASCRIPT_TYPE = /^(?:module|text\/javascript|application\/(?:java|ecma)script)$/i;
const EXHAUSTIVE_DEPS = "lint/correctness/useExhaustiveDependencies";
const PLUGIN_RULE = /^lint\/plugin(?:\/|$)/u;
const COMMENT_DIRECTIVE = /^[^\S\r\n]*\*?[^\S\r\n]*(biome-ignore(?:-all|-start)?)[^\S\r\n]+/gmu;

function addDirective(
  records: RatchetEntry[],
  path: string,
  line: number,
  directive: string,
  text: string
): void {
  const header = text.split(/\r\n?|\n/u, 1)[0];
  const colon = header.indexOf(":");
  if (colon === -1) return;
  const rules = header.slice(0, colon).trim();
  if (rules.includes("(")) {
    throw new Error(
      `${path}:${line}: the directive ${directive} ${header.trim()} holds ( in its rule part, which this reader does not read`
    );
  }
  if (!rules) return;
  const reason = text
    .slice(colon + 1)
    .split(/\*\/|-->/u, 1)[0]
    .replace(/^[^\S\r\n]*\*[^\S\r\n]*/gmu, "")
    .replace(/\}\s*$/u, "")
    .trim()
    .replace(/\s+/gu, " ");
  for (const rule of rules.split(/\s+/u)) {
    if (directive === "biome-ignore" && PLUGIN_RULE.test(rule)) continue;
    records.push({
      rule,
      owner: rule === EXHAUSTIVE_DEPS ? "INFRA-7736" : null,
      key: JSON.stringify([path, rule, reason]),
      place: { files: [path], rest: reason },
    });
  }
}

function commentRanges(source: ts.SourceFile): ts.CommentRange[] {
  const ranges = new Map<number, ts.CommentRange>();
  const jsx: ts.TextRange[] = [];
  const add = (comments: ts.CommentRange[] | undefined) => {
    for (const comment of comments ?? []) ranges.set(comment.pos, comment);
  };
  const visit = (node: ts.Node) => {
    if (ts.isJsxText(node)) {
      jsx.push(node);
      return;
    }
    const children = node.getChildren(source);
    if (children.length > 0) {
      for (const child of children) visit(child);
      return;
    }
    add(ts.getLeadingCommentRanges(source.text, node.getFullStart()));
    add(ts.getTrailingCommentRanges(source.text, node.getEnd()));
  };
  visit(source);

  // The parser's trivia helpers can return a range inside JSX text at a token boundary.
  let at = 0;
  return [...ranges.values()]
    .sort((left, right) => left.pos - right.pos)
    .filter(({ pos }) => {
      while (at < jsx.length && jsx[at].end <= pos) at++;
      return at === jsx.length || pos < jsx[at].pos;
    });
}

function scriptRecords(path: string, text: string): RatchetEntry[] {
  const cached = scriptCache.get(path);
  if (cached?.text === text) return cached.records;
  const records: RatchetEntry[] = [];
  const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest);
  for (const { pos, end } of commentRanges(source)) {
    const comment = text.slice(pos + 2, end);
    const directives = [...comment.matchAll(COMMENT_DIRECTIVE)];
    for (const [index, match] of directives.entries()) {
      const start = match.index + match[0].length;
      const line = source.getLineAndCharacterOfPosition(pos + 2 + match.index).line + 1;
      addDirective(
        records,
        path,
        line,
        match[1],
        comment.slice(start, directives[index + 1]?.index)
      );
    }
  }
  scriptCache.set(path, { text, records });
  return records;
}

// The comments of a file in a text format, as the ranges of their bodies. A string runs to its
// closing quote, past a backslash escape, or to the end of its line. An HTML tag runs to its `>`,
// and a script, style or textarea element's content runs to its closing tag.
function textComments(syntax: CommentSyntax, text: string): { start: number; end: number }[] {
  const comments: { start: number; end: number }[] = [];
  let at = 0;
  scan: while (at < text.length) {
    for (const quote of syntax.strings) {
      if (!text.startsWith(quote, at)) continue;
      at += quote.length;
      while (at < text.length && !text.startsWith(quote, at)) {
        if (quote.length === 1 && text[at] === "\n") continue scan;
        at += quote.length === 1 && text[at] === "\\" ? 2 : 1;
      }
      at += quote.length;
      continue scan;
    }
    for (const opener of syntax.line) {
      if (!text.startsWith(opener, at)) continue;
      const start = at + opener.length;
      const newline = text.indexOf("\n", start);
      const end = newline === -1 ? text.length : newline;
      comments.push({ start, end });
      at = end;
      continue scan;
    }
    for (const [opener, closer] of syntax.block) {
      if (!text.startsWith(opener, at)) continue;
      const start = at + opener.length;
      const close = text.indexOf(closer, start);
      const end = close === -1 ? text.length : close;
      comments.push({ start, end });
      at = end + closer.length;
      continue scan;
    }
    TAG_START.lastIndex = at;
    if (syntax.tags && TAG_START.test(text)) {
      RAW_TEXT_START.lastIndex = at;
      const element = RAW_TEXT_START.exec(text)?.[1].toLowerCase();
      const nameEnd = RAW_TEXT_START.lastIndex;
      at += 2;
      while (at < text.length && text[at] !== ">") {
        const quote = text[at];
        const close = quote === '"' || quote === "'" ? text.indexOf(quote, at + 1) : at;
        at = close === -1 ? text.length : close + 1;
      }
      const tag = element === undefined ? "" : text.slice(nameEnd, at);
      at++;
      if (element !== undefined && at < text.length) {
        const closeTag = new RegExp(`</${element}(?=[\\t\\n\\f\\r />])`, "gi");
        closeTag.lastIndex = at;
        const end = closeTag.exec(text)?.index ?? text.length;
        for (const comment of embeddedComments(element, tag, text.slice(at, end))) {
          comments.push({ start: at + comment.start, end: at + comment.end });
        }
        at = end;
      }
      continue;
    }
    at++;
  }
  return comments;
}

// The comments of a script, style or textarea element's content, as the ranges of their bodies.
// `tag` is the opening tag's text after the element name. The first of repeated attributes counts.
function embeddedComments(
  element: string,
  tag: string,
  text: string
): { start: number; end: number }[] {
  const attributes = new Map<string, string | null>();
  for (const [, name, ...values] of tag.matchAll(ATTRIBUTE)) {
    const key = name.toLowerCase();
    if (!attributes.has(key))
      attributes.set(key, values.find((value) => value !== undefined) ?? null);
  }
  if (element === "style") {
    return attributes.get("lang")?.toLowerCase() === "scss" ? [] : textComments(CSS_SYNTAX, text);
  }
  const type = attributes.get("type");
  if (element !== "script" || (type != null && !JAVASCRIPT_TYPE.test(type))) return [];
  const source = ts.createSourceFile(
    "script.ts",
    text,
    ts.ScriptTarget.Latest,
    false,
    ts.ScriptKind.TS
  );
  return commentRanges(source).map(({ pos, end }) => ({ start: pos + 2, end }));
}

function textRecords(
  records: RatchetEntry[],
  path: string,
  text: string,
  syntax: CommentSyntax
): void {
  const lineStarts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) {
    lineStarts.push(at + 1);
  }
  const lineAt = (position: number) => {
    let low = 0;
    let high = lineStarts.length - 1;
    while (low < high) {
      const middle = (low + high + 1) >> 1;
      if (lineStarts[middle] <= position) low = middle;
      else high = middle - 1;
    }
    return low + 1;
  };
  for (const { start, end } of textComments(syntax, text)) {
    const comment = text.slice(start, end);
    const directives = [...comment.matchAll(COMMENT_DIRECTIVE)];
    for (const [index, match] of directives.entries()) {
      addDirective(
        records,
        path,
        lineAt(start + match.index),
        match[1],
        comment.slice(match.index + match[0].length, directives[index + 1]?.index)
      );
    }
  }
}

export default {
  name: "biome-ignore",
  async read(treeRoot) {
    if (
      !PACKAGES.some((path) =>
        statSync(join(treeRoot, path), { throwIfNoEntry: false })?.isDirectory()
      )
    ) {
      return null;
    }
    const records: RatchetEntry[] = [];
    const decoder = new TextDecoder();
    for (const path of await trackedFiles(treeRoot, PACKAGES)) {
      const bytes = readFileSync(join(treeRoot, path));
      if (!bytes.includes(IGNORE_BYTES)) continue;
      const script = Object.hasOwn(SCRIPT_EXTENSIONS, extname(path));
      const syntax = script ? undefined : TEXT_SYNTAX.find(([format]) => format.test(path))?.[1];
      if (!script && syntax === undefined) continue;
      const text = decoder.decode(bytes);
      if (syntax === undefined) {
        for (const entry of scriptRecords(path, text)) records.push(entry);
      } else {
        textRecords(records, path, text, syntax);
      }
    }
    return records;
  },
} satisfies RatchetReader;
