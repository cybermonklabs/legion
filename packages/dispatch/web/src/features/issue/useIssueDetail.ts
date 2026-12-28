import { itemFromSearch } from "@legion/contracts/dispatch-href";
import { type QueryKey, useQuery } from "@tanstack/react-query";
import { useLocation } from "react-router-dom";

import { ApiError, api, isArtifactDeleted } from "../../api/client";
import { artifactAtAddress } from "../../api/issue-cache";
import { issueQuery, userStateQuery } from "../../api/queries";
import { type IssueRoute, isPrimaryDocumentArtifactRoute } from "../refs/page-routes";
import { firstHighlightTerm } from "../search/search-model";
import { issueDocuments } from "./issue-documents";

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
  const artifactKey: QueryKey =
    byId === undefined ? ["artifacts", route.key, slug] : ["artifact", byId];
  const artifact = useQuery({
    enabled: readArtifact,
    queryKey: artifactKey,
    queryFn: () => {
      if (slug === undefined) throw new Error("An artifact read needs its slug.");
      if (byId !== undefined) return api.getArtifact(byId);
      return api.getIssueArtifact(route.key, slug);
    },
  });
  const artifactRead = readArtifact && artifact.data === undefined ? artifact : undefined;
  const artifactMissing =
    readArtifact &&
    ((artifact.error instanceof ApiError && artifact.error.status === 404) ||
      isArtifactDeleted(artifact.error));
  const ownArtifact = readArtifact && !artifactMissing ? artifact.data : undefined;
  const { activeTab, drawn, isPrimaryArtifactRoute } = issueDocuments(
    route,
    issue.data,
    ownArtifact ?? listed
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
    artifactReadKey: ownArtifact === undefined ? issueQuery(route.key).queryKey : artifactKey,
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
