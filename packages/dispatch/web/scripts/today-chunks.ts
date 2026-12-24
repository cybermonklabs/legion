import { statSync } from "node:fs";
import { join, resolve } from "node:path";
import { ROUTES, type RouteEntry } from "../src/route-data";
import {
  allImports,
  closure,
  htmlEntryKeys,
  type ManifestChunk,
  mapSources,
  readManifest,
  repoPath,
  routePageChunks,
  WEB_DIR,
} from "./route-chunks";

const NEW_PAGE_SRC = "src/features/issue-page/IssueOutlinePage.tsx";
const DASHBOARD_SRC = "src/features/dashboard/DashboardTab.tsx";
const THREADS_SRC = "src/features/issue-page/threads/ThreadsView.tsx";
const DELIVERY_SRC = "src/features/delivery/DeliveryPage.tsx";

const ISSUE_PAGE_DIR = "/web/src/features/issue-page/";

const NOT_ON_TODAY: readonly string[] = [
  "page-words.ts",
  "page-structure.ts",
  "RowText.tsx",
  "waiting.ts",
  "decision-review.ts",
  "tree-drafts.ts",
  "issue-tree.ts",
  "useIssueTree.ts",
  "verification-filter/statement-state.ts",
];
const PAGE_WORDS_PART = /^page-words-[^/]+\.ts$/;

const ON_DASHBOARD: readonly string[] = ["page-words.ts", "RowText.tsx"];
const NOT_ON_DASHBOARD: readonly string[] = ["issue-tree.ts", "useIssueTree.ts", "tree-drafts.ts"];

const THREADS_DIR = "threads/";

const ECHARTS_DIRS: readonly string[] = ["/node_modules/echarts/", "/node_modules/zrender/"];
const ECHARTS_MAX_BYTES = 600_000;

const MODULES_OPTION = "--modules";

const LISTS_MODULES = import.meta.main && process.argv[2] === MODULES_OPTION;

interface Chunk {
  key: string;
  file: string;
  src: string | null;
  bytes: number;
  issuePageModules: string[];
  modules: string[];
  holdsECharts: boolean;
}

function dynamicEntryKey(manifest: ReadonlyMap<string, ManifestChunk>, src: string): string | null {
  for (const [key, entry] of manifest) {
    if (entry.src === src && entry.isDynamicEntry) return key;
  }
  return null;
}

function readChunk(outDir: string, manifest: Map<string, ManifestChunk>, key: string): Chunk {
  const entry = manifest.get(key);
  if (entry === undefined) throw new Error(`the manifest holds no ${key}`);
  const issuePageModules: string[] = [];
  const modules: string[] = [];
  let holdsECharts = false;
  for (const source of mapSources(outDir, entry.file)) {
    modules.push(repoPath(source));
    const at = source.lastIndexOf(ISSUE_PAGE_DIR);
    if (at !== -1) issuePageModules.push(source.slice(at + ISSUE_PAGE_DIR.length));
    if (ECHARTS_DIRS.some((dir) => source.includes(dir))) holdsECharts = true;
  }
  return {
    key,
    file: entry.file,
    src: entry.src,
    bytes: statSync(join(outDir, entry.file)).size,
    issuePageModules,
    modules,
    holdsECharts,
  };
}

function chunkName(chunk: Chunk): string {
  return chunk.src === null ? chunk.file : `${chunk.file} (${chunk.src})`;
}

function totalBytes(chunks: Chunk[]): number {
  return chunks.reduce((sum, chunk) => sum + chunk.bytes, 0);
}

function printSet(title: string, chunks: Chunk[]): void {
  console.log(`${title}: ${chunks.length} chunks, ${totalBytes(chunks)} bytes`);
  const width = String(Math.max(0, ...chunks.map((chunk) => chunk.bytes))).length;
  for (const chunk of chunks) {
    console.log(`  ${String(chunk.bytes).padStart(width)}  ${chunkName(chunk)}`);
    if (LISTS_MODULES) {
      for (const module of chunk.modules) console.log(`  ${" ".repeat(width)}    ${module}`);
    }
  }
}

export function routeChunkRule(
  manifest: ReadonlyMap<string, ManifestChunk>,
  routes: readonly RouteEntry[],
  modulesOf: (key: string) => readonly string[]
): { breaks: string[]; lines: string[] } {
  const breaks: string[] = [];
  const lines: string[] = [];
  if (routes.length === 0) {
    breaks.push("rule (5): the route list holds no route, so the rule reads nothing");
  }

  const entries = htmlEntryKeys(manifest);
  if (entries.length === 0) {
    breaks.push("rule (5): the manifest names no HTML entry chunk, so the rule reads no route");
  }
  const { staticKeys, pages } = routePageChunks(manifest, routes, modulesOf);
  const isStaticKey = new Set(staticKeys);

  for (const { id, load, module } of routes) {
    const broke = breaks.length;
    const src = `src/${module}`;
    const page = pages.get(id);
    const file = page === undefined ? undefined : manifest.get(page)?.file;
    const isStatic = page !== undefined && isStaticKey.has(page);
    if (load === "lazy") {
      if (isStatic) {
        breaks.push(
          `rule (5): route ${id} is lazy, but ${src} is in ${file}, which the HTML entry chunk imports statically, so the first load downloads its page`
        );
      } else if (file === undefined) {
        breaks.push(
          `rule (5): route ${id} is lazy, but ${src} is in the source map of no chunk the HTML entry chunk reaches`
        );
      }
    } else {
      if (dynamicEntryKey(manifest, src) !== null) {
        breaks.push(
          `rule (5): route ${id} is eager, but ${src} is a dynamic entry of the manifest, so its page is a chunk of its own`
        );
      }
      if (!isStatic) {
        breaks.push(
          `rule (5): route ${id} is eager, but ${src} is in the source map of no chunk the HTML entry chunk imports statically, itself included`
        );
      }
    }
    if (file !== undefined && breaks.length === broke) {
      lines.push(`rule (5): route ${id} ${load} ${src} in ${file}`);
    }
  }
  return { breaks, lines };
}

function main(outDir: string): number {
  const manifest = readManifest(outDir);
  const breaks: string[] = [];

  const entries = [...manifest].filter(([, entry]) => entry.isEntry).map(([key]) => key);
  if (entries.length === 0) breaks.push("the manifest names no entry chunk");
  const newPage = dynamicEntryKey(manifest, NEW_PAGE_SRC);
  if (newPage === null) breaks.push(`no dynamic entry chunk has the src ${NEW_PAGE_SRC}`);
  const dashboard = dynamicEntryKey(manifest, DASHBOARD_SRC);
  if (dashboard === null) breaks.push(`no dynamic entry chunk has the src ${DASHBOARD_SRC}`);
  const threads = dynamicEntryKey(manifest, THREADS_SRC);
  if (threads === null) breaks.push(`no dynamic entry chunk has the src ${THREADS_SRC}`);
  const delivery = dynamicEntryKey(manifest, DELIVERY_SRC);
  if (delivery === null) {
    breaks.push(`rule (4): no dynamic entry chunk has the src ${DELIVERY_SRC}`);
  }

  const lazyPages = new Set([newPage, dashboard, threads].filter((key) => key !== null));
  const read = new Map<string, Chunk>();
  const chunkOf = (key: string): Chunk => {
    const known = read.get(key);
    if (known !== undefined) return known;
    const chunk = readChunk(outDir, manifest, key);
    read.set(key, chunk);
    return chunk;
  };
  const today = closure(manifest, entries, allImports, lazyPages).map(chunkOf);
  const dashboardSet = (
    dashboard === null ? [] : closure(manifest, [dashboard], (entry) => entry.imports, new Set())
  ).map(chunkOf);

  printSet("(1) Today's pages", today);
  printSet("(2) The Dashboard chunk", dashboardSet);

  for (const chunk of today) {
    for (const module of chunk.issuePageModules) {
      if (NOT_ON_TODAY.includes(module) || PAGE_WORDS_PART.test(module)) {
        breaks.push(
          `features/issue-page/${module} is in ${chunkName(chunk)}, a chunk of today's pages (1)`
        );
      }
    }
  }
  if (dashboard !== null) {
    for (const chunk of dashboardSet) {
      for (const module of chunk.issuePageModules) {
        if (NOT_ON_DASHBOARD.includes(module)) {
          breaks.push(
            `features/issue-page/${module} is in ${chunkName(chunk)}, a chunk of the Dashboard chunk's set (2)`
          );
        }
      }
    }
    const held = new Set(dashboardSet.flatMap((chunk) => chunk.issuePageModules));
    const dashboardChunk = dashboardSet.find((chunk) => chunk.key === dashboard);
    for (const module of ON_DASHBOARD.filter((name) => !held.has(name))) {
      breaks.push(
        `features/issue-page/${module} is in no chunk of the Dashboard chunk's set (2), which starts at ${
          dashboardChunk === undefined ? dashboard : chunkName(dashboardChunk)
        }`
      );
    }
  }

  for (const [set, chunks] of [
    ["a chunk of today's pages (1)", today],
    ["a chunk of the Dashboard chunk's set (2)", dashboardSet],
  ] as const) {
    for (const chunk of chunks) {
      for (const module of chunk.issuePageModules) {
        if (module.startsWith(THREADS_DIR)) {
          breaks.push(`features/issue-page/${module} is in ${chunkName(chunk)}, ${set}`);
        }
      }
    }
  }

  const echartsChunks = [...manifest]
    .filter(([, entry]) => entry.file.endsWith(".js"))
    .map(([key]) => key)
    .sort()
    .map(chunkOf)
    .filter((chunk) => chunk.holdsECharts);
  printSet("(4) The ECharts chunks", echartsChunks);
  if (echartsChunks.length === 0) {
    breaks.push(
      `rule (4): no chunk's source map lists a module below ${ECHARTS_DIRS.join(" or ")}, though the Delivery page draws its timeline with ECharts`
    );
  }
  if (delivery !== null) {
    const deliveryName = chunkName(chunkOf(delivery));
    const outside = closure(manifest, entries, allImports, new Set([delivery]));
    for (const chunk of echartsChunks.filter(({ key }) => outside.includes(key))) {
      const importers = outside
        .filter((key) => {
          const entry = manifest.get(key);
          return entry !== undefined && allImports(entry).includes(chunk.key);
        })
        .map((key) => chunkName(chunkOf(key)));
      breaks.push(
        `rule (4): ${chunkName(chunk)}, ${chunk.bytes} bytes, holds ECharts and ${
          importers.length === 0
            ? "is an entry chunk"
            : `is imported by ${importers.join(", ")}, which the entry chunks reach without entering the Delivery page's chunk, ${deliveryName}`
        }`
      );
    }
  }
  const echartsBytes = totalBytes(echartsChunks);
  if (echartsBytes > ECHARTS_MAX_BYTES) {
    breaks.push(
      `rule (4): the ECharts chunks hold ${echartsBytes} bytes, more than ${ECHARTS_MAX_BYTES}: ${echartsChunks
        .map((chunk) => `${chunkName(chunk)}, ${chunk.bytes} bytes`)
        .join("; ")}`
    );
  }

  const routeRule = routeChunkRule(manifest, ROUTES, (key) => chunkOf(key).modules);
  for (const line of routeRule.lines) console.log(line);
  breaks.push(...routeRule.breaks);

  for (const line of breaks) console.error(`today-chunks: ${line}`);
  return breaks.length === 0 ? 0 : 1;
}

if (import.meta.main) {
  if (LISTS_MODULES) process.argv.splice(2, 1);
  const outDir = process.argv[2];
  if (outDir === undefined) {
    console.error(
      "usage: bun web/scripts/today-chunks.ts <outDir of a --manifest build>\n" +
        "  a relative outDir is below web/, as Vite reads --outDir"
    );
    process.exit(2);
  }
  process.exit(main(resolve(WEB_DIR, outDir)));
}
