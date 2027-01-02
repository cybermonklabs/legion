import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useEffect, useState } from "react";

import { referenceTargetsQuery } from "../../../api/queries";
import { EVENT_FRESH } from "../../../api/query-client";
import type { IssueDetails } from "../../../api/types";
import { buildDispatchReference } from "../../refs/routes";
import { neededIssues } from "../needed-issues";
import { scrollingAncestor } from "../scroll-box";

export interface RelationTitles {
  readonly statusOf: (key: string) => string | undefined;
  readonly titleOf: (key: string) => string | undefined;
}

export function useRelationTitles(keys: readonly string[], reading: boolean): RelationTitles {
  const queryClient = useQueryClient();
  const references = [...new Set(keys)].map((key) =>
    buildDispatchReference({ key, kind: "issue" })
  );
  const read = referenceTargetsQuery(references);
  const titles = useQuery({
    ...read,
    ...EVENT_FRESH,
    enabled: reading && references.length > 0,
    placeholderData: (before) =>
      (queryClient.getQueryState(read.queryKey)?.errorUpdateCount ?? 0) > 0 ? undefined : before,
  });
  const targetOf = (key: string) => {
    const reference = buildDispatchReference({ key, kind: "issue" });
    return titles.data?.targets?.find((target) => target.ref === reference);
  };
  return {
    statusOf: (key) => targetOf(key)?.status,
    titleOf: (key) => targetOf(key)?.name,
  };
}

export function relationKeys(issue: IssueDetails): readonly string[] {
  return [
    ...(issue.parent === null ? [] : [issue.parent]),
    ...neededIssues(issue),
    ...(issue.blocks ?? []),
  ];
}

export const RELATION_TITLES_WAIT_MS = 2_250;

export function useRelationTitlesSettled(
  issue: IssueDetails,
  reading: boolean,
  rows: RefObject<HTMLElement | null>
): boolean {
  const references = [...new Set(relationKeys(issue))].map((key) =>
    buildDispatchReference({ key, kind: "issue" })
  );
  const titles = useQuery({ ...referenceTargetsQuery(references), enabled: false });
  const [settledFor, setSettledFor] = useState<string | null>(null);
  const waiting = reading && references.length > 0 && settledFor !== issue.key;
  useEffect(() => {
    if (!waiting) return;
    const settle = () => setSettledFor(issue.key);
    const timer = window.setTimeout(settle, RELATION_TITLES_WAIT_MS);
    const box = scrollingAncestor(rows.current);
    const above = () => {
      const place = rows.current?.getBoundingClientRect();
      if (box !== null && place !== undefined && place.bottom <= box.getBoundingClientRect().top)
        settle();
    };
    above();
    box?.addEventListener("scroll", above, { passive: true });
    return () => {
      window.clearTimeout(timer);
      box?.removeEventListener("scroll", above);
    };
  }, [issue.key, rows, waiting]);
  const ended = titles.data !== undefined || titles.isError || titles.fetchStatus === "paused";
  if (waiting && ended) setSettledFor(issue.key);
  return !waiting || ended;
}
