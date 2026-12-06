/** The `names` group of the structure census: how code outside the Dispatch web package reaches
 *  its browser test harness, how the harness reaches the broker client, which name the web package
 *  carries, and which manifests it holds. It counts five kinds, each over the repository's tracked
 *  files, and reports each instance of each as a hit:
 *
 *  - production files of `packages/dispatch/web/src`, whose names hold none of `.test.`, `.spec.`,
 *    `.e2e.`, `fixture` and `.coverage.` and which stand under no `__tests__` directory, with an
 *    import whose relative specifier resolves into a `__tests__` directory;
 *  - files outside `packages/dispatch` with a relative import into `packages/dispatch/e2e`, each
 *    file once, read both ways below;
 *  - relative imports into `packages/cipher-client/src` from `packages/dispatch/e2e`, one per
 *    import;
 *  - tracked files that name the package's old name, other than `packages/envoy/docker/Dockerfile`,
 *    which is printed on a line of its own and counted nowhere;
 *  - `package.json` files under `packages/dispatch` other than the package's own,
 *    `e2e/package.json`, `web/src/fonts/inter/package.json` (the vendored Inter font's) and
 *    `web/src/features/going/step-section/package.json` (the code ported from
 *    slopus/happy-desktop, which `scripts/third-party-notices.ts` reads to list it).
 *
 *  Imports are read from TypeScript's syntax tree (`parsedImports`) in each tracked `.ts`, `.tsx`,
 *  `.mts`, `.cts`, `.js`, `.jsx`, `.mjs`, `.cjs` and `.mdx` file that one of the first three counts
 *  reads, and a relative specifier resolves against the file's directory, with or without an
 *  extension. The text pass (`writtenImports`) reads every tracked file outside the package but a
 *  `.md` or `.mdx` one or a binary one, for the second count alone: a specifier in a string runs
 *  from whatever directory the command that runs it stands in, which the text does not say, so it
 *  counts where it resolves into the harness from the file's directory or any directory above it.
 *  An `.mdx` file's fenced examples run nothing, and its ESM is parsed. The old name is read in
 *  every tracked file by `git grep`, and is built here from two parts, so this file does not name
 *  it. */

import { readFileSync } from "node:fs";
import { join, posix } from "node:path";

import type { CensusGroup, CensusHit } from "../census";
import { git } from "../git";
import { isParsed, parsedImports, type WrittenImport, writtenImports } from "../imports";

const dispatchPackage = "packages/dispatch/";
const webSource = "packages/dispatch/web/src/";
const harness = "packages/dispatch/e2e";
const brokerClient = "packages/cipher-client/src";
const oldName = ["@sjawhar", "dispatch"].join("/");
const dockerfile = "packages/envoy/docker/Dockerfile";

/** The manifests `packages/dispatch` may hold. */
const allowedManifests = [
  "packages/dispatch/package.json",
  "packages/dispatch/e2e/package.json",
  "packages/dispatch/web/src/fonts/inter/package.json",
  "packages/dispatch/web/src/features/going/step-section/package.json",
];

/** The name parts that make a file of `web/src` a test file. */
const testNameParts = [".test.", ".spec.", ".e2e.", "fixture", ".coverage."];

const kinds = {
  testImports: "production files under web/src that import from __tests__",
  outsideImports:
    "files outside packages/dispatch with a relative import into packages/dispatch/e2e",
  brokerImports: "relative imports into packages/cipher-client/src from packages/dispatch/e2e",
  oldName: "tracked files that name the old package name",
  manifests:
    "package.json files under packages/dispatch other than the package's own, e2e/package.json, web/src/fonts/inter/package.json and web/src/features/going/step-section/package.json",
} as const;

/** Whether `path`, repository-relative, is `directory` or under it. */
function isIn(path: string, directory: string): boolean {
  return path === directory || path.startsWith(`${directory}/`);
}

/** Whether `specifier` is relative: `.`, `..`, or starting `./` or `../`. */
function isRelative(specifier: string): boolean {
  return /^\.\.?(?:\/|$)/.test(specifier);
}

/** Whether `path` is a production file of `web/src` (the first count's files). */
function isProductionSource(path: string): boolean {
  if (!path.startsWith(webSource)) return false;
  const parts = path.split("/");
  const name = parts.at(-1) ?? "";
  return (
    !parts.slice(0, -1).includes("__tests__") && !testNameParts.some((part) => name.includes(part))
  );
}

/** Whether a specifier of the text pass in the file at `path` resolves into the harness from the
 *  file's directory or from any directory above it. */
function textNamesHarness(path: string, specifier: string): boolean {
  for (let directory = posix.dirname(path); ; directory = posix.dirname(directory)) {
    if (isIn(posix.join(directory, specifier), harness)) return true;
    if (directory === ".") return false;
  }
}

/** Every path git tracks, and those of them that are regular files, which the readers read:
 *  `git ls-files -s` gives each entry's mode, and a symbolic link or a submodule holds no text of
 *  its own. */
async function trackedFiles(root: string): Promise<{ paths: string[]; regular: string[] }> {
  const paths = new Set<string>();
  const regular = new Set<string>();
  for (const entry of (await git(["ls-files", "-z", "-s"], root)).split("\0")) {
    const tab = entry.indexOf("\t");
    if (tab === -1) continue;
    const path = entry.slice(tab + 1);
    paths.add(path);
    if (entry.startsWith("100644 ") || entry.startsWith("100755 ")) regular.add(path);
  }
  return { paths: [...paths], regular: [...regular] };
}

/** Whether `bytes` are a binary file's, as git tells one: a NUL among the first 8000 bytes. */
function isBinary(bytes: Uint8Array): boolean {
  return bytes.subarray(0, 8000).includes(0);
}

/** How a hit's detail names one import. */
function shown(kind: string, found: WrittenImport): string {
  return `${kind}, line ${found.line}: ${found.form} "${found.specifier}"`;
}

/** What the import readers find in `files`, the tracked regular files of the repository at
 *  `root`: the hits of the first three counts, each count, and how many files they read. */
function readImports(root: string, files: readonly string[]) {
  const hits: CensusHit[] = [];
  const testImporters = new Set<string>();
  const outsideImporters = new Set<string>();
  let brokerImports = 0;
  let filesRead = 0;
  for (const path of files) {
    const outside = !path.startsWith(dispatchPackage);
    const production = isProductionSource(path);
    const inHarness = isIn(path, harness);
    const parses = isParsed(path) && (outside || production || inHarness);
    const textPass = outside && !path.endsWith(".md") && !path.endsWith(".mdx");
    if (!parses && !textPass) continue;
    const bytes = readFileSync(join(root, path));
    filesRead++;
    const textRead = textPass && !isBinary(bytes);
    if (!parses && !textRead) continue;
    const text = bytes.toString("utf8");
    const parsed = parses ? parsedImports(path, text) : [];
    const directory = posix.dirname(path);
    for (const found of parsed) {
      if (!isRelative(found.specifier)) continue;
      const target = posix.join(directory, found.specifier);
      if (production && target.split("/").includes("__tests__")) {
        testImporters.add(path);
        hits.push({ path, detail: shown("import from __tests__", found) });
      }
      if (inHarness && isIn(target, brokerClient)) {
        brokerImports++;
        hits.push({ path, detail: shown(`relative import into ${brokerClient}`, found) });
      }
      if (outside && isIn(target, harness)) {
        outsideImporters.add(path);
        hits.push({ path, detail: shown(`relative import into ${harness}`, found) });
      }
    }
    if (!textRead) continue;
    // A specifier the parser read is resolved as the module loader resolves it, from the file's
    // directory, so the text pass adds only what the parser did not read: an import in a string,
    // or in a file no parser reads.
    const read = new Set(parsed.map((found) => found.specifier));
    for (const found of writtenImports(text)) {
      if (read.has(found.specifier) || !isRelative(found.specifier)) continue;
      if (!textNamesHarness(path, found.specifier)) continue;
      outsideImporters.add(path);
      hits.push({ path, detail: shown(`relative import into ${harness}`, found) });
    }
  }
  return {
    filesRead,
    hits,
    testImporters: testImporters.size,
    outsideImporters: outsideImporters.size,
    brokerImports,
  };
}

const names: CensusGroup = {
  name: "names",
  async run(root) {
    const { paths, regular } = await trackedFiles(root);
    // `git grep` reads every tracked file in a process of its own while this one reads its
    // share; each takes about 2 s over the whole repository.
    const [imports, grep] = await Promise.all([
      Promise.resolve().then(() => readImports(root, regular)),
      git(["grep", "-z", "-l", "-F", "-e", oldName], root, [0, 1]),
    ]);
    const { hits } = imports;

    let oldNameFiles = 0;
    for (const path of grep.split("\0").filter((file) => file !== "")) {
      if (path === dockerfile) {
        console.log(`apart, as INFRA-6469's: ${dockerfile} names the old package name`);
        continue;
      }
      oldNameFiles++;
      const lines = readFileSync(join(root, path), "utf8").split("\n");
      const at = lines.findIndex((line) => line.includes(oldName));
      const line = at === -1 ? "" : `, line ${at + 1}: ${lines[at]?.trim().slice(0, 120)}`;
      hits.push({ path, detail: `names the old package name${line}` });
    }

    let manifests = 0;
    for (const path of paths) {
      if (!path.startsWith(dispatchPackage) || posix.basename(path) !== "package.json") continue;
      if (allowedManifests.includes(path)) continue;
      manifests++;
      hits.push({
        path,
        detail: "a package.json under packages/dispatch beyond the four it holds",
      });
    }

    return {
      filesRead: imports.filesRead,
      hits,
      counts: {
        [kinds.testImports]: imports.testImporters,
        [kinds.outsideImports]: imports.outsideImporters,
        [kinds.brokerImports]: imports.brokerImports,
        [kinds.oldName]: oldNameFiles,
        [kinds.manifests]: manifests,
      },
    };
  },
};

export default names;
