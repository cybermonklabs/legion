import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { createRequire } from "node:module";
import { dirname, join, relative, resolve } from "node:path";
import type * as TypeScript from "typescript";

import { fileReads, MAY_READ_FILES, workspaceName } from "./web-unit-reads";

const require = createRequire(import.meta.url);
const ts: typeof TypeScript = require(
  process.env.BROWSER_IMPORT_TYPESCRIPT
    ? resolve(process.env.BROWSER_IMPORT_TYPESCRIPT)
    : "typescript"
);
type Read = (path: string) => string | undefined;

type Scan = TypeScript.ParseConfigHost["readDirectory"];

export type OptionsOf = (path: string) => TypeScript.CompilerOptions;

export const bundler: TypeScript.CompilerOptions = {
  module: ts.ModuleKind.ESNext,
  moduleResolution: ts.ModuleResolutionKind.Bundler,
};

const resolvers = new WeakMap<
  Read,
  WeakMap<
    TypeScript.CompilerOptions,
    { options: TypeScript.CompilerOptions; cache: TypeScript.ModuleResolutionCache }
  >
>();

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
      noDtsResolution: true,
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

interface Programs {
  readonly optionsOf: OptionsOf;
  readonly programOf: (path: string) => number;
  readonly options: readonly TypeScript.CompilerOptions[];
}

function programs(e2e: string, read: Read, scan: Scan): Programs {
  const host: TypeScript.ParseConfigFileHost = {
    useCaseSensitiveFileNames: ts.sys.useCaseSensitiveFileNames,
    getCurrentDirectory: () => e2e,
    fileExists: (path) => read(path) !== undefined,
    readFile: read,
    readDirectory: (root, extensions, excludes, includes, depth) =>
      scan(root, extensions, excludes, includes, depth).filter((path) => read(path) !== undefined),
    onUnRecoverableConfigFileDiagnostic: (diagnostic) => {
      throw new Error(ts.flattenDiagnosticMessageText(diagnostic.messageText, "\n"));
    },
  };
  const parse = (config: string) => {
    const parsed = ts.getParsedCommandLineOfConfigFile(config, {}, host);
    if (!parsed) throw new Error(`${config} does not parse`);
    const errors = parsed.errors.filter((diagnostic) => diagnostic.code !== 18003);
    if (errors.length)
      throw new Error(
        errors
          .map(
            (diagnostic) =>
              `${config}: ${ts.flattenDiagnosticMessageText(diagnostic.messageText, "\n")}`
          )
          .join("\n")
      );
    return parsed;
  };
  const harness = parse(join(e2e, "tsconfig.json"));
  const parsed = [
    harness,
    ...(harness.projectReferences ?? []).map((reference) =>
      parse(ts.resolveProjectReferencePath(reference))
    ),
  ].map((program) => ({ files: new Set(program.fileNames), options: program.options }));
  const programOf = (path: string) =>
    Math.max(
      0,
      parsed.findIndex((program) => program.files.has(path))
    );
  return {
    optionsOf: (path) => parsed[programOf(path)].options,
    programOf,
    options: parsed.map((program) => program.options),
  };
}

export function programOptions(e2e: string, read: Read): OptionsOf {
  return programs(e2e, read, (root, extensions, excludes, includes, depth) =>
    ts.sys.readDirectory(root, extensions, excludes, includes, depth)
  ).optionsOf;
}

interface UnitWalk {
  readonly workspaces: ReadonlyMap<string, string>;
  readonly computedImports: (path: string) => readonly string[];
}

export function dependencies(
  source: string,
  path: string,
  unit?: UnitWalk,
  runtimeOnly = unit !== undefined
): string[] {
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
    if (unit && argument && ts.isTemplateExpression(argument) && argument.head.text.includes("?")) {
      result.push(argument.head.text);
      return;
    }
    const computed = unit?.computedImports(path);
    if (computed?.length) {
      result.push(...computed);
      return;
    }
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
      ts.isStringLiteral(node.moduleSpecifier) &&
      !(
        runtimeOnly &&
        (ts.isImportDeclaration(node) ? node.importClause?.isTypeOnly : node.isTypeOnly)
      )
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
    if (
      !unit &&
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
    if (
      !path.endsWith("/playwright.config.ts") &&
      (path.includes("/e2e/") || unit) &&
      ts.isNewExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "URL"
    ) {
      const argument = node.arguments?.[0];
      if (
        argument &&
        ts.isStringLiteral(argument) &&
        (argument.text.startsWith("./") || (unit && argument.text.startsWith("../"))) &&
        (!unit || node.arguments?.[1]?.getText(file) === "import.meta.url") &&
        /\.(?:[cm]?js|tsx?)$/.test(argument.text) &&
        !/\.(?:e2e|spec)\.ts$/.test(argument.text)
      )
        result.push(argument.text);
    }
    if (unit && ts.isCallExpression(node) && node.arguments.length > 1) {
      const name = ts.isPropertyAccessExpression(node.expression)
        ? node.expression.name.text
        : node.expression.getText(file);
      const [base, ...parts] = node.arguments;
      if (
        (name === "join" || name === "resolve") &&
        ["import.meta.dir", "import.meta.dirname"].includes(base?.getText(file) ?? "") &&
        parts.every(ts.isStringLiteral) &&
        /\.(?:[cm]?js|tsx?)$/.test(parts[parts.length - 1]?.text ?? "")
      ) {
        result.push(`./${parts.map((part) => part.text).join("/")}`);
      }
    }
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

function listenerRoots(source: string, path: string): string[] {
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

function stubRoot(source: string, path: string): string {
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

const harnessPackage = "@legion/dispatch-e2e/";

function workspaceModule(
  specifier: string,
  directory: string,
  read: Read
): readonly [module: string, manifest: string] {
  const manifest = join(directory, "package.json");
  const source = read(manifest);
  if (!source) throw new Error(`Missing workspace manifest ${manifest}`);
  const pkg = JSON.parse(source) as { exports?: unknown; main?: string; module?: string };
  const name = workspaceName(specifier);
  const subpath = specifier === name ? "." : `./${specifier.slice(name.length + 1)}`;
  function target(value: unknown): string | undefined {
    if (typeof value === "string") return value;
    if (value !== null && typeof value === "object") {
      const conditions = value as Record<string, unknown>;
      for (const condition of ["bun", "browser", "import", "default"]) {
        const entry = target(conditions[condition]);
        if (entry !== undefined) return entry;
      }
    }
    return undefined;
  }
  let entry: string | undefined;
  if (pkg.exports === undefined) {
    entry = subpath === "." ? (pkg.module ?? pkg.main ?? "./index") : subpath;
  } else {
    const exports = pkg.exports as Record<string, unknown>;
    if (
      typeof exports === "object" &&
      exports !== null &&
      Object.keys(exports).some((key) => key.startsWith("."))
    ) {
      entry = target(exports[subpath]);
      if (entry === undefined) {
        for (const [key, value] of Object.entries(exports)) {
          const [head, tail] = key.split("*");
          if (
            head !== undefined &&
            tail !== undefined &&
            subpath.startsWith(head) &&
            subpath.endsWith(tail)
          ) {
            entry = target(value)?.replace(
              "*",
              subpath.slice(head.length, subpath.length - tail.length)
            );
            if (entry !== undefined) break;
          }
        }
      }
    } else if (subpath === ".") {
      entry = target(pkg.exports);
    }
  }
  if (entry === undefined) throw new Error(`${manifest} does not export ${specifier} to Bun`);
  const exact = join(directory, entry);
  const file =
    read(exact) === undefined
      ? resolveModule(entry.startsWith(".") ? entry : `./${entry}`, manifest, read)
      : exact;
  if (file === undefined)
    throw new Error(`${manifest}: ${specifier} names missing module ${entry}`);
  return [file, manifest];
}

export interface ImportCache {
  get(path: string): string[] | undefined;
  set(path: string, direct: string[]): void;
}

// The modules the module at path imports. When specifiers is given, each specifier the module names
// is added to it, without a web unit walk's query.
function directImports(
  path: string,
  read: Read,
  optionsOf: OptionsOf,
  unit: UnitWalk | undefined,
  runtimeOnly: boolean,
  specifiers?: Set<string>
): string[] {
  const source = read(path);
  if (source === undefined) throw new Error(`Missing module ${path}`);
  const direct: string[] = [];
  if (unit ? !/\.(?:[cm]?[jt]sx?)$/.test(path) : path.endsWith(".json")) return direct;
  for (const named of dependencies(source, path, unit, runtimeOnly)) {
    const specifier = unit ? (named.split("?", 1)[0] ?? named) : named;
    specifiers?.add(specifier);
    const workspace = unit?.workspaces.get(workspaceName(specifier));
    if (workspace !== undefined) {
      direct.push(...workspaceModule(specifier, workspace, read));
      continue;
    }
    const dependency = resolveModule(specifier, path, read, optionsOf(path));
    if (dependency) {
      direct.push(dependency);
      continue;
    }
    if (unit && specifier.startsWith(".")) {
      const exact = join(dirname(path), specifier);
      const file = [exact, `${exact}.mjs`].find((candidate) => read(candidate) !== undefined);
      if (file !== undefined) {
        direct.push(file);
        continue;
      }
    }
    if (unit && specifier.startsWith("@legion/")) {
      throw new Error(`${path}: no workspace declared for ${specifier}`);
    }
    if (!specifier.startsWith(".") && !specifier.startsWith(harnessPackage)) continue;
    throw new Error(`${path}: TypeScript resolves no module for ${specifier}`);
  }
  return direct;
}

export function moduleClosure(
  roots: string[],
  read: Read,
  cache: ImportCache = new Map<string, string[]>(),
  optionsOf: OptionsOf = () => bundler,
  unit?: UnitWalk,
  runtimeOnly = unit !== undefined
): string[] {
  const seen = new Set<string>();
  const pending = [...roots];
  while (pending.length) {
    const path = pending.pop();
    if (path === undefined) break;
    if (seen.has(path)) continue;
    let direct = cache.get(path);
    if (direct === undefined) {
      direct = directImports(path, read, optionsOf, unit, runtimeOnly);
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

function stackRoots(e2e: string, stack: Stack, read: Read, optionsOf: OptionsOf): string[] {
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
      const path = resolveModule(specifier, listeners, read, optionsOf(listeners));
      if (!path) throw new Error(`${listeners}: unresolved listener module ${specifier}`);
      return path;
    }),
  ];
}

export function groupClosure(
  e2e: string,
  specs: readonly string[],
  stack: Stack,
  read: Read,
  cache: ImportCache = new Map<string, string[]>(),
  optionsOf = programOptions(e2e, read)
): string[] {
  return moduleClosure(
    [...stackRoots(e2e, stack, read, optionsOf), ...specs],
    read,
    cache,
    optionsOf
  );
}

export function harnessModules(e2e: string): string[] {
  const files = new Map<string, string | undefined>();
  const read: Read = (path) => {
    if (!files.has(path))
      files.set(
        path,
        existsSync(path) && statSync(path).isFile() ? readFileSync(path, "utf8") : undefined
      );
    return files.get(path);
  };
  const specs = specsIn(e2e);
  if (!specs.length) throw new Error(`No browser specs found in ${e2e}`);
  const cache = new Map<string, string[]>();
  const optionsOf = programOptions(e2e, read);
  const modules = new Set([
    ...groupClosure(e2e, specs, "stub", read, cache, optionsOf),
    ...groupClosure(e2e, specs, "real", read, cache, optionsOf),
  ]);
  return [...modules].map((path) => relative(dirname(e2e), path)).sort();
}

export interface ClosureRequest {
  readonly directory: string;
  readonly stack: "none" | "runtime";
  readonly specs: readonly string[];
  readonly reads: Readonly<Record<string, readonly string[]>>;
  readonly roots?: readonly string[];
  readonly workspaces?: Readonly<Record<string, string>>;
  readonly unit_reads?: Readonly<Record<string, readonly string[]>>;
  readonly dynamic_readers?: readonly string[];
  readonly files: Readonly<Record<string, string>>;
  readonly out: string;
}

function closureInputs(
  closure: readonly string[],
  reads: Readonly<Record<string, readonly string[]>>,
  root: string,
  packageDir: string
): string[] {
  const inputs = new Set<string>();
  for (const path of closure) {
    inputs.add(relative(root, path));
    for (const file of reads[relative(packageDir, path)] ?? []) inputs.add(file);
  }
  return [...inputs].sort();
}

// With stack "none", a web unit walk of the request's roots over its files alone, with no index: the
// walk a shard's group closure makes when the index offers no module's imports. With stack "runtime",
// the rig's runtime imports and the files they read by path.
export function groupInputs(request: ClosureRequest, root: string, read: Read): string[] {
  const packageDir = join(root, request.directory);
  if (request.stack === "none") {
    const config: UnitConfig = {
      roots: request.roots ?? [],
      workspaces: request.workspaces ?? {},
      unit_reads: request.unit_reads ?? {},
      dynamic_readers: request.dynamic_readers ?? [],
    };
    const view = unitView(Object.keys(request.files));
    return unitInputs(config, request.specs, root, packageDir, read, view, new Map());
  }
  const specs = request.specs.map((spec) => join(packageDir, spec));
  const closure = moduleClosure(specs, read, undefined, undefined, undefined, true);
  return closureInputs(closure, request.reads, root, packageDir);
}

export function writeGroupInputs(request: ClosureRequest, root: string): string[] {
  const sources = new Map<string, string | undefined>();
  const read: Read = (path) => {
    const name = relative(root, path);
    if (!sources.has(name)) {
      const file = entryOf(request.files, name);
      sources.set(name, file === undefined ? undefined : readFileSync(join(root, file), "utf8"));
    }
    return sources.get(name);
  };
  const inputs = groupInputs(request, root, read);
  for (const path of inputs) {
    const file = entryOf(request.files, path);
    if (file === undefined)
      throw new Error(`${path} is read by the closure but is no input of the action`);
    if (request.stack === "runtime") continue;
    const target = join(root, request.out, path);
    mkdirSync(dirname(target), { recursive: true });
    copyFileSync(join(root, file), target);
  }
  if (request.stack === "runtime") writeFileSync(join(root, request.out), `${inputs.join("\n")}\n`);
  return inputs;
}

const UNIT_MODULE = /\.(?:[cm]?[jt]sx?)$/;

export interface UnitConfig {
  readonly roots: readonly string[];
  readonly workspaces: Readonly<Record<string, string>>;
  readonly unit_reads: Readonly<Record<string, readonly string[]>>;
  readonly dynamic_readers: readonly string[];
}

// The names of the files a web unit walk sees. Besides reading a file, the walk asks whether a name
// is among them and which of them are under a directory.
interface UnitView {
  has(name: string): boolean;
  contentsOf(directory: string): string[];
}

function unitView(names: Iterable<string>): UnitView {
  const sorted = [...new Set(names)].sort();
  const known = new Set(sorted);
  return {
    has: (name) => known.has(name),
    contentsOf(directory) {
      const prefix = directory ? `${directory}/` : "";
      return sorted.filter((name) => name.startsWith(prefix));
    },
  };
}

function unitWalk(config: UnitConfig, root: string, packageDir: string, view: UnitView): UnitWalk {
  const dynamic = new Set(config.dynamic_readers);
  return {
    workspaces: new Map(
      Object.entries(config.workspaces).map(([name, dir]) => [name, join(root, dir)])
    ),
    computedImports(path) {
      const module = relative(packageDir, path);
      if (!dynamic.has(module)) return [];
      return (config.unit_reads[module] ?? []).flatMap((named) => {
        const name = relative(root, resolve(packageDir, named));
        const files = named.endsWith("/") ? view.contentsOf(name) : view.has(name) ? [name] : [];
        return files
          .filter((file) => UNIT_MODULE.test(file) && !file.endsWith(".d.ts"))
          .map((file) => `./${relative(dirname(path), join(root, file))}`);
      });
    },
  };
}

// A web unit shard's inputs: the closure of its tests and preloads, and the files its modules read by
// path. Each read must be declared in web/test-reads.bzl or be one of the closure's own files.
function unitInputs(
  config: UnitConfig,
  specs: readonly string[],
  root: string,
  packageDir: string,
  read: Read,
  view: UnitView,
  cache: ImportCache
): string[] {
  const walk = unitWalk(config, root, packageDir, view);
  const declared = config.unit_reads;
  const dynamic = new Set(config.dynamic_readers);
  const roots = [
    ...specs.map((spec) => join(packageDir, spec)),
    ...config.roots.flatMap((preload) => {
      if (!preload.startsWith("@")) return [join(packageDir, preload)];
      const workspace = walk.workspaces.get(workspaceName(preload));
      if (workspace === undefined) throw new Error(`No workspace declared for preload ${preload}`);
      return [...workspaceModule(preload, workspace, read)];
    }),
  ];
  const closure = moduleClosure(roots, read, cache, () => bundler, walk);
  const inputs = new Set(closure.map((file) => relative(root, file)));
  const imported = new Set(inputs);
  const errors: string[] = [];
  for (const path of closure) {
    const module = relative(packageDir, path);
    const paths = entryOf(declared, module);
    const files = new Set<string>();
    for (const pathRead of paths ?? []) {
      const name = relative(root, resolve(packageDir, pathRead));
      const matching = pathRead.endsWith("/")
        ? view.contentsOf(name)
        : view.has(name)
          ? [name]
          : [];
      if (!matching.length) errors.push(`${module}: declared input ${pathRead} matches no file`);
      for (const file of matching) files.add(file);
    }
    if (UNIT_MODULE.test(path)) {
      const source = read(path);
      if (source !== undefined && MAY_READ_FILES.test(source)) {
        if (paths === undefined) {
          errors.push(`${module}: declare its filesystem or process inputs in web/test-reads.bzl`);
        }
        for (const found of fileReads(ts, source, path, packageDir, walk.workspaces)) {
          if ("unresolved" in found) {
            if (!dynamic.has(module)) errors.push(`${module}: cannot resolve ${found.unresolved}`);
            continue;
          }
          const name = relative(root, found.path);
          if (name.startsWith("../")) continue;
          if (found.listing) {
            const required = view.contentsOf(name);
            const missing = required.filter((entry) => !files.has(entry));
            if (required.length === 0 || missing.length > 0) {
              const needed = missing.length ? missing.join(", ") : "declared directory contents";
              errors.push(`${module}: listing ${name} needs ${needed}`);
            }
          } else if (!files.has(name) && !imported.has(name)) {
            errors.push(`${module}: ${name} is not among its declared reads or imports`);
          }
        }
      }
    }
    for (const file of files) inputs.add(file);
  }
  if (errors.length > 0) throw new Error(`Web unit inputs:\n  ${errors.join("\n  ")}`);
  return [...inputs].sort();
}

const MODULE = /\.(?:[cm]?[jt]sx?|json)$/;

// The index resolves each module with a resolver cache of its own. Classic resolution can answer
// differently from a cache that earlier modules filled, so a module reuses the index only under these.
const CACHE_FREE_RESOLUTION = new Set([
  ts.ModuleResolutionKind.Bundler,
  ts.ModuleResolutionKind.Node10,
  ts.ModuleResolutionKind.Node16,
  ts.ModuleResolutionKind.NodeNext,
]);

const ROOT = "<root>";

// A probe above the root counts how deep the sandbox sits, and no file of a group is there.
const underRoot = (name: string) => name !== ".." && !name.startsWith("../");

// A name above the root that names no file under any root: a file directly in a directory above it,
// or a file in a node_modules directory above it, for a root with no node_modules directory in its
// path. A walk that asked about any other name above its root can answer otherwise in another root.
const ABOVE_EVERY_ROOT = /^(?:\.\.\/)+(?:node_modules\/|[^/]+$)/;

// TypeScript takes every module under a node_modules directory for a package's, so a walk in such a
// root answers otherwise than a walk in a root without one.
const inNodeModules = (root: string) => root.split("/").includes("node_modules");

// A file's entry in a table read from JSON. A name such as __proto__ or constructor is a file's name
// there, not a property of every object.
function entryOf<T>(table: Readonly<Record<string, T>>, name: string): T | undefined {
  return Object.hasOwn(table, name) ? table[name] : undefined;
}

function sharedReader(root: string, files: Readonly<Record<string, string>>): Read {
  const texts = new Map<string, string | undefined>();
  return (path) => {
    const name = relative(root, path);
    if (!texts.has(name)) {
      const file = entryOf(files, name);
      texts.set(name, file === undefined ? undefined : readFileSync(join(root, file), "utf8"));
    }
    return texts.get(name);
  };
}

function writeSources(files: Readonly<Record<string, string>>, root: string, out: string): void {
  const sources: Record<string, readonly [number, string | null]> = Object.create(null);
  for (const [name, file] of Object.entries(files)) {
    const path = join(root, file);
    const stat = statSync(path);
    sources[name] = [
      stat.mode & 0o7777,
      stat.isDirectory() ? null : readFileSync(path).toString("base64"),
    ];
  }
  writeFileSync(join(root, out), JSON.stringify(sources));
}

function listingKey(root: string, ...scanned: unknown[]): string {
  return JSON.stringify(scanned, (_, value) =>
    typeof value === "string" && (value === root || value.startsWith(`${root}/`))
      ? ROOT + value.slice(root.length)
      : value
  );
}

interface Trace {
  readonly touched: Set<string>;
  readonly probes: Set<string>;
}

function traced(read: Read, trace: Trace): Read {
  return (path) => {
    const source = read(path);
    (source === undefined ? trace.probes : trace.touched).add(path);
    return source;
  };
}

export interface IndexEntry {
  readonly program: number;
  readonly direct: readonly string[];
  readonly touched: readonly string[];
  readonly probes: readonly string[];
}

export interface ClosureIndex {
  readonly directory: string;
  readonly reads: Readonly<Record<string, readonly string[]>>;
  readonly read_files: readonly string[];
  readonly listings: Readonly<Record<string, readonly string[]>>;
  readonly options: readonly string[];
  readonly modules: Readonly<Record<string, IndexEntry>>;
}

// A by-path read that is a directory has no content: reading or copying it fails as on main.
export type Sources = Readonly<Record<string, readonly [mode: number, content: string | null]>>;

export interface IndexRequest {
  readonly directory: string;
  readonly files: Readonly<Record<string, string>>;
  readonly reads: Readonly<Record<string, readonly string[]>>;
  readonly read_files: readonly string[];
  readonly index: string;
  readonly sources: string;
}

export function writeIndex(request: IndexRequest, root: string): void {
  const packageDir = join(root, request.directory);
  const e2e = join(packageDir, "e2e");
  const read = sharedReader(root, request.files);
  const listings: Record<string, string[]> = {};
  const shared = programs(e2e, read, (directory, extensions, excludes, includes, depth) => {
    const found = ts.sys.readDirectory(directory, extensions, excludes, includes, depth);
    listings[listingKey(root, directory, extensions, excludes, includes, depth)] = found.map(
      (path) => relative(root, path)
    );
    return found;
  });
  const modules: Record<string, IndexEntry> = {};
  for (const name of Object.keys(request.files).sort()) {
    if (!MODULE.test(name)) continue;
    const path = join(root, name);
    const trace: Trace = { touched: new Set(), probes: new Set() };
    let direct: string[];
    try {
      direct = directImports(path, traced(read, trace), shared.optionsOf, undefined, false);
    } catch {
      continue;
    }
    const names = (paths: Iterable<string>) => [...paths].map((file) => relative(root, file));
    modules[name] = {
      program: shared.programOf(path),
      direct: names(direct),
      touched: names(trace.touched),
      // A package import looks for node_modules in every directory up to /, so the probes above the
      // root count how deep the sandbox sits. No spec is there, and a group action whose index
      // differs between sandboxes misses its cache: keep only the probes under the root.
      probes: names(trace.probes).filter(underRoot),
    };
  }
  const index: ClosureIndex = {
    directory: request.directory,
    reads: request.reads,
    read_files: request.read_files,
    listings,
    options: shared.options.map((options) => listingKey(root, options)),
    modules,
  };
  writeFileSync(join(root, request.index), JSON.stringify(index));
  writeSources(request.files, root, request.sources);
}

export interface UnitIndexEntry {
  readonly direct: readonly string[];
  readonly probes: readonly string[];
  // The directories, as name prefixes, whose contents the walk took.
  readonly listed: readonly string[];
}

export interface UnitIndex {
  readonly directory: string;
  readonly unit: UnitConfig;
  readonly modules: Readonly<Record<string, UnitIndexEntry>>;
}

export interface UnitIndexRequest {
  readonly directory: string;
  readonly files: Readonly<Record<string, string>>;
  readonly unit: UnitConfig;
  readonly index: string;
  readonly sources: string;
}

// Each shared module's imports in a web unit walk over the shared files alone, with the answers that
// a shard's files can change. A shard sees the shared files and its own tests: every file the walk
// read is the same for every shard, so the imports hold for a shard when none of its tests is a file
// the walk looked for and did not find, or is under a directory it listed. The index leaves out a
// module whose walk failed, whose import names a path outside its root by its spelling (an absolute
// path, or a relative path that leaves the root), or whose walk asked about a name above the root
// that another root could hold, and every module when its root is under a node_modules directory: a
// group walks those itself.
export function writeUnitIndex(request: UnitIndexRequest, root: string): void {
  const packageDir = join(root, request.directory);
  const read = sharedReader(root, request.files);
  const shared = unitView(Object.keys(request.files));
  let trace: (Trace & { readonly listed: Set<string> }) | undefined;
  const view: UnitView = {
    has(name) {
      const found = shared.has(name);
      if (trace) (found ? trace.touched : trace.probes).add(join(root, name));
      return found;
    },
    contentsOf(directory) {
      trace?.listed.add(directory ? `${directory}/` : "");
      return shared.contentsOf(directory);
    },
  };
  const walk = unitWalk(request.unit, root, packageDir, view);
  const names = (paths: Iterable<string>) => [...paths].map((file) => relative(root, file));
  const modules: Record<string, UnitIndexEntry> = Object.create(null);
  for (const name of inNodeModules(root) ? [] : Object.keys(request.files).sort()) {
    if (!UNIT_MODULE.test(name)) continue;
    const path = join(root, name);
    const current = {
      touched: new Set<string>(),
      probes: new Set<string>(),
      listed: new Set<string>(),
      specifiers: new Set<string>(),
    };
    trace = current;
    let direct: string[];
    try {
      direct = directImports(
        path,
        traced(read, current),
        () => bundler,
        walk,
        true,
        current.specifiers
      );
    } catch {
      continue;
    } finally {
      trace = undefined;
    }
    const probes = names(current.probes);
    const listed = [...current.listed];
    // An import that names a path outside the root by its spelling, an absolute path or a relative
    // path that leaves the root, can name a file under this root that is no file under a shard's
    // root, and the walk then asks about no name above the root.
    if (
      [...current.specifiers].some((specifier) => specifier.startsWith("/")) ||
      [...current.specifiers].some(
        (specifier) => specifier.startsWith(".") && !underRoot(join(dirname(name), specifier))
      ) ||
      !probes.every((probe) => underRoot(probe) || ABOVE_EVERY_ROOT.test(probe)) ||
      !listed.every(underRoot)
    )
      continue;
    modules[name] = { direct: names(direct), probes: probes.filter(underRoot), listed };
  }
  const index: UnitIndex = { directory: request.directory, unit: request.unit, modules };
  writeFileSync(join(root, request.index), JSON.stringify(index));
  writeSources(request.files, root, request.sources);
}

interface GroupFields {
  readonly index: string;
  readonly sources: string;
  readonly specs: readonly string[];
  readonly spec_files: Readonly<Record<string, string>>;
  readonly out: string;
}

export interface GroupRequest extends GroupFields {
  readonly stack: Stack;
}

export interface UnitGroupRequest extends GroupFields {
  readonly stack: "none";
}

// A group reads its own specs from their files and every other file from the sources file.
function groupReader(
  root: string,
  sources: Sources,
  specFiles: Readonly<Record<string, string>>,
  own: (name: string) => boolean
): Read {
  const texts = new Map<string, string | undefined>();
  return (path) => {
    const name = relative(root, path);
    if (!texts.has(name)) {
      const shared = entryOf(sources, name);
      if (!own(name) && shared?.[1] === null)
        throw new Error(`EISDIR: illegal operation on a directory, read '${name}'`);
      texts.set(
        name,
        own(name)
          ? readFileSync(join(root, specFiles[name]), "utf8")
          : shared && Buffer.from(shared[1] ?? "", "base64").toString("utf8")
      );
    }
    return texts.get(name);
  };
}

function copyGroup(
  paths: readonly string[],
  root: string,
  out: string,
  sources: Sources,
  specFiles: Readonly<Record<string, string>>,
  own: (name: string) => boolean
): void {
  for (const path of paths) {
    const shared = entryOf(sources, path);
    if (!own(path) && shared === undefined)
      throw new Error(`${path} is read by the closure but is no input of the action`);
    const target = join(root, out, path);
    mkdirSync(dirname(target), { recursive: true });
    if (own(path)) {
      copyFileSync(join(root, specFiles[path]), target);
    } else if (shared !== undefined) {
      if (shared[1] === null)
        throw new Error(`${path} is a directory read by path; the closure copies only files`);
      writeFileSync(target, Buffer.from(shared[1], "base64"));
      chmodSync(target, shared[0]);
    }
  }
}

export function writeGroup(request: GroupRequest, root: string): void {
  const index = JSON.parse(readFileSync(join(root, request.index), "utf8")) as ClosureIndex;
  const sources = JSON.parse(readFileSync(join(root, request.sources), "utf8")) as Sources;
  const packageDir = join(root, index.directory);
  const e2e = join(packageDir, "e2e");
  const readFiles = new Set(index.read_files);
  const own = (name: string) =>
    entryOf(request.spec_files, name) !== undefined && !readFiles.has(name);
  const read = groupReader(root, sources, request.spec_files, own);
  const group = programs(e2e, read, (directory, extensions, excludes, includes, depth) => {
    const key = listingKey(root, directory, extensions, excludes, includes, depth);
    const shared = index.listings[key];
    if (shared === undefined) throw new Error(`The closure index lists no files for ${key}`);
    return [
      ...new Set([
        ...shared.map((name) => join(root, name)),
        ...ts.sys.readDirectory(directory, extensions, excludes, includes, depth),
      ]),
    ];
  });
  const sameOptions =
    group.options.length === index.options.length &&
    group.options.every((options, program) => listingKey(root, options) === index.options[program]);
  const walked = new Map<string, string[]>();
  const cache: ImportCache = {
    get(path) {
      const found = walked.get(path);
      if (found !== undefined) return found;
      const entry = entryOf(index.modules, relative(root, path));
      const resolution = group.optionsOf(path).moduleResolution;
      if (
        !sameOptions ||
        entry === undefined ||
        entry.program !== group.programOf(path) ||
        resolution === undefined ||
        !CACHE_FREE_RESOLUTION.has(resolution) ||
        entry.touched.some(own) ||
        entry.probes.some((name) => entryOf(request.spec_files, name) !== undefined)
      )
        return undefined;
      return entry.direct.map((name) => join(root, name));
    },
    set(path, direct) {
      walked.set(path, direct);
    },
  };
  const closure = groupClosure(
    e2e,
    request.specs.map((spec) => join(packageDir, spec)),
    request.stack,
    read,
    cache,
    group.optionsOf
  );
  copyGroup(
    closureInputs(closure, index.reads, root, packageDir),
    root,
    request.out,
    sources,
    request.spec_files,
    own
  );
}

// A web unit shard's walk over its own tests and the shared files, as main's walk of the shard. A test
// of the shard stands for a shared file of its name, as in main's input map. The shard takes a shared
// module's imports from the index when the module is not one of its tests and none of its tests is a
// file that module's walk looked for and did not find, or is under a directory it listed. No other
// file's text changes those imports: a walk takes text only from the module it walks and from
// package.json manifests, and a test is a .ts or .tsx file. In a root under a node_modules directory
// the shard walks every module itself. It checks each module's reads by path in its own root.
export function writeUnitGroup(request: UnitGroupRequest, root: string): void {
  const index = JSON.parse(readFileSync(join(root, request.index), "utf8")) as UnitIndex;
  if (index.unit === undefined) throw new Error(`${request.index} is not a web unit index`);
  const sources = JSON.parse(readFileSync(join(root, request.sources), "utf8")) as Sources;
  const packageDir = join(root, index.directory);
  const own = (name: string) => entryOf(request.spec_files, name) !== undefined;
  const read = groupReader(root, sources, request.spec_files, own);
  const tests = Object.keys(request.spec_files);
  const modules = inNodeModules(root) ? {} : index.modules;
  const walked = new Map<string, string[]>();
  const cache: ImportCache = {
    get(path) {
      const found = walked.get(path);
      if (found !== undefined) return found;
      const name = relative(root, path);
      const entry = entryOf(modules, name);
      if (
        entry === undefined ||
        own(name) ||
        entry.probes.some(own) ||
        entry.listed.some((prefix) => tests.some((test) => test.startsWith(prefix)))
      )
        return undefined;
      return entry.direct.map((direct) => join(root, direct));
    },
    set(path, direct) {
      walked.set(path, direct);
    },
  };
  const inputs = unitInputs(
    index.unit,
    request.specs,
    root,
    packageDir,
    read,
    unitView([...Object.keys(sources), ...tests]),
    cache
  );
  copyGroup(inputs, root, request.out, sources, request.spec_files, own);
}

if (import.meta.main) {
  const [requestPath] = process.argv.slice(2);
  if (!requestPath) throw new Error("usage: bun browser-imports.ts <request.json>");
  const request = JSON.parse(readFileSync(requestPath, "utf8")) as
    | ClosureRequest
    | IndexRequest
    | UnitIndexRequest
    | GroupRequest
    | UnitGroupRequest;
  if ("unit" in request) writeUnitIndex(request, process.cwd());
  else if ("sources" in request && "index" in request && "files" in request)
    writeIndex(request, process.cwd());
  else if ("sources" in request) {
    if (request.stack === "none") writeUnitGroup(request, process.cwd());
    else writeGroup(request, process.cwd());
  } else writeGroupInputs(request, process.cwd());
}
