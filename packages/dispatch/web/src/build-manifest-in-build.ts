import { readFileSync } from "node:fs";
import { basename, join, resolve } from "node:path";

/** The repository's root, which a module is printed below: `web/` is `packages/dispatch/web/`. */
const REPO_DIR = resolve(import.meta.dir, "..", "..", "..", "..");

/** The fields of a manifest chunk this script reads. */
export interface ManifestChunk {
  file: string;
  src: string | null;
  isEntry: boolean;
  isDynamicEntry: boolean;
  imports: string[];
  dynamicImports: string[];
}

export function isStringArray(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((item) => typeof item === "string");
}

export function readJson(path: string): unknown {
  let text: string;
  try {
    text = readFileSync(path, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") {
      throw new Error(`${path} does not exist: build with --manifest into this out dir`);
    }
    throw error;
  }
  return JSON.parse(text);
}

export function readManifest(outDir: string): Map<string, ManifestChunk> {
  const path = join(outDir, ".vite", "manifest.json");
  const manifest = readJson(path);
  if (typeof manifest !== "object" || manifest === null) {
    throw new Error(`${path} is not a manifest of chunks`);
  }
  const chunks = new Map<string, ManifestChunk>();
  for (const [key, entry] of Object.entries(manifest)) {
    if (typeof entry !== "object" || entry === null || !("file" in entry)) {
      throw new Error(`${path}: ${key} names no file`);
    }
    const { file } = entry;
    if (typeof file !== "string") throw new Error(`${path}: ${key} names no file`);
    const imports = "imports" in entry ? entry.imports : [];
    const dynamicImports = "dynamicImports" in entry ? entry.dynamicImports : [];
    if (!isStringArray(imports) || !isStringArray(dynamicImports)) {
      throw new Error(`${path}: the imports of ${key} are not a list of chunks`);
    }
    chunks.set(key, {
      file,
      src: "src" in entry && typeof entry.src === "string" ? entry.src : null,
      isEntry: "isEntry" in entry && entry.isEntry === true,
      isDynamicEntry: "isDynamicEntry" in entry && entry.isDynamicEntry === true,
      imports,
      dynamicImports,
    });
  }
  return chunks;
}

/**
 * Each source of the map of `file`, a chunk below `assets/`, resolved to an absolute path: the
 * build moves each map to `source-maps/` and names its sources below the repository's root
 * (`sourceMapOutput` in `web/vite.config.ts`).
 */
export function mapSources(outDir: string, file: string): string[] {
  const path = join(outDir, "source-maps", `${basename(file)}.map`);
  const map = readJson(path);
  if (typeof map !== "object" || map === null || !("sources" in map)) {
    throw new Error(`${path} lists no sources`);
  }
  const { sources } = map;
  if (!isStringArray(sources)) throw new Error(`${path} lists no sources`);
  const sourceRoot =
    "sourceRoot" in map && typeof map.sourceRoot === "string" ? map.sourceRoot : "";
  return sources.map((source) => resolve(REPO_DIR, sourceRoot, source));
}

/** The key of the dynamic entry whose `src` is `src`, or null where the build has none. */
export function dynamicEntryKey(
  manifest: ReadonlyMap<string, ManifestChunk>,
  src: string
): string | null {
  for (const [key, entry] of manifest) {
    if (entry.src === src && entry.isDynamicEntry) return key;
  }
  return null;
}

/** Every chunk `entry` imports: its static imports, then its dynamic ones. */
export function allImports(entry: ManifestChunk): string[] {
  return [...entry.imports, ...entry.dynamicImports];
}

/** `roots` and every chunk they reach through `follow`, never entering a key of `stopAt`. */
export function closure(
  manifest: ReadonlyMap<string, ManifestChunk>,
  roots: string[],
  follow: (entry: ManifestChunk) => string[],
  stopAt: ReadonlySet<string>
): string[] {
  const reached = new Set<string>();
  const queue = [...roots];
  for (let key = queue.pop(); key !== undefined; key = queue.pop()) {
    if (reached.has(key) || stopAt.has(key)) continue;
    const entry = manifest.get(key);
    if (entry === undefined) throw new Error(`the manifest imports ${key}, which it does not hold`);
    reached.add(key);
    queue.push(...follow(entry));
  }
  return [...reached].sort();
}

/**
 * The manifest key of the first chunk holding each module below `web/src/`, keyed by its path
 * below that directory. Only chunks `entries` reaches through static and dynamic imports count,
 * in sorted closure order. `modulesOf` lists source-map modules below the repository root and is
 * called once for each reached chunk.
 */
export function moduleChunkKeys(
  manifest: ReadonlyMap<string, ManifestChunk>,
  modulesOf: (key: string) => readonly string[],
  entries: string[] = ["index.html"]
): Map<string, string> {
  const moduleDir = "packages/dispatch/web/src/";
  const keys = new Map<string, string>();
  for (const key of closure(manifest, entries, allImports, new Set())) {
    for (const path of modulesOf(key)) {
      if (!path.startsWith(moduleDir)) continue;
      const module = path.slice(moduleDir.length);
      if (!keys.has(module)) keys.set(module, key);
    }
  }
  return keys;
}
