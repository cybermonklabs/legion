import type { Query, QueryClient } from "@tanstack/react-query";

import { isMissingOrForbidden } from "../../api/client";
import { askThreadQuery } from "../../api/queries";

const ASK_READ = askThreadQuery("").queryKey[0];

const refusedOf = new WeakMap<QueryClient, Set<string>>();

function askIdOf(query: Query): string | undefined {
  const [kind, id] = query.queryKey;
  return kind === ASK_READ && typeof id === "string" ? id : undefined;
}

export function refusedAsks(client: QueryClient): ReadonlySet<string> {
  const known = refusedOf.get(client);
  if (known !== undefined) return known;
  const refused = new Set<string>();
  refusedOf.set(client, refused);
  const cache = client.getQueryCache();
  for (const query of cache.findAll({ queryKey: [ASK_READ] })) {
    const id = askIdOf(query);
    const { data, error, fetchFailureReason } = query.state;
    if (
      id !== undefined &&
      data === undefined &&
      (isMissingOrForbidden(error) || isMissingOrForbidden(fetchFailureReason))
    ) {
      refused.add(id);
    }
  }
  cache.subscribe((event) => {
    if (event.type !== "updated") return;
    const id = askIdOf(event.query);
    if (id === undefined) return;
    const { action } = event;
    if (action.type === "success") refused.delete(id);
    else if (
      (action.type === "error" || action.type === "failed") &&
      isMissingOrForbidden(action.error)
    ) {
      refused.add(id);
    }
  });
  return refused;
}
