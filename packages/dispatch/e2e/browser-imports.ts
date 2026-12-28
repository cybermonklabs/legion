import {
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
  options: TypeScript.CompilerOptions = bundler,
  externals?: string[]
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
  if (!resolvedModule) return undefined;
  if (resolvedModule.isExternalLibraryImport) {
    externals?.push(resolvedModule.resolvedFileName);
    return undefined;
  }
  return resolvedModule.resolvedFileName;
}

export function programOptions(
  e2e: string,
  read: Read,
  scan: Scan = (root, extensions, excludes, includes, depth) =>
    ts.sys.readDirectory(root, extensions, excludes, includes, depth)
): OptionsOf {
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
  const programs = [
    harness,
    ...(harness.projectReferences ?? []).map((reference) =>
      parse(ts.resolveProjectReferencePath(reference))
    ),
  ].map((parsed) => ({ files: new Set(parsed.fileNames), options: parsed.options }));
  return (path) => (programs.find((program) => program.files.has(path)) ?? programs[0]).options;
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

function directImports(
  path: string,
  read: Read,
  optionsOf: OptionsOf,
  unit: UnitWalk | undefined,
  runtimeOnly: boolean,
  externals?: string[]
): string[] {
  const source = read(path);
  if (source === undefined) throw new Error(`Missing module ${path}`);
  const direct: string[] = [];
  if (unit ? !/\.(?:[cm]?[jt]sx?)$/.test(path) : path.endsWith(".json")) return direct;
  for (const named of dependencies(source, path, unit, runtimeOnly)) {
    const specifier = unit ? (named.split("?", 1)[0] ?? named) : named;
    const workspace = unit?.workspaces.get(workspaceName(specifier));
    if (workspace !== undefined) {
      direct.push(...workspaceModule(specifier, workspace, read));
      continue;
    }
    const dependency = resolveModule(specifier, path, read, optionsOf(path), externals);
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

function webUnitInputs(
  request: ClosureRequest,
  root: string,
  packageDir: string,
  read: Read
): string[] {
  const workspaces = new Map(
    Object.entries(request.workspaces ?? {}).map(([name, dir]) => [name, join(root, dir)])
  );
  const declared = request.unit_reads ?? {};
  const dynamic = new Set(request.dynamic_readers);
  const candidates = Object.keys(request.files).sort();
  const contentsOf = (directory: string) => {
    const prefix = directory ? `${directory}/` : "";
    return candidates.filter((name) => name.startsWith(prefix));
  };
  const unit: UnitWalk = {
    workspaces,
    computedImports(path) {
      const module = relative(packageDir, path);
      if (!dynamic.has(module)) return [];
      return (declared[module] ?? []).flatMap((named) => {
        const name = relative(root, resolve(packageDir, named));
        const files = named.endsWith("/")
          ? contentsOf(name)
          : Object.hasOwn(request.files, name)
            ? [name]
            : [];
        return files
          .filter((file) => /\.(?:[cm]?[jt]sx?)$/.test(file) && !file.endsWith(".d.ts"))
          .map((file) => `./${relative(dirname(path), join(root, file))}`);
      });
    },
  };
  const roots = [
    ...request.specs.map((spec) => join(packageDir, spec)),
    ...(request.roots ?? []).flatMap((preload) => {
      if (!preload.startsWith("@")) return [join(packageDir, preload)];
      const workspace = workspaces.get(workspaceName(preload));
      if (workspace === undefined) throw new Error(`No workspace declared for preload ${preload}`);
      return [...workspaceModule(preload, workspace, read)];
    }),
  ];
  const closure = moduleClosure(roots, read, new Map(), () => bundler, unit);
  const inputs = new Set(closure.map((file) => relative(root, file)));
  const imported = new Set(inputs);
  const errors: string[] = [];
  for (const path of closure) {
    const module = relative(packageDir, path);
    const paths = declared[module];
    const files = new Set<string>();
    for (const pathRead of paths ?? []) {
      const name = relative(root, resolve(packageDir, pathRead));
      const matching = pathRead.endsWith("/")
        ? contentsOf(name)
        : Object.hasOwn(request.files, name)
          ? [name]
          : [];
      if (!matching.length) errors.push(`${module}: declared input ${pathRead} matches no file`);
      for (const file of matching) files.add(file);
    }
    if (/\.(?:[cm]?[jt]sx?)$/.test(path)) {
      const source = read(path);
      if (source !== undefined && MAY_READ_FILES.test(source)) {
        if (paths === undefined) {
          errors.push(`${module}: declare its filesystem or process inputs in web/test-reads.bzl`);
        }
        for (const found of fileReads(ts, source, path, packageDir, workspaces)) {
          if ("unresolved" in found) {
            if (!dynamic.has(module)) errors.push(`${module}: cannot resolve ${found.unresolved}`);
            continue;
          }
          const name = relative(root, found.path);
          if (name.startsWith("../")) continue;
          if (found.listing) {
            const required = contentsOf(name);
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

export function groupInputs(request: ClosureRequest, root: string, read: Read): string[] {
  const packageDir = join(root, request.directory);
  if (request.stack === "none") return webUnitInputs(request, root, packageDir, read);
  const specs = request.specs.map((spec) => join(packageDir, spec));
  const closure = moduleClosure(specs, read, undefined, undefined, undefined, true);
  return closureInputs(closure, request.reads, root, packageDir);
}

function writeGroupInputs(request: ClosureRequest, root: string): string[] {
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
    if (request.stack === "runtime") continue;
    const target = join(root, request.out, path);
    mkdirSync(dirname(target), { recursive: true });
    copyFileSync(join(root, file), target);
  }
  if (request.stack === "runtime") writeFileSync(join(root, request.out), `${inputs.join("\n")}\n`);
  return inputs;
}

export interface ClosureGroup {
  readonly specs: readonly string[];
  readonly stack: Stack;
  readonly out: string;
}

export interface ClosuresRequest {
  readonly directory: string;
  readonly files: Readonly<Record<string, string>>;
  readonly specs: Readonly<Record<string, string>>;
  readonly reads: Readonly<Record<string, readonly string[]>>;
  readonly groups: Readonly<Record<string, ClosureGroup>>;
  readonly read_files?: readonly string[];
}

interface SharedImports {
  readonly direct: string[];
  readonly externals: string[];
}

function sharedImports(
  shared: Map<string, SharedImports | undefined>,
  directOf: (path: string, externals: string[]) => string[] | undefined,
  same: (path: string) => boolean
): ImportCache {
  const own = new Map<string, string[]>();
  return {
    get(path) {
      const mine = own.get(path);
      if (mine !== undefined || !same(path)) return mine;
      if (!shared.has(path)) {
        let entry: SharedImports | undefined;
        try {
          const externals: string[] = [];
          const direct = directOf(path, externals);
          entry = direct && { direct, externals };
        } catch {
          entry = undefined;
        }
        shared.set(path, entry);
      }
      const entry = shared.get(path);
      return entry?.direct.every(same) && entry.externals.every(same) ? entry.direct : undefined;
    },
    set(path, direct) {
      own.set(path, direct);
    },
  };
}

function stem(path: string): string {
  return path.replace(/(?:\.d)?\.[cm]?[jt]sx?$/, "");
}

interface BrowserPrograms {
  readonly optionsOf: OptionsOf;
  readonly scan: Scan;
  readonly shadowing: readonly string[];
}

function browserPrograms(
  request: ClosuresRequest,
  root: string,
  e2e: string,
  every: Read,
  everyFile: (name: string) => string | undefined
): BrowserPrograms {
  const listings = new Map<string, readonly string[]>();
  const scan: Scan = (directory, extensions, excludes, includes, depth) => {
    const key = JSON.stringify([directory, extensions, excludes, includes, depth]);
    let found = listings.get(key);
    if (found === undefined) {
      found = ts.sys.readDirectory(directory, extensions, excludes, includes, depth);
      listings.set(key, found);
    }
    return [...found];
  };
  const optionsOf = programOptions(e2e, every, scan);
  const stems = new Map<string, Set<string>>();
  for (const found of listings.values()) {
    for (const path of found) {
      const name = relative(root, path);
      if (everyFile(name) === undefined) continue;
      const named = stems.get(stem(name)) ?? new Set<string>();
      named.add(name);
      stems.set(stem(name), named);
    }
  }
  const shadowing = Object.keys(request.specs).filter(
    (name) => request.files[name] !== request.specs[name] && (stems.get(stem(name))?.size ?? 0) > 1
  );
  return { optionsOf, scan, shadowing };
}

function writeClosures(request: ClosuresRequest, root: string): void {
  const packageDir = join(root, request.directory);
  const e2e = join(packageDir, "e2e");
  const sources = new Map<string, string>();
  const reader =
    (fileOf: (name: string) => string | undefined): Read =>
    (path) => {
      const file = fileOf(relative(root, path));
      if (file === undefined) return undefined;
      let source = sources.get(file);
      if (source === undefined) {
        source = readFileSync(join(root, file), "utf8");
        sources.set(file, source);
      }
      return source;
    };
  const everyFile = (name: string) => request.files[name] ?? request.specs[name];
  const every = reader(everyFile);
  const readFiles = new Set(request.read_files);
  let browser: BrowserPrograms | undefined;
  const shared = new Map<string, SharedImports | undefined>();
  for (const [name, group] of Object.entries(request.groups)) {
    const own = new Set(group.specs.map((spec) => join(request.directory, spec)));
    const fileOf = (path: string) =>
      own.has(path) && !readFiles.has(path) ? request.specs[path] : request.files[path];
    const read = reader(fileOf);
    const same = (path: string) => {
      const file = fileOf(relative(root, path));
      return file !== undefined && file === everyFile(relative(root, path));
    };
    let closure: string[];
    try {
      browser ??= browserPrograms(request, root, e2e, every, everyFile);
      const alone = browser.shadowing.some((spec) => !own.has(spec));
      const options = alone ? programOptions(e2e, read, browser.scan) : browser.optionsOf;
      const directOf = (path: string, externals: string[]) =>
        directImports(path, every, options, undefined, false, externals);
      closure = groupClosure(
        e2e,
        group.specs.map((spec) => join(packageDir, spec)),
        group.stack,
        read,
        alone ? new Map() : sharedImports(shared, directOf, same),
        options
      );
    } catch (error) {
      throw new Error(`${name}: ${error instanceof Error ? error.message : String(error)}`, {
        cause: error,
      });
    }
    for (const path of closureInputs(closure, request.reads, root, packageDir)) {
      const file = fileOf(path);
      if (file === undefined)
        throw new Error(`${name}: ${path} is read by the closure but is no input of the action`);
      const target = join(root, group.out, path);
      mkdirSync(dirname(target), { recursive: true });
      copyFileSync(join(root, file), target);
    }
  }
}

if (import.meta.main) {
  const [requestPath] = process.argv.slice(2);
  if (!requestPath) throw new Error("usage: bun browser-imports.ts <request.json>");
  const request = JSON.parse(readFileSync(requestPath, "utf8")) as ClosureRequest | ClosuresRequest;
  if ("groups" in request) writeClosures(request, process.cwd());
  else writeGroupInputs(request, process.cwd());
}
