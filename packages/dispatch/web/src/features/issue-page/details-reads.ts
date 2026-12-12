import { type QueryClient, queryOptions, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef } from "react";

import { api } from "../../api/client";
import {
  handoffsQuery,
  issueAsksQuery,
  issueCheckResultsQuery,
  referenceTargetsQuery,
  whoAmIQuery,
} from "../../api/queries";
import { prefetchGitHubLink } from "../issue/GitHubLink";
import { EVENT_FRESH } from "../refs/reference-target";
import { buildDispatchReference } from "../refs/routes";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { prefetchStepRuns } from "../steps/StepsTab";
import { LIST_PAGE } from "./details-leaves";
import { historyLogQuery } from "./history-log";
import { useMarginDrawer } from "./margin-slot";
import type { PageIssue } from "./slot-props";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";
import { readMarginSections } from "./useMarginSections";

/** The issues waiting on this issue, read only by the open Development section. */
export function issueBlockingQuery(key: string) {
  const reference = buildDispatchReference({ key, kind: "issue" });
  return queryOptions({
    ...EVENT_FRESH,
    queryFn: () => api.getReferences(reference, { kind: "blocked_by" }),
    queryKey: ["references", "to", reference, "blocked_by"],
  });
}

/** Starts the history's first-hop reads and the check words its log will draw. */
export function prefetchDetails(client: QueryClient, issue: PageIssue, development: boolean): void {
  const key = issue.key;
  void client.prefetchQuery({ ...issueCommentsQuery(key), ...EVENT_FRESH });
  void client.prefetchQuery({ ...issueMessagesQuery(key), ...EVENT_FRESH });
  void client.prefetchQuery({ ...issueAsksQuery(key), ...EVENT_FRESH });
  void client.prefetchQuery(handoffsQuery(key));
  void client.fetchInfiniteQuery(historyLogQuery(key)).then(
    (log) => {
      const checks = new Set(
        log.pages.flatMap((page) =>
          page.flatMap((event) =>
            event.type === "block.invalid" && event.payload.block_type === "check"
              ? [event.payload.block_id]
              : []
          )
        )
      );
      for (const check of checks) {
        void client.prefetchQuery({
          ...issueCheckResultsQuery(key, { check, results: "none" }),
          ...EVENT_FRESH,
        });
      }
    },
    () => {}
  );
  if (!development) return;
  const blockers = issue.blocked_by ?? [];
  if (blockers.length > 0) {
    void client.prefetchQuery({
      ...referenceTargetsQuery(
        blockers.map((key) => buildDispatchReference({ key, kind: "issue" }))
      ),
      ...EVENT_FRESH,
    });
  }
  void client.fetchQuery(issueBlockingQuery(key)).then(
    (answer) => {
      const waiting = (answer.edges ?? []).flatMap((edge) =>
        edge.kind !== "blocked_by" || edge.node.issue_key === undefined ? [] : [edge.node.issue_key]
      );
      if (waiting.length > 0) {
        void client.prefetchQuery({
          ...referenceTargetsQuery(
            waiting.map((key) => buildDispatchReference({ key, kind: "issue" }))
          ),
          ...EVENT_FRESH,
        });
      }
    },
    () => {}
  );
  const links = issue.external_links ?? [];
  for (const group of [
    links.filter((link) => link.kind === "github_pr"),
    links.filter((link) => link.kind !== "github_pr"),
  ]) {
    for (const link of group.slice(0, LIST_PAGE)) prefetchGitHubLink(client, link);
  }
}

/** The opening click owns the initial steps read until the history adopts its catch-up. Details
 *  closing by any path, another opening and a move to another issue each let an opening the
 *  history has not adopted go, so no owner left behind reads the steps on a later refresh while
 *  Details is shut (`ownQuery`); an opening the history adopted is the history's to stop. */
export function useDetailsPress(issue: PageIssue): () => void {
  const client = useQueryClient();
  const open = useMarginDrawer()?.open === true;
  const release = useRef<(() => void) | undefined>(undefined);
  useEffect(() => () => release.current?.(), [issue.key]);
  // Capture this opening so a delayed close cannot release a newer press's owner.
  useEffect(() => {
    if (!open) return;
    const opening = release.current;
    return () => opening?.();
  }, [open]);
  return useCallback(() => {
    release.current?.();
    release.current = prefetchStepRuns(client, issue.key);
    const login = client.getQueryData(whoAmIQuery().queryKey)?.login;
    const stored =
      login === undefined
        ? null
        : window.localStorage.getItem(userPreferenceStorageKey(login, "issue.margin-sections"));
    prefetchDetails(client, issue, !readMarginSections(stored).includes("development"));
  }, [client, issue]);
}
