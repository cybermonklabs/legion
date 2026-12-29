import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import { rowIdOf } from "./assemble";

export const PLACE_BY_EVENTS = true;

const EVENTS_READ = 200;

export function rowOfUnder(issueKey: string, under: string): string | null | undefined {
  if (under === `dispatch://${issueKey}`) return null;
  const item = new RegExp(
    `^dispatch://${issueKey.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&")}/(comment|ask|message)/([^/?#\\s]+)$`,
    "u"
  ).exec(under);
  if (item !== null) return rowIdOf(item[1] ?? "", item[2] ?? "");
  const node = /^dispatch:\/\/(requirement|check|constraint)\/([^/?#\s]+)$/u.exec(under);
  return node === null ? undefined : rowIdOf(node[1] ?? "", node[2] ?? "");
}

export function placesOf(
  issueKey: string,
  events: readonly { readonly type: string; readonly payload?: unknown }[]
): ReadonlyMap<string, string | null> {
  const placed = new Map<string, string | null>();
  for (const event of events) {
    const kind =
      event.type === "ask.opened"
        ? "ask"
        : event.type === "comment.created"
          ? "comment"
          : undefined;
    if (kind === undefined || typeof event.payload !== "object" || event.payload === null) continue;
    const id = Reflect.get(event.payload, "id");
    const under = Reflect.get(event.payload, "under");
    if (typeof id !== "string" || typeof under !== "string") continue;
    const parent = rowOfUnder(issueKey, under);
    if (parent !== undefined) placed.set(rowIdOf(kind, id), parent);
  }
  return placed;
}

export function useTreePlaces(
  issueKey: string,
  refreshMs: number | false
): ReadonlyMap<string, string | null> {
  const read = useQuery({
    enabled: PLACE_BY_EVENTS,
    queryFn: () => api.getIssueEvents(issueKey, { limit: EVENTS_READ, order: "desc" }),
    queryKey: ["events", issueKey, "tree-places"],
    refetchInterval: refreshMs,
  });
  const { data } = read;
  return useMemo(() => placesOf(issueKey, data ?? []), [data, issueKey]);
}
