/** Job: bun test and Playwright cannot classify the dispatch and proof-editor trees into the
 *  populations each census rule reads, so this module builds those populations from git.
 */

import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { type CensusFile, isCodeFile, isShellFile, type Population } from "./rule";

/** Every population the census defines, in display order. */
export const allPopulations: readonly Population[] = [
  "web-tests",
  "web-support",
  "web-code",
  "e2e",
  "shell",
  "proof-editor-tests",
  "dispatch-code",
  "e2e-sql",
];

/** Populations that legitimately hold zero files on main (only `e2e-sql`: no `.sql` files live
 *  under `packages/dispatch/e2e` on main, so 0 is the expected clean state rather than UNKNOWN). */
export const optionalPopulations: ReadonlySet<Population> = new Set(["e2e-sql"]);

export type PopulationFiles = ReadonlyMap<Population, readonly CensusFile[]>;

const webSrcPrefix = "packages/dispatch/web/src/";
const e2ePrefix = "packages/dispatch/e2e/";
const e2eRecordingsPrefix = "packages/dispatch/e2e/__recordings__/";
const dispatchPrefix = "packages/dispatch/";
const proofTestsPrefix = "packages/proof-editor/tests/";
const proofSrcTestsPrefix = "packages/proof-editor/src/tests/";
const packageRoots = ["packages/dispatch", "packages/proof-editor"] as const;

/** Bun's test filename rule (`e2e/row-limits.ts:366`): `.test`, `_test`, `.spec`, or `_spec`
 *  followed by one of the eight JS/TS extensions in any case. `.d.ts` does not match because
 *  `.d` stands between the stem and `.ts`. */
const collectedTestName = /[._](?:test|spec)\.(?:ts|tsx|js|jsx|mjs|cjs|mts|cts)$/i;

function compareCodeUnit(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

/** Whether `path` is in the `web-tests` population (collected by `bun test` under `web/src`). */
export function isWebTestPath(path: string): boolean {
  if (!path.startsWith(webSrcPrefix)) return false;
  const segments = path.slice(webSrcPrefix.length).split("/");
  const name = segments.pop();
  if (name === undefined) return false;
  for (const dir of segments) {
    if (dir === "node_modules" || dir.startsWith(".")) return false;
  }
  return collectedTestName.test(name);
}

/** Whether `path` is in the `web-support` population. */
export function isWebSupportPath(path: string): boolean {
  if (!path.startsWith(webSrcPrefix) || !isCodeFile(path) || isWebTestPath(path)) return false;
  const segments = path.slice(webSrcPrefix.length).split("/");
  const name = segments.pop();
  if (name === undefined) return false;
  if (segments.includes("__tests__")) return true;
  return name.toLowerCase().includes("fixture");
}

function classifyPaths(
  paths: readonly string[],
  needed?: ReadonlySet<Population>
): Map<Population, string[]> {
  const populations = new Map<Population, string[]>();
  const target = needed ?? new Set(allPopulations);
  for (const pop of allPopulations) {
    if (target.has(pop)) populations.set(pop, []);
  }

  const sorted = [...new Set(paths)].sort(compareCodeUnit);
  for (const path of sorted) {
    const code = isCodeFile(path);
    const inWebSrc = path.startsWith(webSrcPrefix);
    const inE2e = path.startsWith(e2ePrefix);
    const inDispatch = path.startsWith(dispatchPrefix);

    if (target.has("web-tests") && isWebTestPath(path)) {
      populations.get("web-tests")?.push(path);
    }
    if (target.has("web-support") && isWebSupportPath(path)) {
      populations.get("web-support")?.push(path);
    }
    if (target.has("web-code") && inWebSrc && code) {
      populations.get("web-code")?.push(path);
    }
    if (target.has("e2e") && inE2e && code) {
      populations.get("e2e")?.push(path);
    }
    if (target.has("shell") && inDispatch && isShellFile(path)) {
      populations.get("shell")?.push(path);
    }
    if (
      target.has("proof-editor-tests") &&
      code &&
      (path.startsWith(proofTestsPrefix) || path.startsWith(proofSrcTestsPrefix))
    ) {
      populations.get("proof-editor-tests")?.push(path);
    }
    if (target.has("dispatch-code") && inDispatch && code) {
      populations.get("dispatch-code")?.push(path);
    }
    if (
      target.has("e2e-sql") &&
      inE2e &&
      !path.startsWith(e2eRecordingsPrefix) &&
      /\.sql$/i.test(path)
    ) {
      populations.get("e2e-sql")?.push(path);
    }
  }
  return populations;
}

function runGitBytes(cwd: string, args: readonly string[], what: string): Buffer {
  const result = Bun.spawnSync(["git", ...args], {
    cwd,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0) {
    const detail = result.stderr.toString("utf8").trim() || `exit ${result.exitCode}`;
    throw new Error(`could not ${what}: ${detail}`);
  }
  return Buffer.from(result.stdout);
}

function splitNullPaths(raw: Buffer): string[] {
  if (raw.length === 0) return [];
  return raw
    .toString("utf8")
    .split("\0")
    .filter((entry) => entry.length > 0);
}

function hydratePopulations(
  classified: ReadonlyMap<Population, readonly string[]>,
  rootDir: string
): PopulationFiles {
  const cache = new Map<string, CensusFile>();
  const result = new Map<Population, readonly CensusFile[]>();
  for (const [pop, paths] of classified) {
    const files: CensusFile[] = [];
    for (const path of paths) {
      let entry = cache.get(path);
      if (entry === undefined) {
        entry = { path, text: readFileSync(join(rootDir, path), "utf8") };
        cache.set(path, entry);
      }
      files.push(entry);
    }
    result.set(pop, files);
  }
  return result;
}

/** Read populations from the working tree: tracked plus untracked non-ignored files on disk,
 *  excluding tracked files deleted from the working tree. */
export function readWorkingTreePopulations(
  repoRoot: string,
  needed?: ReadonlySet<Population>
): PopulationFiles {
  const presentRoots = packageRoots.filter((dir) => existsSync(join(repoRoot, dir)));
  if (presentRoots.length === 0) {
    return hydratePopulations(classifyPaths([], needed), repoRoot);
  }

  const deleted = new Set(
    splitNullPaths(
      runGitBytes(
        repoRoot,
        ["ls-files", "--deleted", "-z", "--", ...presentRoots],
        "list deleted files"
      )
    )
  );
  const listed = splitNullPaths(
    runGitBytes(
      repoRoot,
      ["ls-files", "--cached", "--others", "--exclude-standard", "-z", "--", ...presentRoots],
      "list working-tree files"
    )
  );

  const existing: string[] = [];
  for (const path of listed) {
    if (deleted.has(path)) continue;
    try {
      if (statSync(join(repoRoot, path)).isFile()) {
        existing.push(path);
      }
    } catch {
      // Skip paths missing on disk or broken symlinks.
    }
  }

  return hydratePopulations(classifyPaths(existing, needed), repoRoot);
}

/** Read populations at a git revision using `git ls-tree` and `git archive` into a scratch
 *  directory under `$TMPDIR`. Never runs `git ls-files` on the extracted archive. */
export function readRevisionPopulations(
  repoRoot: string,
  rev: string,
  needed?: ReadonlySet<Population>
): PopulationFiles {
  const listed = splitNullPaths(
    runGitBytes(
      repoRoot,
      ["ls-tree", "-r", "-z", "--name-only", rev, "--", ...packageRoots],
      `list files at ${rev}`
    )
  );
  const classified = classifyPaths(listed, needed);

  let anyFile = false;
  for (const paths of classified.values()) {
    if (paths.length > 0) {
      anyFile = true;
      break;
    }
  }
  if (!anyFile) {
    return hydratePopulations(classified, repoRoot);
  }

  const archiveRoots = packageRoots.filter((prefix) =>
    listed.some((path) => path.startsWith(`${prefix}/`))
  );
  const scratch = mkdtempSync(join(tmpdir(), "census-archive-"));
  try {
    mkdirSync(scratch, { recursive: true });
    const archive = runGitBytes(
      repoRoot,
      ["archive", "--format=tar", rev, "--", ...archiveRoots],
      `archive ${rev}`
    );
    const extracted = Bun.spawnSync(["tar", "-xf", "-", "-C", scratch], {
      stdin: archive,
      stdout: "pipe",
      stderr: "pipe",
    });
    if (extracted.exitCode !== 0) {
      const detail = extracted.stderr.toString("utf8").trim() || `exit ${extracted.exitCode}`;
      throw new Error(`could not extract archive of ${rev}: ${detail}`);
    }
    return hydratePopulations(classified, scratch);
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
    const files = populations.get(pop);
    if (files === undefined) continue;
    for (const file of files) {
      if (!byPath.has(file.path)) byPath.set(file.path, file);
    }
  }
  return [...byPath.values()].sort((a, b) => compareCodeUnit(a.path, b.path));
}
