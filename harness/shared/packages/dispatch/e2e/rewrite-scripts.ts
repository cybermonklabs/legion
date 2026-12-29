import type { BrowserContext } from "@playwright/test";

export async function rewriteScripts(
  context: BrowserContext,
  rewrite: (source: string, url: string) => { code: string; rewritten: number }
): Promise<() => number> {
  let rewritten = 0;
  await context.route(/\.js(\?|$)/, async (route) => {
    const response = await route.fetch();
    const served = rewrite(await response.text(), route.request().url());
    const headers = { ...response.headers() };
    delete headers["content-encoding"];
    delete headers["content-length"];
    rewritten += served.rewritten;
    await route.fulfill({ body: served.code, headers, status: response.status() });
  });
  return () => rewritten;
}
