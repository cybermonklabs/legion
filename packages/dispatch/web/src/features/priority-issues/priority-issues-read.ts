import type { IssueListItemV2 } from "@legion/contracts/dispatch-api-v2";
import { queryOptions, skipToken } from "@tanstack/react-query";

import { api } from "../../api/client";

export const PRIORITY_LABEL = "priority";
const PAGE = 200;
const MOST = 2_000;
const TRIES = 3;
const MOST_AT_ONCE = 4;

export const priorityIssuesKey = ["priority-issues", "list"] as const;

export interface PriorityIssuesRead {
  readonly issues: readonly IssueListItemV2[];
  readonly total: number;
}

export interface ListPage {
  readonly items?: readonly IssueListItemV2[] | null;
  readonly total?: number | null;
}

async function readOnce(
  readPage: (offset: number) => Promise<ListPage>,
  most: number
): Promise<PriorityIssuesRead | undefined> {
  const issues: IssueListItemV2[] = [];
  const keys = new Set<string>();
  let total: number | undefined;
  for (let offset = 0; offset < most; offset += PAGE) {
    const page = await readPage(offset);
    const items = page.items ?? [];
    const counted = page.total ?? offset + items.length;
    if (total !== undefined && counted !== total) return undefined;
    total = counted;
    for (const item of items) {
      if (keys.has(item.key)) return undefined;
      keys.add(item.key);
      issues.push(item);
    }
    if (items.length < PAGE || issues.length >= total) break;
  }
  return { issues, total: Math.max(total ?? 0, issues.length) };
}

export async function readAllPages(
  readPage: (offset: number) => Promise<ListPage>,
  most = MOST
): Promise<PriorityIssuesRead> {
  for (let tried = 1; ; tried += 1) {
    const read = await readOnce(readPage, most);
    if (read !== undefined) return read;
    if (tried === TRIES) throw new Error("The priority issues kept moving while they were read.");
  }
}

export const priorityIssuesQuery = () =>
  queryOptions({
    queryKey: priorityIssuesKey,
    queryFn: ({ signal }) =>
      readAllPages((offset) =>
        api.get(
          "/api/v2/issues",
          {},
          { label: [PRIORITY_LABEL], limit: PAGE, offset, sort: "rank" },
          { signal, trees: false }
        )
      ),
  });

export function fewAtOnce(most: number): <T>(start: () => Promise<T>) => Promise<T> {
  let running = 0;
  const waiting: (() => void)[] = [];
  return async (start) => {
    if (running < most) running += 1;
    else await new Promise<void>((go) => waiting.push(go));
    try {
      return await start();
    } finally {
      const next = waiting.shift();
      if (next === undefined) running -= 1;
      else next();
    }
  };
}

const milestoneReads = fewAtOnce(MOST_AT_ONCE);

export function inTurn<C, R>(
  read: ((context: C) => R | Promise<R>) | typeof skipToken | undefined
): ((context: C) => Promise<R>) | typeof skipToken | undefined {
  if (read === undefined || read === skipToken) return read;
  return (context) => milestoneReads(async () => read(context));
}

export const milestoneMembersQuery = (keys: readonly string[]) =>
  queryOptions({
    queryKey: ["priority-issues", "members", [...keys].sort()],
    queryFn: async ({ signal }) => {
      const { items } = await api.get(
        "/api/v2/issues",
        {},
        { key: [...keys], limit: keys.length },
        { signal, trees: false }
      );
      return new Map((items ?? []).map((item) => [item.key, item]));
    },
    enabled: keys.length > 0,
  });
