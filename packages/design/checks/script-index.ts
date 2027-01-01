import { dirname, join, normalize, resolve } from "node:path/posix";
import ts from "typescript";
import type { SourceFile } from "./source";
import { parseScript } from "./typescript";

const EXTENSIONS = ["", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"];

/**
 * The files a program read from disk, parsed once for every program of the process: a run checks
 * many sets of sources against the same libraries, and parsing and binding those libraries is most
 * of a program's cost. A file is reused only while its text and parse options are the same, so a
 * file that changes on disk is parsed again.
 */
const diskFiles = new Map<string, { text: string; source: ts.SourceFile }>();

function diskFile(
  path: string,
  language: ts.ScriptTarget | ts.CreateSourceFileOptions,
  onError: ((message: string) => void) | undefined
): ts.SourceFile | undefined {
  const text = ts.sys.readFile(path);
  if (text === undefined) {
    onError?.(`${path} could not be read`);
    return undefined;
  }
  const options = typeof language === "object" ? language : { languageVersion: language };
  const key = `${path}\0${options.languageVersion}\0${options.impliedNodeFormat}\0${options.jsDocParsingMode}`;
  const kept = diskFiles.get(key);
  if (kept !== undefined && kept.text === text) return kept.source;
  const source = ts.createSourceFile(path, text, language, true);
  diskFiles.set(key, { text, source });
  return source;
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
      noEmit: true,
      skipLibCheck: true,
      strict: true,
      target: ts.ScriptTarget.ES2022,
      types: [],
    };
    const host = ts.createCompilerHost(options, true);
    host.getCurrentDirectory = () => root;
    host.fileExists = (path) => texts.has(path) || ts.sys.fileExists(path);
    host.readFile = (path) => texts.get(path) ?? ts.sys.readFile(path);
    host.directoryExists = (path) => directories.has(path) || ts.sys.directoryExists(path);
    host.getSourceFile = (path, language, onError) => {
      const text = texts.get(path);
      return text === undefined
        ? diskFile(path, language, onError)
        : ts.createSourceFile(path, text, language, true);
    };
    return ts.createProgram([...texts.keys()], options, host);
  }
}
