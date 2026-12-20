import { dirname, join, normalize } from "node:path/posix";
import type ts from "typescript";
import type { SourceFile } from "./source";
import { parseScript } from "./typescript";

/** The extensions a relative import may leave out, in the order a bundler tries them. */
const EXTENSIONS = ["", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"];

/** The scripts one run reads, each parsed once, with the module a relative import names among
 *  them. A design value one file imports from another is read where it is defined. */
export class ScriptIndex {
  readonly #texts: ReadonlyMap<string, string>;
  readonly #parsed = new Map<string, ts.SourceFile>();

  constructor(files: readonly SourceFile[]) {
    this.#texts = new Map(files.map((file) => [file.path, file.text]));
  }

  /** The parsed script at `path`, or undefined where the run reads no such script. */
  source(path: string): ts.SourceFile | undefined {
    const cached = this.#parsed.get(path);
    if (cached !== undefined) return cached;
    const text = this.#texts.get(path);
    if (text === undefined) return undefined;
    const parsed = parseScript(path, text);
    this.#parsed.set(path, parsed);
    return parsed;
  }

  /** The script a relative import `specifier` of the script at `from` names, by an extension or
   *  as a directory's index; undefined for a package or a file the run does not read. */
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
}
