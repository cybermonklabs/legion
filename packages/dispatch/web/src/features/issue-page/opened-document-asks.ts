import type { IssueDetails } from "@legion/contracts";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { useLocation } from "react-router-dom";
import { artifactAtAddress, primarySpec } from "../../api/issue-cache";
import { issueDocumentAsksQuery, pageIssueRead } from "../../api/queries";
import { parseIssuePath } from "../refs/page-routes";
import { useIssuePageChoice } from "./choice";

export function useOpenedDocumentAsks(): void {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const opensDocument =
    route?.kind === "issue" || route?.kind === "spec" || route?.kind === "artifact";
  const key = opensDocument ? route.key : undefined;
  const slug = route?.kind === "artifact" ? route.slug : undefined;
  const newPage = useIssuePageChoice()[0] === "outline";
  const documentId = useQuery({
    ...pageIssueRead(
      key,
      newPage,
      (issue: IssueDetails) =>
        (slug === undefined ? primarySpec(issue) : artifactAtAddress(issue.artifacts, slug))?.id
    ),
    enabled: key !== undefined,
  }).data;
  const queryClient = useQueryClient();
  useEffect(() => {
    if (key === undefined || documentId === undefined) return;
    void queryClient.prefetchQuery(issueDocumentAsksQuery(key, documentId));
  }, [documentId, key, queryClient]);
}
