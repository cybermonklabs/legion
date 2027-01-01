// `bun run census:structure [--group <name>]... [--skip <name>]...` in packages/dispatch: the
// structure census of the Dispatch web app and the proof editor.
//
// A group is one file groups/<name>.ts whose default export is a CensusGroup of that name; the
// runner finds the groups by reading that directory, so a new group is one new file. Each
// `--group <name>` runs that group, in the order of the flags. With no --group, every group runs,
// in the order of their file names, but each one a `--skip <name>` names. --skip with --group
// fails, and so does a run that leaves no group to run. A --group or --skip name with no group
// file fails before any group runs, and the runner prints that name.
//
// For each group it prints the group's name, the count of files it read, each hit and each count.
// A group fails when it reports a hit, and is UNKNOWN, and fails, when it read 0 files or threw.
// Exit status: 2 for a malformed command line, 1 when any group failed, else 0. The repository is
// the one that `git rev-parse --show-toplevel` names from the working directory.
import { readdirSync } from "node:fs";
import { basename, join } from "node:path";
import { parseArgs } from "node:util";
import { git } from "./git";

export interface CensusHit {
  readonly path: string;
  readonly detail: string;
}

export interface CensusResult {
  readonly filesRead: number;
  readonly hits: readonly CensusHit[];
  readonly counts: Readonly<Record<string, number>>;
  // What the group read and let pass, which the runner prints and which fails nothing.
  readonly notes?: readonly CensusHit[];
}

export interface CensusGroup {
  readonly name: string;
  run(repoRoot: string): Promise<CensusResult>;
}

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

export function groupNames(groupDirectory: string): string[] {
  return readdirSync(groupDirectory)
    .filter((file) => file.endsWith(".ts") && !file.endsWith(".d.ts"))
    .sort()
    .map((file) => basename(file, ".ts"));
}

// Runs the groups that names gives, or every group but those skip names when names is empty,
// over the repository at repoRoot, and answers the exit status.
export async function runCensus(
  groupDirectory: string,
  repoRoot: string,
  names: readonly string[],
  skip: readonly string[] = [],
  print: (line: string) => void = (line) => console.log(line)
): Promise<number> {
  const known = groupNames(groupDirectory);
  const unknown = [...names, ...skip].filter((name) => !known.includes(name));
  for (const name of unknown) {
    print(`UNKNOWN: no census group named ${name}; the groups are: ${known.join(", ")}`);
  }
  if (unknown.length > 0) return 1;
  if (skip.length > 0 && names.length > 0) {
    print(`UNKNOWN: --skip takes no --group; the command names ${names.length} --group`);
    return 2;
  }
  const run = names.length > 0 ? names : known.filter((name) => !skip.includes(name));
  if (run.length === 0) {
    print(
      `UNKNOWN: no census group runs: the directory holds ${known.length} group files, and --skip names ${skip.length}`
    );
    return 1;
  }
  let failed = false;
  for (const name of run) {
    print(`group ${name}`);
    try {
      // The groups are the files the directory holds at run time, so no static import names them.
      const loaded: unknown = (await import(join(groupDirectory, `${name}.ts`))).default;
      if (!isGroup(loaded, name)) {
        throw new Error(`groups/${name}.ts exports no census group named ${name}`);
      }
      const { filesRead, hits, counts, notes = [] } = await loaded.run(repoRoot);
      print(`files read: ${filesRead}`);
      for (const { path, detail } of notes) print(`note ${path}: ${detail}`);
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

function flags(args: string[]): { names: string[]; skip: string[] } | { malformed: string } {
  try {
    const { values } = parseArgs({
      args,
      options: {
        group: { type: "string", multiple: true },
        skip: { type: "string", multiple: true },
      },
      strict: true,
    });
    const names = values.group ?? [];
    const skip = values.skip ?? [];
    if (names.includes("")) return { malformed: "--group takes a name" };
    if (skip.includes("")) return { malformed: "--skip takes a name" };
    return { names, skip };
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return { malformed: message.replaceAll("\n", " ") };
  }
}

if (import.meta.main) {
  const groups = join(import.meta.dir, "groups");
  const parsed = flags(process.argv.slice(2));
  if ("malformed" in parsed) {
    console.log(
      `UNKNOWN: ${parsed.malformed}; each argument is --group <name> or --skip <name>, and the groups are: ${groupNames(groups).join(", ")}`
    );
    process.exit(2);
  }
  try {
    const root = (await git(["rev-parse", "--show-toplevel"], process.cwd())).trim();
    process.exit(await runCensus(groups, root, parsed.names, parsed.skip));
  } catch (error) {
    console.log(`UNKNOWN: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
