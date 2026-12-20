/**
 * `bun web/scripts/bundle-budget.ts <outDir> [--init]` reads a build made with `--manifest`, its
 * `<outDir>` read as Vite reads `--outDir` (a relative path is below `web/`).
 *
 * For each route of `ROUTES` (`web/src/route-data.ts`) it counts the raw bytes of the chunk that
 * holds the route's page, by its source map, and of every chunk that chunk imports statically,
 * transitively: the chunks Vite preloads with the page. It leaves out the entry chunk's static
 * closure, which a cold load has fetched before the route, so an eager route, whose page is in
 * that closure, counts 0 and the entry line holds it. The entry line counts that closure itself.
 * The `other` line counts, once each, every JavaScript file the build writes under `assets/` that
 * neither the entry line nor a route's line counts, whether or not the manifest names it: what a
 * page loads later through a dynamic import, and the workers and the chunks they load, so code
 * moved behind `lazy()` or into a worker leaves its route's line for this one. It prints
 * `route=<id> bytes=<n> budget=<n>` for each route it counted, then `route=entry …` and
 * `route=other …`, then the entry's gzip -9 bytes, and compares each count with its line in
 * `web/route-budgets.json`.
 *
 * It exits 1 naming the route on a route, the entry or `other` over its budget, a route with no
 * line, a line for no route, a route whose page module no chunk holds and a route whose id is
 * `entry` or `other`, after it has printed every line it counted, without `--init`, and every
 * error, and, after a count over or without its budget, how to set its line; a route table with
 * no route or a manifest with no HTML entry chunk is UNKNOWN. `--init` prints the JSON of every
 * line at its count plus 20,000 bytes and writes nothing.
 */
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, resolve, sep } from "node:path";
import { gzipSync } from "node:zlib";
import { ROUTES, type RouteEntry } from "../src/route-data";
import {
  closure,
  type ManifestChunk,
  mapSources,
  readManifest,
  repoPath,
  routePageChunks,
  WEB_DIR,
} from "./route-chunks";

const ENTRY = "entry";
const OTHER = "other";
const HEADROOM_BYTES = 20_000;
const BUDGETS_PATH = join(WEB_DIR, "route-budgets.json");

export interface Counts {
  readonly routes: ReadonlyMap<string, number>;
  readonly entry: number;
  readonly other: number;
}

const lineCounts = (counts: Counts): (readonly [string, number])[] => [
  ...counts.routes,
  [ENTRY, counts.entry],
  [OTHER, counts.other],
];

/**
 * The counts of `routes`, of the entry and of the other files, with the keys of the entry's static
 * closure, where `modulesOf(key)` gives the modules the chunk at `key` holds and `bytesOf(key)` its
 * raw bytes, and `written` gives each JavaScript file the build wrote, by its path below the build
 * directory, with its bytes; or no counts where nothing could be counted. A route that gets no
 * count has a break.
 */
export function routeCounts(
  manifest: ReadonlyMap<string, ManifestChunk>,
  routes: readonly RouteEntry[],
  modulesOf: (key: string) => readonly string[],
  bytesOf: (key: string) => number,
  written: ReadonlyMap<string, number>
): { counts: Counts | undefined; entryKeys: string[]; breaks: string[] } {
  if (routes.length === 0) {
    return {
      counts: undefined,
      entryKeys: [],
      breaks: ["UNKNOWN: the route table holds no route, so nothing was counted"],
    };
  }
  const { staticKeys, pages } = routePageChunks(manifest, routes, modulesOf);
  if (staticKeys.length === 0) {
    return {
      counts: undefined,
      entryKeys: [],
      breaks: ["UNKNOWN: the manifest names no HTML entry chunk, so nothing was counted"],
    };
  }
  const sum = (keys: string[]) => keys.reduce((total, key) => total + bytesOf(key), 0);
  const loaded = new Set(staticKeys);
  const lined = new Set(staticKeys);
  const counted = new Map<string, number>();
  const breaks: string[] = [];
  for (const { id, module } of routes) {
    const page = pages.get(id);
    if (id === ENTRY || id === OTHER) {
      breaks.push(`route ${id}: the id names a line of its own, so the route has no line`);
    } else if (page === undefined) {
      breaks.push(
        `route ${id}: no chunk that the HTML entry chunk reaches holds src/${module} by its source map`
      );
    } else {
      const keys = closure(manifest, [page], (entry) => entry.imports, loaded);
      for (const key of keys) lined.add(key);
      counted.set(id, sum(keys));
    }
  }
  const linedFiles = new Set([...lined].map((key) => manifest.get(key)?.file));
  let other = 0;
  for (const [file, bytes] of written) if (!linedFiles.has(file)) other += bytes;
  return {
    counts: { routes: counted, entry: sum(staticKeys), other },
    entryKeys: staticKeys,
    breaks,
  };
}

/** One line for each counted route, in its order, for the entry and for the other chunks, a
 *  break for each count over or without its budget and for each budget whose id is no route of
 *  `routeIds` and no line of its own, and whether a count is over or without its budget. */
export function budgetBreaks(
  routeIds: readonly string[],
  counts: Counts,
  budgets: Readonly<Record<string, number>>
): { lines: string[]; breaks: string[]; unbudgeted: boolean } {
  const lines: string[] = [];
  const breaks: string[] = [];
  let unbudgeted = false;
  for (const [id, bytes] of lineCounts(counts)) {
    const budget = Object.hasOwn(budgets, id) ? budgets[id] : undefined;
    lines.push(`route=${id} bytes=${bytes} budget=${budget ?? "none"}`);
    if (budget === undefined) {
      breaks.push(`route ${id} has no budget in web/route-budgets.json`);
      unbudgeted = true;
    } else if (bytes > budget) {
      breaks.push(`route ${id} is over its budget: ${bytes} bytes, budget ${budget}`);
      unbudgeted = true;
    }
  }
  for (const id of Object.keys(budgets)) {
    if (id !== ENTRY && id !== OTHER && !routeIds.includes(id)) {
      breaks.push(
        `web/route-budgets.json holds a budget for ${id}, which no route of ROUTES holds`
      );
    }
  }
  return { lines, breaks, unbudgeted };
}

/** What the command prints after a count over or without its budget. */
export const RAISE_ADVICE =
  "a new or grown route sets its line in web/route-budgets.json to its count plus 20,000 bytes, " +
  "which the diff shows a reviewer; `bun web/scripts/bundle-budget.ts dist --init` prints every count so";

export function initialBudgets(counts: Counts): Record<string, number> {
  return Object.fromEntries(lineCounts(counts).map(([id, bytes]) => [id, bytes + HEADROOM_BYTES]));
}

function readBudgets(): Record<string, number> {
  const text = readFileSync(BUDGETS_PATH, "utf8");
  let budgets: unknown;
  try {
    budgets = JSON.parse(text);
  } catch (error) {
    throw new Error(
      `${BUDGETS_PATH} is not JSON: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  if (typeof budgets !== "object" || budgets === null || Array.isArray(budgets)) {
    throw new Error(`${BUDGETS_PATH} is not an object of budgets by route id`);
  }
  for (const [id, budget] of Object.entries(budgets)) {
    if (!Number.isSafeInteger(budget) || budget < 0) {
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
  const written = new Map(
    readdirSync(join(outDir, "assets"), { recursive: true, encoding: "utf8" })
      .filter((name) => name.endsWith(".js"))
      .map((name) => {
        const file = `assets/${name.split(sep).join("/")}`;
        return [file, statSync(join(outDir, file)).size] as const;
      })
  );
  const { counts, entryKeys, breaks } = routeCounts(
    manifest,
    ROUTES,
    (key) => mapSources(outDir, fileOf(key)).map(repoPath),
    (key) => statSync(join(outDir, fileOf(key))).size,
    written
  );
  if (counts !== undefined && init && breaks.length === 0) {
    console.log(JSON.stringify(initialBudgets(counts), null, 2));
    return 0;
  }
  if (counts !== undefined && !init) {
    const result = budgetBreaks(
      ROUTES.map(({ id }) => id),
      counts,
      readBudgets()
    );
    for (const line of result.lines) console.log(line);
    const gzipped = entryKeys.reduce(
      (total, key) =>
        total + gzipSync(readFileSync(join(outDir, fileOf(key))), { level: 9 }).length,
      0
    );
    console.log(`entry gzip-9 bytes=${gzipped}`);
    breaks.push(...result.breaks);
    if (result.unbudgeted) breaks.push(RAISE_ADVICE);
  }
  for (const line of breaks) console.error(`bundle-budget: ${line}`);
  return breaks.length === 0 ? 0 : 1;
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
