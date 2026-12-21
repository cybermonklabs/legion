/** Two web dists as a roll reads them: which files a page of each build loads lazily, and which
 *  of those only one build holds.
 *
 * A page names its entry chunk, its module preloads and its stylesheets in `index.html`, and
 * loads every other script and stylesheet of its build later, when a route or a worker asks for
 * it. After a roll stops every process of the page's build, such a lazy file is answered by the
 * surviving build alone. A lazy file the survivor does not hold with the same bytes is a witness:
 * the one request whose answer shows that the survivor serves the outgoing build's files rather
 * than its own. `pairVerdict` names the witnesses each way. A pair that lacks them in either
 * direction cannot show that direction, so the two-builds rows (`two-builds.multiprocess.e2e.ts`)
 * run the roll again against a retention pair, which `e2e/tools/retention-pair.ts` finds.
 *
 * Every function but `readDist` and `distCommit` is pure over what those two read. A file is
 * named by the path a page requests it by, `/assets/<name>`, as `entryChunkOf` names the entry.
 */

import { createHash } from "node:crypto";
import { type Dirent, readdirSync, readFileSync, statSync } from "node:fs";
import { basename, dirname, join, relative, resolve } from "node:path";

import { entryChunkIn } from "./harness-processes";

/** A web dist as the pair verdict reads it. */
export interface Dist {
  /** The directory it was read from. */
  readonly dir: string;
  /** The entry chunk its `index.html` names, `/assets/index-*.js`. */
  readonly entry: string;
  /** The sha256 of `index.html`, so two builds whose page markup differs are never `one build`. */
  readonly indexSha256: string;
  /** Every script and stylesheet under `/assets/` its `index.html` names: the entry chunk, each
   *  module preload and each stylesheet. */
  readonly named: ReadonlySet<string>;
  /** Every file under `assets/` with its sha256, by the path a page requests it by. A compressed
   *  copy (`.br`, `.gz`) is the same file under another encoding, and a source map is never
   *  loaded by a page, so neither is here. */
  readonly files: ReadonlyMap<string, string>;
}

/** A direction of a roll: the outgoing build, then the surviving one. */
export type Direction = "A→B" | "B→A";

export interface PairVerdict {
  /** `one build` where both dists hold the same files with the same bytes. */
  readonly verdict: "one build" | "two builds";
  /** The lazy files of A that B does not hold with the same bytes: what a tab of A loads from B
   *  after a roll that stopped every process of A, and only B's answer can show. */
  readonly aToB: readonly string[];
  /** The same for a tab of B whose processes stopped, loading from A. */
  readonly bToA: readonly string[];
  /** Each direction with no witness, in the order above. */
  readonly lacking: readonly Direction[];
  /** Whether the roll rows need a retention pair: the pair is one build, or lacks a witness in
   *  either direction. */
  readonly needsRetention: boolean;
}

/** Leaves out the files of `assets/` that are no file a page loads: compressed copies and source
 *  maps. */
const notLoaded = /\.(br|gz|map)$/;

/** Reads the web dist at `dir`. A directory with no `index.html`, or whose `index.html` names no
 *  entry chunk, is refused by name: it is no dist a page comes from, and an empty list of lazy
 *  files read from it would pass for a build that loads nothing lazily. A file under `assets/` may
 *  be a symbolic link to the file, as each is in a Bazel test's runfiles (the target's
 *  `//packages/dispatch:web_dist` and its previous release): the link is read as the file it
 *  names. */
export function readDist(dir: string): Dist {
  const page = join(dir, "index.html");
  let html: Buffer;
  try {
    html = readFileSync(page);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") {
      throw new Error(`${dir} holds no index.html, so it is no web dist`);
    }
    throw error;
  }
  const htmlText = html.toString("utf8");
  const entry = entryChunkIn(htmlText, page);
  const indexSha256 = createHash("sha256").update(html).digest("hex");
  const files = new Map<string, string>();
  const assets = join(dir, "assets");
  let listed: Dirent[] = [];
  try {
    listed = readdirSync(assets, { recursive: true, withFileTypes: true });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
  }
  for (const file of listed) {
    if (notLoaded.test(file.name)) continue;
    const path = join(file.parentPath, file.name);
    if (!(file.isFile() || (file.isSymbolicLink() && statSync(path).isFile()))) continue;
    const sha256 = createHash("sha256").update(readFileSync(path)).digest("hex");
    files.set(`/assets/${relative(assets, path)}`, sha256);
  }
  return { dir, entry, indexSha256, named: namedByPage(htmlText), files };
}

/** Drops every HTML comment from `html` in one linear pass, joining non-comment slices with a
 *  space so adjacent slices cannot fuse into a new tag or comment, and stopping at an unclosed
 *  comment. */
function stripHtmlComments(html: string): string {
  const parts: string[] = [];
  let cursor = 0;
  while (cursor < html.length) {
    const start = html.indexOf("<!--", cursor);
    if (start === -1) {
      parts.push(html.slice(cursor));
      break;
    }
    parts.push(html.slice(cursor, start));
    const end = html.indexOf("-->", start + 4);
    if (end === -1) break;
    cursor = end + 3;
  }
  return parts.join(" ");
}

/** Every `/assets/` script and stylesheet a page's markup names: a `<script src>`, and a
 *  `<link href>` whose `rel` is `modulepreload` or `stylesheet`. Comments are left out first, since
 *  the page's own explains its loader in prose that names those words. */
function namedByPage(html: string): Set<string> {
  const named = new Set<string>();
  const markup = stripHtmlComments(html);
  for (const [tag, element] of markup.matchAll(/<(script|link)\b[^>]*>/gi)) {
    const attribute = (name: string) =>
      new RegExp(`\\s${name}\\s*=\\s*"([^"]*)"`, "i").exec(tag)?.[1];
    const target =
      element.toLowerCase() === "script"
        ? attribute("src")
        : ["modulepreload", "stylesheet"].includes(attribute("rel")?.toLowerCase() ?? "")
          ? attribute("href")
          : undefined;
    if (target?.startsWith("/assets/")) named.add(target);
  }
  return named;
}

/** Every script and stylesheet of `dist` that its `index.html` does not name, workers included,
 *  sorted: the files a page of that build loads after it started. */
export function lazyFiles(dist: Dist): string[] {
  return [...dist.files.keys()]
    .filter((file) => /\.(js|css)$/.test(file) && !dist.named.has(file))
    .sort();
}

/** The verdict on a pair: A this tree's dist, B the other build's. */
export function pairVerdict(a: Dist, b: Dist): PairVerdict {
  // Where the files are the same, no lazy file of either side is missing from the other, so both
  // lists come out empty below.
  const oneBuild =
    a.indexSha256 === b.indexSha256 &&
    a.files.size === b.files.size &&
    [...a.files].every(([file, sha256]) => b.files.get(file) === sha256);
  const aToB = lazyFiles(a).filter((file) => b.files.get(file) !== a.files.get(file));
  const bToA = lazyFiles(b).filter((file) => a.files.get(file) !== b.files.get(file));
  const lacking: Direction[] = [];
  if (aToB.length === 0) lacking.push("A→B");
  if (bToA.length === 0) lacking.push("B→A");
  return {
    verdict: oneBuild ? "one build" : "two builds",
    aToB,
    bToA,
    lacking,
    needsRetention: lacking.length > 0,
  };
}

/** The commit a dist was built from: the `COMMIT` that `build-dispatch-build.sh` writes beside the
 *  `web/` it copies the dist to, which it writes last, once the build is complete. Undefined where
 *  there is none, which means provenance unknown: this tree's own dist (`webDistOf("a")`) has no
 *  such file, and its commit is never taken from this checkout, which may have changed since the
 *  dist was built. A `COMMIT` that holds no commit id is refused by name. */
export function distCommit(dir: string): string | undefined {
  const resolved = resolve(dir);
  if (basename(resolved) !== "web") return undefined;
  const file = join(dirname(resolved), "COMMIT");
  let commit: string;
  try {
    commit = readFileSync(file, "utf8").trim();
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
  if (!/^[0-9a-f]{40}([0-9a-f]{24})?$/.test(commit)) {
    throw new Error(`${file} holds no commit id: ${JSON.stringify(commit)}`);
  }
  return commit;
}
