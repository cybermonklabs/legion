import { QueryClient, type QueryFunctionContext } from "@tanstack/react-query";
import { useState } from "react";
import type { Selection } from "../../shared/contract";
import { type ReadRole, type ReadTag, windowKey } from "../../shared/page-markers";

interface ActivityQueryMeta extends Record<string, unknown> {
  readRole?: ReadRole;
}

declare module "@tanstack/react-query" {
  interface Register {
    queryMeta: ActivityQueryMeta;
  }
}

const staleTime = 30_000;

/** An explicit role identifies a new address. Otherwise a stale answer is refreshed. */
export function readTag(
  { client, queryKey, meta }: Pick<QueryFunctionContext, "client" | "queryKey" | "meta">,
  selection: Pick<Selection, "window">,
  overrideRole?: ReadRole
): ReadTag {
  const state = client.getQueryState(queryKey);
  const role = overrideRole ?? meta?.readRole;
  if (!role) throw new Error("Activity query has no read role.");
  const stale = state?.data !== undefined && Date.now() - state.dataUpdatedAt >= staleTime;
  return {
    role: !overrideRole && stale ? "refresh" : role,
    attempt: 1,
    window: windowKey(selection.window),
  };
}

/** Returns the page's next read role and records when that scope has drawn its first answer. */
export function usePageReadRole(selection: Selection): [ReadRole, (drawn: boolean) => void] {
  const key = JSON.stringify(selection.scope);
  const [drawnScopes, setDrawnScopes] = useState(() => new Set<string>());
  const hasDrawn = drawnScopes.has(key);
  const role = !hasDrawn ? "first" : "hours" in selection.window ? "window" : "custom";
  function markDrawn(drawn: boolean) {
    if (drawn && !hasDrawn) setDrawnScopes(new Set([...drawnScopes, key]));
  }
  return [role, markDrawn];
}

/**
 * The app's query client. An answer stays fresh for 30 s, so a page that needs it again in that
 * time, such as a window change to a window read ahead (`window-change.tsx`), sends no read.
 */
export function activityQueryClient() {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime, refetchOnWindowFocus: false } },
  });
}
