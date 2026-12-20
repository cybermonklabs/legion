/** Job: bun test and Playwright cannot classify the dispatch tree into the populations each census
 *  rule reads, so this module builds those populations from git.
 */

import { lstatSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { gitError, mustGit, spawnGit } from "./base";
import { type CensusFile, compareCodeUnit, isCodeFile, type Population } from "./rule";

/** Every population the census defines, in display order. */
export const allPopulations: readonly Population[] = ["e2e"];

export type PopulationFiles = ReadonlyMap<Population, readonly CensusFile[]>;

const e2ePrefix = "packages/dispatch/e2e/";
const packageRoots = ["packages/dispatch"] as const;

function classifyPaths(
  paths: readonly string[],
  needed: ReadonlySet<Population>
): Map<Population, string[]> {
  const populations = new Map<Population, string[]>();
  for (const pop of allPopulations) {
    if (needed.has(pop)) populations.set(pop, []);
  }

  const sorted = [...new Set(paths)].sort(compareCodeUnit);
  for (const path of sorted) {
    if (needed.has("e2e") && path.startsWith(e2ePrefix) && isCodeFile(path)) {
      populations.get("e2e")?.push(path);
    }
  }
  return populations;
}

/** Whether a path git listed stands on disk as a file the census reads. A path that is not there
 *  was deleted from the working tree, and is no file of the population. A path that is there and
 *  is not a regular file (a symlink, a dangling symlink, a directory) is UNKNOWN by name, since
 *  dropping it would take a file git lists out of the population with no word. A path the census
 *  cannot stat throws for the same reason. */
function isFileOnDisk(path: string): boolean {
  const stat = lstatSync(path, { throwIfNoEntry: false });
  if (stat === undefined) return false;
  if (!stat.isFile()) {
    throw new Error(`UNKNOWN: ${path} is a path git lists and is no regular file`);
  }
  return true;
}

/** The text of each path of `classified`, read from `rootDir`, each file read once even where two
 *  populations hold it. `keep` drops a path before it is read. */
function hydrate(
  classified: ReadonlyMap<Population, readonly string[]>,
  rootDir: string,
  keep: (path: string) => boolean
): PopulationFiles {
  const texts = new Map<string, CensusFile>();
  const result = new Map<Population, readonly CensusFile[]>();
  for (const [pop, paths] of classified) {
    const files: CensusFile[] = [];
    for (const path of paths) {
      if (!keep(path)) continue;
      let file = texts.get(path);
      if (file === undefined) {
        file = { path, text: readFileSync(join(rootDir, path), "utf8") };
        texts.set(path, file);
      }
      files.push(file);
    }
    result.set(pop, files);
  }
  return result;
}

/** Read populations from the working tree: tracked plus untracked non-ignored files, each that
 *  stands on disk as a file, so a tracked file deleted from the working tree is none. */
export function readWorkingTreePopulations(
  repoRoot: string,
  needed: ReadonlySet<Population>
): PopulationFiles {
  const listed = mustGit(
    repoRoot,
    ["ls-files", "--cached", "--others", "--exclude-standard", "-z", "--", ...packageRoots],
    "list working-tree files"
  )
    .split("\0")
    .filter((entry) => entry.length > 0);
  return hydrate(classifyPaths(listed, needed), repoRoot, (path) =>
    isFileOnDisk(join(repoRoot, path))
  );
}

/** Read populations at a git revision: its paths from `git ls-tree`, and the text of each path a
 *  population holds from a `git archive` of those paths alone, extracted into a scratch directory
 *  under `$TMPDIR`, so the revision is read without checking it out. */
export function readRevisionPopulations(
  repoRoot: string,
  rev: string,
  needed: ReadonlySet<Population>
): PopulationFiles {
  const listed = mustGit(
    repoRoot,
    ["ls-tree", "-r", "-z", "--name-only", rev, "--", ...packageRoots],
    `list files at ${rev}`
  )
    .split("\0")
    .filter((entry) => entry.length > 0);
  const classified = classifyPaths(listed, needed);
  const paths = [...new Set([...classified.values()].flat())];
  if (paths.length === 0) return hydrate(classified, repoRoot, () => true);

  const archive = spawnGit(repoRoot, [
    "--literal-pathspecs",
    "archive",
    "--format=tar",
    rev,
    "--",
    ...paths,
  ]);
  if (archive.exitCode !== 0) {
    throw gitError(`archive ${rev}`, archive.exitCode, archive.stderr.toString("utf8"));
  }
  const scratch = mkdtempSync(join(tmpdir(), "census-archive-"));
  try {
    const extracted = Bun.spawnSync(["tar", "-xf", "-", "-C", scratch], {
      stdin: archive.stdout,
      stdout: "pipe",
      stderr: "pipe",
    });
    if (extracted.exitCode !== 0) {
      const detail = extracted.stderr.toString("utf8").trim() || `exit ${extracted.exitCode}`;
      throw new Error(`could not extract archive of ${rev}: ${detail}`);
    }
    return hydrate(classified, scratch, () => true);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

/** Collect the deduplicated files for a rule's populations, in plain code-unit path order. */
export function filesForRule(
  populations: PopulationFiles,
  reads: readonly Population[]
): CensusFile[] {
  const byPath = new Map<string, CensusFile>();
  for (const pop of reads) {
    for (const file of populations.get(pop) ?? []) {
      if (!byPath.has(file.path)) byPath.set(file.path, file);
    }
  }
  return [...byPath.values()].sort((a, b) => compareCodeUnit(a.path, b.path));
}
