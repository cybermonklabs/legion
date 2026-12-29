import { queryOptions, skipToken, useQuery } from "@tanstack/react-query";
import { createContext } from "react";

import { ApiError, api } from "../../api/client";
import { type PageRead, usePageRead } from "../../api/page-error";
import type { Artifact, ArtifactVersionContent, Version } from "../../api/types";
import { readFailed } from "./file-words";

export type FileBytes = Extract<ArtifactVersionContent, { blob: Blob }>;

export const FileRefreshAtPage = createContext(false);

function fileBytesQuery(artifactId: string | undefined, version: number | undefined) {
  return queryOptions({
    queryFn:
      artifactId === undefined || version === undefined
        ? skipToken
        : async (): Promise<FileBytes> => {
            const content = await api.getArtifactVersion(artifactId, version);
            if (!("blob" in content)) throw new Error("the version answered a document's text");
            return content;
          },
    queryKey: ["artifact", artifactId, "version", version, "bytes"],
  });
}

export function useFileBytes(
  artifact: Artifact,
  version: Version,
  { enabled }: { enabled: boolean }
) {
  const options = fileBytesQuery(artifact.id, version.number);
  const query = useQuery({ ...options, enabled });
  return { ...usePageRead(options.queryKey, query), data: query.data };
}

export function useFilePageReads(
  artifact: Artifact | undefined,
  version: number | undefined,
  metadata: PageRead | undefined
): readonly PageRead[] {
  const selected =
    version === undefined
      ? artifact?.versions?.reduce<Version | undefined>(
          (latest, item) => (latest === undefined || item.number > latest.number ? item : latest),
          undefined
        )
      : artifact?.versions?.find(({ number }) => number === version);
  const options = fileBytesQuery(artifact?.id, selected?.number);
  const query = useQuery({ ...options, enabled: false });
  const bytes = usePageRead(options.queryKey, query);
  return [
    ...(metadata === undefined ? [] : [metadata]),
    ...(artifact?.kind === "file" && selected !== undefined ? [bytes] : []),
  ];
}

export function readFailedLine(error: unknown): string {
  return readFailed(error instanceof ApiError ? error.status : "no answer");
}
