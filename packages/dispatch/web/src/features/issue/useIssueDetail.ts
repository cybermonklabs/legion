import { itemFromSearch } from "@legion/contracts/dispatch-href";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useLocation } from "react-router-dom";

import { ApiError, api, isArtifactDeleted } from "../../api/client";
import { artifactAtAddress } from "../../api/issue-cache";
import { artifactQueryOptions, pageIssueQuery, userStateQuery } from "../../api/queries";
import { type IssueRoute, isPrimaryDocumentArtifactRoute } from "../refs/page-routes";
import { firstHighlightTerm } from "../search/search-model";
import { issueDocuments } from "./issue-documents";
import { useWholeReadHeld } from "./whole-read-held";

const artifactAtSlugQuery = (key: string, slug = "") =>
  queryOptions({
    queryFn: () => api.getIssueArtifact(key, slug),
    queryKey: ["artifacts", key, slug],
  });

export function useIssueDetail(route: IssueRoute, whole: boolean) {
  const { search } = useLocation();
  const artifactRoute = route.kind === "artifact" ? route : undefined;
  const query = new URLSearchParams(search);
  const queryItem = itemFromSearch(search);
  const commentId = queryItem?.kind === "comment" ? queryItem.id : undefined;
  const askId = queryItem?.kind === "ask" ? queryItem.id : undefined;
  const highlightTerm =
    route.kind === "artifacts" ? undefined : firstHighlightTerm(query.get("q") ?? "");
  const issue = useQuery({
    ...pageIssueQuery(route.key, whole),
    placeholderData: useWholeReadHeld(route.key, whole),
  });
  const state = useQuery(userStateQuery());
  const slug = artifactRoute?.slug;
  const listed = slug === undefined ? undefined : artifactAtAddress(issue.data?.artifacts, slug);
  const byId = listed?.slug === slug ? listed?.id : undefined;
  const readArtifact =
    artifactRoute !== undefined &&
    issue.data?.artifact_count !== undefined &&
    !isPrimaryDocumentArtifactRoute(artifactRoute, listed);
  const artifact = useQuery({
    ...(byId === undefined ? artifactAtSlugQuery(route.key, slug) : artifactQueryOptions(byId)),
    enabled: readArtifact,
  });
  const artifactRead = readArtifact && artifact.data === undefined ? artifact : undefined;
  const artifactMissing =
    readArtifact &&
    ((artifact.error instanceof ApiError && artifact.error.status === 404) ||
      isArtifactDeleted(artifact.error));
  const { activeTab, drawn, isPrimaryArtifactRoute } = issueDocuments(
    route,
    issue.data,
    (readArtifact && !artifactMissing ? artifact.data : undefined) ?? listed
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
    state,
  };
}
