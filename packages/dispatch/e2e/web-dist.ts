/** A web dist read from disk: its entry chunk, the hash of its `index.html` and the hash of each
 *  file under `assets/`, and the commit a `build-dispatch-build.sh` directory says it was built
 *  from. A file is named by the path a page requests it by, `/assets/<name>`, as `entryChunkOf`
 *  names the entry. */

import { createHash } from "node:crypto";
import { type Dirent, readdirSync, readFileSync } from "node:fs";
import { basename, dirname, join, relative, resolve } from "node:path";

import { entryChunkIn } from "./harness-processes";

/** A web dist as `readDist` reads it. */
export interface Dist {
  /** The directory it was read from. */
  readonly dir: string;
  /** The entry chunk its `index.html` names, `/assets/index-*.js`. */
  readonly entry: string;
  /** The sha256 of `index.html`. */
  readonly indexSha256: string;
  /** Every file under `assets/` with its sha256, by the path a page requests it by. A compressed
   *  copy (`.br`, `.gz`) is the same file under another encoding, and a source map is never
   *  loaded by a page, so neither is here. */
  readonly files: ReadonlyMap<string, string>;
}

/** Leaves out the files of `assets/` that are no file a page loads: compressed copies and source
 *  maps. */
const notLoaded = /\.(br|gz|map)$/;

/** Reads the web dist at `dir`. A directory with no `index.html`, or whose `index.html` names no
 *  entry chunk, is refused by name: it is no dist a page comes from. */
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
  const entry = entryChunkIn(html.toString("utf8"), page);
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
    if (!file.isFile() || notLoaded.test(file.name)) continue;
    const path = join(file.parentPath, file.name);
    const sha256 = createHash("sha256").update(readFileSync(path)).digest("hex");
    files.set(`/assets/${relative(assets, path)}`, sha256);
  }
  return { dir, entry, indexSha256, files };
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
