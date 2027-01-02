import { useEffect, useMemo } from "react";
import type { Receipt, Selection } from "../../../shared/contract";
import {
  type ExperimentRow,
  type IssueRow,
  rolesSchema,
  sessionsSchema,
  timelinePageSchema,
} from "../../../shared/timeline";
import { useActivityPages } from "../pages";
import { type Group, groupParam, type Target } from "../surfaces/timeline/inspector";
import type { DetailTarget } from "./address";

export const detailPageBound = 10;

export type DetailRead =
  | { state: "loading" }
  | { state: "error"; error: Error; retry: () => void }
  | {
      state: "missing";
      missing: "group" | "role" | "session";
      window: Receipt["window"] | null;
      bounded: boolean;
    }
  | {
      state: "ready";
      target: Target;
      receipt: Receipt;
      selection: Selection;
      bucketMs: number;
      reload: () => void;
    };

interface Pager {
  error: Error | null;
  hasNextPage: boolean;
  isFetchingNextPage: boolean;
  fetchNextPage: () => void;
}

function useNextPageUntilFound(query: Pager, found: boolean, pagesRead: number, on: boolean) {
  const { error, hasNextPage, isFetchingNextPage, fetchNextPage } = query;
  useEffect(() => {
    if (!on || found || error !== null || !hasNextPage || isFetchingNextPage) return;
    if (pagesRead >= detailPageBound) return;
    fetchNextPage();
  }, [on, found, error, hasNextPage, isFetchingNextPage, fetchNextPage, pagesRead]);
}

function searched(query: Pager, pagesRead: number) {
  return !query.hasNextPage || pagesRead >= detailPageBound;
}

export function useDetail(ref: DetailTarget, window: Selection["window"]): DetailRead {
  const selection = useMemo<Selection>(
    () => ({
      scope:
        ref.group.kind === "issue"
          ? { kind: "roots", roots: [ref.group.key] }
          : { kind: "experiments", ids: [ref.group.id] },
      window,
    }),
    [ref.group, window]
  );
  const rows = useActivityPages(
    "/api/timeline",
    timelinePageSchema,
    selection,
    {},
    (page) => page.experiments ?? page.issues
  );
  const first = rows.data?.pages[0];
  const receipt = first?.receipt;
  const bucketMs = first !== undefined && "bucketMs" in first ? first.bucketMs : 0;
  const group = useMemo<Group | null>(() => {
    const named = ref.group;
    for (const page of rows.data?.pages ?? []) {
      if (named.kind === "experiment") {
        const row: ExperimentRow | undefined = page.experiments?.rows.find(
          ({ id }) => id === named.id
        );
        if (row) return { kind: "experiment", key: row.id, row };
      } else {
        const row: IssueRow | undefined = page.issues.rows.find(({ key }) => key === named.key);
        if (row) return { kind: "issue", key: row.key, row };
      }
    }
    return null;
  }, [rows.data, ref.group]);
  const rowPages = rows.data?.pages.length ?? 0;
  useNextPageUntilFound(rows, group !== null, rowPages, true);

  const branch = ref.kind !== "group";
  const roles = useActivityPages(
    "/api/timeline/roles",
    rolesSchema,
    selection,
    group && receipt ? { [groupParam(group)]: group.key, generation: receipt.generation } : {},
    (page) => page.roles,
    branch && group !== null && receipt !== undefined
  );
  const wantedRole = ref.kind === "group" ? null : ref.role;
  const roleRow = useMemo(
    () =>
      roles.data?.pages
        .flatMap((page) => page.roles.rows)
        .find(({ role }) => role === wantedRole) ?? null,
    [roles.data, wantedRole]
  );
  const rolePages = roles.data?.pages.length ?? 0;
  useNextPageUntilFound(roles, roleRow !== null, rolePages, branch);

  const sessions = useActivityPages(
    "/api/timeline/sessions",
    sessionsSchema,
    selection,
    group && receipt && roleRow
      ? {
          [groupParam(group)]: group.key,
          role: roleRow.role,
          generation: receipt.generation,
        }
      : {},
    (page) => page.sessions,
    ref.kind === "session" && group !== null && receipt !== undefined && roleRow !== null
  );
  const wanted = ref.kind === "session" ? ref : null;
  const sessionRow = useMemo(
    () =>
      sessions.data?.pages
        .flatMap((page) => page.sessions.rows)
        .find(({ host, sessionId }) => host === wanted?.host && sessionId === wanted?.session) ??
      null,
    [sessions.data, wanted?.host, wanted?.session]
  );
  const sessionPages = sessions.data?.pages.length ?? 0;
  useNextPageUntilFound(sessions, sessionRow !== null, sessionPages, ref.kind === "session");

  const served = receipt?.window ?? null;
  const reload = () => {
    void rows.refetch();
    void roles.refetch();
    void sessions.refetch();
  };
  if (rows.error) return { state: "error", error: rows.error, retry: () => void rows.refetch() };
  if (group === null || receipt === undefined) {
    if (rows.isPending || !searched(rows, rowPages)) return { state: "loading" };
    return { state: "missing", missing: "group", window: served, bounded: rows.hasNextPage };
  }
  if (ref.kind === "group")
    return {
      state: "ready",
      target: { kind: "group", group },
      receipt,
      selection,
      bucketMs,
      reload,
    };
  if (roles.error) return { state: "error", error: roles.error, retry: () => void roles.refetch() };
  if (roleRow === null) {
    if (roles.isPending || !searched(roles, rolePages)) return { state: "loading" };
    return { state: "missing", missing: "role", window: served, bounded: roles.hasNextPage };
  }
  if (ref.kind === "role")
    return {
      state: "ready",
      target: { kind: "role", group, role: roleRow },
      receipt,
      selection,
      bucketMs,
      reload,
    };
  if (sessions.error)
    return { state: "error", error: sessions.error, retry: () => void sessions.refetch() };
  if (sessionRow === null) {
    if (sessions.isPending || !searched(sessions, sessionPages)) return { state: "loading" };
    return { state: "missing", missing: "session", window: served, bounded: sessions.hasNextPage };
  }
  return {
    state: "ready",
    target: { kind: "session", group, role: roleRow, session: sessionRow },
    receipt,
    selection,
    bucketMs,
    reload,
  };
}
