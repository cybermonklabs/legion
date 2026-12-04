/**
 * The census runner (dispatch://INFRA-7726, "The census and the ratchets").
 *
 * `bun web/scripts/census/census.ts [--group <name>]...`, which `bun run census:structure` runs in
 * packages/dispatch. Each file `<name>.ts` of `groups/`, beside this file, is one group: its
 * default export is a `CensusGroup`. Each `--group <name>` selects one group, in the order of the
 * flags; with no flag the runner runs every group. A name with no file fails the run.
 *
 * For each group the runner prints a header line, the count of files the group read, each of its
 * counts and each of its hits (`<path>: <detail>`), and a verdict line. A group that read no file
 * is UNKNOWN and fails, and a group with a hit fails. The run exits 1 when a group fails.
 */
import { readdirSync } from "node:fs";
import { join } from "node:path";

/** One finding of a group: where it is, and what is wrong there. */
export type CensusHit = { path: string; detail: string };

/** What a group's run read and found. */
export type CensusResult = {
  filesRead: number;
  hits: CensusHit[];
  counts: Record<string, number>;
};

/** The default export of each file of `groups/`. */
export type CensusGroup = {
  name: string;
  run(repoRoot: string): Promise<CensusResult>;
};

/** The names of the groups, one for each `.ts` file of `groups/`. The census group `scripts`
 *  reads this call and the import below to give each group file its place. */
const available = readdirSync(join(import.meta.dir, "groups"))
  .filter((file) => file.endsWith(".ts"))
  .map((file) => file.slice(0, -".ts".length))
  .sort();

/** The groups that the `--group` flags name, in their order, or every group. */
function selectedGroups(args: string[]): string[] {
  const names: string[] = [];
  for (let at = 0; at < args.length; at += 2) {
    const name = args[at + 1];
    if (args[at] !== "--group" || name === undefined) {
      console.error(`usage: bun web/scripts/census/census.ts [--group <name>]...`);
      process.exit(2);
    }
    names.push(name);
  }
  return names.length > 0 ? names : available;
}

function repositoryRoot(): string {
  const git = Bun.spawnSync(["git", "rev-parse", "--show-toplevel"], { cwd: import.meta.dir });
  if (git.exitCode !== 0) throw new Error(`git rev-parse failed: ${git.stderr.toString()}`);
  return git.stdout.toString().trim();
}

const names = selectedGroups(process.argv.slice(2));
const missing = names.filter((name) => !available.includes(name));
if (missing.length > 0) {
  for (const name of missing) {
    console.error(`no census group "${name}": groups/ holds ${available.join(", ")}`);
  }
  process.exit(1);
}

const repoRoot = repositoryRoot();
let failed = false;
for (const name of names) {
  // A group is a file of groups/, found at run time, so no static import can name it.
  const group: CensusGroup = (await import(join(import.meta.dir, "groups", `${name}.ts`))).default;
  console.log(`== census group ${group.name} ==`);
  const result = await group.run(repoRoot);
  console.log(`filesRead: ${result.filesRead}`);
  for (const [count, value] of Object.entries(result.counts)) console.log(`${count}: ${value}`);
  for (const hit of result.hits) console.log(`${hit.path}: ${hit.detail}`);
  if (result.filesRead === 0) {
    console.log(`${group.name}: UNKNOWN, the group read no file`);
    failed = true;
  } else if (result.hits.length > 0) {
    console.log(`${group.name}: FAIL, ${result.hits.length} hits`);
    failed = true;
  } else {
    console.log(`${group.name}: PASS`);
  }
}
process.exit(failed ? 1 : 0);
