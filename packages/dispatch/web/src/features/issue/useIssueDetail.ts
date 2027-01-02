import { itemFromSearch } from "@legion/contracts/dispatch-href";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { useLocation } from "react-router-dom";

import { ApiError, api, isArtifactDeleted } from "../../api/client";
import { artifactAtAddress } from "../../api/issue-cache";
import { artifactQueryOptions, issueQuery, userStateQuery } from "../../api/queries";
import { useDocumentVersions } from "../document/useDocumentVersions";
import { type IssueRoute, isPrimaryDocumentArtifactRoute } from "../refs/page-routes";
import { firstHighlightTerm } from "../search/search-model";
import { issueDocuments } from "./issue-documents";

const artifactAtSlugQuery = (key: string, slug = "") =>
  queryOptions({
    queryFn: () => api.getIssueArtifact(key, slug),
    queryKey: ["artifacts", key, slug],
  });

export function useIssueDetail(route: IssueRoute) {
  const { search } = useLocation();
  const artifactRoute = route.kind === "artifact" ? route : undefined;
  const query = new URLSearchParams(search);
  const queryItem = itemFromSearch(search);
  const commentId = queryItem?.kind === "comment" ? queryItem.id : undefined;
  const askId = queryItem?.kind === "ask" ? queryItem.id : undefined;
  const highlightTerm =
    route.kind === "artifacts" ? undefined : firstHighlightTerm(query.get("q") ?? "");
  const issue = useQuery(issueQuery(route.key));
  const state = useQuery(userStateQuery());
  const slug = artifactRoute?.slug;
  const listed = slug === undefined ? undefined : artifactAtAddress(issue.data?.artifacts, slug);
  const byId = listed?.slug === slug ? listed?.id : undefined;
  const readArtifact =
    artifactRoute !== undefined &&
    issue.data?.artifact_count !== undefined &&
    !isPrimaryDocumentArtifactRoute(artifactRoute, listed);
  const row = useQuery({
    ...(byId === undefined ? artifactAtSlugQuery(route.key, slug) : artifactQueryOptions(byId)),
    enabled: readArtifact,
  });
  const readRow = readArtifact ? row.data : undefined;
  const { afterOptions, onScrollEnd, unread, versions } = useDocumentVersions(
    readRow,
    artifactRoute?.version
  );
  const artifact = useMemo(() => readRow && { ...readRow, versions }, [readRow, versions]);
  const artifactRead = readArtifact && row.data === undefined ? row : unread;
  const artifactMissing =
    readArtifact &&
    ((row.error instanceof ApiError && row.error.status === 404) || isArtifactDeleted(row.error));
  const { activeTab, drawn, isPrimaryArtifactRoute } = issueDocuments(
    route,
    issue.data,
    (artifactMissing ? undefined : artifact) ?? listed
  );
  const conversationFocusItemId =
    route.kind === "ask" || route.kind === "comment" || route.kind === "message"
      ? route.id
      : undefined;
  const conversationHandoffId = route.kind === "handoff" ? route.handoffId : undefined;

  return {
    activeTab,
    artifactRoute,
    artifactMissing,
    artifactPending: artifactRead?.isPending === true,
    artifactFailure: !artifactMissing && artifactRead?.isError === true ? artifactRead : undefined,
    askId,
    commentId,
    conversationFocusItemId,
    conversationHandoffId,
    drawn,
    isPrimaryArtifactRoute,
    highlightTerm,
    issue,
    olderVersions: readRow && { afterOptions, count: readRow.version_count, onScrollEnd },
    state,
  };
}
