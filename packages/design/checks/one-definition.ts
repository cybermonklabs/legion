import type { SourceFile } from "./source";

/** One element a mark leaves alone: its file, the exact text that singles it out, and why. */
interface MarkException {
  readonly file: string;
  readonly text: string;
  readonly reason: string;
}

/** One mark: what it matches, and what the failure says. */
export interface DefinitionMark {
  /** What was found, and what to draw instead. */
  readonly what: string;
  /** Matched against the whole stripped file, so a `\s` in it spans the formatter's line breaks;
   *  each match is reported at the line it starts on. */
  readonly pattern: RegExp;
  /** The elements the mark leaves alone (`markScan`). */
  readonly exceptions?: readonly MarkException[];
}

/** The files that declare a shared control. The caller supplies the files and the text to scan. */
export function duplicateControlFiles(name: string, files: Iterable<SourceFile>): string[] {
  const defines = new RegExp(`\\b(?:function|const|let|class)\\s+${name}\\b`);
  const definedIn: string[] = [];
  for (const { path, text } of files) {
    if (defines.test(text)) definedIn.push(path);
  }
  return definedIn;
}

/** The line, counted from 1, where each match starts in the stripped source. */
function matchingLines(code: string, pattern: RegExp): number[] {
  return Array.from(
    code.matchAll(new RegExp(pattern.source, `${pattern.flags}g`)),
    ({ index }) => code.slice(0, index).split("\n").length
  );
}

/** The lines `mark` matches in `code` of `relativePath`, each of the mark's exceptions in that
 *  file blanked out first, every character but a line break a space, so the matches that remain
 *  keep their lines; and a refusal of each exception whose text is gone, or whose element the
 *  mark no longer finds, with its reason. */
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
