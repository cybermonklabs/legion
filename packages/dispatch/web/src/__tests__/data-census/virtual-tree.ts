import { dirname, join, resolve } from "node:path";
import * as ts from "typescript";

import {
  buildCensusTreeFromFiles,
  type CensusTree,
  type OpenApiDocument,
} from "../../../scripts/data-census/program";

const VIRTUAL_ROOT = "/virtual/packages/dispatch";
const REAL_TS_LIB_DIR = dirname(ts.getDefaultLibFilePath({ target: ts.ScriptTarget.ES2022 }));

/** Shared cached lib `SourceFile`s so virtual test programs never re-parse TypeScript's lib set. */
const libSourceCache = new Map<string, ts.SourceFile>();

/** Minimal ambient lib covering Promise, Array, Record, Partial, JSON, fetch, setTimeout,
 *  setInterval, SharedWorker, URL, Response, window, globalThis, self, and Bun. Keeping virtual
 *  programs on this small cached lib keeps the entire `data-census/` unit suite fast and well
 *  under 150 MiB instead of loading full DOM declarations per test. */
const MINIMAL_LIB_PATH = "/virtual/lib.minimal.d.ts";
const MINIMAL_LIB_TEXT = `
interface Function {}
interface Object {}
interface Boolean {}
interface Number {}
interface String {
  readonly length: number;
  startsWith(s: string): boolean;
  includes(s: string): boolean;
}
interface RegExp {}
interface IArguments {}
interface Array<T> {
  readonly length: number;
  map<U>(fn: (v: T) => U): U[];
}
interface ReadonlyArray<T> {
  readonly length: number;
  map<U>(fn: (v: T) => U): U[];
}
interface PromiseLike<T> {
  then<TResult1 = T>(onfulfilled?: ((value: T) => TResult1 | PromiseLike<TResult1>) | null): PromiseLike<TResult1>;
}
interface Promise<T> extends PromiseLike<T> {
  catch<TResult = never>(onrejected?: ((reason: unknown) => TResult | PromiseLike<TResult>) | null): Promise<T | TResult>;
}
declare var Promise: {
  resolve<T>(value: T): Promise<T>;
};
type Record<K extends keyof any, T> = { [P in K]: T };
type Partial<T> = { [P in keyof T]?: T[P] };
type Readonly<T> = { readonly [P in keyof T]: T[P] };
type Omit<T, K extends keyof any> = { [P in Exclude<keyof T, K>]: T[P] };
type Pick<T, K extends keyof T> = { [P in K]: T[P] };
type Exclude<T, U> = T extends U ? never : T;
type NonNullable<T> = T & {};

interface JSON {
  parse(text: string): any;
  stringify(value: unknown): string;
}
declare var JSON: JSON;

interface Response {
  ok: boolean;
  status: number;
  json(): Promise<any>;
  text(): Promise<string>;
}
interface RequestInit {
  method?: string;
  body?: unknown;
  headers?: unknown;
}
declare class URL {
  constructor(url: string | URL, base?: string | URL);
  href: string;
}
declare function fetch(input: string | URL, init?: RequestInit): Promise<Response>;
declare function setTimeout(handler: (...args: unknown[]) => void, timeout?: number): number;
declare function setInterval(handler: (...args: unknown[]) => void, timeout?: number): number;
declare class SharedWorker {
  constructor(scriptURL: string | URL);
}
interface WindowLike {
  fetch: typeof fetch;
  setTimeout: typeof setTimeout;
  setInterval: typeof setInterval;
}
declare var window: WindowLike;
declare var self: WindowLike;
declare var globalThis: WindowLike;
declare var Bun: { fetch: typeof fetch };
`;

function cachedLibSource(
  fileName: string,
  languageVersion: ts.ScriptTarget | ts.CreateSourceFileOptions
): ts.SourceFile | undefined {
  if (fileName === MINIMAL_LIB_PATH) {
    let sf = libSourceCache.get(fileName);
    if (sf === undefined) {
      sf = ts.createSourceFile(fileName, MINIMAL_LIB_TEXT, languageVersion, true, ts.ScriptKind.TS);
      libSourceCache.set(fileName, sf);
    }
    return sf;
  }
  const realPath = join(REAL_TS_LIB_DIR, fileName.replace(/^.*\//, ""));
  let sf = libSourceCache.get(realPath);
  if (sf !== undefined) return sf;
  const text = ts.sys.readFile(realPath);
  if (text === undefined) return undefined;
  sf = ts.createSourceFile(realPath, text, languageVersion, true, ts.ScriptKind.TS);
  libSourceCache.set(realPath, sf);
  return sf;
}

export interface VirtualTreeOptions {
  /** Files under `/virtual/packages/dispatch`, keyed by relative path (e.g. `"web/src/main.tsx"`),
   *  or absolute paths outside `packages/dispatch` (starting with `"/"`, e.g.
   *  `"/virtual/packages/contracts/src/index.ts"`). */
  readonly files: Readonly<Record<string, string>>;
  /** Optional `tsconfig.json` `include` globs; defaults to the real package's include list. */
  readonly openapiDocs?: readonly OpenApiDocument[];
  /** Non-TS files that exist in the virtual package (e.g. `web/src/api/hand-written-shapes.md`). */
  readonly extraExistingFiles?: readonly string[];
}

export function createVirtualTree(options: VirtualTreeOptions): CensusTree {
  const fileMap = new Map<string, string>();
  const packageTsFiles: string[] = [];
  const existingFiles = new Set<string>();

  for (const [key, content] of Object.entries(options.files)) {
    const abs = key.startsWith("/") ? resolve(key) : resolve(VIRTUAL_ROOT, key);
    fileMap.set(abs, content);
    existingFiles.add(abs);
    if (
      abs.startsWith(`${VIRTUAL_ROOT}/`) &&
      !abs.includes("/node_modules/") &&
      !abs.startsWith(`${VIRTUAL_ROOT}/web/dist/`) &&
      !abs.startsWith(`${VIRTUAL_ROOT}/web/dist-b/`) &&
      /\.tsx?$/.test(abs) &&
      !abs.endsWith(".d.ts")
    ) {
      packageTsFiles.push(abs);
    }
  }
  for (const extra of options.extraExistingFiles ?? []) {
    const abs = extra.startsWith("/") ? resolve(extra) : resolve(VIRTUAL_ROOT, extra);
    existingFiles.add(abs);
  }

  const compilerOptions: ts.CompilerOptions = {
    jsx: ts.JsxEmit.ReactJSX,
    module: ts.ModuleKind.ESNext,
    moduleResolution: ts.ModuleResolutionKind.Bundler,
    noEmit: true,
    noLib: true,
    skipDefaultLibCheck: true,
    skipLibCheck: true,
    strict: true,
    target: ts.ScriptTarget.ES2022,
  };

  const host: ts.CompilerHost = {
    fileExists: (fileName) => {
      const normalized = resolve(fileName);
      return fileMap.has(normalized) || normalized === MINIMAL_LIB_PATH;
    },
    getCanonicalFileName: (fileName) => fileName,
    getCurrentDirectory: () => VIRTUAL_ROOT,
    getDefaultLibFileName: () => MINIMAL_LIB_PATH,
    getNewLine: () => "\n",
    getSourceFile: (fileName, languageVersion) => {
      const normalized = resolve(fileName);
      if (normalized === MINIMAL_LIB_PATH)
        return cachedLibSource(MINIMAL_LIB_PATH, languageVersion);
      const text = fileMap.get(normalized);
      if (text === undefined) return undefined;
      return ts.createSourceFile(
        normalized,
        text,
        languageVersion,
        true,
        normalized.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
      );
    },
    jsDocParsingMode: ts.JSDocParsingMode.ParseNone,
    readFile: (fileName) => {
      const normalized = resolve(fileName);
      if (normalized === MINIMAL_LIB_PATH) return MINIMAL_LIB_TEXT;
      return fileMap.get(normalized);
    },
    useCaseSensitiveFileNames: () => true,
    writeFile: () => undefined,
  };

  return buildCensusTreeFromFiles({
    allPackageFiles: packageTsFiles.sort(),
    compilerOptions,
    extraRootFiles: [MINIMAL_LIB_PATH],
    fileExists: (abs) => existingFiles.has(resolve(abs)),
    host,
    openapiDocs: options.openapiDocs ?? [],
    packageDir: VIRTUAL_ROOT,
    readFile: (abs) => fileMap.get(resolve(abs)),
  });
}

export { VIRTUAL_ROOT };
