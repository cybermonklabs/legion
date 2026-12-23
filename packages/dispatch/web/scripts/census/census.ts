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
  readonly advice?: readonly string[];
}

export interface CensusRunOptions {
  readonly paths: readonly string[];
}

export interface CensusGroup {
  readonly name: string;
  readonly scoped?: boolean;
  run(repoRoot: string, options: CensusRunOptions): Promise<CensusResult>;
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

function groupNames(listing: readonly string[]): string[] {
  return listing
    .filter((file) => file.endsWith(".ts") && !file.endsWith(".d.ts"))
    .sort()
    .map((file) => basename(file, ".ts"));
}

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
    const message = error instanceof Error ? error.message : String(error);
    return { malformed: message.replaceAll("\n", " ").replace(/\.$/, "") };
  }
  if (names.includes("")) return { malformed: "Option '--group <value>' argument is empty" };
  if (paths.includes("")) return { malformed: "Option '--paths <value>' argument is empty" };
  return { names, paths };
}

if (import.meta.main) {
  const flags = censusFlags();
  if ("malformed" in flags) {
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
