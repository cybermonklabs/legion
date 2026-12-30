import { expect, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, resolve } from "node:path";
import ts from "typescript";
import * as markers from "./page-markers";

const root = resolve(import.meta.dir, "..");
const definitions = ["shared/page-markers.ts", "shared/routes.ts"];
const outputs = new Set(["preview", ".preview-bundle", "dist", "web/dist", ".codegraph"]);
const codeFile = /\.(?:[cm]?[jt]sx?|html)$/;
const configFile = /\.(?:json|toml)$/;
const isCode = (path: string) => codeFile.test(path) || configFile.test(path);
const otherKinds = new Map<string, string>([
  [".md", "prose, whose route paths route-table.test.ts checks"],
  [".sh", "shell, whose requested paths route-table.test.ts checks"],
  [".css", "style sheets, which page-markers-css.test.ts checks against each class export"],
  [".py", "test oracles in Python"],
  [".service", "a systemd unit"],
  [".timer", "a systemd unit"],
  [".slice", "a systemd unit"],
  [".bazel", "the build"],
  [".bzl", "the build"],
  [".gitignore", "the files Git leaves out"],
]);
const appFolders = ["server/", "web/src/"];
const isAppCode = (path: string) =>
  appFolders.some((folder) => path.startsWith(folder)) &&
  !/\.test\.tsx?$/.test(path) &&
  !path.includes("/testdata/") &&
  !path.slice(path.lastIndexOf("/") + 1).includes("fixture");
const servedPath =
  /^(?:[a-z][a-z\d+.-]*:\/\/[\w.-]+(?::\d+)?)?(?:\/api(?:\/[^\s?#]+)?|\/healthz)(?:[?#]\S*)?$/;

const commonWords = new Map<string, string>([
  ["first", "a read role, which TypeScript checks as a ReadRole, and a word of prose"],
  ["ahead", "a read role, which TypeScript checks as a ReadRole, and a word of prose"],
  ["window", "a read role, the selection's window and the browser's global"],
  ["custom", "a read role and the custom window option, and a word of prose"],
  ["press", "a read role, which TypeScript checks as a ReadRole, and a word of prose"],
  ["refresh", "a read role, the read model's refresh and a word of prose"],
  ["experiment", "a page name, a selection parameter and a surface"],
  ["timeline", "a page name, a surface and a word of prose"],
  ["overview", "a page name, a surface and a word of prose"],
  ["from", "a custom window input, the window's query parameter and a word of prose"],
  ["to", "a custom window input, the window's query parameter and a word of prose"],
  ["experiments", "the Pulls empty marker's value and the contract's scope kind"],
  ["coverage", "the coverage class, the receipt's coverage field and a word of prose"],
  ["loading", "the loading class, a loading state and a word of prose"],
  ["fold", "the Timeline fold class and a word of prose"],
]);
const sharedWords: { path: string; text: string; reason: string }[] = [
  {
    path: "web/src/app.tsx",
    text: "experiments",
    reason: "the scope type option, which names the contract's scope kind",
  },
  {
    path: "web/src/surfaces/overview/checkin.tsx",
    text: "experiments",
    reason: "the check-in section's own data-checkin value",
  },
  { path: "web/src/surfaces/overview/index.tsx", text: "overview", reason: "the page's CSS class" },
  { path: "web/src/surfaces/overview/page.tsx", text: "overview", reason: "the page's CSS class" },
  { path: "web/src/surfaces/timeline/index.tsx", text: "timeline", reason: "the page's CSS class" },
];
const stopWords = new Set(["a", "an", "and", "for", "in", "is", "of", "on", "or", "the", "to"]);

function entries(directory: string): { folders: string[]; files: string[] } {
  const folders: string[] = [];
  const files: string[] = [];
  for (const entry of readdirSync(join(root, directory), { withFileTypes: true })) {
    const path = directory === "." ? entry.name : `${directory}/${entry.name}`;
    const kind = entry.isSymbolicLink()
      ? statSync(join(root, path), { throwIfNoEntry: false })
      : entry;
    if (kind?.isDirectory()) {
      if (entry.name !== "node_modules" && !outputs.has(path)) folders.push(path);
    } else if (kind?.isFile()) {
      files.push(path);
    }
  }
  return { folders: folders.sort(), files: files.sort() };
}

function rowsOfTree(): [string, number, string[]][] {
  const rows: [string, number, string[]][] = [];
  const visit = (directory: string) => {
    const { folders, files } = entries(directory);
    const code = files.filter((path) => isCode(path) && !definitions.includes(path));
    if (code.length > 0) rows.push([directory, code.length, code]);
    for (const folder of folders) visit(folder);
  };
  visit(".");
  return rows;
}

function everyFile(): string[] {
  const found: string[] = [];
  const pending = ["."];
  for (let directory = pending.pop(); directory !== undefined; directory = pending.pop()) {
    const { folders, files } = entries(directory);
    pending.push(...folders);
    found.push(...files);
  }
  return found.sort();
}

const everyCodeFile = () => everyFile().filter(isCode);

function kindOf(path: string): string {
  const name = path.slice(path.lastIndexOf("/") + 1);
  const dot = name.lastIndexOf(".");
  return dot <= 0 ? name : name.slice(dot);
}

interface Value {
  name: string;
  value: string;
}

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
  joined?: boolean;
  afterSubstitution?: boolean;
  attribute?: boolean;
  classes?: boolean;
}

interface FileStrings {
  literals: Literal[];
  built: { name: string; line: number }[];
}

const scriptKinds: Record<string, ts.ScriptKind> = {
  ts: ts.ScriptKind.TS,
  mts: ts.ScriptKind.TS,
  cts: ts.ScriptKind.TS,
  tsx: ts.ScriptKind.TSX,
  js: ts.ScriptKind.JS,
  mjs: ts.ScriptKind.JS,
  cjs: ts.ScriptKind.JS,
  jsx: ts.ScriptKind.JSX,
};

type Place = Pick<Literal, "attribute" | "classes">;

function scriptStrings(path: string, source: string, firstLine = 1): FileStrings {
  const extension = path.slice(path.lastIndexOf(".") + 1);
  const kind = scriptKinds[extension] ?? ts.ScriptKind.JS;
  const file = ts.createSourceFile(path, source, ts.ScriptTarget.Latest, true, kind);
  const lineOf = (node: ts.Node) =>
    file.getLineAndCharacterOfPosition(node.getStart(file)).line + firstLine;
  const routeName = (node: ts.Expression): string | undefined =>
    ts.isPropertyAccessExpression(node) &&
    ts.isIdentifier(node.expression) &&
    node.expression.text === "apiRoutes"
      ? `apiRoutes.${node.name.text}`
      : undefined;
  const aliases = new Map<string, string>();
  const collectAliases = (node: ts.Node) => {
    if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.initializer) {
      const name = routeName(node.initializer);
      if (name) aliases.set(node.name.text, name);
    }
    ts.forEachChild(node, collectAliases);
  };
  collectAliases(file);
  const route = (node: ts.Expression) =>
    routeName(node) ?? (ts.isIdentifier(node) ? aliases.get(node.text) : undefined);
  const strings: FileStrings = { literals: [], built: [] };
  const push = (node: ts.Node, text: string, place: Place, joined = false) =>
    strings.literals.push({
      text,
      line: lineOf(node),
      joined,
      afterSubstitution: ts.isTemplateMiddle(node) || ts.isTemplateTail(node),
      ...place,
    });
  const comparisons = new Set([
    ts.SyntaxKind.EqualsEqualsEqualsToken,
    ts.SyntaxKind.ExclamationEqualsEqualsToken,
    ts.SyntaxKind.EqualsEqualsToken,
    ts.SyntaxKind.ExclamationEqualsToken,
  ]);
  const named = (node: ts.Node, name: string) =>
    (ts.isPropertyAccessExpression(node) || ts.isJsxAttribute(node)) &&
    node.name.getText(file) === name;
  const visit = (node: ts.Node, place: Place) => {
    if (
      (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) &&
      node.moduleSpecifier !== undefined
    ) {
      return;
    }
    if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword) return;
    if (ts.isFunctionLike(node)) {
      ts.forEachChild(node, (child) => visit(child, {}));
      return;
    }
    if (ts.isJsxAttribute(node)) {
      push(node.name, node.name.getText(file), {});
      if (node.initializer)
        visit(node.initializer, { attribute: true, classes: named(node, "className") });
      return;
    }
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      named(node.expression.expression, "classList")
    ) {
      visit(node.expression, place);
      for (const argument of node.arguments) visit(argument, { classes: true });
      return;
    }
    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
      named(node.left, "className")
    ) {
      visit(node.left, place);
      visit(node.right, { classes: true });
      return;
    }
    if (ts.isBinaryExpression(node) && comparisons.has(node.operatorToken.kind)) {
      ts.forEachChild(node, (child) => visit(child, {}));
      return;
    }
    if (ts.isConditionalExpression(node)) {
      visit(node.condition, {});
      visit(node.whenTrue, place);
      visit(node.whenFalse, place);
      return;
    }
    if (ts.isTemplateSpan(node)) {
      const name = route(node.expression);
      const literal = node.literal;
      const suffix =
        literal.text.startsWith("/") || (ts.isTemplateMiddle(literal) && !literal.text);
      if (name && suffix) strings.built.push({ name, line: lineOf(node) });
    }
    if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.PlusToken) {
      const name = route(node.left);
      const right = node.right;
      if (name && (!ts.isStringLiteralLike(right) || right.text.startsWith("/")))
        strings.built.push({ name, line: lineOf(node) });
    }
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      node.expression.name.text === "join" &&
      ts.isArrayLiteralExpression(node.expression.expression)
    ) {
      for (const element of node.expression.expression.elements) {
        const name = ts.isSpreadElement(element) ? undefined : route(element);
        if (name) strings.built.push({ name, line: lineOf(node) });
      }
    }
    if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
      const parent = node.parent;
      const joined =
        ts.isBinaryExpression(parent) &&
        parent.left === node &&
        parent.operatorToken.kind === ts.SyntaxKind.PlusToken;
      push(node, node.text, place, joined);
    } else if (ts.isTemplateHead(node) || ts.isTemplateMiddle(node)) {
      push(node, node.text, place, true);
    } else if (ts.isTemplateTail(node)) {
      push(node, node.text, place);
    }
    ts.forEachChild(node, (child) => visit(child, place));
  };
  visit(file, {});
  return strings;
}

function htmlStrings(source: string): FileStrings {
  const strings: FileStrings = { literals: [], built: [] };
  const lineAt = (index: number) => source.slice(0, index).split("\n").length;
  const blank = (text: string) => text.replace(/[^\n]/g, " ");
  let markup = source.replace(/<!--[\s\S]*?-->/g, blank);
  for (const script of markup.matchAll(/(<script\b[^>]*>)([\s\S]*?)<\/script>/gi)) {
    const start = (script.index ?? 0) + (script[1]?.length ?? 0);
    const inner = scriptStrings("inline.js", script[2] ?? "", lineAt(start));
    strings.literals.push(...inner.literals);
    strings.built.push(...inner.built);
  }
  markup = markup.replace(
    /(<(script|style)\b[^>]*>)([\s\S]*?)(<\/\2>)/gi,
    (_, open, _name, inner, close) => open + blank(inner) + close
  );
  for (const tag of markup.matchAll(/<[a-zA-Z][^\s/>]*([^>]*)>/g)) {
    const line = lineAt(tag.index ?? 0);
    const attributes = (tag[1] ?? "").matchAll(
      /([^\s"'=<>/]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g
    );
    for (const attribute of attributes) {
      const name = attribute[1] ?? "";
      strings.literals.push({ text: name, line });
      const value = attribute[2] ?? attribute[3] ?? attribute[4];
      if (value !== undefined)
        strings.literals.push({ text: value, line, attribute: true, classes: name === "class" });
    }
  }
  return strings;
}

function quotedStrings(source: string): FileStrings {
  const literals: Literal[] = [];
  source.split("\n").forEach((line, index) => {
    for (const quoted of line.matchAll(/"(?:[^"\\]|\\.)*"|'[^']*'/g)) {
      const text = quoted[0].startsWith('"') ? JSON.parse(quoted[0]) : quoted[0].slice(1, -1);
      literals.push({ text, line: index + 1 });
    }
  });
  return { literals, built: [] };
}

function stringsOf(path: string, source: string): FileStrings {
  if (path.endsWith(".html")) return htmlStrings(source);
  if (/\.(?:json|toml)$/.test(path)) return quotedStrings(source);
  return scriptStrings(path, source);
}

function prose(text: string): boolean {
  const words = text.trim().split(/\s+/);
  return (
    words.length >= 3 &&
    (/^[A-Z][a-z]/.test(text.trim()) ||
      /[.,;:!?](?:\s|$)/.test(text) ||
      words.some((word) => stopWords.has(word.toLowerCase())))
  );
}

function copies(value: string): (literal: Literal) => boolean {
  const escaped = RegExp.escape(value);
  if (value.startsWith("/")) {
    const start = String.raw`(?:(?<![\w./\\-])|(?<=[a-z][a-z\d+.-]*:\/\/[\w.-]+(?::\d+)?))`;
    const whole = new RegExp(`${start}${escaped}(?![\\w./\\\\-])`);
    const prefix = new RegExp(`${start}${escaped}/$`);
    return ({ text, joined }) => whole.test(text) || (joined === true && prefix.test(text));
  }
  const token = new RegExp(`(?<![\\w-])${escaped}(?![\\w-])`);
  if (commonWords.has(value)) {
    const attributeSelector = new RegExp(`\\[[\\w-]+=(["']?)${escaped}\\1\\]`);
    const classSelector = new RegExp(`(?:^|(?<=[\\s>+~,(]))\\.${escaped}(?![\\w-])`);
    const innerClassSelector = new RegExp(`(?<=[\\s>+~,(])\\.${escaped}(?![\\w-])`);
    return ({ text, attribute, classes, afterSubstitution }) =>
      attributeSelector.test(text) ||
      (afterSubstitution ? innerClassSelector : classSelector).test(text) ||
      (attribute === true && text === value) ||
      (classes === true && /^[\w\s-]*$/.test(text) && token.test(text));
  }
  return ({ text }) => !prose(text) && token.test(text);
}

const values = exportedValues();
const rules = values.map((value) => ({ ...value, copies: copies(value.value) }));

function findingsOf(path: string, { literals, built }: FileStrings): string[] {
  const findings: string[] = [];
  const shared = new Set(
    sharedWords.filter((entry) => entry.path === path).map(({ text }) => text)
  );
  for (const literal of literals) {
    for (const { name, value, copies } of rules) {
      if (copies(literal) && !(commonWords.has(value) && shared.has(literal.text)))
        findings.push(`${path}:${literal.line} ${JSON.stringify(literal.text)} copies ${name}`);
    }
    if (isAppCode(path) && servedPath.test(literal.text))
      findings.push(
        `${path}:${literal.line} ${JSON.stringify(literal.text)} writes out a served path`
      );
  }
  for (const { name, line } of built) findings.push(`${path}:${line} builds a path from ${name}`);
  return findings;
}

const copiesIn = (path: string, source: string) => findingsOf(path, stringsOf(path, source));

const names = (findings: string[]) => findings.map((finding) => finding.split(" ").at(-1));
const rows = rowsOfTree();

test("the marker module exports the values this test looks for", () => {
  expect(values.length).toBeGreaterThan(50);
  expect(values.filter(({ value }) => value.startsWith("/api/")).length).toBeGreaterThan(20);
});

test.each(rows)("no code in %s (%i files) copies a marker or route value", (_, count, files) => {
  const read = files.map((path) => ({
    path,
    strings: stringsOf(path, readFileSync(join(root, path), "utf8")),
  }));
  expect([read.length, read.length > 0]).toEqual([count, true]);
  expect(read.reduce((sum, { strings }) => sum + strings.literals.length, 0)).toBeGreaterThan(0);
  expect(read.flatMap(({ path, strings }) => findingsOf(path, strings))).toEqual([]);
});

test("the rows read every code file of the package but the definitions, each in one row", () => {
  const read = rows.flatMap(([, , files]) => files);
  expect(read.length).toBe(new Set(read).size);
  const every = everyCodeFile();
  expect([...read, ...definitions].sort()).toEqual(every);
  const count = (pattern: RegExp) => every.filter((path) => pattern.test(path)).length;
  expect([
    count(/\.test\.tsx?$/) > 100,
    count(/^e2e\/.*\.e2e\.ts$/) > 0,
    count(/\.html$/) > 0,
    count(/^package\.json$/),
  ]).toEqual([true, true, true, 1]);
});

test("each file of the package is a kind the scan reads or a reviewed other kind", () => {
  const files = everyFile();
  expect(files.length).toBeGreaterThan(400);
  expect(files.filter((path) => !isCode(path) && !otherKinds.has(kindOf(path)))).toEqual([]);
  expect(
    [...otherKinds.keys()].filter((kind) => !files.some((path) => kindOf(path) === kind))
  ).toEqual([]);
});

test("app code writes out no served path, and tests and fixtures may", () => {
  expect(names(copiesIn("server/http.ts", 'if (path === "/api/secret") return;'))).toEqual([
    "path",
  ]);
  expect(
    names(copiesIn("web/src/app.tsx", `const probe = "${markers.apiRoutes.health}";`))
  ).toEqual(["apiRoutes.health", "path"]);
  expect(copiesIn("server/http.ts", 'const prefix = "/api/";')).toEqual([]);
  expect(copiesIn("server/http.test.ts", 'const probe = "/api/secret";')).toEqual([]);
  expect(copiesIn("server/model/testdata/probe.json", '{ "probe": "/api/secret" }')).toEqual([]);
  expect(copiesIn("server/surfaces/pulls/rows-fixture.ts", 'const probe = "/api/secret";')).toEqual(
    []
  );
});

test("a copied route or marker is found in each kind of code file and each kind of string", () => {
  const { apiRoutes, customWindowOption, loadingClass, pendingAttribute, timelineFoldClass } =
    markers;
  const script = [
    `const pending = document.querySelector('[${pendingAttribute}]');`,
    `const read = await fetch(\`${apiRoutes.timelineRoles}?\${query}\`);`,
    `const url = "http://localhost${apiRoutes.timelineSummary}?hours=24";`,
    `const port = \`http://127.0.0.1:\${port}${apiRoutes.timeline}\`;`,
    `const view = <p className="${loadingClass} wide">Loading</p>;`,
    `const expression = <p className={"${loadingClass} wide"}>Loading</p>;`,
    `const called = <button className={cx("${timelineFoldClass}", open && "open")} />;`,
    `const name = <div ${pendingAttribute}={target} />;`,
    `const option = <option value="${customWindowOption}">Custom dates</option>;`,
    `row.classList.add("${timelineFoldClass}");`,
    `const fold = "main .${timelineFoldClass}";`,
  ].join("\n");
  expect(names(copiesIn("planted.tsx", script))).toEqual([
    "pendingAttribute",
    "apiRoutes.timelineRoles",
    "apiRoutes.timelineSummary",
    "apiRoutes.timeline",
    "loadingClass",
    "loadingClass",
    "timelineFoldClass",
    "pendingAttribute",
    "customWindowOption",
    "readRoles",
    "timelineFoldClass",
    "timelineFoldClass",
  ]);
  const html = `<div class="${loadingClass}"></div>\n<script>fetch("${apiRoutes.timeline}")</script>`;
  expect(names(copiesIn("planted.html", html))).toEqual(["apiRoutes.timeline", "loadingClass"]);
  for (const path of ["planted.cjs", "planted.mjs", "planted.jsx", "planted.mts", "planted.cts"])
    expect(names(copiesIn(path, `module.exports = "${apiRoutes.pulls}";`))).toEqual([
      "apiRoutes.pulls",
    ]);
  expect(names(copiesIn("package.json", `{ "proxy": "${apiRoutes.guide}" }`))).toEqual([
    "apiRoutes.guide",
  ]);
});

test("a path built from a route's path and a suffix is found", () => {
  // biome-ignore-start lint/suspicious/noTemplateCurlyInString: each row is source text that writes a template.
  const built = [
    "const a = `${apiRoutes.changeEffect}/merge?${query}`;",
    "const endpoint = apiRoutes.changeEffect;",
    "const b = `${endpoint}/cases`;",
    "const c = `http://localhost${apiRoutes.overviewCheckin}${route}?${params}`;",
    'const d = apiRoutes.timeline + "/" + route;',
    "const e = `http://localhost/api/${path}`;",
    'const g = [apiRoutes.timeline, "roles"].join("/");',
  ].join("\n");
  // biome-ignore-end lint/suspicious/noTemplateCurlyInString: the source rows end here.
  expect(names(copiesIn("built.ts", built))).toEqual([
    "apiRoutes.guide",
    "apiRoutes.changeEffect",
    "apiRoutes.changeEffect",
    "apiRoutes.overviewCheckin",
    "apiRoutes.timeline",
    "apiRoutes.timeline",
  ]);
  // biome-ignore lint/suspicious/noTemplateCurlyInString: the row is source text that writes a template.
  const whole = "const f = `http://localhost${apiRoutes.timeline}?${query}`;";
  expect(copiesIn("whole.ts", whole)).toEqual([]);
});

test("prose, longer names, comments, module names and common words elsewhere are quiet", () => {
  const { apiRoutes, customWindowOption, loadingClass, pendingAttribute, readHeader } = markers;
  const quiet = [
    `const state = useState("${loadingClass}");`,
    `const label = <p aria-label="Loading the ${customWindowOption} window">x</p>;`,
    `const other = "${pendingAttribute}-later";`,
    `const nested = "${markers.apiRoutes.timelineRoles}/extra";`,
    `const sentence = "The ${readHeader} header carries the read's role.";`,
    `const title = "sends ${readHeader} on a read, and no other header";`,
    `// A comment may name ${apiRoutes.timeline} and [${pendingAttribute}].`,
    'import { pendingAttribute } from "../shared/page-markers";',
    `const sql = \`SELECT \${alias}.${markers.timelineFoldClass} FROM rows\`;`,
    `const input = <input placeholder={kind === "${customWindowOption}" ? "a" : "b"} />;`,
    `const escaped = "${apiRoutes.timeline.replaceAll("/", "\\\\/")}\\\\/";`,
  ].join("\n");
  expect(copiesIn("quiet.tsx", quiet)).toEqual([]);
  expect(copiesIn("header.ts", `headers.get("${readHeader}");`)).toHaveLength(1);
});

test("each reviewed shared word is a common word that the file still holds as a copy", () => {
  for (const { path, text, reason } of sharedWords) {
    expect([commonWords.has(text), reason.length > 0]).toEqual([true, true]);
    const { literals } = stringsOf(path, readFileSync(join(root, path), "utf8"));
    const held = literals.filter((literal) =>
      rules.some(({ value, copies }) => value === text && copies(literal))
    );
    expect(held.length).toBeGreaterThan(0);
  }
});

test("the modules that define the values are exempt, and would be found otherwise", () => {
  for (const path of definitions) {
    expect(copiesIn(path, readFileSync(join(root, path), "utf8")).length).toBeGreaterThan(0);
  }
  expect(everyCodeFile()).toEqual(expect.arrayContaining(definitions));
});
