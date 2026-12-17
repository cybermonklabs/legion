/** A web dist read from disk: its entry chunk, the hashes of its `index.html` and of that entry
 *  chunk, and the commit a `build-dispatch-build.sh` directory says it was built from. The entry is
 *  named by the path a page requests it by, `/assets/<name>`, as `entryChunkOf` names it. */

import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { basename, dirname, join, resolve } from "node:path";

import { entryChunkIn } from "./harness-processes";

/** A web dist as `readDist` reads it. */
export interface Dist {
  /** The directory it was read from. */
  readonly dir: string;
  /** The entry chunk its `index.html` names, `/assets/index-*.js`. */
  readonly entry: string;
  /** The sha256 of `index.html`. */
  readonly indexSha256: string;
  /** The sha256 of the entry chunk, the file a page of this dist loads itself from. */
  readonly entrySha256: string;
}

/** The bytes of the file at `path`, refused as `missing` where there is no such file. */
function readOrRefuse(path: string, missing: string): Buffer {
  try {
    return readFileSync(path);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") throw new Error(missing);
    throw error;
  }
}

/** Reads the web dist at `dir`. A directory with no `index.html`, whose `index.html` names no entry
 *  chunk, or that holds no file of the entry chunk it names, is refused by name: it is no dist a
 *  page comes from. */
export function readDist(dir: string): Dist {
  const page = join(dir, "index.html");
  const html = readOrRefuse(page, `${dir} holds no index.html, so it is no web dist`);
  const entry = entryChunkIn(html.toString("utf8"), page);
  const chunk = readOrRefuse(
    join(dir, entry),
    `${dir} holds no ${entry}, the entry chunk its index.html names, so it is no web dist`
  );
  return {
    dir,
    entry,
    entrySha256: createHash("sha256").update(chunk).digest("hex"),
    indexSha256: createHash("sha256").update(html).digest("hex"),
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
