/**
 * The half of the editor import rule Biome does not see. No file under `web/src` but
 * `features/doc/editor.ts`, the editor widget module, imports the editor stack - `prosemirror-*`,
 * `yjs`, `y-prosemirror`, `y-protocols`, `@milkdown/*`, `@hocuspocus/*` - in any form: it reaches
 * it through `@legion/proof-editor`, and `packages/dispatch` declares none of those libraries.
 * Biome's `noRestrictedImports` (the root `biome.json`) refuses an import, an `export … from` and
 * an `import()` of them. At 2.5.15 it reads no `import("yjs").Doc` type and lets a CommonJS
 * `require("yjs")` through, so this refuses those, and every other form again.
 *
 * `bun web/scripts/check-editor-imports.ts` (the last step of `bun run lint`), from any directory:
 * prints each forbidden import as `<file>:<line>:<col> editor-import-rule: forbidden import
 * "<specifier>"` and exits 1 on any; prints how many files it read, and exits 1 when it read none.
 */

import { readFileSync } from "node:fs";
import { join, relative } from "node:path";
import * as ts from "typescript";

const SOURCES = join(import.meta.dir, "..", "src");
const WIDGET_MODULE = "features/doc/editor.ts";
const EDITOR_STACK =
  /^(?:prosemirror-[^/]+|yjs|y-prosemirror|y-protocols|@milkdown\/[^/]+|@hocuspocus\/[^/]+)(?:\/|$)/;
const KINDS: Record<string, ts.ScriptKind> = {
  cjs: ts.ScriptKind.JS,
  cts: ts.ScriptKind.TS,
  js: ts.ScriptKind.JS,
  jsx: ts.ScriptKind.JSX,
  mjs: ts.ScriptKind.JS,
  mts: ts.ScriptKind.TS,
  ts: ts.ScriptKind.TS,
  tsx: ts.ScriptKind.TSX,
};

/** The module specifier `node` names, where it is an import of any form. */
function specifierOf(node: ts.Node): ts.Expression | undefined {
  if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) return node.moduleSpecifier;
  if (ts.isExternalModuleReference(node)) return node.expression;
  if (ts.isImportTypeNode(node) && ts.isLiteralTypeNode(node.argument)) {
    return node.argument.literal;
  }
  if (
    ts.isCallExpression(node) &&
    (node.expression.kind === ts.SyntaxKind.ImportKeyword ||
      (ts.isIdentifier(node.expression) && node.expression.text === "require"))
  ) {
    return node.arguments[0];
  }
  return undefined;
}

let read = 0;
let forbidden = 0;
const files = new Bun.Glob("**/*.{ts,tsx,mts,cts,js,jsx,mjs,cjs}").scanSync({
  cwd: SOURCES,
  dot: true,
});
for (const path of files) {
  if (path === WIDGET_MODULE) continue;
  const file = join(SOURCES, path);
  const kind = KINDS[path.slice(path.lastIndexOf(".") + 1)];
  const source = ts.createSourceFile(
    file,
    readFileSync(file, "utf8"),
    ts.ScriptTarget.Latest,
    true,
    kind
  );
  read += 1;
  const visit = (node: ts.Node): void => {
    const specifier = specifierOf(node);
    if (
      specifier !== undefined &&
      ts.isStringLiteralLike(specifier) &&
      EDITOR_STACK.test(specifier.text)
    ) {
      const { line, character } = source.getLineAndCharacterOfPosition(specifier.getStart(source));
      console.log(
        `${relative(process.cwd(), file)}:${line + 1}:${character + 1} editor-import-rule: forbidden import "${specifier.text}"`
      );
      forbidden += 1;
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
}

if (read === 0) {
  console.log(
    `editor-import-rule: read no file under ${relative(process.cwd(), SOURCES)}, so it calls nothing clean`
  );
  process.exit(1);
}
console.log(
  `editor-import-rule: read ${read} files under ${relative(process.cwd(), SOURCES) || "."}, ${forbidden} forbidden imports`
);
process.exit(forbidden === 0 ? 0 : 1);
