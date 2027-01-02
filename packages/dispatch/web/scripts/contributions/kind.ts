// The interface of a kind file under `kinds/`. render.ts lists that directory, so a new kind is one
// new file there that exports `kind`, and edits no other file of the script.

/** A value the script reads from a contribution's source text without running it. */
export type LiteralValue = string | number | boolean | null | readonly LiteralValue[];

/** One contribution: an object literal that a contribution file exports. */
export interface Contribution {
  /** The file that declares it, as a path from packages/dispatch with `/` separators. */
  readonly file: string;
  /** The exported name that holds it: `contribution`, `contributions`, or the const a call declares. */
  readonly exportName: string;
  /** Its place in an exported `contributions` array; undefined for a single object. */
  readonly index: number | undefined;
  /** Each field of `fields` that the object sets, read as a literal. */
  readonly fields: Readonly<Record<string, LiteralValue>>;
}

/** Part of a generated module. The script joins the parts of one module, in the order of their kinds. */
export interface GeneratedPart {
  /** The module, as a path from packages/dispatch; its name ends in `.generated.ts`. */
  readonly module: string;
  /** Its import lines, each whole; the script writes each distinct line once. */
  readonly imports: readonly string[];
  /** The module's text after the imports. */
  readonly body: string;
}

/**
 * How the script finds a kind's contributions under `roots` (directories, as paths from
 * packages/dispatch, listed recursively):
 * - `suffix`: each file whose name ends in it exports `contribution` (one object literal) or
 *   `contributions` (an array of object literals).
 * - `call`: each `export const <name> = <call>({ … })` at the top level of a `.ts` or `.tsx`
 *   file. Any other use of that name fails the run, except the function's own declaration and an
 *   import under that name, so a contribution that the script cannot follow is never left out.
 */
export type ContributionFinder =
  | { readonly suffix: string; readonly roots: readonly string[] }
  | { readonly call: string; readonly roots: readonly string[] };

/** An import of a contribution file, as the script hands it to `refuseImport`. */
export interface ContributionImport {
  /** The module specifier as written. */
  readonly specifier: string;
  /** The module's path from packages/dispatch, without its extension, for a relative specifier. */
  readonly resolved: string | undefined;
  /** True when the declaration imports or exports types only. */
  readonly typeOnly: boolean;
}

export interface ContributionSource {
  readonly file: string;
  readonly text: string;
}

export interface ContributionKind {
  /** The kind's name, as the script prints it in an error. */
  readonly name: string;
  /** How its contributions are found; a kind with none reads no contribution file. */
  readonly find?: ContributionFinder;
  /** The fields the script reads as literals, each required or optional. */
  readonly fields?: Readonly<Record<string, "required" | "optional">>;
  /** The fields whose values are unique across the kind; each member of a list field is a value. */
  readonly unique?: readonly string[];
  /** The required string field that is the contribution's id, unique in the kind; default `id`. */
  readonly idField?: string;
  /** The contribution's place in the index; the default is its `order` field, else 0. */
  readonly order?: (contribution: Contribution) => number;
  /** Why the script refuses an import of a contribution file; undefined lets it through. */
  readonly refuseImport?: (imported: ContributionImport) => string | undefined;
  /** The errors of the kind's own rules, each naming its file. */
  readonly check?: (
    contributions: readonly Contribution[],
    sources: readonly ContributionSource[]
  ) => readonly string[];
  /** The parts of the modules the kind writes, from its contributions in index order. */
  readonly render?: (contributions: readonly Contribution[]) => readonly GeneratedPart[];
  /** The lines the kind adds to `--print-sets`. */
  readonly sets?: (contributions: readonly Contribution[]) => Promise<readonly string[]>;
  /**
   * The files beside its contributions that the kind reads, such as a module it imports, as paths
   * from packages/dispatch. The dev server renders again when one changes.
   */
  readonly reads?: readonly string[];
}

/** The import path from one module to another, both as paths from packages/dispatch. */
export function importPath(from: string, to: string): string {
  const fromParts = from.split("/").slice(0, -1);
  const toParts = to.replace(/\.tsx?$/, "").split("/");
  let shared = 0;
  while (
    shared < fromParts.length &&
    shared < toParts.length - 1 &&
    fromParts[shared] === toParts[shared]
  ) {
    shared += 1;
  }
  const up = fromParts.length - shared;
  const rest = toParts.slice(shared).join("/");
  return up === 0 ? `./${rest}` : `${"../".repeat(up)}${rest}`;
}

/** A string field of a contribution, or an error that names its file. */
export function stringField(contribution: Contribution, field: string): string {
  const value = contribution.fields[field];
  if (typeof value !== "string") {
    throw new Error(`${contribution.file}: ${field} is not a string literal`);
  }
  return value;
}
