import type { SourceFile } from "./source";

interface MarkException {
  readonly file: string;
  readonly text: string;
  readonly reason: string;
}

export interface DefinitionMark {
  readonly what: string;
  readonly pattern: RegExp;
  readonly exceptions?: readonly MarkException[];
}

export function duplicateControlFiles(name: string, files: Iterable<SourceFile>): string[] {
  const defines = new RegExp(`\\b(?:function|const|let|class)\\s+${name}\\b`);
  const definedIn: string[] = [];
  for (const { path, text } of files) {
    if (defines.test(text)) definedIn.push(path);
  }
  return definedIn;
}

function matchingLines(code: string, pattern: RegExp): number[] {
  return Array.from(
    code.matchAll(new RegExp(pattern.source, `${pattern.flags}g`)),
    ({ index }) => code.slice(0, index).split("\n").length
  );
}

export function markScan(
  relativePath: string,
  code: string,
  mark: DefinitionMark
): { readonly lines: readonly number[]; readonly stale: readonly string[] } {
  const stale: string[] = [];
  let lines = matchingLines(code, mark.pattern);
  for (const { file, text, reason } of mark.exceptions ?? []) {
    if (file !== relativePath) continue;
    const blanked = code.replace(text, text.replace(/[^\n]/g, " "));
    const remaining = matchingLines(blanked, mark.pattern);
    if (remaining.length === lines.length) {
      stale.push(`${file} no longer needs the exception for ${text}. ${reason}`);
      continue;
    }
    code = blanked;
    lines = remaining;
  }
  return { lines, stale };
}
