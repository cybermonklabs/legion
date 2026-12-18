/** An agent's headless Chromium on Dispatch's page, signed in by its own agent bearer rather than a
 *  person's cookie: Dispatch resolves the bearer on the page's requests and its sockets as the API
 *  does, so the page has exactly the bearer's authority, read-only flag and revocation.
 *
 *  The bearer goes on every request of each page, a socket's upgrade included, through a CDP
 *  session's `Network.setExtraHTTPHeaders`, so this runs in Chromium alone. The context's own
 *  `extraHTTPHeaders` option would also put it on the context's request client (`context.request`),
 *  which no route stops. Chromium adds the header to a request to any host, each hop of a redirect
 *  included, so nothing the page loads may leave for an origin other than Dispatch's:
 *  - The same session pauses every request of the page, each redirect hop included, and fails one
 *    to another origin. Playwright's routes see only the first address of a redirect chain, and
 *    Dispatch's own sign-in link, `/auth/start`, redirects to the sign-in issuer.
 *  - `context.routeWebSocket` closes a socket to another host before it connects, since a socket's
 *    upgrade is no request that session pauses.
 *  - `context.route` aborts the first hop to another origin of a page the page opens itself, such
 *    as a popup, before its session attaches; its requests carry no bearer until then. A popup
 *    opened on a same-origin address that redirects still reaches the other host, without the
 *    bearer, since that redirect hop leaves before the popup's session attaches: in Dispatch, a
 *    modified press of "Sign in with Google" (a new tab on `/auth/start`) reaches Google with no
 *    credential.
 *  A service worker is blocked, so each request the page makes leaves from the page itself. */
import type { Browser, BrowserContext, Page } from "@playwright/test";

export async function openBearerContext(
  browser: Browser,
  options: { origin: string; bearer: string }
): Promise<BrowserContext> {
  const dispatch = new URL(options.origin);
  const socketProtocol = dispatch.protocol === "https:" ? "wss:" : "ws:";
  const context = await browser.newContext({
    serviceWorkers: "block",
    storageState: { cookies: [], origins: [] },
  });
  try {
    await context.route(
      (url) => url.origin !== dispatch.origin,
      (route) => route.abort("blockedbyclient")
    );
    await context.routeWebSocket(
      (url) => url.protocol !== socketProtocol || url.host !== dispatch.host,
      (socket) => socket.close()
    );
  } catch (error) {
    await context.close();
    throw error;
  }

  const headers = { Authorization: `Bearer ${options.bearer}` };
  const bearing = new WeakMap<Page, Promise<void>>();
  const withBearer = (page: Page): Promise<void> => {
    let set = bearing.get(page);
    if (set === undefined) {
      set = (async () => {
        const session = await context.newCDPSession(page);
        session.on("Fetch.requestPaused", ({ request, requestId }) => {
          const elsewhere = new URL(request.url).origin !== dispatch.origin;
          // A command the browser refuses, as for a page that has closed, leaves the request
          // paused, so it is never sent.
          session
            .send(
              elsewhere ? "Fetch.failRequest" : "Fetch.continueRequest",
              elsewhere ? { errorReason: "BlockedByClient", requestId } : { requestId }
            )
            .catch(() => undefined);
        });
        // The guard is up before the header is set, so no request bears it unguarded.
        await session.send("Fetch.enable", { patterns: [{ urlPattern: "*" }] });
        await session.send("Network.enable");
        await session.send("Network.setExtraHTTPHeaders", { headers });
      })();
      bearing.set(page, set);
    }
    return set;
  };
  // A page the page itself opens, such as a popup, gets the guard and the header as soon as its
  // session attaches; a request it sends before then carries no credential, so it is answered as
  // nobody's. A page that closed before its session attached needs neither.
  context.on("page", (page) => {
    withBearer(page).catch((error: unknown) => {
      if (!page.isClosed()) throw error;
    });
  });
  // The session attaches only after Playwright has handed the page over, so a navigation started
  // at once could go out before the header: a page opened here is handed over once it bears it.
  const newPage = context.newPage.bind(context);
  context.newPage = async () => {
    const page = await newPage();
    await withBearer(page);
    return page;
  };
  return context;
}
