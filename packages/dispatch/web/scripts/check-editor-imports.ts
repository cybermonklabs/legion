/**
 * The half of the editor import rule Biome does not see. No file under `web/src` but
 * `features/doc/editor.ts`, the editor widget module, and no file under `packages/design/src`
 * at all, imports the editor stack - `prosemirror-*`, `yjs`, `y-prosemirror`, `y-protocols`,
 * `@milkdown/*`, `@hocuspocus/*` - in any form: the web app reaches it through
 * `@legion/proof-editor`, the design package not at all, and neither declares those libraries.
 * Biome's `noRestrictedImports` (the root `biome.json`) refuses an import, an `export … from` and
 * an `import()` of them. At 2.5.15 it reads no `import("yjs").Doc` type and lets a CommonJS
 * `require("yjs")` through, so this refuses those, and every other form again.
 *
 * `bun web/scripts/check-editor-imports.ts` (the last step of `bun run lint`), from any directory:
 * prints each forbidden import as `<file>:<line>:<col> editor-import-rule: forbidden import
 * "<specifier>"` and exits 1 on any; prints how many files it read under each root, and exits 1
 * when it read none under one of them, since a root that moved holds no file to refuse and would
 * read as a clean scan of nothing.
 */

import { existsSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import * as ts from "typescript";

/** Each tree the rule holds, with the one file of it that may import the editor stack, if any. */
const ROOTS: readonly { readonly dir: string; readonly widget?: string }[] = [
  { dir: join(import.meta.dir, "..", "src"), widget: "features/doc/editor.ts" },
  { dir: join(import.meta.dir, "..", "..", "..", "design", "src") },
];
const EDITOR_STACK =
  /^(?:prosemirror-[^/]+|yjs|y-prosemirror|y-protocols|@milkdown\/[^/]+|@hocuspocus\/[^/]+)(?:\/|$)/;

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

let failed = false;
for (const { dir, widget } of ROOTS) {
  let read = 0;
  let forbidden = 0;
  const files = existsSync(dir)
    ? new Bun.Glob("**/*.{ts,tsx,mts,cts,js,jsx,mjs,cjs}").scanSync({ cwd: dir, dot: true })
    : [];
  for (const path of files) {
    if (path === widget) continue;
    const file = join(dir, path);
    const source = ts.createSourceFile(file, readFileSync(file, "utf8"), ts.ScriptTarget.Latest);
    read += 1;
    const visit = (node: ts.Node): void => {
      const specifier = specifierOf(node);
      if (
        specifier !== undefined &&
        ts.isStringLiteralLike(specifier) &&
        EDITOR_STACK.test(specifier.text)
      ) {
        const { line, character } = source.getLineAndCharacterOfPosition(
          specifier.getStart(source)
        );
        console.log(
          `${relative(process.cwd(), file)}:${line + 1}:${character + 1} editor-import-rule: forbidden import "${specifier.text}"`
        );
        forbidden += 1;
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
  }
  const shown = relative(process.cwd(), dir) || ".";
  if (read === 0) {
    console.log(`editor-import-rule: read no file under ${shown}, so it calls nothing clean`);
    failed = true;
    continue;
  }
  console.log(
    `editor-import-rule: read ${read} files under ${shown}, ${forbidden} forbidden imports`
  );
  if (forbidden > 0) failed = true;
}
process.exit(failed ? 1 : 0);
