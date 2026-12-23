import { extname } from "node:path";
import * as ts from "typescript";

export interface WrittenImport {
  readonly specifier: string;
  /** The form that names it, as the census prints it: `import`, `import type`,
   *  `export * as … from`, `import()`, `require()`, `JSDoc @import`, ..., or `in text` for what
   *  the text pass reads. */
  readonly form: string;
  readonly line: number;
}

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

export function isParsed(path: string): boolean {
  return extname(path) in scriptKinds;
}

function mdxEsm(text: string): string {
  const lines = text.split("\n");
  const kept: string[] = [];
  let frontmatter = lines[0]?.trimEnd() === "---";
  let fence: { character: string; length: number } | undefined;
  let esm = false;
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

function exportForm(node: ts.ExportDeclaration): string {
  const clause =
    node.exportClause === undefined
      ? "*"
      : ts.isNamespaceExport(node.exportClause)
        ? "* as …"
        : "{ … }";
  return `export ${node.isTypeOnly ? "type " : ""}${clause} from`;
}

function attachedJSDoc(node: ts.Node): ts.JSDoc[] {
  const docs: unknown = "jsDoc" in node ? node.jsDoc : undefined;
  return Array.isArray(docs) ? docs.filter((doc) => ts.isJSDoc(doc)) : [];
}

export function parsedImports(path: string, text: string): WrittenImport[] {
  const extension = extname(path);
  const scriptKind = scriptKinds[extension];
  if (scriptKind === undefined) return [];
  const source = ts.createSourceFile(
    path,
    extension === ".mdx" ? mdxEsm(text) : text,
    {
      languageVersion: ts.ScriptTarget.Latest,
      jsDocParsingMode: ts.JSDocParsingMode.ParseForTypeInfo,
    },
    false,
    scriptKind
  );
  const javaScript = scriptKind === ts.ScriptKind.JS || scriptKind === ts.ScriptKind.JSX;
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
      if (node.expression.kind === ts.SyntaxKind.ImportKeyword) {
        add(node.arguments[0], "import()");
      } else if (ts.isIdentifier(node.expression) && node.expression.text === "require") {
        add(node.arguments[0], "require()");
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

const importSyntax =
  /\b(?:from\s*|import\s*(?:\(\s*)?|require\s*\(\s*)\\?(["'`])([^"'`\\\s]+)\\?\1/g;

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
