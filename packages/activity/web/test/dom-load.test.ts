import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import ts from "typescript";
import {
  bunTestExtensions,
  bunTestForms,
  everyFile,
  root,
  runByBun,
} from "../../shared/package-files.fixture";

// zrender, which echarts loads, reads window, document and self when it loads and keeps whether it
// runs in a browser, a worker or Node.
const readsDocumentOnLoad =
  /^(?:@base-ui\/|@floating-ui\/react|react-dom\/client$|@testing-library\/react$|echarts(?:\/|$)|zrender(?:\/|$))/;
const loaders = {
  js: "jsx",
  jsx: "jsx",
  mjs: "js",
  cjs: "js",
  ts: "ts",
  mts: "ts",
  cts: "ts",
  tsx: "tsx",
} as const;
type Loader = (typeof loaders)[keyof typeof loaders];
const loaderOf = (path: string): Loader | undefined =>
  loaders[path.slice(path.lastIndexOf(".") + 1).toLowerCase() as keyof typeof loaders];
const scriptKinds = {
  js: ts.ScriptKind.JS,
  jsx: ts.ScriptKind.JSX,
  ts: ts.ScriptKind.TS,
  tsx: ts.ScriptKind.TSX,
} as const;
const transpilers = new Map<Loader, Bun.Transpiler>();
const domHelper = Bun.resolveSync("./dom", import.meta.dir);

type Load = { specifier: string; next?: string } | { refused: string };

function resolved(specifier: string, from: string): Load {
  if (!specifier.startsWith(".") && !specifier.startsWith("@legion/")) return { specifier };
  const next = Bun.resolveSync(specifier, dirname(from));
  return loaderOf(next) === undefined ? { specifier } : { specifier, next };
}

/** Each `import()` and `require()` the top level runs before it calls `registerDom`. */
function earlyCalls(file: string, text: string, loader: Loader): Load[] {
  const source = ts.createSourceFile(
    file,
    text,
    ts.ScriptTarget.Latest,
    false,
    scriptKinds[loader]
  );
  const registers = new Set<string>();
  for (const statement of source.statements) {
    if (!ts.isImportDeclaration(statement) || !ts.isStringLiteral(statement.moduleSpecifier))
      continue;
    const bindings = statement.importClause?.namedBindings;
    const names =
      bindings !== undefined && ts.isNamedImports(bindings)
        ? bindings.elements.filter(
            ({ name, propertyName }) => (propertyName ?? name).text === "registerDom"
          )
        : [];
    if (
      names.length > 0 &&
      Bun.resolveSync(statement.moduleSpecifier.text, dirname(file)) === domHelper
    )
      for (const { name } of names) registers.add(name.text);
  }
  const calls: Load[] = [];
  let registered = false;
  const visit = (node: ts.Node): void => {
    if (registered || ts.isFunctionLike(node)) return;
    ts.forEachChild(node, visit);
    if (!ts.isCallExpression(node)) return;
    const callee = node.expression;
    if (ts.isIdentifier(callee) && registers.has(callee.text)) registered = true;
    else if (
      callee.kind === ts.SyntaxKind.ImportKeyword ||
      (ts.isIdentifier(callee) && callee.text === "require")
    ) {
      const [specifier] = node.arguments;
      if (specifier !== undefined && ts.isStringLiteralLike(specifier))
        calls.push(resolved(specifier.text, file));
      else {
        const line = source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
        calls.push({
          refused: `line ${line} loads a module the check cannot name before registerDom: ${node.getText(source)}`,
        });
      }
    }
  };
  for (const statement of source.statements) visit(statement);
  return calls;
}

/** What a module loads before its own code goes past `registerDom`. */
function loadsOf(file: string, text: string): Load[] {
  const loader = loaderOf(file);
  if (loader === undefined) throw new Error(`no loader for ${file}`);
  let transpiler = transpilers.get(loader);
  if (transpiler === undefined) {
    transpiler = new Bun.Transpiler({ loader });
    transpilers.set(loader, transpiler);
  }
  const statics = transpiler
    .scanImports(text)
    .filter(({ kind }) => kind === "import-statement")
    .map(({ path }) => resolved(path, file));
  return /\b(?:import|require)\s*\(/.test(text)
    ? [...statics, ...earlyCalls(file, text, loader)]
    : statics;
}

const loaded = new Map<string, Load[]>();
function loadsOnDisk(file: string): Load[] {
  let loads = loaded.get(file);
  if (loads === undefined) {
    loads = loadsOf(file, readFileSync(file, "utf8"));
    loaded.set(file, loads);
  }
  return loads;
}

function documentReads(start: string, text?: string): string[] {
  const chains: string[] = [];
  const first = join(root, start);
  const via = new Map<string, string[]>([[first, [start]]]);
  const pending = [first];
  for (let file = pending.shift(); file !== undefined; file = pending.shift()) {
    const chain = via.get(file) ?? [];
    const loads = file === first && text !== undefined ? loadsOf(file, text) : loadsOnDisk(file);
    for (const load of loads) {
      if ("refused" in load) chains.push([...chain, load.refused].join(" -> "));
      else if (readsDocumentOnLoad.test(load.specifier))
        chains.push([...chain, load.specifier].join(" -> "));
      else if (load.next !== undefined && !via.has(load.next)) {
        via.set(load.next, [...chain, relative(root, load.next)]);
        pending.push(load.next);
      }
    }
  }
  return chains;
}

test("no test file loads a module that reads the document when it loads before its DOM", () => {
  const tests = everyFile().filter(runByBun);
  expect(tests).toContain(relative(root, import.meta.path));
  const early = Object.fromEntries(
    tests.flatMap((path) => {
      const [chain] = documentReads(path);
      return chain === undefined ? [] : [[path, chain]];
    })
  );
  expect(early).toEqual({});
});

test("the scan follows a page module through the design system and to echarts, and passes over a later import", () => {
  expect(
    documentReads("web/src/receipt.tsx").some((chain) =>
      /^web\/src\/receipt\.tsx -> .* -> @base-ui\//.test(chain)
    )
  ).toBe(true);
  expect(documentReads("web/src/surfaces/timeline/minimap.tsx")).toContain(
    "web/src/surfaces/timeline/minimap.tsx -> echarts/core"
  );
  expect(documentReads("web/test/dom.ts")).toEqual([]);
});

test("the scan reads every file name that bun test runs", () => {
  const forms = [".test", "_test", ".spec", "_spec"];
  expect(bunTestForms).toEqual(forms);
  expect(bunTestExtensions.toSorted()).toEqual(Object.keys(loaders).toSorted());
  const run = forms.flatMap((form) => Object.keys(loaders).map((ext) => `web/a${form}.${ext}`));
  expect(run).toHaveLength(32);
  expect([...run, "web/A.SPEC.TSX", "web/.a.test.ts"].filter((path) => !runByBun(path))).toEqual(
    []
  );
  expect(
    [
      "web/a.test.json",
      "web/a.test.d.ts",
      "web/a-test.ts",
      "web/a.tests.ts",
      "web/a.test.ts.bak",
      "web/.cache/a.test.ts",
      ".cache/a.test.ts",
    ].filter(runByBun)
  ).toEqual([]);
});

test("the scan follows a top-level import() until registerDom, and refuses one it cannot name", () => {
  const probe = "web/src/probe.test.tsx";
  const dom = `import { registerDom } from "../test/dom";`;
  const design = `"@legion/design/ui"`;
  const early = (...lines: string[]) =>
    documentReads(probe, lines.join("\n")).some((chain) =>
      /^web\/src\/probe\.test\.tsx -> .* -> @base-ui\//.test(chain)
    );
  expect(early(dom, `await import(${design});`, `await registerDom("/");`)).toBe(true);
  expect(early(`require(${design});`)).toBe(true);
  expect(
    early("async function registerDom() {}", "await registerDom();", `await import(${design});`)
  ).toBe(true);
  expect(early(dom, `await registerDom("/");`, `await import(${design});`)).toBe(false);
  expect(early(dom, `test("later", async () => {`, `  await import(${design});`, "});")).toBe(
    false
  );
  expect(
    documentReads(probe, [dom, `const name = ${design};`, "await import(name);"].join("\n"))
  ).toEqual([
    `${probe} -> line 3 loads a module the check cannot name before registerDom: import(name)`,
  ]);
});
