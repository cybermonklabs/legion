import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query";

import { api } from "../../../api/client";
import { issueThreadListKey } from "../../../api/other-reads";
import { pageRetry } from "../../../api/query-client";
import { EVENT_FRESH } from "../../refs/reference-target";

export const THREADS_PAGE = 20;

export const messageThreadQuery = (key: string, id: string | undefined) =>
  queryOptions({
    queryFn: () => api.getMessageThread(id ?? ""),
    queryKey: ["issue-message", key, "thread", id],
  });

export const commentThreadsQuery = (key: string, author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: [...issueThreadListKey("comments", key), { author, person: "in" }],
    queryFn: ({ pageParam }) =>
      api.listCommentThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: THREADS_PAGE,
        person: "in",
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

export const messageThreadsQuery = (key: string, person: "in" | "none", author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: [...issueThreadListKey("issue-messages", key), { author, person }],
    queryFn: ({ pageParam }) =>
      api.listMessageThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: THREADS_PAGE,
        person,
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

export const askThreadsQuery = (key: string, author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: [...issueThreadListKey("asks", key), { author }],
    queryFn: ({ pageParam }) =>
      api.listAskThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: THREADS_PAGE,
        thread: "1",
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });
