/**
 * Counts the markdown parses a built page makes, in either of the browser's two engines and in
 * the stored-text reader, and records the scripts each page asks for.
 *
 * How the counter reaches the built page: the dashboard the server serves is a Vite build, so no
 * hook of this suite is inside it. This rewrites every JavaScript asset the browser asks for as
 * it is served (`context.route`), an `/assets/` file once for the whole worker (`keptRewrites`),
 * turning each call of a reader into the same call through a counting property name:
 *
 *   engine.parseMarkdown(markdown, softBreaks)  ->  engine[count("display")](markdown, softBreaks)
 *   editor.setMarkdown(markdown)                ->  editor[count("editor")](markdown)
 *   reader.storedReading(markdown)              ->  reader[count("stored")](markdown)
 *
 * A computed member call keeps its receiver, so each reader runs exactly as it does unrewritten,
 * and `count` returns the property name it was asked to count. `parseMarkdown` is the one entry
 * of the read-only engine every display surface parses through
 * (`features/refs/markdown-engine.ts`), and `setMarkdown` is the one entry of the editing
 * engine's markdown import (`createProofEditor`'s handle, which builds a `ParserState` of its
 * own): between them they are every markdown parse a browser engine makes on a page that only
 * reads. `storedReading` is the one entry of the stored-text reader
 * (`features/decision-card/stored-reading.ts`), which the reading module
 * (`features/refs/display-reading.ts`) loads through a dynamic import for a words-only view whose
 * answer carries no tree, and calls as a property of the loaded module, so the call keeps its
 * receiver in the build. The Milkdown node specs' own `parseMarkdown:` fields, a method declared
 * as `setMarkdown(...) {`, and the reader chunk's `export { ... as storedReading }` are
 * declarations, never calls through a receiver, so the rewrite leaves them alone.
 *
 * The parse worker runs the read-only engine in a thread of its own, whose `globalThis` is not
 * the page's, and a body the page posts to it is one parse there. So the counter wraps the
 * `postMessage` of every worker built from the parse worker's own bundle: zero bodies posted is
 * zero parses in the worker, whether or not that bundle was rewritten too.
 *
 * `rewrittenParseCallSites` is how many call sites of the two engines the rewrite replaced in
 * what a context's pages were served, a kept file's on each serve of it, and
 * `rewrittenStoredReaderCallSites` how many of the stored-text reader: a build that renames them
 * leaves each at zero, so a row that asserts it is above zero cannot pass vacuously.
 *
 * Every `/assets/<file>.js` request each page makes is recorded too (`readScriptRequests`): the
 * route `countParses` installs (`context.route`) turns the browser's HTTP cache off for the
 * context, so each page asks for every script it runs, a chunk another page of the context loaded
 * first included, even where the worker serves that chunk's rewrite from what it kept. A page
 * that asked for `stored-reading-<hash>.js`, the file Rollup names the dynamically imported
 * reader's chunk, loaded the stored-text reader (`storedReaderRequests`).
 */
import type { BrowserContext, Page } from "@playwright/test";

import { keptRewrites } from "./kept-assets";

/** The parses one page made, by the reader that made them. */
export interface ParseCounts {
  /** Calls of the read-only engine's `parseMarkdown` on the page's own thread. */
  readonly display: number;
  /** Calls of the editing engine's `setMarkdown`, its markdown import. */
  readonly editor: number;
  /** Calls of the stored-text reader's `storedReading`, each one stored text read on the page's
   *  own thread. */
  readonly stored: number;
  /** Bodies the page posted to the parse worker, one parse of its engine apiece. */
  readonly workerRequests: number;
}

/** What the prelude keeps on the page, which `readParseCounts` reads back. */
type PageCounts = { -readonly [Kind in keyof ParseCounts]: ParseCounts[Kind] };

declare global {
  interface Window {
    __dispatchParseCounts?: PageCounts;
  }
}

/** The kind each reader's calls count as, by the property name the rewrite finds. */
const readerKinds = {
  parseMarkdown: "display",
  setMarkdown: "editor",
  storedReading: "stored",
} as const;

type ReaderKind = (typeof readerKinds)[keyof typeof readerKinds];

/** How many call sites of each reader one rewrite replaced, by kind. */
export type RewrittenCallSites = Readonly<Record<ReaderKind, number>>;

/** The property name each kind's calls go through: `readerKinds` read from kind to reader, which
 *  is what the page's `count` answers. */
const readerOfKind = Object.fromEntries(
  Object.entries(readerKinds).map(([reader, kind]) => [kind, reader] as const)
);

/** The prelude every rewritten asset carries, so the first one to run defines the counter for the
 *  page and for the parse worker alike. */
const prelude =
  "globalThis.__dispatchParseCounts ??= { display: 0, editor: 0, stored: 0, workerRequests: 0 };" +
  "globalThis.__dispatchCountParse ??= (kind) => {" +
  "globalThis.__dispatchParseCounts[kind] += 1;" +
  `return ${JSON.stringify(readerOfKind)}[kind];` +
  "};";

/** `source` with every reader's call site counted, and how many of each kind were rewritten. */
export function counted(source: string): { code: string; sites: RewrittenCallSites } {
  const sites = { display: 0, editor: 0, stored: 0 };
  const code = source.replace(
    /\.(parseMarkdown|setMarkdown|storedReading)\(/g,
    (_match, name: keyof typeof readerKinds) => {
      const kind = readerKinds[name];
      sites[kind] += 1;
      return `[globalThis.__dispatchCountParse("${kind}")](`;
    }
  );
  const total = sites.display + sites.editor + sites.stored;
  return { code: total === 0 ? source : `${prelude}\n${code}`, sites };
}

/** How many call sites of each kind the rewrite replaced in the assets each context was served. */
const rewrittenCallSites = new WeakMap<BrowserContext, Record<ReaderKind, number>>();

/** Each script a context's pages ask for, counted: an `/assets/` file once for the whole worker
 *  and every context that asks for it after the first (`keptRewrites`). */
const countedAsset = keptRewrites(counted);

/** The `/assets/<file>.js` paths each page of a counted context asked for, in the order asked. */
const scriptRequests = new WeakMap<Page, string[]>();

/** The file Rollup names the stored-text reader's chunk: the module's name and the chunk's hash. */
const storedReaderChunk = /^\/assets\/stored-reading-[\w-]+\.js$/;

/**
 * Counts every markdown parse the pages of `context` make, and records every script each of them
 * asks for, from now on. Install it before the first page is opened: an asset already in the
 * browser's cache is served unrewritten.
 */
export async function countParses(context: BrowserContext): Promise<void> {
  context.on("request", (request) => {
    const { pathname } = new URL(request.url());
    // A service worker's request belongs to no page, and neither does a navigation issued before
    // its frame exists; neither is a script a page ran.
    if (!/^\/assets\/[^/]+\.js$/.test(pathname) || request.serviceWorker() !== null) return;
    let page: Page;
    try {
      page = request.frame().page();
    } catch {
      return;
    }
    const asked = scriptRequests.get(page) ?? [];
    asked.push(pathname);
    scriptRequests.set(page, asked);
  });
  // The counters exist before the first module of the page runs, so a page that parsed nothing
  // reads zero rather than undefined, and the parse worker is wrapped from its construction on.
  await context.addInitScript(() => {
    window.__dispatchParseCounts ??= { display: 0, editor: 0, stored: 0, workerRequests: 0 };
    const counts = window.__dispatchParseCounts;
    const built = window.Worker;
    const parseWorkers = new WeakSet<Worker>();
    // The DOM's `postMessage` is overloaded; this one signature stands for both its forms, and
    // the wrapper passes on exactly what it was given.
    const post = built.prototype.postMessage as (
      this: Worker,
      message: unknown,
      transfer?: unknown
    ) => void;
    built.prototype.postMessage = function postMessageCounted(
      this: Worker,
      message: unknown,
      transfer?: unknown
    ): void {
      if (parseWorkers.has(this)) counts.workerRequests += 1;
      post.call(this, message, transfer);
    } as Worker["postMessage"];
    window.Worker = class CountedWorker extends built {
      constructor(script: string | URL, options?: WorkerOptions) {
        super(script, options);
        if (/markdown-parse\.worker/.test(String(script))) parseWorkers.add(this);
      }
    };
  });
  const sites = { display: 0, editor: 0, stored: 0 };
  rewrittenCallSites.set(context, sites);
  await context.route(/\.js(\?|$)/, async (route) => {
    const asset = await countedAsset(route);
    // Every serve adds its file's call sites, the kept ones too: the count is of what this
    // context's pages were served, whichever context's page fetched it first.
    sites.display += asset.sites.display;
    sites.editor += asset.sites.editor;
    sites.stored += asset.sites.stored;
    await route.fulfill(asset.answer);
  });
}

/** How many call sites of the two engines' parses (`parseMarkdown`, `setMarkdown`) `countParses`
 *  has rewritten for `context` so far. */
export function rewrittenParseCallSites(context: BrowserContext): number {
  const sites = rewrittenCallSites.get(context);
  return sites === undefined ? 0 : sites.display + sites.editor;
}

/** How many call sites of the stored-text reader (`storedReading`) `countParses` has rewritten for
 *  `context` so far. */
export function rewrittenStoredReaderCallSites(context: BrowserContext): number {
  return rewrittenCallSites.get(context)?.stored ?? 0;
}

/** The parses `page` has made since it was opened. */
export function readParseCounts(page: Page): Promise<ParseCounts> {
  return page.evaluate(
    () => window.__dispatchParseCounts ?? { display: 0, editor: 0, stored: 0, workerRequests: 0 }
  );
}

/** Every `/assets/<file>.js` path `page` asked for since `countParses` was installed on its
 *  context, in the order asked, a script asked for twice listed twice. */
export function readScriptRequests(page: Page): readonly string[] {
  return [...(scriptRequests.get(page) ?? [])];
}

/** How many times `page` asked for the stored-text reader's chunk, `stored-reading-<hash>.js`. */
export function storedReaderRequests(page: Page): number {
  return readScriptRequests(page).filter((path) => storedReaderChunk.test(path)).length;
}
