// The source-module portion of a browser spec group's inputs: its import closure, and what each
// module of it reads by path (e2e/browser-reads.bzl). e2e/import-closure.bzl's action runs this
// file over the files it declares, `bun browser-imports.ts <request.json>`, and copies the closure
// into its output directory, which the group's targets take as data. Non-module inputs (fixtures,
// spawned programs, and built web assets) are declared separately.
import { copyFileSync, existsSync, mkdirSync, readdirSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, extname, join, relative, resolve } from "node:path";
import type * as TypeScript from "typescript";

// The action names the TypeScript module the declared install holds (//bazel/bun:typescript), by
// its path from the execution root. The Bun test harness resolves the workspace's own dependency.
const require = createRequire(import.meta.url);
const ts: typeof TypeScript = require(
  process.env.BROWSER_IMPORT_TYPESCRIPT
    ? resolve(process.env.BROWSER_IMPORT_TYPESCRIPT)
    : "typescript"
);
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
  function insideFunction(node: TypeScript.Node, name: string): boolean {
    for (let child: TypeScript.Node | undefined = node.parent; child; child = child.parent) {
      if (ts.isFunctionDeclaration(child) && child.name?.text === name) return true;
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
    // e2e/run-block-states.ts's `importRunSeeds` imports the `<name>.seeds.ts` beside a spec the
    // run's command line names, which that spec imports itself, so the module is in the closure
    // of every group that holds the spec, and in no other group's run.
    if (
      argument &&
      path.endsWith("/e2e/run-block-states.ts") &&
      insideFunction(node, "importRunSeeds")
    )
      return;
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

export type Stack = "stub" | "real";

/** The Playwright config and the processes its stack starts beside the specs: the stub stack's
 *  static server (the config's webServer command, run from packages/dispatch), or each Bun
 *  listener of the real stack's table. */
function stackRoots(e2e: string, stack: Stack, read: Read): string[] {
  const config = join(e2e, "playwright.config.ts");
  const configSource = read(config);
  if (configSource === undefined) throw new Error(`Missing Playwright config ${config}`);
  if (stack === "stub") return [config, join(dirname(e2e), stubRoot(configSource, config))];
  const listeners = join(e2e, "harness-listeners.ts");
  const listenerSource = read(listeners);
  if (listenerSource === undefined) throw new Error(`Missing harness listener table ${listeners}`);
  return [
    config,
    ...listenerRoots(listenerSource, listeners).map((specifier) => {
      const path = resolveModule(specifier, listeners, read);
      if (!path) throw new Error(`${listeners}: unresolved listener module ${specifier}`);
      return path;
    }),
  ];
}

/** The modules a spec group runs: its specs, the config and its stack's processes, and every module
 *  they import, transitively, as sorted absolute paths. */
export function groupClosure(
  e2e: string,
  specs: readonly string[],
  stack: Stack,
  read: Read,
  cache = new Map<string, string[]>()
): string[] {
  return moduleClosure([...stackRoots(e2e, stack, read), ...specs], read, cache, e2e);
}

/** Every module some group can run, each from packages/dispatch: the closure of every spec of
 *  this tree on both stacks, read from the checkout. */
export function harnessModules(e2e: string): string[] {
  const read: Read = (path) =>
    existsSync(path) && statSync(path).isFile() ? readFileSync(path, "utf8") : undefined;
  const specs = specsIn(e2e);
  if (!specs.length) throw new Error(`No browser specs found in ${e2e}`);
  const cache = new Map<string, string[]>();
  const modules = new Set([
    ...groupClosure(e2e, specs, "stub", read, cache),
    ...groupClosure(e2e, specs, "real", read, cache),
  ]);
  return [...modules].map((path) => relative(dirname(e2e), path)).sort();
}

/** What e2e/import-closure.bzl asks of its action, in the JSON file it writes. */
export interface ClosureRequest {
  /** The directory, from the root, that holds the harness's e2e/ and the specs: packages/dispatch. */
  readonly directory: string;
  readonly stack: Stack;
  /** The group's specs, from the directory. */
  readonly specs: readonly string[];
  /** What a module reads by path beside its imports (e2e/browser-reads.bzl): the module from the
   *  directory, and each file it reads from the root. */
  readonly reads: Readonly<Record<string, readonly string[]>>;
  /** Each file the action declares: its path from the root, and its path from the execution root. */
  readonly files: Readonly<Record<string, string>>;
  /** The output directory, from the execution root. */
  readonly out: string;
}

/** The files a group's targets hold, each from the root under root: its import closure and what
 *  each module of the closure reads by path. */
export function groupInputs(request: ClosureRequest, root: string, read: Read): string[] {
  const packageDir = join(root, request.directory);
  const closure = groupClosure(
    join(packageDir, "e2e"),
    request.specs.map((spec) => join(packageDir, spec)),
    request.stack,
    read
  );
  const inputs = new Set<string>();
  for (const path of closure) {
    inputs.add(relative(root, path));
    for (const file of request.reads[relative(packageDir, path)] ?? []) inputs.add(file);
  }
  return [...inputs].sort();
}

/** The action's work, from the execution root: copies the group's inputs into the output directory
 *  at their paths from the root, and returns those paths. */
export function writeGroupInputs(request: ClosureRequest, root: string): string[] {
  // The walk reads the files the action declares and no other, sandboxed or not: an import of any
  // other file is unresolved and fails the action, so the output never rests on an undeclared file.
  const sources = new Map<string, string | undefined>();
  const read: Read = (path) => {
    const name = relative(root, path);
    if (!sources.has(name)) {
      const file = request.files[name];
      sources.set(name, file === undefined ? undefined : readFileSync(join(root, file), "utf8"));
    }
    return sources.get(name);
  };
  const inputs = groupInputs(request, root, read);
  for (const path of inputs) {
    const file = request.files[path];
    if (file === undefined)
      throw new Error(`${path} is read by the closure but is no input of the action`);
    const target = join(root, request.out, path);
    mkdirSync(dirname(target), { recursive: true });
    copyFileSync(join(root, file), target);
  }
  return inputs;
}

if (import.meta.main) {
  const [requestPath] = process.argv.slice(2);
  if (!requestPath) throw new Error("usage: bun browser-imports.ts <request.json>");
  writeGroupInputs(JSON.parse(readFileSync(requestPath, "utf8")) as ClosureRequest, process.cwd());
}
