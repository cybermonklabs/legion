import { readFileSync, statSync } from "node:fs";
import { join, resolve } from "node:path";
import { gzipSync } from "node:zlib";
import { ROUTES, type RouteEntry } from "../src/route-data";
import {
  type ManifestChunk,
  mapSources,
  readManifest,
  repoPath,
  routeClosures,
  routePageChunks,
  WEB_DIR,
  writtenScripts,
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
  const closures = routeClosures(manifest, staticKeys, pages);
  const lined = new Set(staticKeys);
  const counted = new Map<string, number>();
  const breaks: string[] = [];
  for (const { id, module } of routes) {
    const keys = closures.get(id);
    if (id === ENTRY || id === OTHER) {
      breaks.push(`route ${id}: the id names a line of its own, so the route has no line`);
    } else if (keys === undefined) {
      breaks.push(
        `route ${id}: no chunk that the HTML entry chunk reaches holds src/${module} by its source map`
      );
    } else {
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

function entryReport(outDir: string, files: readonly string[]): void {
  const digits = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
  const totals = new Map<string, number>();
  for (const file of files) {
    const text = readFileSync(join(outDir, file), "utf8").split("\n");
    const map = JSON.parse(readFileSync(join(outDir, "source-maps", `${file.split("/").pop()}.map`), "utf8"));
    let source = 0;
    const lines = (map.mappings as string).split(";");
    for (const [at, line] of text.entries()) {
      let column = 0;
      let held: string | undefined;
      let from = 0;
      const close = (to: number) => {
        const name = held ?? "(none)";
        totals.set(name, (totals.get(name) ?? 0) + Buffer.byteLength(line.slice(from, to)));
        from = to;
      };
      for (const segment of (lines[at] ?? "").split(",")) {
        if (segment === "") continue;
        const values: number[] = [];
        let shift = 0;
        let value = 0;
        for (const digit of segment) {
          const bits = digits.indexOf(digit);
          value += (bits & 31) << shift;
          shift += 5;
          if ((bits & 32) === 0) {
            values.push(value & 1 ? -(value >> 1) : value >> 1);
            value = 0;
            shift = 0;
          }
        }
        column += values[0] ?? 0;
        close(column);
        if (values.length > 1) {
          source += values[1] ?? 0;
          held = map.sources[source];
        } else held = undefined;
      }
      close(line.length);
    }
  }
  for (const [name, bytes] of [...totals].sort((a, b) => b[1] - a[1])) {
    if (bytes > 0) console.log(`ENTRY ${bytes} ${name.replace(/^(\.\.\/)+/, "")}`);
  }
}

function main(outDir: string, init: boolean): number {
  const manifest = readManifest(outDir);
  const fileOf = (key: string) => {
    const entry = manifest.get(key);
    if (entry === undefined) throw new Error(`the manifest holds no ${key}`);
    return entry.file;
  };
  const written = writtenScripts(outDir);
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
    entryReport(outDir, entryKeys.map(fileOf));
    breaks.push("the report is printed");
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
