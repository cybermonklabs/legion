import { hashKey, type QueryClient, queryOptions, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { currentTextKey } from "../../api/artifact-version";
import { api } from "../../api/client";
import { newVersionTargets } from "../../api/event-refresh";
import { readOut } from "../../api/query-client";
import { type RefreshTarget, refreshQueries } from "../../api/query-refresh";
import type { Artifact, ArtifactText, AuthenticatedUser } from "../../api/types";
import { useReadAgainOnFocus } from "../../hooks/useReadAgainOnFocus";

export const liveTextQueryOptions = (artifactId: string) =>
  queryOptions({
    queryKey: currentTextKey(artifactId),
    queryFn: () => api.getArtifactText(artifactId),
  });

/** Reads the text with a request that starts after this call, never with the answer of an earlier one. */
export async function readLiveTextAnew(
  queryClient: QueryClient,
  artifactId: string
): Promise<ArtifactText> {
  const options = liveTextQueryOptions(artifactId);
  await readOut(queryClient, options.queryKey)?.catch(() => undefined);
  return queryClient.fetchQuery({ ...options, staleTime: 0 });
}

/** Refreshes what a new version of the document refreshes, except its text. */
export function refreshReadsBesideText(queryClient: QueryClient, artifact: Artifact): void {
  const text = hashKey(liveTextQueryOptions(artifact.id).queryKey);
  const viewer = queryClient.getQueryData<AuthenticatedUser>(["whoami"])?.login;
  refreshQueries(
    queryClient,
    newVersionTargets(artifact, viewer).map(
      (target): RefreshTarget => ({
        ...target,
        when: (data, query, client) =>
          query.queryHash !== text && (target.when?.(data, query, client) ?? true),
      })
    )
  );
}

/**
 * Keeps a place that shows the document able to come back from a failed read of its text: a window
 * focus reads the text again, and once the place has text, the document's other reads follow it.
 */
export function useTextAgainOnFocus({
  artifact,
  artifactId,
  failed,
  watches,
}: {
  readonly artifact: Artifact | undefined;
  readonly artifactId: string;
  readonly failed: boolean;
  readonly watches: boolean;
}): void {
  const queryClient = useQueryClient();
  useReadAgainOnFocus({
    failed,
    queryKey: liveTextQueryOptions(artifactId).queryKey,
    watches,
  });
  const failedArtifact = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (!watches || artifact === undefined) return;
    if (failed) {
      failedArtifact.current = artifact.id;
      return;
    }
    if (failedArtifact.current === artifact.id) refreshReadsBesideText(queryClient, artifact);
    failedArtifact.current = undefined;
  }, [artifact, failed, queryClient, watches]);
}
