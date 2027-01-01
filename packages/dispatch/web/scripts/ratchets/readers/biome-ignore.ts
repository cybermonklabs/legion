// The reader of Biome's suppression comments (biome-ignore, biome-ignore-all, biome-ignore-start)
// in the tracked files of packages/dispatch and packages/proof-editor that Biome reads: scripts,
// and the JSON, CSS, GraphQL, HTML, Vue, Svelte and Astro files. Each rule a directive names is
// one entry keyed by the file, the rule and the reason, so a directive moved to another file is a
// new entry. lint/correctness/useExhaustiveDependencies is INFRA-7736's; any other rule has no
// owner. A tree that holds neither package gives null.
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
// The files other than scripts that Biome reads.
const TEXT_FORMAT = /\.(?:jsonc?|css|graphql|gql|html|vue|svelte|astro)$/u;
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
      const bytes = readFileSync(join(treeRoot, path));
      if (!bytes.includes(IGNORE_BYTES)) continue;
      const script = Object.hasOwn(SCRIPT_EXTENSIONS, extname(path));
      if (!script && !TEXT_FORMAT.test(path)) continue;
      const text = decoder.decode(bytes);
      if (script) {
        for (const entry of scriptRecords(path, text)) records.push(entry);
      } else {
        textRecords(records, path, text);
      }
    }
    return records;
  },
} satisfies RatchetReader;
