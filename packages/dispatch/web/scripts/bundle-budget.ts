/**
 * INFRA-7106 R3's route budget, as INFRA-7744's spec R7 writes it, and a line for the entry
 * chunk: `bun web/scripts/bundle-budget.ts <outDir> [--init]` reads a build made with
 * `--manifest`, its `<outDir>` read as Vite reads `--outDir` (a relative path is below `web/`).
 *
 * For each route of `ROUTES` (`web/src/route-data.ts`) it counts the raw bytes of the chunk that
 * holds the route's page, by its source map, and of every chunk that chunk imports statically,
 * transitively: the chunks Vite preloads with the page. It leaves out the entry chunk's static
 * closure, which a cold load has fetched before the route, so an eager route, whose page is in
 * that closure, counts 0 and the entry line holds it. The entry line counts that closure itself.
 * It prints `route=<id> bytes=<n> budget=<n>` for each route, then `route=entry …`, then the
 * entry's gzip -9 bytes, and compares each count with its line in `web/route-budgets.json`.
 *
 * It exits 1 naming the route on a route or the entry over its budget, a route with no line, a
 * line for no route, and a route whose page module no chunk holds; a route table with no route or
 * a manifest with no HTML entry chunk is UNKNOWN. `--init` prints the JSON of every line at its
 * count plus 20,000 bytes, the rule of INFRA-7744's spec, and writes nothing.
 */
import { readFileSync, statSync } from "node:fs";
import { join, resolve } from "node:path";
import { gzipSync } from "node:zlib";
import { ROUTES, type RouteEntry } from "../src/route-data";
import {
  closure,
  htmlEntryKeys,
  type ManifestChunk,
  mapSources,
  readManifest,
  repoPath,
  routePageChunks,
  WEB_DIR,
} from "./route-chunks";

/** The line of the entry chunk's static closure in the budgets. */
const ENTRY = "entry";

/** What `--init` adds to each count, INFRA-7744's spec's rule for a new budget. */
const HEADROOM_BYTES = 20_000;

const BUDGETS_PATH = join(WEB_DIR, "route-budgets.json");

/**
 * Each route's count by its id, in `routes`' order, then the entry's under `entry`, where
 * `modulesOf(key)` gives the modules the chunk at `key` holds and `bytesOf(key)` its raw bytes.
 */
export function routeCounts(
  manifest: ReadonlyMap<string, ManifestChunk>,
  routes: readonly RouteEntry[],
  modulesOf: (key: string) => readonly string[],
  bytesOf: (key: string) => number
): { counts: Map<string, number>; breaks: string[] } {
  const counts = new Map<string, number>();
  if (routes.length === 0) {
    return { counts, breaks: ["UNKNOWN: the route table holds no route, so nothing was counted"] };
  }
  const entries = htmlEntryKeys(manifest);
  if (entries.length === 0) {
    return {
      counts,
      breaks: ["UNKNOWN: the manifest names no HTML entry chunk, so nothing was counted"],
    };
  }
  const sum = (keys: string[]) => keys.reduce((total, key) => total + bytesOf(key), 0);
  const entryKeys = closure(manifest, entries, (entry) => entry.imports, new Set());
  const loaded = new Set(entryKeys);
  const pages = routePageChunks(manifest, routes, modulesOf);
  const breaks: string[] = [];
  for (const { id, module } of routes) {
    const page = pages.get(id);
    if (page === undefined) {
      breaks.push(
        `route ${id}: no chunk that the HTML entry chunk reaches holds src/${module} by its source map`
      );
      continue;
    }
    counts.set(id, sum(closure(manifest, [page], (entry) => entry.imports, loaded)));
  }
  counts.set(ENTRY, sum(entryKeys));
  return { counts, breaks };
}

/** One line for each count, in its order, and a break for each count over or without its
 *  budget and for each budget that names no count. */
export function budgetBreaks(
  counts: ReadonlyMap<string, number>,
  budgets: Readonly<Record<string, number>>
): { lines: string[]; breaks: string[] } {
  const lines: string[] = [];
  const breaks: string[] = [];
  for (const [id, bytes] of counts) {
    const budget = budgets[id];
    lines.push(`route=${id} bytes=${bytes} budget=${budget ?? "none"}`);
    if (budget === undefined) {
      breaks.push(`route ${id} has no budget in web/route-budgets.json`);
    } else if (bytes > budget) {
      breaks.push(`route ${id} is over its budget: ${bytes} bytes, budget ${budget}`);
    }
  }
  for (const id of Object.keys(budgets)) {
    if (!counts.has(id)) {
      breaks.push(
        `web/route-budgets.json holds a budget for ${id}, which no route of ROUTES holds`
      );
    }
  }
  return { lines, breaks };
}

/** Each line at its count plus `HEADROOM_BYTES`, the content of a new `route-budgets.json`. */
export function initialBudgets(counts: ReadonlyMap<string, number>): Record<string, number> {
  return Object.fromEntries([...counts].map(([id, bytes]) => [id, bytes + HEADROOM_BYTES]));
}

function readBudgets(): Record<string, number> {
  const budgets: unknown = JSON.parse(readFileSync(BUDGETS_PATH, "utf8"));
  if (typeof budgets !== "object" || budgets === null || Array.isArray(budgets)) {
    throw new Error(`${BUDGETS_PATH} is not an object of budgets by route id`);
  }
  for (const [id, budget] of Object.entries(budgets)) {
    if (!Number.isSafeInteger(budget) || (budget as number) < 0) {
      throw new Error(`${BUDGETS_PATH}: the budget of ${id} is not a whole number of bytes`);
    }
  }
  return budgets as Record<string, number>;
}

function main(outDir: string, init: boolean): number {
  const manifest = readManifest(outDir);
  const fileOf = (key: string) => {
    const entry = manifest.get(key);
    if (entry === undefined) throw new Error(`the manifest holds no ${key}`);
    return entry.file;
  };
  const { counts, breaks } = routeCounts(
    manifest,
    ROUTES,
    (key) => mapSources(outDir, fileOf(key)).map(repoPath),
    (key) => statSync(join(outDir, fileOf(key))).size
  );
  for (const line of breaks) console.error(`bundle-budget: ${line}`);
  if (breaks.length > 0) return 1;

  if (init) {
    console.log(JSON.stringify(initialBudgets(counts), null, 2));
    return 0;
  }
  const result = budgetBreaks(counts, readBudgets());
  for (const line of result.lines) console.log(line);
  const entryKeys = closure(manifest, htmlEntryKeys(manifest), (entry) => entry.imports, new Set());
  const gzipped = entryKeys.reduce(
    (total, key) => total + gzipSync(readFileSync(join(outDir, fileOf(key))), { level: 9 }).length,
    0
  );
  console.log(`entry gzip-9 bytes=${gzipped}`);
  for (const line of result.breaks) console.error(`bundle-budget: ${line}`);
  return result.breaks.length === 0 ? 0 : 1;
}

if (import.meta.main) {
  const args = process.argv.slice(2);
  const init = args.includes("--init");
  const outDir = args.find((arg) => arg !== "--init");
  if (outDir === undefined || args.length > (init ? 2 : 1)) {
    console.error(
      "usage: bun web/scripts/bundle-budget.ts <outDir of a --manifest build> [--init]\n" +
        "  a relative outDir is below web/, as Vite reads --outDir"
    );
    process.exit(2);
  }
  process.exit(main(resolve(WEB_DIR, outDir), init));
}
