import {
  type InfiniteData,
  infiniteQueryOptions,
  type QueryClient,
  type QueryKey,
  replaceEqualDeep,
} from "@tanstack/react-query";
import { useMemo } from "react";

import { ApiError, type AskThreadPageWithThreads, api } from "../../api/client";
import { pageRetry } from "../../api/query-client";
import { rowsToRead } from "../../api/query-refresh";
import { sameObjects } from "../../lib/same-objects";
import { compareTimestamps } from "../../lib/timestamps";
import { EVENT_FRESH } from "../refs/reference-queries";
import { askActivityAt } from "./conversation-model";

const ASKS_PAGE = 20;

type AskThread = AskThreadPageWithThreads["threads"][number];

interface ConversationAskThread extends AskThread {
  readonly carried?: true;
}

interface ConversationAskPage extends Omit<AskThreadPageWithThreads, "threads"> {
  readonly readAlone?: ReadonlyMap<string, AskThread | undefined>;
  readonly threads: ConversationAskThread[];
}

export type ConversationAskPages = InfiniteData<ConversationAskPage>;

function sharedPages(before: ConversationAskPages, after: ConversationAskPages) {
  const pages = after.pages.map((page, index) => {
    const old = before.pages[index];
    return old !== undefined &&
      old.before === page.before &&
      old.remaining === page.remaining &&
      sameObjects(old.threads, page.threads)
      ? old
      : page;
  });
  return sameObjects(before.pages, pages) && sameObjects(before.pageParams, after.pageParams)
    ? before
    : { pageParams: after.pageParams, pages };
}

function isBelow(row: AskThread, at: string, id: string): boolean {
  const order = compareTimestamps(row.last_activity_at, at);
  return order < 0 || (order === 0 && row.id < id);
}

function addInPlace(pages: readonly { threads: ConversationAskThread[] }[], row: AskThread): void {
  for (const { threads } of pages) {
    const place = threads.findIndex(
      (ask) => !ask.carried && isBelow(ask, row.last_activity_at, row.id)
    );
    if (place >= 0) {
      threads.splice(place, 0, row);
      return;
    }
  }
  pages.at(-1)?.threads.push(row);
}

function withRowsReadAlone(
  held: ConversationAskPages,
  readAlone: ReadonlyMap<string, AskThread | undefined>
): ConversationAskPages {
  const old = new Map(
    held.pages.flatMap(({ threads }) => threads.map((ask) => [ask.id, ask] as const))
  );
  const pages = held.pages.map((page) => ({
    ...page,
    threads: page.threads.filter((ask) => !readAlone.has(ask.id)),
  }));
  const last = pages.at(-1);
  if (last === undefined) return held;
  const [end, endId = ""] = last.before?.split(",") ?? [];
  for (const [id, read] of readAlone) {
    if (read === undefined) continue;
    const shown = old.get(id);
    const row = shown === undefined ? read : replaceEqualDeep(shown, read);
    if (end !== undefined && isBelow(row, end, endId)) {
      last.threads.push({ ...row, carried: true });
      continue;
    }
    addInPlace(pages, row);
    const wasUnread =
      (shown === undefined || shown.carried === true) &&
      end !== undefined &&
      compareTimestamps(row.created_at, end) < 0;
    if (wasUnread) last.remaining -= 1;
  }
  if (last.remaining === 0) last.before = null;
  return sharedPages(held, { pageParams: held.pageParams, pages });
}

function eachAskOnce(previous: unknown, next: unknown): unknown {
  const before = previous as ConversationAskPages | undefined;
  const after = next as ConversationAskPages;
  if (before === undefined) return after;
  const readAlone = after.pages[0]?.readAlone;
  if (readAlone !== undefined) return withRowsReadAlone(before, readAlone);
  const unlisted = new Map(
    before.pages.flatMap(({ threads }) => threads.map((ask) => [ask.id, ask] as const))
  );
  const listed = new Set<string>();
  const pages = [...after.pages]
    .reverse()
    .map((page) => ({
      ...page,
      threads: page.threads.flatMap((ask) => {
        if (ask.carried || listed.has(ask.id)) return [];
        listed.add(ask.id);
        const held = unlisted.get(ask.id);
        unlisted.delete(ask.id);
        return [held === undefined ? ask : replaceEqualDeep(held, ask)];
      }),
    }))
    .reverse();
  pages
    .at(-1)
    ?.threads.push(
      ...[...unlisted.values()].map((ask) =>
        ask.carried ? ask : { ...ask, carried: true as const }
      )
    );
  return sharedPages(before, { pageParams: after.pageParams, pages });
}

async function readAlone(issueKey: string, id: string): Promise<AskThread | undefined> {
  try {
    const ask = await api.getIssueAsk(id);
    return ask.issue_key === issueKey
      ? { ...ask, last_activity_at: askActivityAt(ask) }
      : undefined;
  } catch (error) {
    if (error instanceof ApiError && error.code === "ASK_NOT_FOUND") return undefined;
    throw error;
  }
}

function heldPage(
  client: QueryClient,
  queryKey: QueryKey,
  pageParam: string | null
): ConversationAskPage | undefined {
  const held = client.getQueryData<ConversationAskPages>(queryKey);
  return held?.pages[held.pageParams.indexOf(pageParam)];
}

async function readPage(
  client: QueryClient,
  issueKey: string,
  queryKey: QueryKey,
  pageParam: string | null
): Promise<ConversationAskPage> {
  const rows = rowsToRead(client, queryKey);
  const held = rows === undefined ? undefined : heldPage(client, queryKey, pageParam);
  if (rows === undefined || held === undefined) {
    return api.listAskThreads(issueKey, { before: pageParam ?? undefined, limit: ASKS_PAGE });
  }
  if (pageParam !== null) return held;
  const read = await Promise.all(
    rows.map(async (id) => [id, await readAlone(issueKey, id)] as const)
  );
  return { ...held, readAlone: new Map(read) };
}

export const conversationAsksQuery = (issueKey: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    meta: { readsRows: true },
    queryKey: ["asks", issueKey, "threads", { view: "conversation" }],
    queryFn: ({ client, pageParam, queryKey }): Promise<ConversationAskPage> =>
      readPage(client, issueKey, queryKey, pageParam),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
    structuralSharing: eachAskOnce,
  });

export function useAskRows(pages: ConversationAskPages | undefined): readonly AskThread[] {
  return useMemo(() => (pages?.pages ?? []).flatMap(({ threads }) => threads), [pages]);
}
