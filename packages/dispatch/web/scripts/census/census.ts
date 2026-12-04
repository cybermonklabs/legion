/** `bun web/scripts/census/census.ts [--group <name>]...`: the structure census of the Dispatch
 *  web package, which `bun run census:structure` runs from the package. Its path and interface are
 *  INFRA-7726's design "The census and the ratchets"; INFRA-7728 adds it with the `names` group.
 *
 *  A group is one file `groups/<name>.ts` whose default export is a `CensusGroup` of that name.
 *  The groups are found by reading that directory. Each `--group <name>` runs that group, in the
 *  order of the flags; with no flag every group runs, in the order of their file names. A name with
 *  no group file fails before any group runs, naming it.
 *
 *  For each group it prints the group's name, the lines the group prints itself, the count of
 *  files it read, each hit and each count. A group fails where it reports a hit, and is UNKNOWN,
 *  and fails, where it read 0 files, since a census over nothing proves nothing, or where it
 *  throws. The exit status is 1 where any group failed, else 0. The repository is the one
 *  `git rev-parse --show-toplevel` names from the working directory. */

import { readdirSync } from "node:fs";
import { basename, join } from "node:path";
import { parseArgs } from "node:util";

import { git } from "./git";

/** What a group's run finds in the repository. */
export interface CensusResult {
  /** How many tracked files the group read. */
  readonly filesRead: number;
  /** Each thing the group refuses, by the file it stands in; any hit fails the census. */
  readonly hits: readonly { readonly path: string; readonly detail: string }[];
  /** Each kind the group counts, by its name. */
  readonly counts: Readonly<Record<string, number>>;
}

/** The default export of a group file `groups/<name>.ts`. */
export interface CensusGroup {
  readonly name: string;
  run(repoRoot: string): Promise<CensusResult>;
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

/** Runs the groups `names` of `groupDirectory`, or every group there where `names` is empty, over
 *  the repository at `repoRoot`, hands each line it prints to `print`, and answers the exit
 *  status: 0 where no group failed, else 1. */
export async function runCensus(
  groupDirectory: string,
  repoRoot: string,
  names: readonly string[],
  print: (line: string) => void = (line) => console.log(line)
): Promise<number> {
  const files = new Map(
    readdirSync(groupDirectory)
      .filter((file) => file.endsWith(".ts") && !file.endsWith(".d.ts"))
      .sort()
      .map((file) => [basename(file, ".ts"), join(groupDirectory, file)])
  );
  const unknown = names.filter((name) => !files.has(name));
  for (const name of unknown) {
    print(
      `UNKNOWN: no census group named ${name}; the groups are: ${[...files.keys()].join(", ")}`
    );
  }
  if (unknown.length > 0) return 1;

  let failed = false;
  for (const name of names.length > 0 ? names : [...files.keys()]) {
    print(`group ${name}`);
    try {
      // The groups are the files the directory holds when it runs, so each is imported by the
      // path its listing gives.
      const loaded: unknown = (await import(files.get(name) ?? "")).default;
      if (!isGroup(loaded, name)) {
        throw new Error(`groups/${name}.ts exports no census group named ${name}`);
      }
      const { filesRead, hits, counts } = await loaded.run(repoRoot);
      print(`files read: ${filesRead}`);
      if (filesRead === 0) {
        print(`UNKNOWN: group ${name} read 0 files`);
        failed = true;
      }
      for (const { path, detail } of hits) print(`hit ${path}: ${detail}`);
      if (hits.length > 0) failed = true;
      for (const [kind, count] of Object.entries(counts)) print(`count ${kind}: ${count}`);
    } catch (error) {
      print(`UNKNOWN: group ${name}: ${error instanceof Error ? error.message : String(error)}`);
      failed = true;
    }
  }
  return failed ? 1 : 0;
}

if (import.meta.main) {
  try {
    const { values } = parseArgs({ options: { group: { type: "string", multiple: true } } });
    const root = (await git(["rev-parse", "--show-toplevel"], process.cwd())).trim();
    process.exit(await runCensus(join(import.meta.dir, "groups"), root, values.group ?? []));
  } catch (error) {
    console.log(`UNKNOWN: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
