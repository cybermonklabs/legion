import { templateExpressions } from "./css-source";
import {
  appSourceFiles,
  classModulePaths,
  DESIGN_SOURCE,
  type DesignApp,
  type Finding,
  inputFileCount,
  minimumFinding,
  readSource,
} from "./design-app";
import { isColorUtilityMatch, RAW_COLOR_PATTERN } from "./raw-color-pattern";

/**
 * Refuses raw Tailwind colour utilities in each app's source roots and the package controls.
 * Class modules are checked separately for dynamic construction; an app's explicitly supplied
 * theme-directory exemptions contain its recipes. Test files are not UI source, but browser
 * specs and helpers are scanned because their selectors can write a raw colour utility too.
 * Parser implementations are not UI source; the comment-stripping helper is scanned because
 * it contains no colour syntax of its own.
 */
const RAW_COLOR_SCAN = new RegExp(RAW_COLOR_PATTERN, `${RAW_COLOR_PATTERN.flags}g`);

function* colorUtilityMatches(source: string): Iterable<RegExpExecArray> {
  for (const match of source.matchAll(RAW_COLOR_SCAN)) {
    if (isColorUtilityMatch(match)) yield match;
  }
}

/** What a scan found: the text, and the line of the source it starts on, counted from 1. */
interface Offender {
  readonly line: number;
  readonly text: string;
}

/** The line of `source` that its character `offset` is on. */
function lineAt(source: string, offset: number): number {
  let line = 1;
  for (let at = source.indexOf("\n"); at !== -1 && at < offset; at = source.indexOf("\n", at + 1)) {
    line++;
  }
  return line;
}

/** Where a string is written over two lines: after a backslash that ends a line inside it, or
 * between its closing quote, a `+` and the opening quote of the string that goes on. */
const SPLIT_STRING_JOIN = /\\\r?\n|["'`]\s*\+\s*["'`]/g;

/**
 * Each raw colour utility that `source` writes, with the line it starts on. `source` is read whole
 * and its comments are read too, since Tailwind's scanner reads them. A class name that is written
 * over two lines, `"bg-" +` and `"white"` below it, or `"bg-\` ending the line and `white"` on the
 * next, is found as the one class its pieces make, beside every class that is whole in the source.
 */
export function rawColorOffenders(source: string): Offender[] {
  const found = Array.from(colorUtilityMatches(source), (match) => ({
    offset: match.index,
    text: match[0],
  }));
  const cuts: { readonly at: number; readonly length: number }[] = [];
  let joined = "";
  let from = 0;
  for (const join of source.matchAll(SPLIT_STRING_JOIN)) {
    joined += source.slice(from, join.index);
    cuts.push({ at: joined.length, length: join[0].length });
    from = join.index + join[0].length;
  }
  // With no string split, the joined source is the source, and every class in it is found above.
  if (cuts.length > 0) {
    joined += source.slice(from);
    for (const match of colorUtilityMatches(joined)) {
      const end = match.index + match[0].length;
      if (cuts.some(({ at }) => match.index < at && at < end)) {
        const cut = cuts.filter(({ at }) => at <= match.index);
        found.push({
          offset: match.index + cut.reduce((sum, { length }) => sum + length, 0),
          text: match[0],
        });
      }
    }
  }
  return found
    .sort((a, b) => a.offset - b.offset)
    .map(({ offset, text }) => ({ line: lineAt(source, offset), text }));
}

/**
 * A class name assembled by gluing a hyphen onto a template expression never appears as
 * literal text, so Tailwind cannot emit it. The built-class check verifies the result;
 * this scan independently rejects the construction in every configured class module.
 *
 * Each template expression of `source` that has a hyphen glued onto it, before its `${` or after
 * its `}`, with the line the glued text starts on. The scanner that knows strings, comments and
 * templates finds where each expression ends, balanced against the braces and templates inside
 * it, so an expression of many lines or with `{ … }` in it is one expression.
 */
export function dynamicClassOffenders(source: string): Offender[] {
  return templateExpressions(source).flatMap(({ start, end }) => {
    const before = source[start - 1] === "-";
    const after = source[end] === "-";
    if (!before && !after) {
      return [];
    }
    const expression = source.slice(start, end).replace(/\s+/g, " ");
    return [
      {
        line: lineAt(source, before ? start - 1 : start),
        text: `${before ? "-" : ""}${expression}${after ? "-" : ""}`,
      },
    ];
  });
}
export function rawColorFiles(app: DesignApp): string[] {
  const excluded = [
    `${DESIGN_SOURCE}/theme`,
    ...(app.exemptions.rawColorDirectories ?? []),
    `${DESIGN_SOURCE}/checks`,
  ];
  return appSourceFiles(app, true).filter(
    (file) =>
      file === `${DESIGN_SOURCE}/checks/strip-comments.ts` ||
      !excluded.some((dir) => file.startsWith(`${dir}/`))
  );
}
export function checkRawColors(app: DesignApp): Finding[] {
  const files = rawColorFiles(app);
  const inputFiles = inputFileCount(app, files);
  console.log(
    `raw colours: read ${inputFiles} app and ${files.length - inputFiles} shared source files`
  );
  return [
    ...minimumFinding(
      app.sourceRoots[0] ?? DESIGN_SOURCE,
      inputFiles,
      app.minimums.rawColors,
      "source files"
    ),
    ...files.flatMap((file) =>
      rawColorOffenders(readSource(file)).map((hit) => ({
        file,
        message: `${hit.line}: raw colour utility ${hit.text}`,
      }))
    ),
    ...classModulePaths(app).flatMap((file) =>
      dynamicClassOffenders(readSource(file)).map((hit) => ({
        file,
        message: `${hit.line}: dynamic class ${hit.text}`,
      }))
    ),
  ];
}
