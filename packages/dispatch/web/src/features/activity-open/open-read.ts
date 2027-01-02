import type { OpenPage, PageOfIssueRow } from "@legion/contracts/dispatch-api-v2";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import { sameRead } from "../../api/read-purpose";
import { compareTimestamps } from "../../lib/timestamps";
import {
  type ActivityScope,
  type ActivityWindow,
  recentWindow,
} from "../activity-shell/activity-address";

const ACTIVITY_ROUTE = "/api/v2/activity";

export const OPEN_LIMIT = 200;

export const OPEN_CHANGED = "The list changed while it loaded.";

export type OpenAnswer = PageOfIssueRow & { readonly open: OpenPage };

export async function readOpenPage(
  scope: ActivityScope,
  signal?: AbortSignal
): Promise<OpenAnswer> {
  const readAt = Date.now();
  const window: ActivityWindow =
    scope.window !== null && Date.parse(scope.window.from) <= readAt
      ? scope.window
      : recentWindow(readAt);
  const inContext = sameRead();
  const read = (offset: number, to: string) => {
    signal?.throwIfAborted();
    return inContext(() =>
      api.get(
        ACTIVITY_ROUTE,
        {},
        {
          by: "issue",
          from: window.from,
          limit: OPEN_LIMIT,
          offset,
          project: scope.project,
          state: "open",
          ...(scope.root === "" ? {} : { root: scope.root }),
          to,
        },
        { signal }
      )
    );
  };
  const first = await read(0, window.to);
  const { open } = first;
  if (open === undefined) throw new Error("The answer has no open issues.");
  const cut = compareTimestamps(open.as_of, window.from) > 0 ? open.as_of : window.to;
  const later: PageOfIssueRow[] = [];
  if (first.total !== null) {
    const offsets = [];
    for (let offset = OPEN_LIMIT; offset < first.total; offset += OPEN_LIMIT) offsets.push(offset);
    later.push(...(await Promise.all(offsets.map((offset) => read(offset, cut)))));
  } else {
    let last = first;
    let offset = 0;
    while (last.items.length === OPEN_LIMIT) {
      const previous = last.items.at(-1);
      offset += OPEN_LIMIT - 1;
      last = await read(offset, cut);
      if (last.items[0]?.key !== previous?.key) throw new Error(OPEN_CHANGED);
      later.push(last);
    }
  }
  const items = new Map(first.items.map((item) => [item.key, item]));
  for (const page of later) {
    if (
      page.total !== first.total ||
      page.open?.as_of !== open.as_of ||
      page.open?.digest !== open.digest
    ) {
      throw new Error(OPEN_CHANGED);
    }
    for (const item of page.items) if (!items.has(item.key)) items.set(item.key, item);
  }
  signal?.throwIfAborted();
  if (first.total !== null && first.total !== items.size) throw new Error(OPEN_CHANGED);
  return { ...first, items: [...items.values()], open };
}

export function openPageQuery(scope: ActivityScope) {
  return queryOptions({
    enabled: scope.project !== "",
    queryFn: ({ signal }) => readOpenPage(scope, signal),
    queryKey: [
      "activity",
      "open",
      scope.project,
      scope.root,
      scope.window?.from ?? "recent",
      scope.window?.to ?? "recent",
    ] as const,
  });
}
