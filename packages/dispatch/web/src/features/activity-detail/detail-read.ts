import type {
  IssueReadV2,
  PageOfIssuePullRequestV2,
  PageOfIssueRow,
} from "@legion/contracts/dispatch-api-v2";
import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query";
import { ApiError, api, isNoRoute, isNotOfferedYet, isReadRefusal } from "../../api/client";
import { queryRetry } from "../../api/query-client";
import type { DispatchEvent } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { type DetailScope, detailWindow } from "./detail-address";

const LIVE_REREAD_MS = 60_000;

export function pageMoment(scope: DetailScope): string {
  return scope.cut === "" ? scope.to : scope.cut;
}

export function emptyWindow(scope: DetailScope): boolean {
  return scope.pinned && compareTimestamps(pageMoment(scope), scope.from) <= 0;
}

function readWindow(scope: DetailScope) {
  return scope.pinned ? { from: scope.from, to: scope.to } : detailWindow("", "", "", Date.now());
}

function readQuery(scope: DetailScope) {
  return {
    ...readWindow(scope),
    project: scope.project,
    ...(scope.pinned ? { cut: pageMoment(scope) } : {}),
  };
}

function scopeKey(scope: DetailScope) {
  return scope.pinned
    ? ([scope.project, scope.from, scope.to, pageMoment(scope)] as const)
    : ([scope.project, null, null, null] as const);
}

function liveReread(scope: DetailScope): number | false {
  return scope.pinned ? false : LIVE_REREAD_MS;
}

function readsWindow(scope: DetailScope): boolean {
  return scope.project !== "" && !emptyWindow(scope);
}

export function sessionActivityQuery(id: string, scope: DetailScope) {
  return queryOptions({
    enabled: readsWindow(scope),
    queryFn: ({ signal }) =>
      api.get("/api/v2/sessions/{id}/activity", { id }, readQuery(scope), { signal }),
    queryKey: ["activity", "session", id, ...scopeKey(scope)] as const,
    refetchInterval: liveReread(scope),
  });
}

export function issueSessionsQuery(key: string, scope: DetailScope) {
  return queryOptions({
    enabled: readsWindow(scope),
    queryFn: ({ signal }) =>
      api.get("/api/v2/issues/{key}/activity/sessions", { key }, readQuery(scope), { signal }),
    queryKey: ["activity", "issue-sessions", key, ...scopeKey(scope)] as const,
    refetchInterval: liveReread(scope),
  });
}

export function accessRefusal(error: unknown): error is ApiError {
  return (
    error instanceof ApiError &&
    (error.status === 403 || (error.status === 404 && !isNoRoute(error) && !isNotOfferedYet(error)))
  );
}

export function issueMoment(scope: DetailScope): string | null {
  return scope.pinned ? pageMoment(scope) : null;
}

export function stuckWindow(scope: DetailScope) {
  return scope.pinned
    ? detailWindow(scope.from, pageMoment(scope), "", 0)
    : detailWindow("", "", "", Date.now());
}

function noRefusalRetry(count: number, error: Error): boolean {
  return !isReadRefusal(error) && queryRetry(count, error);
}

export function readableData<T>(read: {
  readonly data: T | undefined;
  readonly error: unknown;
}): T | undefined {
  return accessRefusal(read.error) ? undefined : read.data;
}

export function issueAtQuery(key: string | null, at: string | null) {
  return queryOptions({
    enabled: key !== null,
    queryFn: ({ signal }): Promise<IssueReadV2> => {
      if (key === null) throw new Error("An issue read needs the issue's key.");
      return api.get(
        "/api/v2/issues/{key}",
        { key },
        {
          exclude: ["artifacts"],
          include: ["open_asks", "progress"],
          ...(at === null ? {} : { as_of: at }),
        },
        { signal }
      );
    },
    queryKey: ["activity", "issue", key, at] as const,
    retry: noRefusalRetry,
  });
}

const STUCK_PAGE = 200;

const STUCK_OVERLAP = 20;

const STUCK_TRIES = 3;

export function issueStuckQuery(key: string, scope: DetailScope) {
  return queryOptions({
    enabled: readsWindow(scope),
    queryFn: async ({ signal }): Promise<PageOfIssueRow> => {
      const query = {
        ...stuckWindow(scope),
        by: "issue",
        limit: STUCK_PAGE,
        project: scope.project,
        root: key,
        state: "stuck",
      } as const;
      const read = (offset: number) =>
        api.get("/api/v2/activity", {}, { ...query, offset }, { signal });
      let first = await read(0);
      for (let tries = 1; ; tries += 1) {
        const rows = new Map((first.items ?? []).map((row) => [row.key, row]));
        let page = first;
        let offset = 0;
        let moved = false;
        while ((page.items?.length ?? 0) === STUCK_PAGE && !rows.has(key)) {
          offset += STUCK_PAGE - STUCK_OVERLAP;
          page = await read(offset);
          moved = page.total !== first.total;
          if (moved) break;
          for (const row of page.items ?? []) if (!rows.has(row.key)) rows.set(row.key, row);
        }
        if (!moved || tries === STUCK_TRIES) return { ...first, items: [...rows.values()] };
        first = await read(0);
      }
    },
    queryKey: ["activity", "issue-stuck", key, ...scopeKey(scope)] as const,
    refetchInterval: liveReread(scope),
  });
}

const EVENTS_PAGE = 200;

const IDS_PER_READ = 50;

export function issueRecordQuery(issueKey: string, at: string | null) {
  return queryOptions({
    enabled: issueKey !== "",
    queryFn: async ({ signal }): Promise<readonly DispatchEvent[]> => {
      const record: DispatchEvent[] = [];
      let before: number | null = null;
      for (;;) {
        const page = await api.getIssueEvents(
          issueKey,
          {
            limit: EVENTS_PAGE,
            ...(at === null ? {} : { as_of: at }),
            ...(before === null ? { order: "desc" } : { before }),
          },
          signal
        );
        record.push(...page);
        const oldest = page.at(-1);
        if (page.length < EVENTS_PAGE || oldest === undefined) return record;
        before = oldest.seq;
      }
    },
    queryKey: ["activity", "record", issueKey, at] as const,
    retry: noRefusalRetry,
  });
}

export function markEventsQuery(issueKey: string, ids: readonly number[], at: string | null) {
  return queryOptions({
    enabled: ids.length > 0,
    queryFn: async ({ signal }): Promise<readonly DispatchEvent[]> => {
      const found: DispatchEvent[] = [];
      for (let start = 0; start < ids.length; start += IDS_PER_READ) {
        found.push(
          ...(await api.getIssueEvents(
            issueKey,
            {
              ids: ids.slice(start, start + IDS_PER_READ).join(","),
              ...(at === null ? {} : { as_of: at }),
            },
            signal
          ))
        );
      }
      return found;
    },
    queryKey: ["activity", "mark-events", issueKey, at, ids] as const,
    retry: noRefusalRetry,
  });
}

const PULLS_PAGE = 200;

export function issuePullsQuery(key: string) {
  return infiniteQueryOptions({
    getNextPageParam: (
      page: PageOfIssuePullRequestV2,
      pages: readonly PageOfIssuePullRequestV2[]
    ): number | undefined => {
      const shown = pages.reduce((count, held) => count + (held.items?.length ?? 0), 0);
      const same = page.revision === pages[0]?.revision;
      return same && (page.items?.length ?? 0) > 0 && shown < page.total ? shown : undefined;
    },
    initialPageParam: 0 as number,
    queryFn: ({ pageParam, signal }) =>
      api.get(
        "/api/v2/issues/{key}/pull-requests",
        { key },
        { limit: PULLS_PAGE, offset: pageParam },
        { signal }
      ),
    queryKey: ["activity", "issue-pulls", key] as const,
    refetchInterval: LIVE_REREAD_MS,
  });
}
