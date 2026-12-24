import type { QueryKey } from "@tanstack/react-query";

import type { RefreshTarget } from "../../api/query-refresh";
import { issueProject } from "../../lib/issue-key";
import { type IssuesAcrossPageData, issuesAcrossPrefix } from "./issues-across-pages";

type RankPosition = readonly [rank: string, createdAt: number, key: string];

function position(value: unknown): RankPosition | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  if (!("rank" in value) || typeof value.rank !== "string") return undefined;
  if (!("key" in value) || typeof value.key !== "string") return undefined;
  if (!("created_at" in value) || typeof value.created_at !== "string") return undefined;
  const millis = Date.parse(value.created_at);
  if (!Number.isFinite(millis)) return undefined;
  const micros = Number((value.created_at.match(/\.(\d+)/)?.[1] ?? "").padEnd(6, "0").slice(3, 6));
  return [value.rank, millis * 1000 + micros, value.key];
}

function decodeRankCursor(cursor: string): RankPosition | undefined {
  try {
    return position(JSON.parse(atob(cursor.replaceAll("-", "+").replaceAll("_", "/"))));
  } catch {
    return undefined;
  }
}

function comparePosition(a: RankPosition, b: RankPosition): number {
  if (a[0] !== b[0]) return a[0] < b[0] ? -1 : 1;
  return a[1] - b[1] || (a[2] === b[2] ? 0 : a[2] < b[2] ? -1 : 1);
}

interface IssuePageEvent {
  readonly key: string;
  readonly changes: ReadonlySet<string> | undefined;
  readonly fields: unknown;
  readonly project: string;
  readonly status: string | undefined;
}

function affectsIssuePage(
  event: IssuePageEvent,
  page: IssuesAcrossPageData,
  queryKey: QueryKey
): boolean {
  if (page.items?.some(({ key }) => key === event.key)) return true;
  const [, rawFilters, cursor] = queryKey;
  if (typeof rawFilters !== "object" || rawFilters === null) return false;
  const filters = rawFilters as Record<string, string | string[]>;
  if (page.visible_projects !== undefined && !page.visible_projects.includes(event.project))
    return false;
  if (Array.isArray(filters.project) && !filters.project.includes(event.project)) return false;
  if (event.status && Array.isArray(filters.status) && !filters.status.includes(event.status))
    return false;
  if (
    event.changes &&
    !["rank", "status", "parent", "labels", "priority", "resolved_priority", "assignee"].some(
      (field) => event.changes?.has(field)
    ) &&
    !filters.q &&
    filters.sort !== "-updated"
  )
    return false;
  if (filters.pinned === "true") return false;
  if (filters.group || filters.sort !== "rank") return false;
  const incoming = position(event.fields);
  if (incoming === undefined) return false;
  const lower = typeof cursor === "string" ? decodeRankCursor(cursor) : undefined;
  const upper = page.next_cursor ? decodeRankCursor(page.next_cursor) : undefined;
  return (
    (lower === undefined || comparePosition(incoming, lower) > 0) &&
    (upper === undefined || comparePosition(incoming, upper) <= 0)
  );
}

export function issuesAcrossTarget(
  event: Omit<IssuePageEvent, "project"> & { project: string | undefined }
): RefreshTarget {
  const scoped = { ...event, project: event.project ?? issueProject(event.key) };
  return {
    queryKey: issuesAcrossPrefix,
    when: (data, query) =>
      data !== undefined && affectsIssuePage(scoped, data as IssuesAcrossPageData, query.queryKey),
  };
}
