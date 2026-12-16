// Generate the source-module portion of browser test inputs:
//   bun packages/dispatch/e2e/browser-imports.ts
// Non-module inputs (fixtures, spawned programs, and built web assets) are declared separately.
import { existsSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import type * as TypeScript from "typescript";

// The override permits generation from an existing TypeScript installation without modifying the
// checkout. Normal installs and the Bun test harness resolve the workspace's own dependency.
const require = createRequire(import.meta.url);
const ts: typeof TypeScript = require(process.env.BROWSER_IMPORT_TYPESCRIPT ?? "typescript");
type Read = (path: string) => string | undefined;

/** The compiler options a module of the package resolves its imports under. */
export type OptionsOf = (path: string) => TypeScript.CompilerOptions;

/** The package's own resolution when no program is given: tsconfig.base.json's module settings. */
export const bundler: TypeScript.CompilerOptions = {
  module: ts.ModuleKind.ESNext,
  moduleResolution: ts.ModuleResolutionKind.Bundler,
};

/** Each program's options as the resolver takes them, with TypeScript's own resolution cache:
 *  a manifest resolves thousands of imports, and without the cache each one probes its candidate
 *  files again. A cache answers for one tree of files and one program, so it is kept per reader
 *  (renderManifest makes one for each render) and per options object (programOptions gives each
 *  program one). */
const resolvers = new WeakMap<
  Read,
  WeakMap<
    TypeScript.CompilerOptions,
    { options: TypeScript.CompilerOptions; cache: TypeScript.ModuleResolutionCache }
  >
>();

/** The file `specifier` names from the module `from`, as TypeScript resolves it under `options`,
 *  with what Bun's loader also takes: JavaScript and JSON modules, and a `.ts` extension written
 *  in the specifier. Undefined where TypeScript resolves it to nothing or to a library it finds
 *  through node_modules (a workspace package, which its own label declares). */
export function resolveModule(
  specifier: string,
  from: string,
  read: Read,
  options: TypeScript.CompilerOptions = bundler
): string | undefined {
  let byOptions = resolvers.get(read);
  if (byOptions === undefined) {
    byOptions = new WeakMap();
    resolvers.set(read, byOptions);
  }
  let resolver = byOptions.get(options);
  if (resolver === undefined) {
    const taken = {
      ...options,
      allowJs: true,
      allowImportingTsExtensions: true,
      resolveJsonModule: true,
    };
    resolver = {
      options: taken,
      cache: ts.createModuleResolutionCache(process.cwd(), (name) => name, taken),
    };
    byOptions.set(options, resolver);
  }
  const { resolvedModule } = ts.resolveModuleName(
    specifier,
    from,
    resolver.options,
    { fileExists: (path) => read(path) !== undefined, readFile: read },
    resolver.cache
  );
  if (!resolvedModule || resolvedModule.isExternalLibraryImport) return undefined;
  return resolvedModule.resolvedFileName;
}

/** The compiler options of the program each module belongs to: the programs the package's
 *  tsconfig.json references (web/'s app, test and scripts programs and e2e/), each with the files
 *  its own tsconfig takes, as tsc -b reads them. A module none of them takes resolves under the
 *  e2e program's options, which the browser tests themselves run under. */
export function programOptions(packageDir: string): OptionsOf {
  const host: TypeScript.ParseConfigFileHost = {
    ...ts.sys,
    onUnRecoverableConfigFileDiagnostic: (diagnostic) => {
      throw new Error(ts.flattenDiagnosticMessageText(diagnostic.messageText, "\n"));
    },
  };
  const parse = (config: string) => {
    const parsed = ts.getParsedCommandLineOfConfigFile(config, {}, host);
    if (!parsed) throw new Error(`${config} does not parse`);
    return parsed;
  };
  const solution = join(packageDir, "tsconfig.json");
  const programs = (parse(solution).projectReferences ?? []).map((reference) => {
    const config = ts.resolveProjectReferencePath(reference);
    const parsed = parse(config);
    return { config, files: new Set(parsed.fileNames), options: parsed.options };
  });
  const e2e = programs.find((program) => program.config === join(packageDir, "e2e/tsconfig.json"));
  if (!e2e) throw new Error(`${solution} references no e2e/tsconfig.json`);
  return (path) => (programs.find((program) => program.files.has(path)) ?? e2e).options;
}

// A computed module path is accepted only inside a callback that Playwright runs in the browser
// (page.evaluate, evaluateHandle): delivery.e2e.ts imports the page's own ECharts chunk there,
// by a URL read from the page, and that chunk is part of the declared web build. Refuse every
// other computed path until its possible sources have been accounted for.
export function dependencies(source: string, path: string): string[] {
  const file = ts.createSourceFile(
    path,
    source,
    ts.ScriptTarget.Latest,
    true,
    path.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );
  const result: string[] = [];
  function runsInBrowser(node: TypeScript.CallExpression): boolean {
    if (node.expression.kind !== ts.SyntaxKind.ImportKeyword) return false;
    for (let child: TypeScript.Node = node; child.parent; child = child.parent) {
      const parent = child.parent;
      if (
        (ts.isArrowFunction(child) || ts.isFunctionExpression(child)) &&
        ts.isCallExpression(parent) &&
        parent.arguments[0] === child &&
        ts.isPropertyAccessExpression(parent.expression) &&
        ["evaluate", "evaluateHandle"].includes(parent.expression.name.text)
      )
        return true;
    }
    return false;
  }
  function addCall(node: TypeScript.CallExpression): void {
    const argument = node.arguments[0];
    if (
      argument &&
      (ts.isStringLiteral(argument) || ts.isNoSubstitutionTemplateLiteral(argument))
    ) {
      result.push(argument.text);
      return;
    }
    // A callback passed to Playwright's page.evaluate or evaluateHandle runs in the browser, so
    // its import() loads a module the served page offers, which every group declares as the
    // web build. Nothing in this process reads such a path.
    if (argument && runsInBrowser(node)) return;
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

/** The harness's own package name, which tsconfig.base.json's `paths` maps into e2e/: an import of
 *  it that does not resolve there would read as a workspace library and be passed over. */
const harnessPackage = "@legion/dispatch-e2e/";

export function moduleClosure(
  roots: string[],
  read: Read,
  cache = new Map<string, string[]>(),
  optionsOf: OptionsOf = () => bundler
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
          const dependency = resolveModule(specifier, path, read, optionsOf(path));
          if (dependency) {
            direct.push(dependency);
            continue;
          }
          // A workspace package or a runtime module (bun:test, node:fs): its own label declares it.
          if (!specifier.startsWith(".") && !specifier.startsWith(harnessPackage)) continue;
          throw new Error(`${path}: TypeScript resolves no module for ${specifier}`);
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
  // Each file once: the resolver asks whether a candidate exists many times over.
  const files = new Map<string, string | undefined>();
  const read: Read = (path) => {
    if (!files.has(path))
      files.set(
        path,
        existsSync(path) && statSync(path).isFile() ? readFileSync(path, "utf8") : undefined
      );
    return files.get(path);
  };
  const cache = new Map<string, string[]>();
  const optionsOf = programOptions(packageDir);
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
    const path = resolveModule(specifier, listeners, read, optionsOf(listeners));
    if (!path) throw new Error(`${listeners}: unresolved listener module ${specifier}`);
    return path;
  });
  moduleClosure([config, stub, ...real, ...specs], read, cache, optionsOf);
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
    """Return source modules for these specs and the stub or real stack.

    A spec this manifest does not name yet (one added since it was last generated) gets the whole
    harness, //packages/dispatch:e2e_shared_inputs, beside itself: the package still loads, and its
    group's inputs hold everything the spec could read, so a cached pass cannot stand on an edit
    it reads. e2e/__tests__/browser-imports.test.ts fails until the manifest is generated again
    (bun packages/dispatch/e2e/browser-imports.ts), which narrows the group to the spec's imports.
    """
    if stack not in ["stub", "real"]:
        fail("Unknown browser stack: " + stack)
    seen = {}
    pending = []
    known = [spec for spec in specs if spec in E2E_SPECS]
    unknown = [spec for spec in specs if spec not in E2E_SPECS]
    roots = _E2E_STUB_ROOTS if stack == "stub" else _E2E_REAL_ROOTS
    for root in ["e2e/playwright.config.ts"] + roots + known:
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
    if unknown:
        return sorted(seen.keys()) + sorted(unknown) + ["//packages/dispatch:e2e_shared_inputs"]
    return sorted(seen.keys())
`;
  return out;
}

if (import.meta.main) {
  const e2e = dirname(fileURLToPath(import.meta.url));
  writeFileSync(join(e2e, "browser-imports.bzl"), renderManifest(e2e));
}
