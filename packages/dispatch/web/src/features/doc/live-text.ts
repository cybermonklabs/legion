import type { ArtifactText, AuthenticatedUser } from "@legion/contracts";
import { hashKey, type QueryClient, queryOptions, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { api } from "../../api/client";
import { newVersionTargets } from "../../api/event-refresh";
import { readOut } from "../../api/query-client";
import { type RefreshTarget, refreshQueries } from "../../api/query-refresh";
import { sameRead } from "../../api/read-purpose";
import type { ShownArtifact } from "../../api/read-shapes";
import { useReadAgainOnFocus } from "../../hooks/useReadAgainOnFocus";

export const liveTextQueryOptions = (artifactId: string) =>
  queryOptions({
    queryKey: ["artifact", artifactId, "text"],
    queryFn: () => api.getArtifactText(artifactId),
  });

export function versionRead(artifactId: string, version: number | undefined, enabled: boolean) {
  return queryOptions({
    enabled: enabled && version !== undefined,
    queryFn: () => {
      if (version === undefined) {
        throw new Error("A version read needs the version to read.");
      }
      return api.getArtifactVersion(artifactId, version);
    },
    queryKey: ["artifact", artifactId, "version", version],
  });
}

export async function readLiveTextAnew(
  queryClient: QueryClient,
  artifactId: string
): Promise<ArtifactText> {
  const same = sameRead();
  const options = liveTextQueryOptions(artifactId);
  await readOut(queryClient, options.queryKey)?.catch(() => undefined);
  return same(() => queryClient.fetchQuery({ ...options, staleTime: 0 }));
}

export function refreshReadsBesideText(queryClient: QueryClient, artifact: ShownArtifact): void {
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

export function useTextAgainOnFocus({
  artifact,
  artifactId,
  failed,
  watches,
}: {
  readonly artifact: ShownArtifact | undefined;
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
