import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, resolve } from "node:path";
import { type StylesheetImport, stylesheetImports } from "./css-source";

/** A contiguous part of a stylesheet, before or after any imports it contains. */
export interface StylesheetSource {
  readonly path: string;
  readonly text: string;
}

/** An import the walk does not follow: neither a relative path nor a public design-package entry
 *  (Tailwind's own stylesheet, another package's), with the stylesheet that names it. */
export interface UnfollowedImport {
  readonly specifier: string;
  readonly from: string;
}

/** Every stylesheet an entry's walk opens, and every import it leaves unfollowed
 *  (`stylesheetFiles`). */
export interface StylesheetFiles {
  readonly files: readonly string[];
  readonly unfollowed: readonly UnfollowedImport[];
}

/**
 * The one walk both readers take: it reads an entry's relative and public design-package imports
 * in place, preserving their order, and records each part of a stylesheet's text, each file it
 * opens once, the first time, and each import it does not follow.
 */
function walk(entry: string): StylesheetFiles & { readonly sources: StylesheetSource[] } {
  const sources: StylesheetSource[] = [];
  const files: string[] = [];
  const opened = new Set<string>();
  const unfollowed: UnfollowedImport[] = [];
  const reading = new Set<string>();
  const visit = (path: string): void => {
    if (reading.has(path)) throw new Error(`Stylesheet import cycle at ${path}`);
    reading.add(path);
    const first = !opened.has(path);
    if (first) {
      opened.add(path);
      files.push(path);
    }
    const text = readFileSync(path, "utf8");
    let imports: StylesheetImport[];
    try {
      imports = stylesheetImports(text);
    } catch (error) {
      throw new Error(`${path}: ${(error as Error).message}`, { cause: error });
    }
    let from = 0;
    for (const { start, end, specifier } of imports) {
      if (!specifier.startsWith(".") && !specifier.startsWith("@legion/design/")) {
        if (first) unfollowed.push({ specifier, from: path });
        continue;
      }
      const before = text.slice(from, start);
      if (before.trim()) sources.push({ path, text: before });
      const imported = specifier.startsWith(".")
        ? resolve(dirname(path), specifier)
        : createRequire(path).resolve(specifier);
      visit(imported);
      from = text[end] === "\n" ? end + 1 : end;
    }
    const after = text.slice(from);
    if (after.trim()) sources.push({ path, text: after });
    reading.delete(path);
  };
  visit(resolve(entry));
  return { sources, files, unfollowed };
}

/**
 * Reads an entry's relative and public design-package imports in place, preserving their order.
 * Tailwind's own stylesheet stays as an import: these readers inspect application declarations,
 * not Tailwind's generated defaults. Package imports resolve through the package's exports map.
 */
export function stylesheetSources(entry: string): StylesheetSource[] {
  return walk(entry).sources;
}

/**
 * The files `stylesheetSources` reads, by the same walk: every stylesheet it opens, in the order
 * it first opens each, the entry first, a file that holds nothing but imports among them; and each
 * import it does not follow, with the file that names it, for a reader that must know every file
 * an entry reaches.
 */
export function stylesheetFiles(entry: string): StylesheetFiles {
  const { files, unfollowed } = walk(entry);
  return { files, unfollowed };
}
