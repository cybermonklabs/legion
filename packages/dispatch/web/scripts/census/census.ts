/** `bun web/scripts/census/census.ts [--group <name>]... [--paths <prefix>]...`: the census of
 *  the Dispatch web package, whose one group, `design`, `bun run census:ui` runs from the package.
 *
 *  A group is one file `groups/<name>.ts` whose default export is a `CensusGroup` of that name.
 *  The groups are found by reading that directory. Each `--group <name>` runs that group, in the
 *  order of the flags; with no flag every group runs, in the order of their file names. A name with
 *  no group file fails before any group runs, naming it. A malformed argument, a flag other than
 *  `--group` and `--paths`, a flag with no value or an empty one, or an argument that is no flag,
 *  fails before anything runs, naming it and the groups. `--paths <prefix>`, a path from the
 *  repository's root, narrows a run to those prefixes; it takes exactly one `--group`, whose group
 *  declares `scoped`, and otherwise exits 2 before any group runs, naming the flag.
 *
 *  For each group it prints the group's name, the lines the group prints itself, the count of
 *  files it read, each hit, each count, and last the group's advice on what it found. A group fails where it reports a hit, and is UNKNOWN,
 *  and fails, where it read 0 files, since a census over nothing proves nothing, or where it
 *  throws. The exit status is 2 where an argument is malformed, 1 where any group failed, else 0.
 *  The repository is the one `git rev-parse --show-toplevel` names from the working directory. */

import { readdirSync } from "node:fs";
import { basename, join } from "node:path";
import { parseArgs } from "node:util";

import { git } from "./git";

/** One thing a group refuses: the file it stands in, and what is wrong there. The groups build
 *  their hits in this type. */
export interface CensusHit {
  readonly path: string;
  readonly detail: string;
}

/** What a group's run finds in the repository. */
export interface CensusResult {
  /** How many tracked files the group read. */
  readonly filesRead: number;
  /** Each thing the group refuses; any hit fails the census. */
  readonly hits: readonly CensusHit[];
  /** Each kind the group counts, by its name. */
  readonly counts: Readonly<Record<string, number>>;
  /** What to do about the hits, or about a run that read nothing, printed last. */
  readonly advice?: readonly string[];
}

/** What a run hands each group: the prefixes `--paths` gives, empty for no restriction. */
export interface CensusRunOptions {
  readonly paths: readonly string[];
}

/** The default export of a group file `groups/<name>.ts`. Only a `scoped` group takes `--paths`. */
export interface CensusGroup {
  readonly name: string;
  readonly scoped?: boolean;
  run(repoRoot: string, options: CensusRunOptions): Promise<CensusResult>;
}

/** Whether `value`, a group file's default export, is a group named `name`. */
function isGroup(value: unknown, name: string): value is CensusGroup {
  return (
    typeof value === "object" &&
    value !== null &&
    "name" in value &&
    value.name === name &&
    "run" in value &&
    typeof value.run === "function"
  );
}

/** The group names of `listing`, a listing of a group directory, in the order of their file
 *  names: each `.ts` file but a declaration file, without its extension. */
function groupNames(listing: readonly string[]): string[] {
  return listing
    .filter((file) => file.endsWith(".ts") && !file.endsWith(".d.ts"))
    .sort()
    .map((file) => basename(file, ".ts"));
}

/** Runs the groups `names` of `groupDirectory`, or every group there where `names` is empty, over
 *  the repository at `repoRoot`, with the prefixes `paths`, hands each line it prints to `print`,
 *  and answers the exit status: 0 where no group failed, 2 where `paths` is given without exactly
 *  one scoped group, else 1. */
export async function runCensus(
  groupDirectory: string,
  repoRoot: string,
  names: readonly string[],
  {
    print = (line) => console.log(line),
    paths = [],
  }: { readonly print?: (line: string) => void; readonly paths?: readonly string[] } = {}
): Promise<number> {
  const files = new Map(
    groupNames(readdirSync(groupDirectory)).map((name) => [
      name,
      join(groupDirectory, `${name}.ts`),
    ])
  );
  const unknown = names.filter((name) => !files.has(name));
  for (const name of unknown) {
    print(
      `UNKNOWN: no census group named ${name}; the groups are: ${[...files.keys()].join(", ")}`
    );
  }
  if (unknown.length > 0) return 1;
  if (paths.length > 0 && names.length !== 1) {
    print(
      `UNKNOWN: --paths takes exactly one --group, whose group is scoped; it names ${names.length}`
    );
    return 2;
  }

  let failed = false;
  for (const name of names.length > 0 ? names : [...files.keys()]) {
    // The groups are the files the directory holds when it runs, so each is imported by the
    // path its listing gives.
    const loaded: unknown = await import(files.get(name) ?? "")
      .then((module) => module.default)
      .catch((error: unknown) => error);
    if (paths.length > 0 && isGroup(loaded, name) && loaded.scoped !== true) {
      print(`UNKNOWN: --paths takes a scoped group, and group ${name} is not scoped`);
      return 2;
    }
    print(`group ${name}`);
    try {
      if (loaded instanceof Error) throw loaded;
      if (!isGroup(loaded, name)) {
        throw new Error(`groups/${name}.ts exports no census group named ${name}`);
      }
      const { filesRead, hits, counts, advice = [] } = await loaded.run(repoRoot, { paths });
      print(`files read: ${filesRead}`);
      if (filesRead === 0) {
        print(`UNKNOWN: group ${name} read 0 files`);
        failed = true;
      }
      for (const { path, detail } of hits) print(`hit ${path}: ${detail}`);
      if (hits.length > 0) failed = true;
      for (const [kind, count] of Object.entries(counts)) print(`count ${kind}: ${count}`);
      for (const line of advice) print(line);
    } catch (error) {
      print(`UNKNOWN: group ${name}: ${error instanceof Error ? error.message : String(error)}`);
      failed = true;
    }
  }
  return failed ? 1 : 0;
}

/** The names the command's `--group` flags give and the prefixes its `--paths` flags give, in
 *  their order, or what is malformed in its arguments. */
function censusFlags():
  | { readonly names: readonly string[]; readonly paths: readonly string[] }
  | { readonly malformed: string } {
  let names: readonly string[];
  let paths: readonly string[];
  try {
    const { values } = parseArgs({
      options: {
        group: { type: "string", multiple: true },
        paths: { type: "string", multiple: true },
      },
    });
    names = values.group ?? [];
    paths = values.paths ?? [];
  } catch (error) {
    // The strict parse refuses a flag other than `--group` and `--paths`, a flag with no value
    // after it and an argument that is no flag, with a message that names the argument, at times
    // in several sentences over several lines, which the census prints as one.
    const message = error instanceof Error ? error.message : String(error);
    return { malformed: message.replaceAll("\n", " ").replace(/\.$/, "") };
  }
  // `--group=` and `--group ""` pass the parse with an empty name, which names no group file.
  if (names.includes("")) return { malformed: "Option '--group <value>' argument is empty" };
  if (paths.includes("")) return { malformed: "Option '--paths <value>' argument is empty" };
  return { names, paths };
}

if (import.meta.main) {
  const flags = censusFlags();
  if ("malformed" in flags) {
    // The command lists the groups by this call, of the directory beside this file, and keeps it
    // written out: the census group `scripts` reads it by its text here, with the
    // `.endsWith(".ts")` filter and the `import()` in `runCensus`, to give each group file its
    // place.
    const groups = groupNames(readdirSync(join(import.meta.dir, "groups")));
    console.log(
      `UNKNOWN: ${flags.malformed}; each argument is --group <name> or --paths <prefix>, and the groups are: ` +
        groups.join(", ")
    );
    process.exit(2);
  }
  try {
    const root = (await git(["rev-parse", "--show-toplevel"], process.cwd())).trim();
    process.exit(
      await runCensus(join(import.meta.dir, "groups"), root, flags.names, { paths: flags.paths })
    );
  } catch (error) {
    console.log(`UNKNOWN: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
