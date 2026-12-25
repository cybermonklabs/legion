import type { Browser, BrowserContext, Page } from "@playwright/test";

export async function openBearerContext(
  browser: Browser,
  options: { origin: string; bearer: string; updateReceipts?: boolean }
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

  const headers: Record<string, string> = { Authorization: `Bearer ${options.bearer}` };
  if (options.updateReceipts) headers["Dispatch-Update-Receipts"] = "1";
  const bearing = new WeakMap<Page, Promise<void>>();
  const withBearer = (page: Page): Promise<void> => {
    let set = bearing.get(page);
    if (set === undefined) {
      set = (async () => {
        const session = await context.newCDPSession(page);
        session.on("Fetch.requestPaused", ({ request, requestId }) => {
          const elsewhere = new URL(request.url).origin !== dispatch.origin;
          session
            .send(
              elsewhere ? "Fetch.failRequest" : "Fetch.continueRequest",
              elsewhere ? { errorReason: "BlockedByClient", requestId } : { requestId }
            )
            .catch(() => undefined);
        });
        await session.send("Fetch.enable", { patterns: [{ urlPattern: "*" }] });
        await session.send("Network.enable");
        await session.send("Network.setExtraHTTPHeaders", { headers });
      })();
      bearing.set(page, set);
    }
    return set;
  };
  context.on("page", (page) => {
    withBearer(page).catch((error: unknown) => {
      if (!page.isClosed()) throw error;
    });
  });
  const newPage = context.newPage.bind(context);
  context.newPage = async () => {
    const page = await newPage();
    await withBearer(page);
    return page;
  };
  return context;
}
