import { infiniteQueryOptions } from "@tanstack/react-query";

import { api } from "../../../api/client";
import { pageRetry } from "../../../api/query-client";
import { EVENT_FRESH } from "../../refs/reference-queries";

export const THREADS_PAGE = 20;

export const commentThreadsQuery = (key: string, author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["comments", key, "threads", { author, person: "in" }],
    queryFn: ({ pageParam }) =>
      api.listCommentThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: THREADS_PAGE,
        person: "in",
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    meta: { discardOnAccessRefusal: true },
    retry: pageRetry,
  });

export const messageThreadsQuery = (key: string, person: "in" | "none", author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["issue-messages", key, "threads", { author, person }],
    queryFn: ({ pageParam }) =>
      api.listMessageThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: THREADS_PAGE,
        person,
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    meta: { discardOnAccessRefusal: true },
    retry: pageRetry,
  });

export const askThreadsQuery = (key: string, author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["asks", key, "threads", { author }],
    queryFn: ({ pageParam }) =>
      api.listAskThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: THREADS_PAGE,
        thread: "1",
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    meta: { discardOnAccessRefusal: true },
    retry: pageRetry,
  });
