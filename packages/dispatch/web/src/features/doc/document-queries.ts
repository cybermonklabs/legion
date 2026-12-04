import { queryOptions } from "@tanstack/react-query";
import { api } from "../../api/client";
import { issueAsksQuery } from "../../api/queries";
import type { AskWithTrees } from "../../api/types";

/** The live page's text read decides whether its editor may connect. */
export const liveTextQueryOptions = (artifactId: string) =>
  queryOptions({
    queryKey: ["artifact", artifactId, "text"],
    queryFn: () => api.getArtifactText(artifactId),
  });

/** The owner's asks in every state, with their trees. An issue's read supplies extra fields. */
export const ownerAsksQueryOptions = (artifactId: string, issueKey: string | null) => {
  const { queryKey, queryFn } =
    issueKey === null
      ? {
          queryKey: ["artifact", artifactId, "asks"],
          queryFn: () => api.listArtifactAsks(artifactId),
        }
      : issueAsksQuery(issueKey);
  return queryOptions<AskWithTrees[], Error, AskWithTrees[], string[]>({ queryKey, queryFn });
};
