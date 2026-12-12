import { queryOptions } from "@tanstack/react-query";
import { api } from "../../api/client";
import { issueAsksQuery } from "../../api/queries";
import type { Ask, AskWithTrees } from "../../api/types";

/** One whole artifact, under the document page's own key. */
export const artifactQueryOptions = (artifactId: string) =>
  queryOptions({
    queryFn: () => api.getArtifact(artifactId),
    queryKey: ["artifact", artifactId],
  });

/** The live page's text read decides whether its editor may connect. */
export const liveTextQueryOptions = (artifactId: string) =>
  queryOptions({
    queryKey: ["artifact", artifactId, "text"],
    queryFn: () => api.getArtifactText(artifactId),
  });

/** An ask of the owner's read, with the server's reading of its question beside it, which the
 *  open-decision link draws (`document-open-decision`). */
type OwnerAsk = Ask & Pick<AskWithTrees, "question_tree">;

/** The owner's asks in every state, each with its question's reading. An issue's read supplies
 *  extra fields. */
export const ownerAsksQueryOptions = (artifactId: string, issueKey: string | null) => {
  const { queryKey, queryFn } =
    issueKey === null
      ? {
          queryKey: ["artifact", artifactId, "asks"],
          queryFn: () => api.listArtifactAsks(artifactId),
        }
      : issueAsksQuery(issueKey);
  return queryOptions<OwnerAsk[], Error, OwnerAsk[], string[]>({ queryKey, queryFn });
};

/** The owner's asks indexed from a block of this document, in every state. */
export function blockAsksOf<T extends Ask>(
  asks: readonly T[] | undefined,
  artifactId: string
): T[] {
  return (asks ?? []).filter(
    (ask) => ask.block_id != null && ask.block_artifact?.id === artifactId
  );
}
