import { dirname, join, normalize, resolve } from "node:path/posix";
import ts from "typescript";
import type { SourceFile } from "./source";
import { parseScript } from "./typescript";

const EXTENSIONS = ["", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"];

// A file a program reads from disk (the default library, a package, a module of this package) is
// parsed once per process for each set of parse settings, and every later program with the same
// settings shares that parse while the file's text on disk is the same. A scanned file, whose text
// the caller gives, is parsed for each program.
const DISK_FILES = new Map<string, ts.SourceFile>();

/** A compiler host for `options` whose programs share the parses of the files they read from disk. */
export function sharingHost(options: ts.CompilerOptions): ts.CompilerHost {
  const host = ts.createCompilerHost(options, true);
  const { getSourceFile } = host;
  // TypeScript derives from the compiler options (jsx, moduleDetection, module) how the parse
  // decides that a file is a module, and passes that to the parse as a function no key can hold,
  // so the key holds every compiler option. The path fixes the script kind, which TypeScript takes
  // from the file's extension, and every parse of this host sets parent nodes.
  const settings = JSON.stringify(options);
  host.getSourceFile = (path, language, onError, fresh) => {
    const given: ts.CreateSourceFileOptions =
      typeof language === "object" ? language : { languageVersion: language };
    const key = JSON.stringify([
      path,
      given.languageVersion,
      given.impliedNodeFormat,
      given.jsDocParsingMode,
      settings,
    ]);
    const cached = DISK_FILES.get(key);
    if (cached !== undefined && !fresh && cached.text === host.readFile(path)) return cached;
    const read = getSourceFile(path, language, onError, fresh);
    if (read === undefined) DISK_FILES.delete(key);
    else DISK_FILES.set(key, read);
    return read;
  };
  return host;
}

export class ScriptIndex {
  readonly #texts: ReadonlyMap<string, string>;
  readonly #parsed = new Map<string, ts.SourceFile>();

  constructor(files: readonly SourceFile[]) {
    this.#texts = new Map(files.map((file) => [file.path, file.text]));
  }

  source(path: string): ts.SourceFile | undefined {
    const cached = this.#parsed.get(path);
    if (cached !== undefined) return cached;
    const text = this.#texts.get(path);
    if (text === undefined) return undefined;
    const parsed = parseScript(path, text);
    this.#parsed.set(path, parsed);
    return parsed;
  }

  imported(from: string, specifier: string): ts.SourceFile | undefined {
    if (!specifier.startsWith(".")) return undefined;
    const base = normalize(join(dirname(from), specifier.replace(/\.[cm]?jsx?$/, "")));
    for (const candidate of [
      ...EXTENSIONS.map((extension) => `${base}${extension}`),
      ...EXTENSIONS.slice(1).map((extension) => `${base}/index${extension}`),
    ]) {
      const source = this.source(candidate);
      if (source !== undefined) return source;
    }
    return undefined;
  }

  program(root: string): ts.Program {
    const texts = new Map<string, string>();
    const directories = new Set<string>();
    for (const [path, text] of this.#texts) {
      const absolute = resolve(root, path);
      texts.set(absolute, text);
      for (let dir = dirname(absolute); !directories.has(dir); dir = dirname(dir)) {
        directories.add(dir);
      }
    }

    const options: ts.CompilerOptions = {
      allowJs: true,
      jsx: ts.JsxEmit.ReactJSX,
      module: ts.ModuleKind.ESNext,
      moduleResolution: ts.ModuleResolutionKind.Bundler,
      // The default library is TypeScript's own. Without this, every program looks for a
      // `@typescript/lib-*` package in each folder above the root for each library file.
      libReplacement: false,
      noEmit: true,
      skipLibCheck: true,
      strict: true,
      target: ts.ScriptTarget.ES2022,
      types: [],
    };
    const host = sharingHost(options);
    const fromDisk = host.getSourceFile;
    host.getCurrentDirectory = () => root;
    host.fileExists = (path) => texts.has(path) || ts.sys.fileExists(path);
    host.readFile = (path) => texts.get(path) ?? ts.sys.readFile(path);
    host.directoryExists = (path) => directories.has(path) || ts.sys.directoryExists(path);
    host.getSourceFile = (path, language, onError, fresh) => {
      const text = texts.get(path);
      return text === undefined
        ? fromDisk(path, language, onError, fresh)
        : ts.createSourceFile(path, text, language, true);
    };
    return ts.createProgram([...texts.keys()], options, host);
  }
}
