import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { canReadAgain } from "./client";
import { lastReadContext } from "./query-client";
import { readingAs } from "./read-purpose";

export function continuingRead<T>(client: QueryClient, queryKey: QueryKey, run: () => T): T {
  const query = client.getQueryCache().find({ exact: true, queryKey });
  const last = query === undefined ? undefined : lastReadContext(query);
  return last === undefined ? run() : readingAs(last, run);
}

export type PageFailure = "failed" | "refused";

export function pageFailure(error: unknown): PageFailure {
  return canReadAgain(error) ? "failed" : "refused";
}
