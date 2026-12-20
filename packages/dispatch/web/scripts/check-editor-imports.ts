/**
 * The half of the editor import rule Biome does not see. No file under `web/src` but
 * `features/doc/editor.ts`, the editor widget module, imports the editor stack - `prosemirror-*`,
 * `yjs`, `y-prosemirror`, `y-protocols`, `@milkdown/*`, `@hocuspocus/*` - in any form: it reaches
 * it through `@legion/proof-editor`, and `packages/dispatch` declares none of those libraries.
 * Biome's `noRestrictedImports` (the root `biome.json`) refuses an import, an `export … from` and
 * an `import()` of them. At 2.5.15 it reads no `import("yjs").Doc` type and lets a CommonJS
 * `require("yjs")` through, so this refuses those, and every other form again.
 *
 * It also keeps the web app's writes off a live document, which the editor judges before they
 * integrate so that no write loses a block holding content this page may not create
 * (`packages/proof-editor/src/live-writes.ts`). No file under `web/src` that is not a test, the
 * widget module included, calls `.transact(`, `applyUpdate(` or `applyUpdateV2(`, or constructs
 * an `UndoManager`. It tells them by name alone, with no type checker. Tests (`*.test.ts(x)` and
 * `__tests__/`) write their own servers through `@legion/proof-editor/testing`, so it reads none of
 * them for writes. A write method of a Yjs type the app holds, such as a fragment's `insert`, has
 * no name of its own: the page's backstop judges every frame it sends, whatever wrote it.
 *
 * `bun web/scripts/check-editor-imports.ts` (the last step of `bun run lint`), from any directory:
 * prints each forbidden import as `<file>:<line>:<col> editor-import-rule: forbidden import
 * "<specifier>"` and each forbidden write as `<file>:<line>:<col> editor-import-rule: forbidden
 * write "<form>"`, and exits 1 on any; prints how many files it read, and exits 1 when it read
 * none.
 */

import { readFileSync } from "node:fs";
import { join, relative } from "node:path";
import * as ts from "typescript";

const SOURCES = join(import.meta.dir, "..", "src");
const WIDGET_MODULE = "features/doc/editor.ts";
const EDITOR_STACK =
  /^(?:prosemirror-[^/]+|yjs|y-prosemirror|y-protocols|@milkdown\/[^/]+|@hocuspocus\/[^/]+)(?:\/|$)/;
const TEST_FILE = /(?:^|\/)__tests__\/|\.test\.[cm]?[jt]sx?$/;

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

/** The write form `node` is, by the name it calls or constructs, with the name's node. */
function writeOf(node: ts.Node): { form: string; at: ts.Node } | undefined {
  if (!ts.isCallExpression(node) && !ts.isNewExpression(node)) return undefined;
  const callee = node.expression;
  const name = ts.isPropertyAccessExpression(callee)
    ? callee.name
    : ts.isIdentifier(callee)
      ? callee
      : undefined;
  if (name === undefined) return undefined;
  if (ts.isNewExpression(node)) {
    return name.text === "UndoManager" ? { form: "new UndoManager", at: name } : undefined;
  }
  if (name.text === "transact" && ts.isPropertyAccessExpression(callee)) {
    return { form: ".transact(", at: name };
  }
  if (name.text === "applyUpdate" || name.text === "applyUpdateV2") {
    return { form: `${name.text}(`, at: name };
  }
  return undefined;
}

let read = 0;
let forbidden = 0;
let writes = 0;
const files = new Bun.Glob("**/*.{ts,tsx,mts,cts,js,jsx,mjs,cjs}").scanSync({
  cwd: SOURCES,
  dot: true,
});
for (const path of files) {
  const file = join(SOURCES, path);
  const source = ts.createSourceFile(file, readFileSync(file, "utf8"), ts.ScriptTarget.Latest);
  read += 1;
  const imports = path !== WIDGET_MODULE;
  const written = !TEST_FILE.test(path);
  const at = (node: ts.Node): string => {
    const { line, character } = source.getLineAndCharacterOfPosition(node.getStart(source));
    return `${relative(process.cwd(), file)}:${line + 1}:${character + 1}`;
  };
  const visit = (node: ts.Node): void => {
    const specifier = imports ? specifierOf(node) : undefined;
    if (
      specifier !== undefined &&
      ts.isStringLiteralLike(specifier) &&
      EDITOR_STACK.test(specifier.text)
    ) {
      console.log(`${at(specifier)} editor-import-rule: forbidden import "${specifier.text}"`);
      forbidden += 1;
    }
    const write = written ? writeOf(node) : undefined;
    if (write !== undefined) {
      console.log(`${at(write.at)} editor-import-rule: forbidden write "${write.form}"`);
      writes += 1;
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
  `editor-import-rule: read ${read} files under ${relative(process.cwd(), SOURCES) || "."}, ${forbidden} forbidden imports, ${writes} forbidden writes`
);
process.exit(forbidden === 0 && writes === 0 ? 0 : 1);
