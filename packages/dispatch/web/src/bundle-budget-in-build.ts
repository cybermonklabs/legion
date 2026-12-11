/** Counts each route's raw JavaScript beyond index.html's static closure in web/dist. */
import { existsSync, statSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import {
  closure,
  type ManifestChunk,
  mapSources,
  moduleChunkKeys,
  readJson,
  readManifest,
} from "./build-manifest-in-build";
import { ROUTES, type RouteEntry } from "./route-data";

const WEB_DIR = resolve(import.meta.dir, "..");
const REPO_DIR = resolve(WEB_DIR, "..", "..", "..");

export interface BundleBudgetReport {
  /** Measured routes, in the order of the route list. */
  lines: string[];
  /** Refusals, printed after the measured routes. */
  diagnostics: string[];
  exitCode: 0 | 1 | 2;
}

/** An absent file means no route has a budget yet, so the first run still measures every route. */
function readBudgets(path: string): Map<string, number> {
  if (!existsSync(path)) return new Map();
  const value = readJson(path);
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new Error(`${path} is not a map of route ids to byte budgets`);
  }
  const budgets = new Map<string, number>();
  for (const [id, budget] of Object.entries(value)) {
    if (typeof budget !== "number" || !Number.isSafeInteger(budget) || budget < 0) {
      throw new Error(`${path}: route ${id} has no non-negative integer byte budget`);
    }
    budgets.set(id, budget);
  }
  return budgets;
}

/**
 * Measures a build using its manifest, hidden source maps and raw chunk files. Lazy routes count
 * their page's static closure, excluding index.html and its static imports; eager routes count
 * zero. The shared source-map lookup reads only chunks index.html reaches, including dynamic
 * imports. Missing or malformed build files throw, rather than reporting a made-up count.
 */
export function bundleBudgetReport(
  distDir: string,
  routes: readonly RouteEntry[],
  budgetsFile: string
): BundleBudgetReport {
  if (routes.length === 0) {
    return {
      lines: [],
      diagnostics: ["bundle-budget: UNKNOWN the route list holds no routes"],
      exitCode: 2,
    };
  }
  const manifest = readManifest(distDir);
  if (!manifest.has("index.html")) {
    return {
      lines: [],
      diagnostics: ["bundle-budget: UNKNOWN the manifest holds no index.html chunk"],
      exitCode: 2,
    };
  }

  const budgets = readBudgets(budgetsFile);
  const entryKeys = new Set(closure(manifest, ["index.html"], (chunk) => chunk.imports, new Set()));
  // closure checks every reached key, so each key handed to this callback has a manifest entry.
  const moduleKeys = moduleChunkKeys(manifest, (key) =>
    mapSources(distDir, (manifest.get(key) as ManifestChunk).file).map((source) =>
      relative(REPO_DIR, source).replaceAll("\\", "/")
    )
  );
  const chunkBytes = new Map<string, number>();
  const lines: string[] = [];
  const diagnostics: string[] = [];
  for (const { id, paths, module, load } of routes) {
    const budget = budgets.get(id);
    if (budget === undefined) diagnostics.push(`bundle-budget: route ${id} has no budget`);

    let bytes = 0;
    if (load === "lazy") {
      const pageKey = moduleKeys.get(module);
      if (pageKey === undefined) {
        diagnostics.push(
          `bundle-budget: route ${id}: module ${module} is missing from every source map reachable from index.html`
        );
        continue;
      }
      for (const key of closure(manifest, [pageKey], (chunk) => chunk.imports, entryKeys)) {
        let size = chunkBytes.get(key);
        if (size === undefined) {
          size = statSync(join(distDir, (manifest.get(key) as ManifestChunk).file)).size;
          chunkBytes.set(key, size);
        }
        bytes += size;
      }
    }

    const prefix = `bundle-budget ${id} ${paths.join(",")} ${bytes} of`;
    if (budget === undefined) {
      lines.push(`${prefix} none`);
    } else {
      const over = bytes > budget;
      lines.push(`${prefix} ${budget} ${over ? "over" : "ok"}`);
      if (over) {
        diagnostics.push(
          `bundle-budget: route ${id} is ${bytes} bytes, over its ${budget}-byte budget`
        );
      }
    }
  }

  const routeIds = new Set(routes.map((route) => route.id));
  for (const id of budgets.keys()) {
    if (!routeIds.has(id)) diagnostics.push(`bundle-budget: budget id ${id} has no route`);
  }
  return { lines, diagnostics, exitCode: diagnostics.length === 0 ? 0 : 1 };
}

function main(): void {
  try {
    const report = bundleBudgetReport(
      join(WEB_DIR, "dist"),
      ROUTES,
      join(WEB_DIR, "route-budgets.json")
    );
    for (const line of report.lines) console.log(line);
    for (const diagnostic of report.diagnostics) console.error(diagnostic);
    process.exitCode = report.exitCode;
  } catch (error) {
    console.error(`bundle-budget: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 1;
  }
}

if (import.meta.main) {
  main();
}
