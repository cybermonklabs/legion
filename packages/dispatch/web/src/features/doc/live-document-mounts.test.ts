import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { dirname, join, normalize } from "node:path";
import ts from "typescript";

const sourceRoot = join(import.meta.dir, "../..");
const liveExports: Partial<Record<string, readonly string[]>> = {
  "features/doc/useLiveDocument": ["useLiveDocument"],
  "features/doc/LiveDocumentBody": ["LiveDocumentBody"],
  "features/doc/runtime": ["DocumentRuntime"],
  "features/doc/connection": ["loadDocumentTransport"],
  "features/doc/editor": ["createEditor", "createDoc"],
  "features/doc/ProofDocument": ["ProofDocument"],
};

function bindingNames(pattern: ts.ObjectBindingPattern): string[] | undefined {
  const names: string[] = [];
  for (const element of pattern.elements) {
    const name = element.propertyName ?? element.name;
    if (
      element.dotDotDotToken !== undefined ||
      (!ts.isIdentifier(name) && !ts.isStringLiteralLike(name))
    ) {
      return undefined;
    }
    names.push(name.text);
  }
  return names;
}

function liveImports(file: string, source: string): string[] {
  // Each live module's basename occurs in its import path; parse only files that can name one.
  if (!/useLiveDocument|LiveDocumentBody|runtime|connection|editor|ProofDocument/.test(source)) {
    return [];
  }
  const tree = ts.createSourceFile(
    file,
    source,
    ts.ScriptTarget.Latest,
    true,
    file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );
  const found = new Set<string>();
  const record = (specifier: string, names?: readonly string[]) => {
    const target = normalize(join(dirname(file), specifier)).replace(/\.(?:tsx?|js)$/, "");
    const exports = liveExports[target];
    for (const name of exports ?? []) {
      if (names === undefined || names.includes(name)) found.add(`${file} -> ${name}`);
    }
  };
  const visit = (node: ts.Node): void => {
    if (ts.isImportDeclaration(node) && ts.isStringLiteralLike(node.moduleSpecifier)) {
      const clause = node.importClause;
      if (clause !== undefined && !clause.isTypeOnly) {
        const bindings = clause.namedBindings;
        if (bindings !== undefined) {
          record(
            node.moduleSpecifier.text,
            ts.isNamedImports(bindings)
              ? bindings.elements.flatMap((entry) =>
                  entry.isTypeOnly ? [] : [(entry.propertyName ?? entry.name).text]
                )
              : undefined
          );
        }
      }
    } else if (
      ts.isExportDeclaration(node) &&
      !node.isTypeOnly &&
      node.moduleSpecifier !== undefined &&
      ts.isStringLiteralLike(node.moduleSpecifier)
    ) {
      const clause = node.exportClause;
      record(
        node.moduleSpecifier.text,
        clause !== undefined && ts.isNamedExports(clause)
          ? clause.elements.flatMap((entry) =>
              entry.isTypeOnly ? [] : [(entry.propertyName ?? entry.name).text]
            )
          : undefined
      );
    } else if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword) {
      const specifier = node.arguments[0];
      if (specifier !== undefined && ts.isStringLiteralLike(specifier)) {
        // A namespace handed on as a value can reach any of its live exports.
        let expression: ts.Expression = node;
        while (
          ts.isAwaitExpression(expression.parent) ||
          ts.isParenthesizedExpression(expression.parent)
        ) {
          expression = expression.parent;
        }
        const parent = expression.parent;
        if (ts.isVariableDeclaration(parent) && ts.isObjectBindingPattern(parent.name)) {
          record(specifier.text, bindingNames(parent.name));
        } else if (ts.isPropertyAccessExpression(parent) && parent.name.text === "then") {
          // A destructured Promise callback is another named import. An opaque consumer
          // can reach any export of the module it receives.
          const callback = ts.isCallExpression(parent.parent)
            ? parent.parent.arguments[0]
            : undefined;
          const binding =
            callback !== undefined &&
            (ts.isArrowFunction(callback) || ts.isFunctionExpression(callback))
              ? callback.parameters[0]?.name
              : undefined;
          record(
            specifier.text,
            binding !== undefined && ts.isObjectBindingPattern(binding)
              ? bindingNames(binding)
              : undefined
          );
        } else if (ts.isPropertyAccessExpression(parent)) {
          record(specifier.text, [parent.name.text]);
        } else if (
          ts.isElementAccessExpression(parent) &&
          ts.isStringLiteralLike(parent.argumentExpression)
        ) {
          record(specifier.text, [parent.argumentExpression.text]);
        } else {
          record(specifier.text);
        }
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(tree);
  return [...found];
}

test("only the page's main document and the priority editor import live document work", () => {
  const files = [...new Bun.Glob("**/*.{ts,tsx}").scanSync(sourceRoot)].filter(
    (file) => !/\.test\.tsx?$|(?:^|\/)__tests__\/|fixture/i.test(file)
  );
  const pairs = files
    .flatMap((file) => liveImports(file, readFileSync(join(sourceRoot, file), "utf8")))
    .sort();
  console.info(`Live document imports:\n${pairs.join("\n")}`);
  expect(pairs).not.toEqual([]);
  expect(pairs).toEqual([
    "features/artifacts/ArtifactDocument.tsx -> ProofDocument",
    "features/doc/LiveDocumentBody.tsx -> useLiveDocument",
    "features/doc/ProofDocument.tsx -> LiveDocumentBody",
    "features/doc/runtime.tsx -> createEditor",
    "features/doc/runtime.tsx -> loadDocumentTransport",
    "features/doc/useLiveDocument.ts -> DocumentRuntime",
    "features/issue-page/StagedDocument.tsx -> ProofDocument",
    "features/priorities/PriorityDescription.tsx -> DocumentRuntime",
    "features/priorities/PriorityDescription.tsx -> createDoc",
  ]);
});

test.each([
  ['export { createEditor as make } from "./editor";', ["createEditor"]],
  ['export * from "./editor";', ["createEditor", "createDoc"]],
  ['export * as live from "./editor";', ["createEditor", "createDoc"]],
  ['export type { createEditor } from "./editor";', []],
  ['export { type createEditor, createDoc } from "./editor";', ["createDoc"]],
])("the live-work inventory reads re-exports: %s", (source, names) => {
  expect(liveImports("features/doc/barrel.ts", source)).toEqual(
    names.map((name) => `features/doc/barrel.ts -> ${name}`)
  );
});
