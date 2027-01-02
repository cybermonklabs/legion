import { readdirSync, readFileSync, statSync } from "node:fs";
import { basename, join, resolve, sep } from "node:path";
import type { RouteEntry } from "../src/route-data";

export const WEB_DIR = resolve(import.meta.dir, "..");

const REPO_DIR = resolve(WEB_DIR, "..", "..", "..");

const ROUTE_MODULE_DIR = "packages/dispatch/web/src/";

export interface ManifestChunk {
  file: string;
  src: string | null;
  isEntry: boolean;
  isDynamicEntry: boolean;
  imports: string[];
  dynamicImports: string[];
}

function isStringArray(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((item) => typeof item === "string");
}

function readJson(path: string): unknown {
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

export function repoPath(source: string): string {
  return source.startsWith(`${REPO_DIR}/`) ? source.slice(REPO_DIR.length + 1) : source;
}

export function allImports(entry: ManifestChunk): string[] {
  return [...entry.imports, ...entry.dynamicImports];
}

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

export function htmlEntryKeys(manifest: ReadonlyMap<string, ManifestChunk>): string[] {
  return [...manifest]
    .filter(([, entry]) => entry.isEntry && entry.src?.endsWith(".html") === true)
    .map(([key]) => key);
}

export function routePageChunks(
  manifest: ReadonlyMap<string, ManifestChunk>,
  routes: readonly RouteEntry[],
  modulesOf: (key: string) => readonly string[]
): { staticKeys: string[]; pages: Map<string, string> } {
  const entries = htmlEntryKeys(manifest).filter((key) => manifest.get(key)?.src === "index.html");
  const staticKeys = closure(manifest, entries, (entry) => entry.imports, new Set());
  const isStatic = new Set(staticKeys);
  const dynamicKeys = closure(manifest, entries, allImports, new Set()).filter(
    (key) => !isStatic.has(key)
  );
  const holder = new Map<string, string>();
  for (const key of [...staticKeys, ...dynamicKeys]) {
    for (const path of modulesOf(key)) {
      if (!holder.has(path)) holder.set(path, key);
    }
  }
  const pages = new Map<string, string>();
  for (const { id, module } of routes) {
    const key = holder.get(`${ROUTE_MODULE_DIR}${module}`);
    if (key !== undefined) pages.set(id, key);
  }
  return { staticKeys, pages };
}

export function routeClosures(
  manifest: ReadonlyMap<string, ManifestChunk>,
  staticKeys: readonly string[],
  pages: ReadonlyMap<string, string>
): Map<string, string[]> {
  const loaded = new Set(staticKeys);
  return new Map(
    [...pages].map(([id, page]) => [
      id,
      closure(manifest, [page], (entry) => entry.imports, loaded),
    ])
  );
}

export function writtenScripts(outDir: string): Map<string, number> {
  return new Map(
    readdirSync(join(outDir, "assets"), { recursive: true, encoding: "utf8" })
      .filter((name) => name.endsWith(".js"))
      .map((name) => {
        const file = `assets/${name.split(sep).join("/")}`;
        return [file, statSync(join(outDir, file)).size] as const;
      })
  );
}
