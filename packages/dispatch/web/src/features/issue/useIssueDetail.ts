import { useQuery } from "@tanstack/react-query";

import { issueQuery, userStateQuery } from "../../api/queries";
import { useRouteDocument } from "../issue-documents/route-document";
import type { IssueRoute } from "../refs/page-routes";

export function useIssueDetail(route: IssueRoute) {
  const issue = useQuery(issueQuery(route.key));
  const state = useQuery(userStateQuery());
  const documents = useRouteDocument(route, issue.data);
  const conversationFocusItemId =
    route.kind === "ask" || route.kind === "comment" || route.kind === "message"
      ? route.id
      : undefined;
  const conversationHandoffId = route.kind === "handoff" ? route.handoffId : undefined;

  return {
    ...documents,
    conversationFocusItemId,
    conversationHandoffId,
    issue,
    state,
  };
}
