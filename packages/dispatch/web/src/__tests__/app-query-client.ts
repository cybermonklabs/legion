import { environmentManager } from "@tanstack/react-query";

import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../api/query-client";

export function appQueryClient(): DispatchQueryClient {
  return new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
}

export async function inABrowser(body: () => Promise<void>): Promise<void> {
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  try {
    await body();
  } finally {
    environmentManager.setIsServer(() => wasServer);
  }
}
