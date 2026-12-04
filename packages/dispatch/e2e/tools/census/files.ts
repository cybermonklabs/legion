/** Job: bun test and Playwright cannot classify the dispatch and proof-editor trees, and the
 *  registry of the browser harness's fakes with the Go files it names, into the populations each
 *  census rule reads, so this module builds those populations from git.
 */

import { existsSync, mkdtempSync, readFileSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { gitError, mustGit, spawnGit } from "./base";
import { type CensusFile, compareCodeUnit, isCodeFile, isShellFile, type Population } from "./rule";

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
  "fakes",
];

/** Populations that legitimately hold zero files on main (only `e2e-sql`: no `.sql` files live
 *  under `packages/dispatch/e2e` on main, so 0 is the expected clean state rather than UNKNOWN). */
export const optionalPopulations: ReadonlySet<Population> = new Set(["e2e-sql"]);

export type PopulationFiles = ReadonlyMap<Population, readonly CensusFile[]>;

/** The directories the populations, and the rules' own exclusions, are named by: each a prefix of
 *  a path from the repository root. */
export const webSrcPrefix = "packages/dispatch/web/src/";
export const e2eTestsPrefix = "packages/dispatch/e2e/__tests__/";
export const e2eToolsPrefix = "packages/dispatch/e2e/tools/";
const e2ePrefix = "packages/dispatch/e2e/";
const e2eRecordingsPrefix = "packages/dispatch/e2e/__recordings__/";
const dispatchPrefix = "packages/dispatch/";
const proofTestsPrefix = "packages/proof-editor/tests/";
const proofSrcTestsPrefix = "packages/proof-editor/src/tests/";
/** The packages the census lists: its own two, and packages/envoy, where the `fakes` population's
 *  files stand. */
const packageRoots = ["packages/dispatch", "packages/proof-editor", "packages/envoy"] as const;

/** The registry of the fakes the browser harness's launcher starts, from the repository root:
 *  the one file the `fakes` population holds by its path. */
export const fakesRegistryPath = "packages/envoy/internal/dispatchstack/fakes.json";

/** Bun's test filename rule (`e2e/row-limits.ts:366`): `.test`, `_test`, `.spec`, or `_spec`
 *  followed by one of the eight JS/TS extensions in any case. `.d.ts` does not match because
 *  `.d` stands between the stem and `.ts`. */
const collectedTestName = /[._](?:test|spec)\.(?:ts|tsx|js|jsx|mjs|cjs|mts|cts)$/i;

/** Whether a path is under `e2e` and not under `e2e/__recordings__`: an `e2e-sql` file's place,
 *  and the files `hand-sql` and `psql-child` read. */
export function isE2eOutsideRecordings(path: string): boolean {
  return path.startsWith(e2ePrefix) && !path.startsWith(e2eRecordingsPrefix);
}

/** Whether `path` is in the `web-tests` population (collected by `bun test` under `web/src`). */
function isWebTestPath(path: string): boolean {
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
function isWebSupportPath(path: string): boolean {
  if (!path.startsWith(webSrcPrefix) || !isCodeFile(path) || isWebTestPath(path)) return false;
  const segments = path.slice(webSrcPrefix.length).split("/");
  const name = segments.pop();
  if (name === undefined) return false;
  if (segments.includes("__tests__")) return true;
  return name.toLowerCase().includes("fixture");
}

/** Each string of a JSON text, its keys aside, or none where there is no text or it does not
 *  parse, which the `fakes` rule reports. */
function stringsOfJson(text: string | undefined): Set<string> {
  const strings = new Set<string>();
  if (text === undefined) return strings;
  try {
    JSON.parse(text, (_key, value: unknown) => {
      if (typeof value === "string") strings.add(value);
      return value;
    });
  } catch {
    return new Set();
  }
  return strings;
}

/** Whether a path is a Go file that the registry names: one a string of it is (a contract test
 *  file), or one that is no test and stands directly in a directory a string of it is (a fake's
 *  package). */
function isNamedGoFile(path: string, named: ReadonlySet<string>): boolean {
  if (!path.endsWith(".go")) return false;
  if (named.has(path)) return true;
  return !path.endsWith("_test.go") && named.has(path.slice(0, path.lastIndexOf("/")));
}

/** Each population's paths among `paths`. Every population is decided by a path alone but
 *  `fakes`, which holds the registry and the Go files its text names, so the registry's text is
 *  read, by `readRegistry`, where `fakes` is needed and `paths` holds the registry. */
function classifyPaths(
  paths: readonly string[],
  needed: ReadonlySet<Population> | undefined,
  readRegistry: () => string | undefined
): Map<Population, string[]> {
  const populations = new Map<Population, string[]>();
  const target = needed ?? new Set(allPopulations);
  for (const pop of allPopulations) {
    if (target.has(pop)) populations.set(pop, []);
  }

  const sorted = [...new Set(paths)].sort(compareCodeUnit);
  const named =
    target.has("fakes") && sorted.includes(fakesRegistryPath)
      ? stringsOfJson(readRegistry())
      : new Set<string>();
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
    if (target.has("e2e-sql") && isE2eOutsideRecordings(path) && /\.sql$/i.test(path)) {
      populations.get("e2e-sql")?.push(path);
    }
    if (target.has("fakes") && (path === fakesRegistryPath || isNamedGoFile(path, named))) {
      populations.get("fakes")?.push(path);
    }
  }
  return populations;
}

/** Every path the populations hold, each once. */
function pathsOf(classified: ReadonlyMap<Population, readonly string[]>): string[] {
  return [...new Set([...classified.values()].flat())];
}

function splitNullPaths(raw: string): string[] {
  return raw.split("\0").filter((entry) => entry.length > 0);
}

/** `git archive`'s tar of `paths` at `rev`, as bytes: the one git command here whose output is
 *  no text. Each path is read as itself, not as a pattern. */
function archiveOf(repoRoot: string, rev: string, paths: readonly string[]): Uint8Array {
  const result = spawnGit(repoRoot, [
    "--literal-pathspecs",
    "archive",
    "--format=tar",
    rev,
    "--",
    ...paths,
  ]);
  if (result.exitCode !== 0) {
    throw gitError(`archive ${rev}`, result.exitCode, result.stderr.toString("utf8"));
  }
  return result.stdout;
}

/** Whether a path stands on disk as a file: a path missing on disk, or a broken symlink, does
 *  not. */
function isFileOnDisk(path: string): boolean {
  try {
    return statSync(path).isFile();
  } catch {
    return false;
  }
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

/** Read populations from the working tree: tracked plus untracked non-ignored files, each that
 *  stands on disk as a file, so a tracked file deleted from the working tree is none. */
export function readWorkingTreePopulations(
  repoRoot: string,
  needed?: ReadonlySet<Population>
): PopulationFiles {
  const presentRoots = packageRoots.filter((dir) => existsSync(join(repoRoot, dir)));
  const listed =
    presentRoots.length === 0
      ? []
      : splitNullPaths(
          mustGit(
            repoRoot,
            ["ls-files", "--cached", "--others", "--exclude-standard", "-z", "--", ...presentRoots],
            "list working-tree files"
          )
        );
  const registry = join(repoRoot, fakesRegistryPath);
  const classified = classifyPaths(listed, needed, () =>
    isFileOnDisk(registry) ? readFileSync(registry, "utf8") : undefined
  );
  const onDisk = new Set(pathsOf(classified).filter((path) => isFileOnDisk(join(repoRoot, path))));
  const present = new Map(
    [...classified].map(([pop, paths]) => [pop, paths.filter((path) => onDisk.has(path))] as const)
  );
  return hydratePopulations(present, repoRoot);
}

/** Read populations at a git revision: its paths from `git ls-tree`, and the text of each path a
 *  population holds from a `git archive` of those paths alone, extracted into a scratch directory
 *  under `$TMPDIR`. Never runs `git ls-files` on the extracted archive. */
export function readRevisionPopulations(
  repoRoot: string,
  rev: string,
  needed?: ReadonlySet<Population>
): PopulationFiles {
  const listed = splitNullPaths(
    mustGit(
      repoRoot,
      ["ls-tree", "-r", "-z", "--name-only", rev, "--", ...packageRoots],
      `list files at ${rev}`
    )
  );
  const classified = classifyPaths(listed, needed, () =>
    mustGit(
      repoRoot,
      ["show", `${rev}:${fakesRegistryPath}`],
      `read ${fakesRegistryPath} at ${rev}`
    )
  );
  const paths = pathsOf(classified);
  if (paths.length === 0) {
    return hydratePopulations(classified, repoRoot);
  }

  const scratch = mkdtempSync(join(tmpdir(), "census-archive-"));
  try {
    const extracted = Bun.spawnSync(["tar", "-xf", "-", "-C", scratch], {
      stdin: archiveOf(repoRoot, rev, paths),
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
