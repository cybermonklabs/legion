import { queryOptions, useQueryClient } from "@tanstack/react-query";
import { useCallback } from "react";
import { api } from "../../api/client";
import { issueAsksQuery } from "../../api/queries";
import type { Ask, AskWithTrees } from "../../api/types";
import type { AskAnswered } from "../ask-body/ask-writes";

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

/** A past version with its threads' anchor marks (`marks`), under a key of its own: the compare,
 *  an earlier approval's diff and the Inbox's approval baseline read the same version without
 *  them under `["artifact", id, "version", n]`. The page's version panel and `VersionView` share
 *  this one read. */
export const versionWithMarksQueryOptions = (artifactId: string, version: number) =>
  queryOptions({
    queryKey: ["artifact", artifactId, "version", version, "marks"],
    queryFn: () => api.getArtifactVersion(artifactId, version, { marks: true }),
  });

/** What a document does once the server has recorded an answer written in one of its decision
 *  blocks: it reads its own record again (text, blocks, versions), since the server's ask node now
 *  holds the outcome the block shows and the answer writes one version, and tells its host. */
export function useDocumentAnswered(
  artifactId: string,
  onAskAnswered: AskAnswered | undefined
): AskAnswered {
  const queryClient = useQueryClient();
  return useCallback(
    (askId) => {
      void queryClient.invalidateQueries({ queryKey: ["artifact", artifactId] });
      onAskAnswered?.(askId);
    },
    [artifactId, onAskAnswered, queryClient]
  );
}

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
