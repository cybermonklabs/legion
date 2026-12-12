import { type Dirent, existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import * as ts from "typescript";

import { OPENAPI_DOCUMENTS, readOpenApiEntries } from "../openapi-entries";

export interface OpenApiParameter {
  readonly name?: string;
  readonly in?: string;
}

export interface OpenApiOperation {
  readonly parameters?: readonly OpenApiParameter[];
}

export interface OpenApiSchema {
  readonly properties?: Readonly<Record<string, unknown>>;
}

export interface OpenApiDocument {
  readonly components?: {
    readonly schemas?: Readonly<Record<string, OpenApiSchema>>;
  };
  readonly paths?: Readonly<Record<string, Readonly<Record<string, OpenApiOperation>>>>;
}

export interface CensusSourceFile {
  readonly abs: string;
  readonly rel: string;
  readonly sf: ts.SourceFile;
}

export interface CensusTree {
  readonly packageDir: string;
  readonly program: ts.Program;
  readonly checker: ts.TypeChecker;
  readonly productionFiles: readonly CensusSourceFile[];
  /** Every `.ts` and `.tsx` file under `packageDir`, excluding `.d.ts`, outside `node_modules`,
   *  dot-directories and `SKIPPED_DIRS` (the build output `web/dist`, and Playwright's
   *  `e2e/test-results`, `e2e/__recordings__` and `e2e/__screenshots__`). Read by
   *  `fetch-to-dispatch`. */
  readonly allPackageFiles: readonly string[];
  readonly unknownReasons: readonly string[];
  readonly openapiDocs: readonly OpenApiDocument[];
  readonly compilerOptions: ts.CompilerOptions;
  readonly host: ts.CompilerHost;
  readonly resolutionCache: ts.ModuleResolutionCache;
  fileExists(abs: string): boolean;
  readFile(abs: string): string | undefined;
  relPath(abs: string): string;
}

/** Directories of `packages/dispatch` whose files the census never reads, besides `node_modules`
 *  and dot-directories: the web app's build output and what Playwright writes under `e2e/`. */
const SKIPPED_DIRS = [
  "web/dist",
  "e2e/test-results",
  "e2e/__recordings__",
  "e2e/__screenshots__",
] as const;

function toPosixPath(path: string): string {
  return path.replace(/\\/g, "/");
}

/**
 * Exact boundary between production files and test/spec/fixture files (relative to
 * `packages/dispatch`, POSIX slashes):
 * - Playwright's default `.spec`/`.test` names with optional `c`/`m` before `js`/`ts` and
 *   optional `x`, in any case: Playwright 1.64.1, `lib/common/index.js` (`testMatch` and
 *   `createFileMatcher` with `nocase: true`).
 * - bun test's `.test`, `_test`, `.spec`, `_spec` names with `ts`, `tsx`, `js`, `jsx`, `mjs`,
 *   `cjs`, `mts`, or `cts` extensions, in any case: the files bun 1.4.4's `bun test <directory>`
 *   collects, including a name that is the token alone, such as `.test.ts`.
 * - Playwright's unanchored `.e2e.ts` match (also taking `.e2e.tsx`):
 *   `e2e/playwright.config.ts`; its project matchers and those in `e2e/configurations.ts` narrow
 *   this pattern, including plain-HTTP, visual, stub, bus, clock and multiprocess specs.
 * - fixture names: `e2e/__tests__/fixtures/{row-keys,shard-groups,worker-exit}.config.ts` take
 *   `.fixture.ts`; `e2e/__tests__/fixtures/doubled-project.config.ts` adds `activity.e2e.ts`.
 * - test-support and fixture directories: any path segment named `__tests__`, `fixtures`, or
 *   `__fixtures__`.
 * - other fixture files by name: basename ending in `fixture(s).ts(x)` or `.fixture(s).ts(x)`
 *   (e.g. `inbox-fixture.ts`, `issue-fixtures.tsx`, `row.fixture.ts`).
 * - declaration-only files: `*.d.ts`
 *
 * Files matched here are excluded from production files (counted only by `fetch-to-dispatch`).
 */
export function isTestOrFixturePath(rel: string): boolean {
  const normalized = toPosixPath(rel);
  return (
    /\.(spec|test)\.[cm]?[jt]sx?$/i.test(normalized) ||
    /[._](test|spec)\.(ts|tsx|js|jsx|mjs|cjs|mts|cts)$/i.test(normalized) ||
    /\.e2e\.ts/.test(normalized) ||
    /(^|\/)(__tests__|__fixtures__|fixtures)\//.test(normalized) ||
    /(^|[/.-])fixtures?(\.[^./]+)*\.tsx?$/i.test(normalized) ||
    normalized.endsWith(".d.ts")
  );
}

/** Whether the census skips `abs`: a path outside `packageDir`, in a `node_modules`, or in one of
 *  `SKIPPED_DIRS`. */
export function isSkippedPackagePath(packageDir: string, abs: string): boolean {
  const rel = toPosixPath(relative(packageDir, abs));
  if (rel.startsWith("..") || /(^|\/)node_modules(\/|$)/.test(rel)) return true;
  return SKIPPED_DIRS.some((dir) => rel === dir || rel.startsWith(`${dir}/`));
}

function hasErrorCode(error: unknown, code: string): boolean {
  return error instanceof Error && "code" in error && error.code === code;
}

/** Lists every `.ts`/`.tsx` file (excluding `.d.ts`) under `packageDir` outside `node_modules`,
 *  dot-directories and `SKIPPED_DIRS`, in no particular order. A directory it cannot list and a
 *  link it cannot follow are each an unknown reason, since the files under them would be left out
 *  of the counts; one that is gone (`ENOENT`) is skipped. */
function listPackageTypeScriptFiles(packageDir: string): {
  readonly files: string[];
  readonly unknownReasons: string[];
} {
  const files: string[] = [];
  const unknownReasons: string[] = [];
  const record = (what: string, error: unknown): void => {
    if (hasErrorCode(error, "ENOENT")) return;
    unknownReasons.push(`${what}: ${error instanceof Error ? error.message : String(error)}`);
  };
  const walk = (dir: string): void => {
    let entries: Dirent[];
    try {
      entries = readdirSync(dir, { withFileTypes: true });
    } catch (error) {
      record(`cannot list ${dir}`, error);
      return;
    }
    for (const entry of entries) {
      if (entry.name.startsWith(".")) continue;
      const full = join(dir, entry.name);
      let isDirectory = entry.isDirectory();
      if (entry.isSymbolicLink()) {
        // A link is followed to what it names; one that names nothing is skipped.
        try {
          isDirectory = statSync(full).isDirectory();
        } catch (error) {
          record(`cannot follow the link ${full}`, error);
          continue;
        }
      }
      if (isDirectory) {
        if (!isSkippedPackagePath(packageDir, full)) walk(full);
      } else if (/\.tsx?$/.test(entry.name) && !entry.name.endsWith(".d.ts")) {
        files.push(full);
      }
    }
  };
  walk(packageDir);
  return { files, unknownReasons };
}

/** Reads `abs` as UTF-8, or undefined when no file is there. */
function readTextFile(abs: string): string | undefined {
  try {
    return readFileSync(abs, "utf8");
  } catch (error) {
    if (hasErrorCode(error, "ENOENT") || hasErrorCode(error, "ENOTDIR")) return undefined;
    throw error;
  }
}

/** Collects every static/dynamic module specifier literal inside `sf`. */
export function collectModuleSpecifiers(sf: ts.SourceFile): ts.StringLiteralLike[] {
  const specs: ts.StringLiteralLike[] = [];
  const visit = (node: ts.Node): void => {
    if (
      (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) &&
      node.moduleSpecifier !== undefined &&
      ts.isStringLiteralLike(node.moduleSpecifier)
    ) {
      specs.push(node.moduleSpecifier);
    } else if (
      ts.isCallExpression(node) &&
      node.expression.kind === ts.SyntaxKind.ImportKeyword &&
      node.arguments.length > 0 &&
      ts.isStringLiteralLike(node.arguments[0])
    ) {
      specs.push(node.arguments[0]);
    } else if (
      ts.isImportTypeNode(node) &&
      ts.isLiteralTypeNode(node.argument) &&
      ts.isStringLiteralLike(node.argument.literal)
    ) {
      specs.push(node.argument.literal);
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  return specs;
}

export interface BuildFromFilesOptions {
  readonly packageDir: string;
  readonly allPackageFiles: readonly string[];
  readonly compilerOptions: ts.CompilerOptions;
  readonly host: ts.CompilerHost;
  readonly openapiDocs: readonly OpenApiDocument[];
  readonly fileExists: (abs: string) => boolean;
  readonly readFile: (abs: string) => string | undefined;
  readonly extraRootFiles?: readonly string[];
  /** The files of the browser tests' program (`e2e/tsconfig.json`), whose non-test files under
   *  `e2e/` are roots; absent, the roots are the non-test files of `allPackageFiles` under `e2e/`. */
  readonly e2eProgramFiles?: readonly string[];
  /** Reasons the census cannot complete that were found before the program is built, such as an
   *  OpenAPI document whose committed entries cannot be read. */
  readonly unknownReasons?: readonly string[];
}

/**
 * Builds the typed census program over the package's production entry points (`web/src/main.tsx`,
 * every non-test `e2e/` file, and `web/src/api/types.ts` if present) so memory stays well under
 * 2 GiB while resolving every imported module (including workspace packages outside
 * `packages/dispatch`). Test, e2e spec, and script files outside the typed program remain listed
 * in `allPackageFiles` and are scanned by `fetch-to-dispatch`.
 */
export function buildCensusTreeFromFiles(params: BuildFromFilesOptions): CensusTree {
  const packageDir = resolve(params.packageDir);
  const relPath = (abs: string): string => toPosixPath(relative(packageDir, resolve(abs)));
  const isInsidePackage = (abs: string): boolean => {
    const normalized = resolve(abs);
    return (
      normalized.startsWith(`${packageDir}/`) &&
      !normalized.includes("/node_modules/") &&
      !isSkippedPackagePath(packageDir, normalized)
    );
  };

  const mainAbs = join(packageDir, "web/src/main.tsx");
  const apiTypesAbs = join(packageDir, "web/src/api/types.ts");
  const packageSet = new Set(params.allPackageFiles.map((f) => resolve(f)));

  const rootSet = new Set<string>();
  if (packageSet.has(mainAbs)) rootSet.add(mainAbs);
  if (packageSet.has(apiTypesAbs)) rootSet.add(apiTypesAbs);
  for (const abs of params.e2eProgramFiles ?? params.allPackageFiles) {
    const rel = relPath(abs);
    if (rel.startsWith("e2e/") && !isTestOrFixturePath(rel)) {
      rootSet.add(resolve(abs));
    }
  }
  for (const extra of params.extraRootFiles ?? []) rootSet.add(resolve(extra));

  const resolutionCache = ts.createModuleResolutionCache(
    packageDir,
    (f) => params.host.getCanonicalFileName(f),
    params.compilerOptions
  );

  const program = ts.createProgram({
    host: params.host,
    options: params.compilerOptions,
    rootNames: [...rootSet],
  });
  const checker = program.getTypeChecker();

  const unknownReasons = [...(params.unknownReasons ?? [])];
  if (params.allPackageFiles.length === 0) {
    unknownReasons.push(`no TypeScript files found under ${packageDir}`);
  }

  // BFS from web/src/main.tsx following static and dynamic imports.
  const reachedFromMain = new Set<string>();
  const visitedForReach = new Set<string>();
  const mainSf = program.getSourceFile(mainAbs);
  if (mainSf === undefined) {
    unknownReasons.push(
      `entry point ${mainAbs} is missing or cannot be read, so no file of web/src is reached`
    );
  } else {
    const queue: ts.SourceFile[] = [mainSf];
    visitedForReach.add(resolve(mainSf.fileName));
    reachedFromMain.add(relPath(mainSf.fileName));

    for (let next = 0; next < queue.length; next++) {
      const current = queue[next];
      for (const spec of collectModuleSpecifiers(current)) {
        const resolved = ts.resolveModuleName(
          spec.text,
          current.fileName,
          params.compilerOptions,
          params.host,
          resolutionCache
        );
        const targetAbs = resolved.resolvedModule?.resolvedFileName;
        if (targetAbs === undefined) continue;
        const normalizedTarget = resolve(targetAbs);
        if (visitedForReach.has(normalizedTarget)) continue;
        visitedForReach.add(normalizedTarget);

        if (isInsidePackage(normalizedTarget)) {
          const targetRel = relPath(normalizedTarget);
          if (isTestOrFixturePath(targetRel)) continue;
          reachedFromMain.add(targetRel);
          const targetSf = program.getSourceFile(normalizedTarget);
          if (targetSf !== undefined) queue.push(targetSf);
        }
      }
    }
  }

  // Verify every import in non-declaration, non-node_modules source files resolves.
  for (const sf of program.getSourceFiles()) {
    if (sf.isDeclarationFile || sf.fileName.includes("/node_modules/")) continue;
    const sfAbs = resolve(sf.fileName);
    const label = isInsidePackage(sfAbs) ? relPath(sfAbs) : sfAbs;
    for (const spec of collectModuleSpecifiers(sf)) {
      const resolved = ts.resolveModuleName(
        spec.text,
        sf.fileName,
        params.compilerOptions,
        params.host,
        resolutionCache
      );
      if (resolved.resolvedModule === undefined) {
        const sym = checker.getSymbolAtLocation(spec);
        if (sym === undefined) {
          const line = sf.getLineAndCharacterOfPosition(spec.getStart(sf)).line + 1;
          unknownReasons.push(`unresolved import "${spec.text}" at ${label}:${line}`);
        }
      }
    }
  }

  // Production files: reached from web/src/main.tsx OR non-test files under e2e/, strictly inside
  // packages/dispatch: a file outside it that the program resolves is never counted.
  const productionFiles: CensusSourceFile[] = [];
  for (const sf of program.getSourceFiles()) {
    if (sf.isDeclarationFile) continue;
    const abs = resolve(sf.fileName);
    if (!isInsidePackage(abs)) continue;
    const rel = relPath(abs);
    if (isTestOrFixturePath(rel)) continue;
    if (reachedFromMain.has(rel) || rel.startsWith("e2e/")) {
      productionFiles.push({ abs, rel, sf });
    }
  }
  productionFiles.sort((a, b) => a.rel.localeCompare(b.rel));

  return {
    allPackageFiles: [...packageSet].sort(),
    checker,
    compilerOptions: params.compilerOptions,
    fileExists: params.fileExists,
    host: params.host,
    openapiDocs: params.openapiDocs,
    packageDir,
    productionFiles,
    program,
    readFile: params.readFile,
    relPath,
    resolutionCache,
    unknownReasons,
  };
}

/** Where `OPENAPI_DOCUMENTS`' entry directories lie, relative to the package the census reads. */
const SCHEMAS_FROM_PACKAGE = "../contracts/schemas";

/** Reads both OpenAPI documents `hand-written-wire-type` matches against, each from its committed
 *  entries (`readOpenApiEntries`), since the assembled documents are not committed. A directory
 *  that cannot be read, that holds a file that does not parse or is no entry, or that holds a path
 *  that is not a JSON object is an unknown reason rather than a document left out: without it
 *  `hand-written-wire-type` would count too few. */
function readOpenApiDocs(packageDir: string): {
  readonly docs: OpenApiDocument[];
  readonly unknownReasons: string[];
} {
  const docs: OpenApiDocument[] = [];
  const unknownReasons: string[] = [];
  for (const name of OPENAPI_DOCUMENTS) {
    const directory = resolve(packageDir, SCHEMAS_FROM_PACKAGE, name);
    try {
      const { components, paths } = readOpenApiEntries(directory);
      const notObject = Object.entries(paths).find(
        ([, item]) => item === null || typeof item !== "object" || Array.isArray(item)
      );
      if (notObject !== undefined) {
        unknownReasons.push(`OpenAPI path ${notObject[0]} of ${directory} is not a JSON object`);
      } else {
        docs.push({ components: { schemas: components.schemas }, paths } as OpenApiDocument);
      }
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      unknownReasons.push(`cannot read OpenAPI entries ${directory}: ${message}`);
    }
  }
  return { docs, unknownReasons };
}

/** Options that say only whether and where `tsc -b` writes a program's outputs, and which file
 *  the options came from. The census writes nothing, so two programs that differ only in these
 *  check alike, and it builds its program without them. */
const BUILD_OUTPUT_OPTIONS: Readonly<Record<string, true>> = {
  composite: true,
  configFilePath: true,
  declaration: true,
  declarationMap: true,
  emitDeclarationOnly: true,
  incremental: true,
  noEmit: true,
  outDir: true,
  rootDir: true,
  tsBuildInfoFile: true,
};

function isBuildOutputOption(name: string): boolean {
  return Object.hasOwn(BUILD_OUTPUT_OPTIONS, name);
}

/** The compiler options and host every census program is built with: no emit, no library checks,
 *  and no JSDoc parsing, since no kind reads JSDoc. */
function censusCompiler(options: ts.CompilerOptions): {
  readonly compilerOptions: ts.CompilerOptions;
  readonly host: ts.CompilerHost;
} {
  const compilerOptions: ts.CompilerOptions = {
    ...Object.fromEntries(Object.entries(options).filter(([name]) => !isBuildOutputOption(name))),
    declaration: false,
    noEmit: true,
    skipDefaultLibCheck: true,
    skipLibCheck: true,
  };
  const host = ts.createCompilerHost(compilerOptions);
  host.jsDocParsingMode = ts.JSDocParsingMode.ParseNone;
  return { compilerOptions, host };
}

/** TypeScript's parse of the project file `configPath`, every `extends` read. A file it cannot
 *  read or parse throws, naming it. */
function parseProject(configPath: string): ts.ParsedCommandLine {
  const read = ts.readConfigFile(configPath, ts.sys.readFile);
  if (read.error !== undefined) {
    throw new Error(
      `cannot read ${configPath}: ${ts.flattenDiagnosticMessageText(read.error.messageText, " ")}`
    );
  }
  const parsed = ts.parseJsonConfigFileContent(
    read.config,
    ts.sys,
    dirname(configPath),
    undefined,
    configPath
  );
  if (parsed.errors.length > 0) {
    throw new Error(
      `cannot parse ${configPath}: ${ts.flattenDiagnosticMessageText(parsed.errors[0].messageText, " ")}`
    );
  }
  return parsed;
}

/** The names of the options that differ between `a` and `b`, besides `BUILD_OUTPUT_OPTIONS`. */
function differingOptions(a: ts.CompilerOptions, b: ts.CompilerOptions): string[] {
  const names = new Set([...Object.keys(a), ...Object.keys(b)]);
  return [...names]
    .filter((name) => !isBuildOutputOption(name))
    .filter((name) => JSON.stringify(a[name]) !== JSON.stringify(b[name]))
    .sort();
}

/** What the census reads of the package's project files: the options of its one program, the
 *  files those project files list, the files of the browser tests' program where there is one,
 *  and each reason the census cannot complete. */
interface CensusProjects {
  readonly options: ts.CompilerOptions;
  readonly fileNames: readonly string[];
  readonly e2eProgramFiles?: readonly string[];
  readonly unknownReasons: readonly string[];
}

/** Reads `tsconfig.json` of `absDir`. A file with no references is the one program the census
 *  builds from. A solution of programs (`tsc -b`) holds the census's roots in two of them: the app
 *  program, the one that lists `web/src/main.tsx`, and the browser tests' program,
 *  `e2e/tsconfig.json`. The census reads both under one checker, so it takes the app program's
 *  options and is UNKNOWN where the two programs check under different ones, or where either
 *  program is missing. */
function readCensusProjects(absDir: string, configPath: string): CensusProjects {
  const root = parseProject(configPath);
  const references = root.projectReferences ?? [];
  if (references.length === 0) {
    return { options: root.options, fileNames: root.fileNames, unknownReasons: [] };
  }
  const programs = references.map((reference) => {
    const path = resolve(ts.resolveProjectReferencePath(reference));
    return { path, parsed: parseProject(path) };
  });
  const mainAbs = join(absDir, "web/src/main.tsx");
  const e2eConfig = join(absDir, "e2e/tsconfig.json");
  const app = programs.find(({ parsed }) =>
    parsed.fileNames.some((fileName) => resolve(fileName) === mainAbs)
  );
  const e2e = programs.find(({ path }) => path === e2eConfig);
  const fileNames = programs.flatMap(({ parsed }) => parsed.fileNames);
  const unknownReasons: string[] = [];
  if (app === undefined) {
    unknownReasons.push(`no program that ${configPath} references lists ${mainAbs}`);
  }
  if (e2e === undefined) {
    unknownReasons.push(`${configPath} references no ${e2eConfig}`);
  }
  if (app !== undefined && e2e !== undefined) {
    const differing = differingOptions(app.parsed.options, e2e.parsed.options);
    if (differing.length > 0) {
      unknownReasons.push(
        `${app.path} and ${e2e.path} check under different options (${differing.join(", ")}), and the census reads both under one checker`
      );
    }
  }
  return {
    options: (app ?? e2e)?.parsed.options ?? root.options,
    fileNames,
    e2eProgramFiles: e2e?.parsed.fileNames ?? [],
    unknownReasons,
  };
}

export const DEFAULT_PACKAGE_DIR = resolve(import.meta.dir, "../../..");

/** Builds the census tree for a real `packages/dispatch` checkout on disk. */
export function buildCensusTree(packageDir = DEFAULT_PACKAGE_DIR): CensusTree {
  const absDir = resolve(packageDir);
  const configPath = join(absDir, "tsconfig.json");
  if (!existsSync(configPath)) {
    return buildCensusTreeFromFiles({
      ...censusCompiler({}),
      allPackageFiles: [],
      fileExists: existsSync,
      openapiDocs: [],
      packageDir: absDir,
      readFile: readTextFile,
    });
  }

  const projects = readCensusProjects(absDir, configPath);
  const isPackageSource = (abs: string): boolean =>
    abs.startsWith(`${absDir}/`) &&
    !isSkippedPackagePath(absDir, abs) &&
    /\.tsx?$/.test(abs) &&
    !abs.endsWith(".d.ts");
  const listing = listPackageTypeScriptFiles(absDir);
  const allSet = new Set<string>(listing.files);
  for (const fileName of projects.fileNames) {
    const abs = resolve(fileName);
    if (isPackageSource(abs)) allSet.add(abs);
  }

  const openapi = readOpenApiDocs(absDir);
  return buildCensusTreeFromFiles({
    ...censusCompiler(projects.options),
    allPackageFiles: [...allSet].sort(),
    e2eProgramFiles: projects.e2eProgramFiles
      ?.map((fileName) => resolve(fileName))
      .filter(isPackageSource),
    fileExists: existsSync,
    openapiDocs: openapi.docs,
    packageDir: absDir,
    readFile: readTextFile,
    unknownReasons: [
      ...listing.unknownReasons,
      ...openapi.unknownReasons,
      ...projects.unknownReasons,
    ],
  });
}
