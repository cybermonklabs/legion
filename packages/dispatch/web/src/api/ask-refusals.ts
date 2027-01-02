import type { QueryClient } from "@tanstack/react-query";

import { isMissingOrForbidden } from "./client";

export const ASK_THREAD_KEY = "ask-thread";

const refusedOf = new WeakMap<QueryClient, Set<string>>();
const NONE: ReadonlySet<string> = new Set();

export function keepAskRefusals(client: QueryClient): void {
  if (refusedOf.has(client)) return;
  const refused = new Set<string>();
  refusedOf.set(client, refused);
  client.getQueryCache().subscribe((event) => {
    if (event.type !== "updated") return;
    const [kind, id] = event.query.queryKey;
    if (kind !== ASK_THREAD_KEY || typeof id !== "string") return;
    const { action } = event;
    if (action.type === "success") {
      if (action.manual !== true) refused.delete(id);
    } else if (
      (action.type === "error" || action.type === "failed") &&
      isMissingOrForbidden(action.error)
    ) {
      refused.add(id);
    }
  });
}

export function askRefusals(client: QueryClient): ReadonlySet<string> {
  return refusedOf.get(client) ?? NONE;
}
