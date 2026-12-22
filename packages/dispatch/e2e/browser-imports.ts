// The source-module portion of a browser spec group's inputs: its import closure, and what each
// module of it reads by path (e2e/browser-reads.bzl). e2e/import-closure.bzl's action runs this
// file over the files it declares, `bun browser-imports.ts <request.json>`, and copies the closure
// into its output directory, which the group's targets take as data. Non-module inputs (fixtures,
// spawned programs, and built web assets) are declared separately.
import { copyFileSync, existsSync, mkdirSync, readdirSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, join, relative, resolve } from "node:path";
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

/** The compiler options a module of the package resolves its imports under. */
export type OptionsOf = (path: string) => TypeScript.CompilerOptions;

/** The package's own resolution when no program is given: tsconfig.base.json's module settings. */
export const bundler: TypeScript.CompilerOptions = {
  module: ts.ModuleKind.ESNext,
  moduleResolution: ts.ModuleResolutionKind.Bundler,
};

/** Each program's options as the resolver takes them, with TypeScript's own resolution cache:
 *  a walk resolves thousands of imports, and without the cache each one probes its candidate
 *  files again. A cache answers for one tree of files and one program, so it is kept per reader
 *  (each walk makes one) and per options object (programOptions gives each program one). */
const resolvers = new WeakMap<
  Read,
  WeakMap<
    TypeScript.CompilerOptions,
    { options: TypeScript.CompilerOptions; cache: TypeScript.ModuleResolutionCache }
  >
>();

/** The file `specifier` names from the module `from`, as TypeScript resolves it under `options`,
 *  with what Bun's loader also takes: JavaScript and JSON modules, and a `.ts` extension written
 *  in the specifier, and never a declaration file beside a JavaScript module (noDtsResolution):
 *  Bun loads the module. Undefined where TypeScript resolves it to nothing or to a library it
 *  finds through node_modules (a workspace package, which its own label declares). */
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

/** The compiler options of the program each module belongs to: e2e/tsconfig.json, which the
 *  browser tests run under, and the programs it references (web/'s app, test and scripts
 *  programs), each with the files its own tsconfig takes, as tsc -b reads them. Each tsconfig and
 *  each file is read through `read`, so the closure action reads only the files it declares; a
 *  program's files are those of tsc's own directory match that `read` answers for. A module none
 *  of them takes resolves under the e2e program's options. */
export function programOptions(e2e: string, read: Read): OptionsOf {
  const host: TypeScript.ParseConfigFileHost = {
    useCaseSensitiveFileNames: ts.sys.useCaseSensitiveFileNames,
    getCurrentDirectory: () => e2e,
    fileExists: (path) => read(path) !== undefined,
    readFile: read,
    readDirectory: (root, extensions, excludes, includes, depth) =>
      ts.sys
        .readDirectory(root, extensions, excludes, includes, depth)
        .filter((path) => read(path) !== undefined),
    onUnRecoverableConfigFileDiagnostic: (diagnostic) => {
      throw new Error(ts.flattenDiagnosticMessageText(diagnostic.messageText, "\n"));
    },
  };
  const parse = (config: string) => {
    const parsed = ts.getParsedCommandLineOfConfigFile(config, {}, host);
    if (!parsed) throw new Error(`${config} does not parse`);
    // An `extends` target the walk cannot read is no unrecoverable error: without this the program
    // would lose the options it extends. TS18003 (no file matched) is a program's own business.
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

// A computed module path is accepted only inside a callback that Playwright runs in the browser
// (page.evaluate, evaluateHandle): delivery.e2e.ts imports the page's own ECharts chunk there,
// by a URL read from the page, and that chunk is part of the declared web build. Refuse every
// other computed path until its possible sources have been accounted for: `accounted` says the
// module's reads are declared (e2e/browser-reads.bzl, web/test-reads.bzl), which name every file
// such a path can load. A template whose fixed head names a file and then a query
// (`./timings.ts?${key}`, a fresh instance of one module) loads that file. With `runtimeOnly`, an
// `import type` or `export type` declaration names nothing: Bun erases it before the module runs,
// so the module it names is never loaded (a unit group's walk; a browser group's names it, as
// e2e/browser-reads.bzl's table expects).
export function dependencies(
  source: string,
  path: string,
  accounted = false,
  runtimeOnly = false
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
    if (argument && ts.isTemplateExpression(argument) && argument.head.text.includes("?")) {
      result.push(argument.head.text);
      return;
    }
    // A callback passed to Playwright's page.evaluate or evaluateHandle runs in the browser, so
    // its import() loads a module the served page offers, which every group declares as the
    // web build. Nothing in this process reads such a path.
    if (argument && (accounted || runsInBrowser(node))) return;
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
    // harness-real-broker's selection sentinel are not loaded as modules by their caller. In a unit
    // closure (`runtimeOnly`) a module URL anywhere is followed too: `new Worker(new URL(...))`
    // loads that module and its imports into the test's process.
    if (
      !path.endsWith("/playwright.config.ts") &&
      (path.includes("/e2e/") || runtimeOnly) &&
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
    // In a unit closure, a module named by `join`/`resolve` of `import.meta.dir` with literals
    // alone (a script the module runs as a process of its own, as temporary-directories.ts runs
    // remove-trees.ts) is followed as an import is.
    if (
      runtimeOnly &&
      ts.isCallExpression(node) &&
      node.arguments.length > 1 &&
      ((ts.isIdentifier(node.expression) && ["join", "resolve"].includes(node.expression.text)) ||
        (ts.isPropertyAccessExpression(node.expression) &&
          ["join", "resolve"].includes(node.expression.name.text)))
    ) {
      const [base, ...rest] = node.arguments;
      const parts = rest.map((part) =>
        ts.isStringLiteral(part) || ts.isNoSubstitutionTemplateLiteral(part) ? part.text : undefined
      );
      if (
        base !== undefined &&
        ts.isPropertyAccessExpression(base) &&
        ["dir", "dirname"].includes(base.name.text) &&
        ts.isMetaProperty(base.expression) &&
        parts.every((part) => part !== undefined) &&
        /\.(?:[cm]?js|tsx?)$/.test(parts[parts.length - 1] as string)
      )
        result.push(`./${(parts as string[]).join("/")}`);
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

// The config's webServer command runs from packages/dispatch, not from e2e/.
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

/** How a walk treats what the browser groups' walk does not need: a workspace package imported by
 *  name, and a module whose computed paths its declared reads account for. */
export interface WalkOptions {
  /** Each workspace package by its name: its directory, absolute. An import of the package or of
   *  a subpath is walked into the file its `exports` give Bun (the `bun` condition), and its
   *  manifest, which that resolution reads, joins the closure. Without it, as for the browser
   *  groups, a package import is Bun's install's and the group's labels'. */
  readonly workspaces?: ReadonlyMap<string, string>;
  /** Whether a module's reads are declared, so that a computed import in it is accounted for. */
  readonly accounted?: (path: string) => boolean;
  /** Whether the walk follows only what runs: no `import type` or `export type` (dependencies). */
  readonly runtimeOnly?: boolean;
}

/** The file a workspace package's `exports` (or `main`) give Bun for `subpath` (`.`, `./x`), and
 *  the manifest, or undefined where the package exports no such subpath. */
function workspaceModule(
  dir: string,
  subpath: string,
  read: Read
): { readonly module: string | undefined; readonly manifest: string } {
  const manifest = join(dir, "package.json");
  const source = read(manifest);
  if (source === undefined) throw new Error(`Missing workspace manifest ${manifest}`);
  const parsed = JSON.parse(source) as { exports?: unknown; main?: string; module?: string };
  const pick = (value: unknown): string | undefined => {
    if (typeof value === "string") return value;
    if (value && typeof value === "object") {
      for (const condition of ["bun", "browser", "import", "default", "types"]) {
        const found = pick((value as Record<string, unknown>)[condition]);
        if (found) return found;
      }
    }
    return undefined;
  };
  let target: string | undefined;
  if (parsed.exports !== undefined) {
    const map =
      typeof parsed.exports === "object" &&
      parsed.exports !== null &&
      Object.keys(parsed.exports).some((key) => key.startsWith("."))
        ? (parsed.exports as Record<string, unknown>)
        : { ".": parsed.exports };
    target = pick(map[subpath]);
    for (const [key, value] of Object.entries(map)) {
      if (target || !key.includes("*")) continue;
      const [head = "", tail = ""] = key.split("*");
      if (subpath.startsWith(head) && subpath.endsWith(tail)) {
        target = pick(value)?.replace(
          "*",
          subpath.slice(head.length, subpath.length - tail.length)
        );
      }
    }
  } else if (subpath === ".") {
    target = parsed.module ?? parsed.main ?? "./index";
  } else {
    target = subpath;
  }
  if (!target) return { module: undefined, manifest };
  // TypeScript does not resolve stylesheet exports, but the runtime still needs the file.
  const exact = join(dir, target);
  const module =
    exact.endsWith(".css") && read(exact) !== undefined
      ? exact
      : resolveModule(target, join(dir, "_"), read);
  return { module, manifest };
}

/** The harness's own package name, which tsconfig.base.json's `paths` maps into e2e/: an import of
 *  it that does not resolve there would read as a workspace library and be passed over. */
const harnessPackage = "@legion/dispatch-e2e/";

export function moduleClosure(
  roots: string[],
  read: Read,
  cache = new Map<string, string[]>(),
  optionsOf: OptionsOf = () => bundler,
  options: WalkOptions = {}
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
      // A manifest or a JSON module a module imports is read, not walked.
      if (/\.(?:[cm]?[jt]sx?)$/.test(path)) {
        for (const named of dependencies(
          source,
          path,
          options.accounted?.(path) ?? false,
          options.runtimeOnly ?? false
        )) {
          // A query loads the file it follows as a fresh instance of the module.
          const specifier = named.split("?")[0] ?? named;
          const dependency = resolveModule(specifier, path, read, optionsOf(path));
          if (dependency) {
            direct.push(dependency);
            continue;
          }
          if (!specifier.startsWith(".")) {
            // A workspace package the walk follows: the file its `exports` give Bun, and the
            // manifest that resolution reads.
            const name = specifier.startsWith("@")
              ? specifier.split("/").slice(0, 2).join("/")
              : (specifier.split("/")[0] ?? specifier);
            const dir = options.workspaces?.get(name);
            if (dir) {
              const subpath = specifier === name ? "." : `./${specifier.slice(name.length + 1)}`;
              const { module, manifest } = workspaceModule(dir, subpath, read);
              if (!module) throw new Error(`${path}: ${name} exports no ${subpath} (${specifier})`);
              direct.push(module, manifest);
              continue;
            }
            // Another workspace package or a runtime module (bun:test, node:fs): its own label
            // declares it.
            if (!specifier.startsWith(harnessPackage)) continue;
          }
          // Bun can load an extensionless ESM import whose .d.ts is paired with an .mjs file.
          // The browser suite still uses TypeScript's resolution unchanged.
          if (specifier.startsWith(".") && options.runtimeOnly) {
            const runtime = join(dirname(path), `${specifier}.mjs`);
            if (read(runtime) !== undefined) {
              direct.push(runtime);
              continue;
            }
          }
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

export type Stack = "stub" | "real";

/** The Playwright config and the processes its stack starts beside the specs: the stub stack's
 *  static server (the config's webServer command, run from packages/dispatch), or each Bun
 *  listener of the real stack's table. */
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

/** The modules a spec group runs: its specs, the config and its stack's processes, and every module
 *  they import, transitively, as sorted absolute paths. Each import resolves under the options of
 *  the program that takes its module (programOptions). */
export function groupClosure(
  e2e: string,
  specs: readonly string[],
  stack: Stack,
  read: Read,
  cache = new Map<string, string[]>(),
  optionsOf = programOptions(e2e, read)
): string[] {
  return moduleClosure(
    [...stackRoots(e2e, stack, read, optionsOf), ...specs],
    read,
    cache,
    optionsOf
  );
}

/** Every module some group can run, each from packages/dispatch: the closure of every spec of
 *  this tree on both stacks, read from the checkout. */
export function harnessModules(e2e: string): string[] {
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

/** A call that reads a file, lists a directory or starts a process, or an import of the module
 *  that offers such calls (so a renamed `readFileSync` counts): a module that makes one may read
 *  what its imports do not name, so a unit closure holds it only with declared reads. */
export const READS_FILES =
  /\b(?:readFileSync|readdirSync|readFile|readdir|statSync|lstatSync|existsSync|cpSync|copyFileSync|createReadStream|spawnSync|execSync|execFileSync|spawn|execFile)\s*\(|\bBun\.(?:file|spawn|spawnSync|\$)\b|\bnew\s+Glob\s*\(|\bfrom\s+["'](?:node:)?(?:fs|fs\/promises|child_process)["']|\brequire\(\s*["'](?:node:)?(?:fs|fs\/promises|child_process)["']\s*\)/;

/** A path a file or listing call of a module is given, absolute. */
export interface LiteralRead {
  readonly path: string;
  /** Whether the call may read any file below the path: a listing (readdir, opendir, a Glob's
   *  scan), whose entries name its subdirectories too, or a fixed directory with a computed part
   *  joined below it. A closure holds it only with every file below it declared. */
  readonly listed: boolean;
  /** Set where the walk cannot resolve the path the call is given: where, and the call. */
  readonly unresolved?: string;
}

/** The calls that list a directory they are given as their first argument. */
const LISTS_DIRECTORY = ["readdirSync", "readdir", "opendirSync", "opendir"];

/** The calls that read, test or open the file they are given as their first argument (and
 *  `Bun.file`). */
const READS_A_FILE = [
  "readFileSync",
  "readFile",
  "existsSync",
  "statSync",
  "lstatSync",
  "stat",
  "lstat",
  "accessSync",
  "access",
  "openSync",
  "open",
  "createReadStream",
  "copyFileSync",
  "copyFile",
  "cpSync",
];

/** The path a call's argument names: fixed, a fixed directory with a computed part below it, or
 *  outside the tree (an absolute or URL string). */
type Resolved = { readonly path: string; readonly computed: boolean } | "outside";

/**
 * The path each node:fs file or listing call of a module is given (through the module's own
 * names for node:fs, and `Bun.file` and a Glob's scan), resolved where the walk can: a string
 * literal or a string `const` from the tests' working directory (`cwd`), `new URL(<literal>,
 * import.meta.url)`, `import.meta.dir`, and `join`/`resolve` of any of these (or of a `const`
 * holding one) with literal parts, a computed part making the path a directory listed below it.
 * A path the walk cannot resolve is reported as such, which a unit closure refuses.
 */
export function literalReads(
  source: string,
  path: string,
  cwd?: string,
  workspaces: ReadonlyMap<string, string> = new Map()
): LiteralRead[] {
  const file = ts.createSourceFile(
    path,
    source,
    ts.ScriptTarget.Latest,
    true,
    path.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );
  const here = dirname(path);
  const found: LiteralRead[] = [];
  const isMeta = (node: TypeScript.Node, names: readonly string[]): boolean =>
    ts.isPropertyAccessExpression(node) &&
    names.includes(node.name.text) &&
    ts.isMetaProperty(node.expression) &&
    node.expression.name.text === "meta";
  const literal = (node: TypeScript.Node): string | undefined =>
    ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)
      ? node.text
      : ts.isIdentifier(node)
        ? strings.get(node.text)
        : undefined;
  const isJoin = (node: TypeScript.Expression): boolean =>
    (ts.isIdentifier(node) && ["join", "resolve"].includes(node.text)) ||
    (ts.isPropertyAccessExpression(node) && ["join", "resolve"].includes(node.name.text));
  const bindings = new Map<string, Resolved>();
  const strings = new Map<string, string>();
  const globs = new Set<string>();
  /** The path an expression names, or undefined where the walk cannot tell. */
  const pathOf = (node: TypeScript.Node | undefined): Resolved | undefined => {
    if (node === undefined) return undefined;
    if (ts.isParenthesizedExpression(node) || ts.isNonNullExpression(node)) {
      return pathOf(node.expression);
    }
    if (isMeta(node, ["dir", "dirname"])) return { path: here, computed: false };
    const text = literal(node);
    if (text !== undefined) {
      if (text.startsWith("/") || text.includes("://")) return "outside";
      return cwd === undefined ? undefined : { path: resolve(cwd, text), computed: false };
    }
    if (ts.isIdentifier(node)) return bindings.get(node.text);
    // A resolution (`Bun.resolveSync(spec, dir)`, `require.resolve(spec)`,
    // `import.meta.resolve(spec)`) names: for a relative specifier, that path from its base; for a
    // bare one, a file of the install, no file of the tree, unless it names a workspace package
    // (`@legion/x/...`), which is the tree: held as a listing of that package's directory, as which
    // of its files the specifier resolves to depends on the package's exports. A path the
    // environment gives (`process.env.X`) may name a
    // file of the tree: it stays unresolved, which only a whole-lane or WEB_OUTSIDE module may
    // give a file call.
    if (ts.isCallExpression(node)) {
      const name = ts.isPropertyAccessExpression(node.expression)
        ? node.expression.name.text
        : ts.isIdentifier(node.expression)
          ? node.expression.text
          : "";
      const receiver = ts.isPropertyAccessExpression(node.expression)
        ? node.expression.expression
        : undefined;
      const isResolution =
        receiver !== undefined &&
        ((name === "resolveSync" && ts.isIdentifier(receiver) && receiver.text === "Bun") ||
          (name === "resolve" &&
            ((ts.isIdentifier(receiver) && receiver.text === "require") ||
              (ts.isMetaProperty(receiver) && receiver.name.text === "meta"))));
      if (isResolution) {
        const spec = node.arguments[0] !== undefined ? literal(node.arguments[0]) : undefined;
        if (spec === undefined) return undefined;
        if (spec.startsWith("/")) return "outside";
        if (spec.startsWith("./") || spec.startsWith("../")) {
          const base =
            name === "resolveSync" ? pathOf(node.arguments[1]) : { path: here, computed: false };
          if (base === undefined || base === "outside") return base;
          return { path: join(base.path, spec), computed: base.computed };
        }
        const parts = spec.split("/");
        const pkg = spec.startsWith("@") ? parts.slice(0, 2).join("/") : parts[0]!;
        const dir = workspaces.get(pkg);
        return dir === undefined ? "outside" : { path: dir, computed: true };
      }
      // `fileURLToPath(url)` and `pathToFileURL(path)` name the path they are given.
      if (["fileURLToPath", "pathToFileURL"].includes(name) && node.arguments.length === 1) {
        return pathOf(node.arguments[0]);
      }
    }
    if (
      ts.isNewExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "URL" &&
      node.arguments?.length === 2
    ) {
      // A URL relative to this module's (import.meta.url) or to a file URL a path gives
      // (`pathToFileURL(TABLE_PATH)`): resolved against that file's directory.
      const against = isMeta(node.arguments[1]!, ["url"])
        ? { path: path, computed: false }
        : pathOf(node.arguments[1]);
      if (against === undefined || against === "outside") return against;
      const base = dirname(against.path);
      const named = node.arguments[0]!;
      const fixedText =
        ts.isStringLiteral(named) || ts.isNoSubstitutionTemplateLiteral(named)
          ? named.text
          : undefined;
      if (fixedText !== undefined) {
        return { path: join(base, fixedText), computed: against.computed };
      }
      // A template with a fixed head (`./fixtures/${name}.json`) names a file below the head's
      // directory.
      if (ts.isTemplateExpression(named)) {
        const head = named.head.text;
        return { path: join(base, head.slice(0, head.lastIndexOf("/") + 1)), computed: true };
      }
      return undefined;
    }
    if (ts.isCallExpression(node) && isJoin(node.expression) && node.arguments.length > 0) {
      const base = pathOf(node.arguments[0]);
      if (base === undefined || base === "outside") return base;
      const parts: string[] = [];
      for (const argument of node.arguments.slice(1)) {
        const part = literal(argument);
        if (part === undefined) return { path: join(base.path, ...parts), computed: true };
        parts.push(part);
      }
      return { path: join(base.path, ...parts), computed: base.computed };
    }
    return undefined;
  };
  // The names this module gives node:fs's calls (`import { readFileSync as rf }`) and its
  // namespaces (`import * as fs`): a call is a file call only through one of them, so a
  // `request.open("POST")` or a `menu.open("slash")` is none.
  const fsCalls = new Map<string, string>();
  const fsNamespaces = new Set<string>();
  // The names this module gives child_process's functions and namespaces: a direct call starts a
  // process (READS_FILES makes the module a reader), any other use hides what it starts.
  const processCalls = new Set<string>();
  const processNamespaces = new Set<string>();
  const FS_MODULE = /^(?:node:)?fs(?:\/promises)?$/;
  const PROCESS_MODULE = /^(?:node:)?child_process$/;
  /** Records the names a module gives an fs or child_process import or `require`. */
  const record = (
    module: string,
    namespace: string | undefined,
    named: readonly (readonly [local: string, original: string])[]
  ) => {
    const isFs = FS_MODULE.test(module);
    if (!isFs && !PROCESS_MODULE.test(module)) return;
    if (namespace !== undefined) (isFs ? fsNamespaces : processNamespaces).add(namespace);
    for (const [local, original] of named) {
      if (isFs) fsCalls.set(local, original);
      else processCalls.add(local);
    }
  };
  function bind(node: TypeScript.Node): void {
    if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.initializer) {
      // A string constant (`const FIXTURE = "./x.json"`), a path, or a Glob a scan may be run of.
      const initializer = node.initializer;
      if (ts.isStringLiteral(initializer) || ts.isNoSubstitutionTemplateLiteral(initializer)) {
        strings.set(node.name.text, initializer.text);
      }
      const named = pathOf(initializer);
      if (named !== undefined) bindings.set(node.name.text, named);
      if (
        ts.isNewExpression(initializer) &&
        ts.isIdentifier(initializer.expression) &&
        initializer.expression.text === "Glob"
      ) {
        globs.add(node.name.text);
      }
    }
    if (
      ts.isImportDeclaration(node) &&
      ts.isStringLiteral(node.moduleSpecifier) &&
      node.importClause &&
      !node.importClause.isTypeOnly
    ) {
      const clause = node.importClause;
      const bound = clause.namedBindings;
      const namespace = bound && ts.isNamespaceImport(bound) ? bound.name.text : clause.name?.text;
      const named =
        bound && ts.isNamedImports(bound)
          ? bound.elements
              .filter((element) => !element.isTypeOnly)
              .map(
                (element) =>
                  [element.name.text, (element.propertyName ?? element.name).text] as const
              )
          : [];
      record(node.moduleSpecifier.text, namespace, named);
      if (clause.name && namespace !== clause.name.text)
        record(node.moduleSpecifier.text, clause.name.text, []);
    }
    // `const fs = require("node:fs")`, `const { readFileSync: rf } = require("node:fs")`.
    if (
      ts.isVariableDeclaration(node) &&
      node.initializer &&
      ts.isCallExpression(node.initializer) &&
      ts.isIdentifier(node.initializer.expression) &&
      node.initializer.expression.text === "require" &&
      node.initializer.arguments[0] !== undefined &&
      ts.isStringLiteral(node.initializer.arguments[0])
    ) {
      const module = node.initializer.arguments[0].text;
      if (ts.isIdentifier(node.name)) record(module, node.name.text, []);
      if (ts.isObjectBindingPattern(node.name)) {
        record(
          module,
          undefined,
          node.name.elements.flatMap((element) =>
            ts.isIdentifier(element.name)
              ? [
                  [
                    element.name.text,
                    element.propertyName?.getText(file) ?? element.name.text,
                  ] as const,
                ]
              : []
          )
        );
      }
    }
    ts.forEachChild(node, bind);
  }
  bind(file);
  function visit(node: TypeScript.Node): void {
    // A node:fs binding used but as a direct call (`const read = readFileSync`,
    // `fs.promises.readFile(p)`, a callback) hides the path of the call it makes: unresolved. A
    // type position, its own import and `constants` read no file.
    const isBinding = (name: string) =>
      fsCalls.has(name) ||
      fsNamespaces.has(name) ||
      processCalls.has(name) ||
      processNamespaces.has(name);
    const isNamespace = (name: string) => fsNamespaces.has(name) || processNamespaces.has(name);
    // `Bun.file` and `Bun.write` used but as a direct call hide their path alike.
    if (
      ts.isPropertyAccessExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "Bun" &&
      ["file", "write"].includes(node.name.text) &&
      !(ts.isCallExpression(node.parent) && node.parent.expression === node) &&
      !ts.isTypeNode(node.parent)
    ) {
      const where = file.getLineAndCharacterOfPosition(node.getStart(file)).line + 1;
      found.push({
        path: "",
        listed: false,
        unresolved: `line ${where}: ${node.parent.getText(file).slice(0, 120)} (Bun.${node.name.text} used but as a direct call)`,
      });
    }
    if (
      ts.isIdentifier(node) &&
      isBinding(node.text) &&
      fsCalls.get(node.text) !== "constants" &&
      // The binding's own declaration (`const fs = require(...)`, a destructured name).
      !(
        (ts.isVariableDeclaration(node.parent) || ts.isBindingElement(node.parent)) &&
        node.parent.name === node
      ) &&
      !(ts.isBindingElement(node.parent) && node.parent.propertyName === node)
    ) {
      let ancestor: TypeScript.Node | undefined = node.parent;
      let skip = false;
      while (ancestor !== undefined && !ts.isSourceFile(ancestor)) {
        if (ts.isImportDeclaration(ancestor) || ts.isTypeNode(ancestor)) {
          skip = true;
          break;
        }
        ancestor = ancestor.parent;
      }
      const parent = node.parent;
      const directCall = ts.isCallExpression(parent) && parent.expression === node;
      const namespaceCall =
        isNamespace(node.text) &&
        ts.isPropertyAccessExpression(parent) &&
        parent.expression === node &&
        (parent.name.text === "constants" ||
          (parent.name.text !== "promises" &&
            ts.isCallExpression(parent.parent) &&
            parent.parent.expression === parent));
      if (!skip && !directCall && !namespaceCall) {
        const where = file.getLineAndCharacterOfPosition(node.getStart(file)).line + 1;
        found.push({
          path: "",
          listed: false,
          unresolved: `line ${where}: ${parent.getText(file).slice(0, 120)} (a file or process function used but as a direct call)`,
        });
      }
    }
    if (ts.isCallExpression(node)) {
      // The node:fs call this is, by the module's own name for it, if any.
      const callee = ts.isIdentifier(node.expression)
        ? (fsCalls.get(node.expression.text) ?? "")
        : ts.isPropertyAccessExpression(node.expression) &&
            ts.isIdentifier(node.expression.expression) &&
            fsNamespaces.has(node.expression.expression.text)
          ? node.expression.name.text
          : "";
      const receiver = ts.isPropertyAccessExpression(node.expression)
        ? node.expression.expression
        : undefined;
      const method = ts.isPropertyAccessExpression(node.expression)
        ? node.expression.name.text
        : "";
      const isFile =
        READS_A_FILE.includes(callee) ||
        (method === "file" &&
          receiver !== undefined &&
          ts.isIdentifier(receiver) &&
          receiver.text === "Bun");
      const isListing = LISTS_DIRECTORY.includes(callee);
      // A Glob's scan: of `new Glob(...)` or a `const` holding one.
      const isScan =
        ["scan", "scanSync"].includes(method) &&
        receiver !== undefined &&
        ((ts.isNewExpression(receiver) &&
          ts.isIdentifier(receiver.expression) &&
          receiver.expression.text === "Glob") ||
          (ts.isIdentifier(receiver) && globs.has(receiver.text)));
      // An open for writing alone ("w", "a", "wx", "ax") reads nothing.
      const flag = node.arguments[1] !== undefined ? literal(node.arguments[1]) : undefined;
      const writesOnly =
        ["open", "openSync"].includes(callee) && flag !== undefined && /^[wa]x?$/.test(flag);
      if ((isFile && !writesOnly) || isListing || isScan) {
        let argument: TypeScript.Expression | undefined = node.arguments[0];
        let resolved: Resolved | undefined;
        if (isScan && (argument === undefined || ts.isObjectLiteralExpression(argument))) {
          const cwdProperty = argument?.properties
            .filter(ts.isPropertyAssignment)
            .find((property) => property.name.getText(file) === "cwd");
          argument = cwdProperty?.initializer;
          // A scan with no cwd scans the working directory.
          resolved =
            cwdProperty === undefined && cwd !== undefined
              ? { path: cwd, computed: false }
              : pathOf(argument);
        } else {
          resolved = pathOf(argument);
        }
        const where = file.getLineAndCharacterOfPosition(node.getStart(file)).line + 1;
        if (resolved === undefined) {
          found.push({
            path: "",
            listed: false,
            unresolved: `line ${where}: ${node.getText(file).slice(0, 120)}`,
          });
        } else if (resolved !== "outside") {
          found.push({ path: resolved.path, listed: isListing || isScan || resolved.computed });
        }
      }
    }
    ts.forEachChild(node, visit);
  }
  visit(file);
  return found;
}

/** What e2e/import-closure.bzl asks of its action, in the JSON file it writes. */
export interface ClosureRequest {
  /** The directory, from the root, that holds the harness's e2e/ and the specs: packages/dispatch. */
  readonly directory: string;
  /** The stack a browser group runs on, whose processes are roots of its closure; `none` for a
   *  group of Bun unit tests, whose roots are its files and the lane's preloads. */
  readonly stack: Stack | "none";
  /** The group's specs (or test files), from the directory. */
  readonly specs: readonly string[];
  /** More roots for a group of unit tests: the lane's preloads, each a path from the directory or
   *  a workspace package's specifier. */
  readonly roots?: readonly string[];
  /** Each workspace package whose imports the walk follows, by name: its directory from the root
   *  (WalkOptions.workspaces). The browser groups name none. */
  readonly workspaces?: Readonly<Record<string, string>>;
  /** What a module reads by path beside its imports (e2e/browser-reads.bzl, web/test-reads.bzl):
   *  the module from the directory, and each file it reads from the root. */
  readonly reads: Readonly<Record<string, readonly string[]>>;
  /** For a unit-test group: each module, from the directory, whose reads by path are declared,
   *  with or without files. The walk refuses a module of the closure that calls a file or process
   *  API (READS_FILES) and is not one of them, so a module that reads a file this group's targets
   *  would not hold, or walks a tree they would hold only part of, cannot join a closure unseen. */
  readonly readers?: readonly string[];
  /** For a unit-test group: each module, from the directory, that web/test-reads.bzl declares as
   *  reading only paths outside the tree (WEB_OUTSIDE: a temporary directory, /proc, a path its
   *  caller makes), so a path the walk cannot resolve is allowed there. A path it can resolve is
   *  still held to the module's entry. */
  readonly outside?: readonly string[];
  /** Each file the action declares: its path from the root, and its path from the execution root. */
  readonly files: Readonly<Record<string, string>>;
  /** The output directory, from the execution root. */
  readonly out: string;
}

/** The files a group's targets hold, each from the root under root: its import closure and what
 *  each module of the closure reads by path. */
export function groupInputs(request: ClosureRequest, root: string, read: Read): string[] {
  const packageDir = join(root, request.directory);
  const e2e = join(packageDir, "e2e");
  const specs = request.specs.map((spec) => join(packageDir, spec));
  let closure: string[];
  if (request.stack === "none") {
    const workspaces = new Map(
      Object.entries(request.workspaces ?? {}).map(([name, dir]) => [name, join(root, dir)])
    );
    const readers = new Set(request.readers ?? []);
    const options: WalkOptions = {
      workspaces,
      accounted: (path) => readers.has(relative(packageDir, path)),
      runtimeOnly: true,
    };
    const roots = (request.roots ?? []).map((root_) => {
      if (root_.startsWith(".") || !root_.startsWith("@")) return join(packageDir, root_);
      const name = root_.split("/").slice(0, 2).join("/");
      const dir = workspaces.get(name);
      if (!dir) throw new Error(`root ${root_} names no workspace package of the request`);
      const subpath = root_ === name ? "." : `./${root_.slice(name.length + 1)}`;
      const { module, manifest } = workspaceModule(dir, subpath, read);
      if (!module) throw new Error(`root ${root_}: ${name} exports no ${subpath}`);
      return [module, manifest];
    });
    // The package's own module settings (bundler): the one name tsconfig.base.json's `paths` maps
    // is the harness's, which tsc refuses in a unit test (TS6307).
    closure = moduleClosure([...roots.flat(), ...specs], read, new Map(), () => bundler, options);
    const undeclared = closure.filter(
      (path) =>
        /\.(?:[cm]?[jt]sx?)$/.test(path) &&
        !readers.has(relative(packageDir, path)) &&
        READS_FILES.test(read(path) ?? "")
    );
    if (undeclared.length > 0) {
      throw new Error(
        `these modules of the closure call a file or process API and have no entry in web/test-reads.bzl:\n  ${undeclared
          .map((path) => relative(packageDir, path))
          .join("\n  ")}`
      );
    }
    // Each path a module's file or listing calls are given is one its own entry (or the closure)
    // holds: a declared reader that gains a read of another file fails here, rather than running on
    // a key that does not hold the file. A listed directory, or a fixed one with a computed part
    // below it, is held only with every file below it the action holds named, subdirectories
    // included (a listing names them). A path the walk cannot resolve is refused, but in a module
    // whose entry is the whole lane (WEB_LANE): such a module may read any file of it.
    const inClosure = new Set(closure);
    const held = Object.keys(request.files);
    const unread: string[] = [];
    for (const path of closure) {
      if (!/\.(?:[cm]?[jt]sx?)$/.test(path)) continue;
      const module = relative(packageDir, path);
      const declared = new Set(request.reads[module] ?? []);
      const isHeld = (name: string) => declared.has(name) || inClosure.has(join(root, name));
      const wholeLane = declared.size >= held.length && held.length > 0 && held.every(isHeld);
      const outsideOnly = request.outside?.includes(module) ?? false;
      // The tests run in the package's directory (`bun run test:web` there).
      for (const { path: named, listed, unresolved } of literalReads(
        read(path) ?? "",
        path,
        packageDir,
        workspaces
      )) {
        if (unresolved !== undefined) {
          if (!wholeLane && !outsideOnly) {
            unread.push(`${module} ${unresolved}: a path the walk cannot resolve`);
          }
          continue;
        }
        const file = relative(root, named);
        // A path outside the tree (/proc, a temporary directory) is no file of any target's copy.
        if (file.startsWith("..")) continue;
        const under = file === "" ? "" : `${file}/`;
        if (listed) {
          const content = held.filter((name) => name.startsWith(under));
          if (content.length === 0) {
            unread.push(`${module} lists ${file}, of which the action holds no file`);
            continue;
          }
          const missing = content.filter((name) => !isHeld(name));
          if (missing.length > 0) {
            unread.push(`${module} lists ${file}, and its entry names not ${missing.join(", ")}`);
          }
          continue;
        }
        // A file call given a directory (existsSync of it, statSync) tests it, which the copy
        // answers alike where it holds a declared file below it.
        if (
          inClosure.has(named) ||
          declared.has(file) ||
          [...declared].some((entry) => entry.startsWith(under))
        )
          continue;
        unread.push(`${module} reads ${file}`);
      }
    }
    if (unread.length > 0) {
      throw new Error(
        `these reads are not among the module's reads in web/test-reads.bzl:\n  ${unread.join("\n  ")}`
      );
    }
  } else {
    closure = groupClosure(e2e, specs, request.stack, read);
  }
  const inputs = new Set<string>();
  for (const path of closure) {
    inputs.add(relative(root, path));
    for (const file of request.reads[relative(packageDir, path)] ?? []) inputs.add(file);
  }
  return [...inputs].sort();
}

/** The action's work, from the execution root: copies the group's inputs into the output directory
 *  at their paths from the root, and returns those paths. */
function writeGroupInputs(request: ClosureRequest, root: string): string[] {
  // The walk reads the files the action declares and no other, sandboxed or not: an import of any
  // other file is unresolved and fails the action, so the output never rests on an undeclared file.
  // The tsconfig files the resolver takes its options from are read the same way (programOptions).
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
