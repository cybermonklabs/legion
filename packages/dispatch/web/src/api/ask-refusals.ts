import type { QueryClient } from "@tanstack/react-query";

import { isMissingOrForbidden } from "./client";

export const ASK_THREAD_KEY = "ask-thread";
export const ASK_LOOKUP_KEY = "ask";

const refusedOf = new WeakMap<QueryClient, Set<string>>();
const NONE: ReadonlySet<string> = new Set();

export function keepAskRefusals(client: QueryClient): void {
  if (refusedOf.has(client)) return;
  const refused = new Set<string>();
  refusedOf.set(client, refused);
  client.getQueryCache().subscribe((event) => {
    if (event.type !== "updated") return;
    const [kind, id] = event.query.queryKey;
    if ((kind !== ASK_THREAD_KEY && kind !== ASK_LOOKUP_KEY) || typeof id !== "string") return;
    const { action } = event;
    if (action.type === "success") {
      if (action.manual === true) return;
      if (kind === ASK_LOOKUP_KEY && action.data === client.getQueryData([ASK_THREAD_KEY, id])) {
        return;
      }
      refused.delete(id);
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
