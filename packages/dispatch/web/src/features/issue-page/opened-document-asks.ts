import type { IssueDetails } from "@legion/contracts";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { useLocation } from "react-router-dom";
import { artifactAtAddress, primarySpec } from "../../api/issue-cache";
import { issueDocumentAsksQuery, issueQuery } from "../../api/queries";
import { parseIssuePath } from "../refs/page-routes";
import { useIssuePageChoice } from "./choice";

export function useOpenedDocumentAsks(): void {
  const { pathname, search } = useLocation();
  const outline = useIssuePageChoice()[0] === "outline";
  const route = outline ? undefined : parseIssuePath(pathname, search);
  const opensDocument =
    route?.kind === "issue" || route?.kind === "spec" || route?.kind === "artifact";
  const key = opensDocument ? route.key : undefined;
  const slug = route?.kind === "artifact" ? route.slug : undefined;
  const documentId = useQuery({
    ...issueQuery(key),
    enabled: key !== undefined,
    select: (issue: IssueDetails) =>
      (slug === undefined ? primarySpec(issue) : artifactAtAddress(issue.artifacts, slug))?.id,
  }).data;
  const queryClient = useQueryClient();
  useEffect(() => {
    if (key === undefined || documentId === undefined) return;
    void queryClient.prefetchQuery(issueDocumentAsksQuery(key, documentId));
  }, [documentId, key, queryClient]);
}
