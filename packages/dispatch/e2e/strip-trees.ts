import type { BrowserContext, Page } from "@playwright/test";

/** Serves every `/api/v1/` answer of `target` with its display trees taken out, which is what a
 *  pod of the build before this one answers while a deploy rolls: the page then holds each
 *  stored text's markdown alone and parses it itself (`MarkdownBody`'s fallback). The rename
 *  keeps each member rather than deleting it, so an answer's shape is otherwise untouched and
 *  only the name a reader looks for is gone.
 *
 *  The two transport headers go with it: a route that fulfils a decoded body under the
 *  `Content-Encoding` and `Content-Length` of the compressed one it fetched describes a body it
 *  is not sending, and the browser refuses it.
 *
 *  A read can outlive the page that sent it: a walk closes each page once it has read it, while
 *  the page's last reads may still be on their way, and closing the context then takes the
 *  fetched answer away under the route that is still reading it (`Response has been disposed`).
 *  Nobody is left to answer, so a route whose page has closed is aborted, which Playwright takes
 *  quietly for a closed page. Every other failure of the fetch is thrown as it was: a page still
 *  open is still waiting for its answer, so a server that fails to give one fails the row.
 *
 *  `target` is a context, where every page of the run reads the stripped answers, or one page. */
export async function serveWithoutDisplayTrees(target: BrowserContext | Page): Promise<void> {
  await target.route(/\/api\/v1\//, async (route) => {
    let stripped: { body: string; headers: Record<string, string>; status: number };
    try {
      const response = await route.fetch();
      const headers = { ...response.headers() };
      delete headers["content-encoding"];
      delete headers["content-length"];
      stripped = {
        body: (await response.text()).replaceAll(/"[a-z_]+_tree":/g, '"dropped_tree":'),
        headers,
        status: response.status(),
      };
    } catch (failure) {
      // A service worker's read has no page to close, so it is never one whose page has gone.
      const request = route.request();
      if (request.serviceWorker() !== null || !request.frame().page().isClosed()) throw failure;
      await route.abort();
      return;
    }
    await route.fulfill(stripped);
  });
}
