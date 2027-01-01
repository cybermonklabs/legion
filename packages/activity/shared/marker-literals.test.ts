import { expect, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import ts from "typescript";
import { surfaceDirectory, surfacePaths, webSurfaceDirectory } from "../server/surface-paths";
import {
  entries,
  everyFile,
  isCode,
  kindOf,
  otherKinds,
  root,
  runnerFile,
} from "./package-files.fixture";
import * as markers from "./page-markers";
import { pathStart, routePaths } from "./route-paths.fixture";

const definitions = ["shared/page-markers.ts", "shared/routes.ts"];
const surfaceRoot = resolve(surfaceDirectory, "../..");
const viteRoot = "web";
const webSurfaces = join(root, relative(surfaceRoot, webSurfaceDirectory));
const appEntries = {
  server: "server/index.ts",
  surfaces: surfacePaths(join(root, relative(surfaceRoot, surfaceDirectory))),
  pages: surfacePaths(webSurfaces, "index.tsx"),
  firstReads: surfacePaths(webSurfaces, "first-read.ts"),
  page: `${viteRoot}/index.html`,
};
const moduleScripts = Array.from(
  readFileSync(join(root, appEntries.page), "utf8").matchAll(
    /<script\b[^>]*\btype="module"[^>]*\bsrc="\/([^"]+)"/g
  ),
  ([, source]) => `${viteRoot}/${source}`
);
const compilerOptions: ts.CompilerOptions = {
  ...ts.parseJsonConfigFileContent(
    ts.readConfigFile(join(root, "tsconfig.json"), ts.sys.readFile).config,
    ts.sys,
    root
  ).options,
  preserveSymlinks: true,
};

const isScript = (path: string) => /\.[cm]?[jt]sx?$/.test(path);

function globbed(directory: string, pattern: string): string[] {
  let cwd = pattern.startsWith("/") ? join(root, viteRoot) : directory;
  let rest = pattern.replace(/^\.?\//, "");
  while (rest.startsWith("../")) {
    cwd = dirname(cwd);
    rest = rest.slice("../".length);
  }
  return Array.from(new Bun.Glob(rest).scanSync({ cwd }), (match) =>
    relative(root, join(cwd, match))
  ).sort();
}

type Loader = { line: number; kind: string; loads?: string[]; text?: boolean };

/**
 * The package file that a module name loads, `null` for a package or a file outside this one, and
 * undefined for a name that names no file. A Vite query (`?worker`, `?raw`) is not part of the file.
 */
function moduleFile(specifier: string, from: string): string | null | undefined {
  const name = specifier.split("?")[0] ?? specifier;
  const fromFile = join(root, from);
  const rooted =
    name.startsWith("/") && from.startsWith(`${viteRoot}/`) ? join(root, viteRoot, name) : name;
  const resolved = ts.resolveModuleName(rooted, fromFile, compilerOptions, ts.sys).resolvedModule;
  if (resolved?.isExternalLibraryImport) return null;
  let target = resolved?.resolvedFileName;
  if (target === undefined) {
    if (!/^\.{0,2}\//.test(rooted)) return null;
    const file = resolve(dirname(fromFile), rooted);
    if (!statSync(file, { throwIfNoEntry: false })?.isFile()) return undefined;
    target = file;
  }
  const path = relative(root, target);
  return path.startsWith("..") || path.endsWith(".d.ts") ? null : path;
}

function loadersOf(path: string, source: string): Loader[] {
  const file = ts.createSourceFile(path, source, ts.ScriptTarget.Latest, true);
  const directory = dirname(join(root, path));
  const literal = (node: ts.Node | undefined) =>
    node && ts.isStringLiteralLike(node) ? node.text : undefined;
  const fileAt = (node: ts.Node | undefined): string[] | undefined => {
    const name = literal(node);
    const target =
      name === undefined
        ? undefined
        : moduleFile(/^\.{0,2}\//.test(name) ? name : `./${name}`, path);
    return target === undefined ? undefined : target === null ? [] : [target];
  };
  const workers = new Set(["Worker", "SharedWorker"]);
  const fileUrl = (node: ts.Node | undefined): node is ts.NewExpression =>
    node !== undefined &&
    ts.isNewExpression(node) &&
    node.expression.getText(file) === "URL" &&
    node.arguments?.[1]?.getText(file) === "import.meta.url";
  const found: Loader[] = [];
  const visit = (node: ts.Node) => {
    const line = file.getLineAndCharacterOfPosition(node.getStart(file)).line + 1;
    if (ts.isCallExpression(node)) {
      const [first] = node.arguments;
      const callee = node.expression;
      if (callee.kind === ts.SyntaxKind.ImportKeyword && literal(first) === undefined)
        found.push({ line, kind: "import()" });
      if (ts.isIdentifier(callee) && callee.text === "require" && literal(first) === undefined)
        found.push({ line, kind: "require()" });
      if (callee.getText(file) === "import.meta.glob") {
        const patterns =
          first && ts.isArrayLiteralExpression(first)
            ? first.elements.map(literal)
            : [literal(first)];
        const loads = patterns.every((pattern) => pattern && !pattern.startsWith("!"))
          ? patterns.flatMap((pattern) => globbed(directory, pattern ?? ""))
          : [];
        found.push({ line, kind: "import.meta.glob", loads: loads.length ? loads : undefined });
      }
    }
    if (ts.isNewExpression(node) && ts.isIdentifier(node.expression)) {
      const [first] = node.arguments ?? [];
      const kind = `new ${node.expression.text}`;
      if (workers.has(node.expression.text)) {
        const url = fileUrl(first) ? first.arguments?.[0] : first;
        found.push({ line, kind, loads: fileAt(url) });
      }
      const parent = node.parent;
      const workerUrl =
        ts.isNewExpression(parent) &&
        workers.has(parent.expression.getText(file)) &&
        parent.arguments?.[0] === node;
      // Vite copies the file a `new URL(…, import.meta.url)` names into the build as it is.
      if (fileUrl(node) && !workerUrl && path.startsWith(`${viteRoot}/`))
        found.push({ line, kind, loads: fileAt(first), text: true });
    }
    ts.forEachChild(node, visit);
  };
  visit(file);
  return found;
}

/** The package files a module's imports load, each with whether a `?raw` query loads it as text. */
function importsOf(path: string, source: string) {
  const follows: [string, boolean][] = [];
  const unread: string[] = [];
  for (const { fileName } of ts.preProcessFile(source, true, true).importedFiles) {
    const target = moduleFile(fileName, path);
    const query = new URLSearchParams(fileName.includes("?") ? fileName.split("?")[1] : "");
    if (target === undefined)
      unread.push(`${path} imports "${fileName}", which names no file the scan can read`);
    else if (target !== null) follows.push([target, query.has("raw")]);
  }
  return { follows, unread };
}

interface Reach {
  code: Set<string>;
  text: Set<string>;
  unread: string[];
}

function reachable(starts: string[]): Reach {
  const reach: Reach = { code: new Set(), text: new Set(), unread: [] };
  const pending: [string, boolean][] = starts.map((path) => [path, false]);
  for (let next = pending.pop(); next !== undefined; next = pending.pop()) {
    const [path, asText] = next;
    if (reach.code.has(path)) continue;
    if (asText) {
      reach.text.add(path);
      continue;
    }
    reach.text.delete(path);
    reach.code.add(path);
    if (!isScript(path)) continue;
    const source = readFileSync(join(root, path), "utf8");
    const { follows, unread } = importsOf(path, source);
    pending.push(...follows);
    reach.unread.push(...unread);
    for (const { kind, loads, text } of loadersOf(path, source))
      for (const load of loads ?? seededLoaders[`${path} ${kind}`] ?? [])
        pending.push([load, text === true]);
  }
  return reach;
}

const entryFiles = (paths: string[]) => paths.map((path) => relative(root, path));
// The files each reviewed module load that names no file loads: the reach goes on from them.
const seededLoaders: Record<string, string[]> = {
  "server/surface-modules.ts import()": entryFiles(appEntries.surfaces),
  "server/first-reads.ts import()": entryFiles(appEntries.firstReads),
  "server/surface-child.ts new Worker": [appEntries.server],
};
const appReach = reachable([appEntries.server, appEntries.page, ...moduleScripts]);
const appCode = new Set([...appReach.code, ...appReach.text]);
// The app ships these as they are: a `?raw` import's module, and each style sheet or other file
// that the rows do not read as code, but a reviewed one.
const reviewedText: Record<string, string> = {
  "server/agent-guide.md":
    "the guide that the server serves, which names each route it documents; route-table.test.ts checks that each path is served",
};
const appText = [...appCode]
  .filter((path) => (appReach.text.has(path) || !isCode(path)) && !(path in reviewedText))
  .sort();
const textFindings = (path: string, source: string) =>
  pathsOf(source).map((found) => `${path} ships ${JSON.stringify(found)} as text, a served path`);
const isAppCode = (path: string) => appCode.has(path);

function renderedElements(): string[] {
  const names = new Set<string>();
  for (const path of appCode) {
    if (!/\.[jt]sx$/.test(path)) continue;
    const source = readFileSync(join(root, path), "utf8");
    const visit = (node: ts.Node) => {
      if (
        (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) &&
        ts.isIdentifier(node.tagName) &&
        /^[a-z]/.test(node.tagName.text)
      )
        names.add(node.tagName.text);
      ts.forEachChild(node, visit);
    };
    visit(ts.createSourceFile(path, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX));
  }
  for (const [, name] of readFileSync(join(root, appEntries.page), "utf8").matchAll(
    /<([a-z][\w-]*)/g
  ))
    if (name) names.add(name);
  return [...names].sort();
}

const elements = renderedElements();
const pathsIn = new Map<string, string[]>();
const pathsOf = (text: string) => {
  let paths = pathsIn.get(text);
  if (!paths) {
    paths = routePaths(text);
    pathsIn.set(text, paths);
  }
  return paths;
};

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
const sharedWords: { path: string; text: string; owner: string; count: number; reason: string }[] =
  [
    {
      path: "web/src/app.tsx",
      text: "experiments",
      owner: "value",
      count: 1,
      reason: "the scope type option, which names the contract's scope kind",
    },
    {
      path: "web/src/surfaces/overview/checkin.tsx",
      text: "experiments",
      owner: "data-checkin",
      count: 1,
      reason: "the check-in section's own data-checkin value",
    },
    {
      path: "web/src/surfaces/overview/index.tsx",
      text: "overview",
      owner: "className",
      count: 1,
      reason: "the page's CSS class",
    },
    {
      path: "web/src/surfaces/overview/page.tsx",
      text: "overview",
      owner: "className",
      count: 1,
      reason: "the page's CSS class",
    },
    {
      path: "web/src/surfaces/timeline/index.tsx",
      text: "timeline",
      owner: "className",
      count: 1,
      reason: "the page's CSS class",
    },
  ];
const stopWords = new Set(["a", "an", "and", "for", "in", "is", "of", "on", "or", "the", "to"]);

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

const buildOutputs = ["preview", ".preview-bundle", "dist", "web/dist", ".codegraph"];
const leftOut = (path: string) =>
  path.split("/").includes("node_modules") ||
  buildOutputs.some((output) => path === output || path.startsWith(`${output}/`));

function walk(directory: string): string[] {
  return readdirSync(join(root, directory), { recursive: true, withFileTypes: true }).flatMap(
    (entry) => {
      const path = relative(root, join(entry.parentPath, entry.name));
      if (leftOut(path)) return [];
      if (entry.isFile()) return [path];
      if (!entry.isSymbolicLink()) return [];
      const kind = statSync(join(root, path), { throwIfNoEntry: false });
      return kind?.isDirectory() ? walk(path) : kind?.isFile() ? [path] : [];
    }
  );
}

const walked = walk(".").sort();
const walkedCode = walked.filter(isCode);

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
  afterRouteStart?: boolean;
  attribute?: boolean;
  classes?: boolean;
  owner?: string;
}

interface FileStrings {
  literals: Literal[];
  built: { name: string; line: number }[];
  /** A whole script's syntax tree, which `stringsIn` counts on rather than parse the file again. */
  file?: ts.SourceFile;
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

type Place = Pick<Literal, "attribute" | "classes" | "owner">;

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
  const route = (node: ts.Expression) =>
    routeName(node) ?? (ts.isIdentifier(node) ? aliases.get(node.text) : undefined);
  const origin = /^(?:h*|(?:[a-z][a-z\d+.-]*:)?\/\/[^/\s?#]*|[\w.-]+:(?:\d+|h)h*)$/;
  const leadingRoute = (node: ts.Expression): string | undefined => {
    if (ts.isParenthesizedExpression(node)) return leadingRoute(node.expression);
    if (ts.isNewExpression(node) && node.expression.getText(file) === "URL" && node.arguments?.[0])
      return leadingRoute(node.arguments[0]);
    if (ts.isTemplateExpression(node)) {
      let before = node.head.text;
      for (const span of node.templateSpans) {
        const name = route(span.expression);
        if (name || !origin.test(before)) return origin.test(before) ? name : undefined;
        before += `h${span.literal.text}`;
      }
      return undefined;
    }
    if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.PlusToken)
      return (
        leadingRoute(node.left) ??
        (ts.isStringLiteralLike(node.left) && origin.test(node.left.text)
          ? route(node.right)
          : undefined)
      );
    return route(node);
  };
  const collectAliases = (node: ts.Node) => {
    if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.initializer) {
      const name = leadingRoute(node.initializer);
      if (name) aliases.set(node.name.text, name);
    }
    ts.forEachChild(node, collectAliases);
  };
  collectAliases(file);
  const strings: FileStrings = { literals: [], built: [], file };
  const joinedText = (node: ts.Expression): { text: string; substituted: boolean } => {
    if (ts.isParenthesizedExpression(node)) return joinedText(node.expression);
    if (ts.isStringLiteralLike(node)) return { text: node.text, substituted: false };
    if (ts.isTemplateExpression(node)) {
      const parts = node.templateSpans.map((span) => `h${span.literal.text}`);
      return { text: node.head.text + parts.join(""), substituted: true };
    }
    if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.PlusToken) {
      const [left, right] = [joinedText(node.left), joinedText(node.right)];
      return { text: left.text + right.text, substituted: left.substituted || right.substituted };
    }
    return { text: "h", substituted: true };
  };
  const appendedTo = (node: ts.Node): ts.Expression | undefined => {
    const start = ts.isTemplateHead(node) ? node.parent : node;
    if (!ts.isStringLiteralLike(start) && !ts.isTemplateExpression(start)) return undefined;
    const parent = start.parent;
    if (
      ts.isBinaryExpression(parent) &&
      parent.operatorToken.kind === ts.SyntaxKind.PlusToken &&
      parent.right === start
    )
      return parent.left;
    if (
      ts.isCallExpression(parent) &&
      parent.arguments[0] === start &&
      ts.isPropertyAccessExpression(parent.expression) &&
      parent.expression.name.text === "concat"
    )
      return parent.expression.expression;
    return undefined;
  };
  const afterRouteStart = (node: ts.Node) => {
    const span = node.parent;
    if ((ts.isTemplateMiddle(node) || ts.isTemplateTail(node)) && ts.isTemplateSpan(span)) {
      const template = span.parent;
      let before = template.head.text;
      for (const earlier of template.templateSpans) {
        if (earlier === span) break;
        before += `h${earlier.literal.text}`;
      }
      return origin.test(before);
    }
    const left = appendedTo(node);
    if (left === undefined) return false;
    const { text, substituted } = joinedText(left);
    return substituted && origin.test(text);
  };
  const push = (node: ts.Node, text: string, place: Place, joined = false) =>
    strings.literals.push({
      text,
      line: lineOf(node),
      joined,
      afterSubstitution: ts.isTemplateMiddle(node) || ts.isTemplateTail(node),
      afterRouteStart: afterRouteStart(node),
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
        visit(node.initializer, {
          attribute: true,
          classes: named(node, "className"),
          owner: node.name.getText(file),
        });
      return;
    }
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      node.expression.name.text === "setAttribute"
    ) {
      visit(node.expression, place);
      const [name, value, ...rest] = node.arguments;
      if (name) visit(name, {});
      const owner = name && ts.isStringLiteralLike(name) ? name.text : "setAttribute";
      if (value) visit(value, { attribute: true, classes: owner === "class", owner });
      for (const argument of rest) visit(argument, place);
      return;
    }
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      named(node.expression.expression, "classList")
    ) {
      visit(node.expression, place);
      for (const argument of node.arguments) visit(argument, { classes: true, owner: "classList" });
      return;
    }
    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
      named(node.left, "className")
    ) {
      visit(node.left, place);
      visit(node.right, { classes: true, owner: "className" });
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
        strings.literals.push({
          text: value,
          line,
          attribute: true,
          classes: name === "class",
          owner: name,
        });
    }
  }
  return strings;
}

function quotedStrings(source: string, decode: (quoted: string) => string): FileStrings {
  const literals: Literal[] = [];
  source.split("\n").forEach((line, index) => {
    for (const quoted of line.matchAll(/"(?:[^"\\]|\\.)*"|'[^']*'/g)) {
      const text = quoted[0].startsWith('"') ? decode(quoted[0]) : quoted[0].slice(1, -1);
      literals.push({ text, line: index + 1 });
    }
  });
  return { literals, built: [] };
}

const tomlString = (quoted: string) =>
  (Bun.TOML.parse(`value = ${quoted}`) as { value: string }).value;

function stringsOf(path: string, source: string): FileStrings {
  if (path.endsWith(".html")) return htmlStrings(source);
  if (path.endsWith(".json")) return quotedStrings(source, JSON.parse);
  if (path.endsWith(".toml")) return quotedStrings(source, tomlString);
  return scriptStrings(path, source);
}

// An empty file of each kind, parsed once: the language variant and the JavaScript and JSON flags
// that a parse of that kind gives. Together they tell apart each kind whose parse differs: a `.js`
// and a `.jsx` file parse alike, and a JSON parse of either sets the JSON flag.
const emptyOfKind = new Map<ts.ScriptKind, ts.SourceFile>();
const kindFlags = ts.NodeFlags.JavaScriptFile | ts.NodeFlags.JsonFile;

/**
 * The string literals of a file's syntax tree, counted by a walk of its own. It counts on the
 * collector's tree only if that tree is of this text, with the language variant and kind flags of
 * a parse of the kind the file's extension names; else it parses the file again, so the count never
 * shares with the collector a parse that differs from that kind's.
 */
function stringsIn(path: string, source: string, file?: ts.SourceFile): number {
  const extension = path.slice(path.lastIndexOf(".") + 1);
  const kind = scriptKinds[extension];
  if (kind === undefined) return /["']/.test(source) ? 1 : 0;
  let empty = emptyOfKind.get(kind);
  if (empty === undefined) {
    empty = ts.createSourceFile(`empty.${extension}`, "", ts.ScriptTarget.Latest, false, kind);
    emptyOfKind.set(kind, empty);
  }
  const shared =
    file?.text === source &&
    file.languageVariant === empty.languageVariant &&
    (file.flags & kindFlags) === (empty.flags & kindFlags);
  let count = 0;
  const visit = (node: ts.Node): void => {
    if (
      (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) &&
      node.moduleSpecifier !== undefined
    )
      return;
    if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword) return;
    if (ts.isStringLiteralLike(node) || ts.isTemplateLiteralToken(node)) count += 1;
    ts.forEachChild(node, visit);
  };
  visit(shared ? file : ts.createSourceFile(path, source, ts.ScriptTarget.Latest, true, kind));
  return count;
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
    const prefix = new RegExp(`${pathStart}${escaped}/$`);
    return ({ text, joined }) =>
      pathsOf(text).includes(value) || (joined === true && prefix.test(text));
  }
  const token = new RegExp(`(?<![\\w-])${escaped}(?![\\w-])`);
  if (commonWords.has(value)) {
    const attributeSelector = new RegExp(`\\[[\\w-]+=(["']?)${escaped}\\1\\]`);
    const element = `(?:${elements.join("|")})`;
    const classSelector = new RegExp(
      `(?:^|(?<=[\\s>+~,(\\])]|(?:^|[\\s>+~,(])${element}))\\.${escaped}(?![\\w-])`
    );
    const innerClassSelector = new RegExp(
      `(?<=[\\s>+~,(\\])]|[\\s>+~,(]${element})\\.${escaped}(?![\\w-])`
    );
    // Each test below finds the value in the text, so a text that does not hold it is passed over
    // before any of them runs.
    return ({ text, attribute, classes, afterSubstitution }) =>
      text.includes(value) &&
      (attributeSelector.test(text) ||
        (afterSubstitution ? innerClassSelector : classSelector).test(text) ||
        (attribute === true && text === value) ||
        (classes === true && /^[\w\s-]*$/.test(text) && token.test(text)));
  }
  // Prose is read only for a text that holds the value as a token.
  return ({ text }) => text.includes(value) && token.test(text) && !prose(text);
}

const values = exportedValues();
const rules = values.map((value) => ({ ...value, copies: copies(value.value) }));
const routeEntries = Object.entries(markers.apiRoutes);
const suffixes = routeEntries
  .flatMap(([name, path]) =>
    routeEntries
      .filter(([, prefix]) => path.startsWith(`${prefix}/`))
      .map(([after, prefix]) => ({
        name: `apiRoutes.${name}`,
        after: `apiRoutes.${after}`,
        starts: new RegExp(`^${RegExp.escape(path.slice(prefix.length))}(?![\\w.-])`),
        length: path.length - prefix.length,
        // A page's own address, such as `/timeline`, is also a route's rest after the guide.
        afterGuide: prefix === markers.apiRoutes.guide,
      }))
  )
  .sort((one, other) => other.length - one.length);

// Literals of app code that write out a path of another server, which the served-path rule reads
// as a path of this one. Each is reviewed here with the server it belongs to; the row below fails
// when its file no longer holds it, or when this server serves its path.
const otherServerPaths: { path: string; text: string; server: string }[] = [
  {
    path: "server/sources/mlflow.ts",
    text: "/api/2.0/mlflow/",
    server: "the MLflow tracking server's REST prefix, which the experiment record source reads",
  },
];

function findingsOf(path: string, { literals, built }: FileStrings): string[] {
  const findings: string[] = [];
  const shared = sharedWords.filter((entry) => entry.path === path);
  const sharedOf = (literal: Literal) =>
    shared.find(({ text, owner }) => text === literal.text && owner === literal.owner);
  const held = new Map<(typeof sharedWords)[number], number>();
  for (const literal of literals) {
    const entry = sharedOf(literal);
    if (entry) held.set(entry, (held.get(entry) ?? 0) + 1);
  }
  const exempt = (literal: Literal) => {
    const entry = sharedOf(literal);
    return entry !== undefined && held.get(entry) === entry.count;
  };
  for (const literal of literals) {
    for (const { name, value, copies } of rules) {
      if (copies(literal) && !(commonWords.has(value) && exempt(literal)))
        findings.push(`${path}:${literal.line} ${JSON.stringify(literal.text)} copies ${name}`);
    }
    const otherServer = otherServerPaths.some(
      (entry) => entry.path === path && entry.text === literal.text
    );
    if (isAppCode(path) && pathsOf(literal.text).length > 0 && !otherServer)
      findings.push(
        `${path}:${literal.line} ${JSON.stringify(literal.text)} writes out a served path`
      );
    const rest =
      literal.afterSubstitution && !literal.afterRouteStart
        ? undefined
        : suffixes.find(
            ({ starts, afterGuide }) =>
              (!afterGuide || literal.afterRouteStart === true) && starts.test(literal.text)
          );
    if (rest)
      findings.push(
        `${path}:${literal.line} ${JSON.stringify(literal.text)} writes the rest of ${rest.name} after ${rest.after}`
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
  const read = files.map((path) => {
    const source = readFileSync(join(root, path), "utf8");
    return { path, source, strings: stringsOf(path, source) };
  });
  expect([read.length, read.length > 0]).toEqual([count, true]);
  expect(
    read
      .filter(
        ({ path, source, strings }) =>
          strings.literals.length < stringsIn(path, source, strings.file)
      )
      .map(({ path }) => path)
  ).toEqual([]);
  expect(read.flatMap(({ path, strings }) => findingsOf(path, strings))).toEqual([]);
});

test("each path of another server that app code may write out is in its file and is no path this server serves", () => {
  const routes = routeEntries.map(([, route]) => route);
  const served = (found: string) =>
    routes.some(
      (route) =>
        found === route ||
        route.startsWith(`${found}/`) ||
        (route !== markers.apiRoutes.guide && found.startsWith(`${route}/`))
    );
  expect(otherServerPaths.length).toBeGreaterThan(0);
  expect(
    otherServerPaths.flatMap(({ path, text }) => {
      const source = readFileSync(join(root, path), "utf8");
      const held = stringsOf(path, source).literals.some((literal) => literal.text === text);
      const found = pathsOf(text);
      return [
        ...(held ? [] : [`${path} holds no literal ${JSON.stringify(text)}`]),
        ...(found.length > 0 ? [] : [`${JSON.stringify(text)} holds no path the rule reads`]),
        ...found.filter(served).map((path) => `${path} is a path this server serves`),
      ];
    })
  ).toEqual([]);
});

test("the rows and the package file list hold what a separate walk of the package finds, and the rows hold each code file but the definitions in one row", () => {
  const read = rows.flatMap(([, , files]) => files);
  expect(read.length).toBe(new Set(read).size);
  const missing = (found: string[], held: string[], where: string) => {
    const set = new Set(held);
    return found.filter((path) => !set.has(path)).map((path) => `${path} ${where}`);
  };
  const rowFiles = [...read, ...definitions];
  const listed = everyFile();
  const runner = (path: string) => !path.includes("/") && runnerFile(path);
  expect([
    ...missing(walkedCode, rowFiles, "is not in a row"),
    ...missing(rowFiles, walkedCode, "is in a row, but the walk did not find it"),
    ...missing(
      walked.filter((path) => !runner(path)),
      listed,
      "is not in the package file list"
    ),
    ...missing(listed, walked, "is in the package file list, but the walk did not find it"),
  ]).toEqual([]);
  const count = (pattern: RegExp) => walkedCode.filter((path) => pattern.test(path)).length;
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

test("app code is what the server build, the pages and the page's module script import, and it writes out no served path", () => {
  expect(appEntries.surfaces.length).toBeGreaterThan(3);
  expect(appEntries.pages.length).toBeGreaterThan(3);
  expect(appEntries.firstReads.length).toBeGreaterThan(0);
  expect(moduleScripts.length).toBeGreaterThan(0);
  expect(
    [appEntries.server, appEntries.page, ...moduleScripts, "server/http.ts", "web/src/app.tsx"]
      .concat(entryFiles([...appEntries.surfaces, ...appEntries.pages, ...appEntries.firstReads]))
      .concat("web/src/surfaces/pulls/table.tsx", "web/src/surfaces/change-effect/api.ts")
      .filter((path) => !appCode.has(path))
  ).toEqual([]);
  expect(appCode.size).toBeGreaterThan(150);
  expect([...appCode].filter((path) => /\.test\.tsx?$/.test(path))).toEqual([]);
  expect(appText).toEqual(expect.arrayContaining(["web/src/styles.css"]));
  expect(
    appText.flatMap((path) => textFindings(path, readFileSync(join(root, path), "utf8")))
  ).toEqual([]);
  for (const [path, reason] of Object.entries(reviewedText)) {
    const found = textFindings(path, readFileSync(join(root, path), "utf8"));
    expect([path, appCode.has(path), found.length > 0, reason.length > 0]).toEqual([
      path,
      true,
      true,
      true,
    ]);
  }
  const { health } = markers.apiRoutes;
  expect(textFindings("web/src/notes.md", `Read /api/secret, then ${health}.`)).toEqual([
    'web/src/notes.md ships "/api/secret" as text, a served path',
    `web/src/notes.md ships "${health}" as text, a served path`,
  ]);
  expect(
    names(copiesIn("web/src/surfaces/pulls/index.tsx", 'const probe = "/api/secret";'))
  ).toEqual(["path"]);
  expect(names(copiesIn("server/http.ts", 'if (path === "/api/secret") return;'))).toEqual([
    "path",
  ]);
  expect(
    names(copiesIn("web/src/app.tsx", `const probe = "${markers.apiRoutes.health}";`))
  ).toEqual(["apiRoutes.health", "path"]);
  expect(names(copiesIn(appEntries.page, '<script>fetch("/api/secret")</script>'))).toEqual([
    "path",
  ]);
  expect(copiesIn("server/http.ts", 'const prefix = "/api/";')).toEqual([]);
  expect(copiesIn("server/http.test.ts", 'const probe = "/api/secret";')).toEqual([]);
  expect(copiesIn("server/model/testdata/probe.json", '{ "probe": "/api/secret" }')).toEqual([]);
  expect(copiesIn("web/src/unimported.ts", 'const probe = "/api/secret";')).toEqual([]);
});

test("each module load in app code that names no file is reviewed, and each import names a file", () => {
  const unfollowed = [...appReach.code].filter(isScript).flatMap((path) =>
    loadersOf(path, readFileSync(join(root, path), "utf8"))
      .filter(({ loads }) => loads === undefined)
      .map(({ kind }) => `${path} ${kind}`)
  );
  expect([...new Set(unfollowed)].sort()).toEqual(Object.keys(seededLoaders).sort());
  expect(appReach.unread).toEqual([]);
  const routes = "web/src/routes.tsx";
  expect(loadersOf(routes, readFileSync(join(root, routes), "utf8"))).toEqual([
    { line: expect.any(Number), kind: "import.meta.glob", loads: entryFiles(appEntries.pages) },
  ]);
  const loads = (source: string) =>
    loadersOf("web/src/app.tsx", source).map(({ kind, loads }) => [kind, loads ?? "names no file"]);
  expect(loads("const page = await import(name);")).toEqual([["import()", "names no file"]]);
  expect(loads('const page = await import("./" + name);')).toEqual([["import()", "names no file"]]);
  expect(loads("const page = require(name);")).toEqual([["require()", "names no file"]]);
  expect(loads('new Worker(new URL("./worker.ts", import.meta.url));')).toEqual([
    ["new Worker", "names no file"],
  ]);
  expect(
    loads('new Worker(new URL("./routes.tsx", import.meta.url), { type: "module" });')
  ).toEqual([["new Worker", ["web/src/routes.tsx"]]]);
  expect(loads('new SharedWorker(new URL("routes.tsx", import.meta.url));')).toEqual([
    ["new SharedWorker", ["web/src/routes.tsx"]],
  ]);
  expect(loads("new SharedWorker(url);")).toEqual([["new SharedWorker", "names no file"]]);
  expect(loadersOf("web/src/app.tsx", 'new URL("./styles.css", import.meta.url);')).toEqual([
    { line: 1, kind: "new URL", loads: ["web/src/styles.css"], text: true },
  ]);
  expect(loads("new URL(name, import.meta.url);")).toEqual([["new URL", "names no file"]]);
  expect(loads('new URL("./routes.tsx", origin);')).toEqual([]);
  expect(loadersOf("server/http.ts", 'new URL("./testdata/a.json", import.meta.url);')).toEqual([]);
  expect(loads("import.meta.glob(pattern);")).toEqual([["import.meta.glob", "names no file"]]);
  expect(loads('import.meta.glob("./surfaces/*/missing.tsx");')).toEqual([
    ["import.meta.glob", "names no file"],
  ]);
  expect(loads('import.meta.glob(["./surfaces/*/index.tsx", "!./surfaces/a/index.tsx"]);')).toEqual(
    [["import.meta.glob", "names no file"]]
  );
  expect(loads('import.meta.glob("./surfaces/*/first-read.ts");')).toEqual([
    ["import.meta.glob", entryFiles(appEntries.firstReads)],
  ]);
  expect(loads('import.meta.glob("/src/surfaces/*/first-read.ts");')).toEqual([
    ["import.meta.glob", entryFiles(appEntries.firstReads)],
  ]);
  expect(loads('const page = await import("./pages"); require("./format-hours");')).toEqual([]);
});

test("an import with a Vite query reaches the file before the query, a raw import reaches it as text, and an import that names no file is refused", () => {
  const routes = "web/src/routes.tsx";
  const styles = "web/src/styles.css";
  const imports = [
    'import A from "./routes?worker";',
    'import B from "./routes.tsx?sharedworker";',
    'import C from "./routes?worker&inline";',
    'import D from "./routes?url";',
    'const E = await import("./routes?worker&url");',
    'import F from "./routes?raw";',
    'import "./styles.css";',
    'import G from "./styles.css?inline";',
    'import { H } from "@legion/design/ui";',
    'import I from "/src/routes.tsx?worker";',
    'import J from "./missing?worker";',
  ].join("\n");
  expect(importsOf("web/src/app.tsx", imports)).toEqual({
    follows: [
      [routes, false],
      [routes, false],
      [routes, false],
      [routes, false],
      [routes, false],
      [routes, true],
      [styles, false],
      [styles, false],
      [routes, false],
    ],
    unread: ['web/src/app.tsx imports "./missing?worker", which names no file the scan can read'],
  });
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
    `const compound = document.querySelector("p.${loadingClass}");`,
    `const after = document.querySelector("[open].${loadingClass}");`,
    `node.setAttribute("class", "${loadingClass}");`,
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
    "loadingClass",
    "loadingClass",
    "loadingClass",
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
  expect(copiesIn("planted.toml", 'quote = "\\U0001F600"')).toEqual([]);
  expect(names(copiesIn("planted.toml", 'url = "\\u002Fapi/timeline"'))).toEqual([
    "apiRoutes.timeline",
  ]);
});

test("a route path is found before punctuation, after a host and after a shell variable", () => {
  const { apiRoutes } = markers;
  const found = [
    `const a = "Read the roles from ${apiRoutes.timelineRoles}.";`,
    `const b = "See (${apiRoutes.timeline}), then go on.";`,
    `const c = "Ask ${apiRoutes.timelineSummary}; or ${apiRoutes.timelineSummary}#top";`,
    `const d = "$ACTIVITY_URL${apiRoutes.pulls}?repo=owner/name";`,
    `const e = "\${ACTIVITY_URL}${apiRoutes.pullsDetail}, then";`,
    `const f = "http://127.0.0.1:8790${apiRoutes.experiment}: the page";`,
  ].join("\n");
  expect(names(copiesIn("sentence.ts", found))).toEqual([
    "apiRoutes.timelineRoles",
    "apiRoutes.timeline",
    "apiRoutes.timelineSummary",
    "apiRoutes.pulls",
    "apiRoutes.pullsDetail",
    "apiRoutes.experiment",
  ]);
  const quiet = [
    `const a = "${apiRoutes.timeline}.json";`,
    `const b = "${apiRoutes.timeline}./other";`,
    `const c = "word${apiRoutes.timeline}";`,
    'const d = "Every route lives under /api/ on the server.";',
  ].join("\n");
  expect(copiesIn("sentence.ts", quiet)).toEqual([]);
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
    "const base = `http://localhost${apiRoutes.ask}`;",
    "const h = `${base}${path}`;",
    'const local = "http://127.0.0.1" + apiRoutes.overview;',
    "const i = `${local}/checkin`;",
    "const url = new URL(apiRoutes.changeEffect, origin);",
    "const j = `${url}/cases`;",
    "const port = `http://127.0.0.1:${serverPort}${apiRoutes.pulls}`;",
    "const k = port + suffix;",
  ].join("\n");
  // biome-ignore-end lint/suspicious/noTemplateCurlyInString: the source rows end here.
  expect(copiesIn("built.ts", built)).toEqual([
    'built.ts:1 "/merge?" writes the rest of apiRoutes.changeEffectMerge after apiRoutes.changeEffect',
    'built.ts:3 "/cases" writes the rest of apiRoutes.changeEffectCases after apiRoutes.changeEffect',
    'built.ts:6 "http://localhost/api/" copies apiRoutes.guide',
    'built.ts:11 "/checkin" writes the rest of apiRoutes.overviewCheckin after apiRoutes.overview',
    'built.ts:13 "/cases" writes the rest of apiRoutes.changeEffectCases after apiRoutes.changeEffect',
    "built.ts:1 builds a path from apiRoutes.changeEffect",
    "built.ts:3 builds a path from apiRoutes.changeEffect",
    "built.ts:4 builds a path from apiRoutes.overviewCheckin",
    "built.ts:5 builds a path from apiRoutes.timeline",
    "built.ts:7 builds a path from apiRoutes.timeline",
    "built.ts:9 builds a path from apiRoutes.ask",
    "built.ts:11 builds a path from apiRoutes.overview",
    "built.ts:13 builds a path from apiRoutes.changeEffect",
    "built.ts:15 builds a path from apiRoutes.pulls",
  ]);
  // biome-ignore lint/suspicious/noTemplateCurlyInString: the row is source text that writes a template.
  const whole = "const f = `http://localhost${apiRoutes.timeline}?${query}`;";
  expect(copiesIn("whole.ts", whole)).toEqual([]);
});

test("a string that starts with the rest of a route after another route is found", () => {
  // biome-ignore-start lint/suspicious/noTemplateCurlyInString: each row is source text that writes a template.
  const rest = [
    "const get = (route: string, suffix: string) => fetch(`http://localhost${route}${suffix}`);",
    'get(apiRoutes.timeline, "/roles");',
    'request("/status?id=" + id);',
    "const page = `/checkin/page?${query}`;",
    'if (url.pathname.endsWith("/skill-subagents")) return answer;',
  ].join("\n");
  // biome-ignore-end lint/suspicious/noTemplateCurlyInString: the source rows end here.
  expect(copiesIn("rest.test.ts", rest)).toEqual([
    'rest.test.ts:2 "/roles" writes the rest of apiRoutes.timelineRoles after apiRoutes.timeline',
    'rest.test.ts:3 "/status?id=" writes the rest of apiRoutes.askStatus after apiRoutes.ask',
    'rest.test.ts:4 "/checkin/page?" writes the rest of apiRoutes.overviewCheckinPage after apiRoutes.overview',
    'rest.test.ts:5 "/skill-subagents" writes the rest of apiRoutes.timelineSkillSubagents after apiRoutes.timeline',
  ]);
  // biome-ignore-start lint/suspicious/noTemplateCurlyInString: each row is source text that writes a template.
  const quiet = [
    'const detail = await get(apiRoutes.timelineRoles, "DEMO-9");',
    "const url = `${detail}${time}`;",
    "const response = await fetch(apiRoutes.pullsDetail);",
    "const total = response + offset;",
    'const other = ["/listing", "/rolesets", "/api/list"];',
  ].join("\n");
  // biome-ignore-end lint/suspicious/noTemplateCurlyInString: the source rows end here.
  expect(copiesIn("quiet.test.ts", quiet)).toEqual([]);
});

test("a template's text after a substitution that starts with the rest of a route is found, whatever the substitution holds", () => {
  // biome-ignore-start lint/suspicious/noTemplateCurlyInString: each row is source text that writes a template.
  const helper = [
    'import { apiRoutes } from "../../shared/routes";',
    "function routePrefix() { return apiRoutes.overviewCheckin; }",
    "const prefix = routePrefix();",
    "export const read = () => `${prefix}/page`;",
  ].join("\n");
  const reassigned = [
    'import { apiRoutes } from "../../shared/routes";',
    'let prefix = "";',
    "prefix = apiRoutes.overviewCheckin;",
    "export const read = () => `${prefix}/page`;",
  ].join("\n");
  const forms = [
    "const a = `${work ? apiRoutes.overviewWork : apiRoutes.overviewCheckin}/page`;",
    "const build = (p: string) => `${p}/page?${query}`;",
    "build(apiRoutes.overviewCheckin);",
    "const { overviewCheckin: base } = apiRoutes;",
    "const b = `${base}/page`;",
    'import { apiRoutes as routes } from "../shared/routes";',
    "const c = `${routes.overviewCheckin}/page`;",
    'const d = `${apiRoutes["overviewCheckin"]}/page`;',
    "const held = { base: apiRoutes.overviewCheckin };",
    "const e = `${held.base}/page`;",
    "const f = `${routeOf()}/page`;",
    "const g = `http://localhost:${port}${prefix}/page`;",
    "const h = `${origin}${prefix}/page`;",
    "const i = `localhost:${port}${prefix}/page`;",
    "const j = `//${host}${prefix}/page`;",
  ].join("\n");
  const quiet = [
    "const notes = `${dir}/notes.md`;",
    "const pages = `${dir}/pages/${name}`;",
    "const statuses = `${dir}/statuses`;",
    "const subpage = `${dir}/subpage`;",
    "const named = `${name}-page`;",
    "const status = `/proc/${pid}/status`;",
    "const branch = `demo-${number}/work`;",
  ].join("\n");
  // biome-ignore-end lint/suspicious/noTemplateCurlyInString: the source rows end here.
  const plus = [
    "const held = { base: apiRoutes.overviewCheckin };",
    'const g = held.base + "/page";',
  ].join("\n");
  const { overviewCheckin, overviewCheckinPage } = markers.apiRoutes;
  const page = overviewCheckinPage.slice(overviewCheckin.length);
  const rest = (where: string, text = page) =>
    `${where} ${JSON.stringify(text)} writes the rest of apiRoutes.overviewCheckinPage after apiRoutes.overviewCheckin`;
  expect({
    helper: copiesIn("web/src/helper.ts", helper),
    reassigned: copiesIn("web/src/reassigned.ts", reassigned),
    forms: copiesIn("forms.test.ts", forms),
    plus: copiesIn("plus.test.ts", plus),
    quiet: copiesIn("quiet.test.ts", quiet),
  }).toEqual({
    helper: [rest("web/src/helper.ts:4")],
    reassigned: [rest("web/src/reassigned.ts:4")],
    forms: [1, 2, 5, 7, 8, 10, 11, 12, 13, 14, 15].map((line) =>
      rest(`forms.test.ts:${line}`, line === 2 ? `${page}?` : page)
    ),
    plus: [rest("plus.test.ts:2")],
    quiet: [],
  });
});

test("a route's rest after the guide is found after a substitution or a join at a URL's start, whatever the substitution holds", () => {
  // biome-ignore-start lint/suspicious/noTemplateCurlyInString: each row is source text that writes a template.
  const found = [
    'import { apiRoutes } from "../../shared/routes";',
    "function apiBase() { return apiRoutes.guide; }",
    "export const a = () => `${apiBase()}/timeline/summary`;",
    "let base = apiBase();",
    "export const b = () => `${base}/timeline/summary?${query}`;",
    "export const c = (flag: boolean) => `${flag ? apiBase() : base}/timeline/summary`;",
    'export const d = () => apiBase() + "/timeline/summary";',
    "export const e = () => `http://localhost:${port}${apiBase()}/pulls?${query}`;",
    'export const f = () => apiBase().concat("/timeline/summary");',
    "export const g = () => apiBase() + `/timeline/summary?${query}`;",
  ].join("\n");
  const quiet = [
    "const branch = `demo-${number}/timeline/summary`;",
    "const notes = `${dir}/notes.md`;",
    'const local = "http://localhost" + "/timeline/summary";',
    'const plain = "/timeline/summary";',
    'const joined = "demo-" + number + "/timeline/summary";',
    "const page = `${origin}${timelineFirstRead.path}?${query}`;",
  ].join("\n");
  // biome-ignore-end lint/suspicious/noTemplateCurlyInString: the source rows end here.
  const rest = (line: number, text: string, route = "timelineSummary") =>
    `web/src/guide.ts:${line} ${JSON.stringify(text)} writes the rest of apiRoutes.${route} after apiRoutes.guide`;
  expect({
    found: copiesIn("web/src/guide.ts", found),
    quiet: copiesIn("quiet.test.ts", quiet),
  }).toEqual({
    found: [
      rest(3, "/timeline/summary"),
      rest(5, "/timeline/summary?"),
      rest(6, "/timeline/summary"),
      rest(7, "/timeline/summary"),
      rest(8, "/pulls?", "pulls"),
      rest(9, "/timeline/summary"),
      rest(10, "/timeline/summary?"),
    ],
    quiet: [],
  });
});

test("a file yields at least as many strings as its parse holds, and a file without one may yield none", () => {
  expect([
    stringsIn("value.ts", "export const value = 42;"),
    stringsIn("index.ts", 'export { value } from "./value";'),
    stringsIn("one.ts", 'const one = "one";'),
    stringsIn("plain.json", "42"),
  ]).toEqual([0, 0, 1, 0]);
  expect(stringsOf("value.ts", "export const value = 42;").literals).toEqual([]);
});

// Fails if the count takes the collector's tree when the collector parsed a `.js` file as JSON,
// which has the same language variant and JavaScript flag and holds one of its three strings.
test("the string count parses a script again when the collector's tree is a JSON parse of it", () => {
  const source = 'export const word = "plain";\nf("one", "two");';
  const parse = (kind: ts.ScriptKind) =>
    ts.createSourceFile("planted.js", source, ts.ScriptTarget.Latest, true, kind);
  expect({
    own: stringsIn("planted.js", source),
    sameKind: stringsIn("planted.js", source, parse(ts.ScriptKind.JS)),
    json: stringsIn("planted.js", source, parse(ts.ScriptKind.JSON)),
  }).toEqual({ own: 3, sameKind: 3, json: 3 });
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

test("each reviewed shared word is a common word that the file holds as a copy at its place, as often as reviewed", () => {
  for (const { path, text, owner, count, reason } of sharedWords) {
    expect([commonWords.has(text), reason.length > 0]).toEqual([true, true]);
    const { literals } = stringsOf(path, readFileSync(join(root, path), "utf8"));
    const held = literals.filter(
      (literal) =>
        literal.owner === owner &&
        rules.some(({ value, copies }) => value === text && copies(literal))
    );
    expect([path, held.length]).toEqual([path, count]);
  }
  const app = "web/src/app.tsx";
  const shared = sharedWords.find(({ path }) => path === app);
  expect(names(copiesIn(app, `const p = <p data-empty="${shared?.text}" />;`))).toEqual([
    "pullsExperimentEmpty.data-empty",
  ]);
  const twice = `const a = <option value="${shared?.text}" />;\nconst b = <option value="${shared?.text}" />;`;
  expect(copiesIn(app, twice)).toHaveLength(2);
});

test("the modules that define the values are exempt, and would be found otherwise", () => {
  for (const path of definitions) {
    expect(copiesIn(path, readFileSync(join(root, path), "utf8")).length).toBeGreaterThan(0);
  }
  expect(walkedCode).toEqual(expect.arrayContaining(definitions));
});
