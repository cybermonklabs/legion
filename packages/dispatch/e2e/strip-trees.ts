import type { BrowserContext, Page } from "@playwright/test";

import { INBOX } from "./wire-reads";

export async function serveWithoutDisplayTrees(target: BrowserContext | Page): Promise<void> {
  await target.route(
    (url) => url.pathname.startsWith("/api/v1/") || url.pathname === INBOX,
    async (route) => {
      const response = await route.fetch();
      const body = (await response.text()).replaceAll(/"[a-z_]+_tree":/g, '"dropped_tree":');
      const headers = { ...response.headers() };
      delete headers["content-encoding"];
      delete headers["content-length"];
      await route.fulfill({ body, headers, status: response.status() });
    }
  );
}
