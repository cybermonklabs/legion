import type { BrowserContext, Page } from "@playwright/test";

import { keptRewrites } from "./kept-assets";

export interface ParseCounts {
  readonly display: number;
  readonly editor: number;
  readonly workerRequests: number;
}

interface PageCounts {
  display: number;
  editor: number;
  workerRequests: number;
}

declare global {
  interface Window {
    __dispatchParseCounts?: PageCounts;
  }
}

const prelude =
  "globalThis.__dispatchParseCounts ??= { display: 0, editor: 0, workerRequests: 0 };" +
  "globalThis.__dispatchCountParse ??= (kind) => {" +
  "globalThis.__dispatchParseCounts[kind] += 1;" +
  'return kind === "editor" ? "setMarkdown" : "parseMarkdown";' +
  "};";

function counted(source: string): { code: string; sites: number } {
  let sites = 0;
  const code = source.replace(/\.(parseMarkdown|setMarkdown)\(/g, (_match, name: string) => {
    sites += 1;
    const kind = name === "setMarkdown" ? "editor" : "display";
    return `[globalThis.__dispatchCountParse("${kind}")](`;
  });
  return { code: sites === 0 ? source : `${prelude}\n${code}`, sites };
}

const rewrittenCallSites = new WeakMap<BrowserContext, number>();

const countedAsset = keptRewrites(counted);

export async function countParses(context: BrowserContext): Promise<void> {
  await context.addInitScript(() => {
    window.__dispatchParseCounts ??= { display: 0, editor: 0, workerRequests: 0 };
    const counts = window.__dispatchParseCounts;
    const built = window.Worker;
    const parseWorkers = new WeakSet<Worker>();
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
  await context.route(/\.js(\?|$)/, async (route) => {
    const asset = await countedAsset(route);
    rewrittenCallSites.set(context, (rewrittenCallSites.get(context) ?? 0) + asset.sites);
    await route.fulfill(asset.answer);
  });
}

export function rewrittenParseCallSites(context: BrowserContext): number {
  return rewrittenCallSites.get(context) ?? 0;
}

export function readParseCounts(page: Page): Promise<ParseCounts> {
  return page.evaluate(
    () => window.__dispatchParseCounts ?? { display: 0, editor: 0, workerRequests: 0 }
  );
}
