// Generate the source-module portion of browser test inputs:
//   bun packages/dispatch/e2e/browser-imports.ts
// Non-module inputs (fixtures, spawned programs, and built web assets) are declared separately.
import { existsSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, extname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import type * as TypeScript from "typescript";

// The override permits generation from an existing TypeScript installation without modifying the
// checkout. Normal installs and the Bun test harness resolve the workspace's own dependency.
const require = createRequire(import.meta.url);
const ts: typeof TypeScript = require(process.env.BROWSER_IMPORT_TYPESCRIPT ?? "typescript");
type Read = (path: string) => string | undefined;

const extensions = [".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs", ".json"];
const substitutions: Record<string, string[]> = {
  ".js": [".ts", ".tsx", ".js", ".jsx"],
  ".jsx": [".tsx", ".jsx"],
  ".mjs": [".mts", ".mjs"],
  ".cjs": [".cts", ".cjs"],
};

export function resolveModule(specifier: string, from: string, read: Read): string | undefined {
  const base = resolve(dirname(from), specifier);
  const ext = extname(base);
  const candidates = substitutions[ext]
    ? substitutions[ext].map((suffix) => base.slice(0, -ext.length) + suffix)
    : [
        base,
        ...extensions.map((suffix) => base + suffix),
        ...extensions.map((suffix) => join(base, `index${suffix}`)),
      ];
  return candidates.find((candidate) => read(candidate) !== undefined);
}

// The two imports in delivery.e2e.ts run inside page.evaluate, where `chunk` is a URL read from
// the page. The target is the already-declared web_dist, not a module in the test's filesystem.
// Refuse every other computed path until its possible sources have been accounted for.
export function dependencies(source: string, path: string): string[] {
  const file = ts.createSourceFile(
    path,
    source,
    ts.ScriptTarget.Latest,
    true,
    path.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );
  const result: string[] = [];
  function addCall(node: TypeScript.CallExpression): void {
    const argument = node.arguments[0];
    if (
      argument &&
      (ts.isStringLiteral(argument) || ts.isNoSubstitutionTemplateLiteral(argument))
    ) {
      result.push(argument.text);
      return;
    }
    if (
      path.endsWith("/delivery.e2e.ts") &&
      argument &&
      ts.isIdentifier(argument) &&
      argument.text === "chunk" &&
      node.expression.kind === ts.SyntaxKind.ImportKeyword
    ) {
      // Limit the exception to the two callbacks that read the page's loaded ECharts chunk.
      let loop = false;
      let callback: TypeScript.Node | undefined;
      let owner = "";
      let parent: TypeScript.Node | undefined = node.parent;
      while (parent && !ts.isSourceFile(parent)) {
        if (
          ts.isForOfStatement(parent) &&
          parent.expression.getText(file) === "chunks" &&
          parent.initializer.getText(file) === "const chunk"
        )
          loop = true;
        if (ts.isCallExpression(parent) && parent.expression.getText(file) === "page.evaluate")
          callback = parent.arguments[0];
        if (ts.isFunctionDeclaration(parent) && parent.name) owner = parent.name.text;
        parent = parent.parent;
      }
      let knownChunkSource = false;
      function findChunkSource(child: TypeScript.Node): void {
        if (
          ts.isVariableDeclaration(child) &&
          child.name.getText(file) === "chunks" &&
          child.initializer
        ) {
          const expression = child.initializer.getText(file).replace(/\s+/g, "");
          knownChunkSource =
            expression ===
            String.raw`performance.getEntriesByType("resource").map((resource)=>resource.name).filter((name)=>/\/assets\/echarts-parts-[\w-]+\.js$/.test(name))`;
        }
        ts.forEachChild(child, findChunkSource);
      }
      if (callback) findChunkSource(callback);
      if (loop && callback && knownChunkSource && ["chartReading", "chartColours"].includes(owner))
        return;
    }
    const where = file.getLineAndCharacterOfPosition(node.getStart(file));
    throw new Error(
      `${path}:${where.line + 1}: unaccounted dynamic module path: ${node.getText(file)}`
    );
  }
  function visit(node: TypeScript.Node): void {
    if (
      (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) &&
      node.moduleSpecifier &&
      ts.isStringLiteral(node.moduleSpecifier)
    )
      result.push(node.moduleSpecifier.text);
    if (
      ts.isImportEqualsDeclaration(node) &&
      ts.isExternalModuleReference(node.moduleReference) &&
      node.moduleReference.expression &&
      ts.isStringLiteral(node.moduleReference.expression)
    )
      result.push(node.moduleReference.expression.text);
    if (
      ts.isCallExpression(node) &&
      (node.expression.kind === ts.SyntaxKind.ImportKeyword ||
        (ts.isIdentifier(node.expression) && node.expression.text === "require"))
    )
      addCall(node);
    if (
      ts.isCallExpression(node) &&
      ts.isCallExpression(node.expression) &&
      ts.isIdentifier(node.expression.expression) &&
      node.expression.expression.text === "createRequire"
    )
      addCall(node);
    // These helpers name child Bun programs, rather than importing them into this process.
    // The listener table is selected separately for real-stack targets below.
    if (
      !path.endsWith("/harness-listeners.ts") &&
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "script"
    ) {
      const argument = node.arguments[0];
      if (!argument || !ts.isStringLiteral(argument))
        throw new Error(`${path}: unaccounted script path`);
      if (/\.(?:[cm]?js|tsx?)$/.test(argument.text)) result.push(`./${argument.text}`);
    }
    // A file URL in e2e can name a child process (read-back and proxy cases). Spec URLs such as
    // harness-real-broker's selection sentinel are not loaded as modules by their caller.
    if (
      !path.endsWith("/playwright.config.ts") &&
      path.includes("/e2e/") &&
      ts.isNewExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "URL"
    ) {
      const argument = node.arguments?.[0];
      if (
        argument &&
        ts.isStringLiteral(argument) &&
        argument.text.startsWith("./") &&
        /\.(?:[cm]?js|tsx?)$/.test(argument.text) &&
        !/\.(?:e2e|spec)\.ts$/.test(argument.text)
      )
        result.push(argument.text);
    }
    // Playwright config loads setup, teardown and reporters by file path, not imports.
    if (
      path.endsWith("/playwright.config.ts") &&
      ts.isPropertyAssignment(node) &&
      ["globalSetup", "globalTeardown", "reporter"].includes(node.name.getText(file))
    ) {
      function configPaths(child: TypeScript.Node): void {
        if (ts.isStringLiteral(child) && child.text.startsWith(".")) result.push(child.text);
        ts.forEachChild(child, configPaths);
      }
      configPaths(node.initializer);
    }
    ts.forEachChild(node, visit);
  }
  visit(file);
  return result;
}

// harness-listeners builds Bun argv with script("..."); the other script calls are shell programs
// and are not JavaScript module roots. Read the table rather than maintaining a second listener list.
export function listenerRoots(source: string, path: string): string[] {
  const file = ts.createSourceFile(path, source, ts.ScriptTarget.Latest, true);
  const roots: string[] = [];
  function visit(node: TypeScript.Node): void {
    if (ts.isPropertyAssignment(node) && node.name.getText(file) === "argv") {
      if (!ts.isArrayLiteralExpression(node.initializer))
        throw new Error(`${path}: unaccounted listener argv`);
      const [command, entry] = node.initializer.elements;
      if (!command || !ts.isStringLiteral(command))
        throw new Error(`${path}: unaccounted listener command`);
      if (
        command.text === "bun" &&
        (!entry ||
          !ts.isCallExpression(entry) ||
          !ts.isIdentifier(entry.expression) ||
          entry.expression.text !== "script")
      ) {
        throw new Error(`${path}: unaccounted Bun listener argv`);
      }
    }
    if (
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "script"
    ) {
      const argument = node.arguments[0];
      if (!argument || !ts.isStringLiteral(argument))
        throw new Error(`${path}: unaccounted listener script`);
      if (/\.(?:[cm]?js|tsx?)$/.test(argument.text)) roots.push(`./${argument.text}`);
    }
    ts.forEachChild(node, visit);
  }
  visit(file);
  if (!roots.length) throw new Error(`${path}: no listener modules found`);
  return roots;
}

// The config's webServer command runs from packages/dispatch, not from e2e/.
export function stubRoot(source: string, path: string): string {
  const file = ts.createSourceFile(path, source, ts.ScriptTarget.Latest, true);
  const roots: string[] = [];
  function visit(node: TypeScript.Node): void {
    if (ts.isPropertyAssignment(node) && node.name.getText(file) === "command") {
      if (!ts.isStringLiteral(node.initializer))
        throw new Error(`${path}: unaccounted webServer command`);
      const match = /^bun (e2e\/[^\s]+\.(?:[cm]?js|tsx?))$/.exec(node.initializer.text);
      if (!match)
        throw new Error(`${path}: unaccounted webServer command ${node.initializer.text}`);
      roots.push(match[1]);
    }
    ts.forEachChild(node, visit);
  }
  visit(file);
  if (roots.length !== 1)
    throw new Error(`${path}: expected one webServer command, found ${roots.length}`);
  return roots[0];
}

export function moduleClosure(
  roots: string[],
  read: Read,
  cache = new Map<string, string[]>(),
  e2e?: string
): string[] {
  const seen = new Set<string>();
  const pending = [...roots];
  while (pending.length) {
    const path = pending.pop()!;
    if (seen.has(path)) continue;
    let direct = cache.get(path);
    if (direct === undefined) {
      const source = read(path);
      if (source === undefined) throw new Error(`Missing module ${path}`);
      direct = [];
      if (!path.endsWith(".json")) {
        for (const specifier of dependencies(source, path)) {
          // The e2e workspace is also addressable by its package alias in tsconfig.base.json.
          // Other package imports use Bun's install and the existing workspace labels.
          const alias = "@legion/dispatch-e2e/";
          if (specifier.startsWith(alias)) {
            if (!e2e) throw new Error(`${path}: no e2e root for ${specifier}`);
            const dependency = resolveModule(
              `./${specifier.slice(alias.length)}`,
              join(e2e, "_"),
              read
            );
            if (!dependency) throw new Error(`${path}: unresolved e2e module ${specifier}`);
            direct.push(dependency);
            continue;
          }
          if (!specifier.startsWith(".")) continue;
          const dependency = resolveModule(specifier, path, read);
          if (!dependency) throw new Error(`${path}: unresolved relative module ${specifier}`);
          direct.push(dependency);
        }
      }
      cache.set(path, direct);
    }
    seen.add(path);
    pending.push(...direct);
  }
  return [...seen].sort();
}

function specsIn(dir: string): string[] {
  const result: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    if (entry.isDirectory()) {
      if (
        ![
          "__tests__",
          "node_modules",
          "test-results",
          "playwright-report",
          "__recordings__",
          "__screenshots__",
        ].includes(entry.name)
      )
        result.push(...specsIn(join(dir, entry.name)));
    } else if (entry.isFile() && /\.(?:e2e|spec)\.ts$/.test(entry.name))
      result.push(join(dir, entry.name));
  }
  return result.sort();
}

export function renderManifest(e2e: string): string {
  const packageDir = dirname(e2e);
  const read: Read = (path) =>
    existsSync(path) && statSync(path).isFile() ? readFileSync(path, "utf8") : undefined;
  const cache = new Map<string, string[]>();
  const label = (path: string): string => {
    const name = relative(packageDir, path);
    if (name.startsWith("../envoy/internal/dispatch/pmdoc/"))
      return "//packages/envoy/internal/dispatch/pmdoc:reads_dispatch";
    if (name.startsWith("../"))
      throw new Error(`Module outside packages/dispatch requires a Bazel label: ${path}`);
    return name;
  };
  const specs = specsIn(e2e);
  if (!specs.length) throw new Error(`No browser specs found in ${e2e}`);
  const config = join(e2e, "playwright.config.ts");
  const listeners = join(e2e, "harness-listeners.ts");
  const configSource = read(config);
  const listenerSource = read(listeners);
  if (configSource === undefined || listenerSource === undefined)
    throw new Error("Missing Playwright config or harness listener table");
  const stub = join(packageDir, stubRoot(configSource, config));
  const real = listenerRoots(listenerSource, listeners).map((specifier) => {
    const path = resolveModule(specifier, listeners, read);
    if (!path) throw new Error(`${listeners}: unresolved listener module ${specifier}`);
    return path;
  });
  moduleClosure([config, stub, ...real, ...specs], read, cache, e2e);
  // Several pmdoc paths map to one existing filegroup; union their edges.
  const graph = new Map<string, Set<string>>();
  for (const [path, direct] of cache) {
    const name = label(path);
    let edges = graph.get(name);
    if (!edges) {
      edges = new Set();
      graph.set(name, edges);
    }
    for (const dependency of direct) edges.add(label(dependency));
  }
  const specNames = specs.map(label);
  let out = `# Generated by bun packages/dispatch/e2e/browser-imports.ts; do not edit.\n# Source modules only; other runtime inputs are declared separately.\n\nE2E_SPECS = ${JSON.stringify(specNames, null, 4)}\n\n_E2E_IMPORTS = {\n`;
  for (const name of [...graph.keys()].sort()) {
    out += `    ${JSON.stringify(name)}: ${JSON.stringify([...graph.get(name)!].sort())},\n`;
  }
  out += `}\n\n`;
  out += `_E2E_STUB_ROOTS = ${JSON.stringify([label(stub)])}\n_E2E_REAL_ROOTS = ${JSON.stringify(real.map(label))}\n\n`;
  out += `def e2e_modules(specs, stack):
    """Return source modules for these specs and the stub or real stack."""
    if stack not in ["stub", "real"]:
        fail("Unknown browser stack: " + stack)
    seen = {}
    pending = []
    for spec in specs:
        if spec not in E2E_SPECS:
            fail("Unknown browser spec: " + spec)
    roots = _E2E_STUB_ROOTS if stack == "stub" else _E2E_REAL_ROOTS
    for root in ["e2e/playwright.config.ts"] + roots + specs:
        if root not in seen:
            seen[root] = True
            pending.append(root)
    # Every pass visits at least one previously unseen vertex. The graph is finite and cycles
    # cannot enqueue a vertex twice; the bound is therefore sufficient even for a cyclic graph.
    for _ in range(len(_E2E_IMPORTS)):
        if not pending:
            break
        following = []
        for path in pending:
            for dep in _E2E_IMPORTS[path]:
                if dep not in seen:
                    seen[dep] = True
                    following.append(dep)
        pending = following
    if pending:
        fail("Browser import graph did not converge")
    return sorted(seen.keys())
`;
  return out;
}

if (import.meta.main) {
  const e2e = dirname(fileURLToPath(import.meta.url));
  writeFileSync(join(e2e, "browser-imports.bzl"), renderManifest(e2e));
}
