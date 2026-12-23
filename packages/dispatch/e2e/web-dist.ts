import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { basename, dirname, join, resolve } from "node:path";

import { entryChunkIn } from "./harness-processes";

export interface Dist {
  readonly dir: string;
  readonly entry: string;
  readonly indexSha256: string;
  readonly entrySha256: string;
}

function readOrRefuse(path: string, missing: string): Buffer {
  try {
    return readFileSync(path);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") throw new Error(missing);
    throw error;
  }
}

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
