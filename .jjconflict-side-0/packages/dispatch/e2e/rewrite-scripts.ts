import type { BrowserContext } from "@playwright/test";

/**
 * Serves each JavaScript asset the pages of `context` ask for from now on as `rewrite` returns its
 * text, passing it the asset's URL, and returns how many sites `rewrite` has replaced so far. The
 * server serves a Vite build, so no hook of this suite is inside it: a row that needs one rewrites
 * the build's scripts as they are served (`context.route`). Install it before the first page
 * opens: the browser serves an asset already in its cache unrewritten.
 */
export async function rewriteScripts(
  context: BrowserContext,
  rewrite: (source: string, url: string) => { code: string; rewritten: number }
): Promise<() => number> {
  let rewritten = 0;
  await context.route(/\.js(\?|$)/, async (route) => {
    const response = await route.fetch();
    const served = rewrite(await response.text(), route.request().url());
    const headers = { ...response.headers() };
    // The body is the decoded one, so what the response said about its encoding and its length
    // no longer holds.
    delete headers["content-encoding"];
    delete headers["content-length"];
    rewritten += served.rewritten;
    await route.fulfill({ body: served.code, headers, status: response.status() });
  });
  return () => rewritten;
}
