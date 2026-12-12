/** The readers of the module specifiers a file names, which census groups count imports from.
 *
 *  `parsedImports` reads them from TypeScript's own syntax tree (`ts.createSourceFile`), never
 *  with `ts.preProcessFile`, which returns no specifier for a namespace re-export
 *  (`export * as name from`). It reads every form a module loader or tsc follows: each import and
 *  export declaration with a module specifier, each import-equals of an external module, each
 *  type `import("x")`, each `import(...)` and `require(...)` call whose first argument is a string
 *  literal, alone or inside parentheses, `as`, non-null `!`, `satisfies` and `await` (`unwrapped`;
 *  a name, a concatenation or any other argument the source computes names none), and, in a
 *  JavaScript file, where tsc reads JSDoc as types, each JSDoc `@import` tag and JSDoc type
 *  `import("x")`. A JSDoc `@import` of a TypeScript file is no import, so its JSDoc
 *  is not parsed at all. An `.mdx` file is read through its ESM alone (`mdxEsm`). `importsOf`
 *  reads the same forms from a tree its caller has parsed already; a caller that holds a checker
 *  can have it take a `require(...)` call only where its callee is the runtime's.
 *
 *  `writtenImports` is the text pass: module code a file hands `bun -e`, `node -e` or
 *  `Bun.spawn` in a string imports through no syntax a parser sees, so it reads every specifier
 *  written in import syntax anywhere in a text. */

import { extname } from "node:path";
import * as ts from "typescript";
import { unwrapped } from "./syntax";

/** One module specifier a file names. */
export interface WrittenImport {
  /** The specifier as written, without its quotes. */
  readonly specifier: string;
  /** The form that names it, as the census prints it: `import`, `import type`,
   *  `export * as … from`, `import()`, `require()`, `JSDoc @import`, ..., or `in text` for what
   *  the text pass reads. */
  readonly form: string;
  /** The line it is written on, counted from 1. */
  readonly line: number;
}

/** The kind TypeScript parses each extension `parsedImports` reads as. A `.d.ts` file ends in
 *  `.ts`. An `.mdx` file's ESM is parsed as TSX, which takes both its JavaScript and its JSX. */
const scriptKinds: Readonly<Record<string, ts.ScriptKind>> = {
  ".ts": ts.ScriptKind.TS,
  ".tsx": ts.ScriptKind.TSX,
  ".mts": ts.ScriptKind.TS,
  ".cts": ts.ScriptKind.TS,
  ".js": ts.ScriptKind.JS,
  ".jsx": ts.ScriptKind.JSX,
  ".mjs": ts.ScriptKind.JS,
  ".cjs": ts.ScriptKind.JS,
  ".mdx": ts.ScriptKind.TSX,
};

/** Whether `parsedImports` reads a file of this path. */
export function isParsed(path: string): boolean {
  return extname(path) in scriptKinds;
}

/** `.mdx` text with every line that is no part of its ESM made empty, so a line of what is left
 *  is the same line of the file. The ESM is each top-level block whose first line starts with
 *  `import` or `export` at column 0, up to the next blank line, outside the YAML frontmatter and
 *  outside fenced code, as MDX reads it: a fenced example runs nothing. */
function mdxEsm(text: string): string {
  const lines = text.split("\n");
  const kept: string[] = [];
  let frontmatter = lines[0]?.trimEnd() === "---";
  let fence: { character: string; length: number } | undefined;
  let esm = false;
  // Whether this line starts a block: the file's first line, a line after a blank one, and the
  // line after the frontmatter or a fence ends.
  let blockStart = true;
  for (const [index, line] of lines.entries()) {
    const blank = line.trim() === "";
    let keep = false;
    let startsNext = blank;
    if (frontmatter) {
      if (index > 0 && line.trimEnd() === "---") frontmatter = false;
      startsNext = true;
    } else if (fence !== undefined) {
      const closing = /^ {0,3}(`+|~+)\s*$/.exec(line)?.[1];
      if (closing?.[0] === fence.character && closing.length >= fence.length) fence = undefined;
      startsNext = true;
    } else if (esm) {
      esm = !blank;
      keep = esm;
    } else {
      const opening = /^ {0,3}(`{3,}|~{3,})/.exec(line)?.[1];
      if (opening !== undefined) {
        fence = { character: opening.charAt(0), length: opening.length };
      } else if (blockStart && /^(?:import|export)\b/.test(line)) {
        esm = true;
        keep = true;
      }
    }
    kept.push(keep ? line : "");
    blockStart = startsNext;
  }
  return kept.join("\n");
}

/** The form an export declaration with a module specifier names it in. */
function exportForm(node: ts.ExportDeclaration): string {
  const clause =
    node.exportClause === undefined
      ? "*"
      : ts.isNamespaceExport(node.exportClause)
        ? "* as …"
        : "{ … }";
  return `export ${node.isTypeOnly ? "type " : ""}${clause} from`;
}

/** The JSDoc comments the parser attached to `node`. TypeScript keeps them on the node's own
 *  `jsDoc`, which no public function lists alone: `getJSDocCommentsAndTags` adds those of some of
 *  the node's parents too. */
function attachedJSDoc(node: ts.Node): ts.JSDoc[] {
  const docs: unknown = "jsDoc" in node ? node.jsDoc : undefined;
  return Array.isArray(docs) ? docs.filter((doc) => ts.isJSDoc(doc)) : [];
}

/** Every module specifier the file at `path`, holding `text`, names through a syntax TypeScript
 *  parses, in the order they are written. A path `isParsed` refuses names none. */
export function parsedImports(path: string, text: string): WrittenImport[] {
  const extension = extname(path);
  const scriptKind = scriptKinds[extension];
  if (scriptKind === undefined) return [];
  const source = ts.createSourceFile(
    path,
    extension === ".mdx" ? mdxEsm(text) : text,
    {
      languageVersion: ts.ScriptTarget.Latest,
      // JSDoc is parsed in a JavaScript file, where tsc reads its types, and never in a
      // TypeScript one, where tsc reads no `@import`.
      jsDocParsingMode: ts.JSDocParsingMode.ParseForTypeInfo,
    },
    false,
    scriptKind
  );
  return importsOf(source, scriptKind === ts.ScriptKind.JS || scriptKind === ts.ScriptKind.JSX);
}

/** Every module specifier `source` names through a syntax TypeScript parses, in the order they
 *  are written. In a JavaScript file (`javaScript`), where tsc reads JSDoc as types, it also reads
 *  the JSDoc the parser attached. A call is a `require(...)` where `isRequire` holds for its
 *  callee, by default a callee spelled `require`. */
export function importsOf(
  source: ts.SourceFile,
  javaScript: boolean,
  isRequire: (callee: ts.Identifier) => boolean = (callee) => callee.text === "require"
): WrittenImport[] {
  const found: WrittenImport[] = [];
  const add = (literal: ts.Node | undefined, form: string): void => {
    if (literal === undefined || !ts.isStringLiteralLike(literal)) return;
    const line = source.getLineAndCharacterOfPosition(literal.end).line + 1;
    found.push({ specifier: literal.text, form, line });
  };
  const visit = (node: ts.Node, inJSDoc: boolean): void => {
    if (ts.isImportDeclaration(node)) {
      add(node.moduleSpecifier, node.importClause?.isTypeOnly ? "import type" : "import");
    } else if (ts.isExportDeclaration(node)) {
      add(node.moduleSpecifier, exportForm(node));
    } else if (ts.isImportEqualsDeclaration(node)) {
      if (ts.isExternalModuleReference(node.moduleReference)) {
        add(node.moduleReference.expression, "import … = require()");
      }
    } else if (ts.isImportTypeNode(node)) {
      if (ts.isLiteralTypeNode(node.argument)) {
        add(node.argument.literal, inJSDoc ? "JSDoc type import()" : "type import()");
      }
    } else if (ts.isCallExpression(node)) {
      const [argument] = node.arguments;
      const written = argument && unwrapped(argument);
      if (node.expression.kind === ts.SyntaxKind.ImportKeyword) {
        add(written, "import()");
      } else if (ts.isIdentifier(node.expression) && isRequire(node.expression)) {
        add(written, "require()");
      }
    } else if (ts.isJSDocImportTag(node)) {
      add(node.moduleSpecifier, "JSDoc @import");
    }
    if (javaScript) {
      for (const doc of attachedJSDoc(node)) visit(doc, true);
    }
    ts.forEachChild(node, (child) => visit(child, inJSDoc));
  };
  visit(source, false);
  return found;
}

/** A specifier written in import syntax: after `from`, `import`, `import(` or `require(`, between
 *  quotes or backticks, each of which may be escaped with `\` as it is inside a string. */
const importSyntax =
  /\b(?:from\s*|import\s*(?:\(\s*)?|require\s*\(\s*)\\?(["'`])([^"'`\\\s]+)\\?\1/g;

/** Every specifier `text` writes in import syntax, wherever it stands: in code, in a string, in a
 *  comment. */
export function writtenImports(text: string): WrittenImport[] {
  const found: WrittenImport[] = [];
  let line = 1;
  let counted = 0;
  for (const match of text.matchAll(importSyntax)) {
    for (; counted < match.index; counted++) {
      if (text.charCodeAt(counted) === 10) line++;
    }
    const specifier = match[2];
    if (specifier !== undefined) found.push({ specifier, form: "in text", line });
  }
  return found;
}
