import { useQuery } from "@tanstack/react-query";

import { ApiError, api } from "../../api/client";
import type { ArtifactVersionContent, ShownArtifact, Version } from "../../api/types";
import { readFailed } from "./file-words";

export type FileBytes = Extract<ArtifactVersionContent, { blob: Blob }>;

export function useFileBytes(
  artifact: ShownArtifact,
  version: Version,
  { enabled }: { enabled: boolean }
) {
  return useQuery({
    enabled,
    queryFn: () => api.getArtifactVersion(artifact.id, version.number),
    queryKey: ["artifact", artifact.id, "version", version.number],
    select: (content: ArtifactVersionContent): FileBytes => {
      if (!("blob" in content)) throw new Error("the version answered a document's text");
      return content;
    },
  });
}

export function readFailedLine(error: unknown): string {
  return readFailed(error instanceof ApiError ? error.status : "no answer");
}
