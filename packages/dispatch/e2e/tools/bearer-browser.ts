/** An agent's headless Chromium on Dispatch's page, signed in by its own agent bearer rather than a
 *  person's cookie: Dispatch resolves the bearer on the page's requests and its sockets as the API
 *  does, so the page has exactly the bearer's authority, read-only flag and revocation.
 *
 *  The bearer goes on every request of each page, a socket's upgrade included, through a CDP
 *  session's `Network.setExtraHTTPHeaders`, so this runs in Chromium alone. The context's own
 *  `extraHTTPHeaders` option would also put it on the context's request client (`context.request`),
 *  which no route stops. Chromium adds the header to a request to any host, so the context aborts
 *  every request and every socket to an origin other than Dispatch's before it leaves the browser.
 *  A service worker is blocked, so each request the page makes leaves from the page itself, where
 *  the header and the routes apply. */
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
        await session.send("Network.enable");
        await session.send("Network.setExtraHTTPHeaders", { headers });
      })();
      bearing.set(page, set);
    }
    return set;
  };
  // A page the page itself opens, such as a popup, gets the header as soon as its session
  // attaches; a request it sends before then carries no credential, so it is answered as nobody's.
  // A page that closed before its session attached needs no header.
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
