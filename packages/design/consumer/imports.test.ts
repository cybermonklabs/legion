import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join, relative, resolve, sep } from "node:path";
import ts from "typescript";

// The consumer page is an app of its own: it imports the package, React and its own files, and
// nothing of Dispatch, so what it shows the package does without Dispatch.

const ROOT = import.meta.dir;
const ALLOWED = /^(react|react-dom|react-dom\/client|react\/jsx-runtime|@legion\/design(\/.*)?)$/;
/** The design package, which a relative import may reach and not leave. */
const PACKAGE = resolve(ROOT, "..");
/** The files that build and test the page, which import their tools. */
const TOOLING = new Set(["vite.config.ts", "imports.test.ts"]);

function sources(directory: string): string[] {
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const path = join(directory, entry.name);
    if (entry.isDirectory()) return sources(path);
    return /\.(ts|tsx)$/.test(entry.name) && !entry.name.endsWith(".e2e.ts") ? [path] : [];
  });
}

function imports(path: string, text = readFileSync(path, "utf8")): string[] {
  const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true);
  const found: string[] = [];
  const visit = (node: ts.Node) => {
    if ((ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) && node.moduleSpecifier) {
      if (ts.isStringLiteral(node.moduleSpecifier)) found.push(node.moduleSpecifier.text);
    } else if (
      ts.isCallExpression(node) &&
      node.expression.kind === ts.SyntaxKind.ImportKeyword &&
      node.arguments[0] !== undefined &&
      ts.isStringLiteralLike(node.arguments[0])
    ) {
      found.push(node.arguments[0].text);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return found;
}

/** The specifiers of `path`, a file under the consumer, that the page may not import. */
const refusedIn = (path: string, text?: string) =>
  imports(resolve(ROOT, path), text).filter((specifier) =>
    specifier.startsWith(".")
      ? !resolve(dirname(resolve(ROOT, path)), specifier).startsWith(PACKAGE + sep)
      : !ALLOWED.test(specifier)
  );

test("an import of Dispatch's source, or of another package, is refused", () => {
  expect(
    refusedIn(
      "planted.tsx",
      'import { a } from "../../dispatch/web/src/app";\nimport "@legion/contracts";\nconst b = import("@tanstack/react-query");\nimport { c } from "./pages/theme";'
    )
  ).toEqual(["../../dispatch/web/src/app", "@legion/contracts", "@tanstack/react-query"]);
});

test("no consumer file imports from packages/dispatch, or anything but the package, React and its own files", () => {
  const files = sources(ROOT).filter((path) => !TOOLING.has(relative(ROOT, path)));
  expect(files.length).toBeGreaterThan(1);
  const refused = files.flatMap((path) =>
    refusedIn(path).map((specifier) => `${relative(ROOT, path)}: ${specifier}`)
  );
  expect(refused).toEqual([]);
});
