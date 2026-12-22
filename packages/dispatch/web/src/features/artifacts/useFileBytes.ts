import { useQuery } from "@tanstack/react-query";

import { ApiError, api } from "../../api/client";
import type { Artifact, ArtifactVersionContent, Version } from "../../api/types";
import { readFailed } from "./file-words";

export type FileBytes = Extract<ArtifactVersionContent, { blob: Blob }>;

/** One file version's bytes, read through the version address under the key and function the
 *  version compare reads them with (`ArtifactDetails`), so a version read once is read once. A
 *  document's answer, which is its text and not a file's bytes, is an error here. */
export function useFileBytes(
  artifact: Artifact,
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

/** The line a failed read of a file's bytes shows: its HTTP status where the server answered. */
export function readFailedLine(error: unknown): string {
  return readFailed(error instanceof ApiError ? error.status : "no answer");
}
