import { useQuery } from "@tanstack/react-query";

import { ApiError, api } from "../../api/client";
import type { Artifact, ArtifactVersionBlob, Version } from "../../api/types";
import { readFailed } from "./file-words";

export type FileBytes = ArtifactVersionBlob;

export function useFileBytes(
  artifact: Artifact,
  version: Version,
  { enabled }: { enabled: boolean }
) {
  return useQuery({
    enabled,
    queryFn: () => api.getArtifactVersionBytes(artifact.id, version.number),
    queryKey: ["artifact", artifact.id, "version", version.number, "bytes"],
  });
}

export function readFailedLine(error: unknown): string {
  return readFailed(error instanceof ApiError ? error.status : "no answer");
}
