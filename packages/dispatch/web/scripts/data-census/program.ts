import { existsSync, readdirSync, readFileSync, type Stats, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import * as ts from "typescript";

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
  /** Every `.ts` and `.tsx` file under `packageDir` outside `node_modules` and build outputs
   *  (`web/dist`, `web/dist-b`), excluding `.d.ts`. Read by `fetch-to-dispatch`. */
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

const SKIPPED_DIRS: Record<string, true> = {
  __recordings__: true,
  __screenshots__: true,
  dist: true,
  "dist-b": true,
  node_modules: true,
  "test-results": true,
};

export function toPosixPath(path: string): string {
  return path.replace(/\\/g, "/");
}

/**
 * Exact boundary between production files and test/spec/fixture files (relative to
 * `packages/dispatch`, POSIX slashes):
 * - unit tests: `*.test.ts`, `*.test.tsx`
 * - Playwright specs (including `.stub.e2e.ts`, `.bus.e2e.ts`, `.multiprocess.e2e.ts`):
 *   `*.e2e.ts`, `*.e2e.tsx`
 * - test-support and fixture directories: any path segment named `__tests__`, `fixtures`, or
 *   `__fixtures__`
 * - fixture files by name: basename ending in `fixture(s).ts(x)` or `.fixture(s).ts(x)`
 *   (e.g. `inbox-fixture.ts`, `issue-fixtures.tsx`, `row.fixture.ts`)
 * - declaration-only files: `*.d.ts`
 *
 * Files matched here are excluded from production files (counted only by `fetch-to-dispatch`).
 */
export function isTestOrFixturePath(rel: string): boolean {
  const normalized = toPosixPath(rel);
  return (
    /\.test\.tsx?$/.test(normalized) ||
    /\.e2e\.tsx?$/.test(normalized) ||
    /(^|\/)(__tests__|__fixtures__|fixtures)\//.test(normalized) ||
    /(^|[/.-])fixtures?(\.[^./]+)*\.tsx?$/i.test(normalized) ||
    normalized.endsWith(".d.ts")
  );
}

function isSkippedPackagePath(packageDir: string, abs: string): boolean {
  const rel = toPosixPath(relative(packageDir, abs));
  if (rel.startsWith("..") || rel.includes("/node_modules/") || rel.startsWith("node_modules/")) {
    return true;
  }
  if (
    rel === "web/dist" ||
    rel.startsWith("web/dist/") ||
    rel === "web/dist-b" ||
    rel.startsWith("web/dist-b/") ||
    rel === "e2e/test-results" ||
    rel.startsWith("e2e/test-results/") ||
    rel === "e2e/__recordings__" ||
    rel.startsWith("e2e/__recordings__/") ||
    rel === "e2e/__screenshots__" ||
    rel.startsWith("e2e/__screenshots__/")
  ) {
    return true;
  }
  return false;
}

/** Recursively lists every `.ts`/`.tsx` file (excluding `.d.ts`) under `packageDir` outside
 *  `node_modules` and the build outputs (`web/dist`, `web/dist-b`). */
export function listPackageTypeScriptFiles(packageDir: string): string[] {
  const out: string[] = [];
  const walk = (dir: string): void => {
    let entries: string[];
    try {
      entries = readdirSync(dir).sort();
    } catch {
      return;
    }
    for (const name of entries) {
      if (name.startsWith(".")) continue;
      const full = join(dir, name);
      let stat: Stats;
      try {
        stat = statSync(full);
      } catch {
        continue;
      }
      if (stat.isDirectory()) {
        if (name === "node_modules") continue;
        if (SKIPPED_DIRS[name] === true && isSkippedPackagePath(packageDir, full)) continue;
        walk(full);
      } else if (/\.tsx?$/.test(name) && !name.endsWith(".d.ts")) {
        if (!isSkippedPackagePath(packageDir, full)) out.push(full);
      }
    }
  };
  walk(packageDir);
  return out;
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
  for (const abs of params.allPackageFiles) {
    const rel = relPath(abs);
    if (rel.startsWith("e2e/") && !isTestOrFixturePath(rel)) {
      rootSet.add(resolve(abs));
    }
  }
  const hasRealRoots = rootSet.size > 0;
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

  const unknownReasons: string[] = [];
  if (!hasRealRoots && params.allPackageFiles.length === 0) {
    unknownReasons.push(`no TypeScript files found under ${packageDir}`);
  }

  // BFS from web/src/main.tsx following static and dynamic imports.
  const reachedFromMain = new Set<string>();
  const visitedForReach = new Set<string>();
  const mainSf = program.getSourceFile(mainAbs);
  if (mainSf !== undefined) {
    const queue: ts.SourceFile[] = [mainSf];
    visitedForReach.add(resolve(mainSf.fileName));
    reachedFromMain.add(relPath(mainSf.fileName));

    while (queue.length > 0) {
      const current = queue.shift();
      if (current === undefined) continue;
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
  // packages/dispatch (D3).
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

function readOpenApiDocs(packageDir: string): OpenApiDocument[] {
  const candidates = [
    resolve(packageDir, "../contracts/schemas/dispatch-openapi.json"),
    resolve(packageDir, "../contracts/schemas/dispatch-openapi-v2.json"),
  ];
  const docs: OpenApiDocument[] = [];
  for (const path of candidates) {
    if (!existsSync(path)) continue;
    try {
      const parsed = JSON.parse(readFileSync(path, "utf8")) as OpenApiDocument;
      docs.push(parsed);
    } catch {
      // Leave unreadable schema out; validation catches missing schemas via unknownReasons if needed.
    }
  }
  return docs;
}

export const DEFAULT_PACKAGE_DIR = resolve(import.meta.dir, "../../..");

/** Builds the census tree for a real `packages/dispatch` checkout on disk. */
export function buildCensusTree(packageDir = DEFAULT_PACKAGE_DIR): CensusTree {
  const absDir = resolve(packageDir);
  const configPath = join(absDir, "tsconfig.json");
  if (!existsSync(configPath)) {
    const compilerOptions: ts.CompilerOptions = {
      noEmit: true,
      skipDefaultLibCheck: true,
      skipLibCheck: true,
    };
    const host = ts.createCompilerHost(compilerOptions);
    host.jsDocParsingMode = ts.JSDocParsingMode.ParseNone;
    return buildCensusTreeFromFiles({
      allPackageFiles: [],
      compilerOptions,
      fileExists: existsSync,
      host,
      openapiDocs: [],
      packageDir: absDir,
      readFile: (abs) => (existsSync(abs) ? readFileSync(abs, "utf8") : undefined),
    });
  }

  const read = ts.readConfigFile(configPath, ts.sys.readFile);
  if (read.error !== undefined) {
    throw new Error(
      `cannot read ${configPath}: ${ts.flattenDiagnosticMessageText(read.error.messageText, " ")}`
    );
  }
  const parsed = ts.parseJsonConfigFileContent(read.config, ts.sys, dirname(configPath));
  if (parsed.errors.length > 0) {
    throw new Error(
      `cannot parse ${configPath}: ${ts.flattenDiagnosticMessageText(parsed.errors[0].messageText, " ")}`
    );
  }

  const allSet = new Set<string>(listPackageTypeScriptFiles(absDir));
  for (const fileName of parsed.fileNames) {
    const abs = resolve(fileName);
    if (
      abs.startsWith(`${absDir}/`) &&
      !isSkippedPackagePath(absDir, abs) &&
      /\.tsx?$/.test(abs) &&
      !abs.endsWith(".d.ts")
    ) {
      allSet.add(abs);
    }
  }

  const compilerOptions: ts.CompilerOptions = {
    ...parsed.options,
    declaration: false,
    noEmit: true,
    skipDefaultLibCheck: true,
    skipLibCheck: true,
  };
  const host = ts.createCompilerHost(compilerOptions);
  host.jsDocParsingMode = ts.JSDocParsingMode.ParseNone;

  return buildCensusTreeFromFiles({
    allPackageFiles: [...allSet].sort(),
    compilerOptions,
    fileExists: existsSync,
    host,
    openapiDocs: readOpenApiDocs(absDir),
    packageDir: absDir,
    readFile: (abs) => (existsSync(abs) ? readFileSync(abs, "utf8") : undefined),
  });
}
