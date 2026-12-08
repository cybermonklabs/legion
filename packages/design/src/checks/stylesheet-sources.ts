import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, resolve } from "node:path";
import { stylesheetImports } from "./css-source";

/** A contiguous part of a stylesheet, before or after any imports it contains. */
export interface StylesheetSource {
  readonly path: string;
  readonly text: string;
}

/**
 * Reads an entry's relative and public design-package imports in place, preserving their order.
 * Tailwind's own stylesheet stays as an import: these readers inspect application declarations,
 * not Tailwind's generated defaults. Package imports resolve through the package's exports map.
 */
export function stylesheetSources(entry: string): StylesheetSource[] {
  const sources: StylesheetSource[] = [];
  const reading = new Set<string>();
  const visit = (path: string): void => {
    if (reading.has(path)) throw new Error(`Stylesheet import cycle at ${path}`);
    reading.add(path);
    const text = readFileSync(path, "utf8");
    let from = 0;
    for (const { start, end, specifier } of stylesheetImports(text)) {
      if (!specifier.startsWith(".") && !specifier.startsWith("@legion/design/")) continue;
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
  return sources;
}
