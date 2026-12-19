import { itemFromSearch } from "@legion/contracts/dispatch-href";
import { useQuery } from "@tanstack/react-query";
import { useLocation } from "react-router-dom";

import { userStateQuery } from "../../api/queries";
import type { IssueRoute } from "../refs/page-routes";
import { firstHighlightTerm } from "../search/search-model";
import { issueDocuments } from "./issue-documents";
import { useIssueRead } from "./issue-page-read";
export function useIssueDetail(route: IssueRoute) {
  const { search } = useLocation();
  const artifactRoute = route.kind === "artifact" ? route : undefined;
  const query = new URLSearchParams(search);
  const queryItem = itemFromSearch(search);
  const commentId = queryItem?.kind === "comment" ? queryItem.id : undefined;
  const askId = queryItem?.kind === "ask" ? queryItem.id : undefined;
  // On the Artifacts list `?q=` is that tab's own filter, not a search term to mark: the spec
  // panel is hidden there, and marking every match of each typed letter in it is work no reader
  // sees. Every route a search result opens - a spec, a document - keeps its term.
  const highlightTerm =
    route.kind === "artifacts" ? undefined : firstHighlightTerm(query.get("q") ?? "");
  const issue = useIssueRead(route.key);
  const state = useQuery(userStateQuery());
  const { activeTab, drawn, isPrimaryArtifactRoute } = issueDocuments(route, issue.data);
  const conversationFocusItemId =
    route.kind === "ask" || route.kind === "comment" || route.kind === "message"
      ? route.id
      : undefined;
  // The handoff a handoff's page address names: the Conversation tab opens at its card.
  const conversationHandoffId = route.kind === "handoff" ? route.handoffId : undefined;

  return {
    activeTab,
    artifactRoute,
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
