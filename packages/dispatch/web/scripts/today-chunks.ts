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
const TREE_SRCS: readonly string[] = [
  "src/features/conversation-tree/ConversationTreeTab.tsx",
  "src/features/conversation-tree/TreeViewTab.tsx",
];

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

const NOT_AT_ENTRY: readonly string[] = [
  "packages/dispatch/web/src/features/inbox/AskCard.tsx",
  "packages/dispatch/web/src/features/refs/MarkdownTableFrame.tsx",
];

const DIALOG_PARTS_SRC = "src/features/shell/dialog-parts.ts";
const IN_DIALOG_PARTS: readonly string[] = [
  "packages/dispatch/web/src/features/issue/CreateIssueDialog.tsx",
  "packages/dispatch/web/src/features/search/SearchPalette.tsx",
  "packages/dispatch/web/src/features/shell/ShortcutHelp.tsx",
];

const MODULES_OPTION = "--modules";

const LISTS_MODULES = import.meta.main && process.argv[2] === MODULES_OPTION;

interface Chunk {
  key: string;
  file: string;
  src: string | null;
  bytes: number;
  issuePageModules: string[];
  modules: string[];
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
  for (const source of mapSources(outDir, entry.file)) {
    modules.push(repoPath(source));
    const at = source.lastIndexOf(ISSUE_PAGE_DIR);
    if (at !== -1) issuePageModules.push(source.slice(at + ISSUE_PAGE_DIR.length));
  }
  return {
    key,
    file: entry.file,
    src: entry.src,
    bytes: statSync(join(outDir, entry.file)).size,
    issuePageModules,
    modules,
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
    breaks.push("rule (4): the route list holds no route, so the rule reads nothing");
  }

  const entries = htmlEntryKeys(manifest);
  if (entries.length === 0) {
    breaks.push("rule (4): the manifest names no HTML entry chunk, so the rule reads no route");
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
          `rule (4): route ${id} is lazy, but ${src} is in ${file}, which the HTML entry chunk imports statically, so the first load downloads its page`
        );
      } else if (file === undefined) {
        breaks.push(
          `rule (4): route ${id} is lazy, but ${src} is in the source map of no chunk the HTML entry chunk reaches`
        );
      }
    } else {
      if (dynamicEntryKey(manifest, src) !== null) {
        breaks.push(
          `rule (4): route ${id} is eager, but ${src} is a dynamic entry of the manifest, so its page is a chunk of its own`
        );
      }
      if (!isStatic) {
        breaks.push(
          `rule (4): route ${id} is eager, but ${src} is in the source map of no chunk the HTML entry chunk imports statically, itself included`
        );
      }
    }
    if (file !== undefined && breaks.length === broke) {
      lines.push(`rule (4): route ${id} ${load} ${src} in ${file}`);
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
  const trees: string[] = [];
  for (const src of TREE_SRCS) {
    const key = dynamicEntryKey(manifest, src);
    if (key === null) breaks.push(`no dynamic entry chunk has the src ${src}`);
    else trees.push(key);
  }

  const lazyPages = new Set([newPage, dashboard, ...trees].filter((key) => key !== null));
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
  const treeSet = closure(manifest, trees, (entry) => entry.imports, new Set()).map(chunkOf);

  printSet("(1) Today's pages", today);
  printSet("(2) The Dashboard chunk", dashboardSet);
  printSet("(3) The conversation tree's chunks", treeSet);

  const atEntry = closure(manifest, htmlEntryKeys(manifest), (entry) => entry.imports, new Set());
  if (atEntry.length === 0) breaks.push("the manifest names no HTML entry chunk to read");
  for (const chunk of atEntry.map(chunkOf)) {
    for (const module of chunk.modules.filter((source) => NOT_AT_ENTRY.includes(source))) {
      breaks.push(`${module} is in ${chunkName(chunk)}, which the first load downloads`);
    }
  }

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
    ["a chunk of the conversation tree's set (3)", treeSet],
  ] as const) {
    for (const chunk of chunks) {
      for (const module of chunk.issuePageModules) {
        if (module.startsWith(THREADS_DIR)) {
          breaks.push(`features/issue-page/${module} is in ${chunkName(chunk)}, ${set}`);
        }
      }
    }
  }

  const dialogs = manifest.has(DIALOG_PARTS_SRC) ? chunkOf(DIALOG_PARTS_SRC).modules : [];
  for (const module of IN_DIALOG_PARTS.filter((path) => !dialogs.includes(path))) {
    breaks.push(
      `${module} is not in the chunk of ${DIALOG_PARTS_SRC}, which loads after the first draw`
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
