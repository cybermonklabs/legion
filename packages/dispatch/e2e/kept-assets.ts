/**
 * One worker-wide cache of the scripts a helper rewrites on their way to a page: `countParses`
 * (`parse-counting.ts`) counts the markdown parses in them, and the task-form rows'
 * `keepMarkdownHandle` (`task-form/browser.ts`) captures the editor that `setMarkdown` runs on.
 *
 * Each such helper routes every JavaScript request of a page or a context, fetches the script from
 * the server, rewrites it and fulfils the route with the rewrite. Routing turns the browser's HTTP
 * cache off in what it routes, so each new page fetches its whole module graph once more: over
 * 1,300 files for a walk of fifteen pages, and about 24 for each task-form load. Each was a fetch
 * from the server, a decode, a pass of the rewrite and a copy of the body in the trace, all on the
 * worker's one thread and on the path of a page's load.
 *
 * Vite names each file under `/assets/` by its bytes, and the server never serves other bytes under
 * that name (`assetRoots` in `routes/router.go`), so the rewrite of such a file is the same each
 * time it is asked for. `keptRewrites` keeps it, by the file's full address: two stacks on two
 * origins keep two entries.
 */
import type { Route } from "@playwright/test";

/** A script as a rewrite serves it, with the count of call sites its rewrite answered: a number,
 *  or a count by kind for a rewrite that counts several kinds of call (`parse-counting.ts`). */
export interface RewrittenAsset<Sites = number> {
  /** What `route.fulfill` answers the page with: the rewritten body, and the server's status and
   *  headers, less the two that described the encoded body the server sent. */
  readonly answer: {
    readonly body: string;
    readonly headers: Record<string, string>;
    readonly status: number;
  };
  /** How many call sites the rewrite replaced in it, which every serve of it adds. */
  readonly sites: Sites;
}

/** A rewrite of one script's source, and how many call sites it replaced. */
export type Rewrite<Sites = number> = (source: string) => {
  readonly code: string;
  readonly sites: Sites;
};

/** A fetched and rewritten script, and whether it may be served for its address again. */
interface Fetched<Sites> {
  readonly asset: RewrittenAsset<Sites>;
  readonly keep: boolean;
}

/** Fetches what `route` asks for from the server, and rewrites it with `rewrite`. Only a 200 that
 *  answers the requested address itself is the file: a refusal is no file, and a redirect answers
 *  for another address. */
async function fetchRewritten<Sites>(
  route: Route,
  rewrite: Rewrite<Sites>
): Promise<Fetched<Sites>> {
  const response = await route.fetch();
  try {
    const { code, sites } = rewrite(await response.text());
    const headers = { ...response.headers() };
    // The body is the decoded one, so what the response said about its encoding and its length
    // no longer holds.
    delete headers["content-encoding"];
    delete headers["content-length"];
    const status = response.status();
    return {
      asset: { answer: { body: code, headers, status }, sites },
      keep: status === 200 && response.url() === route.request().url(),
    };
  } finally {
    // The request context keeps each body it fetched until the context closes, and this one has
    // been read into the rewrite.
    await response.dispose();
  }
}

/**
 * Serves each script a route asks for, rewritten by `rewrite`: a GET of an `/assets/` file is
 * fetched once in the worker and kept for every later route that asks for it, the fetch still in
 * flight included, since two pages can ask for one file before either has it. Anything else is
 * fetched for its own route. A fetch that fails, a refusal and a redirect are not kept: the next
 * request for that file fetches it again.
 *
 * A kept fetch goes through the route that asked first, and fails where that route's page or
 * context closes before the answer; each route that took it then fetches the file for itself,
 * unkept, rather than fail with the page that closed.
 */
export function keptRewrites<Sites = number>(
  rewrite: Rewrite<Sites>
): (route: Route) => Promise<RewrittenAsset<Sites>> {
  const kept = new Map<string, Promise<Fetched<Sites>>>();
  return async (route) => {
    const request = route.request();
    const url = request.url();
    if (request.method() !== "GET" || !new URL(url).pathname.startsWith("/assets/")) {
      return (await fetchRewritten(route, rewrite)).asset;
    }
    const earlier = kept.get(url);
    if (earlier !== undefined) {
      return (await earlier.catch(() => fetchRewritten(route, rewrite))).asset;
    }
    const fetched = fetchRewritten(route, rewrite);
    kept.set(url, fetched);
    const forget = () => {
      if (kept.get(url) === fetched) kept.delete(url);
    };
    void fetched.then((served) => {
      if (!served.keep) forget();
    }, forget);
    return (await fetched).asset;
  };
}
