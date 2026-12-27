import { createHash } from "node:crypto";
import { type Dirent, readdirSync, readFileSync, statSync } from "node:fs";
import { basename, dirname, join, relative, resolve } from "node:path";

import { entryChunkIn } from "./harness-processes";

export interface Dist {
  readonly dir: string;
  readonly entry: string;
  readonly indexSha256: string;
  readonly named: ReadonlySet<string>;
  readonly files: ReadonlyMap<string, string>;
}

export type Direction = "A→B" | "B→A";

export interface PairVerdict {
  readonly verdict: "one build" | "two builds";
  readonly aToB: readonly string[];
  readonly bToA: readonly string[];
  readonly lacking: readonly Direction[];
  readonly needsRetention: boolean;
}

const notLoaded = /\.(br|gz|map)$/;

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
    if (!file.isFile() && !(file.isSymbolicLink() && statSync(path).isFile())) continue;
    const sha256 = createHash("sha256").update(readFileSync(path)).digest("hex");
    files.set(`/assets/${relative(assets, path)}`, sha256);
  }
  return { dir, entry, indexSha256, named: namedByPage(htmlText), files };
}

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

export function lazyFiles(dist: Dist): string[] {
  return [...dist.files.keys()]
    .filter((file) => /\.(js|css)$/.test(file) && !dist.named.has(file))
    .sort();
}

export function pairVerdict(a: Dist, b: Dist): PairVerdict {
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
