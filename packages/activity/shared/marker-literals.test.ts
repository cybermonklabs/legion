import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import ts from "typescript";
import * as markers from "./page-markers";

// The marker module (and the routes module it re-exports) is the one place that writes each page
// marker and each API path. A copy elsewhere can drift from it while every test still passes, so
// this test reads the package's code and fails on a literal that copies an exported value.

const root = resolve(import.meta.dir, "..");
/** The modules that define the values, which alone may write them. */
const definitions = ["shared/page-markers.ts", "shared/routes.ts"];
const skippedFolders = new Set([
  "node_modules",
  "preview",
  ".preview-bundle",
  "dist",
  ".codegraph",
]);
const codeFile = /\.(?:ts|tsx|js|mjs)$/;

interface Value {
  name: string;
  value: string;
}

/** Every string that the marker module exports, in its values, objects and lists, by export name. */
function exportedValues(): Value[] {
  const values: Value[] = [];
  const collect = (name: string, value: unknown) => {
    if (typeof value === "string") values.push({ name, value });
    else if (Array.isArray(value)) for (const item of value) collect(name, item);
    else if (value && typeof value === "object")
      for (const [key, item] of Object.entries(value)) collect(`${name}.${key}`, item);
  };
  for (const [name, value] of Object.entries(markers)) collect(name, value);
  return values;
}

interface Literal {
  text: string;
  line: number;
  /** The literal is the value of a JSX `className`, whose words are class names. */
  className: boolean;
}

/** The string literals and template parts of a file's code, without comments, JSX text and module names. */
function literals(path: string, source: string): Literal[] {
  const kind = path.endsWith("x")
    ? ts.ScriptKind.TSX
    : path.endsWith(".ts")
      ? ts.ScriptKind.TS
      : ts.ScriptKind.JS;
  const file = ts.createSourceFile(path, source, ts.ScriptTarget.Latest, true, kind);
  const found: Literal[] = [];
  const visit = (node: ts.Node) => {
    if (
      (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) &&
      node.moduleSpecifier !== undefined
    ) {
      return;
    }
    if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword) return;
    if (
      ts.isStringLiteral(node) ||
      ts.isNoSubstitutionTemplateLiteral(node) ||
      ts.isTemplateHead(node) ||
      ts.isTemplateMiddle(node) ||
      ts.isTemplateTail(node)
    ) {
      const parent = node.parent;
      found.push({
        text: node.text,
        line: file.getLineAndCharacterOfPosition(node.getStart(file)).line + 1,
        className: ts.isJsxAttribute(parent) && parent.name.getText(file) === "className",
      });
    }
    ts.forEachChild(node, visit);
  };
  visit(file);
  return found;
}

/**
 * The rule for one exported value. A path (`/api/...`) or a value with any character beside
 * lowercase letters and digits is a copy wherever a literal holds it whole: not as part of a longer
 * name or path. A plain word, such as `loading`, is too common to find in text, so it is a copy
 * only where it names the same class: a `.word` selector, or a word of a JSX `className`, for a
 * value exported as a class.
 */
function rule({ name, value }: Value): (literal: Literal) => boolean {
  if (value.startsWith("/")) {
    const pattern = new RegExp(`(?<![\\w./-])${RegExp.escape(value)}(?![\\w./-])`);
    return ({ text }) => pattern.test(text);
  }
  if (/[^a-z0-9]/.test(value)) {
    const pattern = new RegExp(`(?<![\\w-])${RegExp.escape(value)}(?![\\w-])`);
    return ({ text }) => pattern.test(text);
  }
  if (!/Class$/.test(name)) return () => false;
  const selector = new RegExp(`(?<![\\w-])\\.${RegExp.escape(value)}(?![\\w-])`);
  return ({ text, className }) =>
    selector.test(text) || (className && text.split(/\s+/).includes(value));
}

const values = exportedValues();
const rules = values.map((value) => ({ ...value, copies: rule(value) }));

/** Each literal of `source` that copies an exported value, as `path:line`, the literal and the export. */
function copiesIn(path: string, source: string): string[] {
  const findings: string[] = [];
  for (const literal of literals(path, source)) {
    for (const { name, copies } of rules) {
      if (copies(literal))
        findings.push(`${path}:${literal.line} ${JSON.stringify(literal.text)} copies ${name}`);
    }
  }
  return findings;
}

/** The code files under `folder`, from the package's root, without the folders of other rows. */
function codeFiles(folder: string): string[] {
  const files: string[] = [];
  const walk = (directory: string) => {
    for (const entry of readdirSync(directory, { withFileTypes: true })) {
      const path = join(directory, entry.name);
      if (entry.isDirectory()) {
        if (!skippedFolders.has(entry.name) && !folders.includes(relative(root, path))) walk(path);
      } else if (codeFile.test(entry.name)) {
        files.push(relative(root, path));
      }
    }
  };
  walk(join(root, folder));
  return files.sort();
}

// The package's code by folder, so each row reads a part of it: the web code and its tests, the
// server's code and tests, the browser tests, and the speed and calibration tools. The server's
// larger folders, each surface among them, have rows of their own, which their parent's row leaves
// out, so each row stays well inside the deadline that a test row has.
const surfaceFolders = readdirSync(join(root, "server/surfaces"), { withFileTypes: true })
  .filter((entry) => entry.isDirectory() && !skippedFolders.has(entry.name))
  .map((entry) => `server/surfaces/${entry.name}`)
  .sort();
const folders = [
  "web/src",
  "web/test",
  "server",
  "server/model",
  "server/sources",
  ...surfaceFolders,
  "shared",
  "perf",
  "e2e",
  "scripts",
];

test("the marker module exports the values this test looks for", () => {
  // An empty set would pass every row below.
  expect(values.length).toBeGreaterThan(50);
  expect(values.filter(({ value }) => value.startsWith("/api/")).length).toBeGreaterThan(20);
});

test.each(folders)("no code in %s copies a value of the marker module", (folder) => {
  const files = codeFiles(folder).filter((path) => !definitions.includes(path));
  // A folder with no file read is no pass: the walk could not see the code.
  expect(files.length).toBeGreaterThan(0);
  const findings = files.flatMap((path) => copiesIn(path, readFileSync(join(root, path), "utf8")));
  expect(findings).toEqual([]);
});

test("the test reads every test file of the package, each in one row", () => {
  const read = folders.flatMap(codeFiles);
  const tests = read.filter((path) => /\.test\.tsx?$/.test(path));
  const browserTests = codeFiles("e2e").filter((path) => path.endsWith(".e2e.ts"));
  expect([tests.length > 100, browserTests.length > 0]).toEqual([true, true]);
  expect(read.length).toBe(new Set(read).size);
});

// Fails if the rules miss a copied marker or route, or flag a common word or a longer name that
// only starts with a value. The planted code is built from the exports, so this file holds no copy.
test("a planted copy is found, and the words and names around it are not", () => {
  const { apiRoutes, loadingClass, pendingAttribute, timelineFoldClass } = markers;
  const planted = [
    `const pending = document.querySelector('[${pendingAttribute}]');`,
    `const read = await fetch(\`${apiRoutes.timelineRoles}?\${query}\`);`,
    `const view = <p className="${loadingClass} wide">Loading</p>;`,
    `const fold = "main .${timelineFoldClass}";`,
  ].join("\n");
  expect(copiesIn("planted.tsx", planted).map((finding) => finding.split(" ").at(-1))).toEqual([
    "pendingAttribute",
    "apiRoutes.timelineRoles",
    "loadingClass",
    "timelineFoldClass",
  ]);
  const quiet = [
    `const state = useState("${loadingClass}");`,
    `const other = "${pendingAttribute}-later";`,
    `const nested = "${apiRoutes.timelineRoles}/extra";`,
    `// A comment may name ${apiRoutes.timeline} and [${pendingAttribute}].`,
    'import { pendingAttribute } from "../shared/page-markers";',
  ].join("\n");
  expect(copiesIn("quiet.tsx", quiet)).toEqual([]);
});

// Fails if the definitions are not exempt: they hold every value, so a scan of them finds copies,
// and the walk reaches them, so only the exemption keeps the `shared` row above passing.
test("the modules that define the values are exempt, and would be found otherwise", () => {
  for (const path of definitions) {
    expect(copiesIn(path, readFileSync(join(root, path), "utf8")).length).toBeGreaterThan(0);
  }
  expect(folders.flatMap(codeFiles)).toEqual(expect.arrayContaining(definitions));
});
