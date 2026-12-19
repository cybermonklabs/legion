import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { basename, dirname, join, relative, resolve, sep } from "node:path";
import ts from "typescript";

// The consumer page is an app of its own: it reads the package, React and its own files, and
// nothing of Dispatch, so what it shows the package does without Dispatch. The test reads every
// file under this directory, and the package's stylesheets under `src/`, which `consumer.css`
// loads. It reads these names of another file: in a script, an import, a re-export, `import()`,
// `require()`, an import type, `import.meta.glob` and `new URL(…, import.meta.url)`; in a
// stylesheet, the argument of `@import`, `@source`, `@plugin`, `@reference` and `@config`, every
// `url()` and a quoted `source()`; in the page's HTML, `src`, `href`, `srcset` and `poster`, quoted
// or not. It cannot read a name a file computes at run time, the page's inline `<script>` and
// `<style>`, or a file of another kind, so it refuses each of them.

const ROOT = import.meta.dir;
/** The design package, which a path may reach and not leave. */
const PACKAGE = resolve(ROOT, "..");

/** What a file is, which decides the packages it may name: a page source names React and the
 *  package alone; a row, what the rows share (`rows.ts`) or a build file names its tools too, but
 *  no other workspace package; a stylesheet names Tailwind and the package; the page's HTML names
 *  only files. */
type Kind = "page" | "tool" | "css" | "html";

const BARE: Readonly<Record<Exclude<Kind, "html">, RegExp>> = {
  page: /^(react|react-dom|react-dom\/client|react\/jsx-runtime|@legion\/design(\/.*)?)$/,
  tool: /^(?!@legion\/(?!design(\/|$)))/,
  css: /^(tailwindcss|@legion\/design(\/.*)?)$/,
};

/** A name a script computes at run time, which no reading can resolve. */
const COMPUTED = "computed at run time: ";
/** Code the page holds inline, whose names this test does not read. */
const UNREAD = "code this test does not read: ";

function kindOf(path: string): Kind | undefined {
  if (path.endsWith(".css")) return "css";
  if (path.endsWith(".html")) return "html";
  if (!/\.([cm]?[jt]s|[jt]sx)$/.test(path)) return undefined;
  const tool =
    /\.(e2e|test)\.[cm]?[jt]sx?$/.test(path) ||
    ["rows.ts", "vite.config.ts"].includes(basename(path));
  return tool ? "tool" : "page";
}

function files(directory: string): string[] {
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const path = join(directory, entry.name);
    return entry.isDirectory() ? files(path) : [path];
  });
}

/** The files and packages a script names, each name it computes marked COMPUTED. */
function scriptNames(path: string, text: string): string[] {
  const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true);
  const found: string[] = [];
  const literal = (node: ts.Node | undefined) => {
    if (node !== undefined && ts.isStringLiteralLike(node)) found.push(node.text);
    else found.push(COMPUTED + (node?.getText(source) ?? "no argument"));
  };
  const isImportMeta = (node: ts.Node) =>
    ts.isMetaProperty(node) && node.keywordToken === ts.SyntaxKind.ImportKeyword;
  const visit = (node: ts.Node) => {
    if ((ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) && node.moduleSpecifier) {
      literal(node.moduleSpecifier);
    } else if (
      ts.isImportEqualsDeclaration(node) &&
      ts.isExternalModuleReference(node.moduleReference)
    ) {
      literal(node.moduleReference.expression);
    } else if (ts.isImportTypeNode(node)) {
      const argument = node.argument;
      literal(ts.isLiteralTypeNode(argument) ? argument.literal : argument);
    } else if (ts.isCallExpression(node)) {
      const [first] = node.arguments;
      const callee = node.expression;
      if (
        callee.kind === ts.SyntaxKind.ImportKeyword ||
        (ts.isIdentifier(callee) && callee.text === "require")
      ) {
        literal(first);
      } else if (
        ts.isPropertyAccessExpression(callee) &&
        callee.name.text.startsWith("glob") &&
        isImportMeta(callee.expression)
      ) {
        const patterns =
          first && ts.isArrayLiteralExpression(first) ? [...first.elements] : [first];
        for (const pattern of patterns) {
          if (!(pattern && ts.isStringLiteralLike(pattern) && pattern.text.startsWith("!"))) {
            literal(pattern);
          }
        }
      }
    } else if (
      ts.isNewExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "URL" &&
      node.arguments?.[1] !== undefined &&
      ts.isPropertyAccessExpression(node.arguments[1]) &&
      isImportMeta(node.arguments[1].expression)
    ) {
      literal(node.arguments[0]);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return found;
}

/** A value with a scheme or a host, or only a fragment, which names no file. */
const ADDRESS = /^([a-z][a-z0-9+.-]*:|\/\/|#|$)/i;

/** The files and packages a stylesheet names, its comments left out: the argument of an at-rule,
 *  every `url()`, and a quoted `source()`. A `url()` or `source()` value is a path relative to
 *  the sheet, so a bare one is read as `./value`. */
function stylesheetNames(text: string): string[] {
  const body = text.replace(/\/\*[\s\S]*?\*\//g, "");
  const atRules = [
    ...body.matchAll(/@(?:import|source|plugin|reference|config)\s*(?:not\s+)?["']([^"']+)["']/g),
  ].map((match) => match[1] ?? "");
  const paths = [
    ...body.matchAll(/\burl\(\s*["']?([^"')\s]+)/g),
    ...body.matchAll(/\bsource\(\s*["']([^"']+)["']\s*\)/g),
  ]
    .map((match) => match[1] ?? "")
    .filter((value) => !ADDRESS.test(value))
    .map((value) => (value.startsWith(".") || value.startsWith("/") ? value : `./${value}`));
  return [...atRules, ...paths];
}

/** The files a page names by `src`, `href`, `srcset` (each candidate's address) or `poster`,
 *  quoted or not, an address that names no file left out; and, marked UNREAD, each inline
 *  `<script>` with a body and each `<style>`. */
function htmlNames(text: string): string[] {
  const values = [
    ...text.matchAll(/\b(src|href|srcset|poster)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))/gi),
  ].flatMap((match) => {
    const value = match[2] ?? match[3] ?? match[4] ?? "";
    return match[1]?.toLowerCase() === "srcset"
      ? value.split(",").map((candidate) => candidate.trim().split(/\s+/)[0] ?? "")
      : [value];
  });
  const names = values.filter((value) => !ADDRESS.test(value));
  for (const match of text.matchAll(/<script\b[^>]*>([\s\S]*?)<\/script\s*>/gi)) {
    if ((match[1] ?? "").trim() !== "") names.push(`${UNREAD}an inline script`);
  }
  if (/<style\b/i.test(text)) names.push(`${UNREAD}an inline style`);
  return names;
}

/** What `path`, a file the consumer reads, names and may not: a path that leaves the package, a
 *  package its kind may not name, a name it computes, or inline code this test does not read. A
 *  path is relative to the file, or, from `/`, to the page's root (Vite's root, this directory);
 *  in the page's HTML every name is a path. A file of a kind this test cannot read is refused
 *  whole. */
function refusedIn(path: string, text?: string): string[] {
  const file = resolve(ROOT, path);
  const kind = kindOf(file);
  if (kind === undefined) return ["a file of a kind this test cannot read"];
  const body = text ?? readFileSync(file, "utf8");
  const names =
    kind === "css"
      ? stylesheetNames(body)
      : kind === "html"
        ? htmlNames(body)
        : scriptNames(file, body);
  return names.filter((name) => {
    if (name.startsWith(COMPUTED) || name.startsWith(UNREAD)) return true;
    if (kind !== "html" && !name.startsWith(".") && !name.startsWith("/")) {
      return !BARE[kind].test(name);
    }
    const target = name.startsWith("/") ? resolve(ROOT, `.${name}`) : resolve(dirname(file), name);
    return target !== PACKAGE && !target.startsWith(PACKAGE + sep);
  });
}

test("a path out of the package, a package the file's kind may not name, a computed name or inline code is refused", () => {
  expect(
    refusedIn(
      "planted.tsx",
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the planted source holds a template literal.
      'import { a } from "../../dispatch/web/src/app";\nimport "@legion/contracts";\nconst b = import("@tanstack/react-query");\nimport { c } from "./pages/theme";\nexport * from "../../dispatch/web/src/app";\nconst d = require("../../dispatch/web/src/app");\nimport e = require("../../dispatch/web/src/app");\ntype F = typeof import("../../dispatch/web/src/app");\nconst g = import(`../../dispatch/web/src/${name}`);'
    )
  ).toEqual([
    "../../dispatch/web/src/app",
    "@legion/contracts",
    "@tanstack/react-query",
    "../../dispatch/web/src/app",
    "../../dispatch/web/src/app",
    "../../dispatch/web/src/app",
    "../../dispatch/web/src/app",
    `${COMPUTED}\`../../dispatch/web/src/\${name}\``,
  ]);
  expect(
    refusedIn(
      "pages/planted.tsx",
      'const a = import.meta.glob("../../../dispatch/web/src/*.tsx");\nconst b = import.meta.glob(["./*.tsx", "!../x.tsx", "../../../dispatch/e2e/*.ts"]);\nconst c = new URL("../../../dispatch/web/public/x.svg", import.meta.url);\nconst d = import.meta.glob("/pages/*.tsx");\nconst e = import.meta.glob(where);'
    )
  ).toEqual([
    "../../../dispatch/web/src/*.tsx",
    "../../../dispatch/e2e/*.ts",
    "../../../dispatch/web/public/x.svg",
    `${COMPUTED}where`,
  ]);
  expect(refusedIn("helper.js", 'export * from "../../dispatch/web/src/app.tsx";')).toEqual([
    "../../dispatch/web/src/app.tsx",
  ]);
  expect(
    refusedIn(
      "planted.e2e.ts",
      'import "../../dispatch/e2e/design-audits";\nimport { test } from "@playwright/test";\nimport "@legion/contracts";\nimport "@legion/design/checks";'
    )
  ).toEqual(["../../dispatch/e2e/design-audits", "@legion/contracts"]);
  expect(
    refusedIn(
      "planted.css",
      '@import "tailwindcss";\n@import "../../dispatch/web/src/styles.css";\n@source "../../dispatch/web/src";\n@import url(../../dispatch/web/src/styles.css);\n/* @import "../../dispatch/x.css"; */\n@import "@legion/design/theme.css";\n@plugin "@tailwindcss/typography";\n@source "./";\n.x { background-image: url("../../dispatch/web/public/x.svg"); }\n@font-face { src: url(../../dispatch/web/src/fonts/inter/x.woff2); }\n@import "tailwindcss" source("../../dispatch/web/src");\n@import"../../dispatch/web/src/styles.css";\n.ok { background: url(data:image/svg+xml,%3Csvg%2F%3E), url(./ok.svg), url(ok.svg); mask: url(#m); }\n@import "tailwindcss" source(none);'
    )
  ).toEqual([
    "../../dispatch/web/src/styles.css",
    "../../dispatch/web/src",
    "@tailwindcss/typography",
    "../../dispatch/web/src/styles.css",
    "../../dispatch/web/src/styles.css",
    "../../dispatch/web/public/x.svg",
    "../../dispatch/web/src/fonts/inter/x.woff2",
    "../../dispatch/web/src",
  ]);
  expect(
    refusedIn(
      "planted.html",
      '<script type="module" src="./main.tsx"></script>\n<script type="module" src="../../dispatch/web/src/main.tsx"></script>\n<a href="https://example.com">x</a>\n<script type="module">import "../../dispatch/web/src/app";</script>\n<script type="module" src=../../dispatch/web/src/main.tsx></script>\n<img srcset="./a.png 1x, ../../dispatch/web/public/x.svg 2x">\n<style>.x{}</style>'
    )
  ).toEqual([
    "../../dispatch/web/src/main.tsx",
    "../../dispatch/web/src/main.tsx",
    "../../dispatch/web/public/x.svg",
    `${UNREAD}an inline script`,
    `${UNREAD}an inline style`,
  ]);
  expect(refusedIn("planted.svg", "<svg/>")).toEqual(["a file of a kind this test cannot read"]);
});

test("no consumer file or package stylesheet names packages/dispatch, or anything but the package, React, its own files and its tools", () => {
  const read = [
    ...files(ROOT),
    ...files(join(PACKAGE, "src")).filter((path) => path.endsWith(".css")),
  ];
  expect(read).toEqual(
    expect.arrayContaining([
      join(PACKAGE, "src/theme.css"),
      join(PACKAGE, "src/proposed-theme.css"),
    ])
  );
  const refused = read.flatMap((path) =>
    refusedIn(path).map((name) => `${relative(ROOT, path)}: ${name}`)
  );
  expect(refused).toEqual([]);
  expect(new Set(read.map((path) => kindOf(path)))).toEqual(
    new Set<Kind | undefined>(["page", "tool", "css", "html"])
  );
});
