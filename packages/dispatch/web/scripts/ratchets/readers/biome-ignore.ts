import { statSync } from "node:fs";
import { join } from "node:path";
import ts from "typescript";
import { trackedFiles } from "../../tree-files";
import type { RatchetEntry, RatchetReader } from "../ratchets";

const PACKAGES = ["packages/dispatch", "packages/proof-editor"];
const SCRIPT = /\.(?:[jt]sx?|[cm][jt]s)$/u;
// Read these text formats even if they contain NUL, just as we do scripts.
const TEXT_FORMAT =
  /\.(?:jsonc?|code-workspace|code-snippets|sublime-settings|css|graphql|html|vue|svelte|astro|json5|md|yaml|toml)$/u;
const EXHAUSTIVE_DEPS = "lint/correctness/useExhaustiveDependencies";
const COMMENT_DIRECTIVE = /^[^\S\r\n]*\*?[^\S\r\n]*(biome-ignore(?:-all|-start)?)[^\S\r\n]+/gmu;
const TEXT_DIRECTIVE = /\b(biome-ignore(?:-all|-start)?)[^\S\r\n]+/gu;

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
      `${path}:${line}: unsupported parenthesized rule in ${directive} ${header.trim()}`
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
    records.push({
      rule,
      owner: rule === EXHAUSTIVE_DEPS ? "INFRA-7736" : null,
      key: JSON.stringify([path, rule, reason]),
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

function scriptRecords(records: RatchetEntry[], path: string, text: string): void {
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
}

function textRecords(records: RatchetEntry[], path: string, text: string): void {
  for (const [index, line] of text.split(/\r\n?|\n/u).entries()) {
    const directives = [...line.matchAll(TEXT_DIRECTIVE)];
    for (const [at, match] of directives.entries()) {
      addDirective(
        records,
        path,
        index + 1,
        match[1],
        line.slice(match.index + match[0].length, directives[at + 1]?.index)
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
      const script = SCRIPT.test(path);
      const bytes = await Bun.file(join(treeRoot, path)).bytes();
      if (!script && !TEXT_FORMAT.test(path) && bytes.includes(0)) continue;
      const text = decoder.decode(bytes);
      if (!text.includes("biome-ignore")) continue;
      if (script) scriptRecords(records, path, text);
      else textRecords(records, path, text);
    }
    return records;
  },
} satisfies RatchetReader;
