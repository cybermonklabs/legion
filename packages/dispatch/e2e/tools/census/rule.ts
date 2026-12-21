/** Job: bun test runs each test and cannot say which files of a whole tree break a rule of the
 *  test census, so this module holds the shapes every census rule shares.
 *
 *  A rule (`rules/<id>.ts`, each `export const rule: Rule`) names the populations it reads and
 *  returns its items: the file each stands in and its content on one line. `census.ts` hands each
 *  rule its files and compares the items with the rule's baseline, keyed by file and content.
 *
 *  Nothing here reads the disk, the environment or git: each helper is pure over its arguments.
 */

/** A file a rule reads: its path from the repository root with "/" separators
 *  (`packages/dispatch/e2e/x.e2e.ts`), and its text. */
export type CensusFile = { readonly path: string; readonly text: string };

/** One item of one rule: the file it stands in (as CensusFile.path) and its content, one line. */
export type Item = { readonly file: string; readonly content: string };

/** What a rule read in one file it applies to: the file (as CensusFile.path) and the reading, one
 *  line. */
export type Reading = { readonly file: string; readonly reading: string };

/** The populations of files the census reads. `files.ts` decides membership; a rule only names
 *  which populations it reads and may skip further paths itself. */
export type Population = "e2e";

export type Rule = {
  /** The rule's id; its baseline is `e2e/census-baselines/<id>.txt`. */
  readonly id: string;
  /** One line that says what an item of the rule is, printed above its items. */
  readonly summary: string;
  /** The populations whose files the census hands `find`, each file once even when it is in two. */
  readonly reads: readonly Population[];
  /** Every item the files hold, in file order; the same content twice in one file is two items. */
  readonly find: (files: readonly CensusFile[]) => readonly Item[];
  /** One reading for each file the rule applies to, in file order, which the census prints under
   *  the rule's summary before its items: `spec-choices` reads each spec file's choice. A rule
   *  that has a listing and returns none read no file, and the census reports it UNKNOWN rather
   *  than clean. A rule whose items are its whole reading has none. */
  readonly listing?: (files: readonly CensusFile[]) => readonly Reading[];
};

/** Orders two strings by their UTF-16 code units, as `<` does, whatever the locale: the order of
 *  every list the census prints or writes. */
export function compareCodeUnit(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

const codeExtensions = new Set(["ts", "tsx", "js", "jsx", "mjs", "cjs", "mts", "cts"]);

/** Whether a path is a code file: its extension is one of ts tsx js jsx mjs cjs mts cts, in any
 *  case. */
export function isCodeFile(path: string): boolean {
  const name = path.slice(path.lastIndexOf("/") + 1);
  const dot = name.lastIndexOf(".");
  return dot !== -1 && codeExtensions.has(name.slice(dot + 1).toLowerCase());
}
