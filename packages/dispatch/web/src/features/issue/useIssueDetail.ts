import { itemFromSearch } from "@legion/contracts/dispatch-href";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useLocation } from "react-router-dom";

import { api } from "../../api/client";
import { artifactAtAddress } from "../../api/issue-cache";
import { usePageRead } from "../../api/page-error";
import { artifactQueryOptions, issueQuery, userStateQuery } from "../../api/queries";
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
  const artifactQuery =
    byId === undefined ? artifactAtSlugQuery(route.key, slug) : artifactQueryOptions(byId);
  const artifact = useQuery({ ...artifactQuery, enabled: readArtifact });
  const ownRead = usePageRead(artifactQuery.queryKey, artifact);
  const artifactRead = readArtifact ? ownRead : undefined;
  const ownArtifact = artifactRead?.replaced === false ? artifact.data : undefined;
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
    artifactRead,
    artifactReadKey:
      ownArtifact === undefined ? issueQuery(route.key).queryKey : artifactQuery.queryKey,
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
